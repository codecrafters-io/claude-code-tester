package proxy_server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type readTrackingBody struct {
	reader *strings.Reader
	reads  int
	closed bool
}

func (b *readTrackingBody) Read(p []byte) (int, error) { b.reads++; return b.reader.Read(p) }
func (b *readTrackingBody) Close() error               { b.closed = true; return nil }

// Each streamed chunk is captured before forwarding, without waiting for the stream to end.
func TestResponseRecorderPreservesStreaming(t *testing.T) {
	// Arrange
	recorder := &RequestRecorder{}
	const wire = "data: {\"type\":\"message_stop\"}\n\n"
	body := &readTrackingBody{reader: strings.NewReader(wire)}
	transport := &responseRecordingTransport{recorder: recorder, base: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: body}, nil
	})}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/messages", strings.NewReader(`{}`))
	request = request.WithContext(context.WithValue(request.Context(), recordedBodyKey{}, `{"messages":[]}`))

	// Act
	response, err := transport.RoundTrip(request)
	require.NoError(t, err)
	require.Zero(t, body.reads)
	first := make([]byte, 5)
	_, err = io.ReadFull(response.Body, first)
	require.NoError(t, err)
	partial := recorder.ModelResponses()
	rest, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())

	// Assert
	require.Equal(t, wire, string(first)+string(rest))
	require.True(t, body.closed)
	require.Equal(t, string(first), partial[0].Body)
	require.Equal(t, wire, recorder.ModelResponses()[0].Body)
	require.Equal(t, `{"messages":[]}`, recorder.ModelResponses()[0].RequestBody)
	partial[0].Body = "changed"
	require.Equal(t, wire, recorder.ModelResponses()[0].Body)
}

// Failed requests and non-model endpoints cannot supply a passing model reply.
func TestResponseRecorderExcludesUnsuccessfulModelReplies(t *testing.T) {
	// Arrange
	for _, tc := range []struct {
		path   string
		status int
	}{{"/api/v1/messages", 400}, {"/api/v1/messages", 503}, {"/api/v1/models", 200}} {
		t.Run(tc.path+http.StatusText(tc.status), func(t *testing.T) {
			recorder := &RequestRecorder{}
			transport := &responseRecordingTransport{recorder: recorder, base: roundTripperFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":"failed"}`))}, nil
			})}
			request := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(`{}`))

			// Act
			response, err := transport.RoundTrip(request)
			require.NoError(t, err)
			_, err = io.ReadAll(response.Body)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())

			// Assert
			require.Empty(t, recorder.ModelResponses())
		})
	}
}
