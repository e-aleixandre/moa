package serve

import (
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestLimitHistoryTailSized_MatchesEncodedHistorySize(t *testing.T) {
	msgs := make([]core.AgentMessage, 0, 80)
	for i := range 40 {
		msgs = append(msgs,
			core.WrapMessage(core.NewUserMessage("prompt "+strings.Repeat("x", 120))),
			core.WrapMessage(core.Message{
				Role: "assistant",
				Content: []core.Content{
					core.TextContent("reply " + strings.Repeat("y", 200)),
					core.ToolCallContent("call-"+string(rune('a'+i%26)), "read", map[string]any{"path": "/tmp/example.go"}),
				},
			}),
			core.WrapMessage(core.NewToolResultMessage("call-"+string(rune('a'+i%26)), "read", []core.Content{
				core.TextContent(strings.Repeat("z", 300)),
			}, false)),
		)
	}

	for _, budget := range []int{2048, 8192, initHistoryMaxBytes} {
		bounded, _, reported := limitHistoryTailSized(msgs, budget, initHistoryMaxMessages)
		actual := encodedHistorySize(bounded)
		if reported != actual {
			t.Fatalf("budget=%d: reported encoded size %d != actual encodedHistorySize %d", budget, reported, actual)
		}
	}

	// Oversized single message degraded by fitMessageWithin must also report exact size.
	huge := []core.AgentMessage{
		core.WrapMessage(core.Message{
			Role: "assistant",
			Content: []core.Content{
				core.TextContent(strings.Repeat("a", 4000)),
				core.TextContent(strings.Repeat("b", 4000)),
				core.TextContent(strings.Repeat("c", 4000)),
			},
		}),
	}
	bounded, _, reported := limitHistoryTailSized(huge, 4096, initHistoryMaxMessages)
	actual := encodedHistorySize(bounded)
	if reported != actual {
		t.Fatalf("oversized: reported encoded size %d != actual encodedHistorySize %d", reported, actual)
	}
}

func BenchmarkLimitHistoryTail(b *testing.B) {
	msgs := make([]core.AgentMessage, 0, 240)
	for i := range 80 {
		id := "call-" + string(rune('a'+i%26))
		msgs = append(msgs,
			core.WrapMessage(core.NewUserMessage("user turn "+strings.Repeat("u", 256))),
			core.WrapMessage(core.Message{
				Role: "assistant",
				Content: []core.Content{
					core.TextContent("assistant response " + strings.Repeat("a", 1024)),
					core.ToolCallContent(id, "edit", map[string]any{"path": "pkg/serve/ws.go", "old": strings.Repeat("o", 512), "new": strings.Repeat("n", 512)}),
				},
			}),
			core.WrapMessage(core.NewToolResultMessage(id, "edit", []core.Content{
				core.TextContent("ok " + strings.Repeat("r", 1024)),
			}, false)),
		)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _, _ = limitHistoryTailSized(msgs, initHistoryMaxBytes, initFullTailMaxMessages)
	}
}
