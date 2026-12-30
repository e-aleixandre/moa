package anthropic

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func startAnthropicLargeImageStream(t *testing.T, p *Anthropic) <-chan core.AssistantEvent {
	t.Helper()
	// 4 valid 800×800 uncompressed RGBA PNGs (~2.56 MiB raw / ~3.42 MiB base64
	// each, well within Anthropic's 5 MiB per-image limit, ~13.7 MiB total JSON).
	blocks := []core.Content{core.TextContent("describe")}
	for idx := 0; idx < 4; idx++ {
		img := image.NewNRGBA(image.Rect(0, 0, 800, 800))
		s := uint32(100 + idx)
		for i := range img.Pix {
			s ^= s << 13
			s ^= s >> 17
			s ^= s << 5
			img.Pix[i] = uint8(s)
		}
		var buf bytes.Buffer
		enc := png.Encoder{CompressionLevel: png.NoCompression}
		if err := enc.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		blocks = append(blocks, core.ImageContent(base64.StdEncoding.EncodeToString(buf.Bytes()), "image/png"))
	}
	req := core.Request{
		Model:    core.Model{ID: "claude-sonnet-5-6", Provider: "anthropic", MaxOutput: 1024},
		Messages: []core.Message{core.NewUserMessageWithContent(blocks)},
	}
	ch, err := p.Stream(context.Background(), req)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	return ch
}

func liveHeapBytes() uint64 {
	runtime.GC()
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc
}

func TestStreamReleasesSerializedRequestBodyDuringHTTP2SSE(t *testing.T) {
	releaseSSE := make(chan struct{})
	var closeOnce sync.Once
	release := func() { closeOnce.Do(func() { close(releaseSSE) }) }

	var gotBytes int
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("ReadAll: %v", err)
			return
		}
		gotBytes = len(body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude-sonnet-5-6\",\"usage\":{\"input_tokens\":10,\"output_tokens\":0}}}\n\n")
		_, _ = fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		_, _ = fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-releaseSSE
		_, _ = fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		_, _ = fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n")
		_, _ = fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	defer release()

	p := NewWithBaseURL("sk-ant-api03-test", srv.URL).WithHTTPClient(srv.Client())
	before := liveHeapBytes()

	ch := startAnthropicLargeImageStream(t, p)
	for ev := range ch {
		if ev.Type == core.ProviderEventTextDelta && strings.Contains(ev.Delta, "hi") {
			break
		}
	}

	if gotBytes < 12<<20 {
		t.Fatalf("server received %d bytes, expected >= 12 MiB JSON body", gotBytes)
	}
	during := liveHeapBytes()
	var retained int64
	if during > before {
		retained = int64(during - before)
	}
	// Without RequestBody.Release(), net/http's HTTP/2 client stream retains
	// the entire ~12 MiB serialized JSON body until SSE closes.
	if retained > 3<<20 {
		t.Fatalf("live heap grew by %.2f MiB while SSE stream is open (before=%.2f MiB, during=%.2f MiB); serialized request body was retained",
			float64(retained)/(1<<20), float64(before)/(1<<20), float64(during)/(1<<20))
	}

	release()
	for range ch {
	}
}
