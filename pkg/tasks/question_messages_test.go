package tasks

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/e-aleixandre/moa/pkg/askuser"
)

func renderAsk(q Question, body string) (string, string) { return "about " + q.ID, body }

func openQuestion(t *testing.T, r *Repo, session, call string) Question {
	t.Helper()
	q, _, err := r.InsertQuestion(bg, newQuestion(session, call))
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func messageNotices(t *testing.T, r *Repo) []Notice {
	t.Helper()
	ns, err := r.queryNotices(bg, "kind = 'question_message' ORDER BY rowid")
	if err != nil {
		t.Fatal(err)
	}
	return ns
}

// Asking about a question leaves it open and unanswered, queues exactly one
// message for the session, and a repeated send is the same message.
func TestQuestionThreadAskDoesNotAnswerAndIsIdempotent(t *testing.T) {
	r := newRepo(t)
	q := newQuestion("s1", "tc")
	q.RequiresTap = true
	if _, _, err := r.InsertQuestion(bg, q); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := r.AskAboutQuestion(bg, "s1", q.ID, "c1", "yes, do it", renderAsk); err != nil {
			t.Fatal(err)
		}
	}
	got, err := r.GetQuestion(bg, q.ID)
	if err != nil || got.State != QuestionOpen || !got.RequiresTap || got.EventID != "" || got.Work != "" {
		t.Fatalf("question after a thread message = %+v, %v", got, err)
	}
	if ns := messageNotices(t, r); len(ns) != 1 || ns[0].Text != "yes, do it" || ns[0].Deliver != DeliverWake || ns[0].TaskID != 0 {
		t.Fatalf("notices = %+v", ns)
	}
	// A call that runs again says it once, and says that it did not add it.
	for i := range 2 {
		if added, err := r.ReplyAboutQuestion(bg, "s1", q.ID, "m:tc2", "It costs 45 €."); err != nil || added != (i == 0) {
			t.Fatalf("reply %d = %v, %v", i, added, err)
		}
	}
	// Another process reads the same thread, in order.
	thread, err := openRepo(t, r.Path()).QuestionThread(bg, q.ID)
	if err != nil || len(thread) != 2 || thread[0].Role != QuestionRoleUser || thread[1].Role != QuestionRoleAgent || thread[0].NoticeState != NoticePending {
		t.Fatalf("thread = %+v, %v", thread, err)
	}
	if err := r.AskAboutQuestion(bg, "other", q.ID, "c9", "x", renderAsk); !errors.Is(err, ErrQuestionNotFound) {
		t.Fatalf("another session's question: %v", err)
	}
}

// A question that closes unanswered cancels what was not delivered; an
// answered one still delivers it, before the answer.
func TestQuestionThreadFollowsTheQuestionsEnd(t *testing.T) {
	for _, to := range []QuestionState{QuestionDismissed, QuestionWithdrawn, QuestionInvalidated} {
		r := newRepo(t)
		q := openQuestion(t, r, "s1", "tc")
		if err := r.AskAboutQuestion(bg, "s1", q.ID, "c1", "why?", renderAsk); err != nil {
			t.Fatal(err)
		}
		if _, _, err := r.CloseQuestion(bg, "s1", q.ID, to, ""); err != nil {
			t.Fatal(err)
		}
		if ns := messageNotices(t, r); ns[0].State != NoticeFailed || ns[0].Reason != ReasonQuestionClosed {
			t.Fatalf("%s: notice = %+v", to, ns[0])
		}
		var conflict *ErrQuestionConflict
		if err := r.AskAboutQuestion(bg, "s1", q.ID, "c2", "again?", renderAsk); !errors.As(err, &conflict) || conflict.State != to {
			t.Fatalf("%s: a late message: %v", to, err)
		}
		if err := r.AskAboutQuestion(bg, "s1", q.ID, "c1", "why?", renderAsk); err != nil {
			t.Fatalf("%s: retrying an accepted send: %v", to, err)
		}
	}
	r := newRepo(t)
	q := openQuestion(t, r, "s1", "tc")
	if err := r.AskAboutQuestion(bg, "s1", q.ID, "c1", "why?", renderAsk); err != nil {
		t.Fatal(err)
	}
	if _, err := r.AnswerQuestion(bg, "s1", q.ID, []string{"yes"}, human, renderTest); err != nil {
		t.Fatal(err)
	}
	open, err := r.OpenNotices(bg)
	if err != nil || len(open) != 2 || open[0].Kind != NoticeQuestionMessage || open[1].Kind != NoticeQuestionAnswer {
		t.Fatalf("outbox = %+v, %v", open, err)
	}
	// A rewind that abandons the answer abandons the message with it.
	if _, err := r.AbandonQuestionAnswer(bg, open[1].ID, ReasonRewound); err != nil {
		t.Fatal(err)
	}
	if open, _ = r.OpenNotices(bg); len(open) != 0 {
		t.Fatalf("outbox after the branch was left = %+v", open)
	}
}

// Stop keeps the message but removes the turn it would have started; deleting
// the session removes the thread.
func TestQuestionThreadStopAndDelete(t *testing.T) {
	r := newRepo(t)
	q := openQuestion(t, r, "s1", "tc")
	if err := r.AskAboutQuestion(bg, "s1", q.ID, "c1", "why?", renderAsk); err != nil {
		t.Fatal(err)
	}
	if _, err := r.FenceQuestionAnswers(bg, "s1", true, nil); err != nil {
		t.Fatal(err)
	}
	if ns := messageNotices(t, r); ns[0].Method != MethodAppend || ns[0].State != NoticePending {
		t.Fatalf("after Stop: %+v", ns[0])
	}
	if _, err := r.SettleSessionDeleted(bg, "s1"); err != nil {
		t.Fatal(err)
	}
	if thread, err := r.QuestionThread(bg, q.ID); err != nil || len(thread) != 0 {
		t.Fatalf("thread of a deleted session = %+v, %v", thread, err)
	}
	if ns := messageNotices(t, r); ns[0].State != NoticeFailed || ns[0].Reason != ReasonSessionDeleted {
		t.Fatalf("notice of a deleted session = %+v", ns[0])
	}
}

// A new version takes the old one's place at once: the old cannot be
// answered, the thread follows, and a retried call replaces nothing twice.
func TestReplaceQuestion(t *testing.T) {
	r := newRepo(t)
	a := openQuestion(t, r, "s1", "tc1")
	if err := r.AskAboutQuestion(bg, "s1", a.ID, "c1", "why?", renderAsk); err != nil {
		t.Fatal(err)
	}
	next := newQuestion("s1", "tc2")
	next.Questions = []askuser.Question{{Text: "Deploy?", Options: []string{"yes", "tomorrow"}, Case: &askuser.Case{Recommended: "tomorrow"}}}
	b, existed, err := r.PostQuestion(bg, next, PostOptions{Replaces: a.ID})
	if err != nil || existed {
		t.Fatalf("replace: existed=%v err=%v", existed, err)
	}
	if again, existed, err := r.PostQuestion(bg, next, PostOptions{Replaces: a.ID}); err != nil || !existed || again.ID != b.ID {
		t.Fatalf("retried replace = %+v existed=%v err=%v", again, existed, err)
	}
	var conflict *ErrQuestionConflict
	if _, err := r.AnswerQuestion(bg, "s1", a.ID, []string{"yes"}, human, renderTest); !errors.As(err, &conflict) {
		t.Fatalf("answering the old version: %v", err)
	}
	c, _, err := r.PostQuestion(bg, newQuestion("s1", "tc3"), PostOptions{Replaces: b.ID})
	if err != nil {
		t.Fatal(err)
	}
	if latest, err := r.LatestVersion(bg, a.ID); err != nil || latest.ID != c.ID {
		t.Fatalf("latest of %s = %s, %v", a.ID, latest.ID, err)
	}
	earlier, err := r.EarlierVersions(bg)
	if err != nil || !slices.Contains(earlier[c.ID], a.ID) || !slices.Contains(earlier[c.ID], b.ID) || len(earlier) != 1 {
		t.Fatalf("earlier versions = %v, %v", earlier, err)
	}
	threads, err := r.OpenQuestionThreads(bg)
	if err != nil || len(threads[c.ID]) != 1 {
		t.Fatalf("threads = %+v, %v", threads, err)
	}
	if _, _, err := r.PostQuestion(bg, newQuestion("s1", "tc4"), PostOptions{Replaces: a.ID}); !errors.As(err, &conflict) {
		t.Fatalf("replacing a closed question: %v", err)
	}
	if _, _, err := r.PostQuestion(bg, newQuestion("s2", "tc5"), PostOptions{Replaces: c.ID}); !errors.Is(err, ErrQuestionNotFound) {
		t.Fatalf("replacing another session's question: %v", err)
	}
}

// Messages racing an answer, a dismissal and a replacement from two
// processes: whatever order the database picks, an accepted message of a
// dismissed question is never left to deliver, and a rejected one leaves
// nothing.
func TestQuestionThreadRaces(t *testing.T) {
	for i := range 20 {
		r := newRepo(t)
		q := openQuestion(t, r, "s1", "tc")
		other := openRepo(t, r.Path())
		accepted := make([]bool, 4)
		var wg sync.WaitGroup
		for n := range accepted {
			wg.Add(1)
			go func() {
				defer wg.Done()
				repo := r
				if n%2 == 1 {
					repo = other
				}
				err := repo.AskAboutQuestion(bg, "s1", q.ID, fmt.Sprint("c", n), "why?", renderAsk)
				var conflict *ErrQuestionConflict
				if err != nil && !errors.As(err, &conflict) {
					t.Errorf("ask: %v", err)
				}
				accepted[n] = err == nil
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			var err error
			switch i % 3 {
			case 0:
				_, err = other.AnswerQuestion(bg, "s1", q.ID, []string{"yes"}, human, renderTest)
			case 1:
				_, _, err = other.CloseQuestion(bg, "s1", q.ID, QuestionDismissed, "")
			case 2:
				_, _, err = other.PostQuestion(bg, newQuestion("s1", "tc2"), PostOptions{Replaces: q.ID})
			}
			if err != nil {
				t.Errorf("close: %v", err)
			}
		}()
		wg.Wait()
		n := 0
		for _, ok := range accepted {
			if ok {
				n++
			}
		}
		ns := messageNotices(t, r)
		if len(ns) != n {
			t.Fatalf("round %d: %d accepted, %d notices", i, n, len(ns))
		}
		for _, notice := range ns {
			if want := map[bool]string{true: NoticeFailed, false: NoticePending}[i%3 == 1]; notice.State != want {
				t.Fatalf("round %d: notice %+v, want %s", i, notice, want)
			}
		}
	}
}

// Going back to the binary before compat 10: it opens the database for
// writing, reads an open case as a plain question, answers it, and its outbox
// scan still sees the undelivered message; coming back loses nothing.
func TestCompat10OldBinaryKeepsQuestions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cfg", DatabaseName)
	r := openRepo(t, path)
	q := newQuestion("s1", "tc")
	q.Questions[0].Context = "Staging is green."
	q.Questions[0].Case = &askuser.Case{Recommended: "yes", Material: []askuser.Material{{Kind: askuser.MaterialPage, Title: "Page", URL: "/x"}}}
	if _, _, err := r.InsertQuestion(bg, q); err != nil {
		t.Fatal(err)
	}
	if err := r.AskAboutQuestion(bg, "s1", q.ID, "c1", "why?", renderAsk); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if v := pragmaInt(t, path, "PRAGMA user_version"); v != 4 {
		t.Fatalf("user_version = %d, want 4", v)
	}
	old, err := sql.Open("sqlite", dsn(path, true))
	if err != nil {
		t.Fatal(err)
	}
	if tooNew, err := migrateWith(old, path, migrations, compatMigrations[:9]); err != nil || tooNew {
		t.Fatalf("compat 9 binary on compat 10: tooNew=%v err=%v", tooNew, err)
	}
	// What that binary writes when the user answers.
	if _, err := old.Exec(`UPDATE questions SET state = 'answered', answers_json = '["yes"]', closed_at = 1, updated_at = 1 WHERE id = ?`, q.ID); err != nil {
		t.Fatal(err)
	}
	var open int
	if err := old.QueryRow(`SELECT count(*) FROM task_notifications WHERE state = 'pending' AND body = 'why?'`).Scan(&open); err != nil || open != 1 {
		t.Fatalf("undelivered messages seen by the old binary = %d, %v", open, err)
	}
	_ = old.Close()
	back := openRepo(t, path)
	got, err := back.GetQuestion(bg, q.ID)
	if err != nil || got.State != QuestionAnswered || got.Questions[0].Case == nil || got.Questions[0].Case.Recommended != "yes" {
		t.Fatalf("after coming back: %+v, %v", got, err)
	}
	if thread, err := back.QuestionThread(bg, q.ID); err != nil || len(thread) != 1 {
		t.Fatalf("thread after coming back: %+v, %v", thread, err)
	}
}

// The thread has an end for each side, a repeated send still succeeds past it,
// and the agent can answer the last thing the user was let ask.
func TestQuestionThreadLimit(t *testing.T) {
	r := newRepo(t)
	q := openQuestion(t, r, "s1", "tc")
	for i := range MaxQuestionUserMessages {
		if err := r.AskAboutQuestion(bg, "s1", q.ID, fmt.Sprint("c", i), "why?", renderAsk); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.AskAboutQuestion(bg, "s1", q.ID, "more", "why?", renderAsk); !errors.Is(err, ErrQuestionThreadFull) {
		t.Fatalf("one more = %v", err)
	}
	if err := r.AskAboutQuestion(bg, "s1", q.ID, "c0", "why?", renderAsk); err != nil {
		t.Fatalf("a retry = %v", err)
	}
	if n := len(messageNotices(t, r)); n != MaxQuestionUserMessages {
		t.Fatalf("%d notices", n)
	}
	for i := range MaxQuestionAgentMessages {
		if _, err := r.ReplyAboutQuestion(bg, "s1", q.ID, fmt.Sprint("a", i), "because"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.ReplyAboutQuestion(bg, "s1", q.ID, "a-more", "because"); !errors.Is(err, ErrQuestionThreadFull) {
		t.Fatalf("one more reply = %v", err)
	}
}

// A withdrawal reason is the model's text: one written like a replacement does
// not make the question point at another.
func TestWithdrawReasonCannotNameAReplacement(t *testing.T) {
	r := newRepo(t)
	a := openQuestion(t, r, "s1", "tc1")
	if _, _, err := r.CloseQuestion(bg, "s1", a.ID, QuestionWithdrawn, "replaced:q_other"); err != nil {
		t.Fatal(err)
	}
	b := openQuestion(t, r, "s1", "tc2")
	c := openQuestion(t, r, "s2", "tc3")
	if _, _, err := r.CloseQuestion(bg, "s2", c.ID, QuestionWithdrawn, "replaced:"+b.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{a.ID, c.ID} {
		if got, err := r.LatestVersion(bg, id); err != nil || got.ID != id || got.ReplacedBy() != "" {
			t.Fatalf("latest of %s = %+v, %v", id, got, err)
		}
	}
	if earlier, err := r.EarlierVersions(bg); err != nil || len(earlier) != 0 {
		t.Fatalf("earlier versions = %v, %v", earlier, err)
	}
}

// Once the agent has no replies left, the user is not let ask into the void.
func TestQuestionThreadEndsWithTheAgentsReplies(t *testing.T) {
	r := newRepo(t)
	q := openQuestion(t, r, "s1", "tc")
	for i := range MaxQuestionAgentMessages {
		if err := r.AskAboutQuestion(bg, "s1", q.ID, "first", "why?", renderAsk); err != nil {
			t.Fatalf("with %d replies: %v", i, err)
		}
		if _, err := r.ReplyAboutQuestion(bg, "s1", q.ID, fmt.Sprint("a", i), "because"); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.AskAboutQuestion(bg, "s1", q.ID, "second", "and?", renderAsk); !errors.Is(err, ErrQuestionThreadFull) {
		t.Fatalf("asking with no replies left = %v", err)
	}
}
