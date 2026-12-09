package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/provider/anthropic"
)

// Antigravity's mirror tool names, the ones its history records.
const (
	mirrorToolName   = "antigravity"
	approvalToolName = "antigravity_approval"
)

func TestWithoutForeignMirrorTools_FastPathNoAlloc(t *testing.T) {
	msgs := []core.Message{
		core.NewUserMessage("read main.go"),
		{
			Role: "assistant",
			Content: []core.Content{
				core.ToolCallContent("c1", "read", map[string]any{"path": "main.go"}),
			},
		},
		core.NewToolResultMessage("c1", "read", []core.Content{core.TextContent("package main")}, false),
		{
			Role:    "assistant",
			Content: []core.Content{core.TextContent("Here is main.go.")},
		},
	}

	got := withoutForeignMirrorTools(msgs)
	if &got[0] != &msgs[0] {
		t.Fatal("fast path allocated a new slice when no mirror tools were present")
	}
	allocs := testing.AllocsPerRun(50, func() {
		_ = withoutForeignMirrorTools(msgs)
	})
	if allocs != 0 {
		t.Fatalf("fast path allocs = %v, want 0", allocs)
	}
}

func TestWithoutForeignMirrorTools_FoldsMultiStepTurnAndPreservesInput(t *testing.T) {
	origAssistantContent := []core.Content{
		core.TextContent("Let me inspect the repo."),
		core.ToolCallContent("call_1", mirrorToolName, map[string]any{
			"title": "Run git status",
			"kind":  "execute",
			"input": map[string]any{"command": "git status"},
		}),
	}
	msgs := []core.Message{
		core.NewUserMessage("what changed?"),
		{
			Role:       "assistant",
			Provider:   "antigravity",
			Model:      "agy.neon",
			StopReason: "tool_use",
			Content:    append([]core.Content(nil), origAssistantContent...),
		},
		core.NewToolResultMessage("call_1", mirrorToolName, []core.Content{core.TextContent("M README.md")}, false),
		{
			Role:       "assistant",
			Provider:   "antigravity",
			Model:      "agy.neon",
			StopReason: "tool_use",
			Content: []core.Content{
				core.ToolCallContent("call_2", approvalToolName, map[string]any{
					"title": "Run go test",
					"kind":  "execute",
				}),
			},
		},
		core.NewToolResultMessage("call_2", approvalToolName, []core.Content{core.TextContent("exit status 1")}, true),
		{
			Role:       "assistant",
			Provider:   "antigravity",
			Model:      "agy.neon",
			StopReason: "stop",
			Content:    []core.Content{core.TextContent("Tests failed because README changed.")},
		},
		core.NewUserMessage("now fix it with opus"),
	}

	got := withoutForeignMirrorTools(msgs)
	if len(got) != 3 {
		t.Fatalf("len(got) = %d, want 3 (strict user -> assistant -> user): %#v", len(got), got)
	}
	if got[0].Role != "user" || got[1].Role != "assistant" || got[2].Role != "user" {
		t.Fatalf("unexpected roles: %q, %q, %q", got[0].Role, got[1].Role, got[2].Role)
	}
	if got[1].StopReason != "stop" {
		t.Fatalf("merged assistant StopReason = %q, want stop", got[1].StopReason)
	}
	for _, m := range got {
		if m.Role == "tool_result" {
			t.Fatalf("unexpected tool_result left after folding: %#v", m)
		}
		for _, c := range m.Content {
			if c.Type == "tool_call" {
				t.Fatalf("unexpected tool_call left after folding: %#v", c)
			}
		}
	}
	joined := got[1].Content[0].Text
	for _, wantSub := range []string{
		"Let me inspect the repo.",
		"[Antigravity ran: Run git status",
		`"command":"git status"`,
		"[Antigravity result (Run git status): M README.md]",
		"[Antigravity requested approval: Run go test]",
		"[Antigravity error (Run go test): exit status 1]",
		"Tests failed because README changed.",
	} {
		if !strings.Contains(joined, wantSub) {
			t.Errorf("folded assistant text missing %q:\n%s", wantSub, joined)
		}
	}

	// Verify caller's original slice was never mutated.
	if len(msgs[1].Content) != len(origAssistantContent) || msgs[1].Content[1].Type != "tool_call" {
		t.Fatalf("input msgs mutated: %#v", msgs[1].Content)
	}
}

func TestWithoutForeignMirrorTools_ToolOnlyAssistantAndOrphanLeadingResult(t *testing.T) {
	// Tool-only assistant turn (e.g. thinking stripped earlier) still yields non-empty text.
	msgs := []core.Message{
		core.NewToolResultMessage("orphan_id", mirrorToolName, []core.Content{core.TextContent("stale output")}, false),
		core.NewUserMessage("next"),
		{
			Role:       "assistant",
			StopReason: "tool_use",
			Content: []core.Content{
				core.ToolCallContent("c1", mirrorToolName, map[string]any{"title": "Inspect"}),
			},
		},
	}

	got := withoutForeignMirrorTools(msgs)
	if got[0].Role != "assistant" {
		t.Fatalf("orphan leading mirror tool_result became role %q, want assistant", got[0].Role)
	}
	if !strings.Contains(got[0].Content[0].Text, "[Antigravity result (antigravity): stale output]") {
		t.Fatalf("unexpected orphan text: %q", got[0].Content[0].Text)
	}
	if len(got[2].Content) == 0 || !strings.Contains(got[2].Content[0].Text, "[Antigravity ran: Inspect]") {
		t.Fatalf("tool-only assistant content invalid: %#v", got[2].Content)
	}
}

func TestWithoutForeignMirrorTools_ElidesLongUTF8Safely(t *testing.T) {
	big := strings.Repeat("áéíóú🚀", 2000) // multi-byte UTF-8 > 8192 bytes
	msgs := []core.Message{
		core.NewUserMessage("go"),
		{
			Role:    "assistant",
			Content: []core.Content{core.ToolCallContent("c1", mirrorToolName, map[string]any{"title": "Read log"})},
		},
		core.NewToolResultMessage("c1", mirrorToolName, []core.Content{core.TextContent(big)}, false),
	}

	got := withoutForeignMirrorTools(msgs)
	text := got[1].Content[0].Text
	if !utf8.ValidString(text) {
		t.Fatal("elided output contains invalid UTF-8")
	}
	if len(text) > maxMirrorResultBytes+200 {
		t.Fatalf("elided output unexpectedly large: %d bytes", len(text))
	}
	if !strings.Contains(text, "chars elided") {
		t.Fatalf("expected elision marker in %q", text)
	}
}

func TestAgent_AntigravityHistoryAcceptedByAnthropic(t *testing.T) {
	var captured anthropicTailWireRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&captured); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := anthropicTailWireError(captured); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, anthropicTailDoneSSE)
	}))
	t.Cleanup(srv.Close)

	prov := anthropic.NewWithBaseURL("synthetic-not-a-credential", srv.URL)
	model := anthropicTailModel(t)
	a, err := New(AgentConfig{
		Model:         model,
		Provider:      prov,
		ThinkingLevel: "off",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.LoadState([]core.AgentMessage{
		core.WrapMessage(core.NewUserMessage("inspect repo")),
		core.WrapMessage(core.Message{
			Role:           "assistant",
			Provider:       "antigravity",
			Model:          "agy.neon",
			RequestedModel: "agy.neon",
			StopReason:     "tool_use",
			Content: []core.Content{
				core.ThinkingContent("agy thoughts"),
				core.TextContent("Checking files."),
				core.ToolCallContent("agy_1", "antigravity", map[string]any{"title": "Read go.mod"}),
			},
		}),
		core.WrapMessage(core.NewToolResultMessage("agy_1", "antigravity", []core.Content{core.TextContent("module example")}, false)),
		core.WrapMessage(core.Message{
			Role:           "assistant",
			Provider:       "antigravity",
			Model:          "agy.neon",
			RequestedModel: "agy.neon",
			StopReason:     "stop",
			Content:        []core.Content{core.TextContent("Go version looks fine.")},
		}),
	}, 0); err != nil {
		t.Fatal(err)
	}

	if _, err := a.Send(context.Background(), "continue on Claude"); err != nil {
		t.Fatalf("Send returned error: %v", err)
	}

	if len(captured.Messages) != 3 {
		t.Fatalf("wire messages = %d, want 3 (user, assistant, user): %#v", len(captured.Messages), captured.Messages)
	}
	for _, m := range captured.Messages {
		for _, blk := range m.Content {
			if blk.Type == "tool_use" || blk.Type == "tool_result" {
				t.Fatalf("wire request still has tool block after folding: %#v", blk)
			}
		}
	}
	if !strings.Contains(captured.Messages[1].Content[0].Text, "[Antigravity result (Read go.mod): module example]") {
		t.Fatalf("folded tool result missing in wire payload: %#v", captured.Messages[1].Content)
	}

	// Original transcript in Agent remains untouched for UI history.
	stateMsgs := a.Messages()
	if stateMsgs[2].Role != "tool_result" || stateMsgs[2].ToolName != "antigravity" {
		t.Fatalf("agent transcript lost original mirror tool result: %#v", stateMsgs[2])
	}
}

func TestPreparePrune_StripsForeignMirrorTools(t *testing.T) {
	prov := &pfProvider{normal: pfGrow, prune: pfValidApply}
	f := newPF(t, true, prov)
	state := append([]core.AgentMessage{
		core.WrapMessage(core.NewUserMessage("inspect repo")),
		core.WrapMessage(core.Message{
			Role:           "assistant",
			Provider:       "antigravity",
			Model:          "agy.neon",
			RequestedModel: "agy.neon",
			StopReason:     "tool_use",
			Content: []core.Content{
				core.TextContent("Checking files."),
				core.ToolCallContent("agy_1", "antigravity", map[string]any{"title": "Read go.mod"}),
			},
		}),
		core.WrapMessage(core.NewToolResultMessage("agy_1", "antigravity", []core.Content{core.TextContent("module example")}, false)),
		core.WrapMessage(core.Message{
			Role:           "assistant",
			Provider:       "antigravity",
			Model:          "agy.neon",
			RequestedModel: "agy.neon",
			StopReason:     "stop",
			Content:        []core.Content{core.TextContent("Checked go.mod.")},
		}),
	}, f.ag.Messages()...)
	if err := f.ag.LoadState(state, 0); err != nil {
		t.Fatal(err)
	}
	if err := f.send(t); err != nil {
		t.Fatal(err)
	}

	var pruneReq *core.Request
	for _, r := range prov.requests() {
		if isPruneRequest(r) {
			rc := r
			pruneReq = &rc
			break
		}
	}
	if pruneReq == nil {
		t.Fatal("expected a prune request to be sent")
	}
	for i, m := range pruneReq.Messages {
		if m.Role == "tool_result" && m.ToolName == mirrorToolName {
			t.Fatalf("prune request message[%d] still has foreign mirror tool_result", i)
		}
		for _, c := range m.Content {
			if c.Type == "tool_call" && c.ToolName == mirrorToolName {
				t.Fatalf("prune request message[%d] still has foreign mirror tool_call", i)
			}
		}
	}
}
