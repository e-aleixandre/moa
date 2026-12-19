package serve

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestSessionsToolModels(t *testing.T) {
	mgr := newOwnerTestManager(t, context.Background())
	mgr.providerCredentialAvailable = func(id string) bool { return id != "meta" }
	_, own := ownerWithSession(t, mgr, t.TempDir(), "Discovery")
	tool, _ := own.infra.toolReg.Get(SessionsToolName)
	for _, param := range []string{`"models"`, `"provider"`, `"query"`} {
		if !strings.Contains(string(tool.Parameters), param) {
			t.Errorf("missing %s in sessions schema", param)
		}
	}
	// The owner predates the custom config and both ACP catalogs.
	path := filepath.Join(core.ConfigDir(), "config.json")
	cfg := `{"custom_providers":[{"id":"nanogpt","base_url":"https://example.test/v1","models":[
 {"id":"lyber/ergo-abliterated","name":"Ergo","thinking":["off","low","high","xhigh"]},
 {"id":"jcartu/deepseek-v4.1-flash-1017-abliterated-lossless-csf","name":"DeepSeek V4.1 Flash (Abliterated)"}]}]}`
	if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path); core.LoadGlobalConfig() })
	const helium = "agy.gemini-helium"
	const free = "opencode/opencode/deepseek-v4.1-flash-free"
	const paid = "nanogpt/jcartu/deepseek-v4.1-flash-1017-abliterated-lossless-csf"
	core.RegisterProviderModels("antigravity", []core.Model{{Provider: "antigravity", ID: helium, Name: "Gemini Helium"}}, map[string][]string{helium: {"Minimal", "Standard", "Extended"}})
	t.Cleanup(func() { core.RegisterProviderModels("antigravity", nil, nil) })
	core.RegisterAgentProvider(core.AgentProvider{Name: "opencode", ModelPrefix: "opencode/"})
	t.Cleanup(func() { core.UnregisterAgentProvider("opencode") })
	core.RegisterProviderModels("opencode", []core.Model{{Provider: "opencode", ID: free, Name: "OpenCode / DeepSeek V4.1 Flash 1214 Free (OpenCode)"}}, map[string][]string{free: {}})
	models := func(provider, query string) string {
		r := runSessionsTool(t, own, map[string]any{"action": "models", "provider": provider, "query": query})
		if r.IsError {
			t.Fatal(toolText(r))
		}
		return toolText(r)
	}
	all := models("", "")
	for _, part := range []string{
		"anthropic (connected):",
		"claude-haiku-5-5 (haiku) — Claude Haiku 5.5",
		"openai (connected):",
		"gpt-6-sol — GPT-6 Sol (openai)",
		"gpt-6.2-sol (sol) — GPT-6.2 Sol (openai) · thinking: off,low,medium,high,xhigh",
		"xai (connected):",
		"grok-4.7 (grok) — Grok 4.7 (xai) · thinking: low,medium,high",
		"meta (not connected):",
		"antigravity (ACP, login not checked):",
		helium + " — Gemini Helium (antigravity) · thinking: low,medium,high",
		"opencode (ACP, login not checked):\n" + free,
		"nanogpt (connected):",
		"nanogpt/lyber/ergo-abliterated — Ergo (nanogpt) · thinking: off,low,high,xhigh",
	} {
		if strings.Count(all, part) != 1 {
			t.Errorf("want %q once:\n%s", part, all)
		}
	}
	for _, e := range core.SessionModelCatalog() {
		if e.Model.Retired && strings.Contains("\n"+all, "\n"+e.Spec()+" ") {
			t.Errorf("retired %s in models", e.Spec())
		}
	}
	if got := models("NanoGPT", ""); !strings.Contains(got, paid) || !strings.Contains(got, "lyber/ergo") || strings.Contains(got, "\n\n") {
		t.Errorf("provider filter: %s", got)
	}
	if got := models("", "1214"); !strings.Contains(got, free) || strings.Contains(got, paid) {
		t.Errorf("name filter: %s", got)
	}
	if got := models("openai", "helium"); got != "No matching models." {
		t.Errorf("combined filters: %s", got)
	}
	start := func(spec string) core.Result {
		return runSessionsTool(t, own, map[string]any{"action": "new", "task": "none", "text": "check", "model": spec})
	}
	ambiguous := start("deepseek")
	if !ambiguous.IsError || !strings.Contains(toolText(ambiguous), `ambiguous model "deepseek"`) {
		t.Fatal(toolText(ambiguous))
	}
	for _, text := range []string{models("", "DeEpSeeK"), toolText(ambiguous)} {
		for _, part := range []string{free + " — OpenCode / DeepSeek V4.1 Flash 1214 Free (OpenCode) (opencode)", paid + " — DeepSeek V4.1 Flash (Abliterated) (nanogpt) · no thinking"} {
			if !strings.Contains(text, part) || strings.Contains(text, "lyber/ergo") {
				t.Errorf("wrong matches: %s", text)
			}
		}
	}
	if r := start("nope"); !r.IsError || !strings.Contains(toolText(r), "unknown model") || !strings.Contains(toolText(r), `action="models"`) {
		t.Error(toolText(r))
	}
	if len(mgr.List()) != 0 {
		t.Fatal("a failed search started a session")
	}
	if r := start("deepseek abliterated"); r.IsError {
		t.Fatal(toolText(r))
	}
	sessions := mgr.List()
	if len(sessions) != 1 {
		t.Fatal("expected exactly one new session")
	}
	child, _ := mgr.Get(sessions[0].ID)
	if m := child.runtime.Context().Agent.Model(); m.Provider+"/"+m.ID != paid {
		t.Errorf("started wrong model: %+v", m)
	}
}
