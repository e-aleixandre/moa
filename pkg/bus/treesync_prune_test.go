package bus

import (
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

// A fold note is the model's working copy of a pruned span. It lives in the
// agent's messages, and RunEnded syncs every message the tree does not hold
// yet: without the guard the note would become a transcript message nobody
// wrote, and after the next reload the rebuilt note would be appended again.
func TestTreeSyncer_PruneNotesNeverPersisted(t *testing.T) {
	b := NewLocalBus()
	defer b.Close()
	fa := &fakeAgent{}
	sctx := newTestSessionContext(b, fa)
	sctx.Tree = session.NewTree()
	RegisterHandlers(sctx)
	RegisterTreeSyncer(b, sctx)

	originals := []core.AgentMessage{
		msgWithID("user", "go", "u1"),
		msgWithID("assistant", "working", "a1"),
		msgWithID("user", "next", "u2"),
	}
	spec := core.PruneSpec{Folds: []core.PruneFold{{FromMsgID: "a1", ToMsgID: "a1", NoteMsgID: "prune-p1-f0", Text: "[Pruned by you: worked]"}}}
	pruned := core.ApplyPrune(originals, spec)
	fa.mu.Lock()
	fa.messages = append(pruned, msgWithID("assistant", "after", "a2"))
	fa.mu.Unlock()

	payload := &core.PrunePayload{ID: "p1", Spec: spec, PruneTelemetry: core.PruneTelemetry{TokensBefore: 200000, TokensAfterEst: 30000, Attempts: 1}}
	b.Publish(ContextTrimmed{SessionID: "test-session", Prune: payload, Marker: NewPruneMarker(payload), Originals: originals})
	b.Drain(time.Second)
	b.Publish(RunEnded{SessionID: "test-session"})
	b.Drain(time.Second)

	check := func(tree *session.Tree) {
		t.Helper()
		var order []string
		for _, e := range tree.Path() {
			switch e.Type {
			case session.EntryMessage:
				if core.IsPruneNote(e.Message) || e.Message.MsgID == "prune-p1-f0" {
					t.Fatal("a prune note was persisted as a message")
				}
				order = append(order, e.Message.MsgID)
			case session.EntryPrune:
				order = append(order, "PRUNE")
			}
		}
		if got := len(order); got != 5 || order[3] != "PRUNE" || order[1] != "a1" {
			t.Fatalf("tree order = %v, want originals, then the prune, then a2", order)
		}
	}
	check(sctx.Tree)

	// Reopen: the agent is restored with the rebuilt (pruned) context and
	// the next run end syncs it again.
	entries, leaf := sctx.Tree.Snapshot()
	reloaded, err := session.NewTreeFromEntries(entries, leaf)
	if err != nil {
		t.Fatal(err)
	}
	msgs, _ := reloaded.BuildContext()
	b2 := NewLocalBus()
	defer b2.Close()
	fa2 := &fakeAgent{}
	fa2.messages = msgs
	sctx2 := newTestSessionContext(b2, fa2)
	sctx2.Tree = reloaded
	RegisterHandlers(sctx2)
	RegisterTreeSyncer(b2, sctx2)
	b2.Publish(RunEnded{SessionID: "test-session"})
	b2.Drain(time.Second)
	check(sctx2.Tree)

	last := entries[len(entries)-2]
	if last.Type != session.EntryPrune || last.ID != last.Message.MsgID {
		t.Fatalf("prune entry = %+v", last)
	}
	if last.Prune.Telemetry.TokensBefore != 200000 || len(last.Prune.Spec.Folds) != 1 {
		t.Fatalf("prune data = %+v", last.Prune)
	}
}
