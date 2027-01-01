package tasks

import (
	"strings"
	"testing"
	"time"
)

func TestArchiveStaleFailedOnce(t *testing.T) {
	r, c := schedRepo(t, "2026-12-01T10:00:00Z")
	when := c.Now().Add(time.Hour)
	tmpl, err := r.AgentSchedule(bg, actor("s1", "p"), AgentInput{Title: "check the deploy"}, When{Kind: WhenOnce, At: when.UnixMilli()}, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	c.Set(when)
	o := materializeOne(t, r)
	// The attempt fails three days after the due date. Use the attempt as
	// the floor for the seven-day window, not the older scheduled date.
	c.Add(3 * 24 * time.Hour)
	failed, err := r.FailOccurrence(bg, o.ID, "target_missing", "No session")
	if err != nil {
		t.Fatal(err)
	}
	before := mustGet(t, r, tmpl.ID)
	c.Add(6 * 24 * time.Hour)
	list, err := r.List(bg, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if got := findByTitle(list.Tasks, tmpl.Title); got.ID != tmpl.ID || got.ScheduleState != OccFailed || got.ArchivedAt != 0 || got.Revision != before.Revision {
		t.Fatalf("must remain visible as Didn't run: %+v", got)
	}

	rev := list.Revision
	c.Add(2 * 24 * time.Hour)
	list, err = r.List(bg, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	assertArchivedOnce(t, r, tmpl.ID, before.Revision, c.Now())
	if len(list.Tasks) != 0 || list.Revision != rev+1 {
		t.Fatalf("stale failure still listed or wrong revision: %+v", list)
	}
	withArchived, err := r.List(bg, Filter{IncludeArchived: true})
	if err != nil || len(withArchived.Tasks) != 1 || withArchived.Tasks[0].ID != tmpl.ID || withArchived.Revision != list.Revision {
		t.Fatalf("archived list = %+v, %v", withArchived, err)
	}
	if got := mustOcc(t, r, failed.ID); got.State != OccFailed || got.Revision != failed.Revision {
		t.Fatalf("failure history changed: %+v", got)
	}
	for _, search := range []bool{false, true} {
		params := map[string]any{"action": "list"}
		if search {
			params["search"] = "deploy"
		}
		out, isErr := run(t, scopeFor(r, "s1", "p"), params)
		if isErr || strings.Contains(out, tmpl.Title) != search {
			t.Fatalf("list with search=%v = %s", search, out)
		}
	}

	// The owner can still give the archived template a fresh date by ID.
	when = c.Now().Add(time.Hour)
	if got, err := r.Update(bg, tmpl.ID, before.Revision+1, Patch{Schedule: onceDef(when, LateAsk)}); err != nil || got.ArchivedAt != 0 || got.Next != when.UnixMilli() {
		t.Fatalf("rescheduling archived once = %+v, %v", got, err)
	}
	c.Set(when)
	if got := materializeOne(t, r); got.ScheduleTaskID != tmpl.ID || got.State != OccReady {
		t.Fatalf("rescheduled once did not materialize: %+v", got)
	}
}

func assertArchivedOnce(t *testing.T, r *Repo, id, revision int64, at time.Time) {
	t.Helper()
	got := mustGet(t, r, id)
	if got.ArchivedAt != at.UnixMilli() || got.Revision != revision+1 || got.Status == StatusDone {
		t.Fatalf("task not archived once without closing it: %+v", got)
	}
}

func TestArchiveStaleOnceKeepsUpcomingAndUnsettledSchedules(t *testing.T) {
	for _, state := range []string{"future", OccLate, OccReady, "rescheduled failure", "recurring failure", "paused recurring"} {
		t.Run(state, func(t *testing.T) {
			r, c := schedRepo(t, "2026-12-01T08:00:00Z")
			when := c.Now().Add(time.Hour)
			def := onceDef(when, LateAsk)
			if state == "recurring failure" || state == "paused recurring" {
				def = dailyDef(9, 0, "UTC", LateAsk)
			} else if state == "future" {
				def.When.At = when.Add(60 * 24 * time.Hour).UnixMilli()
			}
			tmpl := mkSchedule(t, r, state, def)
			switch state {
			case "paused recurring":
				if _, err := r.Pause(bg, tmpl.ID, tmpl.Revision); err != nil {
					t.Fatal(err)
				}
			case OccLate:
				c.Set(when.Add(LateAfter))
				if o := materializeOne(t, r); o.State != OccLate {
					t.Fatalf("run = %+v, want late", o)
				}
			case OccReady, "rescheduled failure", "recurring failure":
				c.Set(when)
				o := materializeOne(t, r)
				if state == OccReady {
					break
				}
				if _, err := r.FailOccurrence(bg, o.ID, "target_missing", "No session"); err != nil {
					t.Fatal(err)
				}
				if state == "rescheduled failure" {
					cur := mustGet(t, r, tmpl.ID)
					if _, err := r.Update(bg, cur.ID, cur.Revision, Patch{Schedule: onceDef(when.Add(60*24*time.Hour), LateAsk)}); err != nil {
						t.Fatal(err)
					}
				}
			}
			before := mustGet(t, r, tmpl.ID)
			// Waiting for confirmation is outside the retention rule even
			// once it has been waiting more than seven days.
			for _, age := range []time.Duration{6 * 24 * time.Hour, 31 * 24 * time.Hour} {
				c.Set(when.Add(age))
				list, err := r.List(bg, Filter{})
				if err != nil {
					t.Fatal(err)
				}
				if got := findByTitle(list.Tasks, tmpl.Title); got.ID != tmpl.ID || got.ArchivedAt != 0 || got.Revision != before.Revision {
					t.Fatalf("%s after %v: %+v", state, age, got)
				}
				if state == OccLate && list.Counts.LateOccurrences != 1 {
					t.Fatalf("late decision disappeared: %+v", list.Counts)
				}
			}
		})
	}
}
