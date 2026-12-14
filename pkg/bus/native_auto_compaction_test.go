package bus

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/agent"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

// overThresholdBackend is an ACP-like backend that keeps its own context and
// reports 400k tokens from its first turn until it compacts.
type overThresholdBackend struct {
	mu       sync.Mutex
	used     int
	reported bool
}

func (b *overThresholdBackend) Stream(_ context.Context, _ core.Request) (<-chan core.AssistantEvent, error) {
	b.mu.Lock()
	b.reported = true
	b.mu.Unlock()
	ch := make(chan core.AssistantEvent, 2)
	msg := core.Message{Role: "assistant", Content: []core.Content{core.TextContent("ok")}, StopReason: "end_turn", Timestamp: time.Now().Unix()}
	ch <- core.AssistantEvent{Type: core.ProviderEventStart, Partial: &msg}
	ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: &msg}
	close(ch)
	return ch, nil
}

func (b *overThresholdBackend) ContextUsage(string) (int, int, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used, 1_000_000, b.reported
}

func (b *overThresholdBackend) CompactContext(context.Context, string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.used = 40_000
	return nil
}

func (b *overThresholdBackend) StartFreshContext(string, []core.Message) (bool, error) {
	return false, nil
}

// A /compact after an earlier one: the context then starts with the earlier
// boundary's summary, which is not a message in the tree, so naming it as the
// cut left the second compaction unsaveable.
func TestRepeatedNativeCompactionIsSaved(t *testing.T) {
	rt, ag, store, id := startPruneAtContextStart(t)
	ended := make(chan CompactionEnded, 2)
	rt.Bus.Subscribe(func(e CompactionEnded) { ended <- e })
	for i := range 2 {
		if err := rt.Bus.Execute(CompactSession{}); err != nil {
			t.Fatal(err)
		}
		select {
		case e := <-ended:
			if e.Err != nil || e.Payload == nil {
				t.Fatalf("compaction %d: err %v payload %v", i, e.Err, e.Payload)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("compaction did not settle")
		}
	}
	_, reopened := reopenContext(t, store, id)
	assertSameContext(t, ag.Messages(), reopened)
}

// The automatic compaction an ACP backend runs at compact_at is saved as a
// boundary, and a reopen rebuilds the same context.
func TestAutoNativeCompactionIsSaved(t *testing.T) {
	store, err := session.NewFileStore(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	s := store.Create()
	if err := store.Save(s); err != nil {
		t.Fatal(err)
	}
	settings := core.CompactionWithDefault(350_000)
	ag, err := agent.New(agent.AgentConfig{Provider: &overThresholdBackend{used: 400_000}, Model: core.Model{ID: "fakeagent/neon", Provider: "fakeagent"}, Tools: core.NewRegistry(), Compaction: settings})
	if err != nil {
		t.Fatal(err)
	}
	p := &catomicPersister{store: store, sess: s, attempted: make(chan struct{})}
	rt, err := NewSessionRuntime(RuntimeConfig{SessionID: s.ID, Agent: ag, Persister: p})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rt.Close)
	compacted := make(chan CompactionEnded, 2)
	rt.Bus.Subscribe(func(e CompactionEnded) { compacted <- e })
	ran := make(chan RunEnded, 2)
	rt.Bus.Subscribe(func(e RunEnded) { ran <- e })
	for _, text := range []string{"first", "second"} {
		if err := rt.Bus.Execute(SendPrompt{Text: text}); err != nil {
			t.Fatal(err)
		}
		select {
		case e := <-ran:
			if e.Err != nil {
				t.Fatalf("%s: %v", text, e.Err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("run did not end")
		}
	}
	select {
	case e := <-compacted:
		if e.Err != nil || e.Payload == nil || e.Payload.TokensBefore != 400_000 || e.Payload.TokensAfter != 40_000 {
			t.Fatalf("compaction = %+v", e)
		}
	case <-time.After(2 * time.Second):
		// Each subscriber is dispatched on its own goroutine, so RunEnded can
		// arrive before CompactionEnded is delivered.
		t.Fatal("no automatic compaction")
	}
	if len(compacted) != 0 {
		t.Fatal("compacted more than once")
	}
	// The turn's own save is asynchronous; Flush is what shutdown does.
	if err := rt.Flush(); err != nil {
		t.Fatal(err)
	}
	tree, reopened := reopenContext(t, store, s.ID)
	assertSameContext(t, ag.Messages(), reopened)
	boundaries := 0
	for _, e := range tree.Path() {
		if e.Type == session.EntryCompaction {
			boundaries++
		}
	}
	if boundaries != 1 {
		t.Fatalf("boundaries = %d, want 1", boundaries)
	}
	// It ran before the second prompt: the first turn is kept, whole.
	if got := contextShape(reopened); len(reopened) != 5 || reopened[0].Role != "compaction_summary" {
		t.Fatalf("reopened context = %s, want the summary and both turns", got)
	}
}
