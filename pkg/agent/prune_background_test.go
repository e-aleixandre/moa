package agent

// Agent-level tests for the prune class of the background job (sessions and
// owners): the prune runs off the request path over the frozen prefix P, is
// adopted at a boundary or at idle with the same checks as a summary, is
// discarded by every invalidation, and falls back to the summary job.

import (
	"context"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/extension"
)

const pfbHard = 99000

// newPFBG is newPF with background compaction on a 100K window: soft 39K,
// hard 99K.
func newPFBG(t *testing.T, prov *pfProvider) (*pfFix, context.CancelFunc) {
	t.Helper()
	f := &pfFix{prov: prov, sum: &pfSummarizer{}}
	reg := core.NewRegistry()
	hold := make(chan struct{})
	for _, tl := range []core.Tool{
		{Name: "quick", Parameters: []byte(`{"type":"object"}`), Effect: core.EffectReadOnly,
			Execute: func(context.Context, map[string]any, func(core.Result)) (core.Result, error) {
				return core.TextResult("quick done"), nil
			}},
		{Name: "hold", Parameters: []byte(`{"type":"object"}`), Effect: core.EffectShell,
			Execute: func(ctx context.Context, _ map[string]any, _ func(core.Result)) (core.Result, error) {
				select {
				case <-hold:
				case <-ctx.Done():
				}
				return core.TextResult("held"), nil
			}},
	} {
		if err := reg.Register(tl); err != nil {
			t.Fatal(err)
		}
	}
	settings := pfSettings(true)
	ag, err := New(AgentConfig{
		Provider: prov, Model: core.Model{ID: "pf", MaxInput: 100000, Pricing: pfPricing}, Tools: reg, Compaction: &settings,
		SystemPrompt: "You are the test agent.", MaxTurns: 10, MaxRunDuration: 20 * time.Second,
		CompactSummarizer: func(m core.Model) (core.Provider, core.Model, string) { return f.sum, m, "" },
	})
	if err != nil {
		t.Fatal(err)
	}
	f.ag = ag
	ag.Subscribe(func(e core.AgentEvent) {
		f.mu.Lock()
		f.events = append(f.events, e)
		f.mu.Unlock()
	})
	ctx, cancel := context.WithCancel(context.Background())
	ag.SetBackgroundCompaction(ctx, nil)
	if err := ag.LoadState(pfConversation(), 0); err != nil {
		t.Fatal(err)
	}
	f.hold = hold
	t.Cleanup(func() {
		prov.open()
		select {
		case <-hold:
		default:
			close(hold)
		}
		ag.Abort()
		cancel()
		ag.WaitBackgroundCompaction()
	})
	return f, cancel
}

func (p *pfProvider) open() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gate != nil {
		select {
		case <-p.gate:
		default:
			close(p.gate)
		}
	}
}

func (p *pfProvider) waitEntered(t *testing.T) {
	t.Helper()
	select {
	case <-p.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the prune turn never started")
	}
}

func gatedPF(normal func(int) *core.Message, prune func(int, core.Request) *core.Message) *pfProvider {
	return &pfProvider{normal: normal, prune: prune, gate: make(chan struct{}), entered: make(chan struct{})}
}

func growTo(input int) func(int) *core.Message {
	return func(n int) *core.Message {
		if n == 1 {
			return &core.Message{Role: "assistant", StopReason: "tool_use", Usage: &core.Usage{Input: input, Output: 10},
				Content: []core.Content{core.ToolCallContent("q1", "quick", map[string]any{})}}
		}
		return nil
	}
}

func (f *pfFix) prunes() []core.AgentEvent {
	var out []core.AgentEvent
	for _, e := range f.eventsOf(core.AgentEventContextTrimmed) {
		if e.Prune != nil {
			out = append(out, e)
		}
	}
	return out
}

func countNotes(msgs []core.AgentMessage) int {
	n := 0
	for _, m := range msgs {
		if core.IsPruneNote(m) {
			n++
		}
	}
	return n
}

// Between soft and hard the request does not wait: it leaves with the
// literal context while the prune runs, and the prune is adopted at idle with
// everything appended after P literal behind it. The prune request is the
// same boundary's ordinary request plus the trigger (cached prefix).
func TestBackgroundPrune_AdoptedAtIdle(t *testing.T) {
	prov := gatedPF(growTo(90000), pfValidApply)
	f, _ := newPFBG(t, prov)
	if err := f.send(t); err != nil {
		t.Fatal(err)
	}
	prov.waitEntered(t)
	if s := f.ag.BackgroundCompaction(); !s.Active {
		t.Fatalf("no pending job after the run: %+v", s)
	}
	reqs := prov.requests()
	var normal []core.Request
	var pr core.Request
	for _, r := range reqs {
		if isPruneRequest(r) {
			pr = r
		} else {
			normal = append(normal, r)
		}
	}
	if len(normal) != 2 {
		t.Fatalf("%d ordinary requests, want 2 (the second literal, not waiting)", len(normal))
	}
	last := normal[1]
	if strings.Contains(last.Messages[1].Content[0].Text, "Pruned by you") {
		t.Fatal("the request below hard waited for the prune")
	}
	if pr.System != last.System || !reflect.DeepEqual(pr.Tools, last.Tools) ||
		!reflect.DeepEqual(pr.Messages[:len(pr.Messages)-1], last.Messages) || !strings.Contains(pr.Messages[len(pr.Messages)-1].Content[0].Text, "FOLDABLE RANGES") {
		t.Fatal("the background prune request is not the boundary's ordinary request plus the trigger")
	}
	before := f.ag.Messages()
	prov.open()
	f.ag.WaitBackgroundCompaction()
	f.ag.Drain(5 * time.Second)

	got := f.ag.Messages()
	if countNotes(got) != 4 || len(f.prunes()) != 1 || f.sum.count() != 0 {
		t.Fatalf("notes=%d prunes=%d summaries=%d", countNotes(got), len(f.prunes()), f.sum.count())
	}
	if s := f.ag.BackgroundCompaction(); s.Active {
		t.Fatalf("job still pending: %+v", s)
	}
	// The tail after P (the reply of the literal request) is untouched.
	if a, b := got[len(got)-1], before[len(before)-1]; a.MsgID != b.MsgID || !reflect.DeepEqual(a.Content, b.Content) {
		t.Fatal("the tail after P changed")
	}
	if e := f.prunes()[0]; len(e.TrimOriginals) != len(before) {
		t.Fatalf("originals %d, want the %d messages before adoption", len(e.TrimOriginals), len(before))
	}
	if f.ag.CompactionEpoch() != 1 {
		t.Fatalf("epoch %d", f.ag.CompactionEpoch())
	}
	// The next run sends the pruned context.
	if err := f.send(t); err != nil {
		t.Fatal(err)
	}
	reqs = prov.requests()
	if !strings.Contains(reqs[len(reqs)-1].Messages[1].Content[0].Text, "Pruned by you") {
		t.Fatal("the next request does not carry the notes")
	}
}

// Every replacement of the source, Stop and a real model change discard a
// pending prune; a same-model refresh keeps it.
func TestBackgroundPrune_Invalidated(t *testing.T) {
	for _, tc := range []struct {
		name  string
		act   func(t *testing.T, f *pfFix)
		keeps bool
	}{
		{"stop", func(t *testing.T, f *pfFix) { f.ag.Abort() }, false},
		{"idle_cancel", func(t *testing.T, f *pfFix) {
			if !f.ag.CancelBackgroundCompaction() {
				t.Fatal("no pending job to cancel")
			}
		}, false},
		{"model_change", func(t *testing.T, f *pfFix) {
			if err := f.ag.SetModel(nil, core.Model{ID: "other", MaxInput: 100000}); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"window_change", func(t *testing.T, f *pfFix) {
			if err := f.ag.Reconfigure(nil, core.Model{ID: "pf", MaxInput: 200000, Pricing: pfPricing}, "", 40000); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"fresh", func(t *testing.T, f *pfFix) {
			if p, err := f.ag.StartFresh(); err != nil || p == nil {
				t.Fatalf("fresh: %v %v", p, err)
			}
		}, false},
		{"clear", func(t *testing.T, f *pfFix) {
			if err := f.ag.Reset(); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"load", func(t *testing.T, f *pfFix) {
			if err := f.ag.LoadState([]core.AgentMessage{core.WrapMessage(core.NewUserMessage("other branch"))}, 0); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"rewind", func(t *testing.T, f *pfFix) {
			msgs, epoch := f.ag.SnapshotConversation()
			if err := f.ag.RestoreConversation(msgs[:len(msgs)-2], epoch); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"manual_compact", func(t *testing.T, f *pfFix) {
			if _, err := f.ag.Compact(context.Background(), ""); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"same_model_refresh", func(t *testing.T, f *pfFix) {
			if err := f.ag.Reconfigure(nil, core.Model{ID: "pf", MaxInput: 100000, Pricing: pfPricing}, "high", 40000); err != nil {
				t.Fatal(err)
			}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prov := gatedPF(growTo(90000), pfValidApply)
			f, _ := newPFBG(t, prov)
			if err := f.send(t); err != nil {
				t.Fatal(err)
			}
			prov.waitEntered(t)
			tc.act(t, f)
			prov.open()
			f.ag.WaitBackgroundCompaction()
			f.ag.Drain(5 * time.Second)
			if s := f.ag.BackgroundCompaction(); s.Active {
				t.Fatalf("job still pending: %+v", s)
			}
			got := f.ag.Messages()
			if !tc.keeps {
				if len(f.prunes()) != 0 || countNotes(got) != 0 {
					t.Fatal("an obsolete prune was adopted")
				}
				return
			}
			if len(f.prunes()) != 1 || countNotes(got) != 4 {
				t.Fatal("a same-model refresh discarded the prune")
			}
		})
	}
}

// At hard the request waits for the prune job, which is adopted at the
// boundary: the request leaves pruned, and the run's state showed waiting.
func TestBackgroundPrune_HardWaits(t *testing.T) {
	prov := gatedPF(growTo(pfbHard+500), pfValidApply)
	f, _ := newPFBG(t, prov)
	done := make(chan error, 1)
	go func() { done <- f.send(t) }()
	prov.waitEntered(t)
	deadline := time.Now().Add(5 * time.Second)
	for !f.ag.BackgroundCompaction().Waiting {
		if time.Now().After(deadline) {
			t.Fatal("the request at hard did not wait for the prune")
		}
		time.Sleep(5 * time.Millisecond)
	}
	prov.open()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var normal []core.Request
	for _, r := range prov.requests() {
		if !isPruneRequest(r) {
			normal = append(normal, r)
		}
	}
	if len(normal) != 2 || !strings.Contains(normal[1].Messages[1].Content[0].Text, "Pruned by you") {
		t.Fatalf("the request after the wait is not pruned (%d ordinary requests)", len(normal))
	}
	if f.sum.count() != 0 || len(f.prunes()) != 1 {
		t.Fatal("the prune was not what was adopted")
	}
}

// A steer that arrives while the prune runs lands after P and stays literal
// once the prune is adopted at the next boundary; so does the tool exchange
// it arrived during.
func TestBackgroundPrune_SteerStaysLiteral(t *testing.T) {
	prov := gatedPF(func(n int) *core.Message {
		switch n {
		case 1:
			return growTo(90000)(1)
		case 2:
			return &core.Message{Role: "assistant", StopReason: "tool_use", Content: []core.Content{core.ToolCallContent("h1", "hold", map[string]any{})}}
		}
		return nil
	}, pfValidApply)
	f, _ := newPFBG(t, prov)
	done := make(chan error, 1)
	go func() { done <- f.send(t) }()
	prov.waitEntered(t)
	f.ag.Steer(core.SteerItem{ID: "steer-1", Text: "steer during the prune"})
	prov.open()
	// The prune finishes while the run is active: not adopted at idle.
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.ag.mu.Lock()
		j := f.ag.bgJob
		finished := j != nil && j.isDone()
		f.ag.mu.Unlock()
		if finished {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the prune never finished")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(f.hold)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := f.ag.Messages()
	if countNotes(got) != 4 {
		t.Fatalf("%d notes, want the prune adopted at the boundary", countNotes(got))
	}
	var steer, held bool
	for _, m := range got {
		if m.Role == "user" && m.Content[0].Text == "steer during the prune" {
			steer = true
		}
		if m.Role == "tool_result" && m.ToolCallID == "h1" {
			held = true
		}
	}
	if !steer || !held {
		t.Fatalf("tail lost: steer=%v hold=%v", steer, held)
	}
	reqs := prov.requests()
	last := reqs[len(reqs)-1]
	if !strings.Contains(last.Messages[1].Content[0].Text, "Pruned by you") {
		t.Fatal("the request after adoption is not pruned")
	}
}

// A prune that cannot be applied falls back to the summary job in the same
// boundary, which records why.
func TestBackgroundPrune_ChainedFallback(t *testing.T) {
	for _, tc := range []struct {
		name   string
		prune  func(int, core.Request) *core.Message
		load   []core.AgentMessage
		reason string
		calls  int
	}{
		{"invalid", func(int, core.Request) *core.Message { return pfApply("R1") }, nil, core.PruneFallbackInvalid, 3},
		{"infeasible", pfValidApply, []core.AgentMessage{
			core.WrapMessage(core.NewUserMessage("go ahead")),
			core.WrapMessage(core.Message{Role: "assistant", Content: []core.Content{core.TextContent("one closed reply " + pfBigResult)},
				StopReason: "end_turn", Usage: &core.Usage{Input: 1000}}),
		}, core.PruneFallbackInfeasible, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prov := &pfProvider{normal: growTo(pfbHard + 500), prune: tc.prune}
			f, _ := newPFBG(t, prov)
			if tc.load != nil {
				if err := f.ag.LoadState(tc.load, 0); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.send(t); err != nil {
				t.Fatal(err)
			}
			if n := prov.pruneCalls(); n != tc.calls {
				t.Fatalf("%d prune calls, want %d", n, tc.calls)
			}
			var end *core.AgentEvent
			for _, e := range f.eventsOf(core.AgentEventCompactionEnd) {
				if e.BackgroundJobID != 0 && e.Error == nil {
					end = &e
				}
			}
			if end == nil || end.Compaction == nil || end.Compaction.PruneFallback == nil || end.Compaction.PruneFallback.Reason != tc.reason {
				t.Fatalf("background compaction end %+v", end)
			}
			if f.sum.count() != 1 || len(f.prunes()) != 0 {
				t.Fatalf("summaries=%d prunes=%d", f.sum.count(), len(f.prunes()))
			}
		})
	}
}

// One job at a time: while the prune is pending, later boundaries over the
// threshold start nothing else.
func TestBackgroundPrune_OneJobAtATime(t *testing.T) {
	prov := gatedPF(func(n int) *core.Message {
		if n <= 3 {
			return &core.Message{Role: "assistant", StopReason: "tool_use", Usage: &core.Usage{Input: 90000, Output: 10},
				Content: []core.Content{core.ToolCallContent("q"+string(rune('0'+n)), "quick", map[string]any{})}}
		}
		return nil
	}, pfValidApply)
	f, _ := newPFBG(t, prov)
	if err := f.send(t); err != nil {
		t.Fatal(err)
	}
	prov.waitEntered(t)
	if n := prov.pruneCalls(); n != 1 || f.sum.count() != 0 {
		t.Fatalf("prune calls=%d summaries=%d, want a single pending prune", n, f.sum.count())
	}
	starts := 0
	for _, e := range f.eventsOf(core.AgentEventBackgroundCompaction) {
		if e.BackgroundCompaction != nil && e.BackgroundCompaction.Active && !e.BackgroundCompaction.Waiting {
			starts++
		}
	}
	if starts != 1 {
		t.Fatalf("%d job starts", starts)
	}
}

// A prefix changed in place (through the supported context hook, same
// MsgIDs) is caught by the content signatures: the prune over the old P is
// discarded, never applied onto a conversation it was not computed from.
func TestBackgroundPrune_ChangedPrefixInvalidates(t *testing.T) {
	prov := gatedPF(growTo(90000), pfValidApply)
	f, _ := newPFBG(t, prov)
	const changed = "context hook changed the existing prefix"
	var calls atomic.Int32
	ext := &testExtension{initFunc: func(api extension.API) error {
		api.OnContext(func(ctx context.Context, msgs []core.AgentMessage) ([]core.AgentMessage, error) {
			// 1: first request; 2: the prune request; 3: the request that
			// leaves while the prune runs, which rewrites P.
			if calls.Add(1) != 3 {
				return msgs, nil
			}
			select {
			case <-prov.entered:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			msgs[0].Content[0].Text = changed
			return msgs, nil
		})
		return nil
	}}
	host, ok := f.ag.hooks.(*extension.Host)
	if !ok {
		t.Fatal("harness: agent did not install the real extension host")
	}
	if err := host.Load(ext); err != nil {
		t.Fatal(err)
	}
	if err := f.send(t); err != nil {
		t.Fatal(err)
	}
	if got := f.ag.Messages()[0].Content[0].Text; got != changed {
		t.Fatalf("harness: hook did not rewrite P: %q", got)
	}
	prov.open()
	f.ag.WaitBackgroundCompaction()
	f.ag.Drain(5 * time.Second)
	if len(f.prunes()) != 0 || countNotes(f.ag.Messages()) != 0 {
		t.Fatal("a prune over a changed prefix was adopted")
	}
	if f.ag.BackgroundCompaction().Active {
		t.Fatal("obsolete job remained active")
	}
}
