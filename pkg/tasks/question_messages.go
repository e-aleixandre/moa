package tasks

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// A question's thread: what the user asked about it before deciding, and what
// the agent replied. It is a conversation beside the question, never an answer
// to it: nothing here changes the question's state or what it takes to answer
// it.
//
// Invariants: a message is accepted only while its question is open, in the
// same transaction that reads it open; the user's message and the notice that
// carries it to the session are written together; a question that closes
// without an answer cancels the notices not yet delivered in the transaction
// that closes it. An answered one keeps them: they were said first and reach
// the session before the answer.

// NoticeQuestionMessage is the outbox kind of a message about a question. Its
// task_id is 0.
const NoticeQuestionMessage NoticeKind = "question_message"

// ReasonQuestionClosed fails a message whose question closed unanswered.
const ReasonQuestionClosed = "question_closed"

// Who wrote a thread message.
const (
	QuestionRoleUser  = "user"
	QuestionRoleAgent = "agent"
)

// Limits of a thread: a decision that needs more is no longer one question.
// The agent's is larger, so it can answer what the user was let ask; if it
// spends them all, the user cannot ask what nobody could answer.
const (
	MaxQuestionUserMessages  = 20
	MaxQuestionAgentMessages = 40
)

// QuestionThreadFull reports whether the user can ask nothing more, given how
// many messages each side has written.
func QuestionThreadFull(user, agent int) bool {
	return user >= MaxQuestionUserMessages || agent >= MaxQuestionAgentMessages
}

// ErrQuestionThreadFull refuses one message more.
var ErrQuestionThreadFull = errors.New("the conversation about this question is full")

// QuestionMessage is one message of a question's thread. NoticeState and
// NoticeMethod are the delivery of a user's message, "" for an agent's.
type QuestionMessage struct {
	ID           int64
	SessionID    string
	QuestionID   string
	Role         string
	Body         string
	ClientID     string // names the send, for whoever made it
	NoticeID     string
	CreatedAt    int64
	NoticeState  string
	NoticeMethod string
}

const questionMessageCols = `m.id, m.session_id, m.question_id, m.role, m.body, m.client_id, m.notice_id, m.created_at,
	COALESCE(n.state, ''), COALESCE(n.method, '')`

const questionMessageFrom = ` FROM question_messages m LEFT JOIN task_notifications n ON n.id = m.notice_id AND m.notice_id <> '' `

func queryQuestionMessages(ctx context.Context, q querier, where string, args ...any) ([]QuestionMessage, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+questionMessageCols+questionMessageFrom+"WHERE "+where, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []QuestionMessage
	for rows.Next() {
		var m QuestionMessage
		if err := rows.Scan(&m.ID, &m.SessionID, &m.QuestionID, &m.Role, &m.Body, &m.ClientID, &m.NoticeID, &m.CreatedAt, &m.NoticeState, &m.NoticeMethod); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// AskAboutQuestion adds the user's message to an open question's thread and
// queues it for the session that asked, waking it. clientID identifies the
// send: repeating it is a no-op that succeeds, even once the question closed.
// render makes the notice's title and text. Any other message to a question
// that is no longer open is a *ErrQuestionConflict, and one past the limit
// ErrQuestionThreadFull.
func (r *Repo) AskAboutQuestion(ctx context.Context, sessionID, questionID, clientID, body string, render func(q Question, body string) (title, text string)) error {
	_, err := r.addQuestionMessage(ctx, sessionID, questionID, QuestionRoleUser, clientID, body, render)
	return err
}

// ReplyAboutQuestion adds the agent's message to an open question's thread.
// clientID identifies the call that wrote it, so a retried call says it once:
// added is false for the repeated one.
func (r *Repo) ReplyAboutQuestion(ctx context.Context, sessionID, questionID, clientID, body string) (added bool, err error) {
	return r.addQuestionMessage(ctx, sessionID, questionID, QuestionRoleAgent, clientID, body, nil)
}

func (r *Repo) addQuestionMessage(ctx context.Context, sessionID, questionID, role, clientID, body string, render func(Question, string) (string, string)) (added bool, err error) {
	body = strings.TrimSpace(body)
	if body == "" || clientID == "" {
		return false, invalid("a message about a question needs a text and an id")
	}
	err = r.write(ctx, func(tx *sql.Tx) (bool, error) {
		added = false
		var seen bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM question_messages WHERE session_id = ? AND client_id = ?)`,
			sessionID, clientID).Scan(&seen); err != nil || seen {
			return false, err
		}
		qs, err := r.queryQuestions(ctx, tx, "id = ?", questionID)
		switch {
		case err != nil:
			return false, err
		case len(qs) == 0 || qs[0].SessionID != sessionID:
			return false, ErrQuestionNotFound
		case qs[0].State != QuestionOpen:
			return false, &ErrQuestionConflict{State: qs[0].State}
		}
		var user, agent int
		if err := tx.QueryRowContext(ctx, `SELECT count(CASE WHEN role = 'user' THEN 1 END), count(CASE WHEN role = 'agent' THEN 1 END)
			FROM question_messages WHERE question_id = ?`, questionID).Scan(&user, &agent); err != nil {
			return false, err
		}
		if (role == QuestionRoleUser && QuestionThreadFull(user, agent)) || (role == QuestionRoleAgent && agent >= MaxQuestionAgentMessages) {
			return false, ErrQuestionThreadFull
		}
		noticeID := ""
		if role == QuestionRoleUser {
			title, text := render(qs[0], body)
			if noticeID, err = r.insertNotice(ctx, tx, 0, NoticeQuestionMessage, sessionID, DeliverWake, title, text); err != nil {
				return false, err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO question_messages(session_id, question_id, role, body, client_id, notice_id, created_at)
			VALUES (?,?,?,?,?,?,?)`, sessionID, questionID, role, body, clientID, noticeID, r.now().UnixMilli())
		added = err == nil
		return added, err
	})
	return added && err == nil, err
}

// cancelQuestionMessages fails the undelivered messages of a question that is
// closing unanswered.
func cancelQuestionMessages(ctx context.Context, tx *sql.Tx, questionID string, now int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE task_notifications SET state = 'failed', reason = ?, updated_at = ?
		WHERE kind = 'question_message' AND state IN ('pending','held','sent')
		AND id IN (SELECT notice_id FROM question_messages WHERE question_id = ? AND notice_id <> '')`,
		ReasonQuestionClosed, now, questionID)
	return err
}

// OpenQuestionThreads returns the threads of every open question, oldest
// message first, by question.
func (r *Repo) OpenQuestionThreads(ctx context.Context) (map[string][]QuestionMessage, error) {
	return r.questionThreads(ctx, "m.question_id IN (SELECT id FROM questions WHERE state = 'open')")
}

// QuestionThread returns one question's thread, oldest message first.
func (r *Repo) QuestionThread(ctx context.Context, questionID string) ([]QuestionMessage, error) {
	threads, err := r.questionThreads(ctx, "m.question_id = ?", questionID)
	return threads[questionID], err
}

func (r *Repo) questionThreads(ctx context.Context, where string, args ...any) (map[string][]QuestionMessage, error) {
	rd, err := r.reader()
	if err != nil || rd == nil {
		return nil, err
	}
	msgs, err := queryQuestionMessages(ctx, rd, where+" ORDER BY m.id", args...)
	if err != nil || len(msgs) == 0 {
		return nil, err
	}
	out := map[string][]QuestionMessage{}
	for _, m := range msgs {
		out[m.QuestionID] = append(out[m.QuestionID], m)
	}
	return out, nil
}

// QuestionMessageByNotice returns the message a notice carries and its
// question as it is now.
func (r *Repo) QuestionMessageByNotice(ctx context.Context, noticeID string) (QuestionMessage, Question, error) {
	rd, err := r.reader()
	if err != nil {
		return QuestionMessage{}, Question{}, err
	}
	if rd == nil {
		return QuestionMessage{}, Question{}, ErrQuestionNotFound
	}
	msgs, err := queryQuestionMessages(ctx, rd, "m.notice_id = ?", noticeID)
	if err != nil {
		return QuestionMessage{}, Question{}, err
	}
	if len(msgs) == 0 {
		return QuestionMessage{}, Question{}, ErrQuestionNotFound
	}
	q, err := r.GetQuestion(ctx, msgs[0].QuestionID)
	return msgs[0], q, err
}

// EarlierVersions maps each open question to the IDs of the versions it took
// the place of.
func (r *Repo) EarlierVersions(ctx context.Context) (map[string][]string, error) {
	rd, err := r.reader()
	if err != nil || rd == nil {
		return nil, err
	}
	rows, err := rd.QueryContext(ctx, `WITH RECURSIVE v(current, session, id) AS (
		SELECT id, session_id, id FROM questions WHERE state = 'open'
		UNION SELECT v.current, v.session, q.id FROM v JOIN questions q
			ON q.session_id = v.session AND q.state = 'withdrawn' AND q.reason = ? || v.id)
		SELECT current, id FROM v WHERE id <> current`, replacedBy)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]string{}
	for rows.Next() {
		var current, id string
		if err := rows.Scan(&current, &id); err != nil {
			return nil, err
		}
		out[current] = append(out[current], id)
	}
	return out, rows.Err()
}

// LatestVersion returns the question that took the place of id, following
// every replacement, or the question itself when nothing did.
func (r *Repo) LatestVersion(ctx context.Context, id string) (Question, error) {
	q, err := r.GetQuestion(ctx, id)
	for seen := map[string]bool{id: true}; err == nil; {
		next := q.ReplacedBy()
		if next == "" || seen[next] {
			break
		}
		seen[next] = true
		var later Question
		if later, err = r.GetQuestion(ctx, next); err == nil && later.SessionID == q.SessionID {
			q = later
		}
	}
	return q, err
}
