package core

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

func customConfigFile(t *testing.T) func(string) MoaConfig {
	t.Helper()
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	load := func(body string) MoaConfig {
		t.Helper()
		if err := os.WriteFile(globalConfigPath(), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return LoadGlobalConfig()
	}
	t.Cleanup(func() { load(`{}`) })
	return load
}

func TestCustomModelsReload(t *testing.T) {
	load := customConfigFile(t)
	before := ListModels()
	sol, _ := ResolveModel("sol")
	cfg := load(`{"auto_title_model":"GPT-new","custom_models":[
 {"id":"GPT-new","provider":"openai","name":"GPT New","max_input":400000,"max_output":128000,"pricing":{"input":2,"output":10},"thinking":["high","off"]},
 {"id":"gpt-6.2-sol","provider":"openai","name":"My Sol","max_input":123456},
 {"id":"example","provider":"gemini"}, {"id":"new-muse","provider":"muse"}, {"id":"new-grok","provider":"grok"}, {"id":"new-claude","provider":"anthropic"}]}`)
	if cfg.AutoTitleModel != "GPT-new" {
		t.Fatal("custom model not available at config validation")
	}
	for _, spec := range []string{"openai/GPT-new", "GPT New", "gpt-new"} {
		m, ok := ResolveModel(spec)
		if !ok || m.ID != "GPT-new" || m.Name != "GPT New" || m.MaxInput != 400000 || m.MaxOutput != 128000 || m.Pricing.Input != 2 || m.API != sol.API || !slices.Equal(CustomThinking(m), []string{"off", "high"}) {
			t.Fatalf("%s: %+v", spec, m)
		}
		if got, err := EffectiveThinkingLevel(m, "medium"); err != nil || got != "high" {
			t.Fatal(got, err)
		}
	}
	for _, spec := range []string{sol.ID, "openai/sol", sol.Name, "My Sol", "sol"} {
		m, ok := ResolveModel(spec)
		if !ok || m.Name != "My Sol" || m.MaxInput != 123456 || m.MaxOutput != sol.MaxOutput || m.Pricing != sol.Pricing {
			t.Fatalf("override %s: %+v", spec, m)
		}
	}
	for spec, provider := range map[string]string{"antigravity/agy.example": "antigravity", "new-muse": "meta", "new-grok": "xai", "new-claude": "anthropic"} {
		if m, ok := ResolveModel(spec); !ok || m.Provider != provider {
			t.Fatal(spec, m)
		}
	}
	if len(ListModels()) != len(before)+5 {
		t.Fatal("duplicates or missing entries")
	}
	if _, ok := ResolveModel("anthropic/GPT-new"); ok {
		t.Fatal("provider mismatch")
	}
	load(`{}`)
	if !reflect.DeepEqual(before, ListModels()) {
		t.Fatal("embedded catalog changed")
	}
}

func TestCustomProviderRoutes(t *testing.T) {
	load := customConfigFile(t)
	load(`{"custom_providers":[{"id":"openrouter","base_url":"https://example.test/api/v1/","models":[{"id":"org/claude-opus-5","name":"Claude Opus 5"},{"id":"org/Case:free"}]}]}`)
	for _, spec := range []string{"anthropic/claude-opus-5", "Claude Opus 5"} {
		if m, ok := ResolveModel(spec); !ok || m.Provider != "anthropic" {
			t.Fatalf("native route hijacked: %s %+v", spec, m)
		}
	}
	for _, id := range []string{"org/claude-opus-5", "org/Case:free"} {
		m, ok := ResolveModel("openrouter/" + id)
		if !ok || m.Provider != "openrouter" || m.ID != id || CustomThinking(m) == nil {
			t.Fatalf("missing route: %+v", m)
		}
	}
	p, ok := CustomProviderFor("openrouter")
	if !ok || p.BaseURL != "https://example.test/api/v1" || p.APIStyle != "chat_completions" {
		t.Fatal(p)
	}
	if err := os.Remove(globalConfigPath()); err != nil {
		t.Fatal(err)
	}
	LoadGlobalConfig()
	if _, ok := CustomProviderFor("openrouter"); ok {
		t.Fatal("removed provider retained")
	}
}

func TestCustomConfigInvalidEntriesAndSave(t *testing.T) {
	load := customConfigFile(t)
	var warnings bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&warnings, nil)))
	defer slog.SetDefault(old)
	cfg := load(`{"max_turns":21,"custom_models":[{"id":"bad","provider":"openai","max_input":"oops"},{"id":"negative","provider":"openai","pricing":{"output":-3}},{"id":"bogus","provider":"unknown"},{"id":"broken","provider":"anthropic","thinking":["xx"]},{"id":"wrong","provider":"openai","max_output":0},{"id":"sonnet","provider":"openai"},{"id":"claude-opus-5","provider":"openai"}],"custom_providers":[
 {"id":"openai","base_url":"https://wrong.test"},{"id":"openai-transcribe","base_url":"http://wrong.test"},{"id":"badurl","base_url":"https://user:DO-NOT-LOG@test"},{"id":"badstyle","base_url":"https://test","api_style":"wrong"},{"id":"plain","base_url":"https://test","api_key":"DO-NOT-LOG"},{"id":"ollama","base_url":"http://localhost:11434/v1","models":[false,{"id":"good"}]}]}`)
	if cfg.MaxTurns != 21 || strings.Contains(warnings.String(), "DO-NOT-LOG") {
		t.Fatal("lost unrelated config or exposed secret")
	}
	for field, n := range map[string]int{"custom_models": 7, "custom_providers": 5, "custom_providers[5].models": 1} {
		for i := 0; i < n; i++ {
			if !strings.Contains(warnings.String(), fmt.Sprintf("%s[%d]", field, i)) {
				t.Fatalf("missing warning %s[%d]: %s", field, i, warnings.String())
			}
		}
	}
	if m, ok := ResolveModel("good"); !ok || m.Provider != "ollama" {
		t.Fatal(m)
	}
	if err := SaveGlobalConfig(func(c *MoaConfig) { c.MaxTurns = 11 }); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(globalConfigPath()); err != nil || !bytes.Contains(data, []byte("DO-NOT-LOG")) || !bytes.Contains(data, []byte("oops")) {
		t.Fatal("discarded invalid entries on unrelated save")
	}
	cfg = load(`{"custom_models":{},"custom_providers":"invalid","max_turns":17}`)
	if cfg.MaxTurns != 17 || !strings.Contains(warnings.String(), "expected an array") {
		t.Fatal("bad list broke global settings")
	}
	load(`{"custom_models":`)
	if err := SaveGlobalConfig(func(*MoaConfig) {}); err == nil {
		t.Fatal("overwrote corrupt config")
	}
}

func TestCustomConfigIgnoresProject(t *testing.T) {
	load := customConfigFile(t)
	dir := t.TempDir()
	load(fmt.Sprintf(`{"trusted_project_paths":[%q]}`, dir))
	if err := os.Mkdir(filepath.Join(dir, ".moa"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".moa", "config.json"), []byte(`{"custom_providers":[{"id":"unexpected","base_url":"https://wrong.test","api_key_env":"SECRET"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := LoadMoaConfig(dir)
	if _, ok := CustomProviderFor("unexpected"); ok || cfg.CustomProviders != nil {
		t.Fatal("project installed an endpoint")
	}
}

func TestCustomConfigConcurrentReaders(t *testing.T) {
	load := customConfigFile(t)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 100 {
			ListModels()
			m, _ := ResolveModel("abc")
			CustomThinking(m)
			CustomProviderFor("lab")
		}
	}()
	for range 10 {
		load(`{"custom_providers":[{"id":"lab","base_url":"http://localhost/v1","models":[{"id":"abc"}]}]}`)
		load(`{}`)
	}
	wg.Wait()
}

func TestCustomProviderQualifiedRoutes(t *testing.T) {
	load := customConfigFile(t)
	load(`{"custom_providers":[
  {"id":"openrouter","base_url":"https://router.test/v1","models":[
   {"id":"anthropic/claude-opus-5","max_input":123456,"pricing":{"input":7},"thinking":["high"]},
   {"id":"shared","max_input":42},{"id":"gpt-6.2-sol","max_input":456}]},
  {"id":"review","base_url":"https://review.test/v1","models":[
   {"id":"anthropic/claude-opus-5","max_input":98765,"pricing":{"input":3},"thinking":["low"]},
   {"id":"shared","max_input":84}]}]}`)
	const upstream = "anthropic/claude-opus-5"
	for _, tc := range []struct {
		provider string
		limit    int
		input    float64
		thinking string
		shared   int
	}{
		{"openrouter", 123456, 7, "high", 42}, {"review", 98765, 3, "low", 84},
	} {
		m, ok := ResolveModel(tc.provider + "/" + upstream)
		if !ok || m.Provider != tc.provider || m.ID != upstream || m.MaxInput != tc.limit || m.Pricing == nil || m.Pricing.Input != tc.input || !slices.Equal(CustomThinking(m), []string{tc.thinking}) {
			t.Errorf("wrong route or metadata for %s: %+v", tc.provider, m)
		}
		if !slices.ContainsFunc(ListModels(), func(e ModelEntry) bool {
			return e.Model.Provider == tc.provider && e.Model.ID == upstream && e.Model.MaxInput == tc.limit
		}) {
			t.Errorf("missing catalog route for %s", tc.provider)
		}
		if m, ok := ResolveModel(tc.provider + "/shared"); !ok || m.MaxInput != tc.shared {
			t.Errorf("shared ID: %+v", m)
		}
	}
	if m, ok := ResolveModel("openrouter/gpt-6.2-sol"); !ok || m.Provider != "openrouter" || m.MaxInput != 456 || m.Pricing != nil {
		t.Errorf("mirrored ID inherited native metadata: %+v", m)
	}
	for _, spec := range []string{"gpt-6.2-sol", "sol", "openai/gpt-6.2-sol"} {
		if m, ok := ResolveModel(spec); !ok || m.Provider != "openai" || m.MaxInput == 456 {
			t.Errorf("native ID or alias hijacked: %+v", m)
		}
	}
	if m, ok := ResolveModel(upstream); !ok || m.Provider != "anthropic" || m.ID != "claude-opus-5" {
		t.Errorf("native route hijacked: %+v", m)
	}
}

func TestUnlistedProviderRoutesNeverUseFullID(t *testing.T) {
	load := customConfigFile(t)
	const review = `{"id":"review","base_url":"https://review.test/v1","models":[{"id":"openai/review-unlisted"},{"id":"local/review-unlisted"}]}`
	load(`{"custom_providers":[` + review + `,{"id":"local","base_url":"http://localhost/v1"}]}`)
	for _, provider := range []string{"openai", "local"} {
		if provider == "local" {
			load(`{"custom_providers":[` + review + `]}`)
		}
		spec := provider + "/review-unlisted"
		if m, ok := ResolveModel(spec); ok || m.Provider != provider || m.ID != "review-unlisted" {
			t.Errorf("%q hijacked: %+v", spec, m)
		}
		if m, ok := ResolveModel("review/" + spec); !ok || m.Provider != "review" || m.ID != spec {
			t.Errorf("missing qualified model: %+v", m)
		}
	}
}

func TestCustomProviderRejectsFragments(t *testing.T) {
	load := customConfigFile(t)
	var warnings bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&warnings, nil)))
	defer slog.SetDefault(old)
	for _, fragment := range []string{"#", "#part"} {
		warnings.Reset()
		load(`{"custom_providers":[{"id":"bad","base_url":"https://example.com/v1` + fragment + `","models":[{"id":"bad-chat"}]}]}`)
		if _, ok := CustomProviderFor("bad"); ok {
			t.Errorf("registered endpoint with fragment %q", fragment)
		}
		if _, ok := ResolveModel("bad-chat"); ok {
			t.Error("registered model of invalid provider")
		}
		if !strings.Contains(warnings.String(), "custom_providers[0]") || !strings.Contains(warnings.String(), "base_url") {
			t.Errorf("missing endpoint warning: %s", warnings.String())
		}
	}
}
