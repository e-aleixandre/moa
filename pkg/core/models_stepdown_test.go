package core

import "testing"

func TestSubagentStepDown(t *testing.T) {
	for _, tc := range []struct {
		parent Model
		wantID string
		wantOK bool
	}{
		{Model{ID: "claude-opus-5-6", Provider: "anthropic"}, "claude-sonnet-5-6", true},
		{Model{ID: "claude-opus-5-5", Provider: "anthropic"}, "claude-sonnet-5-5", true},
		{Model{ID: "claude-fable-5-2", Provider: "anthropic"}, "claude-sonnet-5-6", true},
		{Model{ID: "gpt-6.3-astra", Provider: "openai"}, "gpt-6.2-sol", true},
		{Model{ID: "gpt-6.2-astra", Provider: "openai"}, "gpt-6.2-sol", true},
		{Model{ID: "claude-sonnet-5-6", Provider: "anthropic"}, "", false},
		{Model{ID: "gpt-6.2-sol", Provider: "openai"}, "", false},
		{Model{ID: "claude-haiku-5-5", Provider: "anthropic"}, "", false},
		{Model{ID: "grok-4.7", Provider: "xai"}, "", false},
	} {
		got, ok := SubagentStepDown(tc.parent)
		if ok != tc.wantOK || got.ID != tc.wantID {
			t.Errorf("SubagentStepDown(%s/%s) = (%q, %v); want (%q, %v)",
				tc.parent.Provider, tc.parent.ID, got.ID, ok, tc.wantID, tc.wantOK)
		}
	}

	// Runtime-discovered Antigravity models step down within the same provider.
	RegisterProviderModels("antigravity", []Model{
		{ID: "agy.gemini-4-carbon", Provider: "antigravity", Pricing: &Pricing{}},
		{ID: "agy.gemini-4-neon", Provider: "antigravity", Pricing: &Pricing{}},
		{ID: "agy.claude-opus-5-6", Provider: "antigravity", Pricing: &Pricing{}},
		{ID: "agy.claude-sonnet-5-6", Provider: "antigravity", Pricing: &Pricing{}},
	}, nil)
	t.Cleanup(func() { RegisterProviderModels("antigravity", nil, nil) })

	for _, tc := range []struct {
		parent Model
		wantID string
	}{
		{Model{ID: "agy.gemini-4-carbon", Provider: "antigravity"}, "agy.gemini-4-neon"},
		{Model{ID: "agy.claude-opus-5-6", Provider: "antigravity"}, "agy.claude-sonnet-5-6"},
	} {
		got, ok := SubagentStepDown(tc.parent)
		if !ok || got.ID != tc.wantID || got.Provider != "antigravity" {
			t.Errorf("SubagentStepDown(%s) = (%s/%s, %v); want (antigravity/%s, true)",
				tc.parent.ID, got.Provider, got.ID, ok, tc.wantID)
		}
	}
}
