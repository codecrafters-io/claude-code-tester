package internal

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

const md6ReadSchema = `{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`

// Each supported API requests the advertised Read tool and then permits normal follow-ups.
func TestReadToolChoiceRequestsInitialRead(t *testing.T) {
	// Arrange
	cases := map[string]struct {
		endpoint       string
		body           string
		choice         string
		followupChoice string
		followup       string
	}{
		"chat completions": {
			"/api/v1/chat/completions",
			`{"model":"anthropic/claude-haiku-4.5","messages":[{"role":"user","content":"read apple.py"}],"tools":[{"type":"function","function":{"name":"read_file","description":"Read a file","parameters":` + md6ReadSchema + `}}],"stream":true}`,
			`{"type":"function","function":{"name":"read_file"}}`, `"auto"`,
			`{"messages":[{"role":"tool","tool_call_id":"read","content":"file contents"}]}`,
		},
		"responses": {
			"/api/v1/responses",
			`{"model":"anthropic/claude-haiku-4.5","input":"read apple.py","tools":[{"type":"function","name":"ReadFile","description":"Read a file","parameters":` + md6ReadSchema + `}],"stream":true}`,
			`{"type":"function","name":"ReadFile"}`, `"auto"`,
			`{"input":[{"type":"function_call_output","call_id":"read","output":"file contents"}]}`,
		},
		"anthropic messages": {
			"/api/v1/messages",
			`{"model":"anthropic/claude-haiku-4.5","messages":[{"role":"user","content":"read apple.py"}],"tools":[{"name":"load_source","description":"Read a file","input_schema":` + md6ReadSchema + `}],"stream":true,"thinking":{"type":"enabled","budget_tokens":1024}}`,
			`{"type":"tool","name":"load_source","disable_parallel_tool_use":true}`, `{"type":"auto"}`,
			`{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"read","content":"file contents"}]}]}`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			transform := readToolChoice(true)

			// Act
			first, firstErr := transform(tc.endpoint, []byte(tc.body))
			retry, retryErr := transform(tc.endpoint, []byte(tc.body))
			second, secondErr := transform(tc.endpoint, []byte(tc.followup))

			// Assert
			require.NoError(t, firstErr)
			require.NoError(t, secondErr)
			require.NoError(t, retryErr)
			require.JSONEq(t, string(first), string(retry))
			var original, requested, followup map[string]json.RawMessage
			require.NoError(t, json.Unmarshal([]byte(tc.body), &original))
			require.NoError(t, json.Unmarshal(first, &requested))
			require.NoError(t, json.Unmarshal(second, &followup))
			require.JSONEq(t, tc.choice, string(requested["tool_choice"]))
			require.JSONEq(t, tc.followupChoice, string(followup["tool_choice"]))
			for _, field := range []string{"model", "messages", "input", "tools", "stream"} {
				if original[field] != nil {
					require.JSONEq(t, string(original[field]), string(requested[field]), field)
				}
			}
			if tc.endpoint == "/api/v1/messages" {
				require.JSONEq(t, `{"type":"disabled"}`, string(requested["thinking"]))
			} else {
				require.Equal(t, "false", string(requested["parallel_tool_calls"]))
			}
		})
	}
}

// The text case disables tool calls even when the learner asks to use a tool.
func TestReadToolChoiceDisablesToolsForText(t *testing.T) {
	// Arrange
	for _, endpoint := range []string{"/api/v1/chat/completions", "/api/v1/responses", "/api/v1/messages"} {
		t.Run(endpoint, func(t *testing.T) {
			transform := readToolChoice(false)

			// Act
			body, err := transform(endpoint, []byte(`{"model":"anthropic/claude-haiku-4.5","tool_choice":"required","stream":true}`))

			// Assert
			require.NoError(t, err)
			var request map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(body, &request))
			if endpoint == "/api/v1/messages" {
				require.JSONEq(t, `{"type":"none"}`, string(request["tool_choice"]))
			} else {
				require.Equal(t, `"none"`, string(request["tool_choice"]))
			}
			require.Equal(t, "true", string(request["stream"]))
		})
	}
}

// An invalid schema is rejected without consuming the forced Read request.
func TestReadToolChoiceRejectsMissingReadTool(t *testing.T) {
	// Arrange
	transform := readToolChoice(true)
	body := `{"tools":[{"type":"function","function":{"name":"read","description":"Read a file","parameters":` + md6ReadSchema + `}}]}`

	// Act
	_, err := transform("/api/v1/chat/completions", []byte(`{"tools":[]}`))
	valid, validErr := transform("/api/v1/chat/completions", []byte(body))

	// Assert
	require.ErrorContains(t, err, "include a Read function")
	require.NoError(t, validErr)
	require.Contains(t, string(valid), `"function":{"name":"read"}`)
}

// Invalid JSON bodies fail cleanly instead of panicking in the text-only case.
func TestReadToolChoiceRejectsNonObjectRequests(t *testing.T) {
	// Arrange
	for _, body := range []string{"null", "[]", "{"} {
		t.Run(body, func(t *testing.T) {
			transform := readToolChoice(false)

			// Act
			_, err := transform("/api/v1/chat/completions", []byte(body))

			// Assert
			require.Error(t, err)
		})
	}
}
