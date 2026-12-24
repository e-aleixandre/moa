package tasks

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// compat8Tables is how many tables compat 8 and later add: owner_threads,
// owner_messages and (compat 10) question_messages.
const compat8Tables = 3

// sameAfterLaterCompat compares a reviewFullDump entry across a migration
// that may include later ones: compat 8 widens the outbox's CHECK and compat
// 11 adds columns to the questions, and both keep every row as it was.
func sameAfterLaterCompat(table, after, before string) bool {
	rows := func(s string) (out [][]any) {
		_ = json.Unmarshal([]byte(s[strings.LastIndex(s, "\n")+1:]), &out)
		return out
	}
	switch table {
	case "task_notifications":
		return reflect.DeepEqual(rows(after), rows(before))
	case "questions":
		now, then := rows(after), rows(before)
		if len(now) != len(then) {
			return false
		}
		for i := range then {
			if len(now[i]) < len(then[i]) || !reflect.DeepEqual(now[i][:len(then[i])], then[i]) {
				return false
			}
		}
		return true
	}
	return after == before
}

var (
	ownerMoa   = OwnerRef{ID: "own_moa", Name: "moa", SessionID: "s-moa", ProjectKey: "moa"}
	ownerInfra = OwnerRef{ID: "own_infra", Name: "Infra", SessionID: "s-infra", ProjectKey: "infra"}
)

func sendOwner(t *testing.T, r *Repo, from, to OwnerRef, body string) OwnerSendResult {
	t.Helper()
	res, err := r.SendOwnerMessage(bg, from, to, OwnerMessageInput{Body: body})
	if err != nil {
		t.Fatalf("send %q: %v", body, err)
	}
	return res
}

func ownerNotices(t *testing.T, r *Repo) []Notice {
	t.Helper()
	ns, err := r.queryNotices(bg, "kind = ? ORDER BY rowid", string(NoticeOwnerMessage))
	if err != nil {
		t.Fatal(err)
	}
	return ns
}

// Without thread_id or subject a reply continues the pair's thread, whoever
// wrote first; each message is persisted with its author and time and reaches
// the other owner's session.
func TestOwnerThreadReplyContinuesAndPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cfg", DatabaseName)
	r := openRepo(t, path)
	first := sendOwner(t, r, ownerMoa, ownerInfra, "How much memory has the API?")
	reply := sendOwner(t, r, ownerInfra, ownerMoa, "2 GB.")
	if first.Thread.ID != reply.Thread.ID {
		t.Fatalf("two threads for one pair: %d, %d", first.Thread.ID, reply.Thread.ID)
	}
	if th := reply.Thread; th.OwnerA != "own_infra" || th.OwnerB != "own_moa" || th.NameA != "Infra" || th.NameB != "moa" {
		t.Fatalf("pair not canonical: %+v", th)
	}
	_ = r.Close()

	r = openRepo(t, path)
	th, msgs, err := r.OwnerThread(bg, first.Thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || msgs[0].FromOwnerID != "own_moa" || msgs[0].ToOwnerName != "Infra" || msgs[1].Body != "2 GB." ||
		msgs[0].CreatedAt == 0 || msgs[0].Turn != 1 || msgs[1].Turn != 2 {
		t.Fatalf("messages = %+v", msgs)
	}
	if th.State != ThreadOpen || th.Burst != 2 || th.Last == nil || th.Last.ID != msgs[1].ID {
		t.Fatalf("thread = %+v", th)
	}
	ns := ownerNotices(t, r)
	if len(ns) != 2 || ns[0].RecipientSessionID != "s-infra" || ns[1].RecipientSessionID != "s-moa" || ns[0].TaskID != 0 ||
		ns[0].Deliver != DeliverWake || ns[0].Method != MethodRun || ns[0].Title != "Message from moa" {
		t.Fatalf("notices = %+v", ns)
	}
	got, err := r.OwnerMessageByNotice(bg, ns[0].ID)
	if err != nil || got.ID != msgs[0].ID {
		t.Fatalf("by notice = %+v %v", got, err)
	}
	for _, owner := range []string{"own_moa", "own_infra"} {
		list, err := r.OwnerThreads(bg, owner)
		if err != nil || len(list) != 1 || list[0].Last == nil || list[0].Last.Body != "2 GB." {
			t.Fatalf("threads of %s = %+v %v", owner, list, err)
		}
	}
	if list, _ := r.OwnerThreads(bg, "own_other"); len(list) != 0 {
		t.Fatalf("a third owner sees the thread: %+v", list)
	}
	if ok, _ := r.OwnerHasWritten(bg, "own_infra", "own_moa"); !ok {
		t.Fatal("reply not recorded as written")
	}
}

// The twelfth turn is delivered and pauses the thread; the thirteenth is
// kept, not delivered, until the user lets them continue.
func TestOwnerThreadPausesAtExactlyTwelveTurns(t *testing.T) {
	r := newRepo(t)
	var last OwnerSendResult
	for i := 1; i <= OwnerTurnLimit; i++ {
		from, to := ownerMoa, ownerInfra
		if i%2 == 0 {
			from, to = ownerInfra, ownerMoa
		}
		last = sendOwner(t, r, from, to, fmt.Sprintf("turn %d", i))
		want := ThreadOpen
		if i == OwnerTurnLimit {
			want = ThreadPausedLimit
		}
		if last.Thread.State != want || last.Thread.Burst != i || last.Message.Turn != i || last.Message.Held {
			t.Fatalf("after turn %d: thread %+v message %+v", i, last.Thread, last.Message)
		}
	}
	ns := ownerNotices(t, r)
	if len(ns) != OwnerTurnLimit {
		t.Fatalf("delivered %d, want %d", len(ns), OwnerTurnLimit)
	}
	held := sendOwner(t, r, ownerMoa, ownerInfra, "turn 13")
	if !held.Message.Held || held.Message.Turn != 0 || held.Thread.State != ThreadPausedLimit || held.Thread.Held != 1 {
		t.Fatalf("13th = %+v / %+v", held.Message, held.Thread)
	}
	if n := len(ownerNotices(t, r)); n != OwnerTurnLimit {
		t.Fatalf("13th turn delivered: %d notices", n)
	}

	th, err := r.ContinueOwnerThread(bg, held.Thread.ID, func(id string) string {
		return map[string]string{"own_moa": "s-moa", "own_infra": "s-infra"}[id]
	})
	if err != nil {
		t.Fatal(err)
	}
	if th.State != ThreadOpen || th.Burst != 1 || th.Held != 0 {
		t.Fatalf("after continue: %+v", th)
	}
	ns = ownerNotices(t, r)
	if len(ns) != OwnerTurnLimit+1 || ns[len(ns)-1].RecipientSessionID != "s-infra" {
		t.Fatalf("held message not delivered on continue: %+v", ns)
	}
}

// Concurrent senders on one thread take each turn once: exactly twelve
// deliveries, the rest held, whatever the interleaving.
func TestOwnerThreadBurstIsConsistentUnderConcurrency(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cfg", DatabaseName)
	r1 := openRepo(t, path)
	r2 := openRepo(t, path) // a second process on the same file
	if _, err := r1.Revision(bg); err != nil {
		t.Fatal(err)
	}
	const senders = 30
	var wg sync.WaitGroup
	errs := make(chan error, senders)
	for i := 0; i < senders; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r, from, to := r1, ownerMoa, ownerInfra
			if i%2 == 1 {
				r, from, to = r2, ownerInfra, ownerMoa
			}
			if _, err := r.SendOwnerMessage(bg, from, to, OwnerMessageInput{Body: fmt.Sprintf("m%d", i)}); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	list, err := r1.OwnerThreads(bg, "own_moa")
	if err != nil || len(list) != 1 {
		t.Fatalf("threads = %+v %v", list, err)
	}
	th, msgs, err := r1.OwnerThread(bg, list[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	turns := map[int]int{}
	held := 0
	for _, m := range msgs {
		if m.Held {
			held++
			continue
		}
		turns[m.Turn]++
	}
	if len(msgs) != senders || held != senders-OwnerTurnLimit || len(turns) != OwnerTurnLimit {
		t.Fatalf("msgs=%d held=%d turns=%v", len(msgs), held, turns)
	}
	for turn, n := range turns {
		if n != 1 || turn < 1 || turn > OwnerTurnLimit {
			t.Fatalf("turn %d taken %d times", turn, n)
		}
	}
	if th.State != ThreadPausedLimit || th.Burst != OwnerTurnLimit || len(ownerNotices(t, r1)) != OwnerTurnLimit {
		t.Fatalf("thread = %+v", th)
	}
}

// Stop holds what was queued and not yet taken, and everything sent after;
// Let them continue delivers it all, in order, on a fresh burst.
func TestOwnerThreadStopHoldsAndContinueDelivers(t *testing.T) {
	r := newRepo(t)
	first := sendOwner(t, r, ownerMoa, ownerInfra, "one")
	delivered := ownerNotices(t, r)[0]
	if ok, err := r.SetNoticeState(bg, delivered.ID, NoticeChange{From: []string{NoticePending}, State: NoticeDelivered}); err != nil || !ok {
		t.Fatalf("deliver: %v %v", ok, err)
	}
	queued := sendOwner(t, r, ownerInfra, ownerMoa, "two")
	th, err := r.StopOwnerThread(bg, first.Thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	if th.State != ThreadStopped || th.StateAt == 0 || th.Held != 1 {
		t.Fatalf("stopped = %+v", th)
	}
	n, err := r.Notice(bg, ownerNotices(t, r)[1].ID)
	if err != nil || n.State != NoticeFailed || n.Reason != ReasonThreadStopped {
		t.Fatalf("queued notice after stop = %+v %v", n, err)
	}
	if n, _ := r.Notice(bg, delivered.ID); n.State != NoticeDelivered {
		t.Fatalf("stop touched a delivered notice: %+v", n)
	}
	after := sendOwner(t, r, ownerMoa, ownerInfra, "three")
	if !after.Message.Held || after.Thread.State != ThreadStopped || after.Thread.Held != 2 {
		t.Fatalf("sent while stopped = %+v / %+v", after.Message, after.Thread)
	}
	open, err := r.queryNotices(bg, "kind = ? AND state IN ('pending','held','sent')", string(NoticeOwnerMessage))
	if err != nil || len(open) != 0 {
		t.Fatalf("stopped thread still delivers: %+v %v", open, err)
	}

	th, err = r.ContinueOwnerThread(bg, first.Thread.ID, func(id string) string {
		return map[string]string{"own_moa": "s-moa", "own_infra": "s-infra"}[id]
	})
	if err != nil {
		t.Fatal(err)
	}
	if th.State != ThreadOpen || th.Burst != 2 || th.Held != 0 {
		t.Fatalf("continued = %+v", th)
	}
	open, _ = r.queryNotices(bg, "kind = ? AND state = 'pending' ORDER BY rowid", string(NoticeOwnerMessage))
	if len(open) != 2 || open[0].RecipientSessionID != "s-moa" || open[1].RecipientSessionID != "s-infra" {
		t.Fatalf("continue delivered %+v", open)
	}
	_, msgs, _ := r.OwnerThread(bg, first.Thread.ID)
	if msgs[1].ID != queued.Message.ID || msgs[1].Turn != 1 || msgs[2].Turn != 2 {
		t.Fatalf("order after continue = %+v", msgs)
	}
}

// The user speaking to an owner gives its open threads a fresh burst; a
// paused thread still waits for Let them continue.
func TestOwnerThreadUserMessageResetsOpenBursts(t *testing.T) {
	r := newRepo(t)
	other := OwnerRef{ID: "own_web", Name: "Web", SessionID: "s-web"}
	open := sendOwner(t, r, ownerMoa, ownerInfra, "hello")
	for i := 0; i < OwnerTurnLimit; i++ {
		sendOwner(t, r, ownerMoa, other, "loop")
	}
	if err := r.ResetOwnerBursts(bg, "own_moa"); err != nil {
		t.Fatal(err)
	}
	list, _ := r.OwnerThreads(bg, "own_moa")
	for _, th := range list {
		switch th.ID {
		case open.Thread.ID:
			if th.Burst != 0 || th.State != ThreadOpen {
				t.Fatalf("open thread not reset: %+v", th)
			}
		default:
			if th.Burst != OwnerTurnLimit || th.State != ThreadPausedLimit {
				t.Fatalf("paused thread changed: %+v", th)
			}
		}
	}
}

// A final message wakes the other owner without taking a turn; a
// linked task must be one between the two owners.
func TestOwnerMessageFinalAndTaskLink(t *testing.T) {
	r := newRepo(t)
	res, err := r.SendOwnerMessage(bg, ownerMoa, ownerInfra, OwnerMessageInput{Body: "Thanks!", Final: true})
	if err != nil {
		t.Fatal(err)
	}
	n := ownerNotices(t, r)[0]
	if n.Deliver != DeliverWake || n.Method != MethodRun || !res.Message.Final || res.Thread.Burst != 0 {
		t.Fatalf("final notice = %+v thread = %+v", n, res.Thread)
	}
	if !strings.Contains(n.Text, "closing message") || !strings.Contains(n.Text, "Do not send a closing or courtesy reply") {
		t.Fatalf("final text = %q", n.Text)
	}
	if _, err := r.SendOwnerMessage(bg, ownerMoa, ownerInfra, OwnerMessageInput{Body: "see task", TaskID: 999}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unrelated task linked: %v", err)
	}
	rec, err := r.SendHandoff(bg, ownerMoa, ownerInfra, true, AgentInput{Title: "Raise the memory"})
	if err != nil {
		t.Fatal(err)
	}
	linked, err := r.SendOwnerMessage(bg, ownerInfra, ownerMoa, OwnerMessageInput{Body: "Filed as a task", TaskID: rec.ID})
	if err != nil || linked.Message.TaskID != rec.ID {
		t.Fatalf("link = %+v %v", linked.Message, err)
	}
	for _, bad := range []struct {
		from, to OwnerRef
		body     string
	}{{ownerMoa, ownerMoa, "self"}, {ownerMoa, ownerInfra, "  "}, {OwnerRef{}, ownerInfra, "x"}} {
		if _, err := r.SendOwnerMessage(bg, bad.from, bad.to, OwnerMessageInput{Body: bad.body}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%+v accepted: %v", bad, err)
		}
	}
}

// Compat 8 keeps every outbox row and rowid, backs the compat 7 file up, and
// leaves a compat 7 binary able to write tasks and its own notices.
func TestOwnerThreadsCompat8PreservesOutboxAndOldBinary(t *testing.T) {
	p := liveTasksCompat6DB(t)
	db := liveTasksSQL(t, p)
	if tooNew, err := migrateWith(db, "", migrations, compatMigrations[:7]); err != nil || tooNew {
		t.Fatalf("compat7 fixture: %v %v", tooNew, err)
	}
	if _, err := db.Exec(`INSERT INTO task_notifications(rowid,id,task_id,kind,recipient_session_id,deliver,method,title,body,state,created_at,updated_at)
		VALUES (77,'tn_keep',4,'comment','s1','wake','run','Task #4','body','pending',1000,1000)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	before := reviewFullDump(t, p)

	r := openRepo(t, p)
	if _, err := r.Revision(bg); err != nil {
		t.Fatal(err)
	}
	if v := compatVersion(t, p); v != len(compatMigrations) {
		t.Fatalf("compat=%d, want %d", v, len(compatMigrations))
	}
	after := reviewFullDump(t, p)
	for table, want := range before {
		if table != "tasks_compat" && !sameAfterLaterCompat(table, after[table], want) {
			t.Errorf("compat8 changed %s", table)
		}
	}
	if len(after) != len(before)+compat8Tables {
		t.Errorf("tables %d -> %d", len(before), len(after))
	}
	if n := pragmaInt(t, p, `SELECT rowid FROM task_notifications WHERE id='tn_keep'`); n != 77 {
		t.Fatalf("rowid moved to %d", n)
	}
	if got := reviewFullDump(t, p+".pre-compat8.bak"); !reflect.DeepEqual(got, before) {
		t.Fatal("backup is not the complete compat7 database")
	}
	sendOwner(t, r, ownerMoa, ownerInfra, "after the migration")
	_ = r.Close()

	old := liveTasksSQL(t, p)
	if tooNew, err := migrateWith(old, p, migrations, compatMigrations[:7]); err != nil || tooNew {
		t.Fatalf("compat7 binary rejected compat8: %v %v", tooNew, err)
	}
	if _, err := old.Exec(`INSERT INTO task_notifications(id,task_id,kind,recipient_session_id,deliver,method,title,body,state,created_at,updated_at)
		VALUES ('tn_old',4,'assigned','s1','wake','run','t','b','pending',2000,2000)`); err != nil {
		t.Fatalf("compat7 binary cannot write the outbox: %v", err)
	}
	if v := compatVersion(t, p); v != len(compatMigrations) {
		t.Fatalf("old binary rewrote compat level to %d", v)
	}
	if _, err := os.Stat(p + ".pre-compat8.bak"); err != nil {
		t.Fatal(err)
	}
}

// A notice the dispatcher had taken (sent) when the user pressed Stop, and
// that comes back to pending (refused, or found unsaved after a restart), is
// held again instead of delivered on the stopped thread.
func TestOwnerThreadStoppedNoticeBackToPendingIsHeld(t *testing.T) {
	r := newRepo(t)
	res := sendOwner(t, r, ownerMoa, ownerInfra, "in flight")
	n := ownerNotices(t, r)[0]
	if ok, err := r.SetNoticeState(bg, n.ID, NoticeChange{From: []string{NoticePending}, State: NoticeSent}); err != nil || !ok {
		t.Fatalf("reserve: %v %v", ok, err)
	}
	if _, err := r.StopOwnerThread(bg, res.Thread.ID); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.SetNoticeState(bg, n.ID, NoticeChange{From: []string{NoticeSent}, State: NoticePending}); err != nil || !ok {
		t.Fatalf("back to pending: %v %v", ok, err)
	}
	held, err := r.HoldIfThreadStopped(bg, n.ID)
	if err != nil || !held {
		t.Fatalf("not held: %v %v", held, err)
	}
	got, _ := r.Notice(bg, n.ID)
	_, msgs, _ := r.OwnerThread(bg, res.Thread.ID)
	if got.State != NoticeFailed || got.Reason != ReasonThreadStopped || !msgs[0].Held {
		t.Fatalf("notice %+v message %+v", got, msgs[0])
	}
	// An open thread's notice is left alone.
	other := sendOwner(t, r, ownerMoa, OwnerRef{ID: "own_web", Name: "Web", SessionID: "s-web"}, "hi")
	_ = other
	ns := ownerNotices(t, r)
	if held, err := r.HoldIfThreadStopped(bg, ns[len(ns)-1].ID); err != nil || held {
		t.Fatalf("open thread held: %v %v", held, err)
	}
}

// A closing message takes no turn: it neither counts toward the limit nor
// pauses the thread.
func TestOwnerThreadFinalTakesNoTurn(t *testing.T) {
	r := newRepo(t)
	var last OwnerSendResult
	for i := 1; i < OwnerTurnLimit; i++ {
		last = sendOwner(t, r, ownerMoa, ownerInfra, fmt.Sprintf("turn %d", i))
	}
	fin, err := r.SendOwnerMessage(bg, ownerInfra, ownerMoa, OwnerMessageInput{Body: "Thanks!", Final: true})
	if err != nil {
		t.Fatal(err)
	}
	if fin.Thread.State != ThreadOpen || fin.Thread.Burst != last.Thread.Burst || fin.Message.Held {
		t.Fatalf("final took a turn: %+v / %+v", fin.Thread, fin.Message)
	}
}

// A closing message to a stopped or paused thread is held like any other.
func TestOwnerThreadFinalHeldWhenStoppedOrPaused(t *testing.T) {
	r := newRepo(t)
	for i := 0; i < OwnerTurnLimit; i++ {
		sendOwner(t, r, ownerMoa, ownerInfra, fmt.Sprintf("turn %d", i))
	}
	before := len(ownerNotices(t, r))
	fin, err := r.SendOwnerMessage(bg, ownerInfra, ownerMoa, OwnerMessageInput{Body: "Thanks!", Final: true})
	if err != nil {
		t.Fatal(err)
	}
	if !fin.Message.Held || fin.Thread.State != ThreadPausedLimit || len(ownerNotices(t, r)) != before {
		t.Fatalf("final on a paused thread: %+v / %+v", fin.Thread, fin.Message)
	}
}
