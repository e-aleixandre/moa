package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/e-aleixandre/moa/pkg/core"
)

func promptBlockText(p *prompt, idx int) string {
	if p == nil || idx < 0 || idx >= len(p.blocks) {
		return ""
	}
	m, _ := p.blocks[idx].(map[string]any)
	s, _ := m["text"].(string)
	return s
}

func TestPlanPrompt_FreshSession(t *testing.T) {
	u1 := core.NewUserMessage("hello gemini")
	p, fresh, err := planPrompt([]core.Message{u1}, "")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if fresh {
		t.Fatal("fresh session unexpectedly requested needFreshACP")
	}
	if len(p.blocks) != 1 || promptBlockText(p, 0) != "hello gemini" {
		t.Fatalf("unexpected blocks: %#v", p.blocks)
	}
}

func TestPlanPrompt_SwitchedFromForeignWithoutMark(t *testing.T) {
	msgs := []core.Message{
		core.NewUserMessage("first question"),
		{
			Role:           "assistant",
			Provider:       "anthropic",
			Model:          "claude-opus-5-5",
			RequestedModel: "claude-opus-5-5",
			Content: []core.Content{
				core.ThinkingContent("secret thinking"),
				core.TextContent("Opus answer"),
				core.ToolCallContent("tc1", "read", map[string]any{"path": "go.mod"}),
			},
		},
		core.NewToolResultMessage("tc1", "read", []core.Content{core.TextContent("module example")}, false),
		{
			Role:     "assistant",
			Provider: "anthropic",
			Model:    "claude-opus-5-5",
			Content:  []core.Content{core.TextContent("Ready.")},
		},
		core.NewUserMessage("now continue on gemini"),
	}

	p, fresh, err := planPrompt(msgs, "")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if !fresh {
		t.Fatal("expected needFreshACP = true after switching from Opus")
	}
	if len(p.blocks) != 2 {
		t.Fatalf("len(blocks) = %d, want 2 (bridge + tail user): %#v", len(p.blocks), p.blocks)
	}
	bridge := promptBlockText(p, 0)
	for _, want := range []string{
		"<prior_conversation_context>",
		"[User]: first question",
		"[Assistant]: Opus answer",
		`[Tool: read {"path":"go.mod"}]`,
		"[Tool result (read): module example]",
		"[Assistant]: Ready.",
		"</prior_conversation_context>",
	} {
		if !strings.Contains(bridge, want) {
			t.Errorf("bridge missing %q:\n%s", want, bridge)
		}
	}
	if strings.Contains(bridge, "secret thinking") {
		t.Errorf("bridge leaked thinking block:\n%s", bridge)
	}
	if promptBlockText(p, 1) != "now continue on gemini" {
		t.Fatalf("tail block = %q", promptBlockText(p, 1))
	}
}

func TestPlanPrompt_IncrementalGeminiTurn(t *testing.T) {
	u1 := core.NewUserMessage("first gemini question")
	u1.MsgID = "u1"
	a1 := core.Message{
		Role:           "assistant",
		Provider:       ProviderName,
		Model:          "agy.neon",
		RequestedModel: "agy.neon",
		Content:        []core.Content{core.TextContent("gemini reply")},
	}
	u2 := core.NewUserMessage("follow up")
	u2.MsgID = "u2"

	p, fresh, err := planPrompt([]core.Message{u1, a1, u2}, "u1")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if fresh {
		t.Fatal("expected incremental path without needFreshACP")
	}
	if len(p.blocks) != 1 || promptBlockText(p, 0) != "follow up" {
		t.Fatalf("unexpected incremental blocks: %#v", p.blocks)
	}
}

func TestPlanPrompt_GeminiToOpusAndBackToGemini(t *testing.T) {
	u1 := core.NewUserMessage("on gemini")
	u1.MsgID = "u1"
	a1 := core.Message{
		Role:           "assistant",
		Provider:       ProviderName,
		Model:          "agy.neon",
		RequestedModel: "agy.neon",
		Content:        []core.Content{core.TextContent("gemini work")},
	}
	u2 := core.NewUserMessage("ask opus")
	u2.MsgID = "u2"
	a2 := core.Message{
		Role:           "assistant",
		Provider:       "anthropic",
		Model:          "claude-opus-5-5",
		RequestedModel: "claude-opus-5-5",
		Content:        []core.Content{core.TextContent("opus response")},
	}
	u3 := core.NewUserMessage("back to gemini")
	u3.MsgID = "u3"

	p, fresh, err := planPrompt([]core.Message{u1, a1, u2, a2, u3}, "u1")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if !fresh {
		t.Fatal("expected needFreshACP = true after intermediate Opus turn")
	}
	bridge := promptBlockText(p, 0)
	if !strings.Contains(bridge, "[Assistant]: opus response") || !strings.Contains(bridge, "[User]: on gemini") {
		t.Fatalf("bridge missing expected turns:\n%s", bridge)
	}
	if promptBlockText(p, 1) != "back to gemini" {
		t.Fatalf("tail = %q", promptBlockText(p, 1))
	}
	if p.mark != "u3" {
		t.Fatalf("mark = %q, want u3", p.mark)
	}
}

func TestPlanPrompt_PureGeminiRewindStillRefused(t *testing.T) {
	uOther := core.NewUserMessage("after rewind")
	uOther.MsgID = "u2"
	_, _, err := planPrompt([]core.Message{uOther}, "rewound-mark")
	if !errors.Is(err, ErrHistoryDiverged) {
		t.Fatalf("err = %v, want ErrHistoryDiverged", err)
	}

	// Native compact placeholder does not count as foreign compaction when mark vanished.
	nativeCompact := core.Message{
		Role:    "compaction_summary",
		Content: []core.Content{core.TextContent(nativeCompactionPlaceholder)},
	}
	_, _, err = planPrompt([]core.Message{nativeCompact, uOther}, "rewound-mark")
	if !errors.Is(err, ErrHistoryDiverged) {
		t.Fatalf("native placeholder err = %v, want ErrHistoryDiverged", err)
	}
}

func TestPlanPrompt_CompactedPastOldGeminiMarkBridges(t *testing.T) {
	summary := core.Message{
		Role:    "compaction_summary",
		Content: []core.Content{core.TextContent("Opus summarized earlier work on billing.")},
	}
	uTail := core.NewUserMessage("resume with gemini")
	uTail.MsgID = "u9"

	p, fresh, err := planPrompt([]core.Message{summary, uTail}, "old-compacted-mark")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if !fresh {
		t.Fatal("expected needFreshACP = true when compacted by Opus past old Gemini mark")
	}
	bridge := promptBlockText(p, 0)
	if !strings.Contains(bridge, "[Summary of earlier conversation]: Opus summarized earlier work on billing.") {
		t.Fatalf("bridge missing compaction summary:\n%s", bridge)
	}
}

func TestPlanPrompt_EmptyTailReturnsNothingToSend(t *testing.T) {
	msgs := []core.Message{
		core.NewUserMessage("u1"),
		{Role: "assistant", Provider: "anthropic", Content: []core.Content{core.TextContent("a1")}},
		core.NewUserMessage("<foryou_snapshot>ignored</foryou_snapshot>"),
	}
	p, fresh, err := planPrompt(msgs, "")
	if err != nil || p != nil || fresh {
		t.Fatalf("got p=%v fresh=%v err=%v, want nil, false, nil", p, fresh, err)
	}
}

func TestPlanPrompt_BudgetKeepsNewestAndValidUTF8(t *testing.T) {
	msgs := []core.Message{
		core.NewUserMessage("very old first message"),
		{Role: "assistant", Provider: "anthropic", Content: []core.Content{core.TextContent("very old first reply")}},
	}
	chunk := strings.Repeat("áéíóú ", 3000) // ~21KB UTF-8 per turn
	for i := 0; i < 8; i++ {
		msgs = append(msgs,
			core.NewUserMessage("turn-"+string(rune('A'+i))+" "+chunk),
			core.Message{Role: "assistant", Provider: "anthropic", Content: []core.Content{core.TextContent("reply-" + string(rune('A'+i)))}},
		)
	}
	msgs = append(msgs, core.NewUserMessage("<system-reminder>skip me</system-reminder>"))
	msgs = append(msgs, core.NewUserMessage("final user request"))

	p, fresh, err := planPrompt(msgs, "")
	if err != nil || !fresh {
		t.Fatalf("fresh=%v err=%v", fresh, err)
	}
	bridge := promptBlockText(p, 0)
	if !utf8.ValidString(bridge) {
		t.Fatal("bridged text has invalid UTF-8")
	}
	if len(bridge) > maxBridgeChars {
		t.Fatalf("bridge size = %d, exceeds %d", len(bridge), maxBridgeChars)
	}
	if !strings.Contains(bridge, "earlier messages omitted") {
		t.Fatalf("expected omission marker in large bridge:\n%s", bridge[:300])
	}
	if strings.Contains(bridge, "very old first message") {
		t.Fatal("oldest message should have been dropped before newer ones")
	}
	if !strings.Contains(bridge, "reply-H") {
		t.Fatal("newest prior assistant message was dropped")
	}
	if strings.Contains(bridge, "skip me") {
		t.Fatal("system-reminder moaNote leaked into tail/bridge")
	}
}

func TestSessionSetup_MCPAndSystemPromptAppendWire(t *testing.T) {
	p, wire := startFake(t)
	t.Setenv("FAKE_AGY_MODE", "plain")
	p.SessionSetup = func(id string) SessionConfig {
		return SessionConfig{
			MCPServers: []MCPServer{{
				Type: "http",
				Name: "moa",
				URL:  "http://127.0.0.1:41234/mcp/" + id,
				Headers: []MCPHeader{
					{Name: "Authorization", Value: "Bearer tok-123"},
				},
			}},
			EagerMCPServers: []string{"moa"},
			SystemAppend:    "Owner rules for project X.",
			ConfigDigest:    "digest-v1",
		}
	}

	u1 := core.NewUserMessage("check status")
	ch, err := p.Stream(context.Background(), request("ext1", u1))
	if err != nil {
		t.Fatal(err)
	}
	m1, _ := drain(t, ch)

	w := readWire(wire)
	if !strings.Contains(w, `"--process-per-session"`) {
		t.Fatalf("missing --process-per-session in argv:\n%s", w)
	}
	var newParams json.RawMessage
	for _, line := range strings.Split(w, "\n") {
		var rpc struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal([]byte(line), &rpc) == nil && rpc.Method == "session/new" {
			newParams = rpc.Params
		}
	}
	if len(newParams) == 0 {
		t.Fatalf("missing session/new on wire:\n%s", w)
	}
	var parsed struct {
		MCPServers []MCPServer `json:"mcpServers"`
		Meta       struct {
			Antigravity struct {
				EagerMCPServers []string `json:"eagerMcpServers"`
				SystemPrompt    struct {
					Append string `json:"append"`
				} `json:"systemPrompt"`
			} `json:"antigravity"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(newParams, &parsed); err != nil {
		t.Fatalf("unmarshal session/new params: %v", err)
	}
	if len(parsed.MCPServers) != 1 || parsed.MCPServers[0].Name != "moa" ||
		len(parsed.MCPServers[0].Headers) != 1 || parsed.MCPServers[0].Headers[0].Value != "Bearer tok-123" {
		t.Fatalf("unexpected mcpServers: %#v", parsed.MCPServers)
	}
	if len(parsed.Meta.Antigravity.EagerMCPServers) != 1 || parsed.Meta.Antigravity.EagerMCPServers[0] != "moa" {
		t.Fatalf("unexpected eagerMcpServers: %#v", parsed.Meta.Antigravity.EagerMCPServers)
	}
	if parsed.Meta.Antigravity.SystemPrompt.Append != "Owner rules for project X." {
		t.Fatalf("unexpected systemPrompt.append: %q", parsed.Meta.Antigravity.SystemPrompt.Append)
	}

	// Second turn with updated ConfigDigest restarts ACP and resumes with updated _meta.
	p.SessionSetup = func(id string) SessionConfig {
		return SessionConfig{
			SystemAppend: "Owner rules v2.",
			ConfigDigest: "digest-v2",
		}
	}
	ch, err = p.Stream(context.Background(), request("ext1", u1, *m1, core.NewUserMessage("second")))
	if err != nil {
		t.Fatal(err)
	}
	drain(t, ch)
	w2 := readWire(wire)
	if strings.Count(w2, `"session/resume"`) != 1 {
		t.Fatalf("expected session/resume when ConfigDigest changed:\n%s", w2)
	}
	if !strings.Contains(w2, "Owner rules v2.") {
		t.Fatalf("expected updated systemPrompt.append in session/resume:\n%s", w2)
	}
}

func TestSessionSetup_FallbackWhenAppendUnsupportedOrRejected(t *testing.T) {
	for _, env := range []struct {
		name, key, val string
	}{
		{"no_append_cap", "FAKE_AGY_NO_APPEND", "1"},
		{"reject_meta_32602", "FAKE_AGY_REJECT_META", "1"},
	} {
		t.Run(env.name, func(t *testing.T) {
			p, wire := startFake(t)
			t.Setenv("FAKE_AGY_MODE", "plain")
			t.Setenv(env.key, env.val)
			p.SessionSetup = func(string) SessionConfig {
				return SessionConfig{
					SystemAppend: "Fallback role context.",
					ConfigDigest: "d1",
				}
			}

			u1 := core.NewUserMessage("first prompt")
			ch, err := p.Stream(context.Background(), request("fb-"+env.name, u1))
			if err != nil {
				t.Fatal(err)
			}
			m1, _ := drain(t, ch)

			// Second turn on the same session must NOT repeat fallback prefix.
			ch, err = p.Stream(context.Background(), request("fb-"+env.name, u1, *m1, core.NewUserMessage("second prompt")))
			if err != nil {
				t.Fatal(err)
			}
			drain(t, ch)

			var promptTexts [][]string
			for _, line := range strings.Split(readWire(wire), "\n") {
				var rpc struct {
					Method string `json:"method"`
					Params struct {
						Prompt []struct {
							Text string `json:"text"`
						} `json:"prompt"`
					} `json:"params"`
				}
				if json.Unmarshal([]byte(line), &rpc) == nil && rpc.Method == "session/prompt" {
					var texts []string
					for _, blk := range rpc.Params.Prompt {
						texts = append(texts, blk.Text)
					}
					promptTexts = append(promptTexts, texts)
				}
			}
			if len(promptTexts) != 2 {
				t.Fatalf("prompts = %d, want 2", len(promptTexts))
			}
			firstJoined := strings.Join(promptTexts[0], "\n")
			if !strings.Contains(firstJoined, "<moa_session_context>") || !strings.Contains(firstJoined, "Fallback role context.") {
				t.Fatalf("first prompt missing fallback context: %#v", promptTexts[0])
			}
			secondJoined := strings.Join(promptTexts[1], "\n")
			if strings.Contains(secondJoined, "Fallback role context.") || strings.Contains(secondJoined, "moa_session_context") {
				t.Fatalf("second prompt repeated fallback context: %#v", promptTexts[1])
			}
		})
	}
}

func TestPlanPrompt_ConvertedCompactionSummaryAndNativePlaceholder(t *testing.T) {
	// defaultConvertToLLM converts compaction_summary to Role "user" with this wrapper.
	wrapSummary := func(body string) core.Message {
		return core.Message{
			Role: "user",
			Content: []core.Content{core.TextContent(
				compactionSummaryPrefix + body + compactionSummarySuffix,
			)},
		}
	}

	// 1. Real compaction summary converted to Role "user" bridges instead of ErrHistoryDiverged.
	u1 := core.NewUserMessage("old gemini msg")
	mark := messageKey(u1)
	summary := wrapSummary("Decisions made on Claude before switching back.")
	u2 := core.NewUserMessage("continue from summary")

	p, needFresh, err := planPrompt([]core.Message{summary, u2}, mark)
	if err != nil {
		t.Fatalf("planPrompt returned error for converted compaction summary: %v", err)
	}
	if !needFresh || p == nil || len(p.blocks) < 2 {
		t.Fatalf("expected bridged prompt for converted compaction summary: p=%+v needFresh=%v", p, needFresh)
	}
	bridgeText, _ := p.blocks[0].(map[string]any)["text"].(string)
	if !strings.Contains(bridgeText, "[Summary of earlier conversation]: Decisions made on Claude before switching back.") {
		t.Fatalf("bridge missing rendered compaction summary:\n%s", bridgeText)
	}

	// 2. Native compaction placeholder converted to Role "user" is NOT treated as
	// foreign compaction and is NOT forwarded as a user prompt.
	nativePlaceholder := wrapSummary(nativeCompactionPlaceholder)
	a1 := core.Message{Role: "assistant", Provider: ProviderName, Model: "agy.neon", Content: []core.Content{core.TextContent("done")}}
	p2, needFresh2, err := planPrompt([]core.Message{u1, a1, nativePlaceholder, u2}, mark)
	if err != nil {
		t.Fatalf("planPrompt with native placeholder: %v", err)
	}
	if needFresh2 || p2 == nil || len(p2.blocks) != 1 {
		t.Fatalf("native placeholder should stay incremental without forwarding placeholder: p=%+v needFresh=%v", p2, needFresh2)
	}
	txt, _ := p2.blocks[0].(map[string]any)["text"].(string)
	if strings.Contains(txt, nativeCompactionPlaceholder) || txt != "continue from summary" {
		t.Fatalf("unexpected prompt text after native compaction: %q", txt)
	}
}

func TestPlanPrompt_StartFreshAfterForeignSwitchDoesNotBridge(t *testing.T) {
	u1 := core.NewUserMessage("work on claude")
	a1 := core.Message{Role: "assistant", Provider: "anthropic", Model: "claude-opus-5-5", Content: []core.Content{core.TextContent("opus answer")}}
	u2 := core.NewUserMessage("brand new task after start-fresh")

	// StartFreshContext sets e.ACP = "" and e.Mark = messageKey(u1), so Stream passes freshCut=true.
	p, needFresh, err := planPrompt([]core.Message{u1, a1, u2}, messageKey(u1), true)
	if err != nil {
		t.Fatalf("planPrompt after /start-fresh: %v", err)
	}
	if needFresh || p == nil || len(p.blocks) != 1 {
		t.Fatalf("expected clean incremental prompt after /start-fresh, got p=%+v needFresh=%v", p, needFresh)
	}
	txt, _ := p.blocks[0].(map[string]any)["text"].(string)
	if strings.Contains(txt, "<prior_conversation_context>") || strings.Contains(txt, "opus answer") || txt != "brand new task after start-fresh" {
		t.Fatalf("prompt after /start-fresh leaked prior context: %q", txt)
	}
}

func TestProvider_CloseSessionAndCloseTerminateProcesses(t *testing.T) {
	p, _ := startFake(t)
	t.Setenv("FAKE_AGY_MODE", "plain")
	ch, err := p.Stream(context.Background(), request("close-s1", core.NewUserMessage("hello 1")))
	if err != nil {
		t.Fatal(err)
	}
	drain(t, ch)
	if p.existing("close-s1") == nil {
		t.Fatal("expected active agySession for close-s1")
	}

	p.CloseSession("close-s1")
	if p.existing("close-s1") != nil {
		t.Fatal("expected CloseSession to remove close-s1")
	}

	ch2, err := p.Stream(context.Background(), request("close-s2", core.NewUserMessage("hello 2")))
	if err != nil {
		t.Fatal(err)
	}
	drain(t, ch2)
	if p.existing("close-s2") == nil {
		t.Fatal("expected active agySession for close-s2")
	}

	p.Close()
	if p.existing("close-s2") != nil {
		t.Fatal("expected Close to remove all sessions")
	}
}
