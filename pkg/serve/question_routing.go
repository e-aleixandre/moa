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
// Everything that moves a question between the two happens on the task
// scheduler's pass, which already sleeps until the next thing due: the time
// that is up, an owner that failed, and the session at the other end of a
// question that just closed. The rest only marks it and nudges the pass.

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
				q.ownerFailed(q.m.ownerRefFor(sess.codebaseKey, sess.CWD).id)
			}
		case bus.ProviderExecutionChanged:
			if e.State.Phase == "provider_wait" && sess.Kind == session.KindOwner {
				q.m.planner.nudge()
			}
		}
	}))
}

// ownerFailed records that an owner cannot handle what it holds now.
func (q *questionService) ownerFailed(ownerID string) {
	if q == nil || ownerID == "" {
		return
	}
	q.failedOwners.Store(ownerID, struct{}{})
	q.m.planner.nudge()
}

// touchTied marks the session at the other end of a question that just closed
// or changed hands, so the pass brings what it shows up to date. It may be
// called under the question's session lock: it takes no other.
func (q *questionService) touchTied(ctx context.Context, question tasks.Question) {
	if question.Raises == "" && question.OwnerState != tasks.OwnerRaised {
		return
	}
	other, ok, err := q.repo.TiedQuestion(ctx, question)
	if err != nil {
		slog.Warn("questions: reading the other half of a raised question failed", "question", question.ID, "error", err)
	}
	if ok {
		q.stale.Store(other.SessionID, struct{}{})
		q.m.planner.nudge()
	}
}

// touchAll is touchTied after a session was deleted, which settles its
// questions in bulk: any loaded session may have been at the other end.
func (q *questionService) touchAll() {
	if !q.engaged() {
		return
	}
	for _, sess := range q.m.liveSessionsExcept("") {
		if sess.runtime.Context().Approvals.HasOpenAsync() {
			q.stale.Store(sess.ID, struct{}{})
		}
	}
	q.m.planner.nudge()
}

// detached is the user taking a session away from its owner.
func (q *questionService) detached(sessionID string) {
	if !q.engaged() {
		return
	}
	passed, err := q.repo.DetachQuestions(q.m.baseCtx, sessionID)
	if err != nil {
		// The time each question already has still passes it to the user.
		slog.Warn("questions: passing a detached session's questions failed", "session", sessionID, "error", err)
	}
	q.announce(passed)
}

// ownerDeleted passes what a deleted owner held.
func (q *questionService) ownerDeleted(ownerID string) {
	if !q.engaged() {
		return
	}
	passed, err := q.repo.PassOwnerQuestions(q.m.baseCtx, ownerID, tasks.OwnerGone)
	if err != nil {
		slog.Warn("questions: passing a deleted owner's questions failed", "owner", ownerID, "error", err)
	}
	q.announce(passed)
}

// route is the scheduler's part: it passes to the user what no owner is going
// to handle.
func (q *questionService) route(ctx context.Context) {
	if !q.engaged() {
		return
	}
	q.stale.Range(func(key, _ any) bool {
		q.stale.Delete(key)
		q.refresh(ctx, key.(string))
		return true
	})
	held, err := q.repo.HeldQuestions(ctx, "")
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("questions: reading what the owners hold failed", "error", err)
		}
		return
	}
	var passed []tasks.Question
	seen := map[string]bool{}
	for _, question := range held {
		id := question.OwnerID
		if seen[id] {
			continue
		}
		seen[id] = true
		reason := ""
		if _, failed := q.failedOwners.Load(id); failed {
			reason = tasks.OwnerFailed
		} else if ref := q.m.ownerSessionOf(id); ref != "" && q.m.ownerWaitsForQuota(ref) {
			reason = tasks.OwnerNoQuota
		}
		if reason == "" {
			continue
		}
		got, err := q.repo.PassOwnerQuestions(ctx, id, reason)
		if err != nil {
			slog.Warn("questions: passing an owner's questions failed", "owner", id, "reason", reason, "error", err)
			continue
		}
		passed = append(passed, got...)
	}
	// A failure is about what was held then: a later question waits for the
	// owner's next turn, or for its time.
	q.failedOwners.Range(func(key, _ any) bool { q.failedOwners.Delete(key); return true })
	due, err := q.repo.RouteQuestions(ctx)
	if err != nil && ctx.Err() == nil {
		slog.Warn("questions: passing what is due failed", "error", err)
	}
	q.announce(append(passed, due...))
}

// announce brings the sessions of questions that changed hands up to date and
// alerts the user of the ones that are theirs now. A loaded session says it on
// its bus, like any new question; the rest have nobody to say it for them.
func (q *questionService) announce(changed []tasks.Question) {
	for _, question := range changed {
		slog.Info("question changed hands", "question", question.ID, "session", question.SessionID,
			"owner", question.OwnerID, "state", question.OwnerState, "reason", question.OwnerReason)
		if _, live := q.m.Get(question.SessionID); live {
			q.refresh(q.m.baseCtx, question.SessionID)
			continue
		}
		if question.OwnerState == tasks.OwnerPassed {
			q.pushPassed(question)
		}
	}
	if len(changed) > 0 {
		q.m.rosterChanged()
	}
}

// pushPassed alerts about a question of a session that is not loaded.
func (q *questionService) pushPassed(question tasks.Question) {
	if q.m.pushPolicy == nil {
		return
	}
	q.m.pushPolicy.Handle(push.Signal{
		Kind: push.KindAsk, SessionID: question.SessionID, Title: q.m.sessionTitle(question.SessionID), RequestID: question.ID,
		StillPending: func() bool {
			cur, err := q.repo.GetQuestion(q.m.baseCtx, question.ID)
			return err == nil && cur.State == tasks.QuestionOpen && !cur.WithOwner()
		},
	})
}

// refresh makes a loaded session's projection match the store after something
// outside it closed one of its questions or moved it between the owner and the
// user.
func (q *questionService) refresh(ctx context.Context, sessionID string) {
	sess, ok := q.m.Get(sessionID)
	if !ok {
		return
	}
	unlock := q.lock(sessionID)
	defer unlock()
	open, err := q.Open(ctx, sessionID)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("questions: refreshing a session's questions failed", "session", sessionID, "error", err)
		}
		return
	}
	shown := map[string]bus.PendingAskInfo{}
	for _, ask := range sess.runtime.Context().Approvals.AsyncAsks() {
		shown[ask.ID] = ask
	}
	for _, question := range open {
		before, known := shown[question.ID]
		delete(shown, question.ID)
		if !known {
			continue // the session is still loading what it had open (seed)
		}
		if now := q.askInfo(question); now.AskOwner != before.AskOwner {
			q.project(sess, question, false)
			q.publish(sess, question, true, now.Passed != "" && before.Passed == "")
		}
	}
	for id := range shown {
		if question, err := q.repo.GetQuestion(ctx, id); err == nil {
			q.m.withdrawQuestionCall(question)
		}
		q.retire(sessionID, id)
	}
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
