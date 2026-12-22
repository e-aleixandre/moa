package serve

import (
	"encoding/json"
	"net/http"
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

// Replacing a question whose call is ringing hangs up, and that was its call.
func TestCaseReplacedWhileRingingHangsUp(t *testing.T) {
	f := qcNewFixture(t, "2026-10-19T10:00:00Z", "ring", qcArgs(map[string]any{"requires_tap": true}))
	f.mgr.callRequests().ringOverride = time.Minute
	q := f.post()
	f.clock.Advance(16 * time.Minute)
	pollUntil(t, 2*f1Guard, "the call", func() bool { return f.announced.Load() == 1 })
	if res := runAsk(t, f.osess, qcArgs(map[string]any{"requires_tap": true, "replaces": q.ID})); res.IsError {
		t.Fatal(resultText(res))
	}
	select {
	case <-f.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("it kept ringing about a version nobody can answer")
	}
	f.clock.Advance(16 * time.Minute)
	if !f1Stable(time.Second, func() bool { return f.announced.Load() == 1 }) {
		t.Fatal("the new version called again")
	}
}

// The user took the call and the question is still open: its next version
// does not call.
func TestCaseReplacedAfterAnAnsweredCallStaysSilent(t *testing.T) {
	f := qcNewFixture(t, "2026-10-19T10:00:00Z", "ring", qcArgs(map[string]any{"requires_tap": true}))
	f.mgr.callRequests().ringOverride = time.Minute
	q := f.post()
	f.clock.Set(time.UnixMilli(q.CallDueAt))
	f.mgr.planner.syncPass()
	req := f.awaitRequest(crRinging)
	var created vpCreated
	if err := json.Unmarshal(f.mustRequest(http.MethodPost, "/api/voice/calls", map[string]any{"session_id": f.osess.ID, "call_request_id": req.ID}, f.owner(), http.StatusCreated), &created); err != nil {
		t.Fatal(err)
	}
	f.created = true
	call := f.dial(created, f.owner(), false)
	if st := f.waitEnded(); st != tasks.CallDone {
		t.Fatalf("answered call = %s", st)
	}
	if res := runAsk(t, f.osess, qcArgs(map[string]any{"requires_tap": true, "replaces": q.ID})); res.IsError {
		t.Fatal(resultText(res))
	}
	call.hangup()
	pollUntil(t, 2*f1Guard, "the line free", func() bool { _, with := f.mgr.voiceCallState(f.osess.ID); return !with })
	f.clock.Advance(16 * time.Minute)
	if !f1Stable(time.Second, func() bool { return f.announced.Load() == 1 }) {
		t.Fatal("the new version called again")
	}
}

// A call not made yet keeps its time: a new version does not push it back.
func TestCaseReplacedBeforeTheCallKeepsItsTime(t *testing.T) {
	f := qcNewFixture(t, "2026-10-19T10:00:00Z", "ring", qcArgs(map[string]any{"requires_tap": true}))
	q := f.post()
	f.clock.Advance(10 * time.Minute)
	if res := runAsk(t, f.osess, qcArgs(map[string]any{"requires_tap": true, "replaces": q.ID})); res.IsError {
		t.Fatal(resultText(res))
	}
	open, err := f.mgr.questions.Open(t.Context(), f.osess.ID)
	if err != nil || len(open) != 1 || open[0].CallDueAt != q.CallDueAt {
		t.Fatalf("new version = %+v, %v; want its call at %d", open, err, q.CallDueAt)
	}
	f.clock.Set(time.UnixMilli(q.CallDueAt))
	if st := f.waitEnded(); st != tasks.CallMissed || f.announced.Load() != 1 {
		t.Fatalf("at the first version's time: %s, %d calls", st, f.announced.Load())
	}
}
