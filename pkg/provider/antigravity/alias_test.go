package antigravity

import (
	"os"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

// The short names resolve from the catalog cache alone, before any agy runs.
func TestAliasResolvesFromCachedCatalog(t *testing.T) {
	startFake(t) // isolates MOA_CONFIG_DIR
	cache := `{"models":[{"id":"agy.gemini-4-hydrogen","provider":"antigravity","name":"Hydrogen (Antigravity)"}]}`
	if err := os.WriteFile(modelsPath(), []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { core.RegisterProviderModels(ProviderName, nil, nil) })
	if err := core.ValidateModelSpec("hydrogen"); err == nil {
		t.Fatal("must not resolve before the cache is loaded")
	}
	LoadCachedModels()
	m, ok := core.ResolveModel("hydrogen")
	if !ok || m.ID != "agy.gemini-4-hydrogen" || m.Provider != ProviderName {
		t.Fatalf("hydrogen = %+v, %v", m, ok)
	}
}
