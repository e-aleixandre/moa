package tasks

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// Several conversations per pair of owners, one per topic
// (decisions/conversaciones-entre-owners.md, 10/12). The invariants:
//
//   - thread_id continues that conversation, and only its two owners may use it.
//   - subject opens a new conversation, with a burst of its own.
//   - with neither, a message goes to the pair's latest conversation (the one
//     their latest message is in) when it is open and that message was not
//     final; after a final message it opens a new one. A paused or stopped
//     latest conversation keeps the message held: no implicit new thread
//     slips past the user's Stop or the turn limit.
//   - every conversation has its own burst, Stop and Let them continue.

func sendOwnerIn(t *testing.T, r *Repo, from, to OwnerRef, in OwnerMessageInput) OwnerSendResult {
	t.Helper()
	res, err := r.SendOwnerMessage(bg, from, to, in)
	if err != nil {
		t.Fatalf("send %+v: %v", in, err)
	}
	return res
}

// tickingClock gives every write its own millisecond, so "most recent" is
// decided by time and not by the id tie-break.
func tickingClock(r *Repo) {
	var mu sync.Mutex
	now := time.UnixMilli(1_000_000)
	r.SetClock(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(time.Millisecond)
		return now
	})
}

func TestOwnerSubjectOpensAnotherThreadForThePair(t *testing.T) {
	r := newRepo(t)
	tickingClock(r)
	first := sendOwner(t, r, ownerMoa, ownerInfra, "How much memory has the API?")
	topic := sendOwnerIn(t, r, ownerMoa, ownerInfra, OwnerMessageInput{Body: "Can we talk about the Ágora connector?", Subject: "  Conector\n Ágora  "})
	if topic.Thread.ID == first.Thread.ID {
		t.Fatal("subject did not open a new conversation")
	}
	if topic.Thread.Subject != "Conector Ágora" || topic.Thread.Burst != 1 || topic.Thread.State != ThreadOpen || topic.Message.Turn != 1 {
		t.Fatalf("new thread = %+v / %+v", topic.Thread, topic.Message)
	}
	if first.Thread.Subject != "" {
		t.Fatalf("first thread got a subject: %q", first.Thread.Subject)
	}
	// Without thread_id or subject: the latest conversation of the pair.
	reply := sendOwner(t, r, ownerInfra, ownerMoa, "Sure.")
	if reply.Thread.ID != topic.Thread.ID || reply.Message.Turn != 2 {
		t.Fatalf("reply went to %d turn %d, want %d turn 2", reply.Thread.ID, reply.Message.Turn, topic.Thread.ID)
	}
	// thread_id goes back to the first one, whatever is latest; a subject
	// passed with it does not open another.
	back := sendOwnerIn(t, r, ownerInfra, ownerMoa, OwnerMessageInput{Body: "2 GB.", ThreadID: first.Thread.ID, Subject: "ignored"})
	if back.Thread.ID != first.Thread.ID || back.Thread.Burst != 2 || back.Thread.Subject != "" {
		t.Fatalf("thread_id ignored: %+v", back.Thread)
	}
	list, err := r.OwnerThreads(bg, ownerMoa.ID)
	if err != nil || len(list) != 2 {
		t.Fatalf("threads = %+v %v", list, err)
	}
	if list[0].ID != first.Thread.ID || list[1].Subject != "Conector Ágora" {
		t.Fatalf("not most recent first: %+v", list)
	}
	// The recipient reads which conversation it is and how to answer in it.
	ns := ownerNotices(t, r)
	text := ns[1].Text
	for _, want := range []string{fmt.Sprintf("conversation #%d", topic.Thread.ID), `"Conector Ágora"`, fmt.Sprintf("thread_id: %d", topic.Thread.ID), "subject"} {
		if !strings.Contains(text, want) {
			t.Fatalf("delivered text lacks %q:\n%s", want, text)
		}
	}
	if !strings.Contains(ns[0].Text, fmt.Sprintf("thread_id: %d", first.Thread.ID)) {
		t.Fatalf("a thread without subject does not name its id:\n%s", ns[0].Text)
	}
	got, err := r.OwnerMessageByNotice(bg, ns[1].ID)
	if err != nil || got.ThreadID != topic.Thread.ID || got.ThreadSubject != "Conector Ágora" {
		t.Fatalf("by notice = %+v %v", got, err)
	}
}

func TestOwnerSubjectIsCleanedAndBounded(t *testing.T) {
	long := strings.Repeat("connector ", 30)
	got := cleanSubject(long)
	if n := len([]rune(got)); n > SubjectMaxLen || !strings.HasSuffix(got, "…") || strings.Contains(got, "  ") {
		t.Fatalf("long subject = %q (%d runes)", got, n)
	}
	if got := cleanSubject(" \t\n "); got != "" {
		t.Fatalf("blank subject = %q", got)
	}
	if got := cleanSubject("a\x00b\u200bc"); got != "abc" {
		t.Fatalf("control characters kept: %q", got)
	}
	word := strings.Repeat("x", 200)
	if got := cleanSubject(word); len([]rune(got)) != SubjectMaxLen {
		t.Fatalf("a single long word = %d runes", len([]rune(got)))
	}
}

func TestOwnerThreadIDBelongsToTheTwoOwners(t *testing.T) {
	r := newRepo(t)
	web := OwnerRef{ID: "own_web", Name: "Web", SessionID: "s-web"}
	th := sendOwner(t, r, ownerMoa, ownerInfra, "hi").Thread
	for _, c := range []struct {
		from, to OwnerRef
	}{{web, ownerInfra}, {ownerMoa, web}, {web, ownerMoa}} {
		_, err := r.SendOwnerMessage(bg, c.from, c.to, OwnerMessageInput{Body: "x", ThreadID: th.ID})
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), fmt.Sprintf("conversation #%d", th.ID)) {
			t.Fatalf("%s→%s used another pair's thread: %v", c.from.ID, c.to.ID, err)
		}
	}
	if _, err := r.SendOwnerMessage(bg, ownerMoa, ownerInfra, OwnerMessageInput{Body: "x", ThreadID: 999}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown thread: %v", err)
	}
	if _, msgs, _ := r.OwnerThread(bg, th.ID); len(msgs) != 1 {
		t.Fatalf("a refused message was written: %+v", msgs)
	}
	if list, _ := r.OwnerThreads(bg, web.ID); len(list) != 0 {
		t.Fatalf("a refused message opened a thread: %+v", list)
	}
}

func TestOwnerFinalClosesSoTheNextMessageOpensAThread(t *testing.T) {
	r := newRepo(t)
	q := sendOwner(t, r, ownerMoa, ownerInfra, "question")
	fin := sendOwnerIn(t, r, ownerInfra, ownerMoa, OwnerMessageInput{Body: "Answer, done.", Final: true})
	if fin.Thread.ID != q.Thread.ID {
		t.Fatal("final went to another thread")
	}
	next := sendOwner(t, r, ownerMoa, ownerInfra, "another question")
	if next.Thread.ID == q.Thread.ID || next.Thread.Burst != 1 || next.Thread.Subject != "" || next.Message.Turn != 1 {
		t.Fatalf("after a final: %+v", next.Thread)
	}
	// A conversation can open with a final message: it takes no turn.
	note := sendOwnerIn(t, r, ownerMoa, ownerInfra, OwnerMessageInput{Body: "FYI: deployed.", Subject: "Deploy", Final: true})
	if note.Thread.ID == next.Thread.ID || note.Thread.Burst != 0 || note.Message.Held {
		t.Fatalf("final new thread = %+v / %+v", note.Thread, note.Message)
	}
	// thread_id may still continue a conversation that closed with final.
	again := sendOwnerIn(t, r, ownerInfra, ownerMoa, OwnerMessageInput{Body: "one more thing", ThreadID: q.Thread.ID})
	if again.Thread.ID != q.Thread.ID || again.Thread.Burst != 2 {
		t.Fatalf("thread_id after final = %+v", again.Thread)
	}
}

func TestOwnerPausedOrStoppedThreadKeepsUnaddressedMessages(t *testing.T) {
	r := newRepo(t)
	var paused OwnerSendResult
	for i := 0; i < OwnerTurnLimit; i++ {
		paused = sendOwner(t, r, ownerMoa, ownerInfra, fmt.Sprintf("turn %d", i))
	}
	if paused.Thread.State != ThreadPausedLimit {
		t.Fatalf("not paused: %+v", paused.Thread)
	}
	held := sendOwner(t, r, ownerInfra, ownerMoa, "let's keep going")
	if held.Thread.ID != paused.Thread.ID || !held.Message.Held {
		t.Fatalf("a paused thread was bypassed: %+v / %+v", held.Thread, held.Message)
	}
	heldFinal := sendOwnerIn(t, r, ownerInfra, ownerMoa, OwnerMessageInput{Body: "thanks", Final: true})
	if heldFinal.Thread.ID != paused.Thread.ID || !heldFinal.Message.Held {
		t.Fatalf("final on a paused thread: %+v / %+v", heldFinal.Thread, heldFinal.Message)
	}
	// Still held after that final: a held final does not close the thread.
	if res := sendOwner(t, r, ownerInfra, ownerMoa, "still?"); res.Thread.ID != paused.Thread.ID || !res.Message.Held {
		t.Fatalf("held final reopened routing: %+v", res.Thread)
	}
	// A new topic is explicit, and has its own burst.
	topic := sendOwnerIn(t, r, ownerMoa, ownerInfra, OwnerMessageInput{Body: "different thing", Subject: "Backups"})
	if topic.Thread.ID == paused.Thread.ID || topic.Message.Held || topic.Thread.Burst != 1 {
		t.Fatalf("subject on a paused pair = %+v / %+v", topic.Thread, topic.Message)
	}
	if _, err := r.StopOwnerThread(bg, topic.Thread.ID); err != nil {
		t.Fatal(err)
	}
	stopped := sendOwner(t, r, ownerInfra, ownerMoa, "about the backups")
	if stopped.Thread.ID != topic.Thread.ID || !stopped.Message.Held || stopped.Thread.State != ThreadStopped {
		t.Fatalf("a stopped thread was bypassed: %+v / %+v", stopped.Thread, stopped.Message)
	}
	// Stop on one thread leaves the other as it was.
	_, msgs, _ := r.OwnerThread(bg, paused.Thread.ID)
	th, _, _ := r.OwnerThread(bg, paused.Thread.ID)
	if th.State != ThreadPausedLimit || th.Burst != OwnerTurnLimit || th.Held != 3 || len(msgs) != OwnerTurnLimit+3 {
		t.Fatalf("paused thread after another's Stop = %+v (%d messages)", th, len(msgs))
	}
}

// Stopping an older conversation does not make it the latest: routing goes
// by where the pair last spoke, not by the user's last action.
func TestOwnerStoppingAnOlderThreadDoesNotCaptureTheLatest(t *testing.T) {
	r := newRepo(t)
	old := sendOwner(t, r, ownerMoa, ownerInfra, "old topic")
	cur := sendOwnerIn(t, r, ownerMoa, ownerInfra, OwnerMessageInput{Body: "new topic", Subject: "New"})
	if _, err := r.StopOwnerThread(bg, old.Thread.ID); err != nil {
		t.Fatal(err)
	}
	res := sendOwner(t, r, ownerInfra, ownerMoa, "reply")
	if res.Thread.ID != cur.Thread.ID || res.Message.Held {
		t.Fatalf("reply routed to %d (held=%v), want %d", res.Thread.ID, res.Message.Held, cur.Thread.ID)
	}
}

func TestOwnerThreadsOfOnePairKeepSeparateBursts(t *testing.T) {
	r := newRepo(t)
	a := sendOwnerIn(t, r, ownerMoa, ownerInfra, OwnerMessageInput{Body: "a", Subject: "A"})
	for i := 1; i < OwnerTurnLimit; i++ {
		sendOwnerIn(t, r, ownerInfra, ownerMoa, OwnerMessageInput{Body: "a", ThreadID: a.Thread.ID})
	}
	b := sendOwnerIn(t, r, ownerMoa, ownerInfra, OwnerMessageInput{Body: "b", Subject: "B"})
	thA, _, _ := r.OwnerThread(bg, a.Thread.ID)
	if thA.State != ThreadPausedLimit || b.Thread.Burst != 1 || b.Thread.State != ThreadOpen {
		t.Fatalf("A=%+v B=%+v", thA, b.Thread)
	}
	if err := r.ResetOwnerBursts(bg, ownerMoa.ID); err != nil {
		t.Fatal(err)
	}
	thA, _, _ = r.OwnerThread(bg, a.Thread.ID)
	thB, _, _ := r.OwnerThread(bg, b.Thread.ID)
	if thA.Burst != OwnerTurnLimit || thA.State != ThreadPausedLimit || thB.Burst != 0 || thB.State != ThreadOpen {
		t.Fatalf("reset: A=%+v B=%+v", thA, thB)
	}
	held := sendOwnerIn(t, r, ownerInfra, ownerMoa, OwnerMessageInput{Body: "a again", ThreadID: a.Thread.ID})
	if !held.Message.Held {
		t.Fatal("thread_id bypassed the pause")
	}
	sessions := map[string]string{ownerMoa.ID: ownerMoa.SessionID, ownerInfra.ID: ownerInfra.SessionID}
	if th, err := r.ContinueOwnerThread(bg, a.Thread.ID, func(id string) string { return sessions[id] }); err != nil || th.State != ThreadOpen || th.Burst != 1 {
		t.Fatalf("continue A = %+v %v", th, err)
	}
	thB, _, _ = r.OwnerThread(bg, b.Thread.ID)
	if thB.Burst != 0 || thB.State != ThreadOpen {
		t.Fatalf("Let them continue on A moved B: %+v", thB)
	}
}

// Concurrent senders after a final message open exactly one new thread: the
// routing decision and the insert share the write transaction.
func TestOwnerConcurrentSendsAfterFinalOpenOneThread(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cfg", DatabaseName)
	r1 := openRepo(t, path)
	r2 := openRepo(t, path)
	sendOwner(t, r1, ownerMoa, ownerInfra, "q")
	sendOwnerIn(t, r1, ownerInfra, ownerMoa, OwnerMessageInput{Body: "done", Final: true})
	const senders = 10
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
	list, err := r1.OwnerThreads(bg, ownerMoa.ID)
	if err != nil || len(list) != 2 {
		t.Fatalf("threads = %d %v", len(list), err)
	}
	if list[0].Burst != senders {
		t.Fatalf("new thread burst = %d, want %d", list[0].Burst, senders)
	}
}

// compat8OwnerFixture is a compat 8 database (one thread per pair) holding
// conversations in every state: what production has before compat 9.
func compat8OwnerFixture(t *testing.T) string {
	t.Helper()
	p := liveTasksCompat6DB(t)
	db := liveTasksSQL(t, p)
	defer func() { _ = db.Close() }()
	if tooNew, err := migrateWith(db, "", migrations, compatMigrations[:8]); err != nil || tooNew {
		t.Fatalf("compat8 fixture: %v %v", tooNew, err)
	}
	for _, s := range []string{
		`INSERT INTO owner_threads(id,owner_a,owner_b,name_a,name_b,state,burst,state_at,created_at,updated_at) VALUES
			(3,'own_infra','own_moa','Infra','moa','open',2,0,1000,1200),
			(5,'own_moa','own_web','moa','Web','paused_limit',12,1500,1100,1500),
			(9,'own_infra','own_web','Infra','Web','stopped',1,1600,1300,1600)`,
		`INSERT INTO owner_messages(id,thread_id,from_owner_id,from_owner_name,to_owner_id,to_owner_name,body,task_id,final,held,turn,notice_id,created_at) VALUES
			(10,3,'own_moa','moa','own_infra','Infra','How much memory?',NULL,0,0,1,'tn_o1',1000),
			(11,3,'own_infra','Infra','own_moa','moa','2 GB.',4,1,0,2,'tn_o2',1200),
			(12,5,'own_web','Web','own_moa','moa','turn 13',NULL,0,1,0,'',1500),
			(14,9,'own_infra','Infra','own_web','Web','stopped one',NULL,0,1,0,'',1600)`,
		`INSERT INTO task_notifications(id,task_id,kind,recipient_session_id,deliver,method,title,body,state,created_at,updated_at) VALUES
			('tn_o1',0,'owner_message','s-infra','wake','run','Message from moa','b','delivered',1000,1000),
			('tn_o2',0,'owner_message','s-moa','wake','run','Message from Infra','b','pending',1200,1200)`,
		// Deleted rows left the sequences ahead of the highest ids: new rows
		// after the rebuild must not reuse an id an old notice or event named.
		`UPDATE sqlite_sequence SET seq = 20 WHERE name = 'owner_threads'`,
		`UPDATE sqlite_sequence SET seq = 30 WHERE name = 'owner_messages'`,
	} {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}
	return p
}

func TestOwnerThreadsCompat9KeepsEveryConversation(t *testing.T) {
	p := compat8OwnerFixture(t)
	before := reviewFullDump(t, p)
	r := openRepo(t, p)
	if _, err := r.Revision(bg); err != nil {
		t.Fatal(err)
	}
	if v := compatVersion(t, p); v != len(compatMigrations) {
		t.Fatalf("compat=%d, want %d", v, len(compatMigrations))
	}
	if got := reviewFullDump(t, p+".pre-compat9.bak"); !reflect.DeepEqual(got, before) {
		t.Fatal("backup is not the complete compat8 database")
	}
	after := reviewFullDump(t, p)
	for table, want := range before {
		switch table {
		case "tasks_compat", "owner_threads", "owner_messages", "sqlite_sequence":
			continue
		}
		if !sameAfterLaterCompat(table, after[table], want) {
			t.Errorf("compat9 changed %s:\n%s\n---\n%s", table, want, after[table])
		}
	}
	if len(after) != len(before)+1 { // question_messages, compat 10
		t.Errorf("tables %d -> %d", len(before), len(after))
	}
	data := func(s string) string { return s[strings.LastIndex(s, "\n")+1:] }
	if got, want := data(after["owner_messages"]), data(before["owner_messages"]); got != want {
		t.Errorf("messages changed:\n%s\n---\n%s", want, got)
	}
	threads := liveTasksSQL(t, p)
	defer func() { _ = threads.Close() }()
	rows, err := threads.Query(`SELECT id, owner_a, owner_b, name_a, name_b, state, burst, state_at, created_at, updated_at, subject FROM owner_threads ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var id, burst, stateAt, created, updated int64
		var a, b, na, nb, state, subject string
		if err := rows.Scan(&id, &a, &b, &na, &nb, &state, &burst, &stateAt, &created, &updated, &subject); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%d|%s|%s|%s|%s|%s|%d|%d|%d|%d|%q", id, a, b, na, nb, state, burst, stateAt, created, updated, subject))
	}
	_ = rows.Close()
	want := []string{
		`3|own_infra|own_moa|Infra|moa|open|2|0|1000|1200|""`,
		`5|own_moa|own_web|moa|Web|paused_limit|12|1500|1100|1500|""`,
		`9|own_infra|own_web|Infra|Web|stopped|1|1600|1300|1600|""`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("threads after compat9:\n%v\nwant\n%v", got, want)
	}
	var fkTable string
	if err := threads.QueryRow(`SELECT "table" FROM pragma_foreign_key_list('owner_messages')`).Scan(&fkTable); err != nil || fkTable != "owner_threads" {
		t.Fatalf("owner_messages references %q (%v)", fkTable, err)
	}
	var bad int
	seqRows, err := threads.Query(`SELECT name, seq FROM sqlite_sequence ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var seqs []string
	for seqRows.Next() {
		var name string
		var seq int64
		if err := seqRows.Scan(&name, &seq); err != nil {
			t.Fatal(err)
		}
		seqs = append(seqs, fmt.Sprintf("%s=%d", name, seq))
	}
	_ = seqRows.Close()
	if want := []string{"owner_messages=30", "owner_threads=20", "task_comments=2", "task_occurrences=2", "task_subtasks=2", "tasks=8"}; !reflect.DeepEqual(seqs, want) {
		t.Fatalf("sequences = %v, want %v", seqs, want)
	}
	if err := threads.QueryRow(`SELECT count(*) FROM pragma_foreign_key_check`).Scan(&bad); err != nil || bad != 0 {
		t.Fatalf("foreign key check: %d %v", bad, err)
	}
	for _, idx := range []string{"owner_threads_pair", "owner_threads_b", "owner_messages_thread", "owner_messages_notice"} {
		var n int
		if err := threads.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, idx).Scan(&n); err != nil || n != 1 {
			t.Fatalf("index %s: %d %v", idx, n, err)
		}
	}

	// The paused and stopped threads still hold, and Let them continue still
	// delivers what they kept.
	th, msgs, err := r.OwnerThread(bg, 5)
	if err != nil || th.State != ThreadPausedLimit || th.Held != 1 || len(msgs) != 1 || msgs[0].Body != "turn 13" {
		t.Fatalf("paused thread = %+v %+v %v", th, msgs, err)
	}
	if got, err := r.OwnerMessageByNotice(bg, "tn_o2"); err != nil || got.ID != 11 || !got.Final || got.TaskID != 4 {
		t.Fatalf("by notice = %+v %v", got, err)
	}
	// The pair's thread closed with a final message: the next one opens a
	// new thread, and a subject opens yet another, with fresh ids.
	next := sendOwner(t, r, ownerMoa, ownerInfra, "after the migration")
	topic := sendOwnerIn(t, r, ownerMoa, ownerInfra, OwnerMessageInput{Body: "topic", Subject: "Topic"})
	if next.Thread.ID <= 20 || topic.Thread.ID <= next.Thread.ID || next.Message.ID <= 30 {
		t.Fatalf("ids reused: thread %d, %d message %d", next.Thread.ID, topic.Thread.ID, next.Message.ID)
	}
	if list, _ := r.OwnerThreads(bg, ownerMoa.ID); len(list) != 4 {
		t.Fatalf("moa's threads = %+v", list)
	}
	// Deleting a thread still cascades to its messages.
	if _, err := threads.Exec(`DELETE FROM owner_threads WHERE id = 9`); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := threads.QueryRow(`SELECT count(*) FROM owner_messages WHERE thread_id = 9`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("cascade: %d left %v", left, err)
	}
}

// A compat 8 binary opens a compat 9 database for writing (tasks keep
// working) and cannot write a message between owners: its upsert names a
// constraint compat 9 removed, so it fails and writes nothing.
func TestOwnerThreadsCompat9OldBinaryFailsClosed(t *testing.T) {
	p := compat8OwnerFixture(t)
	r := openRepo(t, p)
	sendOwnerIn(t, r, ownerMoa, ownerInfra, OwnerMessageInput{Body: "x", Subject: "Second"})
	_ = r.Close()
	old := liveTasksSQL(t, p)
	defer func() { _ = old.Close() }()
	if tooNew, err := migrateWith(old, p, migrations, compatMigrations[:8]); err != nil || tooNew {
		t.Fatalf("compat8 binary rejected compat9: %v %v", tooNew, err)
	}
	if _, err := old.Exec(`INSERT INTO owner_threads(owner_a, owner_b, name_a, name_b, state, burst, created_at, updated_at)
		VALUES ('own_infra','own_moa','Infra','moa','open',0,1,1)
		ON CONFLICT(owner_a, owner_b) DO UPDATE SET updated_at = excluded.updated_at`); err == nil {
		t.Fatal("the old upsert succeeded on compat 9")
	}
	var n int
	if err := old.QueryRow(`SELECT count(*) FROM owner_threads WHERE owner_a='own_infra' AND owner_b='own_moa'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("pair threads = %d %v", n, err)
	}
	if _, err := old.Exec(`INSERT INTO task_notifications(id,task_id,kind,recipient_session_id,deliver,method,title,body,state,created_at,updated_at)
		VALUES ('tn_old',4,'assigned','s1','wake','run','t','b','pending',2000,2000)`); err != nil {
		t.Fatalf("compat8 binary cannot write the outbox: %v", err)
	}
}

// When the backup before compat 9 fails, the database stays at compat 8 and
// is read without a subject column: reads still work.
func TestOwnerThreadsReadOnlyCompat8StillReads(t *testing.T) {
	p := compat8OwnerFixture(t)
	if err := os.Mkdir(p+".pre-compat9.bak", 0o700); err != nil {
		t.Fatal(err)
	}
	r := openRepo(t, p)
	list, err := r.OwnerThreads(bg, "own_moa")
	if err != nil || len(list) != 2 || list[0].Subject != "" {
		t.Fatalf("read-only threads = %+v %v", list, err)
	}
	if _, msgs, err := r.OwnerThread(bg, 3); err != nil || len(msgs) != 2 {
		t.Fatalf("read-only thread = %+v %v", msgs, err)
	}
	if got, err := r.OwnerMessageByNotice(bg, "tn_o1"); err != nil || got.ID != 10 {
		t.Fatalf("read-only by notice = %+v %v", got, err)
	}
	if _, err := r.SendOwnerMessage(bg, ownerMoa, ownerInfra, OwnerMessageInput{Body: "x"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("write on a read-only database: %v", err)
	}
	if v := compatVersion(t, p); v != 8 {
		t.Fatalf("compat=%d", v)
	}
}
