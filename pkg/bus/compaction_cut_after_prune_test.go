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
