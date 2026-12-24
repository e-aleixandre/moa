package serve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/owner"
	"github.com/e-aleixandre/moa/pkg/push"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

// A question from a session its project's owner started is the owner's to
// handle first (tasks/question_owner.go holds the rules and the state). This
// file is what the live server adds: which sessions that is, when an owner
// cannot handle its questions, and telling the clients and the phone when one
// becomes the user's.
//
// It all happens on the task scheduler's pass (route), from what the database
// says: what is due passes to the user, the loaded sessions show what is stored
// and what nobody has announced is announced. Whoever changes a question only
// nudges the pass, so it matters neither who did it nor what was loaded, and a
// restart resumes it.

// maxOwnerQuestions is how many questions an owner may have open for the user.
const maxOwnerQuestions = 5

// questionHandler is the owner that handles a session's questions first, if
// one does: the session is one it started and still follows, and it may answer.
func (m *Manager) questionHandler(sess *ManagedSession) (owner.Owner, bool) {
	if sess.Origin != "owner" || sess.Kind == session.KindOwner || sess.ownerDetached.Load() {
		return owner.Owner{}, false
	}
	store, err := m.ownerStore()
	if err != nil {
		return owner.Owner{}, false
	}
	own, found, err := store.FindBySession(sess.codebaseKey, sess.CWD)
	if err != nil || !found || own.SessionID == "" || !own.AnswerAsks {
		return owner.Owner{}, false
	}
	return own, true
}

// ownerNames maps the owners' ids to their names. Best effort.
func (m *Manager) ownerNames() map[string]string {
	store, err := m.ownerStore()
	if err != nil {
		return nil
	}
	list, err := store.List()
	if err != nil {
		return nil
	}
	out := make(map[string]string, len(list))
	for _, own := range list {
		out[own.ID] = own.Name
	}
	return out
}

// ownerName is an owner's name for the clients, never empty for an id.
func (m *Manager) ownerName(id string) string {
	if id == "" {
		return ""
	}
	if name := m.ownerNames()[id]; name != "" {
		return name
	}
	return "the owner"
}

// ownerWaitsForQuota says the owner's conversation is parked until its
// provider's quota comes back, so it reads nothing meanwhile.
func (m *Manager) ownerWaitsForQuota(sessionID string) bool {
	sess, ok := m.Get(sessionID)
	if !ok {
		return false
	}
	pe := sess.info().ProviderExecution
	return pe.Phase == "provider_wait" && pe.Wait != nil && pe.Wait.Kind == "quota_confirmed"
}

// watchOwner notices, on an owner's own conversation, that it cannot handle
// its questions. Kind is assigned after the session is built, so it is read
// when an event arrives.
func (q *questionService) watchOwner(sess *ManagedSession) {
	sess.pushUnsubs = append(sess.pushUnsubs, sess.runtime.Bus.SubscribeAll(func(event any) {
		switch e := event.(type) {
		case bus.StateChanged:
			if e.State == string(bus.StateError) && sess.Kind == session.KindOwner {
				q.passOwned(q.m.ownerRefFor(sess.codebaseKey, sess.CWD).id, tasks.OwnerFailed)
			}
		case bus.ProviderExecutionChanged:
			if e.State.Phase == "provider_wait" && sess.Kind == session.KindOwner {
				q.m.planner.nudge()
			}
		}
	}))
}

// passOwned passes to the user what an owner holds and cannot handle.
func (q *questionService) passOwned(ownerID, reason string) {
	if ownerID == "" || !q.engaged() {
		return
	}
	if _, err := q.repo.PassOwnerQuestions(q.m.baseCtx, ownerID, reason); err != nil {
		// The time each question already has still passes it to the user.
		slog.Warn("questions: passing an owner's questions failed", "owner", ownerID, "reason", reason, "error", err)
	}
	q.m.planner.nudge()
}

// detached is the user taking a session away from its owner. Under the
// session's lock, so a raise checked before it is committed before it.
func (q *questionService) detached(sessionID string) {
	if !q.engaged() {
		return
	}
	defer q.lock(sessionID)()
	if err := q.repo.DetachQuestions(q.m.baseCtx, sessionID); err != nil {
		slog.Warn("questions: passing a detached session's questions failed", "session", sessionID, "error", err)
	}
	q.m.planner.nudge()
}

// settleHalfPairs runs once, at startup: only an older version that ran since
// leaves a pair half closed.
func (q *questionService) settleHalfPairs() {
	if !q.engaged() {
		return
	}
	if _, err := q.repo.SettleHalfPairs(q.m.baseCtx, renderQuestionAnswer); err != nil {
		slog.Warn("questions: settling the pairs an older version left failed", "error", err)
	}
}

// route is the scheduler's part.
func (q *questionService) route(ctx context.Context) {
	if !q.engaged() {
		return
	}
	failed := func(what string, err error) {
		if err != nil && ctx.Err() == nil {
			slog.Warn("questions: "+what+" failed", "error", err)
		}
	}
	held, err := q.repo.HeldQuestions(ctx, "")
	failed("reading what the owners hold", err)
	seen := map[string]bool{}
	for _, question := range held {
		id := question.OwnerID
		if seen[id] {
			continue
		}
		seen[id] = true
		if ref := q.m.ownerSessionOf(id); ref != "" && q.m.ownerWaitsForQuota(ref) {
			_, err := q.repo.PassOwnerQuestions(ctx, id, tasks.OwnerNoQuota)
			failed("passing an owner's questions", err)
		}
	}
	_, err = q.repo.PassDueQuestions(ctx)
	failed("passing what is due", err)
	open, err := q.repo.AllOpenQuestions(ctx)
	if err != nil {
		failed("reading what is open", err)
		return
	}
	q.show(ctx, open)
	if !q.m.pushReady.Load() {
		return
	}
	due, err := q.repo.DueAlerts(ctx)
	failed("reading what is not announced", err)
	for _, question := range due {
		q.alert(question)
	}
}

// show brings the loaded sessions up to date with the open questions: another
// session may have closed theirs, or moved them between the owner and the user.
func (q *questionService) show(ctx context.Context, open []tasks.Question) {
	stored := make(map[string]tasks.Question, len(open))
	for _, question := range open {
		stored[question.ID] = question
	}
	for _, sess := range q.m.liveSessionsExcept("") {
		for _, ask := range sess.runtime.Context().Approvals.AsyncAsks() {
			if question, ok := stored[ask.ID]; !ok || q.askInfo(question).AskOwner != ask.AskOwner {
				q.refresh(ctx, sess, ask)
			}
		}
	}
}

// refresh makes a loaded session show what the store says of a question.
func (q *questionService) refresh(ctx context.Context, sess *ManagedSession, shown bus.PendingAskInfo) {
	defer q.lock(sess.ID)()
	question, err := q.repo.GetQuestion(ctx, shown.ID)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			slog.Warn("questions: refreshing a question failed", "session", sess.ID, "question", shown.ID, "error", err)
		}
	case question.State != tasks.QuestionOpen:
		q.m.withdrawQuestionCall(question)
		q.retire(sess.ID, question.ID)
	default:
		q.project(sess, question, false)
		before, now := shown.AskOwner, q.askInfo(question).AskOwner
		before.Passed, now.Passed = "", ""
		if before != now {
			q.publish(sess, question, true)
		}
	}
}

// alert announces a question that is the user's now. It stays due until the
// notification is out, so one that is dropped on the way goes again on a later
// pass; handing the policy one it already holds changes nothing.
func (q *questionService) alert(question tasks.Question) {
	if q.m.pushPolicy == nil {
		return
	}
	id := question.ID
	s := push.Signal{
		Kind: push.KindAsk, SessionID: question.SessionID, Title: q.m.sessionTitle(question.SessionID), RequestID: id,
		StillPending: func() bool {
			cur, err := q.repo.GetQuestion(q.m.baseCtx, id)
			return err == nil && cur.State == tasks.QuestionOpen && cur.AlertDue
		},
	}
	sess, live := q.m.Get(question.SessionID)
	if live {
		s.Watched, s.Headline = sess.presence.watched(), sess.missedCallHeadline(id)
	}
	s.Sent = func() {
		if err := q.repo.AlertSent(q.m.baseCtx, id); err != nil {
			slog.Warn("questions: recording a notification failed", "question", id, "error", err)
			return
		}
		if s.Headline != "" {
			sess.missedCallFrom.Store(nil)
		}
		q.m.planner.nudge() // one of the same session may have waited behind it
	}
	q.m.pushPolicy.Handle(s)
}

// ownerSection is the part of an owner's For you snapshot that lists what it
// holds: it reaches a working owner at its next step, and it is what an owner
// has left of a report after a compaction.
func (q *questionService) ownerSection(sess *ManagedSession) string {
	if sess.Kind != session.KindOwner {
		return ""
	}
	id := q.m.ownerRefFor(sess.codebaseKey, sess.CWD).id
	if id == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(q.m.baseCtx, 2*time.Second)
	defer cancel()
	held, err := q.repo.HeldQuestions(ctx, id)
	if err != nil {
		slog.Warn("questions: reading what the owner holds failed", "session", sess.ID, "error", err)
		return "<session_questions>\nUnknown: could not be read. Use the sessions tool, action list.\n</session_questions>\n"
	}
	if len(held) == 0 {
		return "<session_questions>\nNone: no session waits for an answer from you.\n</session_questions>\n"
	}
	var b strings.Builder
	b.WriteString("<session_questions>\nQuestions of your sessions that are yours to handle. Decide each: sessions action \"answer\", or ask_user with for_question to ask the user in your own words. Left alone, it goes to the user as written at the time shown.\n")
	for i, question := range held {
		line := fmt.Sprintf("- %s from session %s, until %s: %s\n", question.ID, question.SessionID,
			clockTime(question.OwnerAt), escapedPrefix(strings.Join(questionTexts(question), " "), inventoryMaxText))
		if i == inventoryMaxQuestions || b.Len()+len(line) > inventoryMaxBytes {
			fmt.Fprintf(&b, "(and %d more: sessions action \"list\")\n", len(held)-i)
			break
		}
		b.WriteString(line)
	}
	b.WriteString("</session_questions>\n")
	return b.String()
}

func clockTime(ms int64) string { return time.UnixMilli(ms).UTC().Format("15:04 UTC") }

// askedAge says, in steps of a day, how old an open question is getting, so
// the snapshot changes twice in a question's life and not with every minute.
func askedAge(age time.Duration) string {
	switch {
	case age >= 72*time.Hour:
		return ", open for over 3 days: withdraw it, or replace it, unless it still matters as written"
	case age >= 24*time.Hour:
		return ", open for over a day"
	}
	return ""
}

// raiseError explains why a question could not be raised to the user.
func raiseError(id string, err error) (core.Result, bool) {
	var raised *tasks.ErrAlreadyRaised
	var conflict *tasks.ErrQuestionConflict
	switch {
	case errors.As(err, &raised):
		return core.ErrorResult(fmt.Sprintf("Question %s is already with the user as %s. To change it, post with replaces=%s.", id, raised.ID, raised.ID)), true
	case errors.Is(err, askuser.ErrRequiresTap):
		return core.ErrorResult(fmt.Sprintf("Question %s needs the user's own tap: it already reached them, exactly as its session wrote it. Do not ask it again in any form.", id)), true
	case errors.Is(err, tasks.ErrQuestionNotFound):
		return core.ErrorResult(fmt.Sprintf("%s is not an open question of a session you started, so there is nothing to take to the user.", id)), true
	case errors.As(err, &conflict):
		return core.ErrorResult(fmt.Sprintf("Question %s is already %s, so nothing was posted.", id, conflict.State)), true
	}
	return core.Result{}, false
}
