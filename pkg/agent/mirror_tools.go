package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/e-aleixandre/moa/pkg/core"
)

const (
	maxMirrorArgsBytes   = 240
	maxMirrorResultBytes = 8192
)

func isMirrorToolName(name string) bool { return core.IsAgentMirrorTool(name) }

// handlesMirrorTools reports whether p is an ACP agent provider, which reads
// its own history (mirror tool calls included) itself.
func handlesMirrorTools(p core.Provider) bool {
	for _, name := range []string{"antigravity", core.ACPMirrorTool} {
		if _, ok := core.ProviderTool(p, name); ok {
			return true
		}
	}
	return false
}

// mirrorAgentLabel names the agent of a mirror call: the agent the call
// recorded, else the one its tool name implies.
func mirrorAgentLabel(toolName string, args map[string]any) string {
	if label, _ := args["agent"].(string); strings.TrimSpace(label) != "" {
		return strings.TrimSpace(label)
	}
	if strings.HasPrefix(toolName, "antigravity") {
		return "Antigravity"
	}
	return "The agent"
}

// withoutForeignMirrorTools rewrites an ACP agent's mirror tool calls and
// results into plain assistant text when sending conversation history to a
// provider that is not an agent. Those providers do not declare mirror
// tools and reject unrecognised tool calls or orphaned tool results. Copy-on-
// write: neither msgs nor its elements' Content slices are mutated, and when
// msgs has no mirror tools it is returned unchanged with zero allocations.
func withoutForeignMirrorTools(msgs []core.Message) []core.Message {
	if !hasMirrorTools(msgs) {
		return msgs
	}

	out := make([]core.Message, 0, len(msgs))
	callTitles := make(map[string]string)
	mergedFromMirror := false

	for i := range msgs {
		m := msgs[i]
		switch m.Role {
		case "assistant":
			cleaned, hadMirror := rewriteMirrorAssistantCalls(m.Content, callTitles)
			if mergedFromMirror && len(out) > 0 && out[len(out)-1].Role == "assistant" {
				dst := &out[len(out)-1]
				mergeAssistantContent(dst, cleaned)
				if m.StopReason != "" {
					dst.StopReason = m.StopReason
				}
			} else {
				cp := m
				cp.Content = cleaned
				out = append(out, cp)
			}
			mergedFromMirror = hadMirror

		case "tool_result":
			title, knownCall := callTitles[m.ToolCallID]
			if !isMirrorToolName(m.ToolName) && !knownCall {
				out = append(out, m)
				mergedFromMirror = false
				continue
			}
			note := formatMirrorToolResult(m, title)
			if len(out) > 0 && out[len(out)-1].Role == "assistant" {
				dst := &out[len(out)-1]
				dst.Content = cloneContent(dst.Content)
				appendMirrorTextBlock(&dst.Content, "\n", note)
			} else {
				out = append(out, core.Message{
					Role:    "assistant",
					Content: []core.Content{core.TextContent(note)},
				})
			}
			mergedFromMirror = true

		default:
			out = append(out, m)
			mergedFromMirror = false
		}
	}

	return out
}

func hasMirrorTools(msgs []core.Message) bool {
	for i := range msgs {
		switch msgs[i].Role {
		case "assistant":
			for _, c := range msgs[i].Content {
				if c.Type == "tool_call" && isMirrorToolName(c.ToolName) {
					return true
				}
			}
		case "tool_result":
			if isMirrorToolName(msgs[i].ToolName) {
				return true
			}
		}
	}
	return false
}

func rewriteMirrorAssistantCalls(content []core.Content, callTitles map[string]string) ([]core.Content, bool) {
	hadMirror := false
	for _, c := range content {
		if c.Type == "tool_call" && isMirrorToolName(c.ToolName) {
			hadMirror = true
			break
		}
	}
	if !hadMirror {
		return cloneContent(content), false
	}

	cleaned := make([]core.Content, 0, len(content))
	for _, c := range content {
		if c.Type == "tool_call" && isMirrorToolName(c.ToolName) {
			title, _ := c.Arguments["title"].(string)
			title = strings.TrimSpace(title)
			if c.ToolCallID != "" {
				if title != "" {
					callTitles[c.ToolCallID] = title
				} else {
					callTitles[c.ToolCallID] = c.ToolName
				}
			}
			appendMirrorTextBlock(&cleaned, "\n", formatMirrorToolCall(c))
			continue
		}
		if c.Type == "text" {
			appendMirrorTextBlock(&cleaned, "\n\n", c.Text)
			continue
		}
		cleaned = append(cleaned, c)
	}
	if len(cleaned) == 0 {
		cleaned = append(cleaned, core.TextContent("[Agent turn]"))
	}
	return cleaned, true
}

func cloneContent(src []core.Content) []core.Content {
	if len(src) == 0 {
		return nil
	}
	cp := make([]core.Content, len(src))
	copy(cp, src)
	return cp
}

func mergeAssistantContent(dst *core.Message, blocks []core.Content) {
	dst.Content = cloneContent(dst.Content)
	for _, b := range blocks {
		if b.Type == "text" {
			appendMirrorTextBlock(&dst.Content, "\n\n", b.Text)
			continue
		}
		dst.Content = append(dst.Content, b)
	}
}

func appendMirrorTextBlock(dst *[]core.Content, sep, text string) {
	if text == "" {
		return
	}
	if n := len(*dst); n > 0 && (*dst)[n-1].Type == "text" {
		if (*dst)[n-1].Text != "" {
			(*dst)[n-1].Text += sep + text
		} else {
			(*dst)[n-1].Text = text
		}
		return
	}
	*dst = append(*dst, core.TextContent(text))
}

func formatMirrorToolCall(c core.Content) string {
	agent := mirrorAgentLabel(c.ToolName, c.Arguments)
	prefix := agent + " ran"
	if core.IsAgentApprovalTool(c.ToolName) {
		prefix = agent + " requested approval"
	}
	title, _ := c.Arguments["title"].(string)
	title = strings.TrimSpace(title)

	var inputSummary string
	if in, ok := c.Arguments["input"]; ok && in != nil {
		if b, err := json.Marshal(in); err == nil {
			s := string(b)
			if s != "" && s != "null" && s != "{}" {
				inputSummary = truncateUTF8(s, maxMirrorArgsBytes)
			}
		}
	}

	switch {
	case title != "" && inputSummary != "":
		return fmt.Sprintf("[%s: %s (%s)]", prefix, title, inputSummary)
	case title != "":
		return fmt.Sprintf("[%s: %s]", prefix, title)
	case inputSummary != "":
		return fmt.Sprintf("[%s (%s)]", prefix, inputSummary)
	default:
		return fmt.Sprintf("[%s]", prefix)
	}
}

func formatMirrorToolResult(m core.Message, title string) string {
	label := strings.TrimSpace(title)
	if label == "" {
		label = m.ToolName
	}
	if label == "" {
		label = "tool"
	}
	agent := mirrorAgentLabel(m.ToolName, nil)
	tag := agent + " result"
	if m.IsError {
		tag = agent + " error"
	}

	var parts []string
	for _, c := range m.Content {
		if c.Type == "text" && c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	body := elideMiddleUTF8(strings.Join(parts, "\n"), maxMirrorResultBytes)
	if body == "" {
		if m.IsError {
			return fmt.Sprintf("[%s (%s): failed]", tag, label)
		}
		return fmt.Sprintf("[%s (%s): ok]", tag, label)
	}
	return fmt.Sprintf("[%s (%s): %s]", tag, label, body)
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const ellipsis = "..."
	if maxBytes <= len(ellipsis) {
		return s[:runeSafeEndIdx(s, maxBytes)]
	}
	return s[:runeSafeEndIdx(s, maxBytes-len(ellipsis))] + ellipsis
}

func elideMiddleUTF8(text string, budget int) string {
	if budget <= 0 || len(text) <= budget {
		return text
	}
	const markerReserve = 32
	usable := budget - markerReserve
	if usable < 2 {
		return text[:runeSafeEndIdx(text, budget)]
	}
	tail := usable * 2 / 5
	head := usable - tail
	omitted := len(text) - head - tail
	if head <= 0 || tail <= 0 || omitted <= 0 {
		return text[:runeSafeEndIdx(text, budget)]
	}
	headEnd := runeSafeEndIdx(text, head)
	tailStart := runeSafeStartIdx(text, len(text)-tail)
	return text[:headEnd] +
		fmt.Sprintf("\n… [%d chars elided] …\n", omitted) +
		text[tailStart:]
}

func runeSafeEndIdx(s string, i int) int {
	if i >= len(s) {
		return len(s)
	}
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

func runeSafeStartIdx(s string, i int) int {
	if i <= 0 {
		return 0
	}
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return i
}
