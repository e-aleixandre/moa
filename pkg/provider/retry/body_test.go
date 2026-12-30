package retry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"
)

func makePayload(size int) ([]byte, [32]byte, weak.Pointer[byte]) {
	buf := make([]byte, size)
	for i := range buf {
		buf[i] = byte((i*31 + 7) & 0xff)
	}
	return buf, sha256.Sum256(buf), weak.Make(&buf[0])
}

func waitForWeakGC(t *testing.T, wp weak.Pointer[byte]) bool {
	t.Helper()
	for i := 0; i < 6; i++ {
		runtime.GC()
		if wp.Value() == nil {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return wp.Value() == nil
}

// startHTTP2ReleaseRequest runs build+Do+Release in its own stack frame so no
// caller stack slot accidentally retains payload or *http.Request while the
// SSE stream remains open.
func startHTTP2ReleaseRequest(
	t *testing.T,
	client *http.Client,
	url string,
	size int,
) (resp *http.Response, wantSum [32]byte, wp weak.Pointer[byte]) {
	t.Helper()
	payload, sum, ptr := makePayload(size)
	rb := NewRequestBody(payload)
	defer rb.Release()

	req, err := rb.NewRequest(context.Background(), http.MethodPost, url)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	r, err := client.Do(req)
	if err != nil {
		t.Fatalf("client.Do: %v", err)
	}
	return r, sum, ptr
}

func TestRequestBody_HTTP2ReleasesPayloadDuringSSEStream(t *testing.T) {
	const bodySize = 4 << 20 // 4 MiB

	releaseSSE := make(chan struct{})
	defer close(releaseSSE)

	var gotProto int
	var gotContentLen int64
	var gotSum [32]byte

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotProto = r.ProtoMajor
		gotContentLen = r.ContentLength
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("server ReadAll: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		gotSum = sha256.Sum256(data)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: start\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-releaseSSE
		_, _ = fmt.Fprint(w, "data: done\n\n")
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	resp, wantSum, wp := startHTTP2ReleaseRequest(t, srv.Client(), srv.URL+"/stream", bodySize)
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if gotProto != 2 {
		t.Fatalf("protocol major = %d, want HTTP/2 (2)", gotProto)
	}
	if gotContentLen != bodySize {
		t.Fatalf("ContentLength = %d, want %d", gotContentLen, bodySize)
	}
	if gotSum != wantSum {
		t.Fatal("server received corrupted request body")
	}

	// Read first SSE chunk while the server keeps the stream open.
	first := make([]byte, len("data: start\n\n"))
	if _, err := io.ReadFull(resp.Body, first); err != nil {
		t.Fatalf("reading first SSE chunk: %v", err)
	}
	if string(first) != "data: start\n\n" {
		t.Fatalf("first chunk = %q", string(first))
	}

	// While the HTTP/2 stream is still open, the 4 MiB request payload must
	// already be unreachable and collected by GC.
	if !waitForWeakGC(t, wp) {
		t.Fatal("request body backing slice is still retained in memory while SSE response stream is open")
	}
}

// interceptFirstConnTLSListener intercepts the very first accepted TCP
// connection, performs the TLS + HTTP/2 handshake using the server's TLS
// config, waits until the client has actually sent at least one HTTP/2 DATA
// frame (proving Request.Body has already been read from), and sends an HTTP/2
// GOAWAY(LastStreamID=0, NO_ERROR). Every subsequent connection is forwarded
// untouched to the real httptest HTTP/2 TLS server.
type interceptFirstConnListener struct {
	net.Listener
	ready       chan struct{}
	tlsCfg      *tls.Config
	firstTaken  atomic.Bool
	sawDataByte atomic.Int64
}

func (l *interceptFirstConnListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if l.firstTaken.CompareAndSwap(false, true) {
			go l.serveGoAwayAfterData(c)
			continue
		}
		return c, nil
	}
}

func (l *interceptFirstConnListener) serveGoAwayAfterData(raw net.Conn) {
	defer raw.Close() //nolint:errcheck
	<-l.ready
	_ = raw.SetDeadline(time.Now().Add(5 * time.Second))
	conn := tls.Server(raw, l.tlsCfg)
	if err := conn.Handshake(); err != nil {
		return
	}
	const clientPreface = "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"
	preface := make([]byte, len(clientPreface))
	if _, err := io.ReadFull(conn, preface); err != nil || string(preface) != clientPreface {
		return
	}
	// Send server SETTINGS frame (empty, stream 0).
	if _, err := conn.Write([]byte{0x00, 0x00, 0x00, 0x04, 0x00, 0x00, 0x00, 0x00, 0x00}); err != nil {
		return
	}
	var hdr [9]byte
	for {
		if _, err := io.ReadFull(conn, hdr[:]); err != nil {
			return
		}
		length := int(hdr[0])<<16 | int(hdr[1])<<8 | int(hdr[2])
		ftype := hdr[3]
		flags := hdr[4]
		payload := make([]byte, length)
		if _, err := io.ReadFull(conn, payload); err != nil {
			return
		}
		if ftype == 0x04 && flags&0x01 == 0 {
			// Acknowledge client SETTINGS.
			_, _ = conn.Write([]byte{0x00, 0x00, 0x00, 0x04, 0x01, 0x00, 0x00, 0x00, 0x00})
		}
		if ftype == 0x00 && length > 0 { // DATA frame from Request.Body
			l.sawDataByte.Add(int64(length))
			// GOAWAY: length=8, type=0x07, flags=0, stream=0, LastStreamID=0, ErrorCode=NO_ERROR(0).
			var goaway [17]byte
			goaway[2] = 8
			goaway[3] = 0x07
			binary.BigEndian.PutUint32(goaway[9:13], 0)
			binary.BigEndian.PutUint32(goaway[13:17], 0)
			_, _ = conn.Write(goaway[:])
			// Give the client reader a moment to read GOAWAY before EOF.
			time.Sleep(30 * time.Millisecond)
			return
		}
	}
}

func newHTTP2GoAwayServer(t *testing.T, handler http.Handler) (*httptest.Server, *interceptFirstConnListener) {
	t.Helper()
	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := httptest.NewUnstartedServer(handler)
	srv.EnableHTTP2 = true
	// StartTLS populates srv.TLS (including certificate and NextProtos=["h2"])
	// and wraps srv.Listener with tls.NewListener. Swap srv.Listener before
	// StartTLS so our interceptor wraps the raw TCP listener underneath TLS.
	_ = srv.Listener.Close()
	ic := &interceptFirstConnListener{Listener: rawLn, ready: make(chan struct{})}
	srv.Listener = ic
	srv.StartTLS()
	// Note: StartTLS replaced srv.Listener with tls.NewListener(ic, srv.TLS),
	// and populated srv.TLS with the certificate and h2 NextProtos.
	ic.tlsCfg = srv.TLS.Clone()
	close(ic.ready)
	return srv, ic
}

func TestRequestBody_HTTP2GoAwayRetriesViaGetBodyAndThenReleases(t *testing.T) {
	const bodySize = 512 << 10 // 512 KiB

	// Negative control: without GetBody, net/http's HTTP/2 transport cannot
	// replay the request once DATA frames have been written.
	t.Run("without_GetBody_fails_on_GOAWAY", func(t *testing.T) {
		srv, ic := newHTTP2GoAwayServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/messages", io.NopCloser(bytes.NewReader(make([]byte, bodySize))))
		if err != nil {
			t.Fatal(err)
		}
		req.ContentLength = bodySize
		req.GetBody = nil // explicitly missing

		resp, err := srv.Client().Do(req)
		if err == nil {
			_ = resp.Body.Close()
			t.Fatal("expected HTTP/2 GOAWAY without GetBody to fail, got nil error")
		}
		if ic.sawDataByte.Load() == 0 {
			t.Fatal("first connection did not observe DATA frames before GOAWAY")
		}
		if !strings.Contains(err.Error(), "GetBody") && !strings.Contains(err.Error(), "cannot retry") {
			t.Fatalf("unexpected error without GetBody: %v", err)
		}
	})

	// Positive test: RequestBody populates GetBody and ContentLength so Go's
	// HTTP/2 transport replays the full payload on GOAWAY, and once response
	// headers arrive on connection 2 and Release runs, the payload is freed
	// while the SSE stream is still open.
	t.Run("with_RequestBody_replays_and_releases", func(t *testing.T) {
		releaseSSE := make(chan struct{})
		defer close(releaseSSE)

		var gotSum [32]byte
		var gotLen int64
		var handlerHits atomic.Int32

		srv, ic := newHTTP2GoAwayServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handlerHits.Add(1)
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("ReadAll on retry: %v", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			gotLen = int64(len(data))
			gotSum = sha256.Sum256(data)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, "data: ok\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-releaseSSE
		}))
		defer srv.Close()

		resp, wantSum, wp := startHTTP2ReleaseRequest(t, srv.Client(), srv.URL+"/messages", bodySize)
		defer resp.Body.Close() //nolint:errcheck

		if ic.sawDataByte.Load() == 0 {
			t.Fatal("first HTTP/2 connection did not receive DATA frames before GOAWAY")
		}
		if handlerHits.Load() != 1 {
			t.Fatalf("handler hits = %d, want 1 replayed request", handlerHits.Load())
		}
		if gotLen != bodySize || gotSum != wantSum {
			t.Fatalf("replayed body len=%d (want %d), sum match=%v", gotLen, bodySize, gotSum == wantSum)
		}

		chunk := make([]byte, len("data: ok\n\n"))
		if _, err := io.ReadFull(resp.Body, chunk); err != nil {
			t.Fatalf("reading SSE chunk: %v", err)
		}
		if !waitForWeakGC(t, wp) {
			t.Fatal("replayed request body stayed alive during open HTTP/2 SSE stream")
		}
	})
}

// TestRequestBody_HTTP2FullDuplexConcurrentReadAfterRelease verifies there is
// no race or truncation when the server flushes HTTP 200 headers early (causing
// client.Do to return and RequestBody.Release to run) while Go's background
// HTTP/2 request-writer goroutine is still reading megabytes from req.Body.
func TestRequestBody_HTTP2FullDuplexConcurrentReadAfterRelease(t *testing.T) {
	const bodySize = 3 << 20 // 3 MiB (exceeds initial HTTP/2 stream window, forcing multi-frame background writes)

	clientReleased := make(chan struct{})
	bodyReceived := make(chan [32]byte, 1)
	releaseSSE := make(chan struct{})
	defer close(releaseSSE)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Flush 200 OK headers BEFORE reading r.Body so client.Do returns and
		// calls rb.Release() while the transport writer goroutine is still
		// streaming DATA frames.
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-clientReleased
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("full-duplex server ReadAll: %v", err)
			return
		}
		bodyReceived <- sha256.Sum256(data)
		_, _ = fmt.Fprint(w, "data: after-upload\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-releaseSSE
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	resp, wantSum, wp := startHTTP2ReleaseRequest(t, srv.Client(), srv.URL+"/duplex", bodySize)
	defer resp.Body.Close() //nolint:errcheck

	// startHTTP2ReleaseRequest has already called defer rb.Release() before
	// returning resp. Unblock the server to drain the remaining HTTP/2 DATA
	// frames from the background transport goroutine.
	close(clientReleased)

	select {
	case gotSum := <-bodyReceived:
		if gotSum != wantSum {
			t.Fatal("server received mismatched body bytes after concurrent Release")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for background HTTP/2 request body upload")
	}

	chunk := make([]byte, len("data: after-upload\n\n"))
	if _, err := io.ReadFull(resp.Body, chunk); err != nil {
		t.Fatalf("read SSE after upload: %v", err)
	}
	if !waitForWeakGC(t, wp) {
		t.Fatal("payload remained live after background HTTP/2 upload finished while SSE was open")
	}
}

func TestRequestBody_HTTP1RedirectAndConcurrentClose(t *testing.T) {
	const bodySize = 256 << 10

	var hits atomic.Int32
	var finalSum [32]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("ReadAll hit %d: %v", n, err)
			return
		}
		if n == 1 {
			http.Redirect(w, r, "/final", http.StatusTemporaryRedirect)
			return
		}
		finalSum = sha256.Sum256(data)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	resp, wantSum, wp := startHTTP2ReleaseRequest(t, srv.Client(), srv.URL+"/start", bodySize)
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	if hits.Load() != 2 || finalSum != wantSum {
		t.Fatalf("307 redirect hits=%d sumMatch=%v", hits.Load(), finalSum == wantSum)
	}
	if !waitForWeakGC(t, wp) {
		t.Fatal("payload retained after 307 redirect request completed")
	}

	// Concurrent Read and Close on bodyReader must be race-free under -race.
	rb := NewRequestBody(bytes.Repeat([]byte("a"), 1<<20))
	reader, err := rb.GetBody()
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		buf := make([]byte, 4096)
		for {
			if _, err := reader.Read(buf); err != nil {
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		time.Sleep(100 * time.Microsecond)
		_ = reader.Close()
		rb.Release()
	}()
	wg.Wait()
	if _, err := rb.GetBody(); err == nil {
		t.Fatal("GetBody after Release succeeded")
	}
	if _, err := rb.NewRequest(context.Background(), http.MethodPost, srv.URL); err == nil {
		t.Fatal("NewRequest after Release succeeded")
	}
	if _, err := NewRequestBody([]byte("x")).NewRequest(context.Background(), "BAD METHOD", srv.URL); err == nil {
		t.Fatal("NewRequest with invalid method succeeded")
	}

	// Deterministic Read after Close returns errRequestBodyClosed.
	rb2 := NewRequestBody([]byte("hello"))
	rc2, err := rb2.GetBody()
	if err != nil {
		t.Fatal(err)
	}
	if err := rc2.Close(); err != nil {
		t.Fatal(err)
	}
	if n, err := rc2.Read(make([]byte, 8)); n != 0 || err != errRequestBodyClosed {
		t.Fatalf("Read after Close = (%d, %v), want (0, %v)", n, err, errRequestBodyClosed)
	}

	// Empty payload maps to http.NoBody with ContentLength 0.
	empty := NewRequestBody(nil)
	emptyReq, err := empty.NewRequest(context.Background(), http.MethodPost, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if emptyReq.ContentLength != 0 || emptyReq.Body != http.NoBody {
		t.Fatalf("empty NewRequest ContentLength=%d Body=%T, want 0 and http.NoBody", emptyReq.ContentLength, emptyReq.Body)
	}
	gb, err := emptyReq.GetBody()
	if err != nil || gb != http.NoBody {
		t.Fatalf("empty GetBody = (%T, %v), want http.NoBody", gb, err)
	}
	if gb2, err := empty.GetBody(); err != nil || gb2 != http.NoBody {
		t.Fatalf("empty RequestBody.GetBody = (%T, %v), want http.NoBody", gb2, err)
	}
}
