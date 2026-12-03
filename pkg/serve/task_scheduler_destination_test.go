package serve

import (
	"os"
	"testing"
)

// A sessions directory that cannot be listed is a transient read error: the
// run must be retried, never failed as "session deleted".
func TestSessionDestinationUnlistableBaseIsRetried(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
	prov := newMockProvider(simpleResponseHandler("ok"))
	h := newSchedHarness(t, prov, "2026-09-30T08:00:00Z")
	h.start()
	sid := h.savedSession()
	if err := os.Chmod(h.base, 0o300); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(h.base, 0o700) //nolint:errcheck
	_, reason, err := h.mgr.sessionDestination(sid)
	if reason != "" || err == nil {
		t.Fatalf("unlistable sessions dir: reason=%q err=%v; want a retryable error and no failure reason", reason, err)
	}
}
