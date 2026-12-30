package openai

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func startOpenAILargeImageStream(t *testing.T, p *OpenAI, rawBytes int) <-chan core.AssistantEvent {
	t.Helper()
	buf := make([]byte, rawBytes)
	for i := range buf {
		buf[i] = byte(i*19 + 5)
	}
	img := base64.StdEncoding.EncodeToString(buf)
	req := core.Request{
		Model: core.Model{ID: "gpt-6.2-sol", Provider: "openai", MaxOutput: 1024},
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

func liveHeapOpenAI() uint64 {
	runtime.GC()
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc
}

func TestStreamReleasesSerializedRequestBodyAfterOAuthRefreshDuringHTTP2SSE(t *testing.T) {
	const rawImageSize = 9 << 20 // ~12 MiB base64 JSON body

	releaseSSE := make(chan struct{})
	var closeOnce sync.Once
	release := func() { closeOnce.Do(func() { close(releaseSSE) }) }

	var hits atomic.Int32
	var firstBody, secondBody []byte

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("ReadAll: %v", err)
			return
		}
		if n == 1 {
			// Retain only a hash/len check so the test server itself does not
			// hold the 12 MiB slice in memory during the SSE assertion.
			firstBody = []byte(fmt.Sprintf("%d:%x", len(data), data[:32]))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		secondBody = []byte(fmt.Sprintf("%d:%x", len(data), data[:32]))
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-releaseSSE
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":10,\"output_tokens\":1,\"total_tokens\":11}}}\n\n")
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	defer release()

	p := NewOAuth("expired-token", "acct-1", func(_ context.Context, rejected string) (string, error) {
		if rejected != "expired-token" {
			t.Errorf("rejected = %q", rejected)
		}
		return "fresh-token", nil
	}).WithHTTPClient(srv.Client())
	p.baseURL = srv.URL

	before := liveHeapOpenAI()
	ch := startOpenAILargeImageStream(t, p, rawImageSize)
	for ev := range ch {
		if ev.Type == core.ProviderEventTextDelta && ev.Delta == "hi" {
			break
		}
	}

	if hits.Load() != 2 || string(firstBody) != string(secondBody) {
		t.Fatalf("hits=%d first=%q second=%q", hits.Load(), firstBody, secondBody)
	}
	during := liveHeapOpenAI()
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
