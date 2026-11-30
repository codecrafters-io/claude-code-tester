package proxy_server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Recording consumes the body, so the two halves of this test are inseparable:
// capturing the bytes is worthless if the proxy can no longer forward them.
func TestRequestRecorderRecordsBodiesAndLeavesThemReadable(t *testing.T) {
	recorder := &RequestRecorder{}

	forwardedBodies := []string{}

	handler := recorder.WrapHandler(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		forwardedBody, err := io.ReadAll(request.Body)
		assert.NoError(t, err)

		forwardedBodies = append(forwardedBodies, string(forwardedBody))
	}))

	for _, requestBody := range []string{"first", "second"} {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", strings.NewReader(requestBody))
		handler.ServeHTTP(httptest.NewRecorder(), request)
	}

	assert.Equal(t, []string{"first", "second"}, recorder.RequestBodies())
	assert.Equal(t, []string{"first", "second"}, forwardedBodies)
}

// Stages read the recording after the program has exited, so a caller mutating
// the returned slice must not be able to corrupt a later read.
func TestRequestRecorderReturnsACopy(t *testing.T) {
	recorder := &RequestRecorder{}
	recorder.appendRequestBody("first", true, 1)

	recorder.RequestBodies()[0] = "mutated"
	recorder.ModelRequestBodies()[0] = "mutated"
	recorder.ModelRequestTimes()[0] = 0

	assert.Equal(t, []string{"first"}, recorder.RequestBodies())
	assert.Equal(t, []string{"first"}, recorder.ModelRequestBodies())
	assert.Positive(t, recorder.ModelRequestTimes()[0])
}

func TestRequestRecorderStartsEmpty(t *testing.T) {
	assert.Empty(t, (&RequestRecorder{}).RequestBodies())
}

// Only POSTs to model-generation endpoints participate in model schema checks.
func TestRequestRecorderSeparatesModelRequestsFromProbes(t *testing.T) {
	// Arrange
	recorder := &RequestRecorder{}
	handler := recorder.WrapHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	requests := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/v1/messages", ""},
		{http.MethodPost, "/api/v1/messages/count_tokens", `{"messages":[]}`},
		{http.MethodPost, "/api/v1/chat/completions", `{"tools":[]}`},
		{http.MethodPost, "/api/v1/responses", `{"input":"hello"}`},
		{http.MethodPost, "/api/v1/messages", "not-json"},
	}

	// Act
	for _, request := range requests {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(request.method, request.path, strings.NewReader(request.body)))
	}

	// Assert
	assert.Equal(t, []string{"", `{"messages":[]}`, `{"tools":[]}`, `{"input":"hello"}`, "not-json"}, recorder.RequestBodies())
	assert.Equal(t, []string{`{"tools":[]}`, `{"input":"hello"}`, "not-json"}, recorder.ModelRequestBodies())
	assert.Len(t, recorder.ModelRequestTimes(), 3)
}
