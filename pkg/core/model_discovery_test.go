package core

import (
	"strings"
	"testing"
)

func TestRetiredModelsKeepHistoricalPricing(t *testing.T) {
	visible := map[string]bool{}
	for _, e := range ListModels() {
		visible[e.Model.ID] = true
		if e.Model.Retired {
			t.Errorf("retired model listed: %s", e.Model.ID)
		}
	}
	for _, id := range []string{"claude-fable-5-2", "claude-opus-5-6", "claude-sonnet-5-6", "claude-haiku-5-5",
		"gpt-6.3-astra", "gpt-6.2-sol", "gpt-6.1-terra", "gpt-6-sol", "gpt-6-luna", "grok-4.7", DefaultVoiceBackendModel} {
		if !visible[id] {
			t.Errorf("missing %s", id)
		}
	}
	for id, input := range map[string]float64{
		"claude-fable-5-1": 10, "claude-fable-5": 10, "claude-opus-5-5": 4, "claude-opus-5": 5, "claude-opus-4-8": 5, "claude-sonnet-5-5": 2, "claude-sonnet-5": 3, "claude-haiku-4-5-20251001": 1,
		"gpt-6.2-astra": 8, "gpt-6-astra": 10, "gpt-6.1-sol": 2,
		"gpt-5.6-sol": 5, "gpt-5.6-terra": 2, "gpt-5.6-luna": 0.2, "gpt-5.5": 5, "gpt-5.4-mini": 0.75,
		"gpt-5.3-codex": 1.75, "gpt-5.3-codex-spark": 1.75, "gpt-5.2-codex": 1.25,
		"grok-4.6": 2, "grok-4.5": 2,
	} {
		if visible[id] {
			t.Errorf("still selectable: %s", id)
		}
		for _, spec := range []string{id, knownModels[id].Provider + "/" + id} {
			m, ok := ResolveModel(spec)
			if !ok || !m.Retired || m.ID != id || m.Pricing == nil || m.Pricing != knownModels[id].Pricing || m.Pricing.Input != input {
				t.Errorf("%s: historical model lost: %+v", spec, m)
			}
		}
	}
	for _, word := range []string{"claude", "gpt", "grok"} {
		for _, e := range matchingModels(word) {
			if e.Model.Retired {
				t.Errorf("word search offered %s", e.Model.ID)
			}
		}
	}
	for alias, id := range modelAliases {
		if knownModels[id].Retired {
			t.Errorf("active alias %s targets %s", alias, id)
		}
	}
}

func TestModelDiscovery(t *testing.T) {
	load := customConfigFile(t)
	load(`{"custom_providers":[{"id":"nanogpt","base_url":"https://example.test/v1","models":[
 {"id":"lyber/ergo-abliterated","name":"Ergo"},
 {"id":"jcartu/deepseek-v4.1-flash-1017-abliterated-lossless-csf","name":"DeepSeek V4.1 Flash (Abliterated)","thinking":["off","high"]}]}]}`)
	RegisterProviderModels("antigravity", []Model{{Provider: "antigravity", ID: "agy.gemini-helium", Name: "Gemini Helium"}}, nil)
	t.Cleanup(func() { RegisterProviderModels("antigravity", nil, nil) })
	RegisterAgentProvider(AgentProvider{Name: "opencode", ModelPrefix: "opencode/"})
	t.Cleanup(func() { UnregisterAgentProvider("opencode") })
	const free = "opencode/opencode/deepseek-v4.1-flash-free"
	const paid = "nanogpt/jcartu/deepseek-v4.1-flash-1017-abliterated-lossless-csf"
	RegisterProviderModels("opencode", []Model{{Provider: "opencode", ID: free, Name: "OpenCode / DeepSeek V4.1 Flash 1214 Free (OpenCode)"}}, map[string][]string{free: {}})
	for spec, want := range map[string]string{
		" hELium ": "agy.gemini-helium", "gemini": "antigravity", "ergo": "nanogpt/lyber/ergo-abliterated",
		"deepseek abliterated": paid, "DeepSeek-Abliterated": paid, "csf_flash": paid, "csf abliterated": paid, "free 1214": free,
		free: free, paid: paid,
	} {
		m, ok := ResolveModel(spec)
		if !ok || (ModelEntry{Model: m}).Spec() != want || ValidateModelSpec(spec) != nil {
			t.Errorf("%s: %+v, want %s", spec, m, want)
		}
	}
	for _, spec := range []string{"", " ", "...", "v4", "1", "1214", "heli", "deepseek nope", "foo", "nope", "20251001", "codex spark", "gpt mini"} {
		if _, ok := ResolveModel(spec); ok || ValidateModelSpec(spec) == nil {
			t.Errorf("unexpectedly resolved %q", spec)
		}
	}
	if SameModelIdentity("helium", "agy.gemini-helium") {
		t.Error("a provider response was treated as a model search")
	}
	if m, ok := ResolveModel("other/Helium"); ok || m.ID != "Helium" || m.Provider != "other" {
		t.Errorf("rerouted explicit spec: %+v", m)
	}
	if _, ok := ResolveModel("deepseek"); ok {
		t.Fatal("guessed an ambiguous route")
	}
	err := ValidateModelSpec("deepseek")
	if err == nil {
		t.Fatal("ambiguous query accepted")
	}
	for _, part := range []string{`ambiguous model "deepseek"`, paid, "DeepSeek V4.1 Flash (Abliterated) (nanogpt)", "thinking: off,high",
		free, "OpenCode / DeepSeek V4.1 Flash 1214 Free (OpenCode) (opencode)", "no thinking"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("missing %q: %v", part, err)
		}
	}
}
