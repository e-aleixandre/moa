package serve

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

// An answer a Stop left without its run is appended once the session is free.
// While the session works it waits: no attempts, no writes. However the work
// ends, it arrives then, not at the next periodic look (30 s).
func TestAppendWaitsForTheSessionWithoutSpinning(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(map[bool]string{false: "stopped", true: "failed"}[failed], func(t *testing.T) {
			f1Isolate(t)
			var attempts atomic.Int32
			fail := make(chan struct{})
			base := f1Script(false)
			script := func(req core.Request) <-chan core.AssistantEvent {
				if !strings.HasPrefix(f1LastUser(req), "GATED") {
					return base(req)
				}
				ch := make(chan core.AssistantEvent, 1)
				go func() {
					defer close(ch)
					<-fail
					ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: errors.New("400 bad request")}
				}()
				return ch
			}
			e := f1NewEnv(t, t.TempDir(), t.TempDir(), &f1Provider{script: script},
				taskSchedulerHooks{attempted: func(string) { attempts.Add(1) }})
			sess := e.session(f1KindHuman)
			e.send(sess, "F1-TRIGGER please ask")
			qid := waitPendingAsk(t, sess).ID
			f1Settle(t, sess)
			e.send(sess, map[bool]string{false: "F1-HOLD work", true: "GATED work"}[failed])
			pollUntil(t, f1Guard, "a run", func() bool { return sess.runtime.Context().Agent.IsRunning() })

			// Accepted, then fenced by a Stop, before the dispatcher sees it.
			e.mgr.notices.mu.Lock()
			code, body := f1PostAsk(t, e, sess.ID, qid, "yes")
			_, err := e.mgr.tasks.FenceQuestionAnswers(context.Background(), sess.ID, true, nil)
			e.mgr.notices.mu.Unlock()
			if code != 204 || err != nil {
				t.Fatalf("answer = %d %s, fence = %v", code, body, err)
			}
			event := f1QuestionState(t, e, qid).EventID
			pollUntil(t, f1Guard, "the answer waiting", func() bool {
				n, err := e.mgr.tasks.Notice(context.Background(), event)
				return err == nil && n.State == tasks.NoticePending && n.Reason == noticeReasonSessionBusy
			})
			time.Sleep(3 * tasksWatchInterval) // the watcher's echo of that write
			before := attempts.Load()
			time.Sleep(time.Second)
			if n := attempts.Load() - before; n > 1 {
				t.Fatalf("%d attempts in a second while the session works", n)
			}

			if failed {
				close(fail)
			} else if err := e.mgr.Cancel(sess.ID); err != nil {
				t.Fatal(err)
			}
			pollUntil(t, 2*f1Guard, "the answer in the conversation", func() bool { return len(f1Answers(sess.History())) == 1 })
			if !f1Stable(300*time.Millisecond, func() bool { return !sess.runtime.Context().Agent.IsRunning() }) {
				t.Fatal("an answer without its run started one")
			}
		})
	}
}
