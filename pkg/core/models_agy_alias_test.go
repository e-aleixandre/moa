package core

import (
	"slices"
	"strings"
	"testing"
)

func registerAgyModels(t *testing.T) {
	t.Helper()
	RegisterProviderModels("antigravity", []Model{
		{ID: "agy.gemini-4-neon", Provider: "antigravity", Pricing: &Pricing{}},
		{ID: "agy.gemini-4-carbon", Provider: "antigravity", Pricing: &Pricing{}},
	}, nil)
	t.Cleanup(func() { RegisterProviderModels("antigravity", nil, nil) })
}

func TestAgyAliasResolvesOnceCatalogLoaded(t *testing.T) {
	registerAgyModels(t)
	for _, spec := range []string{"neon", "Neon", "antigravity/neon", "agy.gemini-4-neon"} {
		m, ok := ResolveModel(spec)
		if !ok || m.ID != "agy.gemini-4-neon" || m.Provider != "antigravity" {
			t.Errorf("ResolveModel(%q) = %+v, %v", spec, m, ok)
		}
		if err := ValidateModelSpec(spec); err != nil {
			t.Errorf("ValidateModelSpec(%q): %v", spec, err)
		}
	}
	if err := ValidateModelSpec("openai/neon"); err == nil {
		t.Error("openai/neon should be a provider mismatch")
	}
}

func TestAgyAliasAllowlist(t *testing.T) {
	registerAgyModels(t)
	allowed := []string{"agy.gemini-4-neon"}
	m, _ := ResolveModel("neon")
	if !IsModelAllowed(m, allowed) {
		t.Error("neon must pass an allowlist naming agy.gemini-4-neon")
	}
	c, _ := ResolveModel("carbon")
	if IsModelAllowed(c, allowed) {
		t.Error("carbon must not pass")
	}
	if got := AllowedModelAliases(allowed); !slices.Equal(got, []string{"neon"}) {
		t.Errorf("AllowedModelAliases = %v", got)
	}
}

func TestAgyAliasWithoutCatalogExplainsWhy(t *testing.T) {
	RegisterProviderModels("antigravity", nil, nil)
	if _, ok := ResolveModel("argon"); ok {
		t.Fatal("argon must not resolve without the catalog")
	}
	err := ValidateModelSpec("argon")
	if err == nil || !strings.Contains(err.Error(), "agy.gemini-4-argon") || strings.Contains(err.Error(), "unknown model") {
		t.Errorf("unclear error: %v", err)
	}
}
