package core

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// An agent provider's backend is itself a coding agent that runs its own
// loop and tools, driven over the Agent Client Protocol (ACP): Antigravity
// and the agents configured in "acp_agents". moa mirrors what the agent does
// instead of running a loop of its own, so these providers do not run as
// subagents, do not rewind, and switch to or from other models only when idle.
type AgentProvider struct {
	// Name is the provider id of the agent's models.
	Name string
	// Label names the agent's models in user-facing messages.
	Label string
	// ModelPrefix namespaces the agent's own model values among moa's model
	// ids: "<prefix><value>".
	ModelPrefix string
}

// Mirror tools are the calls an agent provider reports: one the agent runs on
// its own authority (moa only watches it) and one it asks the user about.
// Antigravity's names predate the generic ones and stay for its history.
const (
	ACPMirrorTool   = "acp"
	ACPApprovalTool = "acp_approval"
)

var agentMirrorTools = map[string]bool{
	"antigravity":          true,
	"antigravity_approval": true,
	ACPMirrorTool:          true,
	ACPApprovalTool:        true,
}

// IsAgentMirrorTool reports whether name is a mirror tool of an agent
// provider (either kind).
func IsAgentMirrorTool(name string) bool { return agentMirrorTools[name] }

// IsAgentApprovalTool reports whether name is the mirror of a call an agent
// provider asked the user about.
func IsAgentApprovalTool(name string) bool {
	return name == "antigravity_approval" || name == ACPApprovalTool
}

var agentProviders = struct {
	sync.RWMutex
	byName map[string]AgentProvider
}{byName: map[string]AgentProvider{
	"antigravity": {Name: "antigravity", Label: "Gemini", ModelPrefix: "agy."},
}}

// RegisterAgentProvider declares an agent provider, replacing any earlier
// declaration of the same name.
func RegisterAgentProvider(p AgentProvider) {
	agentProviders.Lock()
	defer agentProviders.Unlock()
	agentProviders.byName[strings.ToLower(p.Name)] = p
}

// UnregisterAgentProvider removes a configured agent provider and the models
// it advertised. Antigravity is built in and stays.
func UnregisterAgentProvider(name string) {
	name = strings.ToLower(name)
	if name == "antigravity" {
		return
	}
	agentProviders.Lock()
	delete(agentProviders.byName, name)
	agentProviders.Unlock()
	RegisterProviderModels(name, nil, nil)
}

// LookupAgentProvider returns the agent provider named name.
func LookupAgentProvider(name string) (AgentProvider, bool) {
	agentProviders.RLock()
	defer agentProviders.RUnlock()
	p, ok := agentProviders.byName[strings.ToLower(name)]
	return p, ok
}

// IsAgentProvider reports whether provider's backend is an agent of its own.
func IsAgentProvider(provider string) bool {
	_, ok := LookupAgentProvider(provider)
	return ok
}

// AgentProviderLabel is how user-facing messages name an agent provider's
// models; provider itself when it is not one.
func AgentProviderLabel(provider string) string {
	if p, ok := LookupAgentProvider(provider); ok && p.Label != "" {
		return p.Label
	}
	return provider
}

// agentModel resolves "<agent>/<value>" to the agent's model: the one it
// advertised when its catalog is known, else a model with the canonical id,
// so an explicit model works before the agent was first asked. value may
// also be a model's full id, as moa saves models ("<provider>/<id>").
func agentModel(provider, value string) (Model, bool) {
	p, ok := LookupAgentProvider(provider)
	if !ok || value == "" {
		return Model{}, false
	}
	for _, id := range []string{p.ModelPrefix + value, value} {
		if m, ok := providerModel(strings.ToLower(id)); ok && m.Provider == p.Name {
			return m, true
		}
	}
	if strings.EqualFold(value, p.Name) {
		if m, ok := knownModels[strings.ToLower(value)]; ok {
			return m, true
		}
		return Model{ID: p.Name, Provider: p.Name, Name: value, Pricing: &Pricing{}}, true
	}
	id := p.ModelPrefix + value
	// A prefix that cannot begin a "/"-separated value ("agy.") marks a
	// full id already; "<agent>/" may begin a value, so it is added.
	if !strings.HasSuffix(p.ModelPrefix, "/") && strings.HasPrefix(value, p.ModelPrefix) {
		id = value
	}
	return Model{ID: id, Provider: p.Name, Name: strings.TrimPrefix(id, p.ModelPrefix), Pricing: &Pricing{}}, true
}

// ACPAgentConfig configures an agent moa drives over ACP on stdio (see
// "acp_agents" in docs/configuration.md).
type ACPAgentConfig struct {
	Command      string            `json:"command"`                 // executable that speaks ACP on stdin/stdout
	Args         []string          `json:"args,omitempty"`          // its arguments
	Env          map[string]string `json:"env,omitempty"`           // added to moa's environment
	Label        string            `json:"label,omitempty"`         // name shown in the UI; defaults to the id
	DefaultModel string            `json:"default_model,omitempty"` // the agent's model value used when a session picks the agent itself
}

var acpAgentID = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// ValidateACPAgents checks every configured agent, reporting the first
// offending id in id order. An id becomes a provider and a model id, so it
// may not take the name of a built-in provider, model or alias.
func ValidateACPAgents(agents map[string]ACPAgentConfig) error {
	ids := make([]string, 0, len(agents))
	for id := range agents {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	reserved := builtInNames()
	for _, id := range ids {
		a := agents[id]
		switch {
		case !acpAgentID.MatchString(id):
			return fmt.Errorf("acp agent %q: the id must be lowercase letters, digits, '-' or '_', starting with a letter", id)
		case reserved[id]:
			return fmt.Errorf("acp agent %q: the id is already a built-in provider, model or alias", id)
		case strings.TrimSpace(a.Command) == "":
			return fmt.Errorf("acp agent %q: missing \"command\"", id)
		}
	}
	return nil
}

func builtInNames() map[string]bool {
	names := map[string]bool{daybreakSpec: true}
	for id, m := range knownModels {
		names[id] = true
		names[strings.ToLower(m.Provider)] = true
	}
	for alias := range modelAliases {
		names[alias] = true
	}
	for alias := range legacyModelAliases {
		names[alias] = true
	}
	// Providers moa builds without a model of their own in the catalog.
	for _, p := range []string{"anthropic", "openai", "xai", "meta", "google", "gemini", "antigravity", "agy", "acp", "openrouter", "ollama"} {
		names[p] = true
	}
	return names
}
