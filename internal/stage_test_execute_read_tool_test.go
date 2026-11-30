package internal

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/codecrafters-io/tester-utils/executable"
	"github.com/codecrafters-io/tester-utils/logger"
	"github.com/codecrafters-io/tester-utils/random"
	"github.com/codecrafters-io/tester-utils/test_case_harness"
	"github.com/stretchr/testify/require"
)

// The stage accepts a single-call implementation and rejects broken Read or text handling.
func TestExecuteReadToolInteraction(t *testing.T) {
	// Arrange
	cases := map[string]struct {
		behavior  string
		wantError string
		requests  int
	}{
		"single call":                           {"", "", 2},
		"complete agent loop":                   {"agent_loop", "", 3},
		"agent loop recovers from a read error": {"recover_read_error", "", 4},
		"SDK retry retains forced Read":         {"sdk_retry", "", 3},
		"first of multiple calls":               {"multiple_calls", "", 2},
		"empty tool_calls falls back to text":   {"empty_tool_calls", "", 2},
		"model varies its text response":        {"varied_text", "", 2},
		"file_path argument alias":              {"file_path", "", 2},
		"hardcoded greeting":                    {"hardcoded", "Expected", 1},
		"prints tool-call preamble":             {"preamble", "Expected", 1},
		"labels file output":                    {"labels", "Expected", 1},
		"omits part of the file":                {"truncated", "Expected", 1},
		"nonzero exit":                          {"nonzero_exit", "exit code 0, got 4", 1},
		"missing Read schema":                   {"missing_schema", "include a Read function", 0},
		"reads without an LLM request":          {"skip_read_request", "no requests reached the LLM", 0},
		"ignores text response":                 {"ignore_text", "Expected stdout to match", 2},
		"always prints the file":                {"always_file", "Expected stdout to match", 2},
		"skips text LLM request":                {"skip_text_request", "text-only prompt to reach the LLM", 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CODECRAFTERS_SECRET_OPENROUTER_API_KEY", "test-upstream-key")
			t.Setenv("OPENROUTER_BASE_URL", "http://localhost:10000/api/v1")
			t.Setenv("MD6_TEST_BEHAVIOR", tc.behavior)
			random.Init()
			programPath := filepath.Join(t.TempDir(), "your_program.sh")
			require.NoError(t, os.WriteFile(programPath, []byte(md6TestProgram), 0755))
			harness := &test_case_harness.TestCaseHarness{
				Logger:     logger.GetQuietLogger(""),
				Executable: executable.NewExecutable(programPath),
			}
			defer harness.RunTeardownFuncs()
			requests := make(chan string, 8)
			originalTransport := http.DefaultTransport
			http.DefaultTransport = aq1UpstreamTransport(func(request *http.Request) (*http.Response, error) {
				if request.URL.String() != "https://openrouter.ai/api/v1/chat/completions" || request.Header.Get("Authorization") != "Bearer test-upstream-key" {
					return nil, fmt.Errorf("unexpected upstream request: %s", request.URL)
				}
				body, err := io.ReadAll(request.Body)
				if err != nil {
					return nil, err
				}
				select {
				case requests <- string(body):
				default:
					return nil, fmt.Errorf("too many model requests")
				}
				var payload struct {
					ToolChoice json.RawMessage `json:"tool_choice"`
					Messages   []struct {
						Role    string `json:"role"`
						Content string `json:"content"`
					} `json:"messages"`
				}
				if err := json.Unmarshal(body, &payload); err != nil || len(payload.Messages) == 0 {
					return nil, fmt.Errorf("invalid model request: %s", body)
				}
				prompt := payload.Messages[0].Content
				message := map[string]any{"role": "assistant"}
				last := payload.Messages[len(payload.Messages)-1]
				recovering := string(payload.ToolChoice) == `"auto"` && strings.HasPrefix(last.Content, "Error reading file:")
				if !recovering && (string(payload.ToolChoice) == `"none"` || string(payload.ToolChoice) == `"auto"`) {
					if last.Role == "tool" {
						message["content"] = last.Content
					} else {
						token := regexp.MustCompile(`text-workspace-[a-z]+-\d+`).FindString(prompt)
						if token == "" {
							return nil, fmt.Errorf("read request was not forced to use Read")
						}
						message["content"] = "Here is the requested reply: " + token
						if tc.behavior == "varied_text" {
							message["content"] = strings.TrimPrefix(token, "text-")
						}
						if tc.behavior == "empty_tool_calls" {
							message["tool_calls"] = []any{}
						}
					}
				} else {
					var choice struct {
						Function struct {
							Name string `json:"name"`
						} `json:"function"`
					}
					if err := json.Unmarshal(payload.ToolChoice, &choice); !recovering && (err != nil || choice.Function.Name != "read_file") {
						return nil, fmt.Errorf("Read tool was not selected: %s", payload.ToolChoice)
					}
					path := regexp.MustCompile(`[a-z]+\.py`).FindString(prompt)
					if tc.behavior == "recover_read_error" && !recovering {
						path = "missing.py"
					}
					parameter := "path"
					if tc.behavior == "file_path" {
						parameter = "file_path"
					}
					arguments, _ := json.Marshal(map[string]string{parameter: "./" + path})
					call := map[string]any{"id": fmt.Sprintf("call_read_%d", len(payload.Messages)), "type": "function", "function": map[string]string{"name": "read_file", "arguments": string(arguments)}}
					calls := []any{call}
					if tc.behavior == "multiple_calls" {
						calls = append(calls, map[string]any{"id": "ignored", "type": "function", "function": map[string]string{"name": "read_file", "arguments": `{"path":"missing.py"}`}})
					}
					message["content"] = "I will read the file."
					message["tool_calls"] = calls
				}
				response, err := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": message}}})
				if err != nil {
					return nil, err
				}
				statusCode := http.StatusOK
				if tc.behavior == "sdk_retry" && len(requests) == 1 {
					statusCode = http.StatusTooManyRequests
				}
				return &http.Response{StatusCode: statusCode, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(response)))}, nil
			})
			defer func() { http.DefaultTransport = originalTransport }()

			// Act
			err := testExecuteReadTool(harness)

			// Assert
			if tc.wantError == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantError)
			}
			require.Len(t, requests, tc.requests)
		})
	}
}

const md6TestProgram = `#!/usr/bin/env python3
import glob
import json
import os
import re
import sys
import urllib.error
import urllib.request

behavior = os.environ["MD6_TEST_BEHAVIOR"]
prompt = sys.argv[2]
is_text = "text-workspace-" in prompt
if behavior == "skip_read_request" or (is_text and behavior == "skip_text_request"):
    if is_text:
        print(re.search(r"text-workspace-[a-z]+-\d+", prompt).group())
    else:
        print(open(glob.glob("*.py")[0]).read())
    sys.exit(0)

parameter = "file_path" if behavior == "file_path" else "path"
tools = [{"type": "function", "function": {
    "name": "read_file", "description": "Read a file",
    "parameters": {"type": "object", "properties": {parameter: {"type": "string"}}, "required": [parameter]},
}}]
messages = [{"role": "user", "content": prompt}]
while True:
    payload = {"model": "anthropic/claude-haiku-4.5", "messages": messages,
               "tools": [] if behavior == "missing_schema" else tools}
    request = urllib.request.Request(
        os.environ["OPENROUTER_BASE_URL"] + "/chat/completions",
        data=json.dumps(payload).encode(), headers={"Content-Type": "application/json"},
    )
    try:
        with urllib.request.urlopen(request) as response:
            message = json.load(response)["choices"][0]["message"]
    except urllib.error.HTTPError as error:
        if behavior == "sdk_retry" and error.code == 429:
            continue
        raise
    if message.get("tool_calls"):
        call = message["tool_calls"][0]
        arguments = json.loads(call["function"]["arguments"])
        try:
            content = open(arguments[parameter]).read()
        except OSError as error:
            if behavior != "recover_read_error":
                raise
            content = "Error reading file: " + str(error)
        if behavior in ("agent_loop", "recover_read_error"):
            messages.extend([message, {"role": "tool", "tool_call_id": call["id"], "content": content}])
            continue
        if behavior == "hardcoded":
            content = content.splitlines()[0]
        elif behavior == "truncated":
            content = content[:-1]
        elif behavior == "labels":
            content = "File contents: " + content
        elif behavior == "preamble":
            content = message["content"] + content
    else:
        content = message["content"]
        if is_text and behavior == "ignore_text":
            content = ""
        elif is_text and behavior == "always_file":
            content = open(glob.glob("*.py")[0]).read()
    print(content)
    sys.exit(4 if behavior == "nonzero_exit" else 0)
`
