package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/agent"
	"github.com/e-aleixandre/moa/pkg/attachment"
	"github.com/e-aleixandre/moa/pkg/auth"
	"github.com/e-aleixandre/moa/pkg/core"
)

func syntheticSavedAccountPNG(t *testing.T, width, height int, seed uint32) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	s := seed | 1
	pix := img.Pix
	for i := 0; i < len(pix); i += 4 {
		s ^= s << 13
		s ^= s >> 17
		s ^= s << 5
		pix[i] = uint8(s)
		pix[i+1] = uint8(s >> 8)
		pix[i+2] = uint8(s >> 16)
		pix[i+3] = 0xff
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.NoCompression}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func measureSavedAccountHeap() (alloc, inuse uint64) {
	runtime.GC()
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc, ms.HeapInuse
}

// TestSavedAnthropicAccountsReleaseRequestMemoryWhileStreaming verifies that
// buildProvider + snapshotProvider.streamAnthropic (with stored Anthropic OAuth
// accounts and backup API key, including fallback from an exhausted account to
// the next account in the chain) releases materialized base64 request memory
// while waiting for the SSE stream and while idle with cache keep-alive active.
func TestSavedAnthropicAccountsReleaseRequestMemoryWhileStreaming(t *testing.T) {
	const (
		sessionsPerRun = 1
		imagesPerSess  = 4
		imgDim         = 950 // 4 × 950×950 PNG -> ~2.57 MiB raw (~3.43 MiB base64 < 5 MB Anthropic cap) each -> ~10.3 MiB raw (~13.7 MiB base64)
	)

	f := newRuntimeFixture(t)
	genA := f.commit(t, f.store, "anthropic", auth.Credential{
		Type: "oauth", Access: "fake-oauth-A", Refresh: "fake-refresh-A", Expires: 4102444800000,
	})
	genB := f.commit(t, f.store, chainAccountPrefix+"b", auth.Credential{
		Type: "oauth", Access: "fake-oauth-B", Refresh: "fake-refresh-B", Expires: 4102444800000,
	})
	if _, err := f.store.SaveAnthropicAPIKey(genA, "fake-api-backup"); err != nil {
		t.Fatal(err)
	}

	scopes := make([]*attachment.Scope, sessionsPerRun)
	prompts := make([][]core.Content, sessionsPerRun)
	var totalRawBytes int64
	for s := 0; s < sessionsPerRun; s++ {
		store, err := attachment.New(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		scope, err := attachment.NewScope(store, fmt.Sprintf("0123456789abcdef0123456%d", s))
		if err != nil {
			t.Fatal(err)
		}
		scopes[s] = scope
		blocks := []core.Content{core.TextContent("inspect saved-account screenshots")}
		for i := 0; i < imagesPerSess; i++ {
			raw := syntheticSavedAccountPNG(t, imgDim, imgDim, uint32(700+s*10+i))
			totalRawBytes += int64(len(raw))
			desc, err := scope.Put(raw, attachment.PutMeta{
				Name: fmt.Sprintf("saved-%d-%d.png", s, i), Mime: "image/png", Kind: "image", Width: imgDim, Height: imgDim,
			})
			if err != nil {
				t.Fatal(err)
			}
			blocks = append(blocks, core.Content{Type: "image", AttachmentID: desc.ID, AttachmentSize: desc.Size, MimeType: "image/png"})
		}
		prompts[s] = blocks
	}

	inStream := make(chan int64, sessionsPerRun)
	releaseSSE := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(releaseSSE) }) }

	var mu sync.Mutex
	dispatches := []string{}

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nBytes, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			t.Errorf("drain body: %v", err)
			return
		}
		authHeader := r.Header.Get("Authorization")
		who := "unknown"
		switch authHeader {
		case "Bearer warmup":
			w.WriteHeader(http.StatusOK)
			return
		case "Bearer fake-oauth-A":
			who = "A"
		case "Bearer fake-oauth-B":
			who = "B"
		}
		mu.Lock()
		dispatches = append(dispatches, who)
		mu.Unlock()

		// Account A rejects with a confirmed 5h quota limit so the chain falls
		// back to saved account B on the first request and remembers the limit.
		if who == "A" {
			status, h, text := backupRejectUntil("five_hour", time.Now().Add(2*time.Hour))
			for k, vals := range h {
				w.Header()[k] = vals
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, text)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m_saved\",\"model\":\"claude-opus-5-5\",\"usage\":{\"input_tokens\":100,\"output_tokens\":0,\"cache_read_input_tokens\":250000}}}\n\n")
		_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"streaming...\"}}\n\n")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		inStream <- nBytes
		<-releaseSSE
		_, _ = io.WriteString(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":4}}\n\n")
		_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	defer releaseAll()

	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	httpClient := &http.Client{Transport: nativeIdentityRoute{routeTransport{target: target, base: srv.Client().Transport}}}
	t.Cleanup(httpClient.CloseIdleConnections)

	model := core.Model{ID: "claude-opus-5-5", Provider: "anthropic"}
	policy := func() core.KeepAlivePolicy {
		return core.DefaultCacheKeepAlive
	}

	agents := make([]*agent.Agent, sessionsPerRun)
	for s := 0; s < sessionsPerRun; s++ {
		built, err := buildProviderWithClient(model, f.store, httpClient)
		if err != nil {
			t.Fatal(err)
		}
		ag, err := agent.New(agent.AgentConfig{
			Provider:        built.Provider,
			Model:           model,
			SystemPrompt:    "saved anthropic accounts memory benchmark",
			ThinkingLevel:   "high",
			CacheTTL:        "1h",
			AttachmentScope: scopes[s],
		})
		if err != nil {
			t.Fatal(err)
		}
		ag.SetKeepAlive(&agent.KeepAliveConfig{Policy: policy, Role: core.KeepAliveRoleOwner})
		t.Cleanup(func() { ag.SetKeepAlive(nil) })
		agents[s] = ag
	}

	// Warm up auth.Store snapshot loading and TLS/HTTP2 client pool before
	// taking the baseline heap measurement so the delta isolates in-stream
	// request retention rather than one-time TLS/cert/auth setup.
	_, _ = f.store.AnthropicChain()
	warmReq, _ := http.NewRequest(http.MethodPost, "https://api.anthropic.com/v1/messages", strings.NewReader("{}"))
	warmReq.Header.Set("Authorization", "Bearer warmup")
	if warmResp, warmErr := httpClient.Do(warmReq); warmErr == nil {
		_, _ = io.Copy(io.Discard, warmResp.Body)
		_ = warmResp.Body.Close()
	}

	baseAlloc, baseInuse := measureSavedAccountHeap()

	// Run session 0 first to deterministically exercise A (429) -> B chain fallback,
	// then launch sessions 1 and 2 concurrently while session 0 is still streaming!
	errs := make(chan error, sessionsPerRun)
	var wg sync.WaitGroup
	wg.Add(1)
	go func(blocks []core.Content) {
		defer wg.Done()
		msgs, err := agents[0].SendWithContent(context.Background(), blocks)
		if err == nil {
			last := msgs[len(msgs)-1]
			if last.ProviderSource == nil || last.ProviderSource.PrimaryGeneration != genB || last.ProviderSource.Account != 2 {
				err = fmt.Errorf("unexpected serving source: %+v", last.ProviderSource)
			}
		}
		errs <- err
	}(prompts[0])
	prompts[0] = nil

	firstBytes := <-inStream
	if firstBytes < 12<<20 {
		releaseAll()
		t.Fatalf("wire request size = %d bytes, expected >= 12 MiB", firstBytes)
	}

	for s := 1; s < sessionsPerRun; s++ {
		wg.Add(1)
		go func(idx int, blocks []core.Content) {
			defer wg.Done()
			_, err := agents[idx].SendWithContent(context.Background(), blocks)
			errs <- err
		}(s, prompts[s])
		prompts[s] = nil
	}
	for s := 1; s < sessionsPerRun; s++ {
		<-inStream
	}
	time.Sleep(30 * time.Millisecond)

	streamAlloc, streamInuse := measureSavedAccountHeap()
	releaseAll()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("saved-account stream error: %v", err)
		}
	}

	idleAlloc, idleInuse := measureSavedAccountHeap()

	mu.Lock()
	gotDispatches := strings.Join(dispatches, ",")
	mu.Unlock()
	if gotDispatches != "A,B" {
		t.Fatalf("chain dispatches = %q, want A,B", gotDispatches)
	}

	var streamDelta, idleDelta int64
	if streamAlloc > baseAlloc {
		streamDelta = int64(streamAlloc - baseAlloc)
	}
	if idleAlloc > baseAlloc {
		idleDelta = int64(idleAlloc - baseAlloc)
	}
	t.Logf("saved Anthropic accounts (A->B chain) | raw=%.2f MiB (~%.2f MiB base64) | baseline HeapAlloc=%.2f MiB (HeapInuse=%.2f MiB) | in-stream HeapAlloc=%.2f MiB (delta +%.2f MiB, HeapInuse=%.2f MiB) | idle+keepalive HeapAlloc=%.2f MiB (delta +%.2f MiB, HeapInuse=%.2f MiB)",
		float64(totalRawBytes)/(1<<20),
		float64(totalRawBytes)*4/3/(1<<20),
		float64(baseAlloc)/(1<<20), float64(baseInuse)/(1<<20),
		float64(streamAlloc)/(1<<20), float64(streamDelta)/(1<<20), float64(streamInuse)/(1<<20),
		float64(idleAlloc)/(1<<20), float64(idleDelta)/(1<<20), float64(idleInuse)/(1<<20),
	)

	// Without releasing req in streamAnthropic's closures, 1 session sending
	// ~13.7 MiB base64 retains +14+ MiB during SSE streaming.
	if streamDelta > 3<<20 {
		t.Fatalf("saved-account live heap delta during stream = +%.2f MiB, want <= 3 MiB", float64(streamDelta)/(1<<20))
	}
	if idleDelta > 2<<20 {
		t.Fatalf("saved-account live heap delta at idle with keepalive = +%.2f MiB, want <= 2 MiB", float64(idleDelta)/(1<<20))
	}
}
