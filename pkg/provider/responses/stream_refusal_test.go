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
