package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// nativeFake is a backend that keeps its own context: it reports the usage
// it is set to, and its compaction leaves compactTo behind (or fails, or
// blocks until cancelled).
type nativeFake struct {
	mu         sync.Mutex
	used       int
	compactTo  int
	compactErr error
	block      bool // CompactContext waits for ctx
	growth     int  // usage each turn adds
	compacts   int
	prompts    []string
	started    chan struct{}
}

func (f *nativeFake) Stream(_ context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
	f.mu.Lock()
	f.used += f.growth
	last := req.Messages[len(req.Messages)-1]
	f.prompts = append(f.prompts, last.Content[0].Text)
	f.mu.Unlock()
	return (&alwaysProvider{text: "ok"}).Stream(context.Background(), req)
}

func (f *nativeFake) ContextUsage(string) (int, int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.used, 1_000_000, true
}

func (f *nativeFake) CompactContext(ctx context.Context, _ string) error {
	f.mu.Lock()
	f.compacts++
	block, err := f.block, f.compactErr
	f.mu.Unlock()
	if block {
		if f.started != nil {
			close(f.started)
		}
		<-ctx.Done()
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.used = f.compactTo
	f.mu.Unlock()
	return nil
}

func (f *nativeFake) StartFreshContext(string, []core.Message) (bool, error) { return false, nil }

func (f *nativeFake) counts() (compacts int, prompts []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.compacts, append([]string(nil), f.prompts...)
}

// newNativeAgent builds an agent on f with the session's and the global
// compact_at, counting the compaction events it emits.
func newNativeAgent(t *testing.T, f *nativeFake, sessionAt, globalAt int) (*Agent, func() []core.AgentEvent) {
	t.Helper()
	settings := core.CompactionWithDefault(globalAt)
	settings.CompactAt = sessionAt
	a, err := New(AgentConfig{
		Provider:       f,
		Model:          core.Model{ID: "fakeagent/neon", Provider: "fakeagent"},
		Tools:          core.NewRegistry(),
		Compaction:     settings,
		PromptCacheKey: core.PromptCacheKey("native-auto"),
	})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var events []core.AgentEvent
	a.Subscribe(func(e core.AgentEvent) {
		if e.Type == core.AgentEventCompactionStart || e.Type == core.AgentEventCompactionEnd {
			mu.Lock()
			events = append(events, e)
			mu.Unlock()
		}
	})
	return a, func() []core.AgentEvent {
		mu.Lock()
		defer mu.Unlock()
		return append([]core.AgentEvent(nil), events...)
	}
}

func TestNativeAutoCompactAtThreshold(t *testing.T) {
	for _, tc := range []struct {
		name                string
		sessionAt, globalAt int
	}{
		{"session compact_at", 350_000, 0},
		{"global compact_at", 0, 350_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &nativeFake{used: 400_000, compactTo: 40_000}
			var commits []core.CompactionCommit
			a, events := newNativeAgent(t, f, tc.sessionAt, tc.globalAt)
			a.SetCompactionCommit(func(_ context.Context, c core.CompactionCommit) error {
				commits = append(commits, c)
				return nil
			})
			if _, err := a.Send(context.Background(), "next task"); err != nil {
				t.Fatal(err)
			}
			compacts, prompts := f.counts()
			if compacts != 1 {
				t.Fatalf("compactions = %d, want 1", compacts)
			}
			if len(prompts) != 1 || prompts[0] != "next task" {
				t.Fatalf("prompts = %q, want the user's prompt delivered after compacting", prompts)
			}
			if len(commits) != 1 {
				t.Fatalf("commits = %d, want 1", len(commits))
			}
			p := commits[0].Payload
			if p.TokensBefore != 400_000 || p.TokensAfter != 40_000 || !strings.HasSuffix(p.Summary, " compacted its own context (/compact).") {
				t.Fatalf("payload = %+v", p)
			}
			ev := events()
			if len(ev) != 2 || ev[1].Compaction == nil || ev[1].Error != nil {
				t.Fatalf("compaction events = %+v", ev)
			}
			msgs := a.Messages()
			if msgs[0].Role != "compaction_summary" || a.state.CompactionEpoch != 1 {
				t.Fatalf("context starts with %s, epoch %d", msgs[0].Role, a.state.CompactionEpoch)
			}
		})
	}
}

func TestNativeAutoCompactOffWithoutThreshold(t *testing.T) {
	f := &nativeFake{used: 734_000, compactTo: 40_000}
	a, events := newNativeAgent(t, f, 0, 0)
	if _, err := a.Send(context.Background(), "go on"); err != nil {
		t.Fatal(err)
	}
	if compacts, prompts := f.counts(); compacts != 0 || len(prompts) != 1 {
		t.Fatalf("compactions = %d prompts = %q, want none and the prompt sent", compacts, prompts)
	}
	if ev := events(); len(ev) != 0 {
		t.Fatalf("compaction events = %+v", ev)
	}
}

// A backend that cannot get under the threshold is asked once, not every
// turn: the next attempt waits until usage grows a quarter of the threshold
// past what the attempt left, and is released when usage drops below it.
func TestNativeAutoCompactDoesNotLoop(t *testing.T) {
	f := &nativeFake{used: 400_000, compactTo: 380_000, growth: 10_000}
	a, _ := newNativeAgent(t, f, 350_000, 0)
	for i := range 3 {
		if _, err := a.Send(context.Background(), "turn"); err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
	}
	// 400k → compact → 380k, turns grow it to 410k: under 380k+87.5k.
	if compacts, prompts := f.counts(); compacts != 1 || len(prompts) != 3 {
		t.Fatalf("compactions = %d prompts = %d, want 1 and 3", compacts, len(prompts))
	}
	f.mu.Lock()
	f.used = 470_000
	f.mu.Unlock()
	if _, err := a.Send(context.Background(), "turn"); err != nil {
		t.Fatal(err)
	}
	if compacts, _ := f.counts(); compacts != 2 {
		t.Fatalf("compactions = %d after growing past the hold, want 2", compacts)
	}
}

func TestNativeAutoCompactDueReleasesHoldUnderThreshold(t *testing.T) {
	if due, hold := nativeCompactDue(360_000, 350_000, 380_000); due || hold != 380_000 {
		t.Fatalf("over threshold within hold: due=%v hold=%d", due, hold)
	}
	if due, hold := nativeCompactDue(100_000, 350_000, 380_000); due || hold != 0 {
		t.Fatalf("under threshold: due=%v hold=%d, want the hold released", due, hold)
	}
	if due, _ := nativeCompactDue(360_000, 350_000, 0); !due {
		t.Fatal("over threshold without hold should compact")
	}
	if got := nativeCompactThreshold(&core.CompactionSettings{Enabled: true, CompactAt: 1000, ReserveTokens: 16384, KeepRecent: 20000}); got < 36384 {
		t.Fatalf("threshold %d not floored", got)
	}
}

func TestNativeAutoCompactFailureKeepsTheTurn(t *testing.T) {
	f := &nativeFake{used: 400_000, compactErr: errors.New("Fake Agent has no command to compact its context: start fresh instead")}
	a, events := newNativeAgent(t, f, 350_000, 0)
	for range 2 {
		if _, err := a.Send(context.Background(), "still here"); err != nil {
			t.Fatalf("the turn failed: %v", err)
		}
	}
	compacts, prompts := f.counts()
	if compacts != 1 || len(prompts) != 2 || prompts[1] != "still here" {
		t.Fatalf("compactions = %d prompts = %q, want one attempt and both prompts", compacts, prompts)
	}
	ev := events()
	if len(ev) != 2 || ev[1].Error == nil {
		t.Fatalf("compaction events = %+v, want a failed end", ev)
	}
	if a.Messages()[0].Role == "compaction_summary" {
		t.Fatal("a failed compaction was recorded")
	}
}

func TestNativeAutoCompactCancelled(t *testing.T) {
	f := &nativeFake{used: 400_000, block: true, started: make(chan struct{})}
	a, _ := newNativeAgent(t, f, 350_000, 0)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := a.Send(ctx, "never sent")
		done <- err
	}()
	<-f.started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the run hung on a cancelled compaction")
	}
	if _, prompts := f.counts(); len(prompts) != 0 {
		t.Fatalf("prompts = %q after cancelling", prompts)
	}
	if a.state.CompactionEpoch != 0 || a.IsRunning() {
		t.Fatalf("epoch %d running %v after cancel", a.state.CompactionEpoch, a.IsRunning())
	}
	// The agent is usable again, and the next run compacts.
	f.mu.Lock()
	f.block, f.compactTo = false, 40_000
	f.mu.Unlock()
	if _, err := a.Send(context.Background(), "again"); err != nil {
		t.Fatal(err)
	}
	if compacts, prompts := f.counts(); compacts != 2 || len(prompts) != 1 {
		t.Fatalf("compactions = %d prompts = %q", compacts, prompts)
	}
}

// A run that stops mid-turn for an approval answers it: the backend's turn is
// still open, so it is not asked to compact then.
func TestNativeAutoCompactSkipsMidTurn(t *testing.T) {
	msgs := []core.AgentMessage{
		core.WrapMessage(core.NewUserMessage("do it")),
		core.WrapMessage(core.Message{Role: "assistant", Content: []core.Content{core.ToolCallContent("t1", "approve", nil)}}),
		core.WrapMessage(core.NewToolResultMessage("t1", "approve", []core.Content{core.TextContent("yes")}, false)),
	}
	if !midBackendTurn(msgs) {
		t.Fatal("a pending approval is mid-turn")
	}
	if midBackendTurn(append(msgs, core.WrapMessage(core.Message{Role: "assistant", Content: []core.Content{core.TextContent("done")}}), core.WrapMessage(core.NewUserMessage("next")))) {
		t.Fatal("a new prompt after a finished turn is a boundary")
	}
}
