package proxy_server

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
)

// RequestTransform changes a request body for a specific live-model test.
type RequestTransform func(endpoint string, body []byte) ([]byte, error)

type requestTransformTransport struct {
	base      http.RoundTripper
	transform RequestTransform
}

func (t *requestTransformTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method != http.MethodPost || request.Body == nil {
		return t.base.RoundTrip(request)
	}
	body, err := io.ReadAll(request.Body)
	request.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("read request for stage controls: %w", err)
	}
	body, err = t.transform(request.URL.Path, body)
	if err != nil {
		return nil, fmt.Errorf("apply stage controls: %w", err)
	}

	request = request.Clone(request.Context())
	request.Body = io.NopCloser(bytes.NewReader(body))
	request.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(body)), nil
	}
	request.ContentLength = int64(len(body))
	request.TransferEncoding = nil
	request.Header.Del("Content-Length")
	return t.base.RoundTrip(request)
}
