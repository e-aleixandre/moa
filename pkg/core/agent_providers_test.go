package core

import (
	"strings"
	"testing"
)

func registerTestAgent(t *testing.T) {
	t.Helper()
	RegisterAgentProvider(AgentProvider{Name: "fakeagent", Label: "Fake Agent", ModelPrefix: "fakeagent/"})
	t.Cleanup(func() { UnregisterAgentProvider("fakeagent") })
}

// An ACP agent's model is "<agent>/<model value>", split at the first "/":
// the value is the agent's own and may hold "/" itself. It resolves before
// the agent's catalog is known (an owner's explicit model) and after it.
func TestAgentModelSpecSplitsAtFirstSlash(t *testing.T) {
	registerTestAgent(t)
	const spec = "fakeagent/google-ai-plan/gemini-4-neon"

	m, ok := ResolveModel(spec)
	if !ok || m.ID != spec || m.Provider != "fakeagent" {
		t.Fatalf("before the catalog: %+v, %v", m, ok)
	}
	if err := ValidateModelSpec(spec); err != nil {
		t.Fatalf("ValidateModelSpec: %v", err)
	}

	RegisterProviderModels("fakeagent", []Model{{ID: spec, Provider: "fakeagent", Name: "Gemini 4 Neon (Fake Agent)"}}, map[string][]string{spec: {"Low", "High"}})
	m, ok = ResolveModel(spec)
	if !ok || m.ID != spec || m.Provider != "fakeagent" || m.Name != "Gemini 4 Neon (Fake Agent)" {
		t.Fatalf("after the catalog: %+v, %v", m, ok)
	}
	if got := ReasoningEffortsForModel(m); strings.Join(got, ",") != "Low,High" {
		t.Fatalf("efforts = %v", got)
	}

	// The value is the agent's, even when it spells another provider's model.
	m, ok = ResolveModel("fakeagent/gpt-5.5")
	if !ok || m.Provider != "fakeagent" || m.ID != "fakeagent/gpt-5.5" {
		t.Fatalf("fakeagent/gpt-5.5 = %+v, %v", m, ok)
	}

	// moa saves a model as "<provider>/<id>": that resolves to the same model,
	// before and after the catalog is known.
	for _, m := range []Model{
		{ID: spec, Provider: "fakeagent"},
		{ID: "fakeagent", Provider: "fakeagent"},
		{ID: "agy.gemini-4-neon", Provider: "antigravity"},
		{ID: "antigravity", Provider: "antigravity"},
	} {
		got, ok := ResolveModel(m.Provider + "/" + m.ID)
		if !ok || got.ID != m.ID || got.Provider != m.Provider {
			t.Errorf("saved %s/%s resolves to %+v, %v", m.Provider, m.ID, got, ok)
		}
	}

	// The same model through Antigravity stays Antigravity's.
	m, ok = ResolveModel("antigravity/gemini-4-neon")
	if !ok || m.Provider != "antigravity" || m.ID != "agy.gemini-4-neon" {
		t.Fatalf("antigravity/gemini-4-neon = %+v, %v", m, ok)
	}
}

func TestAgentProviderRegistry(t *testing.T) {
	if !IsAgentProvider("antigravity") || AgentProviderLabel("antigravity") != "Gemini" {
		t.Fatal("antigravity is a built-in agent provider")
	}
	if IsAgentProvider("fakeagent") {
		t.Fatal("fakeagent registered before the test")
	}
	registerTestAgent(t)
	if !IsAgentProvider("fakeagent") || AgentProviderLabel("fakeagent") != "Fake Agent" {
		t.Fatal("fakeagent not registered")
	}
	if IsAgentProvider("anthropic") || AgentProviderLabel("anthropic") != "anthropic" {
		t.Fatal("anthropic is not an agent provider")
	}
	for _, name := range []string{"antigravity", "antigravity_approval", ACPMirrorTool, ACPApprovalTool} {
		if !IsAgentMirrorTool(name) {
			t.Errorf("%s is a mirror tool", name)
		}
	}
	if IsAgentMirrorTool("bash") || IsAgentApprovalTool(ACPMirrorTool) || !IsAgentApprovalTool(ACPApprovalTool) {
		t.Error("mirror tool kinds")
	}
}

func TestValidateACPAgents(t *testing.T) {
	ok := map[string]ACPAgentConfig{"myagent": {Command: "/usr/bin/agent", Args: []string{"acp"}}}
	if err := ValidateACPAgents(ok); err != nil {
		t.Fatalf("valid agent: %v", err)
	}
	for id, c := range map[string]ACPAgentConfig{
		"anthropic":   {Command: "x"}, // a built-in provider
		"antigravity": {Command: "x"},
		"sonnet":      {Command: "x"}, // an alias
		"gpt-5.5":     {Command: "x"}, // a model id
		"My Agent":    {Command: "x"},
		"noaction":    {},
	} {
		if err := ValidateACPAgents(map[string]ACPAgentConfig{id: c}); err == nil {
			t.Errorf("%q accepted", id)
		}
	}
}
