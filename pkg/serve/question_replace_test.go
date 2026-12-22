package serve

import (
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/tasks"
)

// "Don't call" is about the decision, not about one version of it.
func TestCaseReplacedAfterDontCallStaysSilent(t *testing.T) {
	f := qcNewFixture(t, "2026-10-19T10:00:00Z", "ring", qcArgs(map[string]any{"requires_tap": true}))
	q := f.post()
	if q.CallState != tasks.CallPending {
		t.Fatalf("posted with call %q", q.CallState)
	}
	if err := f.mgr.Cancel(f.osess.ID); err != nil {
		t.Fatal(err)
	}
	if res := runAsk(t, f.osess, qcArgs(map[string]any{"requires_tap": true, "replaces": q.ID})); res.IsError {
		t.Fatal(resultText(res))
	}
	f.clock.Advance(16 * time.Minute)
	if !f1Stable(time.Second, func() bool { return f.announced.Load() == 0 }) {
		t.Fatal("the new version called")
	}
}

// A missed call is not tried again for the next version either.
func TestCaseReplacedAfterAMissedCallStaysSilent(t *testing.T) {
	f := qcNewFixture(t, "2026-10-19T10:00:00Z", "ring", qcArgs(map[string]any{"requires_tap": true}))
	q := f.post()
	f.clock.Advance(16 * time.Minute)
	if st := f.waitEnded(); st != tasks.CallMissed {
		t.Fatalf("first call = %s", st)
	}
	if res := runAsk(t, f.osess, qcArgs(map[string]any{"requires_tap": true, "replaces": q.ID})); res.IsError {
		t.Fatal(resultText(res))
	}
	f.clock.Advance(16 * time.Minute)
	if !f1Stable(time.Second, func() bool { return f.announced.Load() == 1 }) {
		t.Fatal("the new version called again")
	}
}
