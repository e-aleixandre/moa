package voice

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

type trackingReadCloser struct {
	io.Reader
	closed atomic.Bool
}

func (t *trackingReadCloser) Close() error {
	t.closed.Store(true)
	return nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDialWS_ClosesResponseBodyOnNon101(t *testing.T) {
	body := &trackingReadCloser{Reader: strings.NewReader("unauthorized")}
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusUnauthorized,
				Status:     "401 Unauthorized",
				Header:     make(http.Header),
				Body:       body,
				Request:    r,
			}, nil
		}),
	}

	_, err := dialWS(context.Background(), client, "wss://example.invalid/realtime", http.Header{})
	if err == nil {
		t.Fatal("expected error on 401 handshake")
	}
	if !body.closed.Load() {
		t.Fatal("expected dialWS to close response body on non-101 HTTP response")
	}
}
