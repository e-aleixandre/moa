package bus

// Background prune (context_mode = "prune") through the real Agent, runtime
// bus, TreeSyncer and FileStore: what reaches the disk is either the literal
// conversation (a prune not adopted: Stop, restart) or the prune entry that
// rebuilds exactly the context the agent sent.

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/prune"
	"github.com/e-aleixandre/moa/pkg/session"
)

const bgPruneNote = "Probe batch over the corpus: the probe tool ran with exit status zero and returned bulk filler output, " +
	"no defects or identifiers worth keeping, nothing pending from this span. Later checks continue from the next step " +
	"with the remaining corpus files; the raw output is only filler and carries no figures, paths or commits to remember. " +
	"Each call read one shard of the corpus in order, shards a to d, and none of them raised a warning or a retry."

func bgPruneRequest(req core.Request) bool {
	for _, m := range req.Messages {
		if m.Role == "user" && len(m.Content) > 0 && strings.Contains(m.Content[0].Text, "has reached the compaction threshold") {
			return true
		}
	}
	return false
}

// bgPruneConversation: a closed task with four heavy tool outputs, ~80K
// tokens, between soft (39K) and hard (99K).
func bgPruneConversation() []core.AgentMessage {
	big := strings.Repeat("filler bytes ", 6200)
	msgs := []core.AgentMessage{core.WrapMessage(core.NewUserMessage("go ahead"))}
	for i := range 4 {
		id := "probe-" + string(rune('a'+i))
		msgs = append(msgs,
			core.WrapMessage(core.Message{Role: "assistant", Content: []core.Content{core.ToolCallContent(id, "probe", map[string]any{"n": i})}}),
			core.WrapMessage(core.NewToolResultMessage(id, "probe", []core.Content{core.TextContent(big)}, false)))
	}
	return append(msgs, core.WrapMessage(core.Message{Role: "assistant", Content: []core.Content{core.TextContent("probes finished")}, StopReason: "end_turn"}))
}

// newBGPruneFix answers prune turns with a valid apply once gate opens.
func newBGPruneFix(t *testing.T, gate chan struct{}) *bgFix {
	t.Helper()
	return newBGFix(t, bgCfg{window: 100000, compactAt: 40000, reserve: 1000, keep: 8000, prune: true, initial: bgPruneConversation(),
		script: func(call int, req core.Request) *core.Message {
			if !bgPruneRequest(req) {
				return nil
			}
			<-gate
			var folds []any
			for _, r := range []string{"R1", "R2", "R3", "R4"} {
				folds = append(folds, map[string]any{"range": r, "note": bgPruneNote})
			}
			return &core.Message{Role: "assistant", StopReason: "tool_use", Timestamp: time.Now().Unix(),
				Content: []core.Content{core.ToolCallContent("p1", prune.ToolName, map[string]any{"action": "apply", "folds": folds})}}
		}})
}

func bgSavedContext(t *testing.T, f *bgFix) ([]core.AgentMessage, int) {
	t.Helper()
	entries, leaf := f.savedRaw(t)
	tree, err := session.NewTreeFromEntries(entries, leaf)
	if err != nil {
		t.Fatal(err)
	}
	msgs, _ := tree.BuildContext()
	prunes := 0
	for _, e := range tree.Path() {
		if e.Type == session.EntryPrune {
			prunes++
		}
	}
	return msgs, prunes
}

func bgJSON(t *testing.T, msgs []core.AgentMessage) string {
	t.Helper()
	b, err := json.Marshal(msgs)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func bgNotes(msgs []core.AgentMessage) int {
	n := 0
	for _, m := range msgs {
		if core.IsPruneNote(m) {
			n++
		}
	}
	return n
}

// An adopted prune is on disk as originals plus a prune entry, and the
// session reopened from the file rebuilds, byte for byte, the context the
// agent holds — the prefix the provider has cached.
func TestBackgroundPrune_SurvivesReload(t *testing.T) {
	gate := make(chan struct{})
	close(gate)
	f := newBGPruneFix(t, gate)
	f.send(t, "next step")
	f.waitEnded(t, "run")
	f.ag.WaitBackgroundCompaction()
	f.ag.Drain(bgWait) // the adoption travels through the agent's emitter first
	f.rt.Bus.Drain(bgWait)
	live := f.ag.Messages()
	if bgNotes(live) != 4 {
		t.Fatalf("%d notes in the agent, want the prune adopted", bgNotes(live))
	}
	saved, prunes := bgSavedContext(t, f)
	if prunes != 1 {
		t.Fatalf("%d prune entries on disk", prunes)
	}
	if got, want := bgJSON(t, saved), bgJSON(t, live); got != want {
		t.Fatalf("reloaded context differs from the live one\nreloaded: %.400s\nlive:     %.400s", got, want)
	}
}

// Restart mid-prune persists nothing of it: the file holds the literal
// conversation and no prune entry. Stop then discards the job, and the
// answer that arrives afterwards is never applied or saved.
func TestBackgroundPrune_StopMidPrunePersistsNothing(t *testing.T) {
	gate := make(chan struct{})
	f := newBGPruneFix(t, gate)
	f.send(t, "next step")
	f.waitEnded(t, "run")
	f.ag.Drain(bgWait) // the adoption travels through the agent's emitter first
	f.rt.Bus.Drain(bgWait)
	if !f.ag.BackgroundCompaction().Active {
		t.Fatal("harness: no prune pending")
	}
	literal := f.ag.Messages()
	saved, prunes := bgSavedContext(t, f)
	if prunes != 0 || bgNotes(saved) != 0 || bgJSON(t, saved) != bgJSON(t, literal) {
		t.Fatal("a restart mid-prune would not reopen the literal context")
	}

	f.ag.Abort()
	close(gate)
	f.ag.WaitBackgroundCompaction()
	f.ag.Drain(bgWait) // the adoption travels through the agent's emitter first
	f.rt.Bus.Drain(bgWait)
	if bgNotes(f.ag.Messages()) != 0 || f.ag.BackgroundCompaction().Active {
		t.Fatal("a stopped prune was applied")
	}
	saved, prunes = bgSavedContext(t, f)
	if prunes != 0 || bgNotes(saved) != 0 {
		t.Fatal("a stopped prune reached the disk")
	}
}

// A prune right after a compaction folds from the summary: its first range
// starts there. The summary the agent holds and the one the tree rebuilds
// share one ID, so the fold replays and the reopened session sends the
// provider exactly what the live one does.
func TestPrune_FoldFromCompactionSummarySurvivesReload(t *testing.T) {
	f := newBGFix(t, bgCfg{window: 100000, compactAt: 40000, reserve: 1000, keep: 65000, prune: true, initial: bgPruneConversation(),
		script: func(call int, req core.Request) *core.Message {
			if !bgPruneRequest(req) {
				// The reply to "next step" grows the context over the threshold.
				if last := req.Messages[len(req.Messages)-1]; last.Role == "user" && last.Content[0].Text == "next step" {
					return &core.Message{Role: "assistant", StopReason: "tool_use", Timestamp: time.Now().Unix(),
						Content: []core.Content{core.ToolCallContent("g1", "bgnoop", map[string]any{"grow": true})}}
				}
				return nil
			}
			var trig string
			for _, m := range req.Messages {
				if m.Role == "user" && len(m.Content) > 0 && strings.Contains(m.Content[0].Text, "FOLDABLE RANGES") {
					trig = m.Content[0].Text
				}
			}
			var folds []any
			seen := map[string]bool{}
			for _, r := range regexp.MustCompile(`\bR\d+\b`).FindAllString(trig[strings.Index(trig, "FOLDABLE RANGES"):], -1) {
				if !seen[r] {
					seen[r] = true
					folds = append(folds, map[string]any{"range": r, "note": bgPruneNote})
				}
			}
			return &core.Message{Role: "assistant", StopReason: "tool_use", Timestamp: time.Now().Unix(),
				Content: []core.Content{core.ToolCallContent("p1", prune.ToolName, map[string]any{"action": "apply", "folds": folds})}}
		}})
	f.growLen.Store(36000)
	f.sum.open()
	if err := f.rt.Bus.Execute(CompactSession{}); err != nil {
		t.Fatal(err)
	}
	f.waitCut(t)
	f.ag.Drain(bgWait)
	f.rt.Bus.Drain(bgWait)
	summary := f.ag.Messages()[0]
	if summary.Role != "compaction_summary" {
		t.Fatalf("harness: first message %s, want the compaction summary", summary.Role)
	}
	pruned := make(chan ContextTrimmed, 4)
	f.rt.Bus.Subscribe(func(e ContextTrimmed) { pruned <- e })

	f.send(t, "next step")
	f.waitEnded(t, "run")
	f.ag.WaitBackgroundCompaction()
	f.ag.Drain(bgWait)
	f.rt.Bus.Drain(bgWait)
	var e ContextTrimmed
	select {
	case e = <-pruned:
	default:
		t.Fatal("no prune was applied")
	}
	atSummary := false
	for _, fo := range e.Prune.Spec.Folds {
		atSummary = atSummary || fo.FromMsgID == summary.MsgID
	}
	if !atSummary {
		t.Fatalf("harness: no fold starts at the summary %s: %+v", summary.MsgID, e.Prune.Spec.Folds)
	}
	live := f.ag.Messages()
	saved, prunes := bgSavedContext(t, f)
	if prunes != 1 {
		t.Fatalf("%d prune entries on disk", prunes)
	}
	if got, want := bgJSON(t, bgLLM(saved)), bgJSON(t, bgLLM(live)); got != want {
		t.Fatalf("reloaded context differs from the live one\nreloaded: %.400s\nlive:     %.400s", got, want)
	}
}

// bgLLM is what a request is built from: the LLM messages, by identity and
// content. A rebuilt summary has no timestamp, which no provider is sent.
func bgLLM(msgs []core.AgentMessage) []core.AgentMessage {
	var out []core.AgentMessage
	for _, m := range msgs {
		switch m.Role {
		case "user", "assistant", "tool_result", "compaction_summary":
			out = append(out, core.AgentMessage{Message: core.Message{Role: m.Role, MsgID: m.MsgID, ToolCallID: m.ToolCallID, Content: m.Content}})
		}
	}
	return out
}
