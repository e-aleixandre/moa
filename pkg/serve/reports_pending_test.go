package serve

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/e-aleixandre/moa/pkg/bus"
)

// pendingViews returns the pending reports an owner shows on every wire that
// carries it: GET /api/owners/{id}, GET /api/sessions/{id} and the roster
// with owners. They must always agree.
func pendingViews(t *testing.T, mgr *Manager, info OwnerInfo, sess *ManagedSession) *PendingReports {
	t.Helper()
	got, err := mgr.GetOwner(info.ID)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := mgr.ListOwners()
	if err != nil || len(listed) != 1 {
		t.Fatalf("ListOwners = %v, %v", listed, err)
	}
	var roster *PendingReports
	found := false
	for _, s := range mgr.ListWith(ListOptions{IncludeOwners: true}) {
		if s.ID == sess.ID {
			roster, found = s.PendingReports, true
		} else if s.PendingReports != nil {
			t.Fatalf("session %s is not the owner but carries pending_reports %+v", s.ID, s.PendingReports)
		}
	}
	if !found {
		t.Fatal("owner session missing from the roster with owners")
	}
	sessInfo := mgr.sessionInfo(sess)
	single := sessInfo.PendingReports
	views := []*PendingReports{got.PendingReports, listed[0].PendingReports, roster, single}
	for i, v := range views[1:] {
		if (v == nil) != (views[0] == nil) || (v != nil && *v != *views[0]) {
			t.Fatalf("wire %d disagrees: %+v vs %+v", i+1, v, views[0])
		}
	}
	for _, payload := range []any{got, sessInfo} {
		raw, _ := json.Marshal(payload)
		if has := strings.Contains(string(raw), `"pending_reports"`); has != (views[0] != nil) {
			t.Fatalf("pending_reports presence = %v, want %v: %s", has, views[0] != nil, raw)
		}
	}
	return views[0]
}

func drainRoster(ch <-chan struct{}) {
	select {
	case <-ch:
	default:
	}
}

func waitRoster(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("no roster_changed after %s", what)
	}
}

func TestPendingReportsCountAndKeepTheirDueTimeUntilDelivered(t *testing.T) {
	shortReportWindow(t, time.Hour)
	mgr := newOwnerTestManager(t, context.Background())
	info, ownerSess := ownerWithSession(t, mgr, t.TempDir(), "Winerim")
	keepReportWindowOpen(t, mgr, info.Root)
	roster, unsubscribe := mgr.rosterHub.subscribe()
	defer unsubscribe()

	if p := pendingViews(t, mgr, info, ownerSess); p != nil {
		t.Fatalf("pending before any report: %+v", p)
	}

	drainRoster(roster)
	before := time.Now()
	mgr.reports.add(info.CodebaseKey, doneReport("a:1:done", "sess-a", "finished a"))
	waitRoster(t, roster, "the first report armed the window")
	first := pendingViews(t, mgr, info, ownerSess)
	if first == nil || first.Count != 1 {
		t.Fatalf("after one report: %+v", first)
	}
	if lo, hi := before.Add(time.Hour).UnixMilli(), time.Now().Add(time.Hour).UnixMilli(); first.DueAt < lo || first.DueAt > hi {
		t.Fatalf("due_at = %d, want within [%d, %d]", first.DueAt, lo, hi)
	}

	drainRoster(roster)
	mgr.reports.add(info.CodebaseKey, doneReport("b:1:done", "sess-b", "finished b"))
	waitRoster(t, roster, "the second report changed the count")
	second := pendingViews(t, mgr, info, ownerSess)
	if second == nil || second.Count != 2 || second.DueAt != first.DueAt {
		t.Fatalf("after two reports: %+v, want count 2 and due_at %d kept", second, first.DueAt)
	}

	// A re-delivered outcome changes nothing, so it must not invalidate.
	drainRoster(roster)
	mgr.reports.add(info.CodebaseKey, doneReport("b:1:done", "sess-b", "finished b"))
	if p := pendingViews(t, mgr, info, ownerSess); p == nil || *p != *second {
		t.Fatalf("duplicate report moved the projection: %+v", p)
	}

	select {
	case <-roster:
		t.Fatal("duplicate report invalidated the roster")
	default: // add waits for the actor to finish processing the command.
	}

	mgr.reports.nudge(info.CodebaseKey)
	waitForOwnerReports(t, ownerSess, 1)
	pollUntil(t, 5*time.Second, "pending reports cleared after delivery", func() bool {
		return mgr.reports.pendingFor(info.CodebaseKey) == nil
	})
	if p := pendingViews(t, mgr, info, ownerSess); p != nil {
		t.Fatalf("pending after delivery: %+v", p)
	}
	waitRoster(t, roster, "delivery cleared the batch")
}

func TestPendingReportsWithdrawnAtShutdownStayInTheOutbox(t *testing.T) {
	shortReportWindow(t, time.Hour)
	mgr := newOwnerTestManager(t, context.Background())
	info, ownerSess := ownerWithSession(t, mgr, t.TempDir(), "Winerim")
	keepReportWindowOpen(t, mgr, info.Root)
	roster, unsubscribe := mgr.rosterHub.subscribe()
	defer unsubscribe()

	mgr.reports.add(info.CodebaseKey, doneReport("a:1:done", "sess-a", "finished a"))
	if p := pendingViews(t, mgr, info, ownerSess); p == nil || p.Count != 1 {
		t.Fatalf("after one report: %+v", p)
	}
	drainRoster(roster)
	mgr.reports.BeginShutdown()
	waitRoster(t, roster, "shutdown withdrew the batch")
	if p := pendingViews(t, mgr, info, ownerSess); p != nil {
		t.Fatalf("pending shown after shutdown stopped deliveries: %+v", p)
	}
	store, err := mgr.ownerStore()
	if err != nil {
		t.Fatal(err)
	}
	outbox, err := store.LoadReportsOutbox(info.CodebaseKey)
	if err != nil || len(outbox.Reports) != 1 {
		t.Fatalf("outbox after shutdown = %+v, %v; the report must survive for the next process", outbox.Reports, err)
	}
}

func TestPendingReportsInOwnerSocketSnapshots(t *testing.T) {
	shortReportWindow(t, time.Hour)
	mgr := newOwnerTestManager(t, context.Background())
	info, sess := ownerWithSession(t, mgr, t.TempDir(), "Winerim")
	keepReportWindowOpen(t, mgr, info.Root)
	mgr.reports.add(info.CodebaseKey, doneReport("a", "sess-a", "finished a"))
	srv := httptest.NewServer(NewServer(mgr))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, srv.URL+"/api/sessions/"+sess.ID+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow() //nolint:errcheck
	check := func(kind string, count int) {
		t.Helper()
		events := readUntil(t, ctx, conn, kind)
		var data struct {
			Pending *PendingReports `json:"pending_reports"`
		}
		if err := json.Unmarshal(events[len(events)-1].Data, &data); err != nil {
			t.Fatal(err)
		}
		want := mgr.reports.pendingFor(info.CodebaseKey)
		if data.Pending == nil || data.Pending.Count != count || want == nil || *data.Pending != *want {
			t.Fatalf("%s pending_reports = %+v, want %+v", kind, data.Pending, want)
		}
	}
	check("init", 1)
	mgr.reports.add(info.CodebaseKey, doneReport("b", "sess-b", "finished b"))
	sess.runtime.Bus.Publish(bus.StateChanged{State: string(StateIdle)})
	check("state_change", 2)
}
