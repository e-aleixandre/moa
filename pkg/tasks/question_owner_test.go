package tasks

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	if n, err := r.PassDueQuestions(bg); err != nil || n != 0 {
		t.Fatalf("passed early: %d, %v", n, err)
	}
	move(time.Second)
	n, err := r.PassDueQuestions(bg)
	if got := reread(t, r, q.ID); err != nil || n != 1 || got.OwnerState != OwnerPassed || got.OwnerReason != OwnerTimeout || !got.AlertDue {
		t.Fatalf("passed %d, %v: %+v", n, err, got)
	}
	if err := r.AlertSent(bg, q.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := r.PassDueQuestions(bg); err != nil || n != 0 {
		t.Fatalf("passed twice: %d, %v", n, err)
	}
	if due, err := r.DueAlerts(bg); err != nil || len(due) != 0 {
		t.Fatalf("alerts still due = %+v, %v", due, err)
	}
	// Late is still allowed: the first answer wins.
	if _, err := r.AnswerQuestion(bg, "child", q.ID, []string{"yes"}, moaOwner, renderTest); err != nil {
		t.Fatal(err)
	}
}

// deployConsent is the query of the deploy guard (~/.config/moa/hooks): which
// closed questions count as the user's own tap.
func deployConsent(t *testing.T, r *Repo) (ids []string) {
	t.Helper()
	db, err := sql.Open("sqlite", dsn(r.Path(), true))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query(`SELECT id, responder_json FROM questions WHERE state = 'answered' AND requires_tap = 1 AND closed_at >= 0 ORDER BY closed_at DESC LIMIT 10`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, responder string
		if err := rows.Scan(&id, &responder); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(responder, `"kind":"user"`) {
			ids = append(ids, id)
		}
	}
	return ids
}

// The user consented to the words they read, once. The original ends with
// their answer relayed, which is nobody's consent to its own words.
func TestAnsweringTheRaisedQuestionRelaysItOnce(t *testing.T) {
	for _, tap := range []bool{false, true} {
		r := newRepo(t)
		original := held(t, r, "child", "tc1")
		raised := raiseOf(t, r, original, "tc2", tap)
		if got := reread(t, r, original.ID); got.OwnerState != OwnerRaised || got.State != QuestionOpen || got.RequiresTap {
			t.Fatalf("original = %+v", got)
		}
		if _, err := r.AnswerQuestion(bg, "owner", raised.ID, []string{"no"}, human, renderTest); err != nil {
			t.Fatal(err)
		}
		got := reread(t, r, original.ID)
		if got.State != QuestionAnswered || got.AnsweredThrough() != raised.ID || got.Responder.By != askuser.ResponderUser || got.RequiresTap || got.Work != WorkDue {
			t.Fatalf("original = %+v", got)
		}
		consent := deployConsent(t, r)
		if want := map[bool]int{false: 0, true: 1}[tap]; len(consent) != want || tap && consent[0] != raised.ID {
			t.Fatalf("tap=%v: consent = %v, want only the question the user read", tap, consent)
		}
		if a, b := answersTo(t, r, "child"), answersTo(t, r, "owner"); a != 1 || b != 1 {
			t.Fatalf("answers: child %d, owner %d", a, b)
		}
	}
}

// While the user is being asked, neither half is the owner's to answer.
func TestOwnerAnswersNeitherHalfOfARaisedPair(t *testing.T) {
	r := newRepo(t)
	original := held(t, r, "child", "tc1")
	raised := raiseOf(t, r, original, "tc2", false)
	if _, err := r.AnswerQuestion(bg, "child", original.ID, []string{"yes"}, moaOwner, renderTest); !errors.Is(err, ErrRaisedToUser) {
		t.Fatalf("original = %v", err)
	}
	if _, err := r.AnswerQuestion(bg, "owner", raised.ID, []string{"yes"}, moaOwner, renderTest); !errors.Is(err, ErrRaisedToUser) {
		t.Fatalf("raised = %v", err)
	}
	if _, _, err := r.CloseQuestion(bg, "owner", raised.ID, QuestionWithdrawn, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := r.AnswerQuestion(bg, "child", original.ID, []string{"yes"}, moaOwner, renderTest); err != nil {
		t.Fatalf("after withdrawing = %v", err)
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
			if err := r.DetachQuestions(bg, o.SessionID); err != nil {
				return err
			}
			if got, err := r.GetQuestion(bg, q.ID); err != nil || got.State != QuestionOpen {
				return fmt.Errorf("detaching closed what the user is reading: %+v, %v", got, err)
			}
			_, _, err := r.CloseQuestion(bg, "owner", q.ID, QuestionWithdrawn, "")
			return err
		}, QuestionOpen, OwnerPassed, OwnerDetached},
		{"owner's conversation deleted", func(r *Repo, _, _ Question) error { return r.SettleDeletedSessionQuestions(bg, "owner") }, QuestionOpen, OwnerHeld, ""},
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
			if got.AlertDue != (c.owner == OwnerPassed) {
				t.Fatalf("alert due = %v", got.AlertDue)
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
	// Reworded, a raise that needs the tap still does.
	original = held(t, r, "child3", "tc1")
	raised = raiseOf(t, r, original, "tc5", true)
	opts = raising
	opts.Replaces = raised.ID
	reworded, _, err := r.PostQuestion(bg, newQuestion("owner", "tc6"), opts)
	if err != nil || !reworded.RequiresTap || reworded.Raises != original.ID {
		t.Fatalf("reworded raise = %+v, %v", reworded, err)
	}
}

func TestAQuestionIsRaisedOnlyOnce(t *testing.T) {
	r := newRepo(t)
	original := held(t, r, "child", "tc1")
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
	if got := reread(t, r, mine.ID); err != nil || passed != 1 || got.OwnerReason != OwnerNoQuota {
		t.Fatalf("passed = %d, %v: %+v", passed, err, got)
	}
	if left, _ := r.HeldQuestions(bg, ""); len(left) != 1 || left[0].ID != theirs.ID {
		t.Fatalf("held = %+v", left)
	}
}

// The user answers from two devices at once, through either question: one answer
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
			_, errs[1] = other.AnswerQuestion(bg, "child", original.ID, []string{"yes"}, human, renderTest)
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

// A binary from before this migration closes one half of a pair and knows
// nothing of the other. Coming back ends the other half as if it had known.
func TestHalfPairsOfAnOlderBinaryAreSettled(t *testing.T) {
	const answered = `UPDATE questions SET state='answered', answers_json='["no"]', responder_json='{"kind":"user"}', closed_at=2, updated_at=2 WHERE id=?`
	const reposted = `INSERT INTO questions(id, session_id, origin_msg_id, origin_tool_call_id, origin_tool, questions_json, requires_tap, state,
		ack_json, asked_at, updated_at, call_due_at, call_state) VALUES ('q_new','owner','m','tc','ask_user','[{"question":"x"}]',0,?,'',3,3,NULL,'')`
	replace := func(t *testing.T, r *Repo, raised Question, state string) {
		oldExec(t, r, `UPDATE questions SET state='withdrawn', reason='replaced:q_new', closed_at=2, updated_at=2 WHERE id=?`, raised.ID)
		oldExec(t, r, reposted, state)
	}
	cases := []struct {
		name          string
		old           func(t *testing.T, r *Repo, original, raised Question)
		original      QuestionState
		owner         OwnerState
		raised        QuestionState
		childAnswers  int
		answerThrough string
	}{
		{"the raised one was answered", func(t *testing.T, r *Repo, _, q Question) { oldExec(t, r, answered, q.ID) },
			QuestionAnswered, OwnerRaised, QuestionAnswered, 1, "raised"},
		{"the original was answered", func(t *testing.T, r *Repo, o, _ Question) { oldExec(t, r, answered, o.ID) },
			QuestionAnswered, OwnerRaised, QuestionWithdrawn, 0, ""},
		{"the raised one was dismissed", func(t *testing.T, r *Repo, _, q Question) {
			oldExec(t, r, `UPDATE questions SET state='dismissed', closed_at=2, updated_at=2 WHERE id=?`, q.ID)
		}, QuestionDismissed, OwnerRaised, QuestionDismissed, 0, ""},
		{"the raised one was withdrawn", func(t *testing.T, r *Repo, _, q Question) {
			oldExec(t, r, `UPDATE questions SET state='withdrawn', closed_at=2, updated_at=2 WHERE id=?`, q.ID)
		}, QuestionOpen, OwnerHeld, QuestionWithdrawn, 0, ""},
		{"the raised one was reworded", func(t *testing.T, r *Repo, _, q Question) { replace(t, r, q, "open") },
			QuestionOpen, OwnerRaised, QuestionWithdrawn, 0, ""},
		{"the raised one was reworded and answered", func(t *testing.T, r *Repo, _, q Question) {
			replace(t, r, q, "open")
			oldExec(t, r, answered, "q_new")
		}, QuestionAnswered, OwnerRaised, QuestionWithdrawn, 1, "q_new"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRepo(t)
			original := held(t, r, "child", "tc1")
			raised := raiseOf(t, r, original, "tc2", false)
			c.old(t, r, original, raised)
			for range 2 { // settling twice changes nothing
				if _, err := r.SettleHalfPairs(bg, renderTest); err != nil {
					t.Fatal(err)
				}
			}
			got := reread(t, r, original.ID)
			if got.State != c.original || got.OwnerState != c.owner {
				t.Fatalf("original = %+v", got)
			}
			if q := reread(t, r, raised.ID); q.State != c.raised {
				t.Fatalf("raised = %+v", q)
			}
			if n := answersTo(t, r, "child"); n != c.childAnswers {
				t.Fatalf("the session got %d answers, want %d", n, c.childAnswers)
			}
			through := c.answerThrough
			if through == "raised" {
				through = raised.ID
			}
			if got.State == QuestionAnswered && got.AnsweredThrough() != through {
				t.Fatalf("answered through %q, want %q", got.AnsweredThrough(), through)
			}
		})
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
