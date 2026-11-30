package internal

import (
	"encoding/json"
	"fmt"

	"github.com/codecrafters-io/claude-code-tester/internal/assertions/request_assertion"
	"github.com/codecrafters-io/claude-code-tester/proxy_server"
)

// readToolChoice requests a real Read call until its result reaches the model,
// then allows normal follow-up actions to finish the task or recover from errors.
// SDK retries keep the same choice. A text-only case always disables tools.
func readToolChoice(requireRead bool) proxy_server.RequestTransform {
	return func(endpoint string, body []byte) ([]byte, error) {
		var request map[string]json.RawMessage
		if err := json.Unmarshal(body, &request); err != nil {
			return nil, err
		}
		if request == nil {
			return nil, fmt.Errorf("Expected a JSON object for the LLM request")
		}
		mode := "none"
		if requireRead {
			mode = "auto"
		}
		choice := any(mode)
		if endpoint == "/api/v1/messages" {
			choice = map[string]any{"type": mode}
		}
		if requireRead && !hasToolResult(request) {
			name, err := request_assertion.ReadToolName(string(body))
			if err != nil {
				return nil, err
			}
			switch endpoint {
			case "/api/v1/messages":
				choice = map[string]any{"type": "tool", "name": name, "disable_parallel_tool_use": true}
				// Manual extended thinking cannot be combined with a forced tool.
				if request["thinking"] != nil {
					request["thinking"] = json.RawMessage(`{"type":"disabled"}`)
				}
			case "/api/v1/responses":
				choice = map[string]any{"type": "function", "name": name}
				request["parallel_tool_calls"] = json.RawMessage(`false`)
			default:
				choice = map[string]any{"type": "function", "function": map[string]string{"name": name}}
				request["parallel_tool_calls"] = json.RawMessage(`false`)
			}
		}
		encodedChoice, err := json.Marshal(choice)
		if err != nil {
			return nil, err
		}
		request["tool_choice"] = encodedChoice
		return json.Marshal(request)
	}
}

func hasToolResult(request map[string]json.RawMessage) bool {
	for _, field := range []string{"messages", "input"} {
		var history []struct {
			Role    string          `json:"role"`
			Type    string          `json:"type"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(request[field], &history) != nil {
			continue
		}
		for _, message := range history {
			if message.Role == "tool" || message.Type == "function_call_output" {
				return true
			}
			var blocks []struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(message.Content, &blocks) == nil {
				for _, block := range blocks {
					if block.Type == "tool_result" {
						return true
					}
				}
			}
		}
	}
	return false
}
