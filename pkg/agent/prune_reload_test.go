package agent

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

var pfRangeRe = regexp.MustCompile(`\bR(\d+)\b`)

// pfApplyAll folds every range the trigger offers.
func pfApplyAll(_ int, req core.Request) *core.Message {
	var trig string
	for _, m := range req.Messages {
		if m.Role == "user" && strings.Contains(m.Content[0].Text, pruneTriggerMark) {
			trig = m.Content[0].Text
		}
	}
	i := strings.Index(trig, "FOLDABLE RANGES")
	seen := map[string]bool{}
	var rs []string
	for _, m := range pfRangeRe.FindAllString(trig[i:], -1) {
		if !seen[m] {
			seen[m] = true
			rs = append(rs, m)
		}
	}
	return pfApply(rs...)
}

// pfProviderView is what the provider reads of msgs: role and content of
// each LLM message, in order.
func pfProviderView(msgs []core.AgentMessage) string {
	var b strings.Builder
	for _, m := range defaultConvertToLLM(msgs) {
		b.WriteString(m.Role + ":")
		for _, c := range m.Content {
			bs, _ := json.Marshal(c)
			b.Write(bs)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// The live compaction summary carries the boundary's ID, the one the tree
// rebuilds it with, so a fold anchored at the summary replays after a reload.
func TestPrune_LiveSummaryCarriesBoundaryID(t *testing.T) {
	f := newPF(t, true, &pfProvider{normal: pfGrow, prune: func(int, core.Request) *core.Message { return pfApply("R1") }})
	if err := f.send(t); err != nil {
		t.Fatal(err)
	}
	end := f.eventsOf(core.AgentEventCompactionEnd)
	if len(end) != 1 || end[0].Compaction == nil {
		t.Fatalf("want one compaction, got %+v", end)
	}
	live := f.ag.Messages()[0]
	if live.Role != "compaction_summary" {
		t.Fatalf("first message %s", live.Role)
	}
	if live.MsgID != end[0].Compaction.BoundaryID || live.MsgID != end[0].Compaction.SummaryMsgID {
		t.Errorf("live summary MsgID %q, boundary ID %q, payload summary ID %q: want one identity",
			live.MsgID, end[0].Compaction.BoundaryID, end[0].Compaction.SummaryMsgID)
	}
}

// A fold never starts at a session_event record, which only lives in the
// agent: it moves inward to the first message the tree rebuilds, and the
// reloaded context equals the live one.
func TestPrune_FoldFromSessionEventReplaysAfterReload(t *testing.T) {
	prov := &pfProvider{normal: pfGrow, prune: pfApplyAll}
	f := newPF(t, true, prov)
	conv := pfConversation()
	rec := core.AgentMessage{Message: core.Message{Role: "session_event", Content: []core.Content{core.TextContent("If this turn is interrupted, continue explicitly to resume.")}},
		Custom: map[string]any{"type": "provider_wait_note"}}
	rec.EnsureMsgID()
	conv = append([]core.AgentMessage{conv[0], rec}, conv[1:]...)
	if err := f.ag.LoadState(conv, 0); err != nil {
		t.Fatal(err)
	}
	if err := f.send(t); err != nil {
		t.Fatal(err)
	}
	trims := f.eventsOf(core.AgentEventContextTrimmed)
	if len(trims) != 1 || trims[0].Prune == nil {
		t.Fatalf("no prune applied: %+v (prune calls %d)", trims, prov.pruneCalls())
	}
	spec := trims[0].Prune.Spec
	for _, fo := range spec.Folds {
		if fo.FromMsgID == rec.MsgID || fo.ToMsgID == rec.MsgID {
			t.Errorf("fold %s..%s ends on the live-only record", fo.FromMsgID, fo.ToMsgID)
		}
	}
	tree := session.NewTree()
	for _, m := range trims[0].TrimOriginals {
		tree.Append(session.Entry{Type: session.EntryMessage, Message: m})
	}
	tree.Append(session.Entry{Type: session.EntryPrune, Prune: session.PruneData{Spec: spec}})
	reloaded, _ := tree.BuildContext()
	// The live conversation went on after the prune; compare it as it stood
	// when the prune was applied, which is all the tree above holds.
	live := f.ag.Messages()
	atPrune := len(core.ApplyPrune(trims[0].TrimOriginals, spec))
	if len(live) < atPrune {
		t.Fatalf("live context has %d messages, fewer than the %d the prune produced", len(live), atPrune)
	}
	lv, rv := pfProviderView(live[:atPrune]), pfProviderView(reloaded)
	if lv != rv {
		t.Errorf("reloaded context differs from the live one\nlive:\n%.500s\nreloaded:\n%.500s", lv, rv)
	}
}
