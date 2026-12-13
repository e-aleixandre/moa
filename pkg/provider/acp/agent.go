// Package acp runs a coding agent that speaks the Agent Client Protocol (ACP
// v1, JSON-RPC over stdio) behind a moa session: one agent process per
// session, which the provider starts, resumes after a restart and closes.
//
// The agent stays the coding agent: its own system prompt, tools and history
// stay inside it. moa sends it the new user messages of the session and
// mirrors what it does back into moa's transcript: text, thinking, and each
// tool call as a card the provider itself resolves (ProviderTool). The calls
// the agent asks permission for go through moa's permission gate as an
// approval card, so moa's permission mode applies to them.
//
// The agent may also get moa's session-scoped tools as an HTTP MCP server and
// moa's context for the session (Provider.SessionSetup): through the agent's
// own extension when its profile has one (Agent.SessionMeta), else as the
// first prompt's assistant-audience block.
//
// An Agent is the profile of one agent: how to start it and what it adds to
// the protocol. Antigravity is one (pkg/provider/antigravity); the agents in
// the "acp_agents" config are others, with no code of their own.
package acp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/e-aleixandre/moa/pkg/core"
)

// Agent is the profile of one ACP agent.
type Agent struct {
	// Name is the moa provider id of the agent's models; the model whose id
	// is Name is the agent's default model.
	Name string
	// Label names the agent in cards and messages ("Antigravity").
	Label string
	// ModelLabel names its models in messages about the conversation
	// ("Gemini"); Label when empty.
	ModelLabel string
	// ModelPrefix namespaces the agent's model values among moa's model ids.
	ModelPrefix string
	// MirrorTool and ApprovalTool name its mirrored calls: one it runs on its
	// own authority (moa only watches it) and one it asks the user about.
	MirrorTool, ApprovalTool string
	// Command returns the executable and arguments of a new process.
	// fullAccess: the session approves every call itself (permission mode
	// yolo); withMCP: the session attaches MCP servers.
	Command func(fullAccess, withMCP bool) (string, []string)
	// Env is added to moa's environment ("KEY=value").
	Env []string
	// SessionMeta returns the _meta sent with session/new, resume and load,
	// and whether it carries setup's system prompt. Without one, the system
	// prompt goes as the first prompt's assistant-audience block.
	SessionMeta func(caps Capabilities, setup SessionConfig) (meta map[string]any, carriesSystem bool)
	// SystemNote is added to the system prompt of every session.
	SystemNote string
	// DefaultModel is the model value a session on the default model asks
	// for; empty keeps the agent's own default.
	DefaultModel string
	// StaleModelError identifies a prompt rejected before execution because
	// the agent must resolve its model again. Nil disables prompt replay.
	StaleModelError func(string) bool
	// CompactCommand is the prompt that has the agent compact its context.
	// Empty: "/compact" when the agent advertises a "compact" command.
	CompactCommand string
	// QuestionTitle is the title of a call that asks the user a question and
	// stays open when the turn ends; moa tells the user to answer in a message.
	QuestionTitle string
	// StartHint follows the error when the process can't start; SignInHint
	// replaces the error when the agent reports it is not signed in.
	StartHint, SignInHint string
	// StateName names the files moa keeps for the agent in its config
	// directory; Name when empty.
	StateName string
}

// Capabilities is what the agent advertised in initialize.
type Capabilities struct {
	HTTPMCP     bool
	LoadSession bool
	Resume      bool
	// Meta is agentCapabilities._meta, for the agent's own extensions.
	Meta json.RawMessage
}

// MCPHeader is one HTTP header attached to an ACP HTTP MCP server entry.
type MCPHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// MCPServer describes an HTTP MCP server passed via ACP session/new, load and
// resume.
type MCPServer struct {
	Type    string      `json:"type"`
	Name    string      `json:"name"`
	URL     string      `json:"url"`
	Headers []MCPHeader `json:"headers"`
}

// SessionConfig is what moa adds to one session's agent: MCP servers with
// its domain tools and its context (system prompt). ConfigDigest identifies
// it, so an idle agent process restarts cleanly when it changes.
type SessionConfig struct {
	MCPServers   []MCPServer
	SystemPrompt string
	ConfigDigest string
}

func (a *Agent) modelLabel() string {
	if a.ModelLabel != "" {
		return a.ModelLabel
	}
	return a.Label
}

func (a *Agent) statePath(kind string) string {
	name := a.StateName
	if name == "" {
		name = "acp-" + a.Name
	}
	return filepath.Join(core.ConfigDir(), name+"-"+kind+".json")
}

// modelValue is the agent's model value for a moa model id.
func (a *Agent) modelValue(id string) string {
	if strings.EqualFold(id, a.Name) {
		return a.DefaultModel
	}
	return strings.TrimPrefix(id, a.ModelPrefix)
}

// FromConfig is the profile of an agent configured in "acp_agents".
func FromConfig(id string, c core.ACPAgentConfig) Agent {
	label := strings.TrimSpace(c.Label)
	if label == "" {
		label = id
	}
	var env []string
	for k, v := range c.Env {
		env = append(env, k+"="+v)
	}
	sort.Strings(env)
	command, args := c.Command, slices.Clone(c.Args)
	return Agent{
		Name:         id,
		Label:        label,
		ModelPrefix:  id + "/",
		MirrorTool:   core.ACPMirrorTool,
		ApprovalTool: core.ACPApprovalTool,
		Command:      func(bool, bool) (string, []string) { return command, args },
		Env:          env,
		DefaultModel: c.DefaultModel,
		StartHint:    "check \"command\" in acp_agents." + id,
	}
}

// The providers of every agent, by name.
var registry = struct {
	sync.Mutex
	byName map[string]*Provider
}{byName: map[string]*Provider{}}

// Register makes p the provider of its agent: moa builds sessions on its
// models with it, and Close/CloseSession reach it. It declares the agent to
// moa's model registry and registers the models cached in an earlier run.
func Register(p *Provider) {
	registry.Lock()
	registry.byName[p.agent.Name] = p
	registry.Unlock()
	core.RegisterAgentProvider(core.AgentProvider{Name: p.agent.Name, Label: p.agent.modelLabel(), ModelPrefix: p.agent.ModelPrefix})
	p.agent.loadCachedModels()
}

// Unregister forgets the provider of the agent named name, closing its
// processes.
func Unregister(name string) {
	registry.Lock()
	p := registry.byName[name]
	delete(registry.byName, name)
	registry.Unlock()
	if p != nil {
		p.Close()
	}
	core.UnregisterAgentProvider(name)
}

// Lookup returns the provider of the agent named name.
func Lookup(name string) (*Provider, bool) {
	registry.Lock()
	defer registry.Unlock()
	p, ok := registry.byName[name]
	return p, ok
}

// Providers lists every registered provider, by name.
func Providers() []*Provider {
	registry.Lock()
	defer registry.Unlock()
	out := make([]*Provider, 0, len(registry.byName))
	for _, p := range registry.byName {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].agent.Name < out[j].agent.Name })
	return out
}

// CloseSession ends the agent process of a moa session, whichever agent
// runs it, except the one named keep.
func CloseSession(sessionID, keep string) {
	for _, p := range Providers() {
		if p.agent.Name != keep {
			p.CloseSession(sessionID)
		}
	}
}

// CloseAll ends every agent process.
func CloseAll() {
	for _, p := range Providers() {
		p.Close()
	}
}

// RegisterConfigured registers a provider for each agent in agents (already
// validated), replacing the ones an earlier call registered.
func RegisterConfigured(agents map[string]core.ACPAgentConfig, version string) {
	for _, p := range Providers() {
		if p.configured {
			if _, keep := agents[p.agent.Name]; !keep {
				Unregister(p.agent.Name)
			}
		}
	}
	for id, c := range agents {
		if old, ok := Lookup(id); ok {
			old.Close()
		}
		p := New(FromConfig(id, c), version)
		p.configured = true
		Register(p)
	}
}

// Discover learns the models of every configured agent whose catalog moa
// has not cached yet, each in a short-lived process of its own.
func Discover(ctx context.Context) {
	for _, p := range Providers() {
		if !p.configured {
			continue
		}
		if _, err := os.Stat(p.agent.statePath("models")); err == nil {
			continue
		}
		if err := p.discover(ctx); err != nil {
			logDiscover(p.agent.Name, err)
		}
	}
}

func sessionIDFromKey(key string) string {
	id, ok := strings.CutPrefix(key, "moa:session:")
	if !ok || strings.Contains(id, ":") {
		return "" // a subagent's key extends its parent's
	}
	return id
}

// promptBlocks converts a user message into ACP content blocks. Only what
// someone wrote reaches the agent: moa's own user-role notes (the For you
// snapshot, the stream-repair and doom-loop hints, which the loop does not
// send for this provider anyway) are left out.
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
