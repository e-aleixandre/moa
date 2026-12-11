package prune

import (
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

// A fold's endpoints are messages the session rebuilds from its tree under the
// same ID; otherwise the reloaded context could not find them and the fold
// would silently not replay. Live-only records (session_event) and hidden
// prompts (prepare_compact) at the edge of a range stay outside the fold, and
// a range made only of them is not folded at all.
func TestPlan_FoldEndpointsAreRebuiltMessages(t *testing.T) {
	v := V15()
	v.MinNoteCharsPer10K, v.MinFolds, v.MaxKeepRatio, v.MaxKeepTokens, v.MaxKeepAdditiveFloor = 0, 1, 1, 0, 0
	mk := func(id, role, text string, custom map[string]any) core.AgentMessage {
		return core.AgentMessage{Message: core.Message{MsgID: id, Role: role, Content: []core.Content{core.TextContent(text)}}, Custom: custom}
	}
	msgs := []core.AgentMessage{
		mk("m1", "user", "arranca la migración", nil),
		mk("rec", "session_event", "provider wait", map[string]any{"type": "provider_wait_note"}),
		mk("m3", "assistant", "leo el esquema", nil),
		mk("m4", "assistant", "esquema leído", nil),
		mk("prep", "user", "write down what you need", map[string]any{"source": "prepare_compact", "internal": true}),
		mk("m6", "user", "sigue", nil),
	}
	us := BuildUnits(msgs, 400, 1)
	texts := Texts(msgs, us)
	const note = "Lectura del esquema completada sin incidencias."

	args := ApplyArgs{Folds: []Fold{{From: "u002", To: "u005", Note: note}}}
	res, err := Validate(msgs, us, args, v, texts)
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	spec := Plan(msgs, us, args, res, "p1", true)
	if len(spec.Folds) != 1 || spec.Folds[0].FromMsgID != "m3" || spec.Folds[0].ToMsgID != "m4" {
		t.Fatalf("folds %+v, want m3..m4", spec.Folds)
	}

	args = ApplyArgs{Folds: []Fold{{From: "u002", To: "u002", Note: note}}}
	res, err = Validate(msgs, us, args, v, texts)
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if spec := Plan(msgs, us, args, res, "p1", true); len(spec.Folds) != 0 {
		t.Fatalf("folds %+v, want none for a live-only range", spec.Folds)
	}
}

// The note of an elided unit is written once, on its first result; the other
// results keep their place with a short pointer.
func TestPlan_ElideNoteOnlyOnFirstResult(t *testing.T) {
	v := relaxedV15()
	v.MinFolds = 0
	text := func(s string) []core.Content { return []core.Content{core.TextContent(s)} }
	call := func(id string) core.Content { return core.Content{Type: "tool_call", ToolCallID: id, ToolName: "read"} }
	msgs := []core.AgentMessage{
		{Message: core.Message{MsgID: "m1", Role: "user", Content: text("lee")}},
		{Message: core.Message{MsgID: "a1", Role: "assistant", Content: []core.Content{call("c1"), call("c2")}}},
		{Message: core.Message{MsgID: "r1", Role: "tool_result", ToolCallID: "c1", Content: text(strings.Repeat("log ", 800))}},
		{Message: core.Message{MsgID: "r2", Role: "tool_result", ToolCallID: "c2", Content: text(strings.Repeat("log ", 800))}},
		{Message: core.Message{MsgID: "m5", Role: "user", Content: text("sigue")}},
		{Message: core.Message{MsgID: "a6", Role: "assistant", Content: text("sigo")}},
	}
	us := BuildUnits(msgs, 2000, 1)
	note := "Read two server logs in pkg/server/log.go, request ids 7781-7790, all 200s."
	args := ApplyArgs{Elide: []Elide{{Unit: us[1].ID, Note: note}}}
	res, err := Validate(msgs, us, args, v, Texts(msgs, us))
	if err != nil {
		t.Fatal(err)
	}
	spec := Plan(msgs, us, args, res, "p1", true)
	if len(spec.Elides) != 2 || spec.Elides[0].MsgID != "r1" || spec.Elides[1].MsgID != "r2" {
		t.Fatalf("elides %+v, want one per tool result", spec.Elides)
	}
	if !strings.Contains(spec.Elides[0].Text, note) || strings.Contains(spec.Elides[1].Text, note) || !strings.Contains(spec.Elides[1].Text, "Output pruned") {
		t.Fatalf("note placement: %+v", spec.Elides)
	}
}
