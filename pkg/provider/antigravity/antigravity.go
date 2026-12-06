// Package antigravity runs a Google Antigravity session (the user's own,
// unmodified `agy acp`, signed in with their personal plan) behind a moa
// session.
//
// Antigravity remains the coding agent: its system prompt, tools and history
// stay inside agy, which also loads the project's AGENTS.md by itself. This
// provider never forwards moa's system prompt or coding tool definitions; it
// sends agy the new user messages of the session and mirrors what agy does back
// into moa's transcript: text, thinking, and each agy tool call as a card the
// provider itself resolves (ProviderTool). Permission requests from agy go
// through moa's permission gate as an approval card.
//
// When configured via Provider.SessionSetup, moa attaches a loopback HTTP MCP
// server (--process-per-session + ACP mcpServers) exposing moa's domain tools
// (book, sessions, tasks, etc.) and additive owner/book context via ACP's
// official _meta.antigravity.systemPrompt.append extension. It identifies
// honestly (clientInfo "moa") and never touches agy's credentials or ~/.gemini.
package antigravity

import (
	"encoding/json"
	"strings"

	"github.com/e-aleixandre/moa/pkg/core"
)

// ProviderName is the moa provider id of Antigravity models.
const ProviderName = "antigravity"

// MCPHeader is one HTTP header attached to an ACP HTTP MCP server entry.
type MCPHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// MCPServer describes an HTTP MCP server passed via ACP session/new and
// session/resume.
type MCPServer struct {
	Type    string      `json:"type"`
	Name    string      `json:"name"`
	URL     string      `json:"url"`
	Headers []MCPHeader `json:"headers"`
}

// SessionConfig configures optional official ACP extensions for one moa
// session: loopback domain MCP servers and additive systemPrompt.append text.
// ConfigDigest identifies this configuration so an idle agy process restarts
// cleanly when it changes.
type SessionConfig struct {
	MCPServers      []MCPServer
	EagerMCPServers []string
	SystemAppend    string
	ConfigDigest    string
}

// Tool names of the mirrored agy tool calls. MirrorTool is a call agy runs on
// its own authority (moa only watches it); ApprovalTool is a call agy asks
// the user about, so moa's permission gate prompts for it.
const (
	MirrorTool   = "antigravity"
	ApprovalTool = "antigravity_approval"
)

// modelPrefix namespaces agy's model values among moa's model ids: agy also
// offers models (Claude) whose ids moa already knows from other providers.
const modelPrefix = "agy."

func sessionIDFromKey(key string) string {
	id, ok := strings.CutPrefix(key, "moa:session:")
	if !ok || strings.Contains(id, ":") {
		return "" // a subagent's key extends its parent's
	}
	return id
}

// promptBlocks converts a user message into ACP content blocks. Only what
// someone wrote reaches agy: moa's own user-role notes (the For you snapshot,
// the stream-repair and doom-loop hints, which the loop does not send for
// this provider anyway) are left out.
func promptBlocks(m core.Message) []any {
	if m.Role != "user" || isCompactionSummaryMessage(m) {
		return nil
	}
	var out []any
	for _, c := range m.Content {
		switch c.Type {
		case "text":
			if c.Text != "" && !moaNote(c.Text) {
				out = append(out, map[string]any{"type": "text", "text": c.Text})
			}
		case "image":
			out = append(out, map[string]any{"type": "image", "mimeType": c.MimeType, "data": c.Data})
		}
	}
	return out
}

func moaNote(text string) bool {
	for _, prefix := range []string{"<foryou_snapshot>", "<system-reminder>", "[internal]"} {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

func rawString(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	return string(v)
}
