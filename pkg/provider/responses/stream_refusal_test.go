package responses

import (
	"context"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestConsumeStream_RefusalStopReason(t *testing.T) {
	const refusal = `{"type":"refusal","refusal":"No."}`
	const partialCall = `data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","call_id":"call_1","name":"write"}}

data: {"type":"response.function_call_arguments.delta","output_index":0,"delta":"{"}

`
	for _, tc := range []struct {
		name, content, status, wantReason, wantText string
		partial                                     bool
	}{
		{"plain text", `{"type":"output_text","text":"No."}`, "completed", "end_turn", "No.", false},
		{"mixed", `{"type":"output_text","text":"Answer: "},` + refusal, "completed", "refusal", "Answer: No.", false},
		{"empty refusal", `{"type":"refusal","refusal":""}`, "completed", "refusal", "", false},
		{"truncated", refusal, "incomplete", "max_tokens", "No.", false},
		{"cancelled", refusal, "cancelled", "cancelled", "No.", false},
		{"pending call", refusal, "completed", "refusal", "No.", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `data: {"type":"response.output_item.added","output_index":1,"item":{"type":"message","id":"msg_1"}}

data: {"type":"response.output_item.done","output_index":1,"item":{"type":"message","id":"msg_1","content":[` + tc.content + `]}}

data: {"type":"response.completed","response":{"status":"` + tc.status + `","usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}}

`
			if tc.partial {
				body = partialCall + body
			}
			ch := make(chan core.AssistantEvent, 8)
			ConsumeStream(context.Background(), strings.NewReader(body), ch, "openai", "gpt-5.6")
			close(ch)
			var final *core.Message
			for ev := range ch {
				if ev.IsTerminal() {
					if ev.Type != core.ProviderEventDone || ev.Message == nil || final != nil {
						t.Fatalf("unexpected terminal event: %+v", ev)
					}
					final = ev.Message
				}
			}
			if final == nil || final.StopReason != tc.wantReason {
				t.Fatalf("want %s, got %+v", tc.wantReason, final)
			}
			if u := final.Usage; u == nil || u.Input != 10 || u.Output != 2 || u.TotalTokens != 12 {
				t.Fatalf("usage = %+v", u)
			}
			blocks := final.Content
			if tc.partial {
				if len(blocks) != 2 || blocks[0].ToolCallID != "call_1" || blocks[0].Arguments != nil {
					t.Fatalf("missing partial call: %+v", blocks)
				}
				blocks = blocks[1:]
			}
			if len(blocks) != 1 || blocks[0].Type != "text" || blocks[0].Text != tc.wantText {
				t.Fatalf("want text %q, got %+v", tc.wantText, blocks)
			}
		})
	}
}

func TestConsumeStream_RefusalWithPartialCall(t *testing.T) {
	const call = `{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","call_id":"call_1","name":"write"}}`
	const argsDone = `{"type":"response.function_call_arguments.done","output_index":0,"arguments":"{"}`
	const callDone = `{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","call_id":"call_1","name":"write","status":"incomplete","arguments":"{"}}`
	const added = `{"type":"response.output_item.added","output_index":1,"item":{"type":"message","id":"msg_1"}}`
	const refused = `{"type":"response.refusal.done","output_index":1,"item_id":"msg_1","refusal":"No."}`
	const message = `{"type":"message","id":"msg_1","content":[{"type":"refusal","refusal":"No."}]}`
	const itemDone = `{"type":"response.output_item.done","output_index":1,"item":` + message + `}`
	const terminal = `{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}`
	const completed = terminal + `}}`
	const output = terminal + `,"output":[{"type":"function_call","call_id":"call_1","status":"incomplete","arguments":"{"},` + message + `]}}`
	for _, tc := range []struct {
		name   string
		events []string
	}{
		{"incomplete item", []string{callDone, added, itemDone, completed}},
		{"truncated args", []string{argsDone, added, itemDone, completed}},
		{"refusal done", []string{added, refused, completed}},
		{"only final output", []string{output}},
		{"open message", []string{added, output}},
		{"all signals", []string{argsDone, callDone, added, refused, itemDone, output}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := "data: " + call + "\n\ndata: " + strings.Join(tc.events, "\n\ndata: ") + "\n\n"
			ch := make(chan core.AssistantEvent, 16)
			ConsumeStream(context.Background(), strings.NewReader(body), ch, "openai", "gpt-5.6")
			close(ch)
			var done int
			for ev := range ch {
				switch ev.Type {
				case core.ProviderEventError, core.ProviderEventToolCallEnd:
					t.Fatalf("unexpected %s: %v", ev.Type, ev.Error)
				case core.ProviderEventDone:
					done++
					m := ev.Message
					if m.StopReason != "refusal" || len(m.Content) != 2 || m.Content[0].ToolCallID != "call_1" || m.Content[0].Arguments != nil || m.Content[1].Text != "No." {
						t.Fatalf("expected partial call and one refusal: %+v", m)
					}
					if u := m.Usage; u == nil || u.Input != 10 || u.Output != 2 || u.TotalTokens != 12 {
						t.Fatalf("usage = %+v", u)
					}
				}
			}
			if done != 1 {
				t.Fatalf("got %d terminal messages", done)
			}
		})
	}
}
