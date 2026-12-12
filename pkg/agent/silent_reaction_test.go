package agent

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/extension"
)

func reactionTool(name string, fail bool, source string) core.Tool {
	return core.Tool{
		Name:       name,
		Parameters: json.RawMessage(`{"type":"object"}`),
		Effect:     core.EffectReadOnly,
		Execute: func(context.Context, map[string]any, func(core.Result)) (core.Result, error) {
			var res core.Result
			if fail {
				res = core.ErrorResult("nope")
			} else {
				res = core.TextResult("ok")
			}
			if source != "" {
				res.Custom = map[string]any{"source": source}
			}
			return res, nil
		},
	}
}

func emptyEndTurn() func(req core.Request) (<-chan core.AssistantEvent, error) {
	return func(req core.Request) (<-chan core.AssistantEvent, error) {
		ch := make(chan core.AssistantEvent, 4)
		msg := core.Message{Role: "assistant", StopReason: "end_turn", Timestamp: time.Now().Unix()}
		ch <- core.AssistantEvent{Type: core.ProviderEventStart, Partial: &msg}
		ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: &msg}
		close(ch)
		return ch, nil
	}
}

func countAssistant(msgs []core.AgentMessage) int {
	n := 0
	for _, m := range msgs {
		if m.Role == "assistant" {
			n++
		}
	}
	return n
}

func TestReactionAck_SilentClose(t *testing.T) {
	partialEmpty := func(delta core.AssistantEvent) func(core.Request) (<-chan core.AssistantEvent, error) {
		return func(core.Request) (<-chan core.AssistantEvent, error) {
			ch := make(chan core.AssistantEvent, 3)
			ch <- core.AssistantEvent{Type: core.ProviderEventStart}
			ch <- delta
			ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: &core.EmptyResponseError{Provider: "mock"}}
			close(ch)
			return ch, nil
		}
	}
	cases := map[string]func(core.Request) (<-chan core.AssistantEvent, error){
		"empty_error":     emptyResponseProvider(nil),
		"empty_final":     emptyEndTurn(),
		"thinking_only":   partialEmpty(core.AssistantEvent{Type: core.ProviderEventThinkingDelta, Delta: "Acknowledged"}),
		"whitespace_only": partialEmpty(core.AssistantEvent{Type: core.ProviderEventTextDelta, Delta: " "}),
	}
	for name, empty := range cases {
		t.Run(name, func(t *testing.T) {
			prov := NewMockProvider(toolCallResponse("r1", "react", nil), empty)
			ag := newTestAgent(prov, reactionTool("react", false, "reaction"))
			events := collectEvents(ag)
			msgs, err := ag.Run(context.Background(), "hi")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if prov.calls != 2 {
				t.Fatalf("calls = %d, want 2 (no retry)", prov.calls)
			}
			if last := msgs[len(msgs)-1]; last.Role != "tool_result" {
				t.Fatalf("no empty bubble expected, last = %+v", last)
			}
			if got := countAssistant(msgs); got != 1 {
				t.Fatalf("assistant messages = %d, want 1", got)
			}
			if waitForEvent(events, core.AgentEventError, 100*time.Millisecond) {
				t.Fatal("no error event expected")
			}
		})
	}
}

func TestReactionAck_CanStillSpeak(t *testing.T) {
	prov := NewMockProvider(toolCallResponse("r1", "react", nil), simpleTextResponse("done"))
	ag := newTestAgent(prov, reactionTool("react", false, "reaction"))
	msgs, err := ag.Run(context.Background(), "hi")
	if err != nil {
		t.Fatal(err)
	}
	if last := msgs[len(msgs)-1]; last.Role != "assistant" || last.Content[0].Text != "done" {
		t.Fatalf("text after react must persist, got %+v", last)
	}
}

func TestReactionAck_NotSilentOtherwise(t *testing.T) {
	cases := map[string][]core.Tool{
		"failed_react": {reactionTool("react", true, "reaction")},
		"other_tool":   {reactionTool("react", false, ""), readOnlyTool("other")},
	}
	for name, tools := range cases {
		t.Run(name, func(t *testing.T) {
			// Retry budget is spent (2 empties) and the run then fails as before.
			prov := NewMockProvider(
				toolCallResponse("r1", "react", nil),
				emptyResponseProvider(nil), emptyResponseProvider(nil), emptyResponseProvider(nil),
			)
			ag := newTestAgent(prov, tools...)
			_, err := ag.Run(context.Background(), "hi")
			if err == nil {
				t.Fatal("empty response must still fail")
			}
			if prov.calls < 3 {
				t.Fatalf("calls = %d, empty retries expected", prov.calls)
			}
		})
	}
}

func TestReactionAck_MixedBatchNotSilent(t *testing.T) {
	mixed := func(req core.Request) (<-chan core.AssistantEvent, error) {
		ch := make(chan core.AssistantEvent, 4)
		msg := core.Message{Role: "assistant", StopReason: "tool_use", Timestamp: time.Now().Unix(),
			Content: []core.Content{core.ToolCallContent("a", "react", nil), core.ToolCallContent("b", "other", nil)}}
		ch <- core.AssistantEvent{Type: core.ProviderEventStart, Partial: &msg}
		ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: &msg}
		close(ch)
		return ch, nil
	}
	prov := NewMockProvider(mixed, emptyResponseProvider(nil), emptyResponseProvider(nil), emptyResponseProvider(nil))
	ag := newTestAgent(prov, reactionTool("react", false, "reaction"), readOnlyTool("other"))
	if _, err := ag.Run(context.Background(), "hi"); err == nil {
		t.Fatal("empty response after a mixed batch must still fail")
	}
}

func TestReactionAck_StopHooksStillRun(t *testing.T) {
	var hookCalls atomic.Int32
	ext := &testExtension{initFunc: func(api extension.API) error {
		api.OnBeforeAgentEnd(func(_ context.Context, info core.StopContext) *core.BeforeAgentEndDecision {
			if hookCalls.Add(1) == 1 {
				return &core.BeforeAgentEndDecision{Block: true, Reason: "say something"}
			}
			return nil
		})
		return nil
	}}
	reg := core.NewRegistry()
	_ = reg.Register(reactionTool("react", false, "reaction"))
	prov := NewMockProvider(toolCallResponse("r1", "react", nil), emptyEndTurn(), simpleTextResponse("fixed"))
	ag, err := New(AgentConfig{
		Provider:      prov,
		Model:         core.Model{ID: "test-model"},
		Tools:         reg,
		WorkspaceRoot: t.TempDir(),
		Extensions:    []extension.Extension{ext},
	})
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := ag.Run(context.Background(), "hi")
	if err != nil {
		t.Fatal(err)
	}
	if hookCalls.Load() != 2 || prov.calls != 3 {
		t.Fatalf("hook calls = %d, provider calls = %d; want 2 and 3", hookCalls.Load(), prov.calls)
	}
	if got := countAssistant(msgs); got != 2 {
		t.Fatalf("assistant messages = %d, want 2 (no empty one)", got)
	}
}
