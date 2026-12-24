package core_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/prune"
)

func TestToolWorkKeepsCommitmentsAndReplaysBeforeAnotherPrune(t *testing.T) {
	messages := []core.AgentMessage{core.WrapMessage(core.NewUserMessage("Never publish"))}
	for _, tc := range []struct{ name, action, value, receipt string }{
		{"ask_user", "post", "which variant?", "only blue"},
		{"tasks", "create", "description with a condition", "Task #42"},
		{"sessions", "new", "child assignment", "Started session abc. It works on task #42."},
		{"sessions", "send", "pending instruction", "Queued for abc"},
		{"subagent", "", "check only", "started sa-1"},
	} {
		call := core.ToolCallContent("call", tc.name, map[string]any{"action": tc.action, "text": tc.value})
		messages = append(messages, core.WrapMessage(core.Message{Role: "assistant", Content: []core.Content{core.TextContent("verbatim \n"), call}}), core.WrapMessage(core.Message{Role: "tool_result", ToolCallID: "call", ToolName: tc.name, Content: []core.Content{core.TextContent(tc.receipt)}}))
	}
	for i := range messages {
		messages[i].EnsureMsgID()
	}
	spec := core.PlanToolWork(messages)
	got := core.ApplyPrune(messages, spec)
	if len(got) != 6 || !reflect.DeepEqual(messages[0], got[0]) {
		t.Fatal("wrong projection")
	}
	for i, needle := range []string{"which variant?", "description with a condition", "Started session abc", "pending instruction", "check only"} {
		s := core.ExtractAssistantText(got[i+1])
		if !strings.HasPrefix(s, "verbatim \n") || !strings.Contains(s, needle) {
			t.Errorf("missing %q: %q", needle, s)
		}
	}
	if !strings.Contains(core.ExtractAssistantText(got[1]), "only blue") || messages[1].Custom[core.ColdQuestionKey] != nil {
		t.Fatal("lost answer or mutated original")
	}
	us := prune.BuildUnits(got, 0, 0)
	if us[1].Protected != "human-answer" {
		t.Fatal("a later prune could fold the user's answer")
	}
	later := core.PruneSpec{Folds: []core.PruneFold{{FromMsgID: got[3].MsgID, ToMsgID: got[4].MsgID, NoteMsgID: "new-note", Text: "work complete"}}}
	saved, _ := json.Marshal(spec)
	var restored core.PruneSpec
	if err := json.Unmarshal(saved, &restored); err != nil {
		t.Fatal(err)
	}
	replay := core.ApplyContextEdits(messages, []core.ContextEdit{{Prune: &restored}, {Prune: &later}})
	if !reflect.DeepEqual(replay, core.ApplyPrune(got, later)) || !core.IsPruneNote(replay[3]) {
		t.Fatal("later fold could not find the projected assistant")
	}
}

func TestToolWorkBatchIsAtomic(t *testing.T) {
	ms := []core.AgentMessage{
		core.WrapMessage(core.Message{Role: "assistant", MsgID: "m", Content: []core.Content{core.ToolCallContent("a", "read", nil), core.ToolCallContent("b", "read", nil)}}),
		core.WrapMessage(core.Message{Role: "tool_result", MsgID: "first", ToolCallID: "b"}),
		core.WrapMessage(core.Message{Role: "tool_result", MsgID: "second", ToolCallID: "a"}),
	}
	spec := core.PlanToolWork(ms)
	if len(core.ApplyPrune(ms, spec)) != 1 || !strings.Contains(spec.ToolWork["m"], "result=second") {
		t.Fatal("out-of-order results not paired")
	}
	if !core.PlanToolWork(ms[:2]).IsEmpty() {
		t.Fatal("cut through parallel calls")
	}
	for _, id := range []string{"", "b", "unknown"} {
		ms[2].ToolCallID = id
		if !core.PlanToolWork(ms).IsEmpty() || !reflect.DeepEqual(ms, core.ApplyPrune(ms, spec)) {
			t.Fatal("removed an incomplete batch")
		}
	}
}

func TestColdInputPrices(t *testing.T) {
	for _, tc := range []struct {
		id             string
		fast, extended bool
		n              int
		want           float64
	}{
		{"gpt-6.2-sol", false, false, 400000, 2},
		{"gpt-6.2-sol", true, false, 100000, .5},
		{"claude-opus-5-6", false, false, 400000, 2},
		{"claude-opus-5-6", false, true, 400000, 3.2},
		{"unknown", false, true, 400000, 0},
	} {
		m, _ := core.ResolveModel(tc.id)
		if got := core.ColdInputCost(m, tc.fast, tc.extended, tc.n); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.id, got, tc.want)
		}
	}
}
