package prune

import (
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

// oversizeConversation is user, one tool unit far bigger than MaxFoldTokens,
// another tool unit, a recent user message and the open turn: the shape of
// the production fallback (a single unit of ~28.4K tokens).
func oversizeConversation(bigOut, nextOut int) []core.AgentMessage {
	tool := func(id, out string) []core.AgentMessage {
		return []core.AgentMessage{
			{Message: core.Message{MsgID: "a" + id, Role: "assistant", Content: []core.Content{{Type: "tool_call", ToolCallID: "c" + id, ToolName: "read"}}}},
			{Message: core.Message{MsgID: "r" + id, Role: "tool_result", ToolCallID: "c" + id, Content: []core.Content{core.TextContent(out)}}},
		}
	}
	user := func(id, text string) core.AgentMessage {
		return core.AgentMessage{Message: core.Message{MsgID: id, Role: "user", Content: []core.Content{core.TextContent(text)}}}
	}
	msgs := []core.AgentMessage{user("m1", "lee los logs del servidor")}
	msgs = append(msgs, tool("1", strings.Repeat("log line 0123456789 ", bigOut/5))...)
	msgs = append(msgs, tool("2", strings.Repeat("log line 0123456789 ", nextOut/5))...)
	msgs = append(msgs, user("m6", "sigue"))
	msgs = append(msgs, core.AgentMessage{Message: core.Message{MsgID: "a7", Role: "assistant", Content: []core.Content{core.TextContent("sigo")}}})
	return msgs
}

// relaxedV15 keeps every per-fold rule of v15 and drops the whole-prune
// thresholds a two-range toy conversation cannot meet.
func relaxedV15() Variant {
	v := V15()
	v.MinFolds, v.MaxKeepRatio, v.MaxKeepTokens, v.MaxKeepAdditiveFloor = 1, 1, 0, 0
	return v
}

var oversizeNote = strings.Repeat("Read the server logs in pkg/server/log.go: 4,112 lines, request ids 7781-7790, all 200s. ", 6)

// The outline offers a unit that alone exceeds MaxFoldTokens as a range of
// its own and promises every range is valid. Rejecting its fold with
// "split it" asked for the impossible: a range id cannot be split, and the
// model could only leave the unit out and miss the ceiling.
func TestOversizeSingleUnitRangeIsFoldable(t *testing.T) {
	v := relaxedV15()
	msgs := oversizeConversation(30000*4, 2000*4)
	us := BuildUnits(msgs, 32500, 1)
	rs := FoldRanges(us, v)
	if len(rs) == 0 || rs[0].From != rs[0].To || rs[0].Tok <= v.MaxFoldTokens {
		t.Fatalf("want a first range made of one unit over %d tokens: %+v", v.MaxFoldTokens, rs)
	}
	if !strings.Contains(Outline(us, v), rs[0].ID+" | ") {
		t.Fatalf("outline does not offer %s", rs[0].ID)
	}
	a := ApplyArgs{Action: "apply", Folds: []Fold{{Range: rs[0].ID, Note: oversizeNote}}}
	if errs := ResolveRanges(us, &a, v); len(errs) > 0 {
		t.Fatalf("resolve: %v", errs)
	}
	res, err := Validate(msgs, us, a, v, Texts(msgs, us))
	if err != nil {
		t.Fatalf("a range the outline offers was rejected: %v (codes %v)", err, res.Codes)
	}
	// The note floor still applies to it.
	a.Folds[0].Note = "Read the logs."
	res, err = Validate(msgs, us, a, v, Texts(msgs, us))
	if err == nil || !hasStr(res.Codes, "min_chars") || hasStr(res.Codes, "max_fold") {
		t.Fatalf("short note: want only min_chars, got %v %v", res.Codes, err)
	}
}

// Several units over the limit are still a fold to split.
func TestMultiUnitFoldOverLimitStillRejected(t *testing.T) {
	v := relaxedV15()
	msgs := oversizeConversation(20000*4, 20000*4)
	us := BuildUnits(msgs, 40500, 1)
	a := ApplyArgs{Action: "apply", Folds: []Fold{{From: "u002", To: "u003", Note: oversizeNote}}}
	res, err := Validate(msgs, us, a, v, Texts(msgs, us))
	if err == nil || !hasStr(res.Codes, "max_fold") {
		t.Fatalf("want max_fold, got %v %v", res.Codes, err)
	}
}
