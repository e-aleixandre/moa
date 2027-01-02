package core

import (
	"reflect"
	"testing"
)

func TestGrok5BetaCatalog(t *testing.T) {
	for _, spec := range []string{"grok-5-beta", "grok-5", "xai/grok-5-beta", "xai/grok-5"} {
		m, ok := ResolveModel(spec)
		if !ok || m.ID != "grok-5-beta" || m.Provider != "xai" {
			t.Fatalf("ResolveModel(%q) = (%+v, %v), want grok-5-beta on xai", spec, m, ok)
		}
		if m.MaxInput != 256_000 {
			t.Fatalf("grok-5-beta MaxInput = %d, want 256000", m.MaxInput)
		}
		wantEfforts := []string{"low", "medium", "high", "xhigh"}
		if got := ReasoningEffortsForModel(m); !reflect.DeepEqual(got, wantEfforts) {
			t.Fatalf("ReasoningEffortsForModel(grok-5-beta) = %v, want %v", got, wantEfforts)
		}
	}

	// "grok" alias remains intact on grok-4.7.
	if m, ok := ResolveModel("grok"); !ok || m.ID != "grok-4.7" {
		t.Fatalf("ResolveModel(grok) = (%+v, %v), want grok-4.7", m, ok)
	}

	// grok-5-beta appears before grok-4.7 in ListModels().
	models := ListModels()
	idx5, idx47 := -1, -1
	for i, e := range models {
		switch e.Model.ID {
		case "grok-5-beta":
			idx5 = i
		case "grok-4.7":
			idx47 = i
		}
	}
	if idx5 < 0 || idx47 < 0 || idx5 >= idx47 {
		t.Fatalf("ListModels order: grok-5-beta=%d grok-4.7=%d", idx5, idx47)
	}
}
