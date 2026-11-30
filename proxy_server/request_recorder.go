package proxy_server

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"
)

// RequestRecorder keeps a copy of every request body that reaches the proxy.
type RequestRecorder struct {
	mutex              sync.Mutex
	requestBodies      []string
	modelRequestBodies []string
	modelRequestTimes  []int64
	modelResponses     []*recordingResponseBody
}

// WrapHandler copies each request body before passing the request on. The body
// is a single-use reader, so it has to be replaced with one over the same bytes
// or there's nothing left for the proxy to forward.
func (r *RequestRecorder) WrapHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		arrivalTime := time.Now().UnixNano()
		if request.Body != nil {
			if requestBodyBytes, err := io.ReadAll(request.Body); err == nil {
				request.Body = io.NopCloser(bytes.NewBuffer(requestBodyBytes))
				body := string(requestBodyBytes)
				r.appendRequestBody(body, isModelRequest(request), arrivalTime)
				request = request.WithContext(context.WithValue(request.Context(), recordedBodyKey{}, body))
			}
		}

		next.ServeHTTP(writer, request)
	})
}

func isModelRequest(request *http.Request) bool {
	if request.Method == http.MethodPost {
		switch request.URL.Path {
		case "/api/v1/chat/completions", "/api/v1/responses", "/api/v1/messages":
			return true
		}
	}
	return false
}

// RequestBodies returns the bodies recorded so far, oldest first.
func (r *RequestRecorder) RequestBodies() []string {
	r.mutex.Lock()
	defer r.mutex.Unlock()

	return slices.Clone(r.requestBodies)
}

// ModelRequestBodies excludes HTTP probes and other non-generation requests.
// Invalid bodies on model endpoints are retained for stage assertions to reject.
func (r *RequestRecorder) ModelRequestBodies() []string {
	r.mutex.Lock()
	defer r.mutex.Unlock()

	return slices.Clone(r.modelRequestBodies)
}

// ModelRequestTimes pairs each model body with its arrival time at the proxy.
func (r *RequestRecorder) ModelRequestTimes() []int64 {
	r.mutex.Lock()
	defer r.mutex.Unlock()

	return slices.Clone(r.modelRequestTimes)
}

func (r *RequestRecorder) appendRequestBody(requestBody string, modelRequest bool, arrivalTime int64) {
	r.mutex.Lock()
	defer r.mutex.Unlock()

	r.requestBodies = append(r.requestBodies, requestBody)
	if modelRequest {
		r.modelRequestBodies = append(r.modelRequestBodies, requestBody)
		r.modelRequestTimes = append(r.modelRequestTimes, arrivalTime)
	}
}
