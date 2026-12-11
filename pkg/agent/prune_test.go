package agent

// Agent-level tests for context pruning (context_mode = "prune") in the
// foreground: the prune turn runs instead of a compaction, reuses the ordinary
// request (cached prefix), falls back to the compaction of always, and never
// leaves anything behind when it is not applied.

import (
	"context"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/prune"
)

const pruneTriggerMark = "has reached the compaction threshold"

var pfPricing = &core.Pricing{Input: 1, Output: 1}

func isPruneRequest(req core.Request) bool {
	for _, m := range req.Messages {
		if m.Role == "user" && strings.Contains(m.Content[0].Text, pruneTriggerMark) {
			return true
		}
	}
	return false
}

// pfProvider answers ordinary requests from normal and prune turns from
// prune; nil ends a turn with plain text. Every request is recorded. While
// gate is set, prune calls wait for it or for their context.
type pfProvider struct {
	mu      sync.Mutex
	reqs    []core.Request
	nNormal int
	nPrune  int
	normal  func(n int) *core.Message
	prune   func(n int, req core.Request) *core.Message
	gate    chan struct{}
	entered chan struct{}
}

func (p *pfProvider) Stream(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
	p.mu.Lock()
	p.reqs = append(p.reqs, req)
	isPrune := isPruneRequest(req)
	var m *core.Message
	if isPrune {
		p.nPrune++
		n := p.nPrune
		p.mu.Unlock()
		if p.entered != nil && n == 1 {
			close(p.entered)
		}
		if p.gate != nil {
			select {
			case <-p.gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if p.prune != nil {
			m = p.prune(n, req)
		}
	} else {
		p.nNormal++
		n := p.nNormal
		p.mu.Unlock()
		if p.normal != nil {
			m = p.normal(n)
		}
	}
	if m == nil {
		m = &core.Message{Role: "assistant", Content: []core.Content{core.TextContent("ok")}, StopReason: "end_turn"}
	}
	m.Timestamp = time.Now().UnixMilli()
	ch := make(chan core.AssistantEvent, 2)
	ch <- core.AssistantEvent{Type: core.ProviderEventStart, Partial: m}
	ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: m}
	close(ch)
	return ch, nil
}

func (p *pfProvider) requests() []core.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]core.Request(nil), p.reqs...)
}

func (p *pfProvider) pruneCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.nPrune
}

// pfSummarizer writes the summary of a fallback compaction.
type pfSummarizer struct {
	mu    sync.Mutex
	calls int
	fail  bool
}

func (s *pfSummarizer) Stream(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
	s.mu.Lock()
	s.calls++
	s.mu.Unlock()
	if s.fail {
		return nil, errors.New("summarizer down")
	}
	m := core.Message{Role: "assistant", Content: []core.Content{core.TextContent("FALLBACK SUMMARY")}, StopReason: "end_turn",
		Usage: &core.Usage{Input: 100, Output: 10}, Timestamp: time.Now().UnixMilli()}
	ch := make(chan core.AssistantEvent, 2)
	ch <- core.AssistantEvent{Type: core.ProviderEventStart, Partial: &m}
	ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: &m}
	close(ch)
	return ch, nil
}

func (s *pfSummarizer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// pfBigResult is ~20K tokens of tool output.
var pfBigResult = strings.Repeat("filler bytes ", 6200)

// pfConversation is a closed task: the user's request, four heavy probe
// calls and a short answer anchored at a small usage, so the next ordinary
// request starts below the threshold.
func pfConversation() []core.AgentMessage {
	msgs := []core.AgentMessage{core.WrapMessage(core.NewUserMessage("go ahead"))}
	for i := range 4 {
		id := "probe-" + string(rune('a'+i))
		msgs = append(msgs,
			core.WrapMessage(core.Message{Role: "assistant", Content: []core.Content{core.ToolCallContent(id, "probe", map[string]any{"n": i})}}),
			core.WrapMessage(core.NewToolResultMessage(id, "probe", []core.Content{core.TextContent(pfBigResult)}, false)))
	}
	msgs = append(msgs, core.WrapMessage(core.Message{Role: "assistant", Content: []core.Content{core.TextContent("probes finished")},
		StopReason: "end_turn", Usage: &core.Usage{Input: 1000, Output: 10}}))
	ensureMsgIDs(msgs)
	return msgs
}

const pfNote = "Probe batch over the corpus: the probe tool ran with exit status zero and returned bulk filler output, " +
	"no defects or identifiers worth keeping, nothing pending from this span. Later checks continue from the next step " +
	"with the remaining corpus files; the raw output is only filler and carries no figures, paths or commits to remember. " +
	"Each call read one shard of the corpus in order, shards a to d, and none of them raised a warning or a retry."

func pfApply(ranges ...string) *core.Message {
	var folds []any
	for _, r := range ranges {
		folds = append(folds, map[string]any{"range": r, "note": pfNote})
	}
	return &core.Message{Role: "assistant", StopReason: "tool_use", Usage: &core.Usage{Input: 500, CacheRead: 90000, Output: 400},
		Content: []core.Content{core.ToolCallContent("prune-"+core.NewMsgID(), prune.ToolName, map[string]any{"action": "apply", "folds": folds})}}
}

func pfValidApply(int, core.Request) *core.Message { return pfApply("R1", "R2", "R3", "R4") }

// pfGrow is the first ordinary reply: a tool call whose usage puts the
// context over the threshold.
func pfGrow(n int) *core.Message {
	if n == 1 {
		return &core.Message{Role: "assistant", StopReason: "tool_use", Usage: &core.Usage{Input: 90000, Output: 10},
			Content: []core.Content{core.ToolCallContent("q1", "quick", map[string]any{})}}
	}
	return nil
}

type pfFix struct {
	ag   *Agent
	prov *pfProvider
	sum  *pfSummarizer
	hold chan struct{} // releases the "hold" tool (background fixture)

	mu     sync.Mutex
	events []core.AgentEvent
}

func (f *pfFix) eventsOf(typ string) []core.AgentEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.AgentEvent
	for _, e := range f.events {
		if e.Type == typ {
			out = append(out, e)
		}
	}
	return out
}

func pfSettings(prune bool) core.CompactionSettings {
	return core.CompactionSettings{Enabled: true, ReserveTokens: 1000, KeepRecent: 8000, CompactAt: 40000, TrimDisabled: true, Prune: prune}
}

// newPF builds an agent over pfConversation with a 200K window and a soft
// threshold of 39K; the trim is off so the prune is what runs.
func newPF(t *testing.T, mode bool, prov *pfProvider) *pfFix {
	t.Helper()
	return newPFWith(t, mode, prov, nil)
}

func newPFWith(t *testing.T, mode bool, prov *pfProvider, adjust func(*AgentConfig)) *pfFix {
	t.Helper()
	f := &pfFix{prov: prov, sum: &pfSummarizer{}}
	reg := core.NewRegistry()
	if err := reg.Register(core.Tool{Name: "quick", Parameters: []byte(`{"type":"object"}`), Effect: core.EffectReadOnly,
		Execute: func(context.Context, map[string]any, func(core.Result)) (core.Result, error) {
			return core.TextResult("quick done"), nil
		}}); err != nil {
		t.Fatal(err)
	}
	settings := pfSettings(mode)
	cfg := AgentConfig{
		Provider: prov, Model: core.Model{ID: "pf", MaxInput: 200000, Pricing: pfPricing}, Tools: reg, Compaction: &settings,
		SystemPrompt: "You are the test agent.", MaxTurns: 10, MaxRunDuration: 20 * time.Second,
		CompactSummarizer: func(m core.Model) (core.Provider, core.Model, string) { return f.sum, m, "" },
	}
	if adjust != nil {
		adjust(&cfg)
	}
	ag, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.ag = ag
	ag.Subscribe(func(e core.AgentEvent) {
		f.mu.Lock()
		f.events = append(f.events, e)
		f.mu.Unlock()
	})
	if err := ag.LoadState(pfConversation(), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ag.Abort() })
	return f
}

func (f *pfFix) send(t *testing.T) error {
	t.Helper()
	_, err := f.ag.Send(context.Background(), "next step")
	f.ag.Drain(5 * time.Second)
	return err
}

func toolNames(specs []core.ToolSpec) []string {
	var out []string
	for _, s := range specs {
		out = append(out, s.Name)
	}
	return out
}

// Compact mode is today's behaviour: no prune tool in any request, no prune
// turn, and the threshold compacts.
func TestPrune_CompactModeUnchanged(t *testing.T) {
	f := newPF(t, false, &pfProvider{normal: pfGrow, prune: pfValidApply})
	if err := f.send(t); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.ag.tools.Get(prune.ToolName); ok {
		t.Fatal("compact mode registered the prune tool")
	}
	reqs := f.prov.requests()
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want 2 ordinary ones", len(reqs))
	}
	for i, r := range reqs {
		if isPruneRequest(r) {
			t.Fatalf("request %d is a prune turn", i)
		}
		if got := toolNames(r.Tools); !reflect.DeepEqual(got, []string{"quick"}) {
			t.Fatalf("request %d tools %v", i, got)
		}
	}
	if f.sum.count() != 1 || len(f.eventsOf(core.AgentEventContextTrimmed)) != 0 {
		t.Fatalf("summaries=%d trims=%d, want one compaction", f.sum.count(), len(f.eventsOf(core.AgentEventContextTrimmed)))
	}
	end := f.eventsOf(core.AgentEventCompactionEnd)
	if len(end) != 1 || end[0].Compaction == nil || end[0].Compaction.PruneFallback != nil {
		t.Fatalf("compaction end %+v", end)
	}
}

// A valid prune replaces the compaction: the conversation carries the notes,
// the user's words stay literal, the event hands the originals to the tree,
// and the prune's cost is charged to the run.
func TestPrune_InsteadOfCompact(t *testing.T) {
	f := newPF(t, true, &pfProvider{normal: pfGrow, prune: pfValidApply})
	before := f.ag.Messages()
	if err := f.send(t); err != nil {
		t.Fatal(err)
	}
	if f.sum.count() != 0 || len(f.eventsOf(core.AgentEventCompactionStart)) != 0 {
		t.Fatal("a valid prune still compacted")
	}
	if f.prov.pruneCalls() != 1 {
		t.Fatalf("%d prune calls, want 1", f.prov.pruneCalls())
	}
	trims := f.eventsOf(core.AgentEventContextTrimmed)
	if len(trims) != 1 || trims[0].Prune == nil || trims[0].Trim != nil {
		t.Fatalf("trim events %+v", trims)
	}
	p := trims[0].Prune
	if len(p.Spec.Folds) != 4 || p.Reason != "" || p.Attempts != 1 || p.Usage == nil {
		t.Fatalf("payload %+v", p)
	}
	if n := len(trims[0].TrimOriginals); n != len(before)+3 {
		t.Fatalf("originals has %d messages, want the %d before the prune", n, len(before)+3)
	}
	got := f.ag.Messages()
	notes := 0
	for _, m := range got {
		if core.IsPruneNote(m) {
			notes++
		}
		if m.Role == "tool_result" && m.Content[0].Text == pfBigResult {
			t.Fatal("a folded output is still in the context")
		}
	}
	if notes != 4 {
		t.Fatalf("%d notes in the context, want 4", notes)
	}
	for _, text := range []string{"go ahead", "next step"} {
		found := false
		for _, m := range got {
			if m.Role == "user" && m.Content[0].Text == text {
				found = true
			}
		}
		if !found {
			t.Fatalf("user message %q is gone", text)
		}
	}
	if f.ag.CompactionEpoch() != 1 {
		t.Fatalf("epoch %d, want 1", f.ag.CompactionEpoch())
	}
	reqs := f.prov.requests()
	last := reqs[len(reqs)-1]
	if isPruneRequest(last) || !strings.Contains(last.Messages[1].Content[0].Text, "Pruned by you") {
		t.Fatalf("the request after the prune does not carry the notes: %q", last.Messages[1].Content[0].Text)
	}
	usage := core.Usage{Input: 500, CacheRead: 90000, Output: 400}
	want := pfPricing.Cost(core.Usage{Input: 90000, Output: 10}) + pfPricing.Cost(usage) + pfPricing.Cost(core.Usage{})
	if got := f.ag.RunCost(); math.Abs(got-want) > 1e-9 {
		t.Fatalf("run cost %v, want %v (prune included)", got, want)
	}
	if n := len(f.eventsOf(core.AgentEventCompactionUsage)); n != 1 {
		t.Fatalf("%d usage events, want one per prune call", n)
	}
}

// The prune turn is the ordinary request plus the trigger: same system
// prompt, same tools, same options, and the previous request's messages as a
// prefix — so it reads the conversation from the cache.
func TestPrune_RequestSharesCachedPrefix(t *testing.T) {
	f := newPF(t, true, &pfProvider{normal: pfGrow, prune: pfValidApply})
	if err := f.send(t); err != nil {
		t.Fatal(err)
	}
	reqs := f.prov.requests()
	if len(reqs) < 2 || isPruneRequest(reqs[0]) || !isPruneRequest(reqs[1]) {
		t.Fatalf("want an ordinary request then the prune turn, got %d", len(reqs))
	}
	prev, pr := reqs[0], reqs[1]
	if pr.System != prev.System || !reflect.DeepEqual(pr.Tools, prev.Tools) || pr.Model.ID != prev.Model.ID {
		t.Fatal("system, tools or model differ from the ordinary request")
	}
	if !reflect.DeepEqual(toolNames(pr.Tools), []string{"prune", "quick"}) {
		t.Fatalf("tools %v", toolNames(pr.Tools))
	}
	if pr.Options.CacheRetention != prev.Options.CacheRetention || pr.Options.PromptCacheKey != prev.Options.PromptCacheKey ||
		pr.Options.ThinkingLevel != prev.Options.ThinkingLevel {
		t.Fatal("cache or thinking options differ from the ordinary request")
	}
	if !reflect.DeepEqual(pr.Messages[:len(prev.Messages)], prev.Messages) {
		t.Fatal("the prune request does not extend the previous request")
	}
	// Then the reply and its tool result, then the trigger, last.
	rest := pr.Messages[len(prev.Messages):]
	if len(rest) != 3 || rest[0].Role != "assistant" || rest[1].Role != "tool_result" || !strings.Contains(rest[2].Content[0].Text, "FOLDABLE RANGES") {
		t.Fatalf("tail of the prune request: %+v", rest)
	}
	if pr.Options.MaxTokens == nil || *pr.Options.MaxTokens != 32000 {
		t.Fatalf("max tokens %v", pr.Options.MaxTokens)
	}
}

// Two counted applies rejected after the free retry: compact as always, and
// the compaction records why.
func TestPrune_FallbackAfterTwoApplies(t *testing.T) {
	f := newPF(t, true, &pfProvider{normal: pfGrow, prune: func(int, core.Request) *core.Message { return pfApply("R1") }})
	if err := f.send(t); err != nil {
		t.Fatal(err)
	}
	if n := f.prov.pruneCalls(); n != 3 {
		t.Fatalf("%d prune calls, want 1 free + 2 counted", n)
	}
	if f.sum.count() != 1 {
		t.Fatalf("%d summaries, want the fallback compaction", f.sum.count())
	}
	end := f.eventsOf(core.AgentEventCompactionEnd)
	if len(end) != 1 || end[0].Compaction == nil {
		t.Fatalf("compaction end %+v", end)
	}
	fb := end[0].Compaction.PruneFallback
	if fb == nil || fb.Reason != core.PruneFallbackInvalid || fb.Attempts != 2 || fb.FreeRetries != 1 || !slices.Contains(fb.Rejections, "min_folds") || fb.Calls != 3 {
		t.Fatalf("prune fallback %+v", fb)
	}
	for _, m := range f.ag.Messages() {
		if core.IsPruneNote(m) {
			t.Fatal("a rejected prune left a note")
		}
	}
	// The rejection reached the model verbatim, as the tool's result.
	reqs := f.prov.requests()
	second := reqs[2]
	tr := second.Messages[len(second.Messages)-1]
	if tr.Role != "tool_result" || !tr.IsError || !strings.HasPrefix(tr.Content[0].Text, "prune rejected:") {
		t.Fatalf("second prune call ends with %+v", tr)
	}
}

// A context whose floor cannot be pruned below the bar makes no call.
func TestPrune_FallbackInfeasibleNoCall(t *testing.T) {
	prov := &pfProvider{normal: pfGrow, prune: pfValidApply}
	f := newPF(t, true, prov)
	if err := f.ag.LoadState([]core.AgentMessage{
		core.WrapMessage(core.NewUserMessage("go ahead")),
		core.WrapMessage(core.Message{Role: "assistant", Content: []core.Content{core.TextContent("one closed reply " + pfBigResult)},
			StopReason: "end_turn", Usage: &core.Usage{Input: 1000}}),
	}, 0); err != nil {
		t.Fatal(err)
	}
	if err := f.send(t); err != nil {
		t.Fatal(err)
	}
	if prov.pruneCalls() != 0 {
		t.Fatal("an infeasible prune called the model")
	}
	end := f.eventsOf(core.AgentEventCompactionEnd)
	if len(end) != 1 || end[0].Compaction == nil || end[0].Compaction.PruneFallback == nil || end[0].Compaction.PruneFallback.Reason != core.PruneFallbackInfeasible {
		t.Fatalf("compaction end %+v", end)
	}
}

// A floor above MaxKeepRatio of the conversation cannot pass validation
// whatever the model writes, so no call is made even when a trim would be
// worth it.
func TestPrune_FallbackFloorAboveKeepRatioNoCall(t *testing.T) {
	grow := func(n int) *core.Message {
		if n == 1 {
			return &core.Message{Role: "assistant", StopReason: "tool_use", Usage: &core.Usage{Input: 120000, Output: 10},
				Content: []core.Content{core.ToolCallContent("q1", "quick", map[string]any{})}}
		}
		return nil
	}
	prov := &pfProvider{normal: grow, prune: pfValidApply}
	f := newPFWith(t, true, prov, func(c *AgentConfig) { c.Compaction.CompactAt = 100000 })
	small := func(s string) core.AgentMessage {
		return core.WrapMessage(core.Message{Role: "assistant", Content: []core.Content{core.TextContent(s)}, StopReason: "end_turn", Usage: &core.Usage{Input: 1000}})
	}
	user := func(s string) core.AgentMessage { return core.WrapMessage(core.NewUserMessage(s)) }
	// Human units (the floor) are ~40% of the conversation, above the 35%
	// MaxKeepRatio, yet small enough next to the window for a trim to pay off.
	if err := f.ag.LoadState([]core.AgentMessage{
		user(pfBigResult[:48000]), small("one " + pfBigResult[:48000]),
		user("next"), small("two " + pfBigResult[:48000]),
		user(pfBigResult[:48000]), small("three " + pfBigResult[:48000]),
		user("go"),
	}, 0); err != nil {
		t.Fatal(err)
	}
	if err := f.send(t); err != nil {
		t.Fatal(err)
	}
	if prov.pruneCalls() != 0 {
		t.Fatal("a prune that cannot satisfy MaxKeepRatio called the model")
	}
	end := f.eventsOf(core.AgentEventCompactionEnd)
	if len(end) != 1 || end[0].Compaction == nil || end[0].Compaction.PruneFallback == nil || end[0].Compaction.PruneFallback.Reason != core.PruneFallbackInfeasible {
		t.Fatalf("compaction end %+v", end)
	}
}

// A prune that failed is not tried again in the same epoch, even when its
// fallback compaction fails too and the next boundary is still over.
func TestPrune_NotRetriedSameEpoch(t *testing.T) {
	prov := &pfProvider{
		normal: func(n int) *core.Message {
			if n <= 2 {
				return &core.Message{Role: "assistant", StopReason: "tool_use", Usage: &core.Usage{Input: 90000, Output: 10},
					Content: []core.Content{core.ToolCallContent("q"+string(rune('0'+n)), "quick", map[string]any{})}}
			}
			return nil
		},
		prune: func(int, core.Request) *core.Message { return pfApply("R1") },
	}
	f := newPF(t, true, prov)
	f.sum.fail = true
	if err := f.send(t); err != nil {
		t.Fatal(err)
	}
	if n := prov.pruneCalls(); n != 3 {
		t.Fatalf("%d prune calls, want one prune turn (3 calls)", n)
	}
	if f.sum.count() < 2 {
		t.Fatalf("%d summaries, want the fallback at both boundaries", f.sum.count())
	}
}

// Every tool call of a prune reply gets its result, or the next request of
// the turn would be rejected by the provider.
func TestPrune_AnswersEveryToolCall(t *testing.T) {
	prov := &pfProvider{normal: pfGrow, prune: func(n int, _ core.Request) *core.Message {
		if n == 1 {
			return &core.Message{Role: "assistant", StopReason: "tool_use", Content: []core.Content{
				core.ToolCallContent("o1", prune.ToolName, map[string]any{"action": "outline"}),
				core.ToolCallContent("x1", "quick", map[string]any{}),
				core.ToolCallContent("o2", prune.ToolName, map[string]any{"action": "outline"}),
			}}
		}
		return pfApply("R1", "R2", "R3", "R4")
	}}
	f := newPF(t, true, prov)
	if err := f.send(t); err != nil {
		t.Fatal(err)
	}
	var second core.Request
	for _, r := range prov.requests() {
		if isPruneRequest(r) {
			second = r
		}
	}
	tail := second.Messages[len(second.Messages)-4:]
	if tail[0].Role != "assistant" {
		t.Fatalf("tail %+v", tail)
	}
	for i, id := range []string{"o1", "x1", "o2"} {
		if tail[i+1].Role != "tool_result" || tail[i+1].ToolCallID != id {
			t.Fatalf("call %s has no result: %+v", id, tail[i+1])
		}
	}
	if tail[1].IsError || !strings.Contains(tail[1].Content[0].Text, "FOLDABLE RANGES") {
		t.Fatalf("the outline was not answered: %+v", tail[1])
	}
	if len(f.eventsOf(core.AgentEventContextTrimmed)) != 1 {
		t.Fatal("the prune was not applied after the free outline")
	}
}

// Stop during the prune turn ends the run with nothing applied, emitted or
// recorded.
func TestPrune_StopCancels(t *testing.T) {
	prov := &pfProvider{normal: pfGrow, prune: pfValidApply, gate: make(chan struct{}), entered: make(chan struct{})}
	f := newPF(t, true, prov)
	done := make(chan error, 1)
	go func() {
		_, err := f.ag.Send(context.Background(), "next step")
		done <- err
	}()
	select {
	case <-prov.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("prune turn never started")
	}
	before := f.ag.Messages()
	f.ag.Abort()
	if err := <-done; err == nil {
		t.Fatal("stopped run reported success")
	}
	f.ag.Drain(5 * time.Second)
	if len(f.eventsOf(core.AgentEventContextTrimmed)) != 0 || len(f.eventsOf(core.AgentEventCompactionStart)) != 0 || f.sum.count() != 0 {
		t.Fatal("a stopped prune was applied or fell back")
	}
	got := f.ag.Messages()
	if len(got) < len(before) || f.ag.CompactionEpoch() != 0 {
		t.Fatalf("conversation changed: %d -> %d messages, epoch %d", len(before), len(got), f.ag.CompactionEpoch())
	}
	for _, m := range got {
		if core.IsPruneNote(m) {
			t.Fatal("a note was left behind")
		}
	}
}

// The prune tool refuses to run from an ordinary turn.
func TestPruneTool_OutsideTurnRejected(t *testing.T) {
	prov := &pfProvider{normal: func(n int) *core.Message {
		if n == 1 {
			return &core.Message{Role: "assistant", StopReason: "tool_use",
				Content: []core.Content{core.ToolCallContent("p1", prune.ToolName, map[string]any{"action": "apply"})}}
		}
		return nil
	}}
	f := newPF(t, true, prov)
	if err := f.send(t); err != nil {
		t.Fatal(err)
	}
	var res *core.AgentMessage
	for _, m := range f.ag.Messages() {
		if m.Role == "tool_result" && m.ToolCallID == "p1" {
			res = &m
		}
	}
	if res == nil || !res.IsError || !strings.Contains(res.Content[0].Text, "prune only runs when the harness asks for it") {
		t.Fatalf("result %+v", res)
	}
	if prov.pruneCalls() != 0 {
		t.Fatal("a prune turn ran")
	}
}
