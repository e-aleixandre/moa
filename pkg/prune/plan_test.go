package prune

import (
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
