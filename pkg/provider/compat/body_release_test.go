package compat

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func startCompatLargeImageStream(t *testing.T, p *Provider, rawBytes int) <-chan core.AssistantEvent {
	t.Helper()
	buf := make([]byte, rawBytes)
	for i := range buf {
		buf[i] = byte(i*23 + 9)
	}
	img := base64.StdEncoding.EncodeToString(buf)
	req := core.Request{
		Model: core.Model{ID: "custom-vision", Provider: "custom", MaxOutput: 1024},
		Messages: []core.Message{
			core.NewUserMessageWithContent([]core.Content{
				core.TextContent("describe"),
				core.ImageContent(img, "image/png"),
			}),
		},
	}
	ch, err := p.Stream(context.Background(), req)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	return ch
}

func liveHeapCompat() uint64 {
	runtime.GC()
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc
}

func TestStreamReleasesSerializedRequestBodyDuringHTTP2SSE(t *testing.T) {
	for _, style := range []string{StyleChatCompletions, StyleResponses} {
		t.Run(style, func(t *testing.T) {
			const rawImageSize = 9 << 20 // ~12 MiB base64 JSON body

			releaseSSE := make(chan struct{})
			var closeOnce sync.Once
			release := func() { closeOnce.Do(func() { close(releaseSSE) }) }

			var gotLen int
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n, err := io.Copy(io.Discard, r.Body)
				if err != nil {
					t.Errorf("Read body: %v", err)
					return
				}
				gotLen = int(n)
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				if style == StyleResponses {
					_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n")
				} else {
					_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
				}
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				<-releaseSSE
				if style == StyleResponses {
					_, _ = fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n")
				} else {
					_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
				}
			}))
			srv.EnableHTTP2 = true
			srv.StartTLS()
			defer srv.Close()
			defer release()

			p, err := New(core.CustomProvider{ID: "custom", BaseURL: srv.URL, APIStyle: style}, "sk-test")
			if err != nil {
				t.Fatal(err)
			}
			p.WithHTTPClient(srv.Client())

			before := liveHeapCompat()
			ch := startCompatLargeImageStream(t, p, rawImageSize)
			for ev := range ch {
				if ev.Type == core.ProviderEventTextDelta && ev.Delta == "hi" {
					break
				}
			}

			if gotLen < 12<<20 {
				t.Fatalf("server received %d bytes, expected >= 12 MiB", gotLen)
			}
			during := liveHeapCompat()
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
		})
	}
}
