package core

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func writeGlobalConfig(t *testing.T, content string) string {
	t.Helper()
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	path := globalConfigPath()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSaveGlobalConfigKeepsFieldsThisVersionDoesNotKnow(t *testing.T) {
	path := writeGlobalConfig(t, `{
		"future_setting": {"on": true},
		"brave_api_key": "k",
		"events": {"future_events": 1, "sources": {
			"a": {"secret": "sa", "target": {"owner": "own_1", "future_target": "x"}, "future_source": [1, 2]},
			"b": {"Secret": "sb", "target": "inbox", "future_source": "gone with b"}
		}}
	}`)
	if err := SaveGlobalConfig(func(cfg *MoaConfig) {
		a := cfg.Events.Sources["a"]
		a.Target.Owner = "own_2"
		a.Rate = 5
		cfg.Events.Sources["a"] = a
		delete(cfg.Events.Sources, "b")
	}); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"future_setting": map[string]any{"on": true},
		"brave_api_key":  "k",
		"events": map[string]any{"future_events": 1.0, "sources": map[string]any{
			"a": map[string]any{
				"secret": "sa", "rate": 5.0, "future_source": []any{1.0, 2.0},
				"target": map[string]any{"owner": "own_2", "future_target": "x"},
			},
		}},
	}
	if got := readJSON(t, path); !reflect.DeepEqual(got, want) {
		t.Fatalf("saved config = %v\nwant %v", got, want)
	}
}

// encoding/json accepts "Secret" for "secret": the edited value must win and
// the old one must not stay beside it.
func TestSaveGlobalConfigReplacesAKeyWrittenInAnotherCase(t *testing.T) {
	path := writeGlobalConfig(t, `{"events": {"sources": {"Ci": {"Secret": "old", "target": "inbox"}, "ci": {"secret": "other", "target": "inbox"}}}}`)
	if err := SaveGlobalConfig(func(cfg *MoaConfig) {
		src := cfg.Events.Sources["Ci"]
		src.Secret = "new"
		cfg.Events.Sources["Ci"] = src
	}); err != nil {
		t.Fatal(err)
	}
	sources := readJSON(t, path)["events"].(map[string]any)["sources"].(map[string]any)
	want := map[string]any{
		"Ci": map[string]any{"secret": "new", "target": "inbox"},
		"ci": map[string]any{"secret": "other", "target": "inbox"},
	}
	if !reflect.DeepEqual(sources, want) {
		t.Fatalf("sources = %v, want %v", sources, want)
	}
}

func TestSaveGlobalConfigWithoutAChangeLeavesTheFileAlone(t *testing.T) {
	const content = `{ "max_budget" : 3 }`
	path := writeGlobalConfig(t, content)
	if err := SaveGlobalConfig(func(*MoaConfig) {}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != content {
		t.Fatalf("file rewritten: %s", got)
	}
}

func TestNormalizeEventPublicURL(t *testing.T) {
	for in, want := range map[string]string{
		"": "", " https://hooks.example.com/ ": "https://hooks.example.com", "http://127.0.0.1:8080": "http://127.0.0.1:8080",
	} {
		if got, err := NormalizeEventPublicURL(in); err != nil || got != want {
			t.Errorf("NormalizeEventPublicURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"example.com", "ftp://example.com", "https://example.com/hooks", "https://u:p@example.com", "https://example.com?x=1"} {
		if got, err := NormalizeEventPublicURL(in); err == nil {
			t.Errorf("NormalizeEventPublicURL(%q) = %q, want an error", in, got)
		}
	}
}
