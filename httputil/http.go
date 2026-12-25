package httputil

import (
	"admission/customerrors"
	"bytes"
	"context"
	"io"
	"net/http"
	"time"
)

var httpClient = &http.Client{
	Timeout: 10 * time.Second,
}

const maxResponseBodyBytes = 64 * 1024

// Get performs an HTTP GET request with a timeout.
func Get(ctx context.Context, url string) (int, string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return -1, "", err
	}
	response, err := httpClient.Do(request)
	if err != nil {
		return -1, "", customerrors.Wrap(http.StatusInternalServerError, err, "Cannot call HTTP GET API of the remote service")
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBodyBytes))
	if err != nil {
		return response.StatusCode, "", customerrors.Wrap(http.StatusInternalServerError, err, "Cannot read HTTP GET response body")
	}
	return response.StatusCode, string(body), nil
}

// Post performs an HTTP POST request with a timeout.
func Post(ctx context.Context, url string, payloadJSON []byte) (int, string, error) {
	payloadBody := bytes.NewBuffer(payloadJSON)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, payloadBody)
	if err != nil {
		return -1, "", err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := httpClient.Do(request)
	if err != nil {
		return -1, "", customerrors.Wrap(http.StatusInternalServerError, err, "Cannot call HTTP POST API of the remote service")
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBodyBytes))
	if err != nil {
		return response.StatusCode, "", customerrors.Wrap(http.StatusInternalServerError, err, "Cannot read HTTP POST response body")
	}
	return response.StatusCode, string(body), nil
}
