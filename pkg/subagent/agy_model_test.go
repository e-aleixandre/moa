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
