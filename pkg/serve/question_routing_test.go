package serve

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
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
	if it == nil || it.Original == nil || it.Original.SessionID != child.ID || it.Original.Questions[0] != f1Question {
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
	for _, want := range []string{f1Question, "Shall we publish today?", "Tomorrow", `by="user"`, "it goes to the project owner"} {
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
	hits := withPushEndpoint(t, e.mgr)
	e.mgr.subscribePush(child)
	expire(t, e)
	child.runtime.Bus.Drain(5 * time.Second)
	it := forYouItem(e, qid)
	if it == nil || it.Missed == nil || it.Missed.Owner != "Winerim" || it.Missed.Reason != tasks.OwnerTimeout {
		t.Fatalf("item = %+v", it)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("pushes = %d, want 1", got)
	}
	e.mgr.planner.syncPass()
	child.runtime.Bus.Drain(5 * time.Second)
	if got := hits.Load(); got != 1 {
		t.Fatalf("pushed again: %d", got)
	}
	if ask := f1Pending(child); ask == nil || ask.WithOwner != "" || ask.Passed != tasks.OwnerTimeout {
		t.Fatalf("in the session = %+v", ask)
	}
	// The owner is late, not barred.
	if text, isErr := f1OwnerAnswers(t, ownerSess, child.ID, qid); isErr {
		t.Fatal(text)
	}
}

// A session nobody has loaded has no bus to announce its question on.
func TestUnhandledQuestionOfASavedSessionPushes(t *testing.T) {
	e, _, _, child, qid := ownerChildWithQuestion(t, false, "owner")
	hits := withPushEndpoint(t, e.mgr)
	f1Unload(t, e, child.ID)
	expire(t, e)
	if forYouItem(e, qid) == nil || hits.Load() != 1 {
		t.Fatalf("item = %+v, pushes = %d", forYouItem(e, qid), hits.Load())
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
	for _, tap := range []bool{true, false} {
		f1Isolate(t)
		e := f1NewEnv(t, t.TempDir(), t.TempDir(), &f1Provider{script: f1Script(tap)})
		hits := withPushEndpoint(t, e.mgr)
		if _, err := e.mgr.CreateOwner(CreateOwnerOpts{Root: e.root, Name: "Winerim"}); err != nil {
			t.Fatal(err)
		}
		child, err := e.mgr.CreateSession(CreateOpts{CWD: e.root, Origin: "owner"})
		if err != nil {
			t.Fatal(err)
		}
		e.mgr.subscribePush(child)
		e.send(child, "F1-TRIGGER please ask")
		waitPendingAsk(t, child)
		f1Settle(t, child)
		child.runtime.Bus.Drain(5 * time.Second)
		if got := hits.Load(); (got > 0) != tap {
			t.Fatalf("requires_tap=%v pushed %d", tap, got)
		}
	}
}
