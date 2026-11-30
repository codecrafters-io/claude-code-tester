package proxy_server

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Stage controls alter the forwarded request while the recording retains the learner's original body.
func TestProxyRequestTransformPreservesRecordingAndResponse(t *testing.T) {
	// Arrange
	t.Setenv("CODECRAFTERS_SECRET_OPENROUTER_API_KEY", "test-key")
	originalTransport := http.DefaultTransport
	defer func() { http.DefaultTransport = originalTransport }()
	const originalBody = `{"model":"anthropic/claude-haiku-4.5","stream":true}`
	const transformedBody = `{"model":"anthropic/claude-haiku-4.5","stream":true,"tool_choice":"none"}`
	const responseBody = "data: {\"text\":\"live reply\"}\n\ndata: [DONE]\n\n"
	http.DefaultTransport = roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(request.Body)
		require.NoError(t, err)
		require.Equal(t, transformedBody, string(body))
		require.EqualValues(t, len(transformedBody), request.ContentLength)
		require.Equal(t, "Bearer test-key", request.Header.Get("Authorization"))
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Upstream": {"preserved"}},
			Body:       io.NopCloser(strings.NewReader(responseBody)),
		}, nil
	})
	proxy, recorder := newProxyServerWithRequestTransform(func(endpoint string, body []byte) ([]byte, error) {
		require.Equal(t, "/api/v1/chat/completions", endpoint)
		require.Equal(t, originalBody, string(body))
		return []byte(transformedBody), nil
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", strings.NewReader(originalBody))
	writer := httptest.NewRecorder()

	// Act
	proxy.server.Handler.ServeHTTP(writer, request)

	// Assert
	require.Equal(t, http.StatusOK, writer.Code)
	require.Equal(t, responseBody, writer.Body.String())
	require.Equal(t, "preserved", writer.Header().Get("X-Upstream"))
	require.Equal(t, []string{originalBody}, recorder.RequestBodies())
}

// An empty upstream response is retried with the same controls rather than advancing to another case.
func TestRequestTransformRunsOnceAcrossUpstreamRetries(t *testing.T) {
	// Arrange
	transforms, attempts := 0, 0
	transport := &requestTransformTransport{
		transform: func(endpoint string, body []byte) ([]byte, error) {
			transforms++
			return []byte(`{"tool_choice":"required"}`), nil
		},
		base: &emptyResponseRetryTransport{base: roundTripperFunc(func(request *http.Request) (*http.Response, error) {
			attempts++
			body, err := io.ReadAll(request.Body)
			require.NoError(t, err)
			require.Equal(t, `{"tool_choice":"required"}`, string(body))
			response := " \n"
			if attempts == 2 {
				response = `{"choices":[]}`
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(response))}, nil
		})},
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", strings.NewReader(`{}`))

	// Act
	response, err := transport.RoundTrip(request)

	// Assert
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, 1, transforms)
	require.Equal(t, 2, attempts)
}

// A control error prevents a malformed request from being forwarded.
func TestRequestTransformFailureDoesNotReachUpstream(t *testing.T) {
	// Arrange
	transport := &requestTransformTransport{
		transform: func(string, []byte) ([]byte, error) { return nil, errors.New("missing Read schema") },
		base: roundTripperFunc(func(*http.Request) (*http.Response, error) {
			t.Fatal("invalid request reached upstream")
			return nil, nil
		}),
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", strings.NewReader(`{}`))

	// Act
	_, err := transport.RoundTrip(request)

	// Assert
	require.ErrorContains(t, err, "missing Read schema")
}
