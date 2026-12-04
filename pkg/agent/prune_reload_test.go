package agent

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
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
