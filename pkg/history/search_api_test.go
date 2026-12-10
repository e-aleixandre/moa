package history

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func matchIDs(r Result) string {
	var ids []string
	for _, m := range r.Matches {
		ids = append(ids, m.ID)
	}
	return strings.Join(ids, ",")
}

func runSearch(t *testing.T, msgs []core.AgentMessage, q Query) Result {
	t.Helper()
	res, err := Search(context.Background(), visitorOf(msgs), q)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestSearch_FoldsAccentsAndCase(t *testing.T) {
	msgs := []core.AgentMessage{msg("a", "user", "Un Café"), msg("b", "assistant", "CAFÉ solo"), msg("c", "user", "té")}
	for _, q := range []string{"cafe", "CAFÉ", "cafe\u0301"} {
		if got := matchIDs(runSearch(t, msgs, Query{Text: q})); got != "b,a" {
			t.Errorf("%q: %s", q, got)
		}
	}
}

func TestSearch_PhraseAndAllTerms(t *testing.T) {
	msgs := []core.AgentMessage{msg("a", "user", "the red car stopped"), msg("b", "user", "a car that is red")}
	if got := matchIDs(runSearch(t, msgs, Query{Text: `"red car"`})); got != "a" {
		t.Errorf("phrase: %s", got)
	}
	if got := matchIDs(runSearch(t, msgs, Query{Text: "red car"})); got != "b,a" {
		t.Errorf("all terms: %s", got)
	}
	if got := matchIDs(runSearch(t, msgs, Query{Text: "red truck"})); got != "" {
		t.Errorf("a missing term matched: %s", got)
	}
}

func TestSearch_NewestFirstWithLimitAndTotal(t *testing.T) {
	var msgs []core.AgentMessage
	for i := range 7 {
		msgs = append(msgs, msg(fmt.Sprintf("m%d", i), "user", "needle "+fmt.Sprint(i)))
		msgs = append(msgs, msg(fmt.Sprintf("n%d", i), "user", "hay"))
	}
	res := runSearch(t, msgs, Query{Text: "needle", Limit: 3})
	if matchIDs(res) != "m6,m5,m4" || res.Total != 7 {
		t.Fatalf("%s total=%d", matchIDs(res), res.Total)
	}
	if res = runSearch(t, msgs, Query{Text: "needle", Limit: 50}); matchIDs(res) != "m6,m5,m4,m3,m2,m1,m0" || res.Total != 7 {
		t.Fatalf("%s total=%d", matchIDs(res), res.Total)
	}
	if res = runSearch(t, msgs, Query{Text: "nothing"}); res.Matches == nil || len(res.Matches) != 0 || res.Total != 0 {
		t.Fatalf("empty result: %+v", res)
	}
}

func TestSearch_BeforeCompact(t *testing.T) {
	marker := core.AgentMessage{Message: core.Message{MsgID: "c1", Role: "session_event", Content: []core.Content{core.TextContent("compacted needle")}}}
	msgs := []core.AgentMessage{msg("a", "user", "needle one"), msg("b", "assistant", "needle two"), marker, msg("c", "user", "needle three")}
	res := runSearch(t, msgs, Query{Text: "needle", CompactionID: "c1"})
	if matchIDs(res) != "c,b,a" {
		t.Fatalf("the marker must not be a hit: %s", matchIDs(res))
	}
	for _, m := range res.Matches {
		if want := m.ID != "c"; m.BeforeCompact != want {
			t.Errorf("%s BeforeCompact=%v", m.ID, m.BeforeCompact)
		}
	}
	// Flags are per message, not per page: only the newest is kept here.
	if res = runSearch(t, msgs, Query{Text: "needle", CompactionID: "c1", Limit: 1}); res.Matches[0].BeforeCompact {
		t.Error("a message after the marker is flagged")
	}
	if res = runSearch(t, msgs, Query{Text: "needle"}); res.Matches[2].BeforeCompact {
		t.Error("flagged without a compaction")
	}
	if res = runSearch(t, msgs, Query{Text: "needle", CompactionID: "missing"}); res.Matches[2].BeforeCompact {
		t.Error("flagged against a marker the transcript does not hold")
	}
}

func TestSearch_OnlyTheConversation(t *testing.T) {
	prepare := msg("h", "user", "needle prepare")
	prepare.Custom = map[string]any{"source": "prepare_compact"}
	think := msg("t", "assistant", "")
	think.Content = []core.Content{{Type: "thinking", Thinking: "needle private reasoning"}}
	call := msg("p", "assistant", "")
	call.Content = []core.Content{core.ToolCallContent("tc", toolName, map[string]any{"query": "needle"})}
	toolRes := msg("r", "tool_result", "needle output")
	toolRes.ToolName = "bash"
	own := msg("o", "tool_result", "needle copy")
	own.ToolName = toolName
	event := core.AgentMessage{Message: core.Message{MsgID: "e", Role: "session_event", Content: []core.Content{core.TextContent("needle")}}}
	noID := msg("", "user", "needle in flight")
	msgs := []core.AgentMessage{prepare, think, call, toolRes, own, event, noID, askResult("q", "needle answer", nil), msg("u", "user", "needle ok")}
	res := runSearch(t, msgs, Query{Text: "needle"})
	if matchIDs(res) != "u,q" || res.Total != 2 {
		t.Fatalf("matches = %s total=%d", matchIDs(res), res.Total)
	}
	if res.Matches[1].Role != "ask_user" {
		t.Errorf("role = %s", res.Matches[1].Role)
	}
}

func TestSearch_SourceAndOwnerName(t *testing.T) {
	owner := msg("o", "user", "needle from the owner")
	owner.Custom = map[string]any{"source": "owner", "owner_name": "Serena"}
	other := msg("x", "user", "needle from a hook")
	other.Custom = map[string]any{"source": "hook", "owner_name": "ignored"}
	asst := msg("a", "assistant", "needle reply")
	res := runSearch(t, []core.AgentMessage{owner, other, asst}, Query{Text: "needle"})
	got := map[string][2]string{}
	for _, m := range res.Matches {
		got[m.ID] = [2]string{m.Source, m.OwnerName}
	}
	if got["o"] != [2]string{"owner", "Serena"} || got["x"] != [2]string{"hook", ""} || got["a"] != [2]string{"", ""} {
		t.Fatalf("%v", got)
	}
}

func TestSearch_QueryRules(t *testing.T) {
	msgs := []core.AgentMessage{msg("a", "user", "x")}
	for _, q := range []string{"", "   ", `""`, strings.Repeat("a", MaxQueryBytes+1)} {
		if _, err := Search(context.Background(), visitorOf(msgs), Query{Text: q}); err == nil {
			t.Errorf("%.10q accepted", q)
		}
	}
}

func TestSearch_StopsWhenCancelled(t *testing.T) {
	var msgs []core.AgentMessage
	for i := range 1000 {
		msgs = append(msgs, msg(fmt.Sprintf("m%d", i), "user", "needle"))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Search(ctx, visitorOf(msgs), Query{Text: "needle"}); err == nil {
		t.Fatal("a cancelled search succeeded")
	}
}

func aroundSample() []core.AgentMessage {
	tool := msg("t1", "tool_result", "tool output")
	tool.ToolName = "bash"
	hidden := msg("h", "user", "hidden")
	hidden.Custom = map[string]any{"source": "prepare_compact"}
	var msgs []core.AgentMessage
	for i := range 10 {
		msgs = append(msgs, msg(fmt.Sprintf("m%d", i), []string{"user", "assistant"}[i%2], fmt.Sprintf("message %d", i)))
		if i == 4 {
			msgs = append(msgs, tool, hidden)
		}
	}
	return msgs
}

func ids(items []Item) string {
	var out []string
	for _, it := range items {
		s := it.ID
		if it.Target {
			s = "[" + s + "]"
		}
		out = append(out, s)
	}
	return strings.Join(out, ",")
}

func TestAround_TargetAndNeighboursSkipNonConversation(t *testing.T) {
	items, err := Around(context.Background(), visitorOf(aroundSample()), "m5", 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(items); got != "m3,m4,[m5],m6,m7" {
		t.Fatalf("%s", got)
	}
	if items[2].Text != "message 5" || items[2].Role != "assistant" || items[2].Timestamp == 0 {
		t.Fatalf("%+v", items[2])
	}
}

func TestAround_EdgesAndBounds(t *testing.T) {
	v := visitorOf(aroundSample())
	items, _ := Around(context.Background(), v, "m0", 5, 1)
	if got := ids(items); got != "[m0],m1" {
		t.Errorf("start: %s", got)
	}
	items, _ = Around(context.Background(), v, "m9", 1, 5)
	if got := ids(items); got != "m8,[m9]" {
		t.Errorf("end: %s", got)
	}
	items, _ = Around(context.Background(), v, "m5", 0, 0)
	if got := ids(items); got != "[m5]" {
		t.Errorf("no neighbours: %s", got)
	}
	items, _ = Around(context.Background(), v, "m5", -3, 99)
	if got := ids(items); got != "[m5],m6,m7,m8,m9" {
		t.Errorf("clamped: %s", got)
	}
	var big []core.AgentMessage
	for i := range 100 {
		big = append(big, msg(fmt.Sprintf("b%d", i), "user", "x"))
	}
	items, _ = Around(context.Background(), visitorOf(big), "b50", 500, 500)
	if len(items) != 2*maxWindow+1 {
		t.Errorf("window not clamped to %d: %d", maxWindow, len(items))
	}
}

func TestAround_UnknownOrUnaddressableID(t *testing.T) {
	v := visitorOf(aroundSample())
	for _, id := range []string{"", "nope", "t1", "h"} {
		if _, err := Around(context.Background(), v, id, 1, 1); err == nil {
			t.Errorf("id %q accepted", id)
		}
	}
}

func TestAround_ClipsLongText(t *testing.T) {
	msgs := []core.AgentMessage{msg("a", "user", strings.Repeat("word ", 2000))}
	items, err := Around(context.Background(), visitorOf(msgs), "a", 0, 0)
	if err != nil || len(items[0].Text) > aroundItemBytes+len("…") || !strings.HasSuffix(items[0].Text, "…") {
		t.Fatalf("%v len=%d", err, len(items[0].Text))
	}
}

func TestAround_OwnerAuthor(t *testing.T) {
	owner := msg("o", "user", "hello")
	owner.Custom = map[string]any{"source": "owner", "owner_name": "Serena"}
	items, _ := Around(context.Background(), visitorOf([]core.AgentMessage{owner}), "o", 0, 0)
	if items[0].Source != "owner" || items[0].OwnerName != "Serena" {
		t.Fatalf("%+v", items[0])
	}
}

func TestSearch_SnippetsAreOneLineAndSkipInternalNotes(t *testing.T) {
	snap := msg("s", "user", "<foryou_snapshot>\nneedle state\n</foryou_snapshot>")
	tagged := msg("t", "user", "needle tagged")
	tagged.Custom = map[string]any{"source": core.SourceForYouSnapshot}
	rem := msg("r", "user", "<system-reminder>needle</system-reminder>")
	escaped := msg("e", "assistant", `see needle\n\n## Debt\n\n- **Tests:**`)
	real1 := msg("d1", "user", "needle dup")
	real2 := msg("d2", "user", "needle dup")
	res := runSearch(t, []core.AgentMessage{snap, tagged, rem, escaped, real1, real2}, Query{Text: "needle"})
	if got := matchIDs(res); got != "d1,e" || res.Total != 2 {
		t.Fatalf("matches = %s total=%d", got, res.Total)
	}
	if s := res.Matches[1].Snippet; strings.Contains(s, `\n`) || strings.Contains(s, "\n") || strings.Contains(s, "  ") {
		t.Errorf("snippet = %q", s)
	}
}
