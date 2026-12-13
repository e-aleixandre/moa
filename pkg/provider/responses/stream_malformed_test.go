package responses

import (
	"context"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestConsumeStream_MalformedToolArgumentsAreTerminal(t *testing.T) {
	body := strings.NewReader("data: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"call_id\":\"call_1\",\"name\":\"bash\"}}\n\ndata: {\"type\":\"response.function_call_arguments.done\",\"output_index\":0,\"arguments\":\"{bad\"}\n\n")
	ch := make(chan core.AssistantEvent, 8)
	go func() { ConsumeStream(context.Background(), body, ch, "xai", "grok-4.5"); close(ch) }()
	var ends, terminals int
	for ev := range ch {
		if ev.Type == core.ProviderEventToolCallEnd {
			ends++
		}
		if ev.IsTerminal() {
			terminals++
			if ev.Type != core.ProviderEventError {
				t.Errorf("terminal = %s", ev.Type)
			}
		}
	}
	if ends != 0 || terminals != 1 {
		t.Fatalf("tool ends=%d terminals=%d", ends, terminals)
	}
}

func TestConsumeStream_FunctionCallDoneRequiresIdentity(t *testing.T) {
	for _, item := range []string{
		`{"type":"function_call","call_id":"call_1","arguments":"{}"}`,
		`{"type":"function_call","name":"bash","arguments":"{}"}`,
	} {
		t.Run(item, func(t *testing.T) {
			body := strings.NewReader(`data: {"type":"response.output_item.done","output_index":0,"item":` + item + "}\n\n")
			ch := make(chan core.AssistantEvent, 4)
			go func() { ConsumeStream(context.Background(), body, ch, "xai", "grok-4.5"); close(ch) }()
			var ends, terminals int
			for ev := range ch {
				if ev.Type == core.ProviderEventToolCallEnd {
					ends++
				}
				if ev.IsTerminal() {
					terminals++
				}
			}
			if ends != 0 || terminals != 1 {
				t.Fatalf("tool ends=%d terminals=%d", ends, terminals)
			}
		})
	}
}

func TestConsumeStream_TruncatedArgumentsNeedTerminalReason(t *testing.T) {
	const body = `data: {"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_1","name":"write"}}

data: {"type":"response.function_call_arguments.done","arguments":"{"}

`
	for _, status := range []string{"completed", "incomplete"} {
		t.Run(status, func(t *testing.T) {
			sse := body + `data: {"type":"response.completed","response":{"status":"` + status + `","usage":{"output_tokens":2}}}` + "\n\n"
			ch := make(chan core.AssistantEvent, 8)
			ConsumeStream(context.Background(), strings.NewReader(sse), ch, "openai", "gpt-5.6")
			close(ch)
			var terminal core.AssistantEvent
			for ev := range ch {
				if ev.IsTerminal() {
					terminal = ev
				}
			}
			if status == "completed" {
				if terminal.Type != core.ProviderEventError || !strings.Contains(terminal.Error.Error(), "malformed function call arguments") {
					t.Fatalf("expected malformed call error, got %+v", terminal)
				}
			} else if m := terminal.Message; m == nil || m.StopReason != "max_tokens" || m.Usage == nil || m.Usage.Output != 2 {
				t.Fatalf("expected accounted truncation, got %+v", terminal)
			}
		})
	}
}
