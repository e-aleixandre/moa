package acp

import (
	"encoding/json"
	"github.com/e-aleixandre/moa/pkg/core"
	"os"
)

// Most tests drive an agent profiled like Antigravity (pkg/provider/antigravity
// cannot be imported here): agy's flags, its _meta extension for the system
// prompt and eager MCP servers, and its model ids. The fake agent (fakeacp)
// speaks for it.
const (
	ProviderName = "antigravity"
	MirrorTool   = "antigravity"
	ApprovalTool = "antigravity_approval"
	modelPrefix  = "agy."
)

var testAgent = Agent{
	Name:         ProviderName,
	Label:        "Antigravity",
	ModelLabel:   "Gemini",
	ModelPrefix:  modelPrefix,
	MirrorTool:   MirrorTool,
	ApprovalTool: ApprovalTool,
	StateName:    "antigravity",
	Command: func(fullAccess, withMCP bool) (string, []string) {
		args := []string{"acp"}
		if withMCP {
			args = append(args, "--process-per-session")
		}
		if fullAccess {
			args = append(args, "--dangerously-skip-permissions")
		}
		return os.Getenv("MOA_AGY_BIN"), args
	},
	SessionMeta: func(caps Capabilities, setup SessionConfig) (map[string]any, bool) {
		var adv struct {
			Antigravity struct {
				SystemPrompt struct {
					Append bool `json:"append"`
				} `json:"systemPrompt"`
			} `json:"antigravity"`
		}
		_ = json.Unmarshal(caps.Meta, &adv)
		meta := map[string]any{}
		if caps.HTTPMCP && len(setup.MCPServers) > 0 {
			var names []string
			for _, s := range setup.MCPServers {
				names = append(names, s.Name)
			}
			meta["eagerMcpServers"] = names
		}
		carried := setup.SystemPrompt != "" && adv.Antigravity.SystemPrompt.Append
		if carried {
			meta["systemPrompt"] = map[string]any{"append": setup.SystemPrompt}
		}
		if len(meta) == 0 {
			return nil, false
		}
		return map[string]any{"antigravity": meta}, carried
	},
	CompactCommand: "/compact",
	QuestionTitle:  "Run ask_question",
}

func newTestProvider() *Provider { return New(testAgent, "test") }

func planPrompt(msgs []core.Message, mark string, freshCut ...bool) (*prompt, bool, error) {
	return testAgent.planPrompt(msgs, mark, freshCut...)
}

func modelsPath() string                    { return testAgent.statePath("models") }
func loadModelsCache() cachedModels         { return testAgent.loadModelsCache() }
func loadEntry(sessionID string) entry      { return testAgent.loadEntry(sessionID) }
func saveMark(sessionID, mark string)       { testAgent.saveMark(sessionID, mark) }
func saveACP(sessionID, acpID string)       { testAgent.saveACP(sessionID, acpID) }
func updateEntry(id string, f func(*entry)) { testAgent.updateEntry(id, f) }
func saveMarkForSession(sessionID, acpID, mark string, done <-chan struct{}) {
	testAgent.saveMarkForSession(sessionID, acpID, mark, done)
}

// nativeCompactionPlaceholder is the note pkg/agent records when Antigravity
// compacts its own context.
const nativeCompactionPlaceholder = "Gemini" + nativeCompactionSuffix
