package string_assertion

import (
	"compress/gzip"
	"compress/zlib"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/codecrafters-io/claude-code-tester/proxy_server"
)

func contentText(value any) (string, bool) {
	if text, ok := value.(string); ok {
		return text, false
	}
	var text strings.Builder
	tools := false
	if blocks, ok := value.([]any); ok {
		for _, value := range blocks {
			block, _ := value.(map[string]any)
			switch block["type"] {
			case "text", "output_text":
				part, _ := block["text"].(string)
				text.WriteString(part)
			case "tool_use", "function_call":
				tools = true
			}
		}
	}
	return text.String(), tools
}

func completionText(packet map[string]any) (string, bool, bool) {
	if choices, ok := packet["choices"].([]any); ok && len(choices) > 0 {
		choice, _ := choices[0].(map[string]any)
		message, ok := choice["message"].(map[string]any)
		if !ok {
			message, ok = choice["delta"].(map[string]any)
		}
		if ok {
			text, tools := contentText(message["content"])
			calls, _ := message["tool_calls"].([]any)
			return text, tools || len(calls) > 0, true
		}
	}
	if content, ok := packet["content"].([]any); ok {
		text, tools := contentText(content)
		return text, tools, true
	}
	if output, ok := packet["output"].([]any); ok {
		var text strings.Builder
		tools := false
		for _, value := range output {
			item, _ := value.(map[string]any)
			if item["type"] == "function_call" {
				tools = true
			}
			part, called := contentText(item["content"])
			text.WriteString(part)
			tools = tools || called
		}
		return text.String(), tools, true
	}
	return "", false, false
}

func modelResponseText(response proxy_server.ModelResponse) (string, bool, error) {
	var compressed io.ReadCloser
	var err error
	switch strings.ToLower(response.ContentEncoding) {
	case "", "identity":
	case "gzip":
		compressed, err = gzip.NewReader(strings.NewReader(response.Body))
	case "deflate":
		compressed, err = zlib.NewReader(strings.NewReader(response.Body))
	default:
		return "", false, fmt.Errorf("Unsupported LLM response encoding %q", response.ContentEncoding)
	}
	if err != nil {
		return "", false, err
	}
	if compressed != nil {
		defer compressed.Close()
		body, err := io.ReadAll(compressed)
		if err != nil {
			return "", false, err
		}
		response.Body = string(body)
	}
	if !strings.HasPrefix(strings.ToLower(response.ContentType), "text/event-stream") {
		var packet map[string]any
		if err := json.Unmarshal([]byte(response.Body), &packet); err != nil {
			return "", false, err
		}
		text, tools, recognized := completionText(packet)
		if !recognized {
			return "", false, fmt.Errorf("LLM response did not contain an assistant message")
		}
		if response.Endpoint == "/api/v1/messages" {
			// Claude Code's print mode emits the final Anthropic text block.
			if blocks, ok := packet["content"].([]any); ok {
				for i := len(blocks) - 1; i >= 0; i-- {
					block, _ := blocks[i].(map[string]any)
					if block["type"] == "text" {
						text, _ = block["text"].(string)
						break
					}
				}
			}
		}
		return text, tools, nil
	}

	var text strings.Builder
	tools, complete := false, false
	var finalText *string
	var data []string
	decode := func() error {
		if len(data) == 0 {
			return nil
		}
		payload := strings.Join(data, "\n")
		data = nil
		if payload == "[DONE]" {
			complete = true
			return nil
		}
		var packet map[string]any
		if err := json.Unmarshal([]byte(payload), &packet); err != nil {
			return err
		}
		switch packet["type"] {
		case "message_start":
			message, _ := packet["message"].(map[string]any)
			part, called, _ := completionText(message)
			text.WriteString(part)
			tools = tools || called
		case "content_block_start":
			block, _ := packet["content_block"].(map[string]any)
			if response.Endpoint == "/api/v1/messages" && block["type"] == "text" {
				text.Reset()
			}
			part, called := contentText([]any{packet["content_block"]})
			text.WriteString(part)
			tools = tools || called
		case "content_block_delta":
			delta, _ := packet["delta"].(map[string]any)
			if delta["type"] == "text_delta" {
				part, _ := delta["text"].(string)
				text.WriteString(part)
			}
		case "message_stop":
			complete = true
		case "response.output_text.delta":
			part, _ := packet["delta"].(string)
			text.WriteString(part)
		case "response.output_item.added":
			item, _ := packet["item"].(map[string]any)
			tools = tools || item["type"] == "function_call"
		case "response.completed":
			message, _ := packet["response"].(map[string]any)
			part, called, _ := completionText(message)
			finalText = &part
			tools = tools || called
			complete = true
		default:
			part, called, _ := completionText(packet)
			text.WriteString(part)
			tools = tools || called
			if choices, ok := packet["choices"].([]any); ok && len(choices) > 0 {
				choice, _ := choices[0].(map[string]any)
				complete = complete || choice["finish_reason"] != nil
			}
		}
		return nil
	}
	for _, line := range strings.Split(response.Body, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			if err := decode(); err != nil {
				return "", false, err
			}
		} else if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if err := decode(); err != nil {
		return "", false, err
	}
	if !complete {
		return "", false, fmt.Errorf("LLM stream ended without a completion event")
	}
	if finalText != nil {
		return *finalText, tools, nil
	}
	return text.String(), tools, nil
}
