package proxy_server

import (
	"bytes"
	"io"
	"net/http"
	"slices"
	"sync"
)

type recordedBodyKey struct{}

// ModelResponse contains received response bytes and the original model request.
type ModelResponse struct {
	RequestBody     string
	Endpoint        string
	ContentType     string
	ContentEncoding string
	Body            string
}

func (r *RequestRecorder) ModelResponses() []ModelResponse {
	r.mutex.Lock()
	recordings := slices.Clone(r.modelResponses)
	r.mutex.Unlock()
	responses := make([]ModelResponse, 0, len(recordings))
	for _, recording := range recordings {
		recording.mutex.Lock()
		response := recording.response
		response.Body = recording.buffer.String()
		recording.mutex.Unlock()
		responses = append(responses, response)
	}
	return responses
}

type responseRecordingTransport struct {
	base     http.RoundTripper
	recorder *RequestRecorder
}

func (t *responseRecordingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(request)
	if err != nil || !isModelRequest(request) || response.StatusCode < 200 || response.StatusCode >= 300 || response.Body == nil {
		return response, err
	}
	body, _ := request.Context().Value(recordedBodyKey{}).(string)
	record := ModelResponse{RequestBody: body, Endpoint: request.URL.Path, ContentType: response.Header.Get("Content-Type"), ContentEncoding: response.Header.Get("Content-Encoding")}
	recording := &recordingResponseBody{ReadCloser: response.Body, response: record}
	t.recorder.mutex.Lock()
	t.recorder.modelResponses = append(t.recorder.modelResponses, recording)
	t.recorder.mutex.Unlock()
	response.Body = recording
	return response, nil
}

// Capture each chunk before forwarding it. A client may close an SSE connection
// as soon as it sees a completion event, without waiting for the HTTP EOF.
// Assertions validate completion from the captured JSON or SSE protocol.
type recordingResponseBody struct {
	io.ReadCloser
	mutex    sync.Mutex
	buffer   bytes.Buffer
	response ModelResponse
}

func (b *recordingResponseBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.mutex.Lock()
	b.buffer.Write(p[:n])
	b.mutex.Unlock()
	return n, err
}
