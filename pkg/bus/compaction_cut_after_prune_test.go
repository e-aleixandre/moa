package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/agent"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

// nativeContextProvider is a backend that keeps its own context (an ACP agent
// such as Antigravity): /compact and /start-fresh keep every moa message, so
// the cut is the first message of the agent's context.
type nativeContextProvider struct{}

func (nativeContextProvider) Stream(context.Context, core.Request) (<-chan core.AssistantEvent, error) {
	return nil, errors.New("not used")
}
func (nativeContextProvider) ContextUsage(string) (int, int, bool) { return 150000, 200000, true }
func (nativeContextProvider) CompactContext(context.Context, string) error {
	return nil
}
func (nativeContextProvider) StartFreshContext(string, []core.Message) (bool, error) {
	return true, nil
}

// pruneAtContextStartSession is the shape of session 7b4d5a0b on 11/12: a
// fresh cut kept from a1, and a later prune folded a1..a2, so the agent's
// context starts with the fold note, which is not a message in the tree.
func pruneAtContextStartSession(t *testing.T) (*session.FileStore, *session.Session) {
	t.Helper()
	tree := session.NewTree()
	for _, m := range []core.AgentMessage{
		msgWithID("user", "old question", "u0"),
		msgWithID("assistant", "old answer", "a0"),
		msgWithID("assistant", "folded start", "a1"),
		msgWithID("assistant", "folded end", "a2"),
	} {
		tree.Append(session.Entry{Type: session.EntryMessage, Message: m})
	}
	fresh := &core.FreshPayload{FirstKeptMsgID: "a1", TokensBefore: 200000, TokensAfter: 60000}
	tree.Append(session.Entry{Type: session.EntryFresh, Message: *NewFreshMarker(fresh), Fresh: session.FreshData{FirstKeptEntryID: "a1"}})
	for _, m := range []core.AgentMessage{
		msgWithID("user", "next question", "u2"),
		msgWithID("assistant", "next answer", "a3"),
	} {
		tree.Append(session.Entry{Type: session.EntryMessage, Message: m})
	}
	spec := core.PruneSpec{Folds: []core.PruneFold{{FromMsgID: "a1", ToMsgID: "a2", NoteMsgID: "prune-3e6a52a1eaab4f6f-f0", Text: "[Pruned by you: a1–a2]"}}}
	pp := &core.PrunePayload{ID: "3e6a52a1eaab4f6f", Spec: spec}
	tree.Append(session.Entry{Type: session.EntryPrune, Message: *NewPruneMarker(pp), Prune: session.PruneData{Spec: spec}})

	store, err := session.NewFileStore(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	s := store.Create()
	s.Entries, s.LeafID = tree.Snapshot()
	if err := store.Save(s); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	return store, loaded
}

func startPruneAtContextStart(t *testing.T) (*SessionRuntime, *agent.Agent, *session.FileStore, string) {
	t.Helper()
	store, loaded := pruneAtContextStartSession(t)
	ag, err := agent.New(agent.AgentConfig{Provider: nativeContextProvider{}, Model: core.Model{ID: "agy.native", MaxInput: 200000}, Tools: core.NewRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	p := &catomicPersister{store: store, sess: loaded, attempted: make(chan struct{})}
	rt, err := NewSessionRuntime(RuntimeConfig{SessionID: loaded.ID, Agent: ag, Persister: p, InitialEntries: loaded.Entries, InitialLeafID: loaded.LeafID})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rt.Close)
	if got := contextShape(ag.Messages()); got != "user:prune-3e6a52a1eaab4f6f-f0 user:u2 assistant:a3" {
		t.Fatalf("fixture context = %s, want the fold note first", got)
	}
	return rt, ag, store, loaded.ID
}

func contextShape(msgs []core.AgentMessage) string {
	s := ""
	for i, m := range msgs {
		if i > 0 {
			s += " "
		}
		s += m.Role + ":" + m.MsgID
	}
	return s
}

// reopenContext is what a restart rebuilds from the saved file.
func reopenContext(t *testing.T, store *session.FileStore, id string) (*session.Tree, []core.AgentMessage) {
	t.Helper()
	s, err := store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := session.NewTreeFromEntries(s.Entries, s.LeafID)
	if err != nil {
		t.Fatal(err)
	}
	msgs, _ := tree.BuildContext()
	return tree, msgs
}

func assertSameContext(t *testing.T, live, reopened []core.AgentMessage) {
	t.Helper()
	if contextShape(live) != contextShape(reopened) {
		t.Fatalf("reopened context %s, live %s", contextShape(reopened), contextShape(live))
	}
	for i := range live {
		if fmt.Sprint(live[i].Content) != fmt.Sprint(reopened[i].Content) {
			t.Fatalf("message %d (%s) differs after reopen", i, live[i].MsgID)
		}
	}
}

func assertTranscriptKept(t *testing.T, tree *session.Tree, ids ...string) {
	t.Helper()
	seen := map[string]bool{}
	for _, m := range tree.AllMessages() {
		seen[m.MsgID] = true
		if core.IsPruneNote(m) {
			t.Fatal("a fold note reached the transcript")
		}
	}
	for _, id := range ids {
		if !seen[id] {
			t.Fatalf("transcript lost %s", id)
		}
	}
}

// A /compact (or /prepare-compact) on a backend that keeps its own context
// keeps every message, so its cut is the first message of the context: here
// the fold note. The note is rebuilt from its prune entry and is not a tree
// message; the boundary must name the first message of the folded span, which
// a reopen folds back into the same note.
func TestCompactionCutOnPruneNoteIsSaved(t *testing.T) {
	rt, ag, store, id := startPruneAtContextStart(t)
	ended := make(chan CompactionEnded, 1)
	rt.Bus.Subscribe(func(e CompactionEnded) { ended <- e })
	if err := rt.Bus.Execute(CompactSession{}); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-ended:
		if e.Err != nil {
			t.Fatalf("compaction not saved: %v", e.Err)
		}
		if e.Payload == nil {
			t.Fatal("nothing compacted")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("compaction did not settle")
	}

	tree, reopened := reopenContext(t, store, id)
	var boundary *session.Entry
	for _, e := range tree.Path() {
		if e.Type == session.EntryCompaction {
			boundary = &e
		}
	}
	if boundary == nil || boundary.Compaction.FirstKeptEntryID != "a1" {
		t.Fatalf("boundary = %+v, want its cut at a1, the first message of the fold", boundary)
	}
	live := ag.Messages()
	if live[0].Role != "compaction_summary" || live[1].MsgID != "prune-3e6a52a1eaab4f6f-f0" {
		t.Fatalf("live context = %s", contextShape(live))
	}
	assertSameContext(t, live, reopened)
	assertTranscriptKept(t, tree, "u0", "a0", "a1", "a2", "u2", "a3")
}

// /start-fresh on the same backend keeps every message too. A fresh cut naming
// the note was saved without complaint, and the reopened context came back
// empty: no message carries the note's ID, so nothing was ever collected.
func TestFreshCutOnPruneNoteReopensSameContext(t *testing.T) {
	rt, ag, store, id := startPruneAtContextStart(t)
	if err := rt.Bus.Execute(StartFreshSession{}); err != nil {
		t.Fatal(err)
	}
	rt.Bus.Drain(time.Second)
	if err := rt.Flush(); err != nil {
		t.Fatal(err)
	}
	tree, reopened := reopenContext(t, store, id)
	var fresh *session.Entry
	for _, e := range tree.Path() {
		if e.Type == session.EntryFresh {
			fresh = &e
		}
	}
	if fresh == nil || fresh.Fresh.FirstKeptEntryID != "a1" {
		t.Fatalf("fresh entry = %+v, want its cut at a1, the first message of the fold", fresh)
	}
	assertSameContext(t, ag.Messages(), reopened)
	assertTranscriptKept(t, tree, "u0", "a0", "a1", "a2", "u2", "a3")
}

// A later prune can fold an earlier note: the cut follows both folds back to
// the first message of the outer span, and a reopen folds it into the same
// outer note. A cut that is neither a message nor a note is still refused.
func TestCompactionCutOnNestedPruneNote(t *testing.T) {
	tree := session.NewTree()
	for _, m := range []core.AgentMessage{
		msgWithID("assistant", "one", "a1"),
		msgWithID("assistant", "two", "a2"),
		msgWithID("assistant", "three", "a3"),
	} {
		tree.Append(session.Entry{Type: session.EntryMessage, Message: m})
	}
	inner := core.PruneSpec{Folds: []core.PruneFold{{FromMsgID: "a1", ToMsgID: "a2", NoteMsgID: "prune-p1-f0", Text: "[inner]"}}}
	tree.Append(session.Entry{Type: session.EntryPrune, Message: *NewPruneMarker(&core.PrunePayload{ID: "p1", Spec: inner}), Prune: session.PruneData{Spec: inner}})
	outer := core.PruneSpec{Folds: []core.PruneFold{{FromMsgID: "prune-p1-f0", ToMsgID: "a3", NoteMsgID: "prune-p2-f0", Text: "[outer]"}}}
	tree.Append(session.Entry{Type: session.EntryPrune, Message: *NewPruneMarker(&core.PrunePayload{ID: "p2", Spec: outer}), Prune: session.PruneData{Spec: outer}})
	for _, m := range []core.AgentMessage{
		msgWithID("user", "go on", "u1"),
		msgWithID("assistant", "four", "a4"),
	} {
		tree.Append(session.Entry{Type: session.EntryMessage, Message: m})
	}
	live, _ := tree.BuildContext()
	if got := contextShape(live); got != "user:prune-p2-f0 user:u1 assistant:a4" {
		t.Fatalf("fixture context = %s", got)
	}

	ts := &TreeSyncer{tree: tree, synced: map[string]struct{}{}}
	if err := ts.commitCompaction(core.CompactionCommit{Payload: catomicLegacyPayload("no-such-message")}, func([]session.Entry, string) error {
		t.Fatal("an unknown cut was persisted")
		return nil
	}); err == nil || err.Error() != "compaction cut no-such-message is not a message on the active branch" {
		t.Fatalf("unknown cut: err = %v", err)
	}

	p := catomicLegacyPayload("prune-p2-f0")
	var saved []session.Entry
	var leaf string
	if err := ts.commitCompaction(core.CompactionCommit{Payload: p}, func(e []session.Entry, l string) error {
		saved, leaf = e, l
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reopened, err := session.NewTreeFromEntries(saved, leaf)
	if err != nil {
		t.Fatal(err)
	}
	msgs, _ := reopened.BuildContext()
	want := append([]core.AgentMessage{{Message: core.Message{Role: "compaction_summary", MsgID: p.BoundaryID, Content: []core.Content{core.TextContent(catomicSummary)}}}}, live...)
	assertSameContext(t, want, msgs)
	assertTranscriptKept(t, reopened, "a1", "a2", "a3", "u1", "a4")
}

// summaryFoldedSession is the shape of session cf42a875 on 15/12: a compaction
// c1 kept from u1, a prune folded its summary with the first kept turn, and a
// later prune folded that note again. The agent's context starts with the
// outer note, and the chain of folds leads back to c1, a boundary rather
// than a message.
func summaryFoldedSession(t *testing.T) *session.Tree {
	t.Helper()
	tree := session.NewTree()
	for _, m := range []core.AgentMessage{
		msgWithID("user", "old question", "u0"),
		msgWithID("assistant", "old answer", "a0"),
		msgWithID("user", "kept question", "u1"),
		msgWithID("assistant", "kept answer", "a1"),
	} {
		tree.Append(session.Entry{Type: session.EntryMessage, Message: m})
	}
	old := &core.CompactionPayload{Summary: "old summary", FirstKeptMsgID: "u1", BoundaryID: "c1", SummaryMsgID: "c1", TokensBefore: 300000}
	tree.Append(compactionEntry(old, NewCompactionMarker(old)))
	for _, m := range []core.AgentMessage{
		msgWithID("user", "next question", "u2"),
		msgWithID("assistant", "next answer", "a2"),
	} {
		tree.Append(session.Entry{Type: session.EntryMessage, Message: m})
	}
	inner := core.PruneSpec{Folds: []core.PruneFold{{FromMsgID: "c1", ToMsgID: "a1", NoteMsgID: "prune-p1-f0", Text: "[inner: summary and kept turn]"}}}
	tree.Append(session.Entry{Type: session.EntryPrune, Message: *NewPruneMarker(&core.PrunePayload{ID: "p1", Spec: inner}), Prune: session.PruneData{Spec: inner}})
	outer := core.PruneSpec{Folds: []core.PruneFold{{FromMsgID: "prune-p1-f0", ToMsgID: "u2", NoteMsgID: "prune-p2-f0", Text: "[outer]"}}}
	tree.Append(session.Entry{Type: session.EntryPrune, Message: *NewPruneMarker(&core.PrunePayload{ID: "p2", Spec: outer}), Prune: session.PruneData{Spec: outer}})
	for _, m := range []core.AgentMessage{
		msgWithID("user", "go on", "u3"),
		msgWithID("assistant", "latest answer", "a3"),
	} {
		tree.Append(session.Entry{Type: session.EntryMessage, Message: m})
	}
	if got := contextShapeOf(t, tree); got != "user:prune-p2-f0 assistant:a2 user:u3 assistant:a3" {
		t.Fatalf("fixture context = %s, want the outer note first", got)
	}
	return tree
}

func contextShapeOf(t *testing.T, tree *session.Tree) string {
	t.Helper()
	msgs, _ := tree.BuildContext()
	return contextShape(msgs)
}

func boundaryOf(tree *session.Tree, id string) session.Entry {
	e, _ := tree.Entry(id)
	return e
}

// The production incident end to end: an automatic native compaction cuts at
// the outer note, whose folds lead back to an earlier compaction. The boundary
// must be saved naming that compaction, and a reopen must rebuild the live
// context exactly: the new summary, the outer note (which folds the earlier
// summary again), and the turns after it.
func TestCompactionCutOnNoteThatFoldedASummaryIsSaved(t *testing.T) {
	store, err := session.NewFileStore(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	s := store.Create()
	s.Entries, s.LeafID = summaryFoldedSession(t).Snapshot()
	if err := store.Save(s); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	ag, err := agent.New(agent.AgentConfig{Provider: nativeContextProvider{}, Model: core.Model{ID: "agy.native", MaxInput: 200000}, Tools: core.NewRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	p := &catomicPersister{store: store, sess: loaded, attempted: make(chan struct{})}
	rt, err := NewSessionRuntime(RuntimeConfig{SessionID: loaded.ID, Agent: ag, Persister: p, InitialEntries: loaded.Entries, InitialLeafID: loaded.LeafID})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rt.Close)

	ended := make(chan CompactionEnded, 1)
	rt.Bus.Subscribe(func(e CompactionEnded) { ended <- e })
	if err := rt.Bus.Execute(CompactSession{}); err != nil {
		t.Fatal(err)
	}
	var payload *core.CompactionPayload
	select {
	case e := <-ended:
		if e.Err != nil {
			t.Fatalf("compaction not saved: %v", e.Err)
		}
		payload = e.Payload
	case <-time.After(10 * time.Second):
		t.Fatal("compaction did not settle")
	}
	if payload == nil {
		t.Fatal("nothing compacted")
	}

	tree, reopened := reopenContext(t, store, loaded.ID)
	if b := boundaryOf(tree, payload.BoundaryID); b.Type != session.EntryCompaction || b.Compaction.FirstKeptEntryID != "c1" {
		t.Fatalf("boundary = %+v, want its cut at c1, the compaction the folds start at", b)
	}
	live := ag.Messages()
	if got := contextShape(live); got != "compaction_summary:"+payload.BoundaryID+" user:prune-p2-f0 assistant:a2 user:u3 assistant:a3" {
		t.Fatalf("live context = %s", got)
	}
	assertSameContext(t, live, reopened)
	assertTranscriptKept(t, tree, "u0", "a0", "u1", "a1", "u2", "a2", "u3", "a3")
}

func commitAt(t *testing.T, tree *session.Tree, cut string) (*core.CompactionPayload, *session.Tree, error) {
	t.Helper()
	ts := &TreeSyncer{tree: tree, synced: map[string]struct{}{}}
	p := catomicLegacyPayload(cut)
	var saved []session.Entry
	var leaf string
	err := ts.commitCompaction(core.CompactionCommit{Payload: p}, func(e []session.Entry, l string) error {
		saved, leaf = e, l
		return nil
	})
	if err != nil {
		return p, nil, err
	}
	reopened, rerr := session.NewTreeFromEntries(saved, leaf)
	if rerr != nil {
		t.Fatal(rerr)
	}
	return p, reopened, nil
}

func summaryMsg(id, text string) core.AgentMessage {
	return core.AgentMessage{Message: core.Message{Role: "compaction_summary", MsgID: id, Content: []core.Content{core.TextContent(text)}}}
}

// Every cut that leads back to a compaction is saved, and a reopen rebuilds
// the context the agent holds: the new summary in front of what it kept.
func TestCompactionCutThroughEarlierCompaction(t *testing.T) {
	t.Run("nested notes over a summary", func(t *testing.T) {
		tree := summaryFoldedSession(t)
		live, _ := tree.BuildContext()
		p, reopened, err := commitAt(t, tree, "prune-p2-f0")
		if err != nil {
			t.Fatal(err)
		}
		if b := boundaryOf(reopened, p.BoundaryID); b.Compaction.FirstKeptEntryID != "c1" {
			t.Fatalf("cut = %q, want c1", b.Compaction.FirstKeptEntryID)
		}
		msgs, _ := reopened.BuildContext()
		assertSameContext(t, append([]core.AgentMessage{summaryMsg(p.BoundaryID, catomicSummary)}, live...), msgs)
	})

	t.Run("one note over a summary", func(t *testing.T) {
		tree := session.NewTree()
		tree.Append(session.Entry{Type: session.EntryMessage, Message: msgWithID("user", "q", "u1")})
		old := &core.CompactionPayload{Summary: "old summary", FirstKeptMsgID: "u1", BoundaryID: "c1"}
		tree.Append(compactionEntry(old, NewCompactionMarker(old)))
		tree.Append(session.Entry{Type: session.EntryMessage, Message: msgWithID("assistant", "a", "a1")})
		spec := core.PruneSpec{Folds: []core.PruneFold{{FromMsgID: "c1", ToMsgID: "u1", NoteMsgID: "prune-p1-f0", Text: "[note]"}}}
		tree.Append(session.Entry{Type: session.EntryPrune, Message: *NewPruneMarker(&core.PrunePayload{ID: "p1", Spec: spec}), Prune: session.PruneData{Spec: spec}})
		live, _ := tree.BuildContext()
		if got := contextShape(live); got != "user:prune-p1-f0 assistant:a1" {
			t.Fatalf("fixture context = %s", got)
		}
		p, reopened, err := commitAt(t, tree, "prune-p1-f0")
		if err != nil {
			t.Fatal(err)
		}
		msgs, _ := reopened.BuildContext()
		assertSameContext(t, append([]core.AgentMessage{summaryMsg(p.BoundaryID, catomicSummary)}, live...), msgs)
	})

	// A cut on a summary itself keeps it, even when it repeats the new one
	// word for word, as two native compactions do.
	t.Run("summary of the same text", func(t *testing.T) {
		tree := session.NewTree()
		tree.Append(session.Entry{Type: session.EntryMessage, Message: msgWithID("user", "q", "u1")})
		old := &core.CompactionPayload{Summary: catomicSummary, FirstKeptMsgID: "u1", BoundaryID: "c1"}
		tree.Append(compactionEntry(old, NewCompactionMarker(old)))
		tree.Append(session.Entry{Type: session.EntryMessage, Message: msgWithID("assistant", "a", "a1")})
		live, _ := tree.BuildContext()
		p, reopened, err := commitAt(t, tree, "c1")
		if err != nil {
			t.Fatal(err)
		}
		msgs, _ := reopened.BuildContext()
		assertSameContext(t, append([]core.AgentMessage{summaryMsg(p.BoundaryID, catomicSummary)}, live...), msgs)
	})

	// A boundary that itself cut at a compaction is followed again.
	t.Run("chain of compactions", func(t *testing.T) {
		tree := summaryFoldedSession(t)
		first, mid, err := commitAt(t, tree, "prune-p2-f0")
		if err != nil {
			t.Fatal(err)
		}
		mid.Append(session.Entry{Type: session.EntryMessage, Message: msgWithID("user", "more", "u4")})
		live, _ := mid.BuildContext()
		if live[0].MsgID != first.BoundaryID {
			t.Fatalf("context after the first compaction = %s", contextShape(live))
		}
		p, reopened, err := commitAt(t, mid, first.BoundaryID)
		if err != nil {
			t.Fatal(err)
		}
		if b := boundaryOf(reopened, p.BoundaryID); b.Compaction.FirstKeptEntryID != first.BoundaryID {
			t.Fatalf("cut = %q, want %s", b.Compaction.FirstKeptEntryID, first.BoundaryID)
		}
		msgs, _ := reopened.BuildContext()
		assertSameContext(t, append([]core.AgentMessage{summaryMsg(p.BoundaryID, catomicSummary)}, live...), msgs)
		assertTranscriptKept(t, reopened, "u0", "a0", "u1", "a1", "u2", "a2", "u3", "a3", "u4")
	})

	// A compaction that kept nothing the path still holds cannot be resumed
	// from: the cut is refused rather than saved with an unknown context.
	t.Run("compaction without a kept message", func(t *testing.T) {
		tree := session.NewTree()
		tree.Append(session.Entry{Type: session.EntryMessage, Message: msgWithID("user", "q", "u1")})
		old := &core.CompactionPayload{Summary: "old summary", FirstKeptMsgID: "gone", BoundaryID: "c1"}
		tree.Append(compactionEntry(old, NewCompactionMarker(old)))
		tree.Append(session.Entry{Type: session.EntryMessage, Message: msgWithID("assistant", "a", "a1")})
		if _, _, err := commitAt(t, tree, "c1"); err == nil || err.Error() != "compaction cut c1 is not a message on the active branch" {
			t.Fatalf("err = %v", err)
		}
	})
}
