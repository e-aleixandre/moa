package auth

import (
	"os"

	"github.com/e-aleixandre/moa/pkg/core"
)

// customSnapshot is the snapshot of a user-configured provider (core.CustomProviderFor):
// the variable named by APIKeyEnv, else an API key stored under the provider
// ID. It never selects OAuth, another provider's record, or an environment
// variable derived from the ID. A custom provider with no APIKeyEnv and no
// stored key is keyless (empty Token, no error); with an APIKeyEnv a key is
// required. It makes no network call and writes nothing.
func (s *Store) customSnapshot(cp core.CustomProvider, selection SnapshotSelection) (CredentialSnapshot, error) {
	if selection != SelectDefault {
		return CredentialSnapshot{}, missingCredential(cp.ID)
	}
	pinned := &cp
	if cp.APIKeyEnv != "" {
		if v := os.Getenv(cp.APIKeyEnv); v != "" {
			return CredentialSnapshot{
				Provider: cp.ID, Source: core.CredentialSourceEnv, Kind: "api_key",
				Credential: Credential{Type: "api_key", Key: v}, Token: v, CustomProvider: pinned,
			}, nil
		}
	}
	disk, err := s.reload()
	if err != nil {
		return CredentialSnapshot{}, storeUnavailable(cp.ID, "resolve")
	}
	if s.hasPending(cp.ID) {
		return CredentialSnapshot{}, persistenceFailed(cp.ID, "resolve")
	}
	if cred, ok := disk[cp.ID]; ok {
		if cred.Type != "api_key" || cred.Key == "" {
			// An OAuth or damaged record under this ID is not a custom key.
			return CredentialSnapshot{}, missingCredential(cp.ID)
		}
		snap := storeSnapshot(cp.ID, cred)
		snap.CustomProvider = pinned
		return snap, nil
	}
	if cp.APIKeyEnv != "" {
		return CredentialSnapshot{}, core.NewProviderCredentialError(cp.ID, core.CredentialSourceEnv, "resolve", core.CredentialMissing)
	}
	return CredentialSnapshot{Provider: cp.ID, Kind: "api_key", CustomProvider: pinned}, nil
}

// admitCustom revalidates a custom snapshot: same configuration and same
// credential, so BaseURL and key cannot come from different selections.
func (s *Store) admitCustom(expected CredentialSnapshot, admit func(CredentialSnapshot) error) error {
	cur, err := s.PeekSnapshot(expected.Provider)
	if err != nil || cur.CustomProvider == nil || *cur.CustomProvider != *expected.CustomProvider ||
		cur.Source != expected.Source || cur.Token != expected.Token || cur.Generation != expected.Generation {
		return credentialsChanged(expected.Provider, "dispatch", expected.Generation)
	}
	return admit(cur)
}
