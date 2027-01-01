package serve

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

func TestTasksAPIArchivesUnfinishedOnceOnlyWhenDestinationStops(t *testing.T) {
	a := newSchedAPI(t, "2026-12-01T10:00:00Z")
	sess := a.h.session()
	created := expect[tasks.Record](a, http.StatusCreated, "POST", "/api/tasks", a.onceBody("one-off", a.inMs(time.Hour), sessionTarget(sess.ID)))
	a.h.clock.Set(time.UnixMilli(created.Next))
	a.h.pass()
	runs := a.runs(created.ID)
	if len(runs) != 1 {
		t.Fatalf("runs = %+v, want one", runs)
	}
	r := a.h.repo()
	o := waitOcc(t, r, runs[0].ID, "delivered", func(o tasks.Occurrence) bool { return o.State == tasks.OccAssigned && o.AdmittedAt != 0 })
	pollUntil(t, 5*time.Second, "initial turn stopped", func() bool {
		return sess.runtime.State.CurrentAtomic() == bus.StateIdle && !sess.runtime.Context().Agent.IsRunning()
	})
	before := a.rec(created.ID)
	list := func() tasks.ListResult { return expect[tasks.ListResult](a, http.StatusOK, "GET", "/api/tasks", nil) }
	visible := func(got tasks.ListResult) bool {
		for _, rec := range got.Tasks {
			if rec.ID == created.ID {
				return true
			}
		}
		return false
	}
	a.h.clock.Advance(6 * 24 * time.Hour)
	if !visible(list()) {
		t.Fatal("recent unfinished once missing even though it has six days")
	}
	a.h.clock.Advance(2 * 24 * time.Hour)
	for _, state := range []bus.SessionState{bus.StateRunning, bus.StatePermission} {
		sess.runtime.State.ForceState(state)
		if !visible(list()) || a.rec(created.ID).Revision != before.Revision {
			t.Fatalf("unfinished once was archived while destination was %s", state)
		}
	}
	sess.runtime.State.ForceState(bus.StateIdle)
	if visible(list()) {
		t.Fatal("stale unfinished once still listed when its destination is idle")
	}
	if got := a.rec(created.ID); got.ArchivedAt != a.h.clock.Now().UnixMilli() || got.Revision != before.Revision+1 {
		t.Fatalf("archive record = %+v", got)
	}
	if got, err := r.Get(context.Background(), o.ChildTaskID); err != nil || got.ArchivedAt != 0 || got.Status != tasks.StatusPending {
		t.Fatalf("archiving the template changed the child: %+v, %v", got, err)
	}
}
