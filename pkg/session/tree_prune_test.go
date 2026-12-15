package session

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func pruneEntry(spec core.PruneSpec) Entry {
	return Entry{
		Type: EntryPrune,
		Prune: PruneData{
			Spec:      spec,
			Telemetry: core.PruneTelemetry{TokensBefore: 200_000, TokensAfterEst: 30_000, Attempts: 1},
		},
	}
}

func foldSpec(from, to, note string) core.PruneSpec {
	return core.PruneSpec{Folds: []core.PruneFold{{FromMsgID: from, ToMsgID: to, NoteMsgID: "prune-p1-f0", Text: note, Timestamp: 1}}}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// prunedTree: user, a closed tool span (folded), user, an elided result, open turn.
func prunedTree(t *testing.T) (*Tree, map[string]string) {
	t.Helper()
	big := strings.Repeat("output line\n", 400)
	tree := NewTree()
	ids := map[string]string{}
	ids["u1"] = tree.Append(userEntry("build it"))
	ids["a1"] = tree.Append(assistantToolCallEntry("c1"))
	ids["r1"] = tree.Append(toolResultEntry("c1", "bash", big))
	ids["a2"] = tree.Append(assistantToolCallEntry("c2"))
	ids["r2"] = tree.Append(toolResultEntry("c2", "bash", big))
	ids["u2"] = tree.Append(userEntry("now test it"))
	ids["a3"] = tree.Append(assistantToolCallEntry("c3"))
	ids["r3"] = tree.Append(toolResultEntry("c3", "read", big))
	spec := foldSpec(ids["a1"], ids["r2"], "[Pruned by you: built pkg/x.go]")
	spec.Elides = []core.PruneElide{{MsgID: ids["r3"], Text: "[Output pruned by you (~1.2K tokens): read pkg/x.go. Full output in history]"}}
	ids["prune"] = tree.Append(pruneEntry(spec))
	return tree, ids
}

func TestPrune_ProjectsAsTrim(t *testing.T) {
	tree, ids := prunedTree(t)
	msgs, epoch := tree.BuildContext()
	if epoch != 1 {
		t.Fatalf("epoch = %d, want 1: a prune invalidates the anchored usage like a trim", epoch)
	}
	var got []string
	for _, m := range msgs {
		got = append(got, m.Role+":"+m.MsgID)
	}
	want := []string{"user:" + ids["u1"], "user:prune-p1-f0", "user:" + ids["u2"], "assistant:" + ids["a3"], "tool_result:" + ids["r3"]}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("context\n got %v\nwant %v", got, want)
	}
	if !core.IsPruneNote(msgs[1]) || contextText(msgs, "prune-p1-f0") != "[Pruned by you: built pkg/x.go]" {
		t.Fatalf("note = %+v", msgs[1])
	}
	if !strings.HasPrefix(contextText(msgs, ids["r3"]), "[Output pruned by you") || msgs[4].ToolCallID != "c3" {
		t.Fatalf("elided result = %+v", msgs[4])
	}
	if err := validateToolCallBalance(msgs, 0); err != nil {
		t.Fatalf("pruned context unbalanced: %v", err)
	}
	if contextText(msgs, ids["u1"]) != "build it" || contextText(msgs, ids["u2"]) != "now test it" {
		t.Fatal("a user message changed")
	}
}

// The live agent applies the same spec to its own messages; a reload must hand
// the provider exactly that, byte for byte, or the prefix cache is lost.
func TestPrune_ReplayEqualsLive(t *testing.T) {
	tree, ids := prunedTree(t)
	entries, leaf := tree.Snapshot()
	var spec core.PruneSpec
	var before []Entry
	for _, e := range entries {
		if e.ID == ids["prune"] {
			spec = e.Prune.Spec
			break
		}
		before = append(before, e)
	}
	live := core.ApplyPrune(collectMessages(before), spec)

	store, err := NewFileStore(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	sess := store.Create()
	sess.Entries, sess.LeafID = entries, leaf
	if err := store.Save(sess); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewTreeFromEntries(loaded.Entries, loaded.LeafID)
	if err != nil {
		t.Fatal(err)
	}
	rebuilt, _ := reloaded.BuildContext()
	if mustJSON(t, rebuilt) != mustJSON(t, live) {
		t.Fatalf("reloaded context differs from the live one\n live %s\n disk %s", mustJSON(t, live), mustJSON(t, rebuilt))
	}
}

// Live: trim1 stops at a2, a prune then folds a2..r2 (trim1's watermark), and
// the next trim plans from the start because PlanTrim no longer finds it. The
// reload must reproduce that sequence exactly.
func TestPrune_InterleavedWithTrims(t *testing.T) {
	big := strings.Repeat("output line\n", 400)
	tree := NewTree()
	tree.Append(userEntry("go"))
	tree.Append(assistantToolCallEntry("c1"))
	r1 := tree.Append(toolResultEntry("c1", "bash", big))
	a2 := tree.Append(assistantToolCallEntry("c2")) // trim1 watermark
	r2 := tree.Append(toolResultEntry("c2", "bash", big))
	u2 := tree.Append(userEntry("more"))
	a3 := tree.Append(assistantToolCallEntry("c3"))
	r3 := tree.Append(toolResultEntry("c3", "bash", big))
	a4 := tree.Append(assistantToolCallEntry("c4")) // trim2 watermark
	tree.Append(toolResultEntry("c4", "bash", big))

	// Live sequence, reproduced with the agent's own primitives.
	path := tree.Path()
	live := collectMessages(path)
	plan1, ok := core.PlanTrim(live[:indexOf(live, a2)+1], 1, "")
	if !ok {
		t.Fatal("trim1 planned nothing")
	}
	live = append(plan1.Messages[:len(plan1.Messages)-1:len(plan1.Messages)-1], live[indexOf(live, a2):]...)
	tree.Append(trimEntry(plan1.WatermarkMsgID, plan1.Results, plan1.TokensRemoved))
	spec := core.PruneSpec{Folds: []core.PruneFold{{FromMsgID: a2, ToMsgID: r2, NoteMsgID: "prune-x-f0", Text: "note", Timestamp: 1}}}
	live = core.ApplyPrune(live, spec)
	tree.Append(pruneEntry(spec))
	wm2 := indexOf(live, a4)
	plan2, ok := core.PlanTrim(live[:wm2+1], 1, a2) // a2 is gone: plans from 0
	if !ok {
		t.Fatal("trim2 planned nothing")
	}
	live = append(plan2.Messages[:wm2:wm2], live[wm2:]...)
	tree.Append(trimEntry(plan2.WatermarkMsgID, plan2.Results, plan2.TokensRemoved))

	rebuilt, epoch := tree.BuildContext()
	if epoch != 3 {
		t.Fatalf("epoch = %d, want 3", epoch)
	}
	if mustJSON(t, rebuilt) != mustJSON(t, live) {
		t.Fatalf("replay differs from live\n live %s\n disk %s", mustJSON(t, live), mustJSON(t, rebuilt))
	}
	if contextText(rebuilt, r1) == big || contextText(rebuilt, r3) == big {
		t.Fatal("an output the live agent elided came back whole")
	}
	_, _ = u2, a3
}

func indexOf(msgs []core.AgentMessage, id string) int {
	for i, m := range msgs {
		if m.MsgID == id {
			return i
		}
	}
	return -1
}

// Compatibility: a version that predates the entry keeps its type but drops
// its data when it rewrites the session. Such an entry is ignored and the full
// context comes back — the documented cost of a downgrade.
func TestPrune_OldBinaryRewriteIsIgnored(t *testing.T) {
	tree, ids := prunedTree(t)
	entries, leaf := tree.Snapshot()
	var rewritten []Entry
	for _, e := range entries {
		raw, _ := json.Marshal(e)
		var generic map[string]any
		_ = json.Unmarshal(raw, &generic)
		delete(generic, "prune")
		raw, _ = json.Marshal(generic)
		var back Entry
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		rewritten = append(rewritten, back)
	}
	reloaded, err := NewTreeFromEntries(rewritten, leaf)
	if err != nil {
		t.Fatal(err)
	}
	msgs, epoch := reloaded.BuildContext()
	if epoch != 0 || len(msgs) != 8 || contextText(msgs, ids["a1"]) == "" && msgs[1].MsgID != ids["a1"] {
		t.Fatalf("context after a downgrade rewrite: epoch %d, %d messages", epoch, len(msgs))
	}
	for _, m := range reloaded.AllMessages() {
		if m.Role == "session_event" {
			t.Fatal("an empty prune entry drew a marker")
		}
	}
}

// What an older binary does on load, before any rewrite: it does not know the
// type, so it collects every message and none of the notes.
func TestPrune_UnknownToOldBinaryGivesFullValidContext(t *testing.T) {
	tree, _ := prunedTree(t)
	msgs := collectMessages(tree.Path())
	if len(msgs) != 8 {
		t.Fatalf("%d messages, want the 8 originals", len(msgs))
	}
	for _, m := range msgs {
		if core.IsPruneNote(m) {
			t.Fatal("a note is a message entry")
		}
	}
	if err := validateToolCallBalance(msgs, 0); err != nil {
		t.Fatal(err)
	}
}

func TestPrune_RewindBeforeAndAfter(t *testing.T) {
	tree, ids := prunedTree(t)
	after := tree.Append(userEntry("after the prune"))
	if err := tree.Branch(ids["u2"]); err != nil {
		t.Fatal(err)
	}
	msgs, epoch := tree.BuildContext()
	if epoch != 0 || indexOf(msgs, ids["a1"]) < 0 {
		t.Fatalf("rewind before the prune kept it: epoch %d", epoch)
	}
	if err := tree.Branch(after); err != nil {
		t.Fatal(err)
	}
	msgs, epoch = tree.BuildContext()
	if epoch != 1 || indexOf(msgs, ids["a1"]) >= 0 || indexOf(msgs, "prune-p1-f0") < 0 {
		t.Fatalf("rewind after the prune lost it: epoch %d", epoch)
	}
}

func TestPrune_BranchTargetsAgreeWithValidBranchTarget(t *testing.T) {
	tree, _ := prunedTree(t)
	tree.Append(userEntry("after"))
	targets, err := tree.BranchTargets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	valid := map[string]bool{}
	for _, bt := range targets {
		valid[bt.Entry.ID] = true
	}
	for _, e := range tree.Entries() {
		want := e.Type == EntryMessage && tree.ValidBranchTarget(e.ID) == nil
		if valid[e.ID] != want {
			t.Fatalf("entry %s (%s): BranchTargets %v, ValidBranchTarget %v", e.ID, e.Type, valid[e.ID], want)
		}
	}
}

func TestPrune_TranscriptSeesOriginals(t *testing.T) {
	tree, ids := prunedTree(t)
	var seen []string
	markers := 0
	tree.VisitTranscript(func(m *core.AgentMessage) {
		if m.Role == "session_event" {
			markers++
			if !strings.Contains(m.Content[0].Text, "pruned by the model") {
				t.Fatalf("marker = %q", m.Content[0].Text)
			}
			return
		}
		if core.IsPruneNote(*m) {
			t.Fatal("a note reached the transcript")
		}
		seen = append(seen, m.MsgID)
	})
	if markers != 1 || len(seen) != 8 || seen[1] != ids["a1"] {
		t.Fatalf("transcript: %d markers, %v", markers, seen)
	}
	disp := tree.AllMessages()
	last := disp[len(disp)-1]
	if last.MsgID != ids["prune"] || last.Custom["type"] != "trim_marker" || last.Custom["kind"] != "prune" {
		t.Fatalf("display marker = %+v", last)
	}
	if s := FormatTranscript(tree.Path()); !strings.Contains(s, "--- prune") || !strings.Contains(s, "output line") {
		t.Fatal("snapshot lost the originals or the prune heading")
	}
}

// A compaction after a prune keeps only what is newer than the cut: a fold
// that lies before it has nothing left to replace, and must not resurrect
// anything.
func TestPrune_FoldBeforeACompactionCutIsSkipped(t *testing.T) {
	tree, _ := prunedTree(t)
	kept := tree.Append(userEntry("later"))
	tree.Append(assistantEntry("ok"))
	tree.Append(compactionEntry("summary", kept, 100_000))
	msgs, _ := tree.BuildContext()
	if got := roles(msgs); got != "compaction_summary:summary | user:later | assistant:ok" {
		t.Fatalf("context = %s", got)
	}
}

// summaryFoldedTree: a compaction kept from u1, and a prune folded its summary
// with u1, so the context starts with a note whose fold starts at the boundary.
func summaryFoldedTree(t *testing.T) (*Tree, map[string]string) {
	t.Helper()
	tree := NewTree()
	ids := map[string]string{}
	ids["u0"] = tree.Append(userEntry("old"))
	ids["u1"] = tree.Append(userEntry("kept"))
	ids["c1"] = tree.Append(compactionEntry("old summary", ids["u1"], 100_000))
	ids["a1"] = tree.Append(assistantEntry("answer"))
	spec := foldSpec(ids["c1"], ids["u1"], "[Pruned by you: summary and kept turn]")
	ids["prune"] = tree.Append(pruneEntry(spec))
	if got := roles(mustContext(tree)); got != "user:[Pruned by you: summary and kept turn] | assistant:answer" {
		t.Fatalf("fixture context = %s", got)
	}
	return tree, ids
}

func mustContext(tree *Tree) []core.AgentMessage {
	msgs, _ := tree.BuildContext()
	return msgs
}

// A cut naming a compaction resumes where that compaction's own context
// started, its summary included, so the folds anchored at the summary replay.
func TestPrune_CutAtAFoldedCompactionReplaysTheFold(t *testing.T) {
	for _, tc := range []struct {
		name     string
		boundary func(c1 string) Entry
		want     string
	}{
		{"fresh", func(c1 string) Entry { return freshEntry(c1) }, "user:[Pruned by you: summary and kept turn] | assistant:answer"},
		{"compaction", func(c1 string) Entry { return compactionEntry("new summary", c1, 50_000) }, "compaction_summary:new summary | user:[Pruned by you: summary and kept turn] | assistant:answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree, ids := summaryFoldedTree(t)
			tree.Append(tc.boundary(ids["c1"]))
			entries, leaf := tree.Snapshot()
			reopened, err := NewTreeFromEntries(entries, leaf)
			if err != nil {
				t.Fatal(err)
			}
			if got := roles(mustContext(reopened)); got != tc.want {
				t.Fatalf("context = %s, want %s", got, tc.want)
			}
		})
	}
}

// BranchTargets follows a cut through a compaction exactly as BuildContext
// does: the call kept above the earlier boundary is still unresolved below.
func TestPrune_BranchTargetsFollowACutThroughACompaction(t *testing.T) {
	tree := NewTree()
	tree.Append(userEntry("go"))
	a1 := tree.Append(assistantToolCallEntry("c1"))
	c1 := tree.Append(compactionEntry("old summary", a1, 100_000))
	tree.Append(compactionEntry("new summary", c1, 50_000))
	u2 := tree.Append(userEntry("steer"))
	tree.Append(toolResultEntry("c1", "bash", "done"))
	tree.Append(userEntry("after"))

	if err := tree.ValidBranchTarget(u2); err == nil {
		t.Fatal("u2 accepted: the cut through c1 keeps the open call above it")
	}
	targets, err := tree.BranchTargets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	valid := map[string]bool{}
	for _, bt := range targets {
		valid[bt.Entry.ID] = true
	}
	for _, e := range tree.Entries() {
		want := e.Type == EntryMessage && tree.ValidBranchTarget(e.ID) == nil
		if valid[e.ID] != want {
			t.Fatalf("entry %s (%s): BranchTargets %v, ValidBranchTarget %v", e.ID, e.Type, valid[e.ID], want)
		}
	}
}
