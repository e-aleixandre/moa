package core_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/compaction"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/history"
	"github.com/e-aleixandre/moa/pkg/provider/responses"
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
	spec := core.PlanToolWork(messages, len(messages))
	got := core.ApplyPrune(messages, spec)
	if len(got) != 11 || !reflect.DeepEqual(messages[0], got[0]) {
		t.Fatal("wrong projection")
	}
	for i, needle := range []string{"which variant?", "description with a condition", "Started session abc", "pending instruction", "check only"} {
		if core.ExtractAssistantText(got[2*i+1]) != "verbatim \n" {
			t.Fatal("changed assistant text")
		}
		note := got[2*i+2]
		s := note.Content[0].Text
		if !core.IsHiddenInternalPrompt(note) || !strings.HasPrefix(s, "<removed_tool_work>") || !strings.Contains(s, needle) {
			t.Errorf("missing %q: %q", needle, s)
		}
	}
	if !strings.Contains(got[2].Content[0].Text, "only blue") || messages[1].Custom[core.ColdQuestionKey] != nil {
		t.Fatal("lost answer or mutated original")
	}
	us := prune.BuildUnits(got, 0, 0)
	if us[2].Protected != "human-answer" {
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
	spec := core.PlanToolWork(ms, len(ms))
	if len(core.ApplyPrune(ms, spec)) != 1 || !strings.Contains(spec.ToolWork["m"], "[m/second]") {
		t.Fatal("out-of-order results not paired")
	}
	if !core.PlanToolWork(ms, 2).IsEmpty() {
		t.Fatal("cut through parallel calls")
	}
	for _, id := range []string{"", "b", "unknown"} {
		ms[2].ToolCallID = id
		if !core.PlanToolWork(ms, len(ms)).IsEmpty() || !reflect.DeepEqual(ms, core.ApplyPrune(ms, spec)) {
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

func TestToolWorkRetiresOnlyObsoleteState(t *testing.T) {
	snapshot := func(id string) core.AgentMessage {
		return core.AgentMessage{Message: core.Message{MsgID: id, Role: "user", Content: []core.Content{core.TextContent("replaces earlier state")}}, Custom: map[string]any{"source": core.SourceForYouSnapshot}}
	}
	thinking := core.Content{Type: "thinking", Thinking: "private", ThinkingSignature: "opaque"}
	text := core.Content{Type: "text", Text: "  unchanged\n", TextSignature: `{"v":1,"phase":"commentary"}`}
	msgs := []core.AgentMessage{
		snapshot("first"),
		{Message: core.Message{Role: "user", MsgID: "human", Content: []core.Content{core.TextContent("compaction_notice"), {Type: "image", Data: "image"}, {Type: "document", Data: "document"}}}},
		{Message: core.Message{Role: "user", MsgID: "notice", Content: []core.Content{core.TextContent("obsolete")}}, Custom: map[string]any{"source": "compaction_notice", "internal": true}},
		{Message: core.Message{Role: "assistant", MsgID: "agent", Content: []core.Content{thinking, text}}},
		snapshot("current"),
		{Message: core.Message{Role: "assistant", MsgID: "tail", Content: []core.Content{thinking, text}}},
	}
	spec := core.PlanToolWork(msgs, 5)
	got := core.ApplyPrune(msgs, spec)
	kept := msgs[3]
	kept.Content = []core.Content{text}
	want := []core.AgentMessage{msgs[1], kept, msgs[4], msgs[5]}
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(msgs[3].Content[0], thinking) {
		t.Fatal("wrong stale-state projection or mutated original")
	}
	// A new snapshot after the edit must not change its replay, but a new
	// edit at the same cut now has a later snapshot in the protected suffix.
	msgs = append(msgs, snapshot("later"))
	if !reflect.DeepEqual(core.ApplyPrune(msgs, spec), append(want, msgs[6])) {
		t.Fatal("replay re-planned against new state")
	}
	if !reflect.DeepEqual(core.ApplyPrune(msgs, core.PlanToolWork(msgs, 5)), []core.AgentMessage{msgs[1], kept, msgs[5], msgs[6]}) {
		t.Fatal("superseded snapshot in prefix survived")
	}
}

func TestToolWorkInternalBlocks(t *testing.T) {
	var msgs []core.AgentMessage
	for _, id := range []string{"a", "b", "c"} {
		c := []core.Content{core.ToolCallContent(id, "read", nil)}
		if id == "c" {
			c = append([]core.Content{core.TextContent("Still checking.")}, c...)
		}
		msgs = append(msgs, core.WrapMessage(core.Message{Role: "assistant", MsgID: id, Content: c}), core.WrapMessage(core.Message{Role: "tool_result", MsgID: "r" + id, ToolCallID: id, Content: []core.Content{core.TextContent("large output")}}))
	}
	got := core.ApplyPrune(msgs, core.PlanToolWork(msgs, len(msgs)))
	if len(got) != 3 || core.ExtractAssistantText(got[1]) != "Still checking." || !strings.Contains(got[0].Content[0].Text, "[b/rb]") {
		t.Fatal("not grouped around literal text")
	}
	us := prune.BuildUnits(got, 0, 0)
	tool := history.NewTool(func(visit func(*core.AgentMessage)) error {
		for i := range got {
			visit(&got[i])
		}
		return nil
	})
	for _, i := range []int{0, 2} {
		m := got[i]
		text := m.Content[0].Text
		if us[i].Human || !core.IsPruneNote(m) || m.Custom["internal"] != true || !strings.Contains(text, "history action=read") || !strings.HasSuffix(text, "</removed_tool_work>") {
			t.Fatal("reference presented as human or not recoverable")
		}
		r, err := tool.Execute(t.Context(), map[string]any{"action": "read", "id": m.MsgID}, nil)
		if err != nil || !r.IsError {
			t.Fatal("internal message exposed through history")
		}
	}
	if strings.Contains(compaction.SerializeForSummary(got, 200000), "[User]") {
		t.Fatal("internal note attributed to user")
	}
}

func TestToolWorkOpenAIPhase(t *testing.T) {
	for _, provider := range []string{"openai", "xai", "meta"} {
		for _, phase := range []string{"commentary", "final_answer"} {
			m := core.WrapMessage(core.Message{Role: "assistant", MsgID: "a", Provider: provider, Model: "gpt-6.3-astra", Content: []core.Content{{Type: "thinking", ThinkingSignature: "rs_1"}, {Type: "text", Text: "answer", TextSignature: `{"v":1,"id":"msg_real","phase":"` + phase + `"}`}}})
			msgs := []core.AgentMessage{m}
			got := core.ApplyPrune(msgs, core.PlanToolWork(msgs, 1))
			sig := got[0].Content[0].TextSignature
			if id, ph := responses.ParseTextSignature(sig); id != "" || ph != phase {
				t.Fatalf("wrong projected signature %s", sig)
			}
			model, _ := core.ResolveModel(m.Model)
			body, err := responses.BuildRequestBody(core.Request{Model: model, Messages: []core.Message{got[0].Message}}, responses.Dialect{Provider: "openai", Model: m.Model})
			if err != nil || strings.Contains(string(body), "msg_real") || !strings.Contains(string(body), `"phase":"`+phase+`"`) {
				t.Fatalf("wrong wire item: %s %v", body, err)
			}
		}
	}
}
