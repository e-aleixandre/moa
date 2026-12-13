package auth

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

// useCustomProviders registers providers through the real config path. The
func useCustomProviders(t *testing.T, configJSON string) {
	t.Helper()
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	write := func(body string) {
		path := core.ConfigSubdir("config.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		core.LoadGlobalConfig()
	}
	write(configJSON)
	// Runs before t.Setenv restores the environment, so the registry is
	// emptied from the same temporary config dir.
	t.Cleanup(func() { write(`{}`) })
}

const customConfig = `{"custom_providers":[
 {"id":"lab","name":"Lab","base_url":"http://lab.test/v1","api_key_env":"LAB_KEY","api_style":"chat_completions"},
 {"id":"local","name":"Local","base_url":"http://127.0.0.1:1/v1","api_style":"chat_completions"}]}`

func newCustomStore(t *testing.T) *Store {
	return NewStore(filepath.Join(t.TempDir(), "auth.json"))
}

func TestCustomProviderCredentials(t *testing.T) {
	t.Setenv("LAB_KEY", "")
	useCustomProviders(t, customConfig)
	ctx := context.Background()

	t.Run("env wins over store and pins config", func(t *testing.T) {
		s := newCustomStore(t)
		if _, err := s.CommitLogin("lab", "", Credential{Type: "api_key", Key: "stored"}); err != nil {
			t.Fatal(err)
		}
		t.Setenv("LAB_KEY", "from-env")
		snap, err := s.ResolveSnapshot(ctx, "lab")
		if err != nil || snap.Token != "from-env" || snap.Source != core.CredentialSourceEnv || snap.CustomProvider == nil || snap.CustomProvider.BaseURL != "http://lab.test/v1" {
			t.Fatalf("snap %+v, %v", snap, err)
		}
		if key, oauth, err := s.GetAPIKey("lab"); key != "from-env" || oauth || err != nil {
			t.Fatalf("GetAPIKey = %q %v %v", key, oauth, err)
		}
	})
	t.Run("store fallback via CommitLogin", func(t *testing.T) {
		s := newCustomStore(t)
		gen, err := s.CommitLogin("lab", "", Credential{Type: "api_key", Key: "stored"})
		if err != nil {
			t.Fatal(err)
		}
		for name, get := range map[string]func() (CredentialSnapshot, error){
			"resolve": func() (CredentialSnapshot, error) { return s.ResolveSnapshot(ctx, "lab") },
			"peek":    func() (CredentialSnapshot, error) { return s.PeekSnapshot("lab") },
		} {
			snap, err := get()
			if err != nil || snap.Token != "stored" || snap.Source != core.CredentialSourceStore || snap.Generation != gen {
				t.Fatalf("%s: %+v, %v", name, snap, err)
			}
		}
		if st := s.ProviderStatus("lab"); st.State != StatusSaved || st.Kind != "api_key" {
			t.Fatalf("status %+v", st)
		}
	})
	t.Run("keyless", func(t *testing.T) {
		s := newCustomStore(t)
		t.Setenv("LOCAL_API_KEY", "derived-must-be-ignored")
		snap, err := s.ResolveSnapshot(ctx, "local")
		if err != nil || snap.Token != "" || snap.CustomProvider == nil {
			t.Fatalf("snap %+v, %v", snap, err)
		}
		if key, oauth, err := s.GetAPIKey("local"); key != "" || oauth || err != nil {
			t.Fatalf("GetAPIKey = %q %v %v", key, oauth, err)
		}
		if _, err := s.PeekSnapshot("local"); err != nil {
			t.Fatal(err)
		}
		if st := s.ProviderStatus("local"); st.State != StatusReady || st.NeedsAttention() {
			t.Fatalf("status %+v", st)
		}
		if err := s.AdmitSnapshot(ctx, snap, func(CredentialSnapshot) error { return nil }); err != nil {
			t.Fatalf("admit: %v", err)
		}
	})
	t.Run("explicit env without key errors", func(t *testing.T) {
		s := newCustomStore(t)
		t.Setenv("LAB_KEY", "")
		for _, err := range []error{
			func() error { _, err := s.ResolveSnapshot(ctx, "lab"); return err }(),
			func() error { _, err := s.PeekSnapshot("lab"); return err }(),
			func() error { _, _, err := s.GetAPIKey("lab"); return err }(),
		} {
			if pe, ok := core.AsProviderCredentialError(err); !ok || pe.Class != core.CredentialMissing {
				t.Fatalf("err = %v", err)
			}
		}
		if st := s.ProviderStatus("lab"); st.State != StatusMissing {
			t.Fatalf("status %+v", st)
		}
	})
	t.Run("never OAuth or another provider", func(t *testing.T) {
		s := newCustomStore(t)
		if _, err := s.CommitLogin("lab", "", Credential{Type: "oauth", Access: "a", Refresh: "r", Expires: fresh()}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CommitLogin("openai", "", Credential{Type: "api_key", Key: "sk-other"}); err != nil {
			t.Fatal(err)
		}
		t.Setenv("OPENAI_API_KEY", "sk-env-other")
		t.Setenv("LAB_KEY", "")
		if snap, err := s.ResolveSnapshot(ctx, "lab"); err == nil {
			t.Fatalf("resolved %+v from an OAuth record", snap)
		}
		if snap, err := s.ResolveSnapshot(ctx, "local"); err != nil || snap.Token != "" {
			t.Fatalf("local took another credential: %+v, %v", snap, err)
		}
	})
	t.Run("admit rejects a changed key", func(t *testing.T) {
		s := newCustomStore(t)
		t.Setenv("LAB_KEY", "one")
		snap, err := s.ResolveSnapshot(ctx, "lab")
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("LAB_KEY", "two")
		err = s.AdmitSnapshot(ctx, snap, func(CredentialSnapshot) error { return nil })
		if pe, ok := core.AsProviderCredentialError(err); !ok || pe.Class != core.CredentialChanged {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("unreadable store fails closed", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "auth.json")
		if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		s := NewStore(path)
		if _, err := s.ResolveSnapshot(ctx, "local"); err == nil {
			t.Fatal("keyless resolved over an unreadable store")
		}
		if st := s.ProviderStatus("local"); st.State != StatusStoreUnavailable {
			t.Fatalf("status %+v", st)
		}
	})
}
