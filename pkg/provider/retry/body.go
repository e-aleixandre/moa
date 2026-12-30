package retry

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
)

var (
	errRequestBodyReleased = errors.New("retry: request body already released")
	errRequestBodyClosed   = errors.New("retry: read on closed request body")
)

// RequestBody holds a serialized HTTP request payload so net/http can set an
// exact ContentLength and replay the body via GetBody (HTTP/2 GOAWAY or
// REFUSED_STREAM, closed idle keep-alive connections, 307/308 redirects, and
// retry.Do attempts) until response headers arrive.
//
// Calling Release once final response headers have arrived drops RequestBody's
// reference to the slice, while any reader currently in use by a background
// transport goroutine keeps its own slice reference until it finishes reading
// to EOF or is closed. That avoids retaining multi-megabyte base64 bodies for
// the duration of an SSE stream without racing late transport reads.
type RequestBody struct {
	mu       sync.Mutex
	data     []byte
	size     int64
	released bool
}

// NewRequestBody wraps data for one logical HTTP request (including transport
// and policy retries).
func NewRequestBody(data []byte) *RequestBody {
	return &RequestBody{
		data: data,
		size: int64(len(data)),
	}
}

// NewRequest builds an *http.Request with ContentLength, Body, and GetBody
// backed by b.
func (b *RequestBody) NewRequest(ctx context.Context, method, url string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, err
	}
	if b.size == 0 {
		req.ContentLength = 0
		req.Body = http.NoBody
		req.GetBody = func() (io.ReadCloser, error) { return http.NoBody, nil }
		return req, nil
	}
	body, err := b.GetBody()
	if err != nil {
		return nil, err
	}
	req.ContentLength = b.size
	req.Body = body
	req.GetBody = b.GetBody
	return req, nil
}

// GetBody returns a fresh io.ReadCloser positioned at byte 0 of the payload.
func (b *RequestBody) GetBody() (io.ReadCloser, error) {
	if b.size == 0 {
		return http.NoBody, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.released {
		return nil, errRequestBodyReleased
	}
	return &bodyReader{data: b.data}, nil
}

// Release drops RequestBody's reference to the serialized payload. Active
// readers already handed to net/http remain readable until EOF or Close.
func (b *RequestBody) Release() {
	b.mu.Lock()
	b.data = nil
	b.released = true
	b.mu.Unlock()
}

type bodyReader struct {
	mu     sync.Mutex
	data   []byte
	off    int
	closed bool
}

func (r *bodyReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return 0, errRequestBodyClosed
	}
	if r.off >= len(r.data) {
		r.data = nil
		return 0, io.EOF
	}
	n := copy(p, r.data[r.off:])
	r.off += n
	if r.off >= len(r.data) {
		r.data = nil
		return n, io.EOF
	}
	return n, nil
}

func (r *bodyReader) Close() error {
	r.mu.Lock()
	r.closed = true
	r.data = nil
	r.mu.Unlock()
	return nil
}
