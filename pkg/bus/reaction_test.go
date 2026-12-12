package bus

import (
	"github.com/e-aleixandre/moa/pkg/core"
	"testing"
)

func TestReactionProjections(t *testing.T) {
	r := core.Reaction{Target: "msg", Emoji: "👀", From: "assistant"}
	result := core.TextResult("reacted")
	result.Custom = r.Custom()
	result.Custom["private"] = true
	event := core.AgentEvent{Type: core.AgentEventToolExecEnd, ToolName: "react", Result: &result}
	end := TranslateAgentEvent("sid", 1, event)[0].(ToolExecEnded)
	live := EndedLiveToolCall(event)
	if end.Reaction == nil || live.Reaction == nil || *end.Reaction != r || *live.Reaction != r {
		t.Fatalf("reaction not projected: %+v %+v", end, live)
	}
	event.IsError = true
	if EndedLiveToolCall(event).Reaction != nil {
		t.Fatal("failed tool reacted")
	}
	projected := projectLiveCustom(result.Custom)
	if projected["private"] != nil || core.ReactionFromCustom(projected) == nil {
		t.Fatalf("projection: %v", projected)
	}
}
