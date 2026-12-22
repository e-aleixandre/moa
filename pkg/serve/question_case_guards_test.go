package serve

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

// The question closes after the dispatcher reserved the message and before it
// is in the session: the row is read again under the session's lock, so what
// was cancelled is not delivered.
func TestCaseThreadDismissBetweenReserveAndAdmit(t *testing.T) {
	f1Isolate(t)
	var mgr atomic.Pointer[Manager]
	var target atomic.Value
	var dismissed atomic.Int32
	hooks := taskSchedulerHooks{beforeAdmit: func(id string) {
		m := mgr.Load()
		if m == nil {
			return
		}
		if n, err := m.tasks.Notice(context.Background(), id); err != nil || n.Kind != tasks.NoticeQuestionMessage {
			return
		}
		if err := m.questions.Dismiss(context.Background(), target.Load().([2]string)[0], target.Load().([2]string)[1]); err != nil {
			t.Errorf("dismiss: %v", err)
		}
		dismissed.Add(1)
	}}
	e := f1NewEnv(t, t.TempDir(), t.TempDir(), &f1Provider{script: caseScript(false)}, hooks)
	writeCaseFiles(t, e.root)
	sess := e.session(f1KindHuman)
	e.send(sess, "F1-TRIGGER please ask")
	qid := waitPendingAsk(t, sess).ID
	f1Settle(t, sess)
	target.Store([2]string{sess.ID, qid})
	mgr.Store(e.mgr)
	before := e.prov.count()
	if code := askAbout(t, e, sess.ID, qid, "c1", "why?"); code != http.StatusNoContent {
		t.Fatalf("ask = %d", code)
	}
	pollUntil(t, f1Guard, "the dismissal in between", func() bool { return dismissed.Load() == 1 })
	if !f1Stable(500*time.Millisecond, func() bool { return e.prov.count() == before && len(threadMessages(sess.History())) == 0 }) {
		t.Fatal("a cancelled message reached the session")
	}
}

// While a Stop could not be saved, asking is refused as answering is: the
// message would be covered by that Stop once it is. The same send succeeds
// afterwards, and each message is in the conversation once.
func TestCaseThreadRefusedWhileAStopIsNotSaved(t *testing.T) {
	e, sess, qid := openCase(t, false)
	e.send(sess, "F1-HOLD work")
	pollUntil(t, f1Guard, "a run", func() bool { return sess.runtime.Context().Agent.IsRunning() })
	db, err := sql.Open("sqlite", "file:"+e.mgr.tasks.Path()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck
	// Only the Stop's own write fails: keeping the discarded steer also clears
	// its steer_id.
	if _, err := db.Exec(`CREATE TRIGGER no_fence BEFORE UPDATE OF method ON task_notifications
		WHEN NEW.kind = 'question_message' AND NEW.method = 'append' AND NEW.steer_id IS OLD.steer_id BEGIN SELECT RAISE(ABORT, 'x'); END`); err != nil {
		t.Fatal(err)
	}
	if code := askAbout(t, e, sess.ID, qid, "c0", "why?"); code != http.StatusNoContent {
		t.Fatalf("ask = %d", code)
	}
	pollUntil(t, f1Guard, "the message queued", func() bool {
		steers, _ := bus.QueryTyped[bus.GetPendingSteers, []core.SteerItem](sess.runtime.Bus, bus.GetPendingSteers{})
		return len(steers) == 1
	})
	// The dispatcher keeps the discarded steer once it can: that write would
	// also settle what the Stop could not.
	e.mgr.notices.mu.Lock()
	_ = e.mgr.Cancel(sess.ID)
	_, barred := e.mgr.questions.unfenced.Load(sess.ID)
	refused := askAbout(t, e, sess.ID, qid, "c1", "again?")
	_, err = db.Exec(`DROP TRIGGER no_fence`)
	e.mgr.notices.mu.Unlock()
	if !barred || err != nil {
		t.Fatalf("the Stop was saved, nothing to test (%v)", err)
	}
	if refused != http.StatusServiceUnavailable {
		t.Fatalf("asking while the Stop is not saved = %d, want 503", refused)
	}
	if code := askAbout(t, e, sess.ID, qid, "c1", "again?"); code != http.StatusNoContent {
		t.Fatalf("the same send once saved = %d", code)
	}
	thread, err := e.mgr.tasks.QuestionThread(context.Background(), qid)
	if err != nil || len(thread) != 2 {
		t.Fatalf("thread = %+v, %v", thread, err)
	}
	pollUntil(t, 4*f1Guard, "both messages", func() bool { return len(threadMessages(sess.History())) == 2 })
	if !f1Stable(500*time.Millisecond, func() bool { return len(threadMessages(sess.History())) == 2 }) {
		t.Fatal("a message arrived twice")
	}
	_ = e.mgr.Cancel(sess.ID) // the fixture holds the run that reads them
}

// Replacing a question hangs up the call about the version that is gone.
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
}

func attachmentRefs(t *testing.T, e *f1Env) (n int) {
	t.Helper()
	blobs := filepath.Join(filepath.Dir(e.mgr.sessionBaseDir), "attachments", "v1", "blobs")
	_ = filepath.WalkDir(blobs, func(_ string, d fs.DirEntry, _ error) error {
		if d != nil && d.Type().IsRegular() {
			n++
		}
		return nil
	})
	return n
}

// The database refuses the question after its files were copied: the copies
// go with it.
func TestCaseCopiesGoWhenTheQuestionIsNotSaved(t *testing.T) {
	f1Isolate(t)
	e := f1NewEnv(t, t.TempDir(), t.TempDir(), &f1Provider{script: f1Script(false)})
	writeCaseFiles(t, e.root)
	sess := e.session(f1KindHuman)
	db, err := sql.Open("sqlite", "file:"+e.mgr.tasks.Path()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck
	// The first post creates the database; its question is closed after.
	first := runAsk(t, sess, map[string]any{"questions": []any{map[string]any{"question": "?"}}})
	if first.IsError {
		t.Fatal(resultText(first))
	}
	open, _ := e.mgr.questions.Open(context.Background(), sess.ID)
	if err := e.mgr.questions.Dismiss(context.Background(), sess.ID, open[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER no_insert BEFORE INSERT ON questions BEGIN SELECT RAISE(ABORT, 'x'); END`); err != nil {
		t.Fatal(err)
	}
	if res := runAsk(t, sess, caseArgs(false)); !res.IsError {
		t.Fatalf("posted: %s", resultText(res))
	}
	if n := attachmentRefs(t, e); n != 0 {
		t.Fatalf("%d copies left by a question that was not saved", n)
	}
	if _, err := db.Exec(`DROP TRIGGER no_insert`); err != nil {
		t.Fatal(err)
	}
	if res := runAsk(t, sess, caseArgs(false)); res.IsError || attachmentRefs(t, e) != 2 {
		t.Fatalf("after: %s, %d copies", resultText(res), attachmentRefs(t, e))
	}
}

// Each file is within its limit and all of them together are not.
func TestCaseMaterialTotalLimit(t *testing.T) {
	f1Isolate(t)
	e := f1NewEnv(t, t.TempDir(), t.TempDir(), &f1Provider{script: f1Script(false)})
	sess := e.session(f1KindHuman)
	images := []any{}
	for i := range 5 {
		name := fmt.Sprintf("big-%d.png", i)
		data := append(append([]byte{}, casePNG...), make([]byte, maxCaseImageBytes-len(casePNG))...)
		data[len(data)-1] = byte(i)
		if err := os.WriteFile(filepath.Join(e.root, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
		images = append(images, map[string]any{"path": name})
	}
	post := func(images []any) core.Result {
		return runAsk(t, sess, map[string]any{"questions": []any{map[string]any{"question": "?", "case": map[string]any{
			"material": []any{map[string]any{"kind": "images", "title": "t", "images": images}}}}}})
	}
	if res := post(images); !res.IsError || !strings.Contains(resultText(res), "32 MB") {
		t.Fatalf("40 MB = %s", resultText(res))
	}
	if n := attachmentRefs(t, e); n != 0 {
		t.Fatalf("%d copies left", n)
	}
	if res := post(images[:4]); res.IsError {
		t.Fatalf("exactly 32 MB = %s", resultText(res))
	}
}

// A question is only reachable through the session that asked it.
func TestCaseFromAnotherSessionIsNotFound(t *testing.T) {
	e, sess, qid := openCase(t, false)
	other := e.session(f1KindHuman)
	url := forYouQuestion(t, e).Questions[0].Case.Material[1].URL
	for path, want := range map[string]int{
		"/api/sessions/" + sess.ID + "/questions/" + qid:  http.StatusOK,
		"/api/sessions/" + other.ID + "/questions/" + qid: http.StatusNotFound,
		url: http.StatusOK,
		strings.Replace(url, sess.ID, other.ID, 1): http.StatusNotFound,
	} {
		if code := getJSON(t, e, path, nil); code != want && !(path == url && code == http.StatusOK) {
			t.Errorf("GET %s = %d, want %d", path, code, want)
		}
	}
	if code := askAbout(t, e, other.ID, qid, "c1", "x"); code != http.StatusNotFound {
		t.Errorf("asking through another session = %d", code)
	}
	for _, args := range []map[string]any{
		{"action": "reply", "question_id": qid, "text": "x"},
		{"replaces": qid, "questions": []any{map[string]any{"question": "?"}}},
	} {
		if res := runAsk(t, other, args); !res.IsError {
			t.Errorf("another session: %s", resultText(res))
		}
	}
	if q := f1QuestionState(t, e, qid); q.State != tasks.QuestionOpen {
		t.Errorf("question = %+v", q)
	}
}
