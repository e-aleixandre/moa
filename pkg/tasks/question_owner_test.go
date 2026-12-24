package tasks

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/askuser"
)

var moaOwner = askuser.Responder{Kind: askuser.ResponderOwner, ID: "own_moa", Name: "Moa"}

// at fixes the repository's clock and returns a function that moves it.
func at(t *testing.T, r *Repo) func(time.Duration) {
	t.Helper()
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	r.SetClock(func() time.Time { return now })
	return func(d time.Duration) { now = now.Add(d) }
}

func held(t *testing.T, r *Repo, session, call string) Question {
	t.Helper()
	q := newQuestion(session, call)
	q.OwnerID, q.OwnerState = moaOwner.ID, OwnerHeld
	got, _, err := r.InsertQuestion(bg, q)
	if err != nil || got.OwnerState != OwnerHeld {
		t.Fatalf("held question = %+v, %v", got, err)
	}
	return got
}

var raising = PostOptions{OwnerID: moaOwner.ID, MaxOpen: 5}

func raiseOf(t *testing.T, r *Repo, original Question, call string, tap bool) Question {
	t.Helper()
	q := newQuestion("owner", call)
	q.RequiresTap = tap
	opts := raising
	opts.Raises = original.ID
	got, _, err := r.PostQuestion(bg, q, opts)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func reread(t *testing.T, r *Repo, id string) Question {
	t.Helper()
	q, err := r.GetQuestion(bg, id)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func answersTo(t *testing.T, r *Repo, session string) int {
	t.Helper()
	return countQuestionRows(t, r.Path(), `SELECT count(*) FROM task_notifications WHERE kind='question_answer' AND recipient_session_id=?`, session)
}

func TestOwnerMayHaveFiveOpenQuestions(t *testing.T) {
	r := newRepo(t)
	first := ""
	for i := range 5 {
		q, _, err := r.PostQuestion(bg, newQuestion("owner", fmt.Sprint("tc", i)), raising)
		if err != nil {
			t.Fatal(err)
		}
		if first == "" {
			first = q.ID
		}
	}
	var full *ErrQuestionOpen
	if _, _, err := r.PostQuestion(bg, newQuestion("owner", "tc5"), raising); !errors.As(err, &full) || full.ID != first {
		t.Fatalf("sixth = %v, want ErrQuestionOpen for %s", err, first)
	}
	opts := raising
	opts.Replaces = first
	if _, _, err := r.PostQuestion(bg, newQuestion("owner", "tc6"), opts); err != nil {
		t.Fatalf("replacing one of five: %v", err)
	}
}

// Without the unique index the bound holds across processes.
func TestQuestionBoundHoldsAcrossProcesses(t *testing.T) {
	r := newRepo(t)
	if _, err := r.Revision(bg); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		other := openRepo(t, r.Path())
		wg.Go(func() { _, _, _ = other.InsertQuestion(bg, newQuestion("s1", fmt.Sprint("tc", i))) })
	}
	wg.Wait()
	if open, err := r.OpenQuestions(bg, "s1"); err != nil || len(open) != 1 {
		t.Fatalf("open = %d, %v, want 1", len(open), err)
	}
}

func TestHeldQuestionPassesToTheUserWhenItsTimeIsUp(t *testing.T) {
	r := newRepo(t)
	move := at(t, r)
	q := held(t, r, "child", "tc1")
	if due, _ := r.NextOwnerDueAt(bg); due != q.AskedAt+OwnerHold.Milliseconds() {
		t.Fatalf("due = %d", due)
	}
	move(OwnerHold - time.Second)
	if passed, err := r.RouteQuestions(bg); err != nil || len(passed) != 0 {
		t.Fatalf("passed early: %+v, %v", passed, err)
	}
	move(time.Second)
	passed, err := r.RouteQuestions(bg)
	if err != nil || len(passed) != 1 || passed[0].OwnerState != OwnerPassed || passed[0].OwnerReason != OwnerTimeout {
		t.Fatalf("passed = %+v, %v", passed, err)
	}
	if again, err := r.RouteQuestions(bg); err != nil || len(again) != 0 {
		t.Fatalf("passed twice: %+v, %v", again, err)
	}
	// Late is still allowed: the first answer wins.
	if _, err := r.AnswerQuestion(bg, "child", q.ID, []string{"yes"}, moaOwner, renderTest); err != nil {
		t.Fatal(err)
	}
}

func TestAnsweringTheRaisedQuestionAnswersTheOriginalOnce(t *testing.T) {
	r := newRepo(t)
	original := held(t, r, "child", "tc1")
	raised := raiseOf(t, r, original, "tc2", false)
	if got := reread(t, r, original.ID); got.OwnerState != OwnerRaised || got.State != QuestionOpen {
		t.Fatalf("original = %+v", got)
	}
	if _, err := r.AnswerQuestion(bg, "owner", raised.ID, []string{"no"}, human, renderTest); err != nil {
		t.Fatal(err)
	}
	got := reread(t, r, original.ID)
	if got.State != QuestionAnswered || got.AnsweredThrough() != raised.ID || got.Responder != human || got.Work != WorkDue {
		t.Fatalf("original = %+v", got)
	}
	var conflict *ErrQuestionConflict
	if _, err := r.AnswerQuestion(bg, "child", original.ID, []string{"yes"}, moaOwner, renderTest); !errors.As(err, &conflict) {
		t.Fatalf("second answer = %v", err)
	}
	if a, b := answersTo(t, r, "child"), answersTo(t, r, "owner"); a != 1 || b != 1 {
		t.Fatalf("answers: child %d, owner %d", a, b)
	}
}

// Whoever ends the original first takes the owner's question off the user's
// screen.
func TestEndingTheOriginalWithdrawsTheRaisedQuestion(t *testing.T) {
	ends := map[string]func(*Repo, Question) error{
		"answered in the session": func(r *Repo, q Question) error {
			_, err := r.AnswerQuestion(bg, "child", q.ID, []string{"yes"}, human, renderTest)
			return err
		},
		"answered by the owner": func(r *Repo, q Question) error {
			_, err := r.AnswerQuestion(bg, "child", q.ID, []string{"yes"}, moaOwner, renderTest)
			return err
		},
		"withdrawn": func(r *Repo, q Question) error {
			_, _, err := r.CloseQuestion(bg, "child", q.ID, QuestionWithdrawn, "moot")
			return err
		},
		"replaced": func(r *Repo, q Question) error {
			_, _, err := r.PostQuestion(bg, newQuestion("child", "tc9"), PostOptions{Replaces: q.ID})
			return err
		},
		"session deleted": func(r *Repo, q Question) error { return r.SettleDeletedSessionQuestions(bg, "child") },
	}
	for name, end := range ends {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			original := held(t, r, "child", "tc1")
			raised := raiseOf(t, r, original, "tc2", false)
			if err := end(r, original); err != nil {
				t.Fatal(err)
			}
			if got := reread(t, r, raised.ID); got.State != QuestionWithdrawn || got.Reason != ReasonOriginalClosed {
				t.Fatalf("raised = %+v", got)
			}
			if n := answersTo(t, r, "owner"); n != 0 {
				t.Fatalf("owner got %d answers", n)
			}
		})
	}
}

func TestEndingTheRaisedQuestionGivesTheOriginalBack(t *testing.T) {
	cases := []struct {
		name   string
		end    func(*Repo, Question, Question) error
		state  QuestionState
		owner  OwnerState
		reason string
	}{
		{"withdrawn", func(r *Repo, _, q Question) error {
			_, _, err := r.CloseQuestion(bg, "owner", q.ID, QuestionWithdrawn, "")
			return err
		}, QuestionOpen, OwnerHeld, ""},
		{"rewound", func(r *Repo, _, q Question) error {
			_, _, err := r.CloseQuestion(bg, "owner", q.ID, QuestionInvalidated, ReasonRewound)
			return err
		}, QuestionOpen, OwnerHeld, ""},
		{"dismissed", func(r *Repo, _, q Question) error {
			_, _, err := r.CloseQuestion(bg, "owner", q.ID, QuestionDismissed, "")
			return err
		}, QuestionDismissed, OwnerRaised, ""},
		{"detached, then withdrawn", func(r *Repo, o, q Question) error {
			if _, err := r.DetachQuestions(bg, o.SessionID); err != nil {
				return err
			}
			if got, err := r.GetQuestion(bg, q.ID); err != nil || got.State != QuestionOpen {
				return fmt.Errorf("detaching closed what the user is reading: %+v, %v", got, err)
			}
			_, _, err := r.CloseQuestion(bg, "owner", q.ID, QuestionWithdrawn, "")
			return err
		}, QuestionOpen, OwnerPassed, OwnerDetached},
		{"owner deleted", func(r *Repo, _, _ Question) error { return r.SettleDeletedSessionQuestions(bg, "owner") }, QuestionOpen, OwnerPassed, OwnerGone},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRepo(t)
			move := at(t, r)
			original := held(t, r, "child", "tc1")
			move(14 * time.Minute)
			raised := raiseOf(t, r, original, "tc2", false)
			if err := c.end(r, original, raised); err != nil {
				t.Fatal(err)
			}
			got := reread(t, r, original.ID)
			if got.State != c.state || got.OwnerState != c.owner || got.OwnerReason != c.reason {
				t.Fatalf("original = %+v", got)
			}
			if c.owner == OwnerHeld && got.OwnerAt != r.now().Add(OwnerHold).UnixMilli() {
				t.Fatalf("the owner did not get a new wait: %d", got.OwnerAt)
			}
		})
	}
}

// The user's tap has no way around it: the owner cannot answer such a
// question, raise it, reword it into an ordinary one, or answer what it raised.
func TestOwnerCannotGetAroundTheUsersTap(t *testing.T) {
	r := newRepo(t)
	tap := newQuestion("child", "tc1")
	tap.RequiresTap, tap.OwnerID, tap.OwnerState = true, moaOwner.ID, OwnerHeld
	tap, _, err := r.InsertQuestion(bg, tap)
	if err != nil || tap.OwnerState != OwnerNone {
		t.Fatalf("a tap question was given to the owner: %+v, %v", tap, err)
	}
	if _, err := r.AnswerQuestion(bg, "child", tap.ID, []string{"yes"}, moaOwner, renderTest); !errors.Is(err, askuser.ErrRequiresTap) {
		t.Fatalf("answer = %v", err)
	}
	opts := raising
	opts.Raises = tap.ID
	if _, _, err := r.PostQuestion(bg, newQuestion("owner", "tc2"), opts); !errors.Is(err, askuser.ErrRequiresTap) {
		t.Fatalf("raise = %v", err)
	}
	if open, _ := r.OpenQuestions(bg, "owner"); len(open) != 0 {
		t.Fatalf("the refused raise left %d questions", len(open))
	}
	// The session rewords it as an ordinary question: it still needs the tap.
	plain := newQuestion("child", "tc3")
	plain.OwnerID, plain.OwnerState = moaOwner.ID, OwnerHeld
	plain, _, err = r.PostQuestion(bg, plain, PostOptions{Replaces: tap.ID})
	if err != nil || !plain.RequiresTap || plain.OwnerState != OwnerNone {
		t.Fatalf("reworded = %+v, %v", plain, err)
	}

	// Raised as an ordinary question: the owner cannot answer its own.
	original := held(t, r, "child2", "tc1")
	raised := raiseOf(t, r, original, "tc4", false)
	if _, err := r.AnswerQuestion(bg, "owner", raised.ID, []string{"yes"}, moaOwner, renderTest); !errors.Is(err, ErrRaisedToUser) {
		t.Fatalf("answering its own = %v", err)
	}
	// Raised as one that needs the tap: neither the original nor a rewording
	// lets the owner decide it any more, not even after withdrawing.
	original = held(t, r, "child3", "tc1")
	raised = raiseOf(t, r, original, "tc5", true)
	if _, err := r.AnswerQuestion(bg, "child3", original.ID, []string{"yes"}, moaOwner, renderTest); !errors.Is(err, askuser.ErrRequiresTap) {
		t.Fatalf("answering behind the tap = %v", err)
	}
	opts = raising
	opts.Replaces = raised.ID
	reworded, _, err := r.PostQuestion(bg, newQuestion("owner", "tc6"), opts)
	if err != nil || !reworded.RequiresTap || reworded.Raises != original.ID {
		t.Fatalf("reworded raise = %+v, %v", reworded, err)
	}
	if _, _, err := r.CloseQuestion(bg, "owner", reworded.ID, QuestionWithdrawn, ""); err != nil {
		t.Fatal(err)
	}
	if got := reread(t, r, original.ID); got.OwnerState != OwnerPassed || got.OwnerReason != OwnerNeedsTap {
		t.Fatalf("a question that needs the tap went back to the owner: %+v", got)
	}
}

func TestOnlyItsOwnerRaisesAQuestionAndOnlyOnce(t *testing.T) {
	r := newRepo(t)
	original := held(t, r, "child", "tc1")
	other := PostOptions{Raises: original.ID, OwnerID: "own_other", MaxOpen: 5}
	if _, _, err := r.PostQuestion(bg, newQuestion("owner2", "tc1"), other); !errors.Is(err, ErrQuestionNotFound) {
		t.Fatalf("another owner = %v", err)
	}
	raised := raiseOf(t, r, original, "tc2", false)
	opts := raising
	opts.Raises = original.ID
	var twice *ErrAlreadyRaised
	if _, _, err := r.PostQuestion(bg, newQuestion("owner", "tc3"), opts); !errors.As(err, &twice) || twice.ID != raised.ID {
		t.Fatalf("raised twice = %v", err)
	}
}

func TestPassOwnerQuestionsLeavesOtherOwnersAlone(t *testing.T) {
	r := newRepo(t)
	mine := held(t, r, "child", "tc1")
	theirs := newQuestion("child2", "tc1")
	theirs.OwnerID, theirs.OwnerState = "own_other", OwnerHeld
	if _, _, err := r.InsertQuestion(bg, theirs); err != nil {
		t.Fatal(err)
	}
	passed, err := r.PassOwnerQuestions(bg, moaOwner.ID, OwnerNoQuota)
	if err != nil || len(passed) != 1 || passed[0].ID != mine.ID || passed[0].OwnerReason != OwnerNoQuota {
		t.Fatalf("passed = %+v, %v", passed, err)
	}
	if left, _ := r.HeldQuestions(bg, ""); len(left) != 1 || left[0].ID != theirs.ID {
		t.Fatalf("held = %+v", left)
	}
}

// The user and the owner answer at once, through either question: one answer
// is kept and each session hears at most once.
func TestSimultaneousAnswersKeepOne(t *testing.T) {
	for i := range 10 {
		r := newRepo(t)
		original := held(t, r, "child", "tc1")
		raised := raiseOf(t, r, original, "tc2", false)
		other := openRepo(t, r.Path())
		errs := make([]error, 2)
		var wg sync.WaitGroup
		wg.Go(func() { _, errs[0] = r.AnswerQuestion(bg, "owner", raised.ID, []string{"no"}, human, renderTest) })
		wg.Go(func() {
			_, errs[1] = other.AnswerQuestion(bg, "child", original.ID, []string{"yes"}, moaOwner, renderTest)
		})
		wg.Wait()
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("round %d: errors %v", i, errs)
		}
		if n := answersTo(t, r, "child"); n != 1 {
			t.Fatalf("round %d: the session got %d answers", i, n)
		}
	}
}

// A binary from before this migration writes the table without its columns:
// what it posts is the user's, and an original it left with nothing raising
// it is not lost.
func TestOlderBinaryQuestionsAreRoutedOnReturn(t *testing.T) {
	r := newRepo(t)
	original := held(t, r, "child", "tc1")
	raised := raiseOf(t, r, original, "tc2", false)
	oldExec(t, r, `UPDATE questions SET state='answered', closed_at=2, updated_at=2 WHERE id=?`, raised.ID)
	oldExec(t, r, `INSERT INTO questions(id, session_id, origin_msg_id, origin_tool_call_id, origin_tool, questions_json, requires_tap, state,
		ack_json, asked_at, updated_at, call_due_at, call_state) VALUES ('q_old','s1','m','tc','ask_user','[{"question":"x"}]',0,'open','',1,1,NULL,'')`)
	if got := reread(t, r, "q_old"); got.OwnerState != OwnerNone || got.WithOwner() {
		t.Fatalf("old question = %+v", got)
	}
	back, err := r.RouteQuestions(bg)
	if err != nil || len(back) != 1 || back[0].ID != original.ID || back[0].OwnerState != OwnerHeld {
		t.Fatalf("released = %+v, %v", back, err)
	}
}

// A database whose compat 11 is pending (its backup failed) still shows its
// questions.
func TestQuestionsReadableBeforeTheOwnerMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), DatabaseName)
	db, err := sql.Open("sqlite", dsn(path, true))
	if err != nil {
		t.Fatal(err)
	}
	if tooNew, err := migrateWith(db, "", migrations, compatMigrations[:10]); err != nil || tooNew {
		t.Fatalf("seed: tooNew=%v err=%v", tooNew, err)
	}
	if _, err := db.Exec(`INSERT INTO questions(id, session_id, origin_msg_id, origin_tool_call_id, origin_tool, questions_json, requires_tap, state,
		ack_json, asked_at, updated_at) VALUES ('q_old','s1','m','tc','ask_user','[{"question":"x"}]',0,'open','',1,1)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if err := os.Mkdir(path+".pre-compat11.bak", 0o700); err != nil {
		t.Fatal(err)
	}
	open, err := openRepo(t, path).AllOpenQuestions(bg)
	if err != nil || len(open) != 1 || open[0].OwnerState != OwnerNone {
		t.Fatalf("open = %+v, %v", open, err)
	}
}
