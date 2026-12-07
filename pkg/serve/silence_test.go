package serve

import (
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestSilentSince(t *testing.T) {
	now := time.Now()
	quiet := now.Add(-silenceThreshold - time.Minute)
	cases := []struct {
		name   string
		last   time.Time
		info   SessionInfo
		silent bool
	}{
		{"running and quiet", quiet, SessionInfo{State: StateRunning}, true},
		{"recent progress", now.Add(-20 * time.Minute), SessionInfo{State: StateRunning}, false},
		{"idle", quiet, SessionInfo{State: StateIdle}, false},
		{"permission", quiet, SessionInfo{State: StatePermission}, false},
		{"blocking question", quiet, SessionInfo{State: StateRunning, PendingID: "ask_1"}, false},
		{"password request", quiet, SessionInfo{State: StateRunning, PendingSecretIDs: []string{"s1"}}, false},
		{"background job alive", quiet, SessionInfo{State: StateRunning, BackgroundJobs: 1}, false},
		{"waiting on the provider's quota", quiet, SessionInfo{State: StateRunning, ProviderExecution: core.ProviderExecution{Phase: "provider_wait"}}, false},
		{"never stamped", time.Time{}, SessionInfo{State: StateRunning}, false},
	}
	for _, c := range cases {
		s := &ManagedSession{}
		if !c.last.IsZero() {
			s.lastEventNanos.Store(c.last.UnixNano())
		}
		got := s.silentSince(c.info, now)
		if (!got.IsZero()) != c.silent {
			t.Errorf("%s: silentSince = %v, want silent=%v", c.name, got, c.silent)
		}
		if c.silent && !got.Equal(c.last) {
			t.Errorf("%s: got %v, want last event %v", c.name, got, c.last)
		}
	}
}
