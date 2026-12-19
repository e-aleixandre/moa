package tasks

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// compat10Tables is how many tables compat 10 adds (stale_work_owners and
// task_stale_work).
const compat10Tables = 2

var staleT0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

type staleFix struct {
	t     *testing.T
	r     *Repo
	at    *atomic.Int64
	db    *sql.DB
	owner StaleOwner
}

func staleClock(r *Repo, start time.Time) *atomic.Int64 {
	at := &atomic.Int64{}
	at.Store(start.UnixMilli())
	r.SetClock(func() time.Time { return time.UnixMilli(at.Load()).UTC() })
	return at
}

func newStale(t *testing.T) *staleFix {
	t.Helper()
	r := newRepo(t)
	f := &staleFix{t: t, r: r, at: staleClock(r, staleT0),
		owner: StaleOwner{ID: "own_a", SessionID: "s-a", ProjectKey: "pa", Hours: 24}}
	if _, err := r.Create(bg, CreateInput{Title: "bootstrap", Place: PlaceYou}); err != nil {
		t.Fatal(err)
	}
	f.db = liveTasksSQL(t, r.Path())
	return f
}

func (f *staleFix) now() int64              { return f.at.Load() }
func (f *staleFix) set(at time.Time)        { f.at.Store(at.UnixMilli()) }
func (f *staleFix) advance(d time.Duration) { f.at.Add(d.Milliseconds()) }

func (f *staleFix) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.db.Exec(q, args...); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
}

func (f *staleFix) int(q string, args ...any) int64 {
	f.t.Helper()
	var n sql.NullInt64
	if err := f.db.QueryRow(q, args...).Scan(&n); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
	return n.Int64
}

// task is o's conversation adding a task to its checklist at the current clock.
func (f *staleFix) task(o StaleOwner, title string) Record {
	f.t.Helper()
	a := actor(o.SessionID, o.ProjectKey)
	a.Owner = true
	at, err := f.r.AgentCreate(bg, a, AgentInput{Title: title})
	if err != nil {
		f.t.Fatal(err)
	}
	rec, err := f.r.Get(bg, at.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return rec
}

// human is the user commenting on a task, its notice delivered at once.
func (f *staleFix) human(id int64, body string) Comment {
	f.t.Helper()
	c, err := f.r.HumanComment(bg, id, body)
	if err != nil {
		f.t.Fatal(err)
	}
	f.exec(`UPDATE task_notifications SET state = 'delivered', delivered_at = created_at WHERE state IN ('pending', 'held', 'sent')`)
	return c
}

func (f *staleFix) owner41() Actor {
	a := actor(f.owner.SessionID, f.owner.ProjectKey)
	a.Owner = true
	return a
}

func (f *staleFix) cands(o StaleOwner) []StaleTask {
	f.t.Helper()
	got, err := f.r.StaleWorkCandidates(bg, o)
	if err != nil {
		f.t.Fatal(err)
	}
	return got
}

func (f *staleFix) candIDs(o StaleOwner) []int64 {
	f.t.Helper()
	var ids []int64
	for _, c := range f.cands(o) {
		ids = append(ids, c.ID)
	}
	return ids
}

func (f *staleFix) reserve(o StaleOwner, batch []StaleTask) bool {
	f.t.Helper()
	ok, err := f.r.ReserveStaleWork(bg, o, batch)
	if err != nil {
		f.t.Fatal(err)
	}
	return ok
}

func (f *staleFix) order(owners ...StaleOwner) []string {
	f.t.Helper()
	got, err := f.r.StaleWorkOrder(bg, owners)
	if err != nil {
		f.t.Fatal(err)
	}
	var keys []string
	for _, o := range got {
		keys = append(keys, o.ProjectKey)
	}
	return keys
}

func (f *staleFix) attempts(id int64) int64 {
	return f.int(`SELECT max(attempts) FROM task_stale_work WHERE task_id = ?`, id)
}

func (f *staleFix) question(session, state, work string) {
	f.t.Helper()
	f.exec(`INSERT INTO questions(id, session_id, origin_tool_call_id, origin_tool, questions_json, state, work, asked_at, updated_at)
		VALUES (?, ?, ?, 'ask_user', '[]', ?, ?, ?, ?)`, fmt.Sprintf("q-%s-%d", session, f.now()), session,
		fmt.Sprintf("call-%d", f.now()), state, work, f.now(), f.now())
}

func (f *staleFix) notice(id int64, recipient, state string, deliveredAt any) {
	f.t.Helper()
	f.exec(`INSERT INTO task_notifications(id, task_id, kind, recipient_session_id, deliver, method, title, body, state,
		created_at, updated_at, delivered_at) VALUES (?, ?, 'comment', ?, 'wake', 'run', 't', 'b', ?, ?, ?, ?)`,
		fmt.Sprintf("tn-%d-%s-%d", id, recipient, f.now()), id, recipient, state, f.now(), f.now(), deliveredAt)
}

// The threshold is strict: exactly N hours since the last activity is not stale.
func TestStaleWorkThresholdIsStrict(t *testing.T) {
	for _, tc := range []struct {
		age  int64
		want int
	}{{86399999, 0}, {86400000, 0}, {86400001, 1}} {
		f := newStale(t)
		rec := f.task(f.owner, "41")
		f.advance(2 * time.Hour)
		f.human(rec.ID, "any news?")
		f.at.Add(tc.age)
		if got := len(f.cands(f.owner)); got != tc.want {
			t.Errorf("age %d: %d candidates, want %d", tc.age, got, tc.want)
		}
	}
}

// Every recorded activity source delays the task by N hours; activity that
// is not attributable to the task or to this owner does not.
func TestStaleWorkActivitySources(t *testing.T) {
	for _, tc := range []struct {
		name    string
		act     func(f *staleFix, id int64)
		refresh bool
	}{
		{"update", func(f *staleFix, id int64) {
			f.exec(`UPDATE tasks SET description = 'x', updated_at = ? WHERE id = ?`, f.now(), id)
		}, true},
		{"session comment", func(f *staleFix, id int64) {
			if _, err := f.r.AgentComment(bg, f.owner41(), id, "still on it"); err != nil {
				f.t.Fatal(err)
			}
		}, true},
		{"link", func(f *staleFix, id int64) {
			f.exec(`INSERT INTO task_execution_links(task_id, session_id, linked_at) VALUES (?, 's-c', ?)`, id, f.now())
		}, true},
		{"stop", func(f *staleFix, id int64) {
			f.exec(`INSERT INTO task_execution_links(task_id, session_id, linked_at, started_at, stopped_at) VALUES (?, 's-c', 1, 2, ?)`, id, f.now())
		}, true},
		{"blocker done", func(f *staleFix, id int64) {
			b := note(f.t, f.r, "blocker")
			f.exec(`UPDATE tasks SET status = 'done', completed_at = ? WHERE id = ?`, f.now(), b.ID)
			f.exec(`INSERT INTO task_dependencies(task_id, waits_for_id) VALUES (?, ?)`, id, b.ID)
		}, true},
		{"notice delivered to owner", func(f *staleFix, id int64) { f.notice(id, "s-a", "delivered", f.now()) }, true},
		{"notice delivered to someone else", func(f *staleFix, id int64) { f.notice(id, "s-other", "delivered", f.now()) }, false},
		{"failed notice", func(f *staleFix, id int64) { f.notice(id, "s-a", "failed", nil) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStale(t)
			rec := f.task(f.owner, "41")
			f.advance(30 * time.Hour)
			tc.act(f, rec.ID)
			f.advance(18 * time.Hour) // 48 h after creation, 18 h after the act
			if got, want := len(f.cands(f.owner)), map[bool]int{true: 0, false: 1}[tc.refresh]; got != want {
				t.Fatalf("at +48h: %d candidates, want %d", got, want)
			}
			f.advance(6*time.Hour + time.Millisecond)
			if got := len(f.cands(f.owner)); got != 1 {
				t.Fatalf("24 h after the act: %d candidates, want 1", got)
			}
		})
	}
}

// Anything that is not a plain open task of this owner's checklist, or that
// already waits on something, is left out.
func TestStaleWorkVetoes(t *testing.T) {
	other := StaleOwner{ID: "own_b", SessionID: "s-b", ProjectKey: "pb", Hours: 24}
	for _, tc := range []struct {
		name string
		make func(f *staleFix) // creates or alters the only candidate
		veto bool
	}{
		{"control", func(f *staleFix) { f.task(f.owner, "41") }, false},
		{"done", func(f *staleFix) {
			id := f.task(f.owner, "41").ID
			f.exec(`UPDATE tasks SET status = 'done', completed_at = 1 WHERE id = ?`, id)
		}, true},
		{"archived", func(f *staleFix) {
			f.exec(`UPDATE tasks SET archived_at = 1 WHERE id = ?`, f.task(f.owner, "41").ID)
		}, true},
		{"backlog", func(f *staleFix) { backlog(f.t, f.r, "idea", f.owner.ProjectKey) }, true},
		{"private note", func(f *staleFix) { note(f.t, f.r, "mine") }, true},
		{"request", func(f *staleFix) {
			mustCreate(f.t, f.r, CreateInput{Title: "ask", Place: PlaceYou, RequesterSessionID: f.owner.SessionID, ProjectKey: f.owner.ProjectKey})
		}, true},
		{"child checklist", func(f *staleFix) {
			f.task(StaleOwner{SessionID: "s-child", ProjectKey: f.owner.ProjectKey}, "child")
		}, true},
		{"other project", func(f *staleFix) {
			f.task(StaleOwner{SessionID: f.owner.SessionID, ProjectKey: "elsewhere"}, "41")
		}, true},
		{"other owner", func(f *staleFix) { f.task(other, "41") }, true},
		{"paused repeat template", func(f *staleFix) {
			f.exec(`INSERT INTO task_schedules(task_id, when_json, tz, target_json, enabled) VALUES (?, '{"kind":"repeat"}', 'UTC', '{"kind":"owner","id":"own_a"}', 0)`,
				f.task(f.owner, "41").ID)
		}, true},
		{"run of a deleted template", func(f *staleFix) {
			f.exec(`INSERT INTO task_occurrences(schedule_task_id, due_at, definition_revision, spec_json, trigger, observed_at, state, child_task_id, created_at, updated_at)
				VALUES (9999, 1, 1, '{}', 'timer', 1, 'ready', ?, 1, 1)`, f.task(f.owner, "41").ID)
		}, true},
		{"open private dependency", func(f *staleFix) {
			f.exec(`INSERT INTO task_dependencies(task_id, waits_for_id) VALUES (?, ?)`, f.task(f.owner, "41").ID, note(f.t, f.r, "secret").ID)
		}, true},
		{"done dependency long ago", func(f *staleFix) {
			b := note(f.t, f.r, "secret")
			f.exec(`UPDATE tasks SET status = 'done', completed_at = 1 WHERE id = ?`, b.ID)
			f.exec(`INSERT INTO task_dependencies(task_id, waits_for_id) VALUES (?, ?)`, f.task(f.owner, "41").ID, b.ID)
		}, false},
		{"held notice", func(f *staleFix) { f.notice(f.task(f.owner, "41").ID, "s-a", "held", nil) }, true},
		{"pending notice", func(f *staleFix) { f.notice(f.task(f.owner, "41").ID, "s-a", "pending", nil) }, true},
		{"sent notice", func(f *staleFix) { f.notice(f.task(f.owner, "41").ID, "s-a", "sent", nil) }, true},
		{"held notice for someone else", func(f *staleFix) { f.notice(f.task(f.owner, "41").ID, "s-x", "held", nil) }, false},
		{"handoff awaiting permission", func(f *staleFix) { f.handoff(f.task(f.owner, "41").ID, "awaiting_permission", "own_a", "s-a", "") }, true},
		{"handoff to another owner", func(f *staleFix) { f.handoff(f.task(f.owner, "41").ID, "sent", "own_z", "s-a", "") }, true},
		{"handoff to another session", func(f *staleFix) { f.handoff(f.task(f.owner, "41").ID, "sent", "own_a", "s-z", "") }, true},
		{"handoff with outcome", func(f *staleFix) { f.handoff(f.task(f.owner, "41").ID, "sent", "own_a", "s-a", "done") }, true},
		{"handoff sent here", func(f *staleFix) { f.handoff(f.task(f.owner, "41").ID, "sent", "own_a", "s-a", "") }, false},
		{"owner open question", func(f *staleFix) { f.task(f.owner, "41"); f.question("s-a", "open", "") }, true},
		{"owner work due", func(f *staleFix) { f.task(f.owner, "41"); f.question("s-a", "answered", "due") }, true},
		{"owner question settled", func(f *staleFix) { f.task(f.owner, "41"); f.question("s-a", "answered", "done") }, false},
		{"executor open question", func(f *staleFix) { f.link(f.task(f.owner, "41").ID, "s-c", 2, 3); f.question("s-c", "open", "") }, true},
		{"executor work due", func(f *staleFix) { f.link(f.task(f.owner, "41").ID, "s-c", 2, 3); f.question("s-c", "answered", "due") }, true},
		{"third session question", func(f *staleFix) { f.link(f.task(f.owner, "41").ID, "s-c", 2, 3); f.question("s-x", "open", "") }, false},
		{"owner being deleted", func(f *staleFix) {
			f.task(f.owner, "41")
			f.exec(`INSERT INTO session_discards(session_id, created_at) VALUES ('s-a', 1)`)
		}, true},
		{"executor being deleted", func(f *staleFix) {
			f.link(f.task(f.owner, "41").ID, "s-c", 2, 3)
			f.exec(`INSERT INTO session_discards(session_id, created_at) VALUES ('s-c', 1)`)
		}, true},
		{"executor never started", func(f *staleFix) { f.link(f.task(f.owner, "41").ID, "s-c", nil, nil) }, false},
		{"executor stopped", func(f *staleFix) { f.link(f.task(f.owner, "41").ID, "s-c", 2, 3) }, false},
		{"executor started, stop not settled", func(f *staleFix) { f.link(f.task(f.owner, "41").ID, "s-c", 2, nil) }, true},
		{"next run aimed at the executor", func(f *staleFix) {
			f.link(f.task(f.owner, "41").ID, "s-c", 2, 3)
			f.schedule(`{"kind":"session","id":"s-c"}`, 1, f.now()+time.Hour.Milliseconds())
		}, true},
		{"paused run aimed at the executor", func(f *staleFix) {
			f.link(f.task(f.owner, "41").ID, "s-c", 2, 3)
			f.schedule(`{"kind":"session","id":"s-c"}`, 0, f.now()+time.Hour.Milliseconds())
		}, false},
		{"routine aimed at the owner", func(f *staleFix) {
			f.link(f.task(f.owner, "41").ID, "s-c", 2, 3)
			f.schedule(`{"kind":"owner","id":"own_a"}`, 1, f.now()+time.Hour.Milliseconds())
		}, false},
		{"future activity", func(f *staleFix) {
			id := f.task(f.owner, "41").ID
			f.exec(`INSERT INTO task_comments(task_id, author_kind, body, created_at) VALUES (?, 'session', 'x', ?)`, id, f.now()+100*time.Hour.Milliseconds())
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStale(t)
			tc.make(f)
			f.advance(48 * time.Hour)
			got := len(f.cands(f.owner))
			if tc.veto && got != 0 || !tc.veto && got != 1 {
				t.Fatalf("%d candidates, veto=%v", got, tc.veto)
			}
		})
	}
}

func (f *staleFix) handoff(id int64, state, toOwner, toSession, outcome string) {
	f.t.Helper()
	var oc any
	if outcome != "" {
		oc = outcome
	}
	f.exec(`INSERT INTO task_handoffs(task_id, from_owner_id, from_owner_name, from_session_id, to_owner_id, to_owner_name, to_session_id,
		state, outcome, created_at, updated_at) VALUES (?, 'own_x', 'X', 's-x', ?, 'A', ?, ?, ?, 1, 1)`, id, toOwner, toSession, state, oc)
}

func (f *staleFix) link(id int64, session string, started, stopped any) {
	f.t.Helper()
	f.exec(`INSERT INTO task_execution_links(task_id, session_id, linked_at, started_at, stopped_at) VALUES (?, ?, 1, ?, ?)`,
		id, session, started, stopped)
}

func (f *staleFix) schedule(target string, enabled int, due int64) {
	f.t.Helper()
	tpl := note(f.t, f.r, "routine")
	f.exec(`INSERT INTO task_schedules(task_id, when_json, tz, target_json, enabled, next_due_at) VALUES (?, '{"kind":"repeat"}', 'UTC', ?, ?, ?)`,
		tpl.ID, target, enabled, due)
}

// A dependency closed an hour ago restarts the age from its completion.
func TestStaleWorkClosedDependencyWaitsAgain(t *testing.T) {
	f := newStale(t)
	rec := f.task(f.owner, "41")
	b := f.task(f.owner, "blocker")
	f.exec(`INSERT INTO task_dependencies(task_id, waits_for_id) VALUES (?, ?)`, rec.ID, b.ID)
	f.advance(48 * time.Hour)
	if ids := f.candIDs(f.owner); !reflect.DeepEqual(ids, []int64{b.ID}) {
		t.Fatalf("with the blocker open: %v, want only the blocker", ids)
	}
	f.exec(`UPDATE tasks SET status = 'done', completed_at = ? WHERE id = ?`, f.now()-time.Hour.Milliseconds(), b.ID)
	if ids := f.candIDs(f.owner); len(ids) != 0 {
		t.Fatalf("closed an hour ago: %v", ids)
	}
	f.advance(23*time.Hour + time.Millisecond)
	if ids := f.candIDs(f.owner); !reflect.DeepEqual(ids, []int64{rec.ID}) {
		t.Fatalf("24 h after the close: %v", ids)
	}
}

// A task sent between owners is the recipient's, once its notice is delivered.
func TestStaleWorkHandoffOnlyRemindsRecipient(t *testing.T) {
	f := newStale(t)
	from, to := testOwners()
	rec := mustSend(t, f.r, from, to, true)
	sender := StaleOwner{ID: from.ID, SessionID: from.SessionID, ProjectKey: from.ProjectKey, Hours: 24}
	recipient := StaleOwner{ID: to.ID, SessionID: to.SessionID, ProjectKey: to.ProjectKey, Hours: 24}
	f.advance(48 * time.Hour)
	if ids := f.candIDs(recipient); len(ids) != 0 {
		t.Fatalf("undelivered handoff notice: %v", ids)
	}
	f.exec(`UPDATE task_notifications SET state = 'delivered', delivered_at = ? WHERE task_id = ?`, staleT0.UnixMilli()+1, rec.ID)
	if ids := f.candIDs(recipient); !reflect.DeepEqual(ids, []int64{rec.ID}) {
		t.Fatalf("recipient: %v", ids)
	}
	if ids := f.candIDs(sender); len(ids) != 0 {
		t.Fatalf("sender: %v", ids)
	}
	impostor := recipient
	impostor.ID = "own_other"
	if ids := f.candIDs(impostor); len(ids) != 0 {
		t.Fatalf("recreated owner inherited the handoff: %v", ids)
	}
}

// Fewest reminders first, then longest silent, then lowest ID; all of them,
// with no limit, so a fourth task the caller skips is never starved.
func TestStaleWorkCandidateOrder(t *testing.T) {
	f := newStale(t)
	a := f.task(f.owner, "a")
	b := f.task(f.owner, "b")
	f.advance(time.Hour)
	c := f.task(f.owner, "c")
	f.advance(-2 * time.Hour)
	d := f.task(f.owner, "d") // older activity than a and b
	f.exec(`INSERT INTO task_stale_work(task_id, last_at, attempts, human_id) VALUES (?, 1, 1, 0)`, d.ID)
	f.set(staleT0.Add(30 * 24 * time.Hour))
	got := f.cands(f.owner)
	var ids []int64
	for _, t := range got {
		ids = append(ids, t.ID)
	}
	if want := []int64{a.ID, b.ID, c.ID, d.ID}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("order %v, want %v", ids, want)
	}
	if got[3].Used != 1 || got[0].Used != 0 {
		t.Fatalf("used: %+v", got)
	}
}

// Reserving writes the two budget tables and nothing a watcher or a task
// reader would see.
func TestStaleWorkReserveSpendsBudgetOnly(t *testing.T) {
	f := newStale(t)
	rec := f.task(f.owner, "41")
	f.human(rec.ID, "please")
	f.advance(48 * time.Hour)
	batch := f.cands(f.owner)
	if len(batch) != 1 || batch[0].HumanID == 0 {
		t.Fatalf("batch %+v", batch)
	}
	before := reviewFullDump(t, f.r.Path())
	if !f.reserve(f.owner, batch) {
		t.Fatal("not reserved")
	}
	after := reviewFullDump(t, f.r.Path())
	for table, want := range before {
		if table != "task_stale_work" && table != "stale_work_owners" && after[table] != want {
			t.Errorf("reserving changed %s", table)
		}
	}
	if got := f.int(`SELECT count(*) FROM task_stale_work WHERE task_id = ? AND last_at = ? AND attempts = 1 AND human_id = ?`,
		rec.ID, f.now(), batch[0].HumanID); got != 1 {
		t.Fatal("task budget row not written")
	}
	if got := f.int(`SELECT last_at FROM stale_work_owners WHERE project_key = 'pa'`); got != f.now() {
		t.Fatalf("project last_at=%d", got)
	}
	if ok, err := f.r.CheckStaleWork(bg, f.owner, batch); err != nil || !ok {
		t.Fatalf("check after commit: %v %v", ok, err)
	}
	if ids := f.candIDs(f.owner); len(ids) != 0 {
		t.Fatalf("spent task still a candidate: %v", ids)
	}
	if f.reserve(f.owner, batch) {
		t.Fatal("reserved twice")
	}
	if got := f.attempts(rec.ID); got != 1 {
		t.Fatalf("attempts=%d", got)
	}
}

// Anything that moves between the read and the reservation cancels the whole
// batch and writes nothing.
func TestStaleWorkReserveRevalidates(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(f *staleFix, ids []int64)
	}{
		{"closed", func(f *staleFix, ids []int64) {
			f.exec(`UPDATE tasks SET status = 'done', completed_at = ? WHERE id = ?`, f.now(), ids[1])
		}},
		{"comment", func(f *staleFix, ids []int64) {
			if _, err := f.r.AgentComment(bg, f.owner41(), ids[0], "on it"); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"executor changed", func(f *staleFix, ids []int64) {
			if _, err := f.r.LinkExecution(bg, f.owner41(), ids[1], "s-other"); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"owner question", func(f *staleFix, ids []int64) { f.question("s-a", "open", "") }},
		{"revision bumped behind the clock", func(f *staleFix, ids []int64) {
			f.exec(`UPDATE tasks SET revision = revision + 1 WHERE id = ?`, ids[0])
		}},
		{"budget spent elsewhere", func(f *staleFix, ids []int64) {
			f.exec(`INSERT INTO task_stale_work(task_id, last_at, attempts, human_id) VALUES (?, 1, 1, 0)`, ids[1])
		}},
		{"human comment", func(f *staleFix, ids []int64) {
			f.human(ids[0], "wait")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStale(t)
			a := f.task(f.owner, "a")
			b := f.task(f.owner, "b")
			if _, err := f.r.LinkExecution(bg, f.owner41(), b.ID, "s-c"); err != nil {
				t.Fatal(err)
			}
			f.advance(48 * time.Hour)
			batch := f.cands(f.owner)
			if len(batch) != 2 {
				t.Fatalf("batch %+v", batch)
			}
			tc.change(f, []int64{a.ID, b.ID})
			if f.reserve(f.owner, batch) {
				t.Fatal("reserved a batch that moved")
			}
			if n := f.int(`SELECT count(*) FROM stale_work_owners`); n != 0 {
				t.Fatal("project charged")
			}
			if n := f.int(`SELECT count(*) FROM task_stale_work WHERE task_id IN (?, ?) AND last_at <> 1`, a.ID, b.ID); n != 0 {
				t.Fatal("task charged")
			}
		})
	}
}

func TestStaleWorkRejectsBadInput(t *testing.T) {
	f := newStale(t)
	rec := f.task(f.owner, "41")
	f.advance(48 * time.Hour)
	one := f.cands(f.owner)
	for name, batch := range map[string][]StaleTask{
		"empty":    nil,
		"four":     {{ID: 1}, {ID: 2}, {ID: 3}, {ID: 4}},
		"repeated": {one[0], one[0]},
		"zero id":  {{ID: 0}},
	} {
		if _, err := f.r.ReserveStaleWork(bg, f.owner, batch); err == nil {
			t.Errorf("%s batch reserved", name)
		}
		if _, err := f.r.CheckStaleWork(bg, f.owner, batch); err == nil {
			t.Errorf("%s batch checked", name)
		}
	}
	for name, o := range map[string]StaleOwner{
		"zero hours":     {ID: "own_a", SessionID: "s-a", ProjectKey: "pa"},
		"negative hours": {ID: "own_a", SessionID: "s-a", ProjectKey: "pa", Hours: -1},
		"huge hours":     {ID: "own_a", SessionID: "s-a", ProjectKey: "pa", Hours: 1 << 50},
		"no id":          {SessionID: "s-a", ProjectKey: "pa", Hours: 24},
		"no session":     {ID: "own_a", ProjectKey: "pa", Hours: 24},
		"no project":     {ID: "own_a", SessionID: "s-a", Hours: 24},
	} {
		if _, err := f.r.StaleWorkCandidates(bg, o); err == nil {
			t.Errorf("%s: candidates", name)
		}
		if _, err := f.r.ReserveStaleWork(bg, o, one); err == nil {
			t.Errorf("%s: reserved", name)
		}
		if got := f.order(o); len(got) != 0 {
			t.Errorf("%s: ordered", name)
		}
	}
	// A batch with a task that is not a candidate is refused whole.
	other := f.task(f.owner, "fresh")
	if f.reserve(f.owner, append(one, StaleTask{ID: other.ID})) {
		t.Fatal("reserved a batch with a fresh task")
	}
	if f.attempts(rec.ID) != 0 {
		t.Fatal("charged the stale task of a refused batch")
	}
}

// After the commit only the predicates matter: the spent budget does not make
// the batch look invalid, a concurrent change does.
func TestStaleWorkCheckAfterCommit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(f *staleFix, id int64)
		want   bool
	}{
		{"nothing", func(*staleFix, int64) {}, true},
		{"comment", func(f *staleFix, id int64) {
			if _, err := f.r.AgentComment(bg, f.owner41(), id, "x"); err != nil {
				f.t.Fatal(err)
			}
		}, false},
		{"owner question", func(f *staleFix, _ int64) { f.question("s-a", "open", "") }, false},
		{"executor started", func(f *staleFix, _ int64) {
			f.exec(`UPDATE task_execution_links SET started_at = ?, stopped_at = NULL`, f.now())
		}, false},
		{"closed", func(f *staleFix, id int64) {
			f.exec(`UPDATE tasks SET status = 'done', completed_at = 1 WHERE id = ?`, id)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStale(t)
			rec := f.task(f.owner, "41")
			if _, err := f.r.LinkExecution(bg, f.owner41(), rec.ID, "s-c"); err != nil {
				t.Fatal(err)
			}
			f.advance(48 * time.Hour)
			batch := f.cands(f.owner)
			if !f.reserve(f.owner, batch) {
				t.Fatal("not reserved")
			}
			tc.change(f, rec.ID)
			if ok, err := f.r.CheckStaleWork(bg, f.owner, batch); err != nil || ok != tc.want {
				t.Fatalf("check=%v err=%v, want %v", ok, err, tc.want)
			}
			if f.attempts(rec.ID) != 1 {
				t.Fatal("check gave the reservation back")
			}
		})
	}
}

// Two attempts at least 72 h apart; then silence that nothing but a new human
// comment ends.
func TestStaleWorkAttemptsAndHumanRearm(t *testing.T) {
	f := newStale(t)
	rec := f.task(f.owner, "41")
	f.advance(48 * time.Hour)
	if !f.reserve(f.owner, f.cands(f.owner)) {
		t.Fatal("first not reserved")
	}
	f.advance(72*time.Hour - time.Millisecond)
	if ids := f.candIDs(f.owner); len(ids) != 0 {
		t.Fatalf("retry before 72 h: %v", ids)
	}
	f.advance(time.Millisecond)
	batch := f.cands(f.owner)
	if len(batch) != 1 || batch[0].Used != 1 || !f.reserve(f.owner, batch) {
		t.Fatalf("second attempt: %+v", batch)
	}
	if f.attempts(rec.ID) != 2 {
		t.Fatal("second attempt not counted")
	}
	// What the owner does by itself never buys a third reminder.
	f.advance(time.Hour)
	if _, err := f.r.AgentComment(bg, f.owner41(), rec.ID, "looked at it"); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE tasks SET status = 'in_progress', updated_at = ?, revision = revision + 1 WHERE id = ?`, f.now(), rec.ID)
	if _, err := f.r.LinkExecution(bg, f.owner41(), rec.ID, "s-c"); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE task_execution_links SET started_at = ?, stopped_at = ? WHERE task_id = ?`, f.now(), f.now()+1, rec.ID)
	for i := 0; i < 14; i++ {
		f.advance(24 * time.Hour)
		if ids := f.candIDs(f.owner); len(ids) != 0 {
			t.Fatalf("day %d: a third reminder: %v", i, ids)
		}
	}
	c := f.human(rec.ID, "what about this one?")
	f.advance(24 * time.Hour)
	if ids := f.candIDs(f.owner); len(ids) != 0 {
		t.Fatalf("rearmed before 24 h of silence: %v", ids)
	}
	f.advance(time.Millisecond)
	batch = f.cands(f.owner)
	if len(batch) != 1 || batch[0].Used != 0 || batch[0].HumanID != c.ID || !f.reserve(f.owner, batch) {
		t.Fatalf("after the human comment: %+v", batch)
	}
	if f.attempts(rec.ID) != 1 || f.int(`SELECT human_id FROM task_stale_work WHERE task_id = ?`, rec.ID) != c.ID {
		t.Fatal("rearm not stored with the new human id")
	}
	// A stored human id ahead of the thread is incoherent: abstain.
	f.exec(`UPDATE task_stale_work SET human_id = ?, last_at = 1 WHERE task_id = ?`, c.ID+100, rec.ID)
	if ids := f.candIDs(f.owner); len(ids) != 0 {
		t.Fatalf("human id went back and the task qualified: %v", ids)
	}
}

// A clock that goes back waits instead of spending again.
func TestStaleWorkClockBackwardsWaits(t *testing.T) {
	f := newStale(t)
	f.task(f.owner, "41")
	f.task(f.owner, "42")
	f.advance(10 * 24 * time.Hour)
	batch := f.cands(f.owner)
	if !f.reserve(f.owner, batch[:1]) {
		t.Fatal("not reserved")
	}
	f.advance(-time.Hour)
	if got := f.order(f.owner); len(got) != 0 {
		t.Fatalf("order after the clock went back: %v", got)
	}
	if f.reserve(f.owner, batch[1:]) {
		t.Fatal("reserved with the clock behind the last reservation")
	}
	if ids := f.candIDs(f.owner); len(ids) != 1 || ids[0] != batch[1].ID {
		t.Fatalf("candidates %v", ids)
	}
}

// Installation 6 h, project 24 h, in the order least recently reminded first.
func TestStaleWorkOrderAppliesCooldowns(t *testing.T) {
	f := newStale(t)
	a := f.owner
	b := StaleOwner{ID: "own_b", SessionID: "s-b", ProjectKey: "pb", Hours: 24}
	c := StaleOwner{ID: "own_c", SessionID: "s-c", ProjectKey: "pc", Hours: 48}
	if got := f.order(c, b, a); !reflect.DeepEqual(got, []string{"pa", "pb", "pc"}) {
		t.Fatalf("initial order %v", got)
	}
	dupe := StaleOwner{ID: "own_d", SessionID: "s-d", ProjectKey: "pb", Hours: 24}
	if got := f.order(a, b, dupe); !reflect.DeepEqual(got, []string{"pa"}) {
		t.Fatalf("two owners on one project: %v", got)
	}
	sameSession := StaleOwner{ID: "own_e", SessionID: "s-a", ProjectKey: "pe", Hours: 24}
	if got := f.order(a, b, sameSession); !reflect.DeepEqual(got, []string{"pb"}) {
		t.Fatalf("two owners on one session: %v", got)
	}
	f.task(a, "41")
	f.task(b, "42")
	f.advance(48 * time.Hour)
	if !f.reserve(a, f.cands(a)) {
		t.Fatal("a not reserved")
	}
	at := f.now()
	f.advance(6*time.Hour - time.Millisecond)
	if got := f.order(a, b, c); len(got) != 0 {
		t.Fatalf("inside the global cooldown: %v", got)
	}
	if f.reserve(b, f.cands(b)) {
		t.Fatal("b reserved inside the global cooldown")
	}
	f.advance(time.Millisecond)
	if got := f.order(a, b, c); !reflect.DeepEqual(got, []string{"pb", "pc"}) {
		t.Fatalf("after 6 h: %v", got)
	}
	f.set(time.UnixMilli(at).Add(24 * time.Hour))
	if got := f.order(a, b, c); !reflect.DeepEqual(got, []string{"pb", "pc", "pa"}) {
		t.Fatalf("after 24 h: %v", got)
	}
}

// Deleting the reminded task drops its row but not the cooldowns, and they
// survive reopening the database.
func TestStaleWorkCooldownsSurviveDeleteAndReopen(t *testing.T) {
	f := newStale(t)
	a := f.owner
	b := StaleOwner{ID: "own_b", SessionID: "s-b", ProjectKey: "pb", Hours: 24}
	rec := f.task(a, "41")
	f.task(a, "43")
	f.task(b, "42")
	f.advance(48 * time.Hour)
	all := f.cands(a)
	if !f.reserve(a, all[:1]) || all[0].ID != rec.ID {
		t.Fatal("not reserved")
	}
	at := f.now()
	cur, err := f.r.Get(bg, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.r.Delete(bg, rec.ID, cur.Revision, DeliverHold); err != nil {
		t.Fatal(err)
	}
	if f.int(`SELECT count(*) FROM task_stale_work`) != 0 || f.int(`SELECT count(*) FROM stale_work_owners`) != 1 {
		t.Fatal("delete must drop the task row and keep the project row")
	}
	path := f.r.Path()
	_ = f.r.Close()
	f.r = openRepo(t, path)
	f.at = staleClock(f.r, time.UnixMilli(at).Add(5*time.Hour))
	if got := f.order(a, b); len(got) != 0 {
		t.Fatalf("+5h after reopening: %v", got)
	}
	if f.reserve(b, f.cands(b)) {
		t.Fatal("b reserved at +5h")
	}
	f.set(time.UnixMilli(at).Add(6 * time.Hour))
	if got := f.order(a, b); !reflect.DeepEqual(got, []string{"pb"}) {
		t.Fatalf("+6h: %v", got)
	}
	if f.reserve(a, f.cands(a)) {
		t.Fatal("a reserved inside its project cooldown")
	}
	f.set(time.UnixMilli(at).Add(24 * time.Hour))
	if got := f.order(a, b); !reflect.DeepEqual(got, []string{"pb", "pa"}) {
		t.Fatalf("+24h: %v", got)
	}
	if !f.reserve(a, f.cands(a)) {
		t.Fatal("a not reserved at +24h")
	}
}

// Two processes racing for the same batch: one reservation, one sender.
func TestStaleWorkConcurrentReserveLinearizes(t *testing.T) {
	f := newStale(t)
	rec := f.task(f.owner, "41")
	f.advance(48 * time.Hour)
	other := openRepo(t, f.r.Path())
	other.SetClock(func() time.Time { return time.UnixMilli(f.at.Load()).UTC() })
	b1 := f.cands(f.owner)
	b2, err := other.StaleWorkCandidates(bg, f.owner)
	if err != nil || !reflect.DeepEqual(b1, b2) {
		t.Fatalf("readers disagree: %+v %+v %v", b1, b2, err)
	}
	taskRev := f.int(`SELECT revision FROM tasks WHERE id = ?`, rec.ID)
	updated := f.int(`SELECT updated_at FROM tasks WHERE id = ?`, rec.ID)
	metaRev := f.int(`SELECT revision FROM tasks_meta`)
	var wg sync.WaitGroup
	results := make([]bool, 2)
	errs := make([]error, 2)
	start := make(chan struct{})
	for i, r := range []*Repo{f.r, other} {
		wg.Add(1)
		go func(i int, r *Repo, batch []StaleTask) {
			defer wg.Done()
			<-start
			results[i], errs[i] = r.ReserveStaleWork(bg, f.owner, batch)
		}(i, r, [][]StaleTask{b1, b2}[i])
	}
	close(start)
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatal(errors.Join(errs...))
	}
	if results[0] == results[1] {
		t.Fatalf("results %v, want exactly one reservation", results)
	}
	if f.attempts(rec.ID) != 1 || f.int(`SELECT count(*) FROM stale_work_owners WHERE last_at = ?`, f.now()) != 1 {
		t.Fatal("budget rows")
	}
	if f.int(`SELECT revision FROM tasks WHERE id = ?`, rec.ID) != taskRev ||
		f.int(`SELECT updated_at FROM tasks WHERE id = ?`, rec.ID) != updated ||
		f.int(`SELECT revision FROM tasks_meta`) != metaRev {
		t.Fatal("reserving moved a task or the global revision")
	}
}

// 18 projects with 4 old tasks each, enabled at once: one batch of 3 every
// 6 h on the first day, each from a different project in key order. Over 21
// days each task is reminded exactly twice and then nothing more.
func TestStaleWorkMassActivationIsBounded(t *testing.T) {
	f := newStale(t)
	var owners []StaleOwner
	for i := 0; i < 18; i++ {
		o := StaleOwner{ID: fmt.Sprintf("own_%02d", i), SessionID: fmt.Sprintf("s-%02d", i), ProjectKey: fmt.Sprintf("p%02d", i), Hours: 24}
		owners = append(owners, o)
		for j := 0; j < 4; j++ {
			f.task(o, fmt.Sprintf("old %d", j))
		}
	}
	start := staleT0.Add(37 * 24 * time.Hour)
	type lot struct {
		at      time.Duration
		project string
		ids     []int64
	}
	var lots []lot
	tick := func(at time.Duration) {
		f.set(start.Add(at))
		order, err := f.r.StaleWorkOrder(bg, owners)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range order {
			batch := f.cands(o)
			if len(batch) == 0 {
				continue
			}
			if len(batch) > StaleWorkBatchMax {
				batch = batch[:StaleWorkBatchMax]
			}
			if f.reserve(o, batch) {
				var ids []int64
				for _, b := range batch {
					ids = append(ids, b.ID)
				}
				lots = append(lots, lot{at, o.ProjectKey, ids})
				return
			}
		}
	}
	// The caller's 30 min of grace, then ticks every 5 min for a day.
	for at := 30 * time.Minute; at < 24*time.Hour+30*time.Minute; at += 5 * time.Minute {
		tick(at)
	}
	var gotAt []time.Duration
	for i, l := range lots {
		gotAt = append(gotAt, l.at)
		if len(l.ids) != 3 || l.project != owners[i].ProjectKey {
			t.Fatalf("lot %d: %+v", i, l)
		}
	}
	if want := []time.Duration{30 * time.Minute, 390 * time.Minute, 750 * time.Minute, 1110 * time.Minute}; !reflect.DeepEqual(gotAt, want) {
		t.Fatalf("first-day lots at %v, want %v", gotAt, want)
	}
	if n := f.int(`SELECT count(*) FROM task_stale_work`); n != 12 {
		t.Fatalf("%d tasks charged on the first day, want 12", n)
	}
	for at := 25 * time.Hour; at <= 21*24*time.Hour; at += time.Hour {
		tick(at)
	}
	inclusions := map[int64]int{}
	total := 0
	for _, l := range lots {
		for _, id := range l.ids {
			inclusions[id]++
			total++
		}
	}
	if len(inclusions) != 72 || total != 144 || len(lots) != 54 {
		t.Fatalf("%d tasks, %d inclusions, %d lots; want 72, 144, 54", len(inclusions), total, len(lots))
	}
	for id, n := range inclusions {
		if n != 2 {
			t.Fatalf("task %d reminded %d times", id, n)
		}
	}
	for i := 1; i < len(lots); i++ {
		if lots[i].at-lots[i-1].at < 6*time.Hour {
			t.Fatalf("lots %d and %d %v apart", i-1, i, lots[i].at-lots[i-1].at)
		}
	}
}

// Compat 10 adds two empty tables to a compat 9 database, after a backup of
// it, and a compat 9 binary keeps writing it.
func TestStaleWorkCompat10Migration(t *testing.T) {
	p := filepath.Join(t.TempDir(), DatabaseName)
	db := liveTasksSQL(t, p)
	if tooNew, err := migrateWith(db, "", migrations, compatMigrations[:9]); err != nil || tooNew {
		t.Fatalf("compat9 fixture: %v %v", tooNew, err)
	}
	if _, err := db.Exec(`INSERT INTO tasks(title, status, place, project_key, assignee_session_id, created_at, updated_at)
		VALUES ('kept', 'pending', 'agent', 'pa', 's-a', 1000, 1000)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	before := reviewFullDump(t, p)
	r := openRepo(t, p)
	if _, err := r.Revision(bg); err != nil {
		t.Fatal(err)
	}
	if v := compatVersion(t, p); v != 10 || v != len(compatMigrations) {
		t.Fatalf("compat=%d", v)
	}
	if v := pragmaInt(t, p, "PRAGMA user_version"); v != len(migrations) {
		t.Fatalf("user_version=%d", v)
	}
	after := reviewFullDump(t, p)
	for table, want := range before {
		if table != "tasks_compat" && after[table] != want {
			t.Errorf("compat10 changed %s", table)
		}
	}
	if len(after) != len(before)+compat10Tables || after["stale_work_owners"] == "" || after["task_stale_work"] == "" {
		t.Fatalf("tables %d -> %d", len(before), len(after))
	}
	for _, table := range []string{"stale_work_owners", "task_stale_work"} {
		if n := pragmaInt(t, p, "SELECT count(*) FROM "+table); n != 0 {
			t.Fatalf("%s seeded with %d rows", table, n)
		}
	}
	if got := reviewFullDump(t, p+".pre-compat10.bak"); !reflect.DeepEqual(got, before) {
		t.Fatal("backup is not the complete compat9 database")
	}
	_ = r.Close()

	old := liveTasksSQL(t, p)
	if tooNew, err := migrateWith(old, p, migrations, compatMigrations[:9]); err != nil || tooNew {
		t.Fatalf("compat9 binary rejected compat10: %v %v", tooNew, err)
	}
	if _, err := old.Exec(`INSERT INTO tasks(title, status, place, created_at, updated_at) VALUES ('old', 'pending', 'you', 2000, 2000)`); err != nil {
		t.Fatalf("compat9 binary cannot write tasks: %v", err)
	}
	if v := compatVersion(t, p); v != 10 {
		t.Fatalf("old binary rewrote compat level to %d", v)
	}
	// The CHECKs hold the budget to what the design allows.
	for _, q := range []string{
		`INSERT INTO task_stale_work(task_id, last_at, attempts, human_id) VALUES (1, 1, 3, 0)`,
		`INSERT INTO task_stale_work(task_id, last_at, attempts, human_id) VALUES (1, 0, 1, 0)`,
		`INSERT INTO task_stale_work(task_id, last_at, attempts, human_id) VALUES (1, 1, 1, -1)`,
		`INSERT INTO stale_work_owners(project_key, last_at) VALUES ('pa', 0)`,
	} {
		if _, err := old.Exec(q); err == nil {
			t.Errorf("accepted %s", q)
		}
	}
}

// A database this binary cannot vouch for answers with an error, never with
// an empty budget; a missing one has no tasks and is not created.
func TestStaleWorkRefusesUnvouchedDatabase(t *testing.T) {
	o := StaleOwner{ID: "own_a", SessionID: "s-a", ProjectKey: "pa", Hours: 24}
	t.Run("missing", func(t *testing.T) {
		r := newRepo(t)
		if got, err := r.StaleWorkOrder(bg, []StaleOwner{o}); err != nil || got != nil {
			t.Fatalf("order %v %v", got, err)
		}
		if got, err := r.StaleWorkCandidates(bg, o); err != nil || got != nil {
			t.Fatalf("candidates %v %v", got, err)
		}
		if ok, err := r.CheckStaleWork(bg, o, []StaleTask{{ID: 1}}); err != nil || ok {
			t.Fatalf("check %v %v", ok, err)
		}
		if _, err := os.Stat(r.Path()); !os.IsNotExist(err) {
			t.Fatal("reads created the database")
		}
	})
	t.Run("backup failed", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), DatabaseName)
		db := liveTasksSQL(t, p)
		if _, err := migrateWith(db, "", migrations, compatMigrations[:9]); err != nil {
			t.Fatal(err)
		}
		_ = db.Close()
		if err := os.Mkdir(p+".pre-compat10.bak", 0o700); err != nil {
			t.Fatal(err)
		}
		r := openRepo(t, p)
		if _, err := r.StaleWorkOrder(bg, []StaleOwner{o}); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("order err=%v", err)
		}
		if _, err := r.StaleWorkCandidates(bg, o); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("candidates err=%v", err)
		}
		if _, err := r.CheckStaleWork(bg, o, []StaleTask{{ID: 1}}); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("check err=%v", err)
		}
		if ok, err := r.ReserveStaleWork(bg, o, []StaleTask{{ID: 1}}); err == nil || ok {
			t.Fatalf("reserve %v %v", ok, err)
		}
	})
	t.Run("too new", func(t *testing.T) {
		f := newStale(t)
		f.exec(fmt.Sprintf("PRAGMA user_version = %d", len(migrations)+1))
		path := f.r.Path()
		_ = f.r.Close()
		r := openRepo(t, path)
		if _, err := r.StaleWorkOrder(bg, []StaleOwner{o}); !errors.Is(err, ErrSchemaTooNew) {
			t.Fatalf("order err=%v", err)
		}
		if _, err := r.StaleWorkCandidates(bg, o); !errors.Is(err, ErrSchemaTooNew) {
			t.Fatalf("candidates err=%v", err)
		}
		if ok, err := r.ReserveStaleWork(bg, o, []StaleTask{{ID: 1}}); !errors.Is(err, ErrSchemaTooNew) || ok {
			t.Fatalf("reserve %v %v", ok, err)
		}
	})
}
