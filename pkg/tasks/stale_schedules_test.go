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
	r.ArchiveStaleOnce(bg, nil)
	list, err := r.List(bg, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if got := findByTitle(list.Tasks, tmpl.Title); got.ID != tmpl.ID || got.ScheduleState != OccFailed || got.ArchivedAt != 0 || got.Revision != before.Revision {
		t.Fatalf("must remain visible as Didn't run: %+v", got)
	}

	rev := list.Revision
	c.Add(2 * 24 * time.Hour)
	if got, err := r.List(bg, Filter{}); err != nil || len(got.Tasks) != 1 || got.Revision != rev {
		t.Fatalf("List alone must not archive stale schedules: %+v, %v", got, err)
	}
	r.ArchiveStaleOnce(bg, nil)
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
			switch state {
			case "recurring failure", "paused recurring":
				def = dailyDef(9, 0, "UTC", LateAsk)
			case "future":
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
				r.ArchiveStaleOnce(bg, nil)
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

func TestArchiveStaleOnceDistinguishesWaitingFromWithdrawn(t *testing.T) {
	for _, notice := range []string{NoticePending, NoticeHeld, NoticeSent, NoticeFailed} {
		t.Run(notice, func(t *testing.T) {
			r, c := schedRepo(t, "2026-12-01T10:00:00Z")
			tmpl, o := onceAssigned(t, r, c, DeliverHold)
			switch notice {
			case NoticeHeld, NoticeSent, NoticeFailed:
				state := notice
				if notice == NoticeFailed {
					state = NoticeHeld
				}
				if ok, err := r.SetNoticeState(bg, o.NoticeID, NoticeChange{From: []string{NoticePending}, State: state}); err != nil || !ok {
					t.Fatalf("set notice %s: %v, %v", state, ok, err)
				}
			}
			if notice == NoticeFailed {
				// Completing a held run withdraws its notice. Reopening its
				// archived child does not send the notice again.
				child := mustGet(t, r, o.ChildTaskID)
				if _, err := r.Update(bg, child.ID, child.Revision, Patch{Status: ptr(StatusDone)}); err != nil {
					t.Fatal(err)
				}
				c.Add(8 * 24 * time.Hour)
				closed := mustGet(t, r, tmpl.ID)
				if closed.Status != StatusDone || closed.ArchivedAt == 0 {
					t.Fatalf("expected completed, archived template, got %+v", closed)
				}
				child = mustGet(t, r, o.ChildTaskID)
				if _, err := r.Update(bg, child.ID, child.Revision, Patch{Status: ptr(StatusPending)}); err != nil {
					t.Fatal(err)
				}
			}
			before := mustGet(t, r, tmpl.ID)
			if last := before.RunStats.Last; before.ArchivedAt != 0 || last.State != OccAssigned || last.AdmittedAt != 0 || last.Withdrawn != (notice == NoticeFailed) {
				t.Fatalf("expected a visible, unadmitted assignment with notice %s: %+v, last=%+v", notice, before, last)
			}
			if got := mustNotice(t, r, o.NoticeID).State; got != notice {
				t.Fatalf("notice = %s, want %s", got, notice)
			}
			c.Add(8 * 24 * time.Hour)
			r.ArchiveStaleOnce(bg, nil)
			list, err := r.List(bg, Filter{})
			if err != nil {
				t.Fatal(err)
			}
			if notice == NoticeFailed {
				assertArchivedOnce(t, r, tmpl.ID, before.Revision, c.Now())
				if len(list.Tasks) != 0 {
					t.Fatalf("withdrawn schedule still visible: %+v", list.Tasks)
				}
			} else if got := findByTitle(list.Tasks, tmpl.Title); got.ID != tmpl.ID || got.ArchivedAt != 0 || got.Revision != before.Revision {
				t.Fatalf("waiting to start with notice %s must stay visible: %+v", notice, got)
			}
		})
	}
}

func TestRerouteArchivedFailedOnceMakesItVisibleAgain(t *testing.T) {
	r, c := schedRepo(t, "2026-12-01T10:00:00Z")
	tmpl, o := onceAssigned(t, r, c, DeliverHold)
	if ok, err := r.SetNoticeState(bg, o.NoticeID, NoticeChange{From: []string{NoticePending}, State: NoticeFailed, Reason: "target_missing"}); err != nil || !ok {
		t.Fatalf("fail notice: %v, %v", ok, err)
	}
	failed := mustOcc(t, r, o.ID)
	if failed.State != OccFailed {
		t.Fatalf("run did not fail: %+v", failed)
	}
	c.Add(8 * 24 * time.Hour)
	r.ArchiveStaleOnce(bg, nil)
	archived := mustGet(t, r, tmpl.ID)
	if archived.ArchivedAt == 0 {
		t.Fatal("failed template was not archived")
	}
	if got, err := r.RerouteOccurrence(bg, failed.ID, failed.Revision, dest("s2")); err != nil || got.State != OccAssigned || got.SessionID != "s2" || got.NoticeID == o.NoticeID || got.ChildTaskID != o.ChildTaskID {
		t.Fatalf("reroute = %+v, %v", got, err)
	}
	r.ArchiveStaleOnce(bg, nil)
	list, err := r.List(bg, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	got := findByTitle(list.Tasks, tmpl.Title)
	if got.ID != tmpl.ID || got.ArchivedAt != 0 || got.Revision != archived.Revision+1 {
		t.Fatalf("rerouted template not visible: %+v", got)
	}
	if last := got.RunStats.Last; last.State != OccAssigned || last.AdmittedAt != 0 || last.Withdrawn {
		t.Fatalf("rerouted template not waiting to start: %+v", last)
	}
}
