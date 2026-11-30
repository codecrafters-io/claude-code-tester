package string_assertion

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"testing"

	"github.com/codecrafters-io/claude-code-tester/proxy_server"
	"github.com/codecrafters-io/tester-utils/logger"
	"github.com/stretchr/testify/require"
)

// Text extraction follows the three supported API formats, including streaming replies.
func TestModelResponseText(t *testing.T) {
	// Arrange
	cases := map[string]struct {
		body   string
		stream bool
		tools  bool
	}{
		"chat JSON":               {`{"choices":[{"message":{"content":"different answer"}}]}`, false, false},
		"messages JSON":           {`{"content":[{"type":"text","text":"different answer"}]}`, false, false},
		"responses JSON":          {`{"output":[{"type":"message","content":[{"type":"output_text","text":"different answer"}]}]}`, false, false},
		"chat text blocks":        {`{"choices":[{"message":{"content":[{"type":"text","text":"different answer"}]}}]}`, false, false},
		"chat tool preamble":      {`{"choices":[{"message":{"content":"different answer","tool_calls":[{"id":"read"}]}}]}`, false, true},
		"messages tool preamble":  {`{"content":[{"type":"text","text":"different answer"},{"type":"tool_use","id":"read"}]}`, false, true},
		"responses tool preamble": {`{"output":[{"type":"message","content":[{"type":"output_text","text":"different answer"}]},{"type":"function_call","name":"Read"}]}`, false, true},
		"chat SSE":                {"data: {\"choices\":[{\"delta\":{\"content\":\"different \"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"answer\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", true, false},
		"messages SSE":            {"event: content_block_start\r\ndata: {\"type\":\"content_block_start\",\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\r\n\r\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"different answer\"}}\r\n\r\ndata: {\"type\":\"message_stop\"}\r\n\r\n", true, false},
		"responses SSE":           {"data: {\"type\":\"response.output_text.delta\",\"delta\":\"different answer\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"different answer\"}]}]}}\n\n", true, false},
		"streamed tool preamble":  {"data: {\"choices\":[{\"delta\":{\"content\":\"different answer\",\"tool_calls\":[{\"index\":0}]}}]}\n\ndata: [DONE]\n\n", true, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			response := proxy_server.ModelResponse{Body: tc.body, ContentType: "application/json"}
			if tc.stream {
				response.ContentType = "text/event-stream; charset=utf-8"
			}

			// Act
			text, tools, err := modelResponseText(response)

			// Assert
			require.NoError(t, err)
			require.Equal(t, "different answer", text)
			require.Equal(t, tc.tools, tools)
		})
	}
}

// Incomplete streams and malformed payloads cannot count as completed assistant replies.
func TestModelResponseTextRejectsIncompleteReplies(t *testing.T) {
	// Arrange
	for name, response := range map[string]proxy_server.ModelResponse{
		"truncated JSON": {Body: `{"choices":[`},
		"error response": {Body: `{"error":{"message":"unavailable"}}`},
		"unfinished SSE": {ContentType: "text/event-stream", Body: "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n"},
	} {
		t.Run(name, func(t *testing.T) {
			// Act
			_, _, err := modelResponseText(response)

			// Assert
			require.Error(t, err)
		})
	}
}

// Response decoding accepts the compression commonly negotiated by API clients.
func TestModelResponseTextDecodesCompression(t *testing.T) {
	// Arrange
	for _, encoding := range []string{"gzip", "deflate"} {
		t.Run(encoding, func(t *testing.T) {
			var buffer bytes.Buffer
			if encoding == "gzip" {
				writer := gzip.NewWriter(&buffer)
				_, err := writer.Write([]byte(`{"content":[{"type":"text","text":"actual reply"}]}`))
				require.NoError(t, err)
				require.NoError(t, writer.Close())
			} else {
				writer := zlib.NewWriter(&buffer)
				_, err := writer.Write([]byte(`{"content":[{"type":"text","text":"actual reply"}]}`))
				require.NoError(t, err)
				require.NoError(t, writer.Close())
			}
			response := proxy_server.ModelResponse{ContentEncoding: encoding, Body: buffer.String()}

			// Act
			text, tools, err := modelResponseText(response)

			// Assert
			require.NoError(t, err)
			require.Equal(t, "actual reply", text)
			require.False(t, tools)
		})
	}
}

type recordedResponses []proxy_server.ModelResponse

func (r recordedResponses) ModelResponses() []proxy_server.ModelResponse { return r }

// The program must relay the model's actual wording, even when it differs from the requested token.
func TestModelResponseAssertionChecksActualReply(t *testing.T) {
	// Arrange
	response := proxy_server.ModelResponse{RequestBody: `{"input":"requested-token"}`, Body: `{"choices":[{"message":{"content":"different reply\n"}}]}`}
	for _, actual := range []string{"different reply", "requested-token", "label: different reply", ""} {
		t.Run(actual, func(t *testing.T) {
			assertion := ModelResponseAssertion{Recorder: recordedResponses{response}, PromptMarker: "requested-token"}

			// Act
			err := assertion.Run(actual, logger.GetQuietLogger(""))

			// Assert
			if actual == "different reply" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

// A reply from another prompt cannot satisfy response handling for the current prompt.
func TestModelResponseAssertionRejectsUnrelatedReplies(t *testing.T) {
	// Arrange
	assertion := ModelResponseAssertion{
		Recorder:     recordedResponses{{RequestBody: `{"input":"other"}`, Body: `{"content":[{"type":"text","text":"same answer"}]}`}},
		PromptMarker: "current-token",
	}

	// Act
	err := assertion.Run("same answer", logger.GetQuietLogger(""))

	// Assert
	require.ErrorContains(t, err, "Expected a completed text response")
}

// The native CLI prints the last Anthropic text block, as verified through its real interface.
func TestModelResponseTextMatchesNativePrintMode(t *testing.T) {
	// Arrange
	for name, response := range map[string]proxy_server.ModelResponse{
		"JSON blocks":     {Endpoint: "/api/v1/messages", Body: `{"content":[{"type":"text","text":"first"},{"type":"text","text":"final"}]}`},
		"streamed blocks": {Endpoint: "/api/v1/messages", ContentType: "text/event-stream", Body: "data: {\"type\":\"content_block_start\",\"content_block\":{\"type\":\"text\",\"text\":\"first\"}}\n\ndata: {\"type\":\"content_block_start\",\"content_block\":{\"type\":\"text\",\"text\":\"final\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n"},
	} {
		t.Run(name, func(t *testing.T) {
			// Act
			text, tools, err := modelResponseText(response)

			// Assert
			require.NoError(t, err)
			require.False(t, tools)
			require.Equal(t, "final", text)
		})
	}
}

// Anthropic clients may print all text blocks or use the native CLI's final-block convention.
func TestModelResponseAssertionAcceptsSupportedAnthropicOutput(t *testing.T) {
	// Arrange
	response := proxy_server.ModelResponse{Endpoint: "/api/v1/messages", RequestBody: `{"input":"marker"}`, Body: `{"content":[{"type":"text","text":"first"},{"type":"text","text":"final"}]}`}
	for _, actual := range []string{"final", "firstfinal", "first"} {
		t.Run(actual, func(t *testing.T) {
			assertion := ModelResponseAssertion{Recorder: recordedResponses{response}, PromptMarker: "marker"}

			// Act
			err := assertion.Run(actual, logger.GetQuietLogger(""))

			// Assert
			if actual == "first" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
