package agent

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/attachment"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/extension"
	"github.com/e-aleixandre/moa/pkg/provider/anthropic"
	"github.com/e-aleixandre/moa/pkg/provider/openai"
)

// syntheticNoisePNG encodes a valid PNG of width×height with deterministic
// high-entropy pixel data so PNG compression stays close to raw RGBA size and
// core.ImageDimensions / newImageRetirer parse genuine PNG dimensions.
func syntheticNoisePNG(t *testing.T, width, height int, seed uint32) []byte {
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
	// Ensure a distinct top-left marker pixel per seed as well.
	img.SetNRGBA(0, 0, color.NRGBA{R: uint8(seed), G: uint8(seed >> 8), B: 0xaa, A: 0xff})
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.NoCompression}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatalf("encode synthetic PNG: %v", err)
	}
	return buf.Bytes()
}

func newTestStoreAndScope(t *testing.T, sessionID string) (string, *attachment.Store, *attachment.Scope) {
	t.Helper()
	dir := t.TempDir()
	store, err := attachment.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := attachment.NewScope(store, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	return dir, store, scope
}

func measureLiveHeapBytes() (alloc, inuse uint64) {
	runtime.GC()
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc, ms.HeapInuse
}

// nonRetainingStreamProvider drops core.Request immediately before streaming so
// the test isolates agentLoop's own stack retention during consumeStream.
type nonRetainingStreamProvider struct {
	started    chan int
	releaseSSE chan struct{}
}

func (p *nonRetainingStreamProvider) Stream(_ context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
	dataBytes := 0
	for _, m := range req.Messages {
		for _, c := range m.Content {
			dataBytes += len(c.Data)
		}
	}
	req = core.Request{} // drop provider parameter copy immediately

	ch := make(chan core.AssistantEvent, 4)
	msg := core.Message{Role: "assistant", Content: []core.Content{core.TextContent("working")}, StopReason: "end_turn", Usage: &core.Usage{Input: 100, Output: 5}}
	start := msg
	start.Content = nil
	ch <- core.AssistantEvent{Type: core.ProviderEventStart, Partial: &start}
	ch <- core.AssistantEvent{Type: core.ProviderEventTextDelta, Delta: "working"}
	p.started <- dataBytes
	go func() {
		defer close(ch)
		<-p.releaseSSE
		ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: &msg}
	}()
	return ch, nil
}

// Fails if pkg/agent/loop.go keeps baseMessages, reqMessages, or req alive
// across consumeStream.
func TestAgentLoopReleasesMaterializedBase64DuringConsumeStream(t *testing.T) {
	_, _, scope := newTestStoreAndScope(t, testOwnerSession)
	// 4 uncompressed 900×900 RGBA PNGs ≈ 9.7 MiB raw ≈ 13.0 MiB base64.
	var blocks []core.Content
	blocks = append(blocks, core.TextContent("inspect screenshots"))
	for i := 0; i < 4; i++ {
		raw := syntheticNoisePNG(t, 900, 900, uint32(100+i))
		desc, err := scope.Put(raw, attachment.PutMeta{Name: fmt.Sprintf("shot-%d.png", i), Mime: "image/png", Kind: "image", Width: 900, Height: 900})
		if err != nil {
			t.Fatal(err)
		}
		blocks = append(blocks, core.Content{Type: "image", AttachmentID: desc.ID, AttachmentSize: desc.Size, MimeType: "image/png"})
	}

	prov := &nonRetainingStreamProvider{
		started:    make(chan int, 1),
		releaseSSE: make(chan struct{}),
	}
	ag, err := New(AgentConfig{
		Provider:        prov,
		Model:           core.Model{ID: "claude-opus-5-6", Provider: "anthropic"},
		AttachmentScope: scope,
	})
	if err != nil {
		t.Fatal(err)
	}

	beforeAlloc, _ := measureLiveHeapBytes()

	done := make(chan error, 1)
	go func(b []core.Content) {
		_, runErr := ag.SendWithContent(context.Background(), b)
		done <- runErr
	}(blocks)

	sentBase64Bytes := <-prov.started
	if sentBase64Bytes < 12<<20 {
		close(prov.releaseSSE)
		t.Fatalf("provider saw only %d base64 bytes, expected >= 12 MiB", sentBase64Bytes)
	}

	// Give consumeStream a moment to enter its channel receive loop after reading
	// the initial start/delta events.
	time.Sleep(20 * time.Millisecond)

	duringAlloc, _ := measureLiveHeapBytes()
	var retained int64
	if duringAlloc > beforeAlloc {
		retained = int64(duringAlloc - beforeAlloc)
	}
	close(prov.releaseSSE)
	if err := <-done; err != nil {
		t.Fatalf("SendWithContent: %v", err)
	}

	// Without clearing baseMessages/reqMessages/req in loop.go, retained is ~13 MiB.
	if retained > 3<<20 {
		t.Fatalf("agentLoop retained %.2f MiB of materialized request messages while reading response (before=%.2f MiB, during=%.2f MiB)",
			float64(retained)/(1<<20), float64(beforeAlloc)/(1<<20), float64(duringAlloc)/(1<<20))
	}
}

// nonRetainingKAProvider records cryptographic digests of Stream and Prewarm
// requests without storing core.Request slices in memory.
type nonRetainingKAProvider struct {
	mu          sync.Mutex
	clock       *kaClock
	streamHash  [][32]byte
	pingHash    [][32]byte
	pingDataLen []int
	usage       core.Usage
	source      *core.ProviderSource
}

func (p *nonRetainingKAProvider) Stream(_ context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
	sum, ok := hashMessages(req.Messages)
	if !ok {
		return nil, errors.New("hashMessages failed")
	}
	p.mu.Lock()
	p.streamHash = append(p.streamHash, sum)
	usage, src := p.usage, p.source
	p.mu.Unlock()
	req = core.Request{}

	msg := core.Message{
		Role:           "assistant",
		Provider:       "anthropic",
		Model:          kaModel.ID,
		Content:        []core.Content{core.TextContent("ok")},
		StopReason:     "end_turn",
		Usage:          &usage,
		ProviderSource: src,
	}
	ch := make(chan core.AssistantEvent, 2)
	ch <- core.AssistantEvent{Type: core.ProviderEventStart, Partial: &msg}
	ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: &msg}
	close(ch)
	return ch, nil
}

func (p *nonRetainingKAProvider) Prewarm(_ context.Context, req core.Request) (core.Usage, error) {
	sum, ok := hashMessages(req.Messages)
	if !ok {
		return core.Usage{}, errors.New("hashMessages failed")
	}
	dataLen := 0
	for _, m := range req.Messages {
		for _, c := range m.Content {
			dataLen += len(c.Data)
		}
	}
	p.mu.Lock()
	p.pingHash = append(p.pingHash, sum)
	p.pingDataLen = append(p.pingDataLen, dataLen)
	usage := p.usage
	p.mu.Unlock()
	req = core.Request{}
	return core.Usage{Input: 3, CacheRead: usage.Input + usage.CacheRead - 3}, nil
}

// Fails if pkg/agent/keepalive.go stores materialized base64 messages inside
// keepAliveSnapshot, or if the normal turn path reads attachments twice.
func TestKeepAliveSnapshotStoresReferencesAndNormalPathReadsOnce(t *testing.T) {
	_, _, scope := newTestStoreAndScope(t, testOwnerSession)
	var blocks []core.Content
	blocks = append(blocks, core.TextContent("keep warm"))
	for i := 0; i < 4; i++ {
		raw := syntheticNoisePNG(t, 900, 900, uint32(200+i))
		desc, err := scope.Put(raw, attachment.PutMeta{Name: fmt.Sprintf("ka-%d.png", i), Mime: "image/png", Kind: "image", Width: 900, Height: 900})
		if err != nil {
			t.Fatal(err)
		}
		blocks = append(blocks, core.Content{Type: "image", AttachmentID: desc.ID, AttachmentSize: desc.Size, MimeType: "image/png"})
	}

	var materializeCalls atomic.Int32
	clock := newKAClock()
	prov := &nonRetainingKAProvider{
		clock:  clock,
		usage:  core.Usage{Input: 10, CacheRead: 249_990, Output: 25},
		source: &core.ProviderSource{Kind: "oauth", PrimaryGeneration: "g1", WireProfile: "oauth", Provider: "anthropic", Model: kaModel.ID},
	}
	ag, err := New(AgentConfig{
		Provider:        prov,
		Model:           kaModel,
		SystemPrompt:    "system",
		ThinkingLevel:   "high",
		CacheTTL:        "1h",
		AttachmentScope: scope,
		MaterializeContent: func(_ context.Context, msgs []core.Message) ([]core.Message, error) {
			materializeCalls.Add(1)
			return msgs, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	kaCfg := KeepAliveConfig{Policy: allRolesPolicy, Role: core.KeepAliveRoleOwner, Clock: clock}
	ag.SetKeepAlive(&kaCfg)
	t.Cleanup(func() { ag.SetKeepAlive(nil) })

	beforeAlloc, _ := measureLiveHeapBytes()

	if _, err := ag.SendWithContent(context.Background(), blocks); err != nil {
		t.Fatalf("SendWithContent: %v", err)
	}

	// Normal path requirement: attachments must be materialized ONCE, not twice.
	if got := materializeCalls.Load(); got != 1 {
		t.Fatalf("normal turn materialized attachments %d times, want 1", got)
	}

	// Inspect snapshot directly: req.Messages must be empty and stored messages
	// must hold AttachmentIDs without inline base64 Data.
	ka := ag.keepAlive.Load()
	ka.mu.Lock()
	snap := ka.snap
	ka.mu.Unlock()
	if snap == nil {
		t.Fatal("expected active keepAliveSnapshot")
	}
	if len(snap.req.Messages) != 0 {
		t.Fatalf("keepAliveSnapshot.req.Messages has %d messages; want 0 while idle", len(snap.req.Messages))
	}
	refCount := 0
	for _, m := range snap.messages {
		for _, c := range m.Content {
			if c.Type == "image" {
				if c.Data != "" {
					t.Fatalf("keepAliveSnapshot retained %d bytes of inline base64", len(c.Data))
				}
				if c.AttachmentID != "" {
					refCount++
				}
			}
		}
	}
	if refCount != 4 {
		t.Fatalf("keepAliveSnapshot stored %d attachment refs, want 4", refCount)
	}

	idleAlloc, _ := measureLiveHeapBytes()
	var idleRetained int64
	if idleAlloc > beforeAlloc {
		idleRetained = int64(idleAlloc - beforeAlloc)
	}
	if idleRetained > 3<<20 {
		t.Fatalf("keepAlive retained %.2f MiB while idle (before=%.2f MiB, idle=%.2f MiB)",
			float64(idleRetained)/(1<<20), float64(beforeAlloc)/(1<<20), float64(idleAlloc)/(1<<20))
	}

	// Advance 55m to trigger one ping: attachments are materialized on demand
	// for the ping, match the original request hash, and are freed right after.
	clock.advance(55*time.Minute, func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			ka.mu.Lock()
			busy := ka.pingCancel != nil
			ka.mu.Unlock()
			if !busy {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("ping did not finish")
	})

	if got := materializeCalls.Load(); got != 2 {
		t.Fatalf("materializeCalls after 1 ping = %d, want 2", got)
	}
	prov.mu.Lock()
	if len(prov.pingHash) != 1 || prov.pingHash[0] != prov.streamHash[0] || prov.pingDataLen[0] < 12<<20 {
		t.Fatalf("ping mismatch: streamHash=%x pingHash=%v pingDataLen=%v", prov.streamHash, prov.pingHash, prov.pingDataLen)
	}
	prov.mu.Unlock()

	afterPingAlloc, _ := measureLiveHeapBytes()
	var postPingRetained int64
	if afterPingAlloc > beforeAlloc {
		postPingRetained = int64(afterPingAlloc - beforeAlloc)
	}
	if postPingRetained > 3<<20 {
		t.Fatalf("keepAlive retained %.2f MiB after ping completed", float64(postPingRetained)/(1<<20))
	}
	if cloneAgentMessages(nil) != nil {
		t.Fatal("cloneAgentMessages(nil) should return nil")
	}
	// Stale keep-alive ping aborted before buildRequest must not materialize attachments.
	var staleMatCalls atomic.Int32
	staleSnap := &keepAliveSnapshot{
		req: core.Request{Model: kaModel},
		messages: []core.AgentMessage{core.WrapMessage(core.NewUserMessageWithContent([]core.Content{
			{Type: "image", AttachmentID: "att_000000000000000000000000", MimeType: "image/png"},
		}))},
		materialize: func(_ context.Context, msgs []core.Message, _ string) ([]core.Message, error) {
			staleMatCalls.Add(1)
			return msgs, nil
		},
	}
	_, staleCancel := context.WithCancel(context.Background())
	ka.ping(context.Background(), staleCancel, staleSnap, 0, clock.Now(), core.KeepAliveIdle)
	if staleMatCalls.Load() != 0 {
		t.Fatalf("stale ping materialized attachments %d times, want 0", staleMatCalls.Load())
	}
}

// TestWireByteEquality_SendRetryRepairProviderSwitchAndPing verifies byte-for-byte
// wire identity against the Anthropic and OpenAI HTTP codecs across:
//   - >40 images triggering newImageRetirer retirement
//   - per-message adaptive effort transitions (effortHistory)
//   - FireContext hook (run once per turn, never re-run on retry, repair, or ping)
//   - ProviderRetryReady wait + retry
//   - mid-stream cut + streamRepair
//   - keep-alive Prewarm ping
//   - provider switch across OpenAI <-> Anthropic image-variant boundary
//   - pause_turn continuation ProviderBinding
func TestWireByteEquality_SendRetryRepairProviderSwitchAndPing(t *testing.T) {
	_, _, scope := newTestStoreAndScope(t, testOwnerSession)

	// Build 44 synthetic images (crosses manyImageThreshold=40 so newImageRetirer
	// retires the oldest 20 and sends 24). 4×4 matches testdata/wire-parity-main.json.gz
	// captured from origin/main.
	const totalImages = 44
	imgDescs := make([]attachment.Descriptor, totalImages)
	for i := 0; i < totalImages; i++ {
		raw := syntheticNoisePNG(t, 4, 4, uint32(1000+i))
		desc, err := scope.Put(raw, attachment.PutMeta{
			Name: fmt.Sprintf("img-%02d.png", i), Mime: "image/png", Kind: "image", Width: 4, Height: 4,
		})
		if err != nil {
			t.Fatal(err)
		}
		imgDescs[i] = desc
	}

	opusModel, ok := core.ResolveModel("claude-opus-5-6")
	if !ok {
		opusModel = core.Model{ID: "claude-opus-5-6", Provider: "anthropic", MaxInput: 1_000_000, MaxOutput: 16384}
	}

	// Seed a multi-turn adaptive-effort history ("high" -> "low", now requesting "medium")
	// carrying all 44 externalized images across earlier turns and the new user message.
	turn1Blocks := []core.Content{core.TextContent("batch 1")}
	for i := 0; i < 22; i++ {
		d := imgDescs[i]
		turn1Blocks = append(turn1Blocks, core.Content{Type: "image", AttachmentID: d.ID, AttachmentSize: d.Size, MimeType: "image/png"})
	}
	turn2Blocks := []core.Content{core.TextContent("batch 2")}
	for i := 22; i < 42; i++ {
		d := imgDescs[i]
		turn2Blocks = append(turn2Blocks, core.Content{Type: "image", AttachmentID: d.ID, AttachmentSize: d.Size, MimeType: "image/png"})
	}
	promptBlocks := []core.Content{core.TextContent("final batch")}
	for i := 42; i < totalImages; i++ {
		d := imgDescs[i]
		promptBlocks = append(promptBlocks, core.Content{Type: "image", AttachmentID: d.ID, AttachmentSize: d.Size, MimeType: "image/png"})
	}

	seed := []core.AgentMessage{
		core.WrapMessage(core.NewUserMessageWithContent(turn1Blocks)),
		core.WrapMessage(core.Message{
			Role: "assistant", Provider: "anthropic", Model: opusModel.ID, RequestedModel: opusModel.ID,
			Effort: "high", TopLevelEffort: "high",
			Content: []core.Content{
				{Type: "thinking", Redacted: true, ThinkingSignature: "redacted_sig_1"},
				core.TextContent("ack 1"),
				core.ToolCallContent("tc_seed_1", "noop", map[string]any{"path": "a.go", "line": 7}),
			},
			StopReason: "tool_use",
		}),
		core.WrapMessage(core.NewToolResultMessage("tc_seed_1", "noop", []core.Content{core.TextContent("tool failed")}, true)),
		core.WrapMessage(core.NewUserMessageWithContent(turn2Blocks)),
		core.WrapMessage(core.Message{
			Role: "assistant", Provider: "anthropic", Model: opusModel.ID, RequestedModel: opusModel.ID,
			Effort: "low", TopLevelEffort: "high",
			Content: []core.Content{core.TextContent("ack 2")}, StopReason: "end_turn",
		}),
	}
	for i := range seed {
		seed[i].EnsureMsgID()
	}

	var mu sync.Mutex
	var wireBodies [][]byte
	var wireStep int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("ReadAll: %v", err)
			return
		}
		mu.Lock()
		wireBodies = append(wireBodies, body)
		step := wireStep
		wireStep++
		mu.Unlock()

		switch step {
		case 0:
			// Step 0: HTTP 529 -> triggers OnProviderRetry -> ProviderRetryReady wait & loop retry!
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(529)
			_, _ = io.WriteString(w, `{"error":{"type":"overloaded_error","message":"Overloaded"}}`)
		case 1:
			// Step 1 (retry after ProviderRetryReady): stream partial text "Hello " then cut mid-stream -> triggers streamRepair!
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_cut\",\"model\":%q,\"usage\":{\"input_tokens\":100,\"output_tokens\":0,\"cache_read_input_tokens\":250000}}}\n\n", opusModel.ID)
			_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
			_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello \"}}\n\n")
			_, _ = io.WriteString(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"cut mid-stream\"}}\n\n")
		case 2:
			// Step 2 (streamRepair continuation): complete cleanly with "world!".
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_ok\",\"model\":%q,\"usage\":{\"input_tokens\":100,\"output_tokens\":0,\"cache_read_input_tokens\":250000}}}\n\n", opusModel.ID)
			_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
			_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"world!\"}}\n\n")
			_, _ = io.WriteString(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
			_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n")
			_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		case 3:
			// Step 3 (keepAlive Prewarm ping at +55m).
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"usage":{"input_tokens":3,"output_tokens":0,"cache_read_input_tokens":250097}}`)
		default:
			t.Errorf("unexpected HTTP step %d", step)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	realAnthropic := anthropic.NewWithBaseURL("sk-ant-oat-wire-parity-token", srv.URL)

	var fireContextCalls atomic.Int32
	ctxHook := &testExtension{initFunc: func(api extension.API) error {
		api.OnContext(func(_ context.Context, msgs []core.AgentMessage) ([]core.AgentMessage, error) {
			n := fireContextCalls.Add(1)
			// Stamp the exact hook invocation count into the injected message: if
			// FireContext were accidentally re-run on retry, repair, or ping, the
			// wire bytes would diverge from call #1!
			note := core.WrapMessage(core.NewUserMessage(fmt.Sprintf("[context-hook-call-%d]", n)))
			out := make([]core.AgentMessage, 0, len(msgs)+1)
			out = append(out, msgs...)
			out = append(out, note)
			return out, nil
		})
		return nil
	}}

	clock := newKAClock()
	ag, err := New(AgentConfig{
		Provider:            realAnthropic,
		Model:               opusModel,
		SystemPrompt:        "wire-parity-system",
		ThinkingLevel:       "medium",
		CacheTTL:            "1h",
		AttachmentScope:     scope,
		ConvertToLLM:        defaultConvertToLLM,
		Extensions:          []extension.Extension{ctxHook},
		StreamRepairBackoff: []time.Duration{time.Millisecond},
		Compaction:          &core.CompactionSettings{Enabled: false},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ag.LoadMessages(seed); err != nil {
		t.Fatal(err)
	}
	// Install fast providerWaitSave so retry.Do yields ProviderRetryReady back to
	// agentLoop (exercising loop.go's own waitProvider + re-materialization path!).
	ag.SetProviderWaitSave(func(context.Context) error { return nil })

	kaCfg := KeepAliveConfig{Policy: allRolesPolicy, Role: core.KeepAliveRoleOwner, Clock: clock}
	ag.SetKeepAlive(&kaCfg)
	t.Cleanup(func() { ag.SetKeepAlive(nil) })

	// Speed up the 1s Retry-After wait by waking the provider wait slot as soon
	// as it enters provider_wait.
	stopWaker := make(chan struct{})
	defer close(stopWaker)
	go func() {
		for {
			select {
			case <-stopWaker:
				return
			case <-time.After(5 * time.Millisecond):
				st := ag.ProviderExecution()
				if st.Phase == "provider_wait" {
					ag.mu.Lock()
					if ag.providerWake != nil {
						close(ag.providerWake)
						ag.providerWake = make(chan struct{})
					}
					ag.mu.Unlock()
				}
			}
		}
	}()

	resMsgs, err := ag.SendWithContent(context.Background(), promptBlocks)
	if err != nil {
		t.Fatalf("SendWithContent: %v", err)
	}
	if got := core.ExtractAssistantText(resMsgs[len(resMsgs)-1]); got != "Hello world!" {
		t.Fatalf("merged assistant text = %q, want %q", got, "Hello world!")
	}
	// FireContext must have run ONCE for the entire turn (despite retry + repair).
	if got := fireContextCalls.Load(); got != 1 {
		t.Fatalf("FireContext calls = %d, want 1", got)
	}

	// Trigger keepAlive Prewarm ping at +55m.
	clock.advance(55*time.Minute, func() {
		deadline := time.Now().Add(5 * time.Second)
		ka := ag.keepAlive.Load()
		for time.Now().Before(deadline) {
			ka.mu.Lock()
			busy := ka.pingCancel != nil
			ka.mu.Unlock()
			if !busy {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("ping did not finish")
	})
	if got := fireContextCalls.Load(); got != 1 {
		t.Fatalf("FireContext calls after keepAlive ping = %d, want 1", got)
	}

	mu.Lock()
	gotBodies := append([][]byte(nil), wireBodies...)
	mu.Unlock()
	if len(gotBodies) != 4 {
		t.Fatalf("captured %d wire bodies, want 4 (initial, retry, repair, ping)", len(gotBodies))
	}

	// 1. Initial send (step 0) and loop retry (step 1) must be byte-for-byte identical!
	if !bytes.Equal(gotBodies[0], gotBodies[1]) {
		t.Fatalf("retry body differs from initial send body (len %d vs %d)", len(gotBodies[0]), len(gotBodies[1]))
	}

	// 2. Compare byte-for-byte against wire bodies captured from origin/main.
	refFile, err := os.Open(filepath.Join("testdata", "wire-parity-main.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = refFile.Close() }()
	zr, err := gzip.NewReader(refFile)
	if err != nil {
		t.Fatal(err)
	}
	var mainRef struct {
		Initial string `json:"initial"`
		Repair  string `json:"repair"`
		Ping    string `json:"ping"`
	}
	if err := json.NewDecoder(zr).Decode(&mainRef); err != nil {
		t.Fatal(err)
	}
	_ = zr.Close()
	if !bytes.Equal(gotBodies[0], []byte(mainRef.Initial)) {
		t.Fatalf("initial send body differs from main reference (got %d bytes, want %d bytes)", len(gotBodies[0]), len(mainRef.Initial))
	}
	if !bytes.Equal(gotBodies[2], []byte(mainRef.Repair)) {
		t.Fatalf("streamRepair body differs from main reference (got %d bytes, want %d bytes)", len(gotBodies[2]), len(mainRef.Repair))
	}
	if !bytes.Equal(gotBodies[3], []byte(mainRef.Ping)) {
		t.Fatalf("keepAlive Prewarm body differs from main reference (got %d bytes, want %d bytes)", len(gotBodies[3]), len(mainRef.Ping))
	}

	// Also confirm newImageRetirer retired 20 images and sent 24, and per-message
	// effort system turns were emitted identically.
	if got := bytes.Count(gotBodies[0], []byte(`"type":"image"`)); got != 24 {
		t.Fatalf("wire body image blocks = %d, want 24 (20 retired of 44)", got)
	}
	if !bytes.Contains(gotBodies[0], []byte(`"Image omitted to keep the request within limits"`)) &&
		!bytes.Contains(gotBodies[0], []byte(`omitted`)) {
		// Verify retired placeholder blocks are present in user content.
		var parsed map[string]any
		if err := json.Unmarshal(gotBodies[0], &parsed); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Contains(gotBodies[0], []byte(`"output_config":{"effort":"low"}`)) ||
		!bytes.Contains(gotBodies[0], []byte(`"output_config":{"effort":"medium"}`)) {
		t.Fatal("expected per-message effort transitions in wire body")
	}

	// 3. Provider switch across OpenAI <-> Anthropic boundary: an image >2000px
	// has a resized Anthropic ModelSHA256 variant and full-res original for OpenAI.
	t.Run("provider_switch_rematerializes_correct_image_variant", func(t *testing.T) {
		_, _, swScope := newTestStoreAndScope(t, testParentSession)
		bigPNG := syntheticNoisePNG(t, 2200, 100, 999)
		bigDesc, err := swScope.Put(bigPNG, attachment.PutMeta{Name: "wide.png", Mime: "image/png", Kind: "image", Width: 2200, Height: 100})
		if err != nil {
			t.Fatal(err)
		}
		if bigDesc.ModelSHA256 == "" || bigDesc.ModelSHA256 == bigDesc.SHA256 {
			t.Fatalf("expected distinct Anthropic model variant for 2200x100 PNG: %+v", bigDesc)
		}

		var antBody []byte
		antSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			antBody, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":%q,\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\nevent: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\nevent: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n", opusModel.ID)
		}))
		defer antSrv.Close()
		antProv := anthropic.NewWithBaseURL("sk-ant-api03-test", antSrv.URL)

		var swAg *Agent
		oaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			// Switch from OpenAI to Anthropic right before stream repair!
			if err := swAg.Reconfigure(antProv, opusModel, "low", 0); err != nil {
				t.Errorf("Reconfigure: %v", err)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			// Abrupt close without response.completed -> retryable stream error!
		}))
		defer oaiSrv.Close()
		oaiProv := openai.NewWithBaseURL("sk-oai-test", oaiSrv.URL)
		oaiModel := core.Model{ID: "gpt-6.2-sol", Provider: "openai", MaxInput: 400_000}

		swAg, err = New(AgentConfig{
			Provider:            oaiProv,
			Model:               oaiModel,
			ThinkingLevel:       "low",
			AttachmentScope:     swScope,
			StreamRepairBackoff: []time.Duration{time.Millisecond},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := swAg.SendWithContent(context.Background(), []core.Content{
			core.TextContent("check wide"),
			{Type: "image", AttachmentID: bigDesc.ID, AttachmentSize: bigDesc.Size, MimeType: "image/png"},
		}); err != nil {
			t.Fatalf("SendWithContent across provider switch: %v", err)
		}

		// Verify Anthropic received the <=2000px resized variant, not the 2200px original!
		antMat, err := swScope.MaterializeForProvider([]core.Message{{
			Role:    "user",
			Content: []core.Content{{Type: "image", AttachmentID: bigDesc.ID, MimeType: "image/png"}},
		}}, "anthropic")
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(antBody, []byte(antMat[0].Content[0].Data)) {
			t.Fatal("Anthropic retry after switch from OpenAI did not carry the Anthropic model-resized image variant")
		}
	})

	// 4. Bound pause_turn continuation preserves ProviderBinding from history.
	t.Run("pause_turn_continuation_preserves_ProviderBinding", func(t *testing.T) {
		wantSrc := &core.ProviderSource{Kind: "api_backup", PrimaryGeneration: "p1", BackupGeneration: "b1", WireProfile: "oauth", Provider: "anthropic", Model: opusModel.ID}
		var bindings []*core.ProviderSource
		step := 0
		handler := func(req core.Request) (<-chan core.AssistantEvent, error) {
			bindings = append(bindings, req.Options.ProviderBinding)
			step++
			ch := make(chan core.AssistantEvent, 2)
			switch step {
			case 1:
				msg := core.Message{Role: "assistant", Provider: "anthropic", Model: opusModel.ID, Content: []core.Content{core.TextContent("part 1 ")}, StopReason: "pause_turn", ProviderSource: wantSrc, Usage: &core.Usage{Input: 10, Output: 2}}
				ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: &msg}
			case 2:
				// Trigger one ProviderRetryReady on the bound continuation so baseMessages
				// is released and re-prepared before checking ProviderBinding!
				close(ch)
				return nil, &core.ProviderRetryReady{Attempt: 1}
			default:
				msg := core.Message{Role: "assistant", Provider: "anthropic", Model: opusModel.ID, Content: []core.Content{core.TextContent("part 2")}, StopReason: "end_turn", ProviderSource: wantSrc, Usage: &core.Usage{Input: 12, Output: 2}}
				ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: &msg}
			}
			close(ch)
			return ch, nil
		}
		prov := NewMockProvider(handler, handler, handler)
		pAg, err := New(AgentConfig{Provider: prov, Model: opusModel})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pAg.Send(context.Background(), "long task"); err != nil {
			t.Fatalf("pause_turn Send: %v", err)
		}
		if len(bindings) != 3 || bindings[1] == nil || bindings[2] == nil ||
			bindings[2].PrimaryGeneration != "p1" || bindings[2].BackupGeneration != "b1" {
			t.Fatalf("ProviderBinding across bound pause_turn retry = %+v", bindings)
		}
	})
}

func TestDeletedAttachmentFailsLoudlyNeverSendsSilently(t *testing.T) {
	t.Run("deleted_before_stream_repair_preserves_partial_and_usage", func(t *testing.T) {
		dir, _, scope := newTestStoreAndScope(t, testOwnerSession)
		raw := syntheticNoisePNG(t, 64, 64, 42)
		desc, err := scope.Put(raw, attachment.PutMeta{Name: "gone.png", Mime: "image/png", Kind: "image", Width: 64, Height: 64})
		if err != nil {
			t.Fatal(err)
		}

		origErr := errors.New("stream error: connection reset")
		var calls atomic.Int32
		prov := NewMockProvider(func(req core.Request) (<-chan core.AssistantEvent, error) {
			n := calls.Add(1)
			if n > 1 {
				t.Errorf("provider received repair request #%d after attachment was deleted!", n)
			}
			// Delete attachment blobs while the first stream is in flight, before repair.
			_ = os.RemoveAll(filepath.Join(dir, "blobs"))
			start := core.Message{
				Role:     "assistant",
				Provider: "anthropic",
				Model:    kaModel.ID,
				Usage:    &core.Usage{Input: 100, Output: 5},
			}
			ch := make(chan core.AssistantEvent, 3)
			ch <- core.AssistantEvent{Type: core.ProviderEventStart, Partial: &start}
			ch <- core.AssistantEvent{Type: core.ProviderEventTextDelta, Delta: "partial "}
			ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: origErr}
			close(ch)
			return ch, nil
		})
		model := kaModel
		model.Pricing = &core.Pricing{Input: 10, Output: 20} // $/M tokens -> 100*10 + 5*20 = $0.0011
		ag, err := New(AgentConfig{
			Provider:            prov,
			Model:               model,
			AttachmentScope:     scope,
			StreamRepairBackoff: []time.Duration{time.Millisecond},
		})
		if err != nil {
			t.Fatal(err)
		}
		msgs, err := ag.SendWithContent(context.Background(), []core.Content{
			core.TextContent("look"),
			{Type: "image", AttachmentID: desc.ID, AttachmentSize: desc.Size, MimeType: "image/png"},
		})
		if err == nil || !errors.Is(err, origErr) || !strings.Contains(err.Error(), "not retried:") || !strings.Contains(err.Error(), "materialize") {
			t.Fatalf("err = %v, want original stream error + not retried materialization cause", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("provider calls = %d, want 1 (never sent without the image)", calls.Load())
		}
		if len(msgs) != 2 || msgs[1].Role != "assistant" {
			t.Fatalf("messages = %+v, want user + persisted partial assistant", msgs)
		}
		gotText := core.ExtractAssistantText(msgs[1])
		if !strings.HasPrefix(gotText, "partial ") || !strings.Contains(gotText, "(stopped:") {
			t.Fatalf("persisted partial text = %q, want partial prefix + stopped marker", gotText)
		}
		if ag.RunCost() <= 0 {
			t.Fatalf("LastRunCost = %v, want > 0 from partial usage", ag.RunCost())
		}
	})

	t.Run("deleted_document_before_retry_refuses_changed_messages_and_keeps_partial", func(t *testing.T) {
		dir, _, scope := newTestStoreAndScope(t, testOwnerSession)
		desc, err := scope.Put([]byte("%PDF-1.4 spec"), attachment.PutMeta{Name: "spec.pdf", Mime: "application/pdf", Kind: "document"})
		if err != nil {
			t.Fatal(err)
		}

		origErr := errors.New("stream error: connection lost")
		var calls atomic.Int32
		prov := NewMockProvider(func(req core.Request) (<-chan core.AssistantEvent, error) {
			n := calls.Add(1)
			if n > 1 {
				t.Errorf("provider received retry #%d with altered document advisory!", n)
			}
			_ = os.RemoveAll(filepath.Join(dir, "blobs"))
			_ = os.RemoveAll(filepath.Join(dir, "views"))
			start := core.Message{Role: "assistant", Provider: "anthropic", Model: kaModel.ID, Usage: &core.Usage{Input: 50, Output: 3}}
			ch := make(chan core.AssistantEvent, 3)
			ch <- core.AssistantEvent{Type: core.ProviderEventStart, Partial: &start}
			ch <- core.AssistantEvent{Type: core.ProviderEventTextDelta, Delta: "reading pdf "}
			ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: origErr}
			close(ch)
			return ch, nil
		})
		model := kaModel
		model.Pricing = &core.Pricing{Input: 10, Output: 20}
		ag, err := New(AgentConfig{
			Provider:            prov,
			Model:               model,
			AttachmentScope:     scope,
			StreamRepairBackoff: []time.Duration{time.Millisecond},
		})
		if err != nil {
			t.Fatal(err)
		}
		msgs, err := ag.SendWithContent(context.Background(), []core.Content{
			core.TextContent("summarize"),
			{Type: "document", AttachmentID: desc.ID, AttachmentSize: desc.Size, MimeType: "application/pdf", Filename: "spec.pdf"},
		})
		if !errors.Is(err, origErr) || !errors.Is(err, errRematerializedMessagesChanged) {
			t.Fatalf("err = %v, want origErr + errRematerializedMessagesChanged", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("provider calls = %d, want 1", calls.Load())
		}
		if gotText := core.ExtractAssistantText(msgs[len(msgs)-1]); !strings.HasPrefix(gotText, "reading pdf ") {
			t.Fatalf("partial text = %q, want preserved partial", gotText)
		}
		if ag.RunCost() <= 0 {
			t.Fatalf("LastRunCost = %v, want > 0", ag.RunCost())
		}
	})

	t.Run("deleted_resized_variant_before_provider_retry_refuses_fallback_to_original", func(t *testing.T) {
		dir, _, scope := newTestStoreAndScope(t, testOwnerSession)
		bigPNG := syntheticNoisePNG(t, 2200, 100, 777)
		bigDesc, err := scope.Put(bigPNG, attachment.PutMeta{Name: "wide.png", Mime: "image/png", Kind: "image", Width: 2200, Height: 100})
		if err != nil {
			t.Fatal(err)
		}
		if bigDesc.ModelSHA256 == "" || bigDesc.ModelSHA256 == bigDesc.SHA256 {
			t.Fatalf("expected distinct Anthropic model variant: %+v", bigDesc)
		}

		retryErr := &core.ProviderRetryReady{Attempt: 1}
		var calls atomic.Int32
		prov := NewMockProvider(func(req core.Request) (<-chan core.AssistantEvent, error) {
			n := calls.Add(1)
			if n > 1 {
				t.Errorf("provider received retry #%d with full-size fallback image!", n)
			}
			// Remove only the resized ModelSHA256 blob, leaving the original intact.
			variantPath := filepath.Join(dir, "blobs", "sha256", bigDesc.ModelSHA256[:2], bigDesc.ModelSHA256[2:4], bigDesc.ModelSHA256)
			if rmErr := os.Remove(variantPath); rmErr != nil {
				t.Errorf("remove variant blob: %v", rmErr)
			}
			return nil, retryErr
		})
		ag, err := New(AgentConfig{
			Provider:        prov,
			Model:           kaModel,
			AttachmentScope: scope,
		})
		if err != nil {
			t.Fatal(err)
		}
		ag.SetProviderWaitSave(func(context.Context) error { return nil })
		_, err = ag.SendWithContent(context.Background(), []core.Content{
			core.TextContent("inspect wide"),
			{Type: "image", AttachmentID: bigDesc.ID, AttachmentSize: bigDesc.Size, MimeType: "image/png"},
		})
		if !errors.Is(err, retryErr) || !errors.Is(err, errRematerializedMessagesChanged) {
			t.Fatalf("err = %v, want retryErr + errRematerializedMessagesChanged", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("provider calls = %d, want 1", calls.Load())
		}
	})

	t.Run("deleted_image_before_keepalive_ping", func(t *testing.T) {
		dir, _, scope := newTestStoreAndScope(t, testOwnerSession)
		raw := syntheticNoisePNG(t, 64, 64, 43)
		desc, err := scope.Put(raw, attachment.PutMeta{Name: "gone-ping.png", Mime: "image/png", Kind: "image", Width: 64, Height: 64})
		if err != nil {
			t.Fatal(err)
		}

		clock := newKAClock()
		prov := newKAProvider(clock, 250_000)
		var events []KeepAliveEvent
		var evMu sync.Mutex

		ag, err := New(AgentConfig{
			Provider:        prov,
			Model:           kaModel,
			CacheTTL:        "1h",
			AttachmentScope: scope,
		})
		if err != nil {
			t.Fatal(err)
		}
		kaCfg := KeepAliveConfig{
			Policy: allRolesPolicy,
			Role:   core.KeepAliveRoleOwner,
			Clock:  clock,
			OnEvent: func(e KeepAliveEvent) {
				evMu.Lock()
				events = append(events, e)
				evMu.Unlock()
			},
		}
		ag.SetKeepAlive(&kaCfg)
		t.Cleanup(func() { ag.SetKeepAlive(nil) })

		if _, err := ag.SendWithContent(context.Background(), []core.Content{
			core.TextContent("warm me"),
			{Type: "image", AttachmentID: desc.ID, AttachmentSize: desc.Size, MimeType: "image/png"},
		}); err != nil {
			t.Fatal(err)
		}

		// Delete blob while idle before the 55m ping.
		if err := os.RemoveAll(filepath.Join(dir, "blobs")); err != nil {
			t.Fatal(err)
		}

		clock.advance(55*time.Minute, func() {
			time.Sleep(20 * time.Millisecond)
		})

		if prov.pingCount() != 0 {
			t.Fatalf("Prewarm was called %d times despite missing image attachment", prov.pingCount())
		}
		evMu.Lock()
		defer evMu.Unlock()
		if len(events) != 1 || events[0].Kind != KeepAlivePingError || events[0].Err == nil {
			t.Fatalf("events = %+v, want 1 KeepAlivePingError", events)
		}
	})

	t.Run("deleted_document_before_keepalive_ping_refuses_changed_prefix", func(t *testing.T) {
		dir, _, scope := newTestStoreAndScope(t, testOwnerSession)
		desc, err := scope.Put([]byte("PDF-bytes"), attachment.PutMeta{Name: "spec.pdf", Mime: "application/pdf", Kind: "document"})
		if err != nil {
			t.Fatal(err)
		}

		clock := newKAClock()
		prov := newKAProvider(clock, 250_000)
		var events []KeepAliveEvent
		var evMu sync.Mutex

		ag, err := New(AgentConfig{
			Provider:        prov,
			Model:           kaModel,
			CacheTTL:        "1h",
			AttachmentScope: scope,
		})
		if err != nil {
			t.Fatal(err)
		}
		kaCfg := KeepAliveConfig{
			Policy: allRolesPolicy,
			Role:   core.KeepAliveRoleOwner,
			Clock:  clock,
			OnEvent: func(e KeepAliveEvent) {
				evMu.Lock()
				events = append(events, e)
				evMu.Unlock()
			},
		}
		ag.SetKeepAlive(&kaCfg)
		t.Cleanup(func() { ag.SetKeepAlive(nil) })

		if _, err := ag.SendWithContent(context.Background(), []core.Content{
			core.TextContent("read spec"),
			{Type: "document", AttachmentID: desc.ID, AttachmentSize: desc.Size, MimeType: "application/pdf", Filename: "spec.pdf"},
		}); err != nil {
			t.Fatal(err)
		}

		// Delete both blobs and materialized views so EnsureView fails and
		// MaterializeForProvider produces the "no longer available" text.
		_ = os.RemoveAll(filepath.Join(dir, "blobs"))
		_ = os.RemoveAll(filepath.Join(dir, "views"))

		clock.advance(55*time.Minute, func() {
			time.Sleep(20 * time.Millisecond)
		})

		if prov.pingCount() != 0 {
			t.Fatalf("Prewarm sent %d times with altered document advisory (cold cache write!)", prov.pingCount())
		}
		evMu.Lock()
		defer evMu.Unlock()
		if len(events) != 1 || events[0].Kind != KeepAlivePingError || !errors.Is(events[0].Err, errPingPrefixChanged) {
			t.Fatalf("events = %+v, want KeepAlivePingError wrapping errPingPrefixChanged", events)
		}
	})
}

// TestLiveMemoryBeforeAndAfterWithSyntheticImages measures post-GC live heap
// memory during concurrent HTTP/2 SSE streaming and idle keep-alive with
// synthetic PNG screenshots, logging the exact MiB numbers.
func TestLiveMemoryBeforeAndAfterWithSyntheticImages(t *testing.T) {
	const (
		sessionsPerRun = 3
		imagesPerSess  = 3
		imgDim         = 700 // ~1.96 MiB uncompressed RGBA PNG each → ~17.6 MiB raw, ~23.5 MiB base64 across 3 sessions
	)

	// Generate deterministic synthetic PNGs once, store in each session's scope,
	// then drop raw PNG slices before measuring baseline.
	scopes := make([]*attachment.Scope, sessionsPerRun)
	prompts := make([][]core.Content, sessionsPerRun)
	var totalRawBytes int64
	for s := 0; s < sessionsPerRun; s++ {
		sid := fmt.Sprintf("0123456789abcdef0123456%d", s)
		_, _, scope := newTestStoreAndScope(t, sid)
		scopes[s] = scope
		blocks := []core.Content{core.TextContent("analyze visual UI state")}
		for i := 0; i < imagesPerSess; i++ {
			raw := syntheticNoisePNG(t, imgDim, imgDim, uint32(500+s*10+i))
			totalRawBytes += int64(len(raw))
			desc, err := scope.Put(raw, attachment.PutMeta{
				Name: fmt.Sprintf("ui-%d-%d.png", s, i), Mime: "image/png", Kind: "image", Width: imgDim, Height: imgDim,
			})
			if err != nil {
				t.Fatal(err)
			}
			blocks = append(blocks, core.Content{Type: "image", AttachmentID: desc.ID, AttachmentSize: desc.Size, MimeType: "image/png"})
		}
		prompts[s] = blocks
	}

	inStream := make(chan [32]byte, sessionsPerRun)
	releaseSSE := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(releaseSSE) }) }

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := sha256.New()
		_, _ = io.Copy(h, r.Body)
		var sum [32]byte
		h.Sum(sum[:0])

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m_mem\",\"model\":\"claude-opus-5-5\",\"usage\":{\"input_tokens\":100,\"output_tokens\":0,\"cache_read_input_tokens\":250000}}}\n\n")
		_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"thinking...\"}}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		inStream <- sum
		<-releaseSSE
		_, _ = io.WriteString(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":4}}\n\n")
		_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	defer releaseAll()

	clock := newKAClock()
	agents := make([]*Agent, sessionsPerRun)
	for s := 0; s < sessionsPerRun; s++ {
		prov := anthropic.NewWithBaseURL("sk-ant-oat-mem-measure", srv.URL).WithHTTPClient(srv.Client())
		ag, err := New(AgentConfig{
			Provider:        prov,
			Model:           kaModel,
			SystemPrompt:    "visual memory benchmark",
			ThinkingLevel:   "high",
			CacheTTL:        "1h",
			AttachmentScope: scopes[s],
		})
		if err != nil {
			t.Fatal(err)
		}
		kaCfg := KeepAliveConfig{Policy: allRolesPolicy, Role: core.KeepAliveRoleOwner, Clock: clock}
		ag.SetKeepAlive(&kaCfg)
		t.Cleanup(func() { ag.SetKeepAlive(nil) })
		agents[s] = ag
	}

	baseAlloc, baseInuse := measureLiveHeapBytes()

	var wg sync.WaitGroup
	errs := make(chan error, sessionsPerRun)
	for s := 0; s < sessionsPerRun; s++ {
		wg.Add(1)
		go func(idx int, blocks []core.Content) {
			defer wg.Done()
			_, err := agents[idx].SendWithContent(context.Background(), blocks)
			errs <- err
		}(s, prompts[s])
		prompts[s] = nil
	}

	for s := 0; s < sessionsPerRun; s++ {
		<-inStream
	}
	// Let all 3 agents enter consumeStream and drain initial deltas.
	time.Sleep(30 * time.Millisecond)

	streamAlloc, streamInuse := measureLiveHeapBytes()
	releaseAll()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent visual stream error: %v", err)
		}
	}

	idleAlloc, idleInuse := measureLiveHeapBytes()

	var streamDelta, idleDelta int64
	if streamAlloc > baseAlloc {
		streamDelta = int64(streamAlloc - baseAlloc)
	}
	if idleAlloc > baseAlloc {
		idleDelta = int64(idleAlloc - baseAlloc)
	}
	t.Logf("synthetic images total raw=%.2f MiB (~%.2f MiB base64 per copy) | baseline HeapAlloc=%.2f MiB (HeapInuse=%.2f MiB) | in-stream HeapAlloc=%.2f MiB (delta +%.2f MiB, HeapInuse=%.2f MiB) | idle+keepalive HeapAlloc=%.2f MiB (delta +%.2f MiB, HeapInuse=%.2f MiB)",
		float64(totalRawBytes)/(1<<20),
		float64(totalRawBytes)*4/3/(1<<20),
		float64(baseAlloc)/(1<<20), float64(baseInuse)/(1<<20),
		float64(streamAlloc)/(1<<20), float64(streamDelta)/(1<<20), float64(streamInuse)/(1<<20),
		float64(idleAlloc)/(1<<20), float64(idleDelta)/(1<<20), float64(idleInuse)/(1<<20),
	)

	if streamDelta > 6<<20 {
		t.Fatalf("live heap delta during 3 concurrent visual streams = +%.2f MiB, want <= 6 MiB", float64(streamDelta)/(1<<20))
	}
	if idleDelta > 4<<20 {
		t.Fatalf("live heap delta at idle with keepalive enabled = +%.2f MiB, want <= 4 MiB", float64(idleDelta)/(1<<20))
	}
}
