package serve

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/push"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

// replyPushes are the notifications of answers to what the user asked.
func replyPushes(probe *pushProbe) (out []push.Notification) {
	for _, n := range probe.delivered() {
		if n.Kind == push.KindAskReply {
			out = append(out, n)
		}
	}
	return out
}

// answeredAsk is an open question the user asked about and got an answer to,
// with whoever before() puts in moa at that moment.
func answeredAsk(t *testing.T, before func(e *f1Env, sess *ManagedSession)) (*f1Env, *ManagedSession, string, *pushProbe) {
	t.Helper()
	var probe *pushProbe
	e, sess, qid := answeredAskWith(t, func(e *f1Env) { probe = probePush(e.mgr, "") }, before)
	return e, sess, qid, probe
}

func answeredAskWith(t *testing.T, setup func(e *f1Env), before func(e *f1Env, sess *ManagedSession)) (*f1Env, *ManagedSession, string) {
	t.Helper()
	e, sess, qid := openCaseWith(t, true, setup)
	before(e, sess)
	if code := askAbout(t, e, sess.ID, qid, "c1", "How long to undo?"); code != http.StatusNoContent {
		t.Fatalf("ask = %d", code)
	}
	pollUntil(t, f1Guard, "the reply", func() bool {
		it := forYouQuestion(t, e)
		return it != nil && len(it.Thread) == 2
	})
	f1Settle(t, sess)
	return e, sess, qid
}

func TestAnswerToAnAskIsPushedToAUserWhoLeft(t *testing.T) {
	_, sess, qid, probe := answeredAsk(t, func(*f1Env, *ManagedSession) {})
	got := replyPushes(probe)
	if len(got) != 1 {
		t.Fatalf("notifications = %+v", probe.delivered())
	}
	n := got[0]
	if n.SessionID != sess.ID || n.RequestID != qid || n.Tag != "reply:"+qid || n.Level != push.LevelActive ||
		n.Title != sess.title()+" answered you" {
		t.Fatalf("notification = %+v", n)
	}
}

// It ends up on a lock screen: nothing of what was said may reach the sender.
func TestAnswerPushSaysNothingOfTheAnswer(t *testing.T) {
	e, _, _, probe := answeredAsk(t, func(*f1Env, *ManagedSession) {})
	got := replyPushes(probe)
	if len(got) != 1 {
		t.Fatalf("notifications = %+v", probe.delivered())
	}
	payload, err := json.Marshal(got[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range forYouQuestion(t, e).Thread {
		for _, word := range strings.Fields(msg.Text) {
			if len(word) > 3 && strings.Contains(string(payload), word) {
				t.Fatalf("%q of the %s's message is in the notification: %s", word, msg.Role, payload)
			}
		}
	}
	if got[0].Body != "" {
		t.Fatalf("body = %q", got[0].Body)
	}
}

func TestAnswerToAnAskIsNotPushedToAUserInMoa(t *testing.T) {
	for name, enter := range map[string]func(e *f1Env, sess *ManagedSession){
		"reading that conversation": func(_ *f1Env, sess *ManagedSession) { watch(sess) },
		"in moa on another device, with no conversation on screen": func(e *f1Env, _ *ManagedSession) {
			e.mgr.callRequests().clients.join().apply([]byte(`{"type":"presence","visible":true}`))
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, _, probe := answeredAsk(t, enter); len(replyPushes(probe)) != 0 {
				t.Fatalf("notifications = %+v", probe.delivered())
			}
		})
	}
}

// A call that runs again with the same id leaves one message and one
// notification.
func TestARepeatedAnswerIsPushedOnce(t *testing.T) {
	e, sess, qid, probe := answeredAsk(t, func(*f1Env, *ManagedSession) {})
	ctx := core.WithToolCallMessageID(core.WithToolCallID(context.Background(), "tc-again"), "m-again")
	for range 2 {
		if res := e.mgr.questions.reply(ctx, sess, map[string]any{"question_id": qid, "text": "Also this."}); res.IsError {
			t.Fatal(resultText(res))
		}
	}
	if n, thread := len(replyPushes(probe)), forYouQuestion(t, e).Thread; n != 2 || len(thread) != 3 {
		t.Fatalf("%d notifications, %d messages; want one per answer", n, len(thread))
	}
}

// heldSender keeps every delivery worker busy until released.
type heldSender struct {
	pushProbe
	release chan struct{}
}

func (h *heldSender) Notify(ctx context.Context, n push.Notification) {
	if n.Kind == push.KindProblem {
		<-h.release
		return
	}
	h.pushProbe.Notify(ctx, n)
}

// The notification waits its turn, and by then the user came back or the
// question closed: it does not go.
func TestAnswerReadOrClosedBeforeItsPushLeavesDropsIt(t *testing.T) {
	for name, meanwhile := range map[string]func(t *testing.T, e *f1Env, sess *ManagedSession, qid string){
		"in moa": func(_ *testing.T, _ *f1Env, sess *ManagedSession, _ string) { watch(sess) },
		"in moa and gone again": func(_ *testing.T, e *f1Env, _ *ManagedSession, _ string) {
			v := e.mgr.callRequests().clients.join()
			v.apply([]byte(`{"type":"presence","visible":true}`))
			v.apply([]byte(`{"type":"presence","visible":false}`))
			e.mgr.callRequests().clients.leave(v)
		},
		"closed": func(t *testing.T, e *f1Env, sess *ManagedSession, qid string) {
			if _, err := e.mgr.questions.Withdraw(context.Background(), sess.ID, qid, "no longer needed"); err != nil {
				t.Fatal(err)
			}
		},
		"nothing": func(*testing.T, *f1Env, *ManagedSession, string) {},
	} {
		t.Run(name, func(t *testing.T) {
			held := &heldSender{release: make(chan struct{})}
			e, sess, qid := answeredAskWith(t, func(e *f1Env) {
				e.mgr.pushPolicy = push.NewPolicy(held, push.PolicyConfig{})
				t.Cleanup(e.mgr.pushPolicy.Close)
			}, func(e *f1Env, _ *ManagedSession) {
				for _, id := range []string{"a", "b", "c", "d"} {
					e.mgr.pushPolicy.Handle(push.Signal{Kind: push.KindProblem, SessionID: id})
				}
			})
			meanwhile(t, e, sess, qid)
			close(held.release)
			sent := func() bool { return len(replyPushes(&held.pushProbe)) == 1 }
			if name == "nothing" {
				pollUntil(t, f1Guard, "the notification", sent)
				return
			}
			time.Sleep(200 * time.Millisecond)
			if sent() {
				t.Fatal("it was sent all the same")
			}
		})
	}
}

// What still waits for the user keeps its own notification, whichever comes
// first: they never share a tag.
func TestAnswerPushLeavesAPendingQuestionAlone(t *testing.T) {
	e, sess, qid, probe := answeredAsk(t, func(e *f1Env, sess *ManagedSession) {
		e.mgr.pushPolicy.Handle(push.Signal{Kind: push.KindAsk, SessionID: sess.ID, RequestID: "other"})
	})
	e.mgr.pushPolicy.Handle(push.Signal{Kind: push.KindPermission, SessionID: sess.ID, RequestID: "perm"})
	tags := map[string]push.Kind{}
	for _, n := range probe.delivered() {
		if was, taken := tags[n.Tag]; taken && (was == push.KindAskReply || n.Kind == push.KindAskReply) {
			t.Fatalf("%s replaces %s", n.Kind, was)
		}
		tags[n.Tag] = n.Kind
	}
	if tags["reply:"+qid] != push.KindAskReply || tags["req:"+sess.ID] == "" {
		t.Fatalf("tags = %v", tags)
	}
	if q := f1QuestionState(t, e, qid); q.State != tasks.QuestionOpen {
		t.Fatalf("question = %s", q.State)
	}
}

// A long turn that was only to answer is announced once, by its answer.
func TestALongAnswerIsNotAlsoAFinishedRun(t *testing.T) {
	mgr := newOwnerTestManager(t, context.Background())
	probe := probePush(mgr, "")
	sess, err := mgr.CreateSession(CreateOpts{Title: "user session"})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().Add(-time.Hour)
	event := bus.RunOrigin{Explicit: true, Source: eventOrigin}
	publishStartAt(sess, 1, event, start)
	sess.replyAnnounced.Store(true)
	publishEnd(sess, 1, start.Add(4*time.Minute))
	sess.runtime.Bus.Drain(5 * time.Second)
	if got := probe.delivered(); len(got) != 0 {
		t.Fatalf("delivered = %+v", got)
	}
	publishStartAt(sess, 2, event, start)
	publishEnd(sess, 2, start.Add(4*time.Minute))
	sess.runtime.Bus.Drain(5 * time.Second)
	if got := probe.delivered(); len(got) != 1 || got[0].Kind != push.KindDone {
		t.Fatalf("delivered = %+v, want the next run's own", got)
	}
}
