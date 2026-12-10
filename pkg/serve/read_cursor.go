package serve

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

// The read cursor is how far the user has actually read a conversation: the
// id of the last transcript message that was on their screen. It lives in a
// sidecar next to the transcript so it survives restarts and reaches every
// device, and it only ever moves forward along the current branch, so a late
// request from an old tab cannot pull it back.
//
// It is separate from the process-local attention cursor (Unseen/UnseenSeq):
// that one says a session wants a look, this one says where reading resumes.

// ErrReadCursorNotOnBranch rejects a cursor naming a message the session's
// current branch does not contain.
var ErrReadCursorNotOnBranch = errors.New("message is not on this conversation's branch")

// readCursorDir is where session id keeps its sidecars.
func (m *Manager) readCursorDir(id string) (string, error) {
	if sess, ok := m.Get(id); ok && sess.persister != nil {
		if dir := sess.persister.storeDir(); dir != "" {
			return dir, nil
		}
	}
	store, err := session.FindSessionStoreReadOnly(m.sessionBaseDir, id)
	if err != nil {
		return "", err
	}
	return store.Dir(), nil
}

// messageIndex is the position of msgID on the branch, or -1.
func messageIndex(messages []core.AgentMessage, msgID string) int {
	if msgID == "" {
		return -1
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].MsgID == msgID {
			return i
		}
	}
	return -1
}

// tailIndex is the position of the last message with an id, or -1.
func tailIndex(messages []core.AgentMessage) int {
	i := len(messages) - 1
	for i >= 0 && messages[i].MsgID == "" {
		i--
	}
	return i
}

func pickTail(messages []core.AgentMessage) (int, bool) { return tailIndex(messages), true }

func tailMessageID(messages []core.AgentMessage) string {
	if i := tailIndex(messages); i >= 0 {
		return messages[i].MsgID
	}
	return ""
}

// ReadCursor returns the effective cursor of session id. A session that
// predates cursors reads as read through its current tail: everything it held
// when this feature arrived was already seen, or at least is not news.
func (m *Manager) ReadCursor(id string) (string, error) {
	dir, err := m.readCursorDir(id)
	if err != nil {
		return "", err
	}
	msgID, ok, err := session.LoadReadCursor(dir, id)
	if err != nil {
		return "", err
	}
	if ok {
		return msgID, nil
	}
	messages, err := m.historyMessages(id)
	if err != nil {
		return "", err
	}
	return tailMessageID(messages), nil
}

// AdvanceReadCursor moves session id's cursor to msgID when msgID is later on
// the branch than the stored cursor, and returns the cursor in effect
// afterwards. A cursor that is not on the branch any more (the user rewound
// past it) never blocks an advance.
func (m *Manager) AdvanceReadCursor(id, msgID string) (string, error) {
	return m.moveReadCursor(id, false, func(messages []core.AgentMessage) (int, bool) {
		i := messageIndex(messages, msgID)
		return i, i >= 0
	})
}

// readThroughTail marks everything session id holds as read: the user just
// spoke, and nobody replies to what they have not read.
func (m *Manager) readThroughTail(id string) {
	if _, err := m.moveReadCursor(id, false, pickTail); err != nil {
		slog.Warn("read cursor: advance to tail failed", "session", id, "error", err)
	}
}

// resetReadCursor puts session id's cursor on its current tail whatever it was,
// for a branch change: the old cursor described another conversation.
func (m *Manager) resetReadCursor(id string) {
	if _, err := m.moveReadCursor(id, true, pickTail); err != nil {
		slog.Warn("read cursor: reset failed", "session", id, "error", err)
	}
}

// moveReadCursor writes the message pick selects as the cursor unless the
// stored one is already at or past it (force skips that check). The branch is
// read under the lock: a snapshot older than the cursor another request just
// wrote would not contain it, and would let an earlier message replace it.
func (m *Manager) moveReadCursor(id string, force bool, pick func([]core.AgentMessage) (int, bool)) (string, error) {
	next, moved, err := m.writeReadCursor(id, force, pick)
	if err != nil || !moved {
		return next, err
	}
	// Outside the lock: a subscriber that is slow to take the event must not
	// hold up every other session's cursor.
	if sess, live := m.Get(id); live {
		sess.runtime.Bus.Publish(bus.ReadCursorMoved{SessionID: id, MsgID: next})
	}
	return next, nil
}

// writeReadCursor is moveReadCursor's compare-and-write; moved reports whether
// it wrote.
func (m *Manager) writeReadCursor(id string, force bool, pick func([]core.AgentMessage) (int, bool)) (string, bool, error) {
	m.readCursorMu.Lock()
	defer m.readCursorMu.Unlock()
	dir, err := m.readCursorDir(id)
	if err != nil {
		return "", false, err
	}
	messages, err := m.historyMessages(id)
	if err != nil {
		return "", false, err
	}
	target, found := pick(messages)
	if !found {
		return "", false, ErrReadCursorNotOnBranch
	}
	current, ok, err := session.LoadReadCursor(dir, id)
	if err != nil {
		return "", false, err
	}
	if !force {
		if ok && messageIndex(messages, current) >= target {
			return current, false, nil
		}
		if !ok {
			// An absent cursor reads as the tail (see ReadCursor), so the
			// first one written is the tail too, never an earlier message.
			target = tailIndex(messages)
		}
	}
	next := ""
	if target >= 0 {
		next = messages[target].MsgID
	}
	if err := session.SaveReadCursor(dir, id, next); err != nil {
		return "", false, err
	}
	return next, true, nil
}

// seedReadCursor gives a session that has never had a cursor one at its tail,
// before it can produce anything: every message it writes from now on is news
// until the user reads it. Called while the runtime is not yet published.
func (m *Manager) seedReadCursor(sess *ManagedSession) {
	dir := ""
	if sess.persister != nil {
		dir = sess.persister.storeDir()
	}
	if dir == "" {
		return
	}
	if _, ok, err := session.LoadReadCursor(dir, sess.ID); err != nil || ok {
		return
	}
	messages, err := bus.QueryTyped[bus.GetDisplayMessages, []core.AgentMessage](sess.runtime.Bus, bus.GetDisplayMessages{})
	if err != nil {
		return
	}
	if err := session.SaveReadCursor(dir, sess.ID, tailMessageID(messages)); err != nil {
		slog.Warn("read cursor: seed failed", "session", sess.ID, "error", err)
	}
}

// handleReadCursor advances the read cursor: POST {"msg_id": "..."}.
func handleReadCursor(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limitBody(w, r, maxJSONBodySize)
		var body struct {
			MsgID string `json:"msg_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.MsgID == "" {
			http.Error(w, "msg_id required", http.StatusBadRequest)
			return
		}
		cursor, err := mgr.AdvanceReadCursor(r.PathValue("id"), body.MsgID)
		switch {
		case errors.Is(err, ErrNotFound) || errors.Is(err, session.ErrNotFound):
			http.Error(w, "not found", http.StatusNotFound)
		case errors.Is(err, ErrReadCursorNotOnBranch):
			http.Error(w, err.Error(), http.StatusConflict)
		case err != nil:
			http.Error(w, "read cursor unavailable", http.StatusInternalServerError)
		default:
			writeJSON(w, http.StatusOK, map[string]string{"read_through_msg_id": cursor})
		}
	}
}
