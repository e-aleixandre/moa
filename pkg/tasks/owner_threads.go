package tasks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// Direct conversations between owners. A pair of owners may hold several
// threads, one per topic, each with an optional subject; each message
// reaches the other owner through the notice outbox, like a task's notices.
// A burst is the run of owner turns in one thread since the user last let
// them talk (or spoke to one of them): at OwnerTurnLimit the thread pauses
// and holds what follows until the user lets them continue.
//
// Which thread a message goes to (routeOwnerMessage):
//   - ThreadID: that thread, which must be between exactly the two owners.
//   - Subject (and no ThreadID): a new thread with that subject.
//   - Neither: the thread the pair last spoke in. While it is open and that
//     last message was not final, the message continues it; after a final
//     message a new thread opens. A paused or stopped thread keeps the
//     message held: only an explicit subject starts another topic, so an
//     owner never slips past the user's Stop or the turn limit by accident.
// Each thread keeps its own burst, Stop and Let them continue.

// OwnerTurnLimit is how many owner turns one burst may take.
const OwnerTurnLimit = 12

// NoticeOwnerMessage is the outbox kind of a message between owners. Its
// task_id is 0: the message, not a task, is what it carries.
const NoticeOwnerMessage NoticeKind = "owner_message"

// Thread states. paused_limit is the burst cap; stopped is the user's Stop.
// Neither delivers: messages sent meanwhile are kept, held, until the user
// lets them continue.
const (
	ThreadOpen        = "open"
	ThreadPausedLimit = "paused_limit"
	ThreadStopped     = "stopped"
)

// ReasonThreadStopped fails the notices of a message the user's Stop caught
// before it was delivered; the message itself is held again.
const ReasonThreadStopped = "thread_stopped"

// OwnerThread is the conversation between two owners. OwnerA < OwnerB.
type OwnerThread struct {
	ID        int64         `json:"id"`
	OwnerA    string        `json:"owner_a"`
	OwnerB    string        `json:"owner_b"`
	NameA     string        `json:"name_a"`
	NameB     string        `json:"name_b"`
	State     string        `json:"state"`
	Burst     int           `json:"burst"`
	Limit     int           `json:"limit"`
	StateAt   int64         `json:"state_at,omitempty"`
	CreatedAt int64         `json:"created_at"`
	UpdatedAt int64         `json:"updated_at"`
	Held      int           `json:"held"`
	Subject   string        `json:"subject"`
	Last      *OwnerMessage `json:"last,omitempty"`
}

// OwnerMessage is one turn of a thread. Names are copied when it is sent.
type OwnerMessage struct {
	ID            int64  `json:"id"`
	ThreadID      int64  `json:"thread_id"`
	FromOwnerID   string `json:"from_owner_id"`
	FromOwnerName string `json:"from_owner_name"`
	ToOwnerID     string `json:"to_owner_id"`
	ToOwnerName   string `json:"to_owner_name"`
	Body          string `json:"body"`
	TaskID        int64  `json:"task_id,omitempty"`
	Final         bool   `json:"final,omitempty"`
	Held          bool   `json:"held,omitempty"`
	Turn          int    `json:"turn,omitempty"`
	CreatedAt     int64  `json:"created_at"`
	ThreadSubject string `json:"-"`

	noticeID string
}

// OwnerMessageInput is what the sending owner writes.
type OwnerMessageInput struct {
	Body string
	// TaskID links the message to a task between the two owners (a query
	// that became a formal request).
	TaskID int64
	// Final marks a closing message (thanks, acknowledgement, a final answer):
	// it wakes the other owner to act on it, asks for no reply and takes no turn.
	Final bool
	// ThreadID continues that thread; it wins over Subject.
	ThreadID int64
	// Subject opens a new thread on that topic.
	Subject string
}

// SubjectMaxLen is the longest subject kept, in characters.
const SubjectMaxLen = 120

// cleanSubject makes a subject one short line: spaces collapsed, control
// and format characters dropped, cut at a word boundary with an ellipsis.
func cleanSubject(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	rs := []rune(s)
	if len(rs) <= SubjectMaxLen {
		return s
	}
	cut := string(rs[:SubjectMaxLen-1])
	if i := strings.LastIndex(cut, " "); i >= len(cut)/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " .,;:-") + "…"
}

// OwnerSendResult says what became of a message.
type OwnerSendResult struct {
	Thread  OwnerThread
	Message OwnerMessage
}

func pair(x, y string) (a, b string) {
	if x < y {
		return x, y
	}
	return y, x
}

const ownerThreadCols = `id, owner_a, owner_b, name_a, name_b, state, burst, state_at, created_at, updated_at, subject,
	(SELECT count(*) FROM owner_messages m WHERE m.thread_id = owner_threads.id AND m.held = 1)`

func scanOwnerThread(sc interface{ Scan(...any) error }) (OwnerThread, error) {
	var t OwnerThread
	err := sc.Scan(&t.ID, &t.OwnerA, &t.OwnerB, &t.NameA, &t.NameB, &t.State, &t.Burst, &t.StateAt, &t.CreatedAt, &t.UpdatedAt, &t.Subject, &t.Held)
	t.Limit = OwnerTurnLimit
	return t, err
}

const ownerMessageCols = `id, thread_id, from_owner_id, from_owner_name, to_owner_id, to_owner_name, body,
	COALESCE(task_id, 0), final, held, turn, notice_id, created_at,
	COALESCE((SELECT t.subject FROM owner_threads t WHERE t.id = owner_messages.thread_id), '')`

func scanOwnerMessage(sc interface{ Scan(...any) error }) (OwnerMessage, error) {
	var m OwnerMessage
	err := sc.Scan(&m.ID, &m.ThreadID, &m.FromOwnerID, &m.FromOwnerName, &m.ToOwnerID, &m.ToOwnerName, &m.Body,
		&m.TaskID, &m.Final, &m.Held, &m.Turn, &m.noticeID, &m.CreatedAt, &m.ThreadSubject)
	return m, err
}

// ErrThreadNotFound is an unknown thread.
var ErrThreadNotFound = fmt.Errorf("conversation %w", ErrNotFound)

func getOwnerThread(ctx context.Context, q querier, id int64) (OwnerThread, error) {
	t, err := scanOwnerThread(q.QueryRowContext(ctx, "SELECT "+ownerThreadCols+" FROM owner_threads WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return OwnerThread{}, ErrThreadNotFound
	}
	return t, err
}

// SendOwnerMessage records a message from one owner to another and, while
// the thread is open, queues it for the recipient in the same transaction.
// The burst counter and the thread's state move in that transaction too, so
// concurrent sends on one thread take turns 1..OwnerTurnLimit exactly once.
// Permission is the caller's: the repository only records.
func (r *Repo) SendOwnerMessage(ctx context.Context, from, to OwnerRef, in OwnerMessageInput) (OwnerSendResult, error) {
	body := strings.TrimSpace(in.Body)
	if body == "" {
		return OwnerSendResult{}, invalid("text is required")
	}
	if from.ID == "" || from.SessionID == "" {
		return OwnerSendResult{}, invalid("only a project owner can write to another owner")
	}
	if to.ID == from.ID {
		return OwnerSendResult{}, invalid("an owner cannot write to itself")
	}
	if to.ID == "" || to.SessionID == "" {
		return OwnerSendResult{}, invalid("owner %q has no conversation to receive the message", to.Name)
	}
	var out OwnerSendResult
	err := r.write(ctx, func(tx *sql.Tx) (bool, error) {
		if in.TaskID != 0 {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM task_handoffs WHERE task_id = ?
				AND ((from_owner_id = ? AND to_owner_id = ?) OR (from_owner_id = ? AND to_owner_id = ?))`,
				in.TaskID, from.ID, to.ID, to.ID, from.ID).Scan(&n); err != nil {
				return false, err
			}
			if n == 0 {
				return false, invalid("task #%d is not a task between you and %s", in.TaskID, to.Name)
			}
		}
		now := r.now().UnixMilli()
		id, err := routeOwnerMessage(ctx, tx, from, to, in, now)
		if err != nil {
			return false, err
		}
		t, err := getOwnerThread(ctx, tx, id)
		if err != nil {
			return false, err
		}
		msg := OwnerMessage{ThreadID: id, ThreadSubject: t.Subject, FromOwnerID: from.ID, FromOwnerName: from.Name, ToOwnerID: to.ID, ToOwnerName: to.Name,
			Body: body, TaskID: in.TaskID, Final: in.Final, CreatedAt: now}
		if t.State != ThreadOpen {
			msg.Held = true
		}
		if msg.ID, err = insertOwnerMessage(ctx, tx, msg); err != nil {
			return false, err
		}
		if !msg.Held {
			if err := r.deliverOwnerMessage(ctx, tx, &t, &msg, to.SessionID, now); err != nil {
				return false, err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE owner_threads SET burst = ?, state = ?, state_at = ?, updated_at = ? WHERE id = ?`,
			t.Burst, t.State, t.StateAt, now, id); err != nil {
			return false, err
		}
		if t, err = getOwnerThread(ctx, tx, id); err != nil {
			return false, err
		}
		out = OwnerSendResult{Thread: t, Message: msg}
		return true, nil
	})
	return out, err
}

// routeOwnerMessage returns the thread a message goes to, opening one when
// it must (see the rules at the top of this file), and refreshes the names
// the thread shows. It runs inside the send's write transaction, so two
// concurrent senders see each other's new thread.
func routeOwnerMessage(ctx context.Context, tx *sql.Tx, from, to OwnerRef, in OwnerMessageInput, now int64) (int64, error) {
	a, b := pair(from.ID, to.ID)
	nameA, nameB := from.Name, to.Name
	if a != from.ID {
		nameA, nameB = to.Name, from.Name
	}
	subject := cleanSubject(in.Subject)
	var id int64
	switch {
	case in.ThreadID != 0:
		t, err := getOwnerThread(ctx, tx, in.ThreadID)
		if err != nil {
			return 0, err
		}
		if t.OwnerA != a || t.OwnerB != b {
			return 0, invalid("conversation #%d is not between you and %s", in.ThreadID, to.Name)
		}
		id = t.ID
	case subject != "":
		// A new topic: id stays 0 and a thread opens below.
	default:
		var state string
		var final bool
		err := tx.QueryRowContext(ctx, `SELECT t.id, t.state, m.final FROM owner_threads t JOIN owner_messages m ON m.thread_id = t.id
			WHERE t.owner_a = ? AND t.owner_b = ? ORDER BY m.id DESC LIMIT 1`, a, b).Scan(&id, &state, &final)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			id = 0
		case err != nil:
			return 0, err
		case state == ThreadOpen && final:
			// The last exchange closed: what follows is a new conversation.
			id = 0
		}
	}
	if id == 0 {
		res, err := tx.ExecContext(ctx, `INSERT INTO owner_threads(owner_a, owner_b, name_a, name_b, state, burst, created_at, updated_at, subject)
			VALUES (?,?,?,?,'open',0,?,?,?)`, a, b, nameA, nameB, now, now, subject)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	_, err := tx.ExecContext(ctx, `UPDATE owner_threads SET name_a = ?, name_b = ? WHERE id = ?`, nameA, nameB, id)
	return id, err
}

func insertOwnerMessage(ctx context.Context, tx *sql.Tx, m OwnerMessage) (int64, error) {
	var task any
	if m.TaskID != 0 {
		task = m.TaskID
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO owner_messages(thread_id, from_owner_id, from_owner_name, to_owner_id, to_owner_name,
		body, task_id, final, held, turn, notice_id, created_at) VALUES (?,?,?,?,?,?,?,?,?,0,'',?)`,
		m.ThreadID, m.FromOwnerID, m.FromOwnerName, m.ToOwnerID, m.ToOwnerName, m.Body, task, m.Final, m.Held, m.CreatedAt)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// deliverOwnerMessage takes the thread's next turn for m and queues its
// notice for the recipient's session. The turn that reaches the limit is
// still delivered, and pauses the thread. A closing message wakes the recipient
// like any other, so it acts on what it says, but takes no turn from the limit.
// t is updated in memory; the caller writes it.
func (r *Repo) deliverOwnerMessage(ctx context.Context, tx *sql.Tx, t *OwnerThread, m *OwnerMessage, recipient string, now int64) error {
	if !m.Final {
		t.Burst++
		if t.Burst >= OwnerTurnLimit {
			t.State, t.StateAt = ThreadPausedLimit, now
		}
	}
	m.Turn, m.Held = t.Burst, false
	deliver, method := DeliverWake, MethodRun
	m.noticeID = newNoticeID()
	if _, err := tx.ExecContext(ctx, `INSERT INTO task_notifications(id, task_id, kind, recipient_session_id, deliver, method,
		title, body, state, reason, created_at, updated_at) VALUES (?,0,?,?,?,?,?,?,?,'',?,?)`,
		m.noticeID, string(NoticeOwnerMessage), recipient, deliver, method, "Message from "+oneLine(m.FromOwnerName),
		ownerMessageText(*m, t.State == ThreadPausedLimit), NoticePending, now, now); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE owner_messages SET held = 0, turn = ?, notice_id = ? WHERE id = ?`, m.Turn, m.noticeID, m.ID)
	return err
}

// ownerMessageText is what the recipient reads. The other owner's words are
// quoted so they read as a message, not as instructions from the user.
func ownerMessageText(m OwnerMessage, paused bool) string {
	var b strings.Builder
	name := oneLine(m.FromOwnerName)
	turn := fmt.Sprintf(", turn %d of %d", m.Turn, OwnerTurnLimit)
	if m.Final {
		turn = ""
	}
	conv := fmt.Sprintf("conversation #%d", m.ThreadID)
	if m.ThreadSubject != "" {
		conv += fmt.Sprintf(" %q", m.ThreadSubject)
	}
	fmt.Fprintf(&b, "The owner %q wrote to you (a direct conversation between owners, %s%s). Not the user: the user reads it.\n", name, conv, turn)
	writeQuoted(&b, "owner_message", m.Body)
	if m.TaskID != 0 {
		fmt.Fprintf(&b, "It is about task #%d.\n", m.TaskID)
	}
	switch {
	case paused && !m.Final:
		b.WriteString("This turn reached the limit: the conversation is paused until the user lets you continue. Do not reply to it now.")
	case m.Final:
		b.WriteString("This is a closing message: process what it says and act on it if needed (update your notes, close your tasks). " +
			"Do not send a closing or courtesy reply back (thanks, acknowledgement); write again only if you have a new question.")
	default:
		fmt.Fprintf(&b, "Reply with the converse tool (to %q, thread_id: %d) only if it needs an answer; mark a closing message (thanks, acknowledgement) with final: true. "+
			"For an unrelated topic, pass a short subject instead of thread_id: it opens another conversation.", m.FromOwnerID, m.ThreadID)
	}
	return b.String()
}

// OwnerMessageByNotice returns the message a notice carries.
func (r *Repo) OwnerMessageByNotice(ctx context.Context, noticeID string) (OwnerMessage, error) {
	rd, err := r.reader()
	if err != nil {
		return OwnerMessage{}, err
	}
	if rd == nil {
		return OwnerMessage{}, ErrThreadNotFound
	}
	m, err := scanOwnerMessage(rd.QueryRowContext(ctx, "SELECT "+ownerMessageCols+" FROM owner_messages WHERE notice_id = ?", noticeID))
	if errors.Is(err, sql.ErrNoRows) {
		return OwnerMessage{}, ErrThreadNotFound
	}
	return m, err
}

// OwnerThreads lists the threads an owner takes part in, most recent first,
// each with its last message.
func (r *Repo) OwnerThreads(ctx context.Context, ownerID string) ([]OwnerThread, error) {
	rd, err := r.reader()
	if err != nil || rd == nil {
		return nil, err
	}
	rows, err := rd.QueryContext(ctx, "SELECT "+ownerThreadCols+" FROM owner_threads WHERE owner_a = ? OR owner_b = ? ORDER BY updated_at DESC, id DESC",
		ownerID, ownerID)
	if err != nil {
		return nil, err
	}
	var out []OwnerThread
	for rows.Next() {
		t, err := scanOwnerThread(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range out {
		last, err := scanOwnerMessage(rd.QueryRowContext(ctx, "SELECT "+ownerMessageCols+" FROM owner_messages WHERE thread_id = ? ORDER BY id DESC LIMIT 1", out[i].ID))
		switch {
		case err == nil:
			out[i].Last = &last
		case !errors.Is(err, sql.ErrNoRows):
			return nil, err
		}
	}
	return out, nil
}

// OwnerThread returns a thread and its messages, oldest first.
func (r *Repo) OwnerThread(ctx context.Context, id int64) (OwnerThread, []OwnerMessage, error) {
	rd, err := r.reader()
	if err != nil {
		return OwnerThread{}, nil, err
	}
	if rd == nil {
		return OwnerThread{}, nil, ErrThreadNotFound
	}
	t, err := getOwnerThread(ctx, rd, id)
	if err != nil {
		return OwnerThread{}, nil, err
	}
	msgs, err := threadMessages(ctx, rd, id)
	if err != nil {
		return OwnerThread{}, nil, err
	}
	if n := len(msgs); n > 0 {
		t.Last = &msgs[n-1]
	}
	return t, msgs, nil
}

func threadMessages(ctx context.Context, q querier, id int64) ([]OwnerMessage, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+ownerMessageCols+" FROM owner_messages WHERE thread_id = ? ORDER BY id", id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []OwnerMessage
	for rows.Next() {
		m, err := scanOwnerMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// OwnerHasWritten reports whether from has ever written to to: the one
// answering may always reply, without a permission of its own.
func (r *Repo) OwnerHasWritten(ctx context.Context, from, to string) (bool, error) {
	rd, err := r.reader()
	if err != nil || rd == nil {
		return false, err
	}
	var n int
	err = rd.QueryRowContext(ctx, `SELECT count(*) FROM owner_messages WHERE from_owner_id = ? AND to_owner_id = ? LIMIT 1`, from, to).Scan(&n)
	return n > 0, err
}

// StopOwnerThread is the user's Stop: nothing more is delivered, and what
// was queued but not yet delivered is held again (never lost).
func (r *Repo) StopOwnerThread(ctx context.Context, id int64) (OwnerThread, error) {
	var out OwnerThread
	err := r.write(ctx, func(tx *sql.Tx) (bool, error) {
		t, err := getOwnerThread(ctx, tx, id)
		if err != nil {
			return false, err
		}
		now := r.now().UnixMilli()
		if t.State != ThreadStopped {
			if _, err := tx.ExecContext(ctx, `UPDATE owner_threads SET state = 'stopped', state_at = ?, updated_at = ? WHERE id = ?`, now, now, id); err != nil {
				return false, err
			}
		}
		// Only what the dispatcher has not taken: a notice it is admitting
		// (sent) is already on its way and is left to land.
		rows, err := tx.QueryContext(ctx, `SELECT m.id, m.notice_id FROM owner_messages m JOIN task_notifications n ON n.id = m.notice_id
			WHERE m.thread_id = ? AND n.state IN ('pending','held')`, id)
		if err != nil {
			return false, err
		}
		type caught struct {
			msg    int64
			notice string
		}
		var list []caught
		for rows.Next() {
			var c caught
			if err := rows.Scan(&c.msg, &c.notice); err != nil {
				_ = rows.Close()
				return false, err
			}
			list = append(list, c)
		}
		if err := rows.Close(); err != nil {
			return false, err
		}
		for _, c := range list {
			if _, err := tx.ExecContext(ctx, `UPDATE task_notifications SET state = 'failed', reason = ?, updated_at = ?
				WHERE id = ? AND state IN ('pending','held')`, ReasonThreadStopped, now, c.notice); err != nil {
				return false, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE owner_messages SET held = 1, turn = 0, notice_id = '' WHERE id = ?`, c.msg); err != nil {
				return false, err
			}
		}
		out, err = getOwnerThread(ctx, tx, id)
		return true, err
	})
	return out, err
}

// ContinueOwnerThread is the user's Let them continue: a fresh burst, and
// the held messages are delivered in the order they were written, each
// taking a turn of it. sessionOf resolves an owner's conversation now ("" if
// it has none; its messages stay held).
func (r *Repo) ContinueOwnerThread(ctx context.Context, id int64, sessionOf func(ownerID string) string) (OwnerThread, error) {
	var out OwnerThread
	err := r.write(ctx, func(tx *sql.Tx) (bool, error) {
		t, err := getOwnerThread(ctx, tx, id)
		if err != nil {
			return false, err
		}
		now := r.now().UnixMilli()
		t.State, t.Burst, t.StateAt = ThreadOpen, 0, now
		msgs, err := threadMessages(ctx, tx, id)
		if err != nil {
			return false, err
		}
		for i := range msgs {
			m := &msgs[i]
			if !m.Held || t.State != ThreadOpen {
				continue
			}
			to := sessionOf(m.ToOwnerID)
			if to == "" {
				continue
			}
			if err := r.deliverOwnerMessage(ctx, tx, &t, m, to, now); err != nil {
				return false, err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE owner_threads SET state = ?, burst = ?, state_at = ?, updated_at = ? WHERE id = ?`,
			t.State, t.Burst, t.StateAt, now, id); err != nil {
			return false, err
		}
		out, err = getOwnerThread(ctx, tx, id)
		return true, err
	})
	return out, err
}

// ResetOwnerBursts starts a fresh burst on the open threads of an owner the
// user just spoke to: the user is in the loop again. Paused and stopped
// threads wait for Let them continue.
func (r *Repo) ResetOwnerBursts(ctx context.Context, ownerID string) error {
	if ownerID == "" {
		return nil
	}
	return r.write(ctx, func(tx *sql.Tx) (bool, error) {
		res, err := tx.ExecContext(ctx, `UPDATE owner_threads SET burst = 0 WHERE state = 'open' AND burst > 0 AND (owner_a = ? OR owner_b = ?)`,
			ownerID, ownerID)
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		return n > 0, nil
	})
}

// HoldIfThreadStopped holds again the message a notice carries when the user
// has stopped its thread: the notice fails, the message waits for Let them
// continue. It catches what Stop could not (a notice in flight that came back
// to pending). A paused thread still delivers what it already queued: its
// last turn is meant to arrive.
func (r *Repo) HoldIfThreadStopped(ctx context.Context, noticeID string) (bool, error) {
	held := false
	err := r.write(ctx, func(tx *sql.Tx) (bool, error) {
		var msgID int64
		var state string
		err := tx.QueryRowContext(ctx, `SELECT m.id, t.state FROM owner_messages m JOIN owner_threads t ON t.id = m.thread_id
			WHERE m.notice_id = ?`, noticeID).Scan(&msgID, &state)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && state != ThreadStopped) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		now := r.now().UnixMilli()
		res, err := tx.ExecContext(ctx, `UPDATE task_notifications SET state = 'failed', reason = ?, updated_at = ?
			WHERE id = ? AND state IN ('pending','held')`, ReasonThreadStopped, now, noticeID)
		if err != nil {
			return false, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return false, nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE owner_messages SET held = 1, turn = 0, notice_id = '' WHERE id = ?`, msgID); err != nil {
			return false, err
		}
		held = true
		return true, nil
	})
	return held, err
}
