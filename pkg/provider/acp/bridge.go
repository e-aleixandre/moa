package acp

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/e-aleixandre/moa/pkg/core"
)

const (
	maxBridgeChars           = 120_000
	maxBridgeToolResultChars = 2_500
	maxBridgeToolArgsChars   = 240
	// nativeCompactionSuffix ends the note pkg/agent.compactNative records
	// when the agent compacts its own context ("<label> compacted its own
	// context (/compact)."). It is not a foreign compaction.
	nativeCompactionSuffix = " compacted its own context (/compact)."
	// compactionSummaryPrefix/Suffix match pkg/agent.defaultConvertToLLM's wrapper
	// around compaction_summary messages (which arrive as Role "user" in Stream).
	compactionSummaryPrefix = "The conversation history before this point was compacted into the following summary:\n\n<summary>\n"
	compactionSummarySuffix = "\n</summary>"

	bridgeContextOpen  = "<prior_conversation_context>\nThe following is the earlier history of this conversation from before switching to you. Continue naturally from the user's latest message below.\n\n"
	bridgeContextClose = "</prior_conversation_context>"
)

// planPrompt decides whether to send only incremental user messages after mark
// or bridge prior conversation history into a fresh ACP session.
// freshCut is true when StartFreshContext cleared the ACP session ID while
// keeping mark at the last user message before /start-fresh.
func (a *Agent) planPrompt(msgs []core.Message, mark string, freshCut ...bool) (p *prompt, needFreshACP bool, err error) {
	isFreshCut := len(freshCut) > 0 && freshCut[0]
	if mark != "" {
		markIdx := -1
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role == "user" && !isCompactionSummaryMessage(msgs[i]) && messageKey(msgs[i]) == mark {
				markIdx = i
				break
			}
		}
		if markIdx >= 0 {
			scanFrom := markIdx + 1
			if isFreshCut {
				// Skip any non-user messages belonging to the pre-/start-fresh turn
				// (e.g. an Anthropic reply right after mark) so /start-fresh never
				// bridges history from before the cut.
				for scanFrom < len(msgs) && (msgs[scanFrom].Role != "user" || isCompactionSummaryMessage(msgs[scanFrom])) {
					scanFrom++
				}
			}
			for _, m := range msgs[scanFrom:] {
				if a.isForeignAssistant(m) || isRealCompactionSummary(m) {
					if isFreshCut {
						return buildBridgedPrompt(msgs[scanFrom:])
					}
					return buildBridgedPrompt(msgs)
				}
			}
			next, _ := newPrompt(msgs, mark)
			return next, false, nil
		}
		if !a.hasForeignContext(msgs) {
			return nil, false, ErrHistoryDiverged
		}
		return buildBridgedPrompt(msgs)
	}

	if hasPriorContext(msgs) {
		return buildBridgedPrompt(msgs)
	}
	next, _ := newPrompt(msgs, "")
	return next, false, nil
}

func extractCompactionSummary(m core.Message) (string, bool) {
	if m.Role == "compaction_summary" {
		return strings.TrimSpace(extractPlainText(m)), true
	}
	if m.Role != "user" {
		return "", false
	}
	raw := extractPlainText(m)
	if strings.HasPrefix(raw, compactionSummaryPrefix) && strings.HasSuffix(raw, compactionSummarySuffix) {
		inner := raw[len(compactionSummaryPrefix) : len(raw)-len(compactionSummarySuffix)]
		return strings.TrimSpace(inner), true
	}
	return "", false
}

func isCompactionSummaryMessage(m core.Message) bool {
	_, ok := extractCompactionSummary(m)
	return ok
}

func isRealCompactionSummary(m core.Message) bool {
	text, ok := extractCompactionSummary(m)
	return ok && text != "" && !isNativeCompaction(text)
}

// isNativeCompaction reports whether a compaction summary is the note of an
// agent compacting its own context.
func isNativeCompaction(text string) bool {
	return strings.HasSuffix(text, nativeCompactionSuffix) && !strings.Contains(text, "\n")
}

// isForeignAssistant reports whether m was written by another model than
// this agent's: what that model said is not in the agent's own history.
func (a *Agent) isForeignAssistant(m core.Message) bool {
	if m.Role != "assistant" || m.Provider == a.Name {
		return false
	}
	if m.Provider != "" {
		return true
	}
	if m.RequestedModel != "" && !strings.HasPrefix(m.RequestedModel, a.ModelPrefix) && m.RequestedModel != a.Name {
		return true
	}
	if m.Model != "" && !strings.HasPrefix(m.Model, a.ModelPrefix) && m.Model != a.Name {
		return true
	}
	return false
}

func (a *Agent) hasForeignContext(msgs []core.Message) bool {
	for _, m := range msgs {
		if a.isForeignAssistant(m) || isRealCompactionSummary(m) {
			return true
		}
	}
	return false
}

func hasPriorContext(msgs []core.Message) bool {
	for _, m := range msgs {
		if m.Role == "assistant" || isRealCompactionSummary(m) {
			return true
		}
	}
	return false
}

// buildBridgedPrompt packages history prior to the trailing user turns into a
// <prior_conversation_context> block prepended to the newest user message(s).
// If no new user prompt blocks follow the last non-user message, it returns
// (nil, false, nil) so callers return ErrNothingToSend without resetting ACP.
func buildBridgedPrompt(msgs []core.Message) (*prompt, bool, error) {
	lastNonUser := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role != "user" || isCompactionSummaryMessage(msgs[i]) {
			lastNonUser = i
			break
		}
	}
	if lastNonUser < 0 {
		next, _ := newPrompt(msgs, "")
		return next, false, nil
	}

	prior := msgs[:lastNonUser+1]
	tail := msgs[lastNonUser+1:]

	var tailBlocks []any
	lastMark := ""
	for _, m := range tail {
		if b := promptBlocks(m); len(b) > 0 {
			tailBlocks = append(tailBlocks, b...)
			lastMark = messageKey(m)
		}
	}
	if len(tailBlocks) == 0 {
		return nil, false, nil
	}

	transcript := renderBridgedTranscript(prior)
	if transcript == "" {
		return &prompt{blocks: tailBlocks, mark: lastMark}, true, nil
	}

	bridgeBlock := map[string]any{
		"type": "text",
		"text": bridgeContextOpen + transcript + bridgeContextClose,
	}
	combined := make([]any, 0, 1+len(tailBlocks))
	combined = append(combined, bridgeBlock)
	combined = append(combined, tailBlocks...)
	return &prompt{blocks: combined, mark: lastMark}, true, nil
}

func renderBridgedTranscript(prior []core.Message) string {
	const omissionReserve = 80
	contentLimit := maxBridgeChars - len(bridgeContextOpen) - len(bridgeContextClose) - omissionReserve
	if contentLimit < 1024 {
		contentLimit = maxBridgeChars
	}

	toolBudget := maxBridgeChars / 2
	// Walk newest-first so recent turns and tool outputs keep the budget.
	keptRev := make([]string, 0, len(prior))
	total := 0
	omitted := 0
	overflowed := false

	for i := len(prior) - 1; i >= 0; i-- {
		s := renderBridgeMessage(prior[i], &toolBudget)
		if s == "" {
			continue
		}
		if overflowed {
			omitted++
			continue
		}
		if total+len(s) > contentLimit {
			if total == 0 {
				keptRev = append(keptRev, bridgeElideMiddleUTF8(s, contentLimit))
				overflowed = true
				continue
			}
			omitted++
			overflowed = true
			continue
		}
		keptRev = append(keptRev, s)
		total += len(s)
	}

	if len(keptRev) == 0 {
		return ""
	}

	var b strings.Builder
	if omitted > 0 {
		fmt.Fprintf(&b, "[...%d earlier messages omitted due to context budget...]\n", omitted)
	}
	for i := len(keptRev) - 1; i >= 0; i-- {
		b.WriteString(keptRev[i])
	}
	res := b.String()
	if !strings.HasSuffix(res, "\n") {
		res += "\n"
	}
	return res
}

func renderBridgeMessage(m core.Message, toolBudget *int) string {
	if text, ok := extractCompactionSummary(m); ok {
		if text == "" || isNativeCompaction(text) {
			return ""
		}
		return "[Summary of earlier conversation]: " + text + "\n"
	}
	switch m.Role {
	case "user":
		var parts []string
		images := 0
		for _, c := range m.Content {
			switch c.Type {
			case "text":
				if c.Text != "" && !moaNote(c.Text) {
					parts = append(parts, c.Text)
				}
			case "image":
				images++
			}
		}
		if len(parts) == 0 && images == 0 {
			return ""
		}
		var b strings.Builder
		b.WriteString("[User]: ")
		if len(parts) > 0 {
			b.WriteString(strings.Join(parts, "\n"))
		}
		for i := 0; i < images; i++ {
			if len(parts) > 0 || i > 0 {
				b.WriteByte(' ')
			}
			b.WriteString("[image attached]")
		}
		b.WriteByte('\n')
		return b.String()

	case "assistant":
		text := strings.TrimSpace(extractPlainText(m))
		var toolLines []string
		for _, c := range m.Content {
			if c.Type == "tool_call" {
				toolLines = append(toolLines, formatBridgeToolCall(c))
			}
		}
		if text == "" && len(toolLines) == 0 {
			return ""
		}
		var b strings.Builder
		b.WriteString("[Assistant]:")
		if text != "" {
			b.WriteByte(' ')
			b.WriteString(text)
		}
		b.WriteByte('\n')
		for _, line := range toolLines {
			b.WriteString("  ")
			b.WriteString(line)
			b.WriteByte('\n')
		}
		return b.String()

	case "tool_result":
		body := strings.TrimSpace(extractPlainText(m))
		name := m.ToolName
		if name == "" {
			name = "tool"
		}
		tag := "Tool result"
		if m.IsError {
			tag = "Tool error"
		}
		allow := maxBridgeToolResultChars
		if toolBudget != nil {
			if *toolBudget <= 0 {
				allow = 0
			} else if *toolBudget < allow {
				allow = *toolBudget
			}
		}
		var rendered string
		switch {
		case body == "":
			if m.IsError {
				rendered = "failed"
			} else {
				rendered = "ok"
			}
		case allow == 0:
			rendered = "[omitted due to tool output budget]"
		default:
			rendered = bridgeElideMiddleUTF8(body, allow)
			if toolBudget != nil {
				*toolBudget -= len(rendered)
				if *toolBudget < 0 {
					*toolBudget = 0
				}
			}
		}
		return fmt.Sprintf("[%s (%s): %s]\n", tag, name, rendered)
	}
	return ""
}

func formatBridgeToolCall(c core.Content) string {
	if core.IsAgentMirrorTool(c.ToolName) {
		title, _ := c.Arguments["title"].(string)
		title = strings.TrimSpace(title)
		var args string
		if in, ok := c.Arguments["input"]; ok && in != nil {
			if b, err := json.Marshal(in); err == nil {
				s := string(b)
				if s != "" && s != "null" && s != "{}" {
					args = bridgeTruncateUTF8(s, maxBridgeToolArgsChars)
				}
			}
		}
		name := title
		if name == "" {
			name = c.ToolName
		}
		if args != "" {
			return fmt.Sprintf("[Tool: %s %s]", name, args)
		}
		return fmt.Sprintf("[Tool: %s]", name)
	}

	var args string
	if len(c.Arguments) > 0 {
		if b, err := json.Marshal(c.Arguments); err == nil {
			s := string(b)
			if s != "" && s != "null" && s != "{}" {
				args = bridgeTruncateUTF8(s, maxBridgeToolArgsChars)
			}
		}
	}
	if args != "" {
		return fmt.Sprintf("[Tool: %s %s]", c.ToolName, args)
	}
	return fmt.Sprintf("[Tool: %s]", c.ToolName)
}

func extractPlainText(m core.Message) string {
	var parts []string
	for _, c := range m.Content {
		if c.Type == "text" && c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func bridgeTruncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const ellipsis = "..."
	if maxBytes <= len(ellipsis) {
		return s[:bridgeRuneSafeEnd(s, maxBytes)]
	}
	return s[:bridgeRuneSafeEnd(s, maxBytes-len(ellipsis))] + ellipsis
}

func bridgeElideMiddleUTF8(text string, budget int) string {
	if budget <= 0 || len(text) <= budget {
		return text
	}
	const markerReserve = 32
	usable := budget - markerReserve
	if usable < 2 {
		return text[:bridgeRuneSafeEnd(text, budget)]
	}
	tail := usable * 2 / 5
	head := usable - tail
	omitted := len(text) - head - tail
	if head <= 0 || tail <= 0 || omitted <= 0 {
		return text[:bridgeRuneSafeEnd(text, budget)]
	}
	headEnd := bridgeRuneSafeEnd(text, head)
	tailStart := bridgeRuneSafeStart(text, len(text)-tail)
	return text[:headEnd] +
		fmt.Sprintf("\n… [%d chars elided] …\n", omitted) +
		text[tailStart:]
}

func bridgeRuneSafeEnd(s string, i int) int {
	if i >= len(s) {
		return len(s)
	}
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

func prependFallbackSystemPrefix(p *prompt, sys string) *prompt {
	if p == nil || strings.TrimSpace(sys) == "" {
		return p
	}
	// For the agent, not the user (ACP content annotations): moa's context
	// for the session when the agent has no extension that takes it.
	block := map[string]any{
		"type":        "text",
		"text":        "<moa_session_context>\n" + sys + "\n</moa_session_context>",
		"annotations": map[string]any{"audience": []string{"assistant"}},
	}
	blocks := make([]any, 0, 1+len(p.blocks))
	blocks = append(blocks, block)
	blocks = append(blocks, p.blocks...)
	return &prompt{blocks: blocks, mark: p.mark}
}

func bridgeRuneSafeStart(s string, i int) int {
	if i <= 0 {
		return 0
	}
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return i
}
