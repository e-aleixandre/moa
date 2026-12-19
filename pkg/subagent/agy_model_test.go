package subagent

import (
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

// An Antigravity model runs as a session of its own: it is neither offered to
// subagents nor accepted, whatever the allowlist says.
func TestAntigravityModelsAreNotSubagentModels(t *testing.T) {
	core.RegisterProviderModels("antigravity", []core.Model{
		{ID: "agy.gemini-4-neon", Provider: "antigravity", Pricing: &core.Pricing{}},
	}, nil)
	t.Cleanup(func() { core.RegisterProviderModels("antigravity", nil, nil) })

	for _, allowed := range [][]string{nil, {"agy.gemini-4-neon", "claude-sonnet-5-5"}} {
		desc := modelParamDescription(allowed)
		for _, name := range []string{"neon", "gemini"} {
			if strings.Contains(desc, name+",") || strings.Contains(desc, name+".") || strings.Contains(desc, " "+name+" ") {
				t.Errorf("allowed=%v: description offers %q: %s", allowed, name, desc)
			}
		}
		for _, spec := range []string{"neon", "gemini", "antigravity/anything"} {
			_, _, res := resolveModel(core.Model{}, false, map[string]any{"model": spec}, allowed)
			if res == nil || !strings.Contains(res.Content[0].Text, "runs as a session of its own") {
				t.Errorf("allowed=%v spec=%q: not rejected clearly: %+v", allowed, spec, res)
			}
		}
		agyDefault := core.Model{ID: "agy.gemini-4-neon", Provider: "antigravity"}
		_, _, res := resolveModel(agyDefault, false, map[string]any{}, allowed)
		if res == nil || !strings.Contains(res.Content[0].Text, "runs as a session of its own") {
			t.Errorf("allowed=%v inherited antigravity model: not rejected clearly: %+v", allowed, res)
		}
	}
}

func TestSubagentModelDiscovery(t *testing.T) {
	core.RegisterProviderModels("antigravity", []core.Model{{ID: "agy.gemini-helium", Provider: "antigravity", Name: "Gemini Helium"}}, nil)
	t.Cleanup(func() { core.RegisterProviderModels("antigravity", nil, nil) })
	core.RegisterProviderModels("nanogpt", []core.Model{
		{ID: "lyber/ergo-abliterated", Provider: "nanogpt", Name: "Ergo"},
		{ID: "jcartu/deepseek-flash", Provider: "nanogpt", Name: "DeepSeek (Abliterated)"},
		{ID: "other/deepseek-flash", Provider: "nanogpt", Name: "DeepSeek (Free)"},
	}, nil)
	t.Cleanup(func() { core.RegisterProviderModels("nanogpt", nil, nil) })
	for spec, id := range map[string]string{"ergo": "lyber/ergo-abliterated", "deepseek-abliterated": "jcartu/deepseek-flash"} {
		m, _, res := resolveModel(core.Model{}, false, map[string]any{"model": spec}, nil)
		if res != nil || m.ID != id || m.Provider != "nanogpt" {
			t.Errorf("%s: %+v, %v", spec, m, res)
		}
	}
	for _, tc := range []struct {
		spec          string
		allowed, want []string
	}{
		{"helium", nil, []string{"runs as a session of its own"}},
		{"deepseek", nil, []string{"ambiguous model", "nanogpt/jcartu/deepseek-flash", "DeepSeek (Abliterated)", "nanogpt/other/deepseek-flash", "DeepSeek (Free)"}},
		{"ergo", []string{"gpt-6.2-sol"}, []string{"not available", "Available models: sol"}},
		{"nope", []string{"nanogpt/lyber/ergo-abliterated"}, []string{"unknown model", "Available models: nanogpt/lyber/ergo-abliterated"}},
		{"nope", []string{"gpt-6.2-sol"}, []string{"unknown model", "Available models: sol"}},
	} {
		_, _, res := resolveModel(core.Model{}, false, map[string]any{"model": tc.spec}, tc.allowed)
		if res == nil {
			t.Fatalf("accepted %q", tc.spec)
		}
		for _, part := range tc.want {
			if !strings.Contains(resultText(res), part) {
				t.Errorf("%s: missing %s: %s", tc.spec, part, resultText(res))
			}
		}
	}
}
