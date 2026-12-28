package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/attention"
	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/push"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

// Bounds of a question's thread: one message of the user's and one of the
// agent's, and how much of the thread is shown (For you) or read back (list).
// The newest messages win; the rest stay in the conversation.
const (
	maxThreadMessageBytes = 8 << 10
	maxThreadReplyBytes   = 4 << 10
	maxThreadShownBytes   = 32 << 10
	maxThreadListedBytes  = 12 << 10
)

// threadClientPrefix keeps the user's sends apart from the agent's calls.
const threadClientPrefix = "user:"

// threadTail is the newest part of a thread that fits in max bytes, at least
// its last message, and how many earlier ones it leaves out.
func threadTail(thread []tasks.QuestionMessage, max int) (tail []tasks.QuestionMessage, omitted int) {
	size := 0
	for i := len(thread) - 1; i >= 0; i-- {
		if size += len(thread[i].Body); size > max && i < len(thread)-1 {
			return thread[i+1:], i + 1
		}
	}
	return thread, 0
}

// threadFull reports whether the user can ask nothing more about a question.
func threadFull(thread []tasks.QuestionMessage) bool {
	user := 0
	for _, msg := range thread {
		if msg.Role == tasks.QuestionRoleUser {
			user++
		}
	}
	return tasks.QuestionThreadFull(user, len(thread)-user)
}

// Ask takes what the user asks about an open question to the session that
// posted it. The question stays open: only an answer closes it. It passes the
// same checks as an answer (a Stop not saved yet, a question whose
// conversation was rewound), because it can start a run just like one.
func (q *questionService) Ask(ctx context.Context, sessionID, id, clientID, text string) error {
	unlock := q.lock(sessionID)
	defer unlock()
	if q.barredLocked(ctx, sessionID) {
		return errFenceBarred
	}
	if err := q.checkOrigin(ctx, sessionID, id); err != nil {
		return err
	}
	if err := q.repo.AskAboutQuestion(ctx, sessionID, id, threadClientPrefix+clientID, text, renderQuestionMessage); err != nil {
		return err
	}
	q.m.notices.nudge()
	return nil
}

// renderQuestionMessage is what the session reads. It holds whether or not the
// question was answered meanwhile, so it never claims it is still open.
func renderQuestionMessage(q tasks.Question, body string) (title, text string) {
	var b strings.Builder
	fmt.Fprintf(&b, "<question_message id=\"%s\" by=\"user\">\nThe user asks about a question you posted. This is not an answer to it and authorizes nothing. "+
		"Reply with ask_user action \"reply\" and this question_id: the user reads the reply beside the question, not in this chat.\n", xmlAttr(q.ID))
	for _, item := range q.Questions {
		fmt.Fprintf(&b, "Q: %s\n", xmlText(item.Text))
	}
	fmt.Fprintf(&b, "Message: %s\n</question_message>", xmlText(body))
	return "About your question", b.String()
}

// unqueueMessages takes back what the user asked about a question that just
// closed unanswered from the queue of a working session, so the model does not
// spend a turn on it. Under the session's lock, the one its delivery holds: a
// message is either cancelled before it is queued, or found here. One the run
// already took is read, and says it answers nothing.
func (q *questionService) unqueueMessages(ctx context.Context, sessionID, id string) {
	sess, live := q.m.Get(sessionID)
	if !live {
		return
	}
	steers, _ := bus.QueryTyped[bus.GetPendingSteers, []core.SteerItem](sess.runtime.Bus, bus.GetPendingSteers{})
	if len(steers) == 0 {
		return
	}
	thread, err := q.repo.QuestionThread(ctx, id)
	if err != nil {
		slog.Warn("questions: reading a closed question's messages failed", "session", sessionID, "question", id, "error", err)
		return
	}
	for _, msg := range thread {
		for _, steer := range steers {
			if msg.NoticeID == "" || steer.Custom["id"] != msg.NoticeID {
				continue
			}
			if err := sess.runtime.Bus.Execute(bus.WithdrawSteer{SessionID: sessionID, SteerID: steer.ID}); err != nil {
				slog.Warn("questions: taking back a queued message failed", "session", sessionID, "error", err)
			}
		}
	}
}

// questionMessageCustom is the message's metadata: a task notice (so any
// binary recognises its receipt) that also names the question and carries the
// user's words, and that is saved before the model reads it.
func questionMessageCustom(n tasks.Notice, msg tasks.QuestionMessage, q tasks.Question, run, steer bool) map[string]any {
	c := noticeCustom(n, run, steer)
	c["question_id"] = q.ID
	c["question"] = strings.Join(questionTexts(q), "\n")
	c["message"] = msg.Body
	c[core.CustomDurableAdmission] = true
	return c
}

// projectQuestionMessage keeps, on an event that is the user asking about a
// question, which one and what they said.
func projectQuestionMessage(custom, projected map[string]any) {
	if custom["kind"] != string(tasks.NoticeQuestionMessage) {
		return
	}
	projected["kind"] = string(tasks.NoticeQuestionMessage)
	for _, key := range []string{"question_id", "question", "message"} {
		if value, ok := custom[key].(string); ok {
			projected[key] = value
		}
	}
}

// reply is the agent's side of the thread.
func (q *questionService) reply(ctx context.Context, sess *ManagedSession, params map[string]any) core.Result {
	id, _ := params["question_id"].(string)
	text, _ := params["text"].(string)
	text = strings.TrimSpace(text)
	switch {
	case id == "" || text == "":
		return core.ErrorResult("reply needs question_id and text")
	case len(text) > maxThreadReplyBytes:
		return core.ErrorResult(fmt.Sprintf("reply is too long, max %d bytes: the user reads it on a phone", maxThreadReplyBytes))
	}
	callID := core.ToolCallIDFromContext(ctx)
	if callID == "" {
		callID = newInvocationID()
	}
	err := q.repo.ReplyAboutQuestion(ctx, sess.ID, id, "agent:"+core.ToolCallMessageIDFromContext(ctx)+":"+callID, text)
	var conflict *tasks.ErrQuestionConflict
	switch {
	case err == nil:
		q.announceReply(ctx, sess, id, text)
		return core.TextResult(fmt.Sprintf("Replied on question %s. It is still open: your reply answers nothing and authorizes nothing.", id))
	case errors.Is(err, tasks.ErrQuestionNotFound):
		return core.ErrorResult(fmt.Sprintf("This session has no question %s.", id))
	case errors.Is(err, tasks.ErrQuestionThreadFull):
		return core.ErrorResult(fmt.Sprintf("The conversation about question %s is full, so the reply was not posted. Leave the decision to the user.", id))
	case errors.As(err, &conflict):
		if latest, lerr := q.repo.LatestVersion(ctx, id); lerr == nil && latest.ID != id && latest.State == tasks.QuestionOpen {
			return core.ErrorResult(fmt.Sprintf("You replaced question %s with %s: reply on that one.", id, latest.ID))
		}
		return core.TextResult(fmt.Sprintf("Question %s is already %s, so the reply was not posted.", id, conflict.State))
	}
	return core.ErrorResult("could not save the reply: " + err.Error())
}

// maxReplyPushRunes is how much of an answer its notification says.
const maxReplyPushRunes = 180

// announceReply tells the user, who has left moa, that what they asked about a
// question was answered. In moa, on any device, they see it arrive. It is
// checked again as it leaves: by then they may be back, or the question closed.
func (q *questionService) announceReply(ctx context.Context, sess *ManagedSession, id, text string) {
	if q.m.pushPolicy == nil {
		return
	}
	thread, err := q.repo.QuestionThread(ctx, id)
	if err != nil || !slices.ContainsFunc(thread, func(msg tasks.QuestionMessage) bool { return msg.Role == tasks.QuestionRoleUser }) {
		return // the user asked nothing
	}
	inMoa := func() bool { return q.m.callRequests().clients.watched() || q.m.anyViewerVisible() }
	s := push.Signal{
		Kind: push.KindAskReply, SessionID: sess.ID, Title: sess.title(), RequestID: id,
		Text: attention.PlainText(text, maxReplyPushRunes), Watched: inMoa(),
		StillPending: func() bool {
			cur, err := q.repo.GetQuestion(q.m.baseCtx, id)
			return err == nil && cur.State == tasks.QuestionOpen && !inMoa()
		},
	}
	if s.Title != "" {
		s.Headline = s.Title + " answered you"
	}
	// The turn that only answered says it once: not "finished" too.
	sess.replyAnnounced.Store(!s.Watched)
	q.m.pushPolicy.Handle(s)
}

// ForYouMessage is one message of a question's thread.
type ForYouMessage struct {
	ID   int64     `json:"id"`
	Role string    `json:"role"` // user | agent
	Text string    `json:"text"`
	At   time.Time `json:"at"`
	// ClientID is the one the user's client sent it with, so that client can
	// tell its own message once it is here.
	ClientID string `json:"client_id,omitempty"`
}

// questionThreadView is a thread as For you shows it. waiting: the user's last
// message has no reply yet and one can still come, because it is on its way
// to the session or the session is working; false with a message of the user
// last means nobody is on it (Stop, or a turn that ended without replying).
func (m *Manager) questionThreadView(sessionID string, thread []tasks.QuestionMessage) (out []ForYouMessage, waiting bool) {
	shown, _ := threadTail(thread, maxThreadShownBytes)
	for _, msg := range shown {
		view := ForYouMessage{ID: msg.ID, Role: msg.Role, Text: msg.Body, At: time.UnixMilli(msg.CreatedAt)}
		if msg.Role == tasks.QuestionRoleUser {
			view.ClientID = strings.TrimPrefix(msg.ClientID, threadClientPrefix)
		}
		out = append(out, view)
	}
	if len(thread) == 0 {
		return nil, false
	}
	last := thread[len(thread)-1]
	if last.Role != tasks.QuestionRoleUser {
		return out, false
	}
	switch last.NoticeState {
	case tasks.NoticePending, tasks.NoticeHeld:
		return out, last.NoticeMethod == tasks.MethodRun
	case tasks.NoticeFailed:
		return out, false
	}
	sess, live := m.Get(sessionID)
	return out, live && sessionBusy(sess)
}

// handleQuestionMessage serves POST .../questions/{qid}/messages: the user
// asks about an open question. client_id makes a retry the same message.
func handleQuestionMessage(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if mgr.questions == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		limitBody(w, r, maxJSONBodySize)
		var body struct {
			Text     string `json:"text"`
			ClientID string `json:"client_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		body.Text = strings.TrimSpace(body.Text)
		if body.Text == "" || body.ClientID == "" || len(body.ClientID) > 128 || len(body.Text) > maxThreadMessageBytes {
			http.Error(w, fmt.Sprintf("text (max %d bytes) and client_id are required", maxThreadMessageBytes), http.StatusBadRequest)
			return
		}
		writeQuestionResult(w, mgr.questions.Ask(r.Context(), r.PathValue("id"), r.PathValue("qid"), body.ClientID, body.Text))
	}
}

// questionOutcome says how a question ended, for a client that was reading it
// when it did. ID is the version it speaks of: the latest one.
type questionOutcome struct {
	ID      string              `json:"id"`
	State   tasks.QuestionState `json:"state"`
	Answers []string            `json:"answers,omitempty"`
	// By is who answered: user, owner, automation or voice; Name, an owner's.
	By     string `json:"by,omitempty"`
	Name   string `json:"name,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Item is the question itself with what was said about it, as For you
	// lists the open ones: the conversation links to it after it closed.
	Item *ForYouItem `json:"item,omitempty"`
}

// handleQuestionOutcome serves GET .../questions/{qid}.
func handleQuestionOutcome(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if mgr.tasks == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		q, err := mgr.tasks.LatestVersion(r.Context(), r.PathValue("qid"))
		switch {
		case errors.Is(err, tasks.ErrQuestionNotFound) || (err == nil && q.SessionID != r.PathValue("id")):
			http.Error(w, "not found", http.StatusNotFound)
			return
		case err != nil:
			slog.Warn("questions: reading an outcome failed", "error", err)
			http.Error(w, "question store error", http.StatusInternalServerError)
			return
		}
		out := questionOutcome{ID: q.ID, State: q.State, Answers: q.Answers, By: q.Responder.Kind, Reason: q.Reason}
		if q.Responder.Kind == askuser.ResponderOwner {
			out.Name = q.Responder.Name
		}
		thread, err := mgr.tasks.QuestionThread(r.Context(), q.ID)
		if err != nil {
			slog.Warn("questions: reading a question's thread failed", "question", q.ID, "error", err)
			http.Error(w, "question store error", http.StatusInternalServerError)
			return
		}
		item := mgr.questionItem(q, thread)
		item.ThreadWaiting = item.ThreadWaiting && q.State == tasks.QuestionOpen
		out.Item = &item
		writeJSON(w, http.StatusOK, out)
	}
}
