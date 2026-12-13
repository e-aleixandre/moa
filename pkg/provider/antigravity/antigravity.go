// Package antigravity is the ACP profile of Google Antigravity: the user's
// own, unmodified `agy acp`, signed in with their personal plan, behind a moa
// session (see pkg/provider/acp for how any ACP agent runs).
//
// What is Antigravity's own: the agy binary and its flags (one process per
// session so it accepts HTTP MCP servers, and its documented
// --dangerously-skip-permissions when the session approves everything
// itself), its official _meta.antigravity extension (systemPrompt.append and
// eagerMcpServers), its model ids ("agy.<value>") and its plan quota
// (ReadUsage). It identifies honestly (clientInfo "moa") and never touches
// agy's credentials or ~/.gemini.
package antigravity

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"sync"

	"github.com/e-aleixandre/moa/pkg/provider/acp"
)

// ProviderName is the moa provider id of Antigravity models.
const ProviderName = "antigravity"

// Tool names of the mirrored agy tool calls. MirrorTool is a call agy runs on
// its own authority (moa only watches it); ApprovalTool is a call agy asks
// the user about, so moa's permission gate prompts for it.
const (
	MirrorTool   = "antigravity"
	ApprovalTool = "antigravity_approval"
)

// systemNote keeps agy off its built-in tools that overlap with moa's.
const systemNote = "Never use agy's built-in `schedule`, `ask_question` or `swarm` tools: they overlap with moa's `tasks` and `ask_user`."

// Agent is Antigravity's ACP profile.
func Agent() acp.Agent {
	return acp.Agent{
		Name:         ProviderName,
		Label:        "Antigravity",
		ModelLabel:   "Gemini",
		ModelPrefix:  "agy.",
		MirrorTool:   MirrorTool,
		ApprovalTool: ApprovalTool,
		StateName:    "antigravity",
		Command: func(fullAccess, withMCP bool) (string, []string) {
			args := []string{"acp"}
			if withMCP {
				// agy only exposes mcpCapabilities.http when running one
				// worker per session.
				args = append(args, "--process-per-session")
			}
			if fullAccess {
				args = append(args, "--dangerously-skip-permissions")
			}
			return agyBinary(), args
		},
		SessionMeta:     sessionMeta,
		StaleModelError: staleModelError,
		SystemNote:      systemNote,
		CompactCommand:  "/compact",
		QuestionTitle:   "Run ask_question",
		StartHint:       "install Antigravity CLI and run `agy acp --login`",
		SignInHint:      "the Antigravity CLI is not signed in: run `agy acp --login` on the server",
	}
}

// A reopened agy conversation can still name the right model in
// configOptions while the executor holds a retired internal key.
func staleModelError(message string) bool {
	_, key, ok := strings.Cut(message, "unknown model key ")
	return ok && (strings.HasPrefix(key, "MODEL_PLACEHOLDER_") || strings.Contains(key, "model not found"))
}

// sessionMeta passes moa's context through agy's systemPrompt.append when agy
// advertises it, and has agy load moa's MCP servers eagerly.
func sessionMeta(caps acp.Capabilities, setup acp.SessionConfig) (map[string]any, bool) {
	var advertised struct {
		Antigravity struct {
			SystemPrompt struct {
				Append bool `json:"append"`
			} `json:"systemPrompt"`
		} `json:"antigravity"`
	}
	_ = json.Unmarshal(caps.Meta, &advertised)
	meta := map[string]any{}
	if caps.HTTPMCP && len(setup.MCPServers) > 0 {
		names := make([]string, len(setup.MCPServers))
		for i, s := range setup.MCPServers {
			names[i] = s.Name
		}
		meta["eagerMcpServers"] = names
	}
	carried := false
	if setup.SystemPrompt != "" && advertised.Antigravity.SystemPrompt.Append {
		meta["systemPrompt"] = map[string]any{"append": setup.SystemPrompt}
		carried = true
	}
	if len(meta) == 0 {
		return nil, false
	}
	return map[string]any{"antigravity": meta}, carried
}

var (
	defaultOnce sync.Once
	defaultP    *acp.Provider
)

// Default returns the shared Antigravity provider, registered among moa's
// ACP providers.
func Default(version string) *acp.Provider {
	defaultOnce.Do(func() {
		defaultP = acp.New(Agent(), version)
		acp.Register(defaultP)
	})
	return defaultP
}

// LoadCachedModels registers the models agy advertised in an earlier run.
func LoadCachedModels() {
	a := Agent()
	acp.LoadCachedModels(&a)
}

func agyBinary() string {
	if p := os.Getenv("MOA_AGY_BIN"); p != "" {
		return p
	}
	if p, err := exec.LookPath("agy"); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	return home + "/.local/bin/agy"
}
