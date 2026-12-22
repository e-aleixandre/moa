package serve

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
)

// Dismiss takes back what was still queued behind a working run: the model
// neither reads it nor spends a call on it. That holds for a message asked
// about an earlier version of the question.
func TestCaseDismissTakesBackAQueuedMessage(t *testing.T) {
	f1Isolate(t)
	gate := make(chan struct{})
	var read atomic.Int32
	base := caseScript(false)
	e := f1NewEnv(t, t.TempDir(), t.TempDir(), &f1Provider{script: func(req core.Request) <-chan core.AssistantEvent {
		if strings.Contains(f1LastUser(req), "<question_message") {
			read.Add(1)
		}
		if !strings.Contains(f1LastUser(req), "GATED") {
			return base(req)
		}
		ch := make(chan core.AssistantEvent)
		go func() {
			defer close(ch)
			<-gate
			for ev := range f1Text("F1-WORK-DONE") {
				ch <- ev
			}
		}()
		return ch
	}})
	writeCaseFiles(t, e.root)
	sess := e.session(f1KindHuman)
	e.send(sess, "F1-TRIGGER please ask")
	qid := waitPendingAsk(t, sess).ID
	f1Settle(t, sess)
	e.send(sess, "GATED work")
	pollUntil(t, f1Guard, "a run", func() bool { return sess.runtime.Context().Agent.IsRunning() })
	queued := func() int {
		steers, _ := bus.QueryTyped[bus.GetPendingSteers, []core.SteerItem](sess.runtime.Bus, bus.GetPendingSteers{})
		return len(steers)
	}
	if code := askAbout(t, e, sess.ID, qid, "c1", "why?"); code != http.StatusNoContent {
		t.Fatalf("ask = %d", code)
	}
	pollUntil(t, f1Guard, "the message queued", func() bool { return queued() == 1 })
	e.send(sess, "something else from the user")
	pollUntil(t, f1Guard, "both queued", func() bool { return queued() == 2 })
	args := caseArgs(false)
	args["replaces"] = qid
	if res := runAsk(t, sess, args); res.IsError {
		t.Fatal(resultText(res))
	}
	if err := e.mgr.questions.Dismiss(context.Background(), sess.ID, forYouQuestion(t, e).ID); err != nil {
		t.Fatal(err)
	}
	if n := queued(); n != 1 {
		t.Fatalf("%d messages queued after Dismiss, want only the user's other one", n)
	}
	close(gate)
	f1Settle(t, sess)
	pollUntil(t, f1Guard, "the other message read", func() bool {
		return strings.Contains(fmt.Sprint(sess.History()), "something else from the user")
	})
	f1Settle(t, sess)
	if read.Load() != 0 || len(threadMessages(sess.History())) != 0 {
		t.Fatalf("the model read a dismissed question's message %d time(s)", read.Load())
	}
	if open, err := e.mgr.tasks.OpenNotices(context.Background()); err != nil || len(open) != 0 {
		t.Fatalf("outbox = %+v, %v", open, err)
	}
}
