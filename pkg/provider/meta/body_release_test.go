package meta

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

type h2RewriteTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (t h2RewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	clone.URL.Scheme, clone.URL.Host = t.target.Scheme, t.target.Host
	return t.base.RoundTrip(clone)
}

func startMetaLargeImageStream(t *testing.T, p *Meta, rawBytes int) <-chan core.AssistantEvent {
	t.Helper()
	buf := make([]byte, rawBytes)
	for i := range buf {
		buf[i] = byte(i*37 + 13)
	}
	img := base64.StdEncoding.EncodeToString(buf)
	req := core.Request{
		Model: core.Model{ID: "muse-spark-1.3", Provider: "meta", MaxOutput: 1024},
		Messages: []core.Message{
			core.NewUserMessageWithContent([]core.Content{
				core.TextContent("describe"),
				core.ImageContent(img, "image/png"),
			}),
		},
		Options: core.StreamOptions{ThinkingLevel: "low"},
	}
	ch, err := p.Stream(context.Background(), req)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	return ch
}

func liveHeapMeta() uint64 {
	runtime.GC()
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc
}

func TestStreamReleasesSerializedRequestBodyAfterRemintDuringHTTP2SSE(t *testing.T) {
	const rawImageSize = 9 << 20 // ~12 MiB base64 JSON body

	releaseSSE := make(chan struct{})
	var closeOnce sync.Once
	release := func() { closeOnce.Do(func() { close(releaseSSE) }) }

	var hits atomic.Int32
	var gotLen int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			t.Errorf("Read body: %v", err)
			return
		}
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		gotLen = n
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-releaseSSE
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n")
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	defer release()

	target, _ := url.Parse(srv.URL)
	client := srv.Client()
	client.Transport = h2RewriteTransport{target: target, base: client.Transport}

	p := NewOAuth("expired-key", func(_ context.Context, _ string) (string, error) {
		return "reminted-key", nil
	}).WithHTTPClient(client)

	before := liveHeapMeta()
	ch := startMetaLargeImageStream(t, p, rawImageSize)
	for ev := range ch {
		if ev.Type == core.ProviderEventTextDelta && ev.Delta == "hi" {
			break
		}
	}

	if hits.Load() != 2 || gotLen < 12<<20 {
		t.Fatalf("hits=%d gotLen=%d", hits.Load(), gotLen)
	}
	during := liveHeapMeta()
	var retained int64
	if during > before {
		retained = int64(during - before)
	}
	if retained > 3<<20 {
		t.Fatalf("live heap grew by %.2f MiB during open HTTP/2 SSE stream (before=%.2f MiB, during=%.2f MiB)",
			float64(retained)/(1<<20), float64(before)/(1<<20), float64(during)/(1<<20))
	}

	release()
	for range ch {
	}
}
