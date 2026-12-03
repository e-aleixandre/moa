package core

import (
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

func TestAgyAliasWithoutCatalogExplainsWhy(t *testing.T) {
	RegisterProviderModels("antigravity", nil, nil)
	if _, ok := ResolveModel("hydrogen"); ok {
		t.Fatal("argon must not resolve without the catalog")
	}
	err := ValidateModelSpec("hydrogen")
	if err == nil || !strings.Contains(err.Error(), "no Antigravity model list") || !strings.Contains(err.Error(), "agy.gemini-4-hydrogen") || strings.Contains(err.Error(), "unknown model") {
		t.Errorf("unclear error: %v", err)
	}
}

func TestAgyAliasCatalogLoadedButModelGone(t *testing.T) {
	registerAgyModels(t) // neon and carbon only
	err := ValidateModelSpec("hydrogen")
	if err == nil || !strings.Contains(err.Error(), "doesn't offer") || strings.Contains(err.Error(), "install agy") {
		t.Errorf("want the model-gone message, got: %v", err)
	}
}
