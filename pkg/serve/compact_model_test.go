package serve

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestCompactModelEndpoint(t *testing.T) {
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	srv, mgr, cancel := newTestServer(t)
	defer cancel()
	defer srv.Close()

	// Only Anthropic has a credential in this server.
	mgr.providerCredentialAvailable = func(provider string) bool { return provider == "anthropic" }

	// Nothing configured: compaction runs on the session's own model, which is
	// how it behaved before the setting existed.
	got := getCompactModel(t, srv)
	if got.Model != core.CompactModelSession {
		t.Errorf("unset compact_model = %q, want %q", got.Model, core.CompactModelSession)
	}
	if len(got.Choices) == 0 {
		t.Fatal("expected the credentialed provider's models to be offered")
	}
	// A selector must not offer a model whose provider has no credential: the
	// choice would silently degrade to the session's model hours later, mid
	// compaction, with nobody looking at Settings.
	for _, c := range got.Choices {
		if c.Provider != "anthropic" {
			t.Errorf("offered %q from %q, which has no credential", c.Spec, c.Provider)
		}
	}

	// A real spec is stored and comes back.
	got = patchCompactModel(t, srv, `{"compact_model":"terra"}`, http.StatusOK)
	if got.Model != "terra" {
		t.Errorf("compact_model = %q, want terra", got.Model)
	}
	if persisted := core.LoadGlobalConfig().CompactModel; persisted != "terra" {
		t.Errorf("persisted compact_model = %q, want terra", persisted)
	}

	// An unknown spec is refused up front. Accepting it would only surface as a
	// fallback notice on some later compaction, far from the mistake.
	patchCompactModel(t, srv, `{"compact_model":"definitely-not-a-model"}`, http.StatusBadRequest)
	if persisted := core.LoadGlobalConfig().CompactModel; persisted != "terra" {
		t.Errorf("a rejected spec must not overwrite the setting, got %q", persisted)
	}

	// Empty means "the session's model", stored as the keyword so the config
	// file says what it means.
	got = patchCompactModel(t, srv, `{"compact_model":""}`, http.StatusOK)
	if got.Model != core.CompactModelSession {
		t.Errorf("empty compact_model = %q, want %q", got.Model, core.CompactModelSession)
	}
	if persisted := core.LoadGlobalConfig().CompactModel; persisted != core.CompactModelSession {
		t.Errorf("persisted compact_model = %q, want %q", persisted, core.CompactModelSession)
	}
}

// Without a credential probe the server cannot tell which choices are real, so
// it offers none rather than listing models that would not work.
func TestCompactModelEndpoint_NoCredentialProbeOffersNothing(t *testing.T) {
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	srv, mgr, cancel := newTestServer(t)
	defer cancel()
	defer srv.Close()

	mgr.providerCredentialAvailable = nil
	if got := getCompactModel(t, srv); len(got.Choices) != 0 {
		t.Errorf("expected no choices without a credential probe, got %d", len(got.Choices))
	}
}

func getCompactModel(t *testing.T, srv *httptest.Server) compactModelPolicy {
	t.Helper()
	return decodeCompactModel(t, apiReq(t, srv, http.MethodGet, "/api/compact-model", ""), http.StatusOK)
}

func patchCompactModel(t *testing.T, srv *httptest.Server, body string, wantStatus int) compactModelPolicy {
	t.Helper()
	return decodeCompactModel(t, apiReq(t, srv, http.MethodPatch, "/api/compact-model", body), wantStatus)
}

func decodeCompactModel(t *testing.T, resp *http.Response, wantStatus int) compactModelPolicy {
	t.Helper()
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != wantStatus {
		t.Fatalf("status = %d, want %d", resp.StatusCode, wantStatus)
	}
	var policy compactModelPolicy
	if wantStatus == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(&policy); err != nil {
			t.Fatalf("decode: %v", err)
		}
	}
	return policy
}

// Every offered choice must be storable as-is: a custom provider reusing a
// native id, or an id with slashes, is offered qualified so the PATCH keeps the
// provider that was clicked.
func TestCompactModelEndpoint_ChoicesRoundTripThroughPatch(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MOA_CONFIG_DIR", dir)
	cfg := `{"custom_providers":[
		{"id":"openrouter","base_url":"https://example.test/api/v1/","models":[{"id":"claude-opus-5-5"},{"id":"org/Case:free"}]},
		{"id":"solo","base_url":"https://solo.test/v1","models":[{"id":"unique-model"}]},
		{"id":"shared","base_url":"https://shared.test/v1","models":[{"id":"org/Case:free"}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Remove(filepath.Join(dir, "config.json"))
		core.LoadGlobalConfig() // drop the custom catalog for later tests
	})
	srv, mgr, cancel := newTestServer(t)
	defer cancel()
	defer srv.Close()
	mgr.providerCredentialAvailable = func(string) bool { return true }

	got := getCompactModel(t, srv)
	specs := map[string]compactModelChoice{}
	for _, c := range got.Choices {
		if prev, dup := specs[c.Spec]; dup {
			t.Fatalf("spec %q offered twice (%s and %s)", c.Spec, prev.Provider, c.Provider)
		}
		specs[c.Spec] = c
	}
	for _, want := range []struct{ spec, provider string }{
		{"openrouter/claude-opus-5-5", "openrouter"},
		{"openrouter/org/Case:free", "openrouter"},
		{"shared/org/Case:free", "shared"},
		{"solo/unique-model", "solo"},
	} {
		if c, ok := specs[want.spec]; !ok || c.Provider != want.provider {
			t.Errorf("choice %q = %+v, ok=%v; want provider %s", want.spec, c, ok, want.provider)
		}
	}
	// The native model whose id a custom provider mirrors is qualified too.
	if c, ok := specs["anthropic/claude-opus-5-5"]; !ok || c.Provider != "anthropic" {
		t.Errorf("mirrored native choice = %+v, ok=%v", c, ok)
	}
	if _, bare := specs["claude-opus-5-5"]; bare {
		t.Error("shared id must not be offered bare")
	}
	// A unique native model keeps its short alias.
	if c, ok := specs["sonnet"]; !ok || c.Provider != "anthropic" {
		t.Errorf("unique native sonnet alias choice = %+v, ok=%v", c, ok)
	}

	for _, c := range got.Choices {
		body, _ := json.Marshal(map[string]string{"compact_model": c.Spec})
		patchCompactModel(t, srv, string(body), http.StatusOK)
		if persisted := core.LoadGlobalConfig().CompactModel; persisted != c.Spec {
			t.Fatalf("persisted %q, want %q", persisted, c.Spec)
		}
		m, _ := core.ResolveModel(c.Spec)
		if m.Provider != c.Provider {
			t.Errorf("choice %q resolves to provider %q, offered as %q", c.Spec, m.Provider, c.Provider)
		}
	}
}
