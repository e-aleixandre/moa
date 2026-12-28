package serve

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/push"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

// runAskTool is a call of the session's own ask_user outside its model.
func runAskTool(t *testing.T, sess *ManagedSession, params map[string]any) core.Result {
	t.Helper()
	tool, ok := sess.infra.toolReg.Get("ask_user")
	if !ok {
		t.Fatal("no ask_user tool")
	}
	res, err := tool.Execute(context.Background(), params, nil)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func ownerAsks(t *testing.T, ownerSess *ManagedSession, text string, extra map[string]any) (string, core.Result) {
	t.Helper()
	params := map[string]any{"questions": []any{map[string]any{"question": text}}}
	for k, v := range extra {
		params[k] = v
	}
	res := runAskTool(t, ownerSess, params)
	id, _ := res.Custom["question_id"].(string)
	return id, res
}

func forYouItem(e *f1Env, id string) *ForYouItem {
	for _, it := range e.mgr.ForYou(context.Background()) {
		if it.ID == id {
			return &it
		}
	}
	return nil
}

// expire makes every held question due and runs the scheduler's pass.
func expire(t *testing.T, e *f1Env) {
	t.Helper()
	e.mgr.tasks.SetClock(func() time.Time { return time.Now().Add(tasks.OwnerHold + time.Second) })
	e.mgr.planner.syncPass()
}

// showsAsk looks for one question: the scripted owner may ask others itself.
func showsAsk(sess *ManagedSession, id string) bool {
	for _, ask := range sess.runtime.Context().Approvals.OpenAsks() {
		if ask.ID == id {
			return true
		}
	}
	return false
}

func rosterOf(t *testing.T, e *f1Env, id string) SessionInfo {
	t.Helper()
	for _, info := range e.mgr.List() {
		if info.ID == id {
			return info
		}
	}
	t.Fatalf("session %s is not in the roster", id)
	return SessionInfo{}
}

func TestChildQuestionGoesToTheOwnerOnly(t *testing.T) {
	e, _, ownerSess, child, qid := ownerChildWithQuestion(t, false, "owner")
	if it := forYouItem(e, qid); it != nil {
		t.Fatalf("the user is asked: %+v", it)
	}
	info := rosterOf(t, e, child.ID)
	if len(info.OpenQuestionIDs) != 0 || info.OwnerQuestion == nil || info.OwnerQuestion.Owner != "Winerim" || info.OwnerQuestion.Raised {
		t.Fatalf("roster = %v, %+v", info.OpenQuestionIDs, info.OwnerQuestion)
	}
	ask := f1Pending(child)
	if ask == nil || ask.WithOwner != "Winerim" || ask.OwnerDue == 0 {
		t.Fatalf("in the session = %+v", ask)
	}
	// What a client that connects now reads.
	if _, data := pendingAttentionData(bus.PendingApprovalInfo{Ask: ask}); data.WithOwner != "Winerim" || data.OwnerDue != ask.OwnerDue {
		t.Fatalf("on connecting = %+v", data)
	}
	snapshot := e.mgr.questions.ownerSection(ownerSess)
	if !strings.Contains(snapshot, qid) || !strings.Contains(snapshot, f1Question) {
		t.Fatalf("the owner's snapshot = %q", snapshot)
	}
	// The user can still answer it inside the session.
	if code, body := f1PostAsk(t, e, child.ID, qid, "yes"); !f1Is2xx(code) {
		t.Fatalf("the user's answer = %d %s", code, body)
	}
	if text, isErr := f1OwnerAnswers(t, ownerSess, child.ID, qid); !isErr {
		t.Fatalf("answered twice: %s", text)
	}
}

func TestRaisedQuestionReachesTheUserAndAnswersBoth(t *testing.T) {
	e, _, ownerSess, child, qid := ownerChildWithQuestion(t, false, "owner")
	raised, res := ownerAsks(t, ownerSess, "Shall we publish today?", map[string]any{"for_question": qid})
	if raised == "" {
		t.Fatal(toolText(res))
	}
	it := forYouItem(e, raised)
	if it == nil || it.Original == nil || it.Original.ID != qid || it.Original.SessionID != child.ID || it.Original.Questions[0] != f1Question {
		t.Fatalf("raised item = %+v", it)
	}
	if forYouItem(e, qid) != nil {
		t.Fatal("the original is shown too")
	}
	if !f1Eventually(f1Guard, func() bool { ask := f1Pending(child); return ask != nil && ask.Raised }) {
		t.Fatalf("the session does not say it was raised: %+v", f1Pending(child))
	}
	if code, body := f1PostAsk(t, e, ownerSess.ID, raised, "Tomorrow"); !f1Is2xx(code) {
		t.Fatalf("answer = %d %s", code, body)
	}
	if f1Pending(child) != nil {
		t.Fatal("the original still shows as open")
	}
	for _, sess := range []*ManagedSession{child, ownerSess} {
		if !f1Eventually(f1Guard, func() bool { return len(f1Answers(sess.History())) == 1 }) {
			t.Fatalf("%s got %d answers", sess.ID, len(f1Answers(sess.History())))
		}
	}
	msg := f1Answers(child.History())[0]
	text := msg.Content[0].Text
	for _, want := range []string{f1Question, "Shall we publish today?", "Tomorrow", "answered by: user", `by="relayed"`, "it goes to the project owner"} {
		if !strings.Contains(text, want) {
			t.Errorf("the session's answer lacks %q:\n%s", want, text)
		}
	}
	if text, isErr := f1OwnerAnswers(t, ownerSess, child.ID, qid); !isErr {
		t.Fatalf("the owner answered it again: %s", text)
	}
}

func TestUnhandledQuestionReachesTheUserWithItsOrigin(t *testing.T) {
	e, _, ownerSess, child, qid := ownerChildWithQuestion(t, false, "owner")
	expire(t, e)
	it := forYouItem(e, qid)
	if it == nil || it.Missed == nil || it.Missed.Owner != "Winerim" || it.Missed.Reason != tasks.OwnerTimeout {
		t.Fatalf("item = %+v", it)
	}
	if ask := f1Pending(child); ask == nil || ask.WithOwner != "" || ask.Passed != tasks.OwnerTimeout {
		t.Fatalf("in the session = %+v", ask)
	}
	// The owner is late, not barred.
	if text, isErr := f1OwnerAnswers(t, ownerSess, child.ID, qid); isErr {
		t.Fatal(text)
	}
}

// alertEnv is an owner whose session has asked, with the push transport under
// control.
type alertEnv struct {
	*f1Env
	base  string
	probe *pushProbe
	own   *ManagedSession
	child *ManagedSession
	qid   string
}

func newAlertEnv(t *testing.T) *alertEnv {
	t.Helper()
	f1Isolate(t)
	a := &alertEnv{base: t.TempDir()}
	a.f1Env = f1NewEnv(t, a.base, t.TempDir(), &f1Provider{script: f1Script(false)})
	a.probe = probePush(a.mgr, "")
	info, err := a.mgr.CreateOwner(CreateOwnerOpts{Root: a.root, Name: "Winerim"})
	if err != nil {
		t.Fatal(err)
	}
	a.own, _ = a.mgr.Get(info.SessionID)
	if a.child, err = a.mgr.CreateSession(CreateOpts{CWD: a.root, Origin: "owner"}); err != nil {
		t.Fatal(err)
	}
	a.send(a.child, "F1-TRIGGER please ask")
	a.qid = waitPendingAsk(t, a.child).ID
	f1Settle(t, a.child)
	return a
}

func (a *alertEnv) raise(t *testing.T) string {
	t.Helper()
	id, res := ownerAsks(t, a.own, "Publish?", map[string]any{"for_question": a.qid})
	if id == "" {
		t.Fatal(toolText(res))
	}
	return id
}

// alerts counts what reached the transport about the child's question.
func (a *alertEnv) alerts(probe *pushProbe) (n int) {
	for _, sent := range probe.delivered() {
		if sent.Kind == push.KindAsk && sent.SessionID == a.child.ID {
			n++
		}
	}
	return n
}

// However a question becomes the user's, and whatever is loaded then, it is
// announced once.
func TestQuestionThatBecomesTheUsersIsAnnouncedOnce(t *testing.T) {
	unload := func(t *testing.T, a *alertEnv) { f1Unload(t, a.f1Env, a.child.ID) }
	due := func(a *alertEnv) {
		a.mgr.tasks.SetClock(func() time.Time { return time.Now().Add(tasks.OwnerHold + time.Second) })
	}
	cases := map[string]func(t *testing.T, a *alertEnv){
		"time is up, loaded": func(t *testing.T, a *alertEnv) { due(a) },
		"time is up, saved":  func(t *testing.T, a *alertEnv) { unload(t, a); due(a) },
		"owner fails": func(t *testing.T, a *alertEnv) {
			a.own.runtime.Bus.Publish(bus.StateChanged{SessionID: a.own.ID, State: string(bus.StateError)})
			a.own.runtime.Bus.Drain(5 * time.Second)
		},
		"detached": func(t *testing.T, a *alertEnv) {
			if _, err := a.mgr.SetOwnerDetached(a.child.ID, true); err != nil {
				t.Fatal(err)
			}
		},
		"raised, saved, detached, raise withdrawn": func(t *testing.T, a *alertEnv) {
			raised := a.raise(t)
			unload(t, a)
			if _, err := a.mgr.SetOwnerDetached(a.child.ID, true); err != nil {
				t.Fatal(err)
			}
			runAskTool(t, a.own, map[string]any{"action": "withdraw", "question_id": raised})
		},
		"raised, saved, owner deleted": func(t *testing.T, a *alertEnv) {
			a.raise(t)
			unload(t, a)
			own, err := a.mgr.callingOwner(a.own.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.mgr.DeleteOwner(own.ID); err != nil {
				t.Fatal(err)
			}
		},
		"loaded between the change and its announcement": func(t *testing.T, a *alertEnv) {
			unload(t, a)
			due(a)
			if n, err := a.mgr.tasks.PassDueQuestions(context.Background()); err != nil || n != 1 {
				t.Fatalf("passed %d, %v", n, err)
			}
			if _, err := a.mgr.ResumeSession(a.child.ID); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			a := newAlertEnv(t)
			change(t, a)
			for range 3 {
				a.mgr.planner.syncPass()
			}
			if n := a.alerts(a.probe); n != 1 {
				t.Fatalf("announced %d times, want 1; question %+v", n, f1QuestionState(t, a.f1Env, a.qid))
			}
		})
	}
}

// Being looked at delays the notification; closing the session, or the
// server, while it waits does not lose it.
func TestAnnouncementOutlivesItsGrace(t *testing.T) {
	watch := func(t *testing.T) *alertEnv {
		a := newAlertEnv(t)
		a.child.presence.join().apply([]byte(`{"type":"presence","visible":true}`))
		expire(t, a.f1Env)
		if n := a.alerts(a.probe); n != 0 {
			t.Fatalf("announced %d times while looked at", n)
		}
		return a
	}
	t.Run("saved", func(t *testing.T) {
		a := watch(t)
		f1Unload(t, a.f1Env, a.child.ID)
		a.mgr.planner.syncPass()
		if n := a.alerts(a.probe); n != 1 {
			t.Fatalf("announced %d times", n)
		}
	})
	t.Run("restart", func(t *testing.T) {
		a := watch(t)
		a.halt()
		probe := &pushProbe{}
		var after *f1Env
		var ready atomic.Bool
		after = f1NewEnv(t, a.base, a.root, &f1Provider{script: f1Script(false)}, taskSchedulerHooks{beforePass: func(context.Context) {
			if ready.CompareAndSwap(true, false) {
				after.mgr.pushPolicy = push.NewPolicy(probe, push.PolicyConfig{Inline: true})
			}
		}})
		after.mgr.planner.syncPass() // no transport yet: still owed
		ready.Store(true)
		after.mgr.planner.syncPass()
		if n := a.alerts(probe); n != 1 {
			t.Fatalf("announced %d times", n)
		}
	})
}

// A raise is checked against the session's owner now, like an answer.
func TestOwnerCannotRaiseWhatIsNotItsOwn(t *testing.T) {
	for name, passed := range map[string]bool{"held": false, "passed": true} {
		t.Run(name, func(t *testing.T) {
			e, _, ownerSess, child, qid := ownerChildWithQuestion(t, false, "owner")
			if passed {
				expire(t, e)
			}
			if _, err := e.mgr.SetOwnerDetached(child.ID, true); err != nil {
				t.Fatal(err)
			}
			if id, res := ownerAsks(t, ownerSess, "Mine?", map[string]any{"for_question": qid}); id != "" || !strings.Contains(toolText(res), "detached") {
				t.Fatalf("raise = %q %s", id, toolText(res))
			}
			if text, isErr := f1OwnerAnswers(t, ownerSess, child.ID, qid); !isErr {
				t.Fatalf("answered: %s", text)
			}
			if forYouItem(e, qid) == nil {
				t.Fatal("the user lost the question")
			}
		})
	}
}

func TestOwnerCannotAnswerWhatItRaised(t *testing.T) {
	for name, saved := range map[string]bool{"loaded": false, "saved": true} {
		t.Run(name, func(t *testing.T) {
			e, _, ownerSess, child, qid := ownerChildWithQuestion(t, false, "owner")
			raised, _ := ownerAsks(t, ownerSess, "Publish?", map[string]any{"for_question": qid})
			if saved {
				f1Unload(t, e, child.ID)
			}
			if text, isErr := f1OwnerAnswers(t, ownerSess, child.ID, qid); !isErr || !strings.Contains(text, "withdraw") {
				t.Fatalf("answer = %v %s", isErr, text)
			}
			if forYouItem(e, raised) == nil {
				t.Fatal("the user lost the question")
			}
		})
	}
}

func TestOwnerThatCannotHandleItPassesItAtOnce(t *testing.T) {
	t.Run("error", func(t *testing.T) {
		e, _, ownerSess, _, qid := ownerChildWithQuestion(t, false, "owner")
		f1Settle(t, ownerSess)
		ownerSess.runtime.Bus.Publish(bus.StateChanged{SessionID: ownerSess.ID, State: string(bus.StateError)})
		if !f1Eventually(f1Guard, func() bool { it := forYouItem(e, qid); return it != nil && it.Missed.Reason == tasks.OwnerFailed }) {
			t.Fatalf("question = %+v", f1QuestionState(t, e, qid))
		}
	})
	t.Run("quota", func(t *testing.T) {
		e, _, ownerSess, _, qid := ownerChildWithQuestion(t, false, "owner")
		f1Settle(t, ownerSess)
		now := time.Now()
		var refused error = &core.QuotaExceededError{Provider: "anthropic", Window: "5-hour",
			Wait: &core.ProviderWait{Kind: "quota_confirmed", Scope: "five_hour", ObservedAt: now, NextAttemptAt: now.Add(3 * time.Hour)}}
		e.prov.fail.Store(&refused)
		e.send(ownerSess, "F1-IDLE")
		if !f1Eventually(f1Guard, func() bool { it := forYouItem(e, qid); return it != nil && it.Missed.Reason == tasks.OwnerNoQuota }) {
			t.Fatalf("question = %+v", f1QuestionState(t, e, qid))
		}
	})
	t.Run("detached", func(t *testing.T) {
		e, _, _, child, qid := ownerChildWithQuestion(t, false, "owner")
		if _, err := e.mgr.SetOwnerDetached(child.ID, true); err != nil {
			t.Fatal(err)
		}
		if it := forYouItem(e, qid); it == nil || it.Missed.Reason != tasks.OwnerDetached {
			t.Fatalf("item = %+v", it)
		}
	})
}

func TestWithdrawnRaiseGoesBackToTheOwner(t *testing.T) {
	e, _, ownerSess, child, qid := ownerChildWithQuestion(t, false, "owner")
	raised, _ := ownerAsks(t, ownerSess, "Publish?", map[string]any{"for_question": qid})
	text := toolText(runAskTool(t, ownerSess, map[string]any{"action": "withdraw", "question_id": raised}))
	if !strings.Contains(text, qid) || !strings.Contains(text, "yours again") {
		t.Fatalf("withdraw = %q", text)
	}
	if forYouItem(e, raised) != nil || forYouItem(e, qid) != nil {
		t.Fatal("the user is still asked")
	}
	if !f1Eventually(f1Guard, func() bool { ask := f1Pending(child); return ask != nil && !ask.Raised && ask.OwnerDue > 0 }) {
		t.Fatalf("in the session = %+v", f1Pending(child))
	}
}

func TestRaisedQuestionLeavesWhenTheSessionIsAnswered(t *testing.T) {
	e, _, ownerSess, child, qid := ownerChildWithQuestion(t, false, "owner")
	raised, _ := ownerAsks(t, ownerSess, "Publish?", map[string]any{"for_question": qid})
	if code, body := f1PostAsk(t, e, child.ID, qid, "yes"); !f1Is2xx(code) {
		t.Fatalf("answer = %d %s", code, body)
	}
	if !f1Eventually(f1Guard, func() bool { return forYouItem(e, raised) == nil && !showsAsk(ownerSess, raised) }) {
		t.Fatalf("the owner's question stays: %+v", f1Pending(ownerSess))
	}
}

func TestOwnerCannotTakeOverATapQuestion(t *testing.T) {
	e, _, ownerSess, child, qid := ownerChildWithQuestion(t, true, "owner")
	if it := forYouItem(e, qid); it == nil || !it.RequiresTap || it.Missed != nil {
		t.Fatalf("the user is not asked: %+v", it)
	}
	if id, res := ownerAsks(t, ownerSess, "Reworded", map[string]any{"for_question": qid}); id != "" || !strings.Contains(toolText(res), "own tap") {
		t.Fatalf("raise = %q %s", id, toolText(res))
	}
	if text, isErr := f1OwnerAnswers(t, ownerSess, child.ID, qid); !isErr {
		t.Fatalf("answered: %s", text)
	}
	if q := f1QuestionState(t, e, qid); q.State != tasks.QuestionOpen {
		t.Fatalf("question = %+v", q)
	}
}

func TestSixthOwnerQuestionNamesTheOpenOnes(t *testing.T) {
	e, ownerSess, first := f1Open(t, f1KindOwner, false)
	for _, text := range []string{"two", "three", "four", "five"} {
		if id, res := ownerAsks(t, ownerSess, text, nil); id == "" {
			t.Fatal(toolText(res))
		}
	}
	id, res := ownerAsks(t, ownerSess, "six", nil)
	if text := toolText(res); id != "" || !strings.Contains(text, first) || !strings.Contains(text, "five") || !strings.Contains(text, "open for") {
		t.Fatalf("sixth = %q %s", id, text)
	}
	if n := len(e.mgr.ForYou(context.Background())); n != 5 {
		t.Fatalf("for you has %d", n)
	}
}

// The state is in the database: a restart neither loses the question nor asks
// the user before its time.
func TestHeldQuestionSurvivesARestart(t *testing.T) {
	f1Isolate(t)
	base, root := t.TempDir(), t.TempDir()
	e := f1NewEnv(t, base, root, &f1Provider{script: f1Script(false)})
	child := e.session(f1KindChild)
	e.send(child, "F1-TRIGGER please ask")
	qid := waitPendingAsk(t, child).ID
	f1Settle(t, child)
	e.halt()
	after := f1NewEnv(t, base, root, &f1Provider{script: f1Script(false)})
	after.mgr.planner.syncPass()
	if forYouItem(after, qid) != nil {
		t.Fatal("the restart passed it to the user")
	}
	if info := rosterOf(t, after, child.ID); info.OwnerQuestion == nil {
		t.Fatalf("roster = %+v", info)
	}
	expire(t, after)
	if forYouItem(after, qid) == nil {
		t.Fatal("it was lost")
	}
}

// A question the user has to tap pushes at once; one the owner has does not.
func TestOnlyTheUsersQuestionsOfAChildPush(t *testing.T) {
	for name, tap := range map[string]bool{"needs the tap": true, "the owner's": false} {
		t.Run(name, func(t *testing.T) {
			f1Isolate(t)
			e := f1NewEnv(t, t.TempDir(), t.TempDir(), &f1Provider{script: f1Script(tap)})
			probe := probePush(e.mgr, "")
			if _, err := e.mgr.CreateOwner(CreateOwnerOpts{Root: e.root, Name: "Winerim"}); err != nil {
				t.Fatal(err)
			}
			child, err := e.mgr.CreateSession(CreateOpts{CWD: e.root, Origin: "owner"})
			if err != nil {
				t.Fatal(err)
			}
			e.send(child, "F1-TRIGGER please ask")
			waitPendingAsk(t, child)
			f1Settle(t, child)
			child.runtime.Bus.Drain(5 * time.Second)
			e.mgr.planner.syncPass()
			// Only the child's: the scripted owner finds the trigger in its
			// report and asks the user something itself.
			got := 0
			for _, sent := range probe.delivered() {
				if sent.SessionID == child.ID {
					got++
				}
			}
			if want := map[bool]int{true: 1, false: 0}[tap]; got != want {
				t.Fatalf("requires_tap=%v pushed %d", tap, got)
			}
		})
	}
}

// The scheduler runs from NewManager; the devices are connected by NewServer.
// A question that became the user's before the restart waits for them.
func TestAnnouncementWaitsForTheDevices(t *testing.T) {
	f1Isolate(t)
	f := newNativeFixture(t, newMockProvider(simpleResponseHandler("ok")))
	phone := pairedDevice(t, f.handler, f.owner, "phone")
	if rec := pairingRequest(f.handler, http.MethodPost, "/api/push/native", f.registration(f.relayURL), nil, phone.Credential); rec.Code/100 != 2 {
		t.Fatalf("register = %d %s", rec.Code, rec.Body)
	}
	f.mgr.Shutdown()

	e, _, _, child, qid := ownerChildWithQuestion(t, false, "owner") // no transport: it stays due
	expire(t, e)
	base := e.mgr.sessionBaseDir
	e.halt()

	// The first server's process would have released its lock on the devices.
	devices := filepath.Join(t.TempDir(), "devices.json")
	if saved, err := os.ReadFile(f.devices); err != nil || os.WriteFile(devices, saved, 0o600) != nil {
		t.Fatal("copying the devices", err)
	}
	store, err := push.NewNativeStore(f.store)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := core.MoaConfig{DisableSandbox: true, AutoTitleModel: "off", SessionBriefModel: "off"}
	mgr := NewManager(ctx, ManagerConfig{
		ProviderFactory: func(core.Model) (core.Provider, error) { return &f1Provider{script: f1Script(false)}, nil },
		DefaultModel:    core.Model{ID: "claude-haiku-4-5-20251001", Provider: "anthropic", MaxInput: 200_000},
		WorkspaceRoot:   e.root, MoaCfg: cfg, ConfigLoader: isolatedTestConfigLoader(t, cfg),
		SessionBaseDir: base, SchedulePath: filepath.Join(t.TempDir(), "schedules.json"),
		PushNative: push.NewNativeSender(store, f.relayURL),
	})
	defer mgr.Shutdown()
	mgr.planner.syncPass()
	time.Sleep(200 * time.Millisecond) // a send would be on its way
	if q, err := mgr.tasks.GetQuestion(ctx, qid); err != nil || !q.AlertDue {
		t.Fatalf("taken as sent with no device connected: %+v, %v", q, err)
	}
	NewServer(mgr, WithAuthToken("owner", false), WithDeviceStorePath(devices))
	reached := func() (n int) {
		got, _ := f.relay.delivered()
		for _, c := range got {
			if c.Sess == child.ID {
				n++
			}
		}
		return n
	}
	if !f1Eventually(f1Guard, func() bool { return reached() == 1 }) {
		t.Fatalf("the phone got %d notifications", reached())
	}
	mgr.planner.syncPass()
	if n := reached(); n != 1 {
		t.Fatalf("the phone got %d notifications", n)
	}
}

// What an older version left half closed is settled by starting.
func TestStartingSettlesHalfPairs(t *testing.T) {
	a := newAlertEnv(t)
	raised := a.raise(t)
	root := a.root
	a.halt()
	db, err := sql.Open("sqlite", filepath.Join(filepath.Dir(a.base), tasks.DatabaseName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE questions SET state='answered', answers_json='["Tomorrow"]', responder_json='{"kind":"user"}', closed_at=2, updated_at=2 WHERE id=?`, raised); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	after := f1NewEnv(t, a.base, root, &f1Provider{script: f1Script(false)})
	q, err := after.mgr.tasks.GetQuestion(context.Background(), a.qid)
	if err != nil || q.State != tasks.QuestionAnswered || q.AnsweredThrough() != raised {
		t.Fatalf("original = %+v, %v", q, err)
	}
}

// What a client reads of a relayed answer, live or reloaded, keeps both
// questions apart and who answered.
func TestRelayedAnswerKeepsWhatWasAsked(t *testing.T) {
	r := askuser.Responder{Kind: askuser.ResponderRelayed, ID: "q_raised", By: askuser.ResponderVoice}
	for name, custom := range map[string]map[string]any{
		"live": {"source": "question_answer", "questions": []string{"Publish?"}, "asked_as": []string{"Deploy?"}, askuser.CustomKey: r},
		"reloaded": {"source": "question_answer", "questions": []any{"Publish?"}, "asked_as": []any{"Deploy?"},
			askuser.CustomKey: map[string]any{"kind": "relayed", "id": "q_raised", "by": "voice"}},
	} {
		got := projectWSMessageCustom(custom)
		if !reflect.DeepEqual(got["asked_as"], []string{"Deploy?"}) || !reflect.DeepEqual(got["questions"], []string{"Publish?"}) || got[askuser.CustomKey] != r {
			t.Errorf("%s = %+v", name, got)
		}
	}
}
