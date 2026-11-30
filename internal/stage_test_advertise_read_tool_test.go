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

type aq1UpstreamTransport func(*http.Request) (*http.Response, error)

func (f aq1UpstreamTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

// The stage forwards a real HTTP exchange and grades the schema independently of the model's wording.
func TestAdvertiseReadToolInteraction(t *testing.T) {
	// Arrange
	cases := map[string]struct {
		behavior  string
		wantError string
	}{
		"valid schema and response":                {},
		"HTTP probe before model request":          {"http_probe", ""},
		"HTTP probe without model request":         {"http_probe_only", "no requests reached the LLM"},
		"missing tools despite correct response":   {"missing_tools", "include a Read function"},
		"optional path despite correct response":   {"optional_path", "require a string file path"},
		"schema error survives upstream rejection": {"rejected_schema", "require a string file path"},
		"hardcoded positive number":                {"wrong_stdout", "Expected stdout to match"},
		"ignores the model response":               {"empty_stdout", "Expected stdout to match"},
		"never contacts the model":                 {"no_request", "no requests reached the LLM"},
		"nonzero exit":                             {"nonzero_exit", "exit code 0, got 4"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CODECRAFTERS_SECRET_OPENROUTER_API_KEY", "test-upstream-key")
			t.Setenv("OPENROUTER_BASE_URL", "http://localhost:10000/api/v1")
			t.Setenv("AQ1_TEST_BEHAVIOR", tc.behavior)
			random.Init()
			programPath := filepath.Join(t.TempDir(), "your_program.sh")
			require.NoError(t, os.WriteFile(programPath, []byte(aq1TestProgram), 0755))
			harness := &test_case_harness.TestCaseHarness{
				Logger:     logger.GetQuietLogger(""),
				Executable: executable.NewExecutable(programPath),
			}
			defer harness.RunTeardownFuncs()
			requests := make(chan string, 1)
			originalTransport := http.DefaultTransport
			http.DefaultTransport = aq1UpstreamTransport(func(request *http.Request) (*http.Response, error) {
				if request.URL.String() != "https://openrouter.ai/api/v1/chat/completions" || request.Header.Get("Authorization") != "Bearer test-upstream-key" {
					return nil, fmt.Errorf("unexpected upstream request: %s", request.URL)
				}
				body, err := io.ReadAll(request.Body)
				if err != nil {
					return nil, err
				}
				requests <- string(body)
				token := regexp.MustCompile(`workspace-[a-z]+-\d+`).FindString(string(body))
				responseBody, err := json.Marshal(map[string]any{
					"choices": []any{map[string]any{"message": map[string]string{"content": "Here is your token: " + token}}},
				})
				if err != nil {
					return nil, err
				}
				statusCode := http.StatusOK
				if tc.behavior == "rejected_schema" {
					statusCode = http.StatusBadRequest
				}
				return &http.Response{
					StatusCode: statusCode,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(string(responseBody))),
				}, nil
			})
			defer func() { http.DefaultTransport = originalTransport }()

			// Act
			err := testAdvertiseReadTool(harness)

			// Assert
			if tc.wantError == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantError)
			}
			if tc.behavior == "no_request" || tc.behavior == "http_probe_only" {
				require.Empty(t, requests)
			} else {
				require.Len(t, requests, 1)
				var forwarded struct {
					Model      string `json:"model"`
					ToolChoice string `json:"tool_choice"`
				}
				require.NoError(t, json.Unmarshal([]byte(<-requests), &forwarded))
				require.Equal(t, "anthropic/claude-haiku-4.5", forwarded.Model)
				require.Equal(t, "none", forwarded.ToolChoice)
			}
		})
	}
}

const aq1TestProgram = `#!/usr/bin/env python3
import json
import os
import re
import sys
import urllib.error
import urllib.request

behavior = os.environ["AQ1_TEST_BEHAVIOR"]
if behavior in ("http_probe", "http_probe_only"):
    probe = urllib.request.Request(os.environ["OPENROUTER_BASE_URL"] + "/models", method="GET")
    try:
        with urllib.request.urlopen(probe) as response:
            response.read()
    except urllib.error.HTTPError:
        pass
if behavior in ("no_request", "http_probe_only"):
    print(re.search(r"workspace-[a-z]+-\d+", sys.argv[2]).group())
    sys.exit(0)

schema = {
    "type": "object",
    "properties": {"path": {"type": "string"}},
    "required": ["path"],
}
if behavior in ("optional_path", "rejected_schema"):
    schema["required"] = []
tools = [{"type": "function", "function": {
    "name": "read_file", "description": "Read a file", "parameters": schema,
}}]
payload = {
    "model": "anthropic/claude-haiku-4.5",
    "messages": [{"role": "user", "content": sys.argv[2]}],
    "tools": [] if behavior == "missing_tools" else tools,
}
request = urllib.request.Request(
    os.environ["OPENROUTER_BASE_URL"] + "/chat/completions",
    data=json.dumps(payload).encode(),
    headers={"Content-Type": "application/json"},
)
with urllib.request.urlopen(request) as response:
    content = json.load(response)["choices"][0]["message"]["content"]
if behavior == "wrong_stdout":
    print("1")
elif behavior != "empty_stdout":
    print(content)
if behavior == "nonzero_exit":
    sys.exit(4)
`
