package tasks

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/e-aleixandre/moa/pkg/askuser"
)

// A question asked by a session that a project owner started is the owner's to
// handle first. The owner answers it, or raises it: asks the user in its own
// words with a question of its own whose Raises names the original. What the
// owner does not handle by OwnerAt passes to the user as it was written. A
// question that requires a tap is never the owner's.
//
// Whatever ends one half of a pair tied by Raises settles the other in the same
// transaction (settlePair). Only what the user answered is recorded as theirs:
// an original settled through the question that raised it is relayed.
//
// A question that becomes the user's owes them a notification, written with
// the change itself (alert) and paid by whoever delivers it (AlertSent), so
// neither a restart nor an unloaded session loses it.

// OwnerHold is how long an owner has a question before it passes to the user.
const OwnerHold = 15 * time.Minute

// OwnerState is where an open question of an owner's session is.
type OwnerState string

const (
	// OwnerNone: it was always the user's.
	OwnerNone OwnerState = ""
	// OwnerHeld: the owner's, until OwnerAt.
	OwnerHeld OwnerState = "held"
	// OwnerRaised: the owner's own question is asking the user instead.
	OwnerRaised OwnerState = "raised"
	// OwnerPassed: the user's since OwnerAt, for OwnerReason.
	OwnerPassed OwnerState = "passed"
)

// Why a question passed to the user (OwnerReason).
const (
	OwnerTimeout  = "timeout"  // OwnerAt came
	OwnerNoQuota  = "quota"    // the owner waits for its provider's quota
	OwnerFailed   = "error"    // its turn ended in an error, or it cannot be opened
	OwnerDetached = "detached" // the user detached the session from it
	OwnerGone     = "gone"     // the owner or its conversation was deleted
)

// ReasonOriginalClosed closes a question whose original ended on its own.
const ReasonOriginalClosed = "original_closed"

const alertDue = "due"

// AnsweredThrough is the question whose answer was relayed to this one, "" if
// it was answered itself.
func (q Question) AnsweredThrough() string {
	if q.State == QuestionAnswered && q.Responder.Kind == askuser.ResponderRelayed {
		return q.Responder.ID
	}
	return ""
}

// WithOwner says an open question is not asked of the user: the owner has it,
// or asks with a question of its own.
func (q Question) WithOwner() bool {
	return q.OwnerState == OwnerHeld || q.OwnerState == OwnerRaised
}

// ErrRaisedToUser refuses an answer that is the user's to give: the question
// was raised to them.
var ErrRaisedToUser = errors.New("it was raised to the user, so only they can answer; withdraw the question you asked them if it no longer matters")

// ErrAlreadyRaised means the original already has a question asking the user.
type ErrAlreadyRaised struct{ ID string }

func (e *ErrAlreadyRaised) Error() string { return "already raised to the user by question " + e.ID }

// setOwner is the one write that moves open questions between the owner and
// the user. Passing one to the user owes them its notification.
func setOwner(ctx context.Context, tx *sql.Tx, state OwnerState, reason string, at, now int64, where string, args ...any) error {
	alert := ""
	if state == OwnerPassed {
		alert = alertDue
	}
	_, err := tx.ExecContext(ctx, `UPDATE questions SET owner_state = ?, owner_reason = ?, owner_at = ?, alert = ?, updated_at = ?
		WHERE state = 'open' AND `+where, append([]any{string(state), reason, at, alert, now}, args...)...)
	return err
}

// raise marks original as asked to the user by the question being posted.
// Never one that requires a tap: that one is already the user's, as written.
func (r *Repo) raise(ctx context.Context, tx *sql.Tx, original, ownerID string, now int64) error {
	qs, err := r.queryQuestions(ctx, tx, "id = ?", original)
	switch {
	case err != nil:
		return err
	case len(qs) == 0 || ownerID == "":
		return ErrQuestionNotFound
	case qs[0].State != QuestionOpen:
		return &ErrQuestionConflict{State: qs[0].State}
	case qs[0].RequiresTap:
		return askuser.ErrRequiresTap
	}
	by, err := r.queryQuestions(ctx, tx, "raises = ? AND state = 'open'", original)
	if err != nil {
		return err
	}
	if len(by) > 0 {
		return &ErrAlreadyRaised{ID: by[0].ID}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE questions SET owner_id = ? WHERE id = ?`, ownerID, original); err != nil {
		return err
	}
	return setOwner(ctx, tx, OwnerRaised, "", now, now, "id = ?", original)
}

// withdrawRaised closes the open question that raises original, which just
// ended by itself.
func withdrawRaised(ctx context.Context, tx *sql.Tx, original string, now int64) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM questions WHERE raises = ? AND state = 'open'`, original).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE questions SET state = 'withdrawn', reason = ?, closed_at = ?, updated_at = ?, `+cancelCallSet+`
		WHERE id = ?`, ReasonOriginalClosed, now, now, id); err != nil {
		return err
	}
	return cancelQuestionMessages(ctx, tx, id, now)
}

// settlePair settles the other half of closed, a question that just ended. An
// original takes down the one that raises it. The one that raises passes the
// user's answer on, or their Dismiss; ended any other way it gives the original
// back to its owner for another OwnerHold, or to the user if the session was
// detached meanwhile. render is needed only for an answered question.
func (r *Repo) settlePair(ctx context.Context, tx *sql.Tx, closed Question, render RenderAnswer, now int64) error {
	if err := withdrawRaised(ctx, tx, closed.ID, now); err != nil || closed.Raises == "" {
		return err
	}
	found, err := r.queryQuestions(ctx, tx, "id = ? AND state = 'open'", closed.Raises)
	if err != nil || len(found) == 0 {
		return err
	}
	original := found[0]
	switch {
	case closed.State == QuestionAnswered:
		_, err = r.acceptAnswer(ctx, tx, original, closed.Answers,
			askuser.Responder{Kind: askuser.ResponderRelayed, ID: closed.ID, By: closed.Responder.Kind}, &closed, render, now)
	case closed.State == QuestionDismissed:
		_, err = tx.ExecContext(ctx, `UPDATE questions SET state = 'dismissed', closed_at = ?, updated_at = ? WHERE id = ?`, now, now, original.ID)
	case original.OwnerReason == OwnerDetached:
		err = setOwner(ctx, tx, OwnerPassed, OwnerDetached, now, now, "id = ?", original.ID)
	default:
		err = setOwner(ctx, tx, OwnerHeld, "", now+OwnerHold.Milliseconds(), now, "id = ?", original.ID)
	}
	return err
}

// SettleHalfPairs settles the pairs an older binary left with one half closed:
// it knows nothing of Raises. The other half ends as it would have here, its
// answer delivered included. It reports how many it settled. Known limit: a
// raise that binary replaced twice before answering the original stays open.
func (r *Repo) SettleHalfPairs(ctx context.Context, render RenderAnswer) (int, error) {
	// The half that closed: an original whose raising question is still open,
	// or the last question that raised an original still marked as raised.
	const closedHalf = `state <> 'open' AND (
		EXISTS (SELECT 1 FROM questions r WHERE r.raises = questions.id AND r.state = 'open')
		OR raises <> '' AND EXISTS (SELECT 1 FROM questions o WHERE o.id = questions.raises AND o.state = 'open' AND o.owner_state = 'raised')
			AND NOT EXISTS (SELECT 1 FROM questions r WHERE r.raises = questions.raises AND r.rowid > questions.rowid))`
	n := 0
	for {
		half, err := r.readQuestions(ctx, closedHalf+" LIMIT 1")
		if err != nil || len(half) == 0 {
			return n, err
		}
		err = r.write(ctx, func(tx *sql.Tx) (bool, error) {
			found, err := r.queryQuestions(ctx, tx, closedHalf+" LIMIT 1")
			if err != nil || len(found) == 0 {
				return false, err
			}
			closed, now := found[0], r.now().UnixMilli()
			if next := closed.ReplacedBy(); next != "" && closed.Raises != "" {
				// The older binary did not carry Raises to the new version.
				res, err := tx.ExecContext(ctx, `UPDATE questions SET raises = ? WHERE id = ?`, closed.Raises, next)
				if err != nil {
					return false, err
				}
				if moved, err := res.RowsAffected(); err != nil || moved > 0 {
					return err == nil, err
				}
			}
			err = r.settlePair(ctx, tx, closed, render, now)
			return err == nil, err
		})
		if err != nil {
			return n, err
		}
		n++
	}
}

// PassDueQuestions passes to the user every question whose owner's time is up,
// and PassOwnerQuestions everything ownerID holds, because it cannot handle it.
// They report how many.
func (r *Repo) PassDueQuestions(ctx context.Context) (int, error) {
	return r.passHeld(ctx, OwnerTimeout, "owner_at <= ?", r.now().UnixMilli())
}

func (r *Repo) PassOwnerQuestions(ctx context.Context, ownerID, reason string) (int, error) {
	return r.passHeld(ctx, reason, "owner_id = ?", ownerID)
}

// passHeld writes nothing when there is nothing to pass: it runs on every pass.
func (r *Repo) passHeld(ctx context.Context, reason, where string, arg any) (int, error) {
	where = "owner_state = 'held' AND " + where
	held, err := r.readQuestions(ctx, "state = 'open' AND "+where, arg)
	if err != nil || len(held) == 0 {
		return 0, err
	}
	return len(held), r.write(ctx, func(tx *sql.Tx) (bool, error) {
		now := r.now().UnixMilli()
		err := setOwner(ctx, tx, OwnerPassed, reason, now, now, where, arg)
		return err == nil, err
	})
}

// DetachQuestions is the user taking the session away from its owner: what the
// owner held is the user's now. A question already raised is in front of the
// user, so it stays; if it goes, the original no longer returns to the owner.
func (r *Repo) DetachQuestions(ctx context.Context, sessionID string) error {
	return r.write(ctx, func(tx *sql.Tx) (bool, error) {
		now := r.now().UnixMilli()
		if err := setOwner(ctx, tx, OwnerPassed, OwnerDetached, now, now, "owner_state = 'held' AND session_id = ?", sessionID); err != nil {
			return false, err
		}
		_, err := tx.ExecContext(ctx, `UPDATE questions SET owner_reason = ?, updated_at = ?
			WHERE state = 'open' AND owner_state = 'raised' AND session_id = ?`, OwnerDetached, now, sessionID)
		return err == nil, err
	})
}

// DueAlerts returns the open questions of the user that no notification has
// announced, oldest first; AlertSent says one has.
func (r *Repo) DueAlerts(ctx context.Context) ([]Question, error) {
	return r.readQuestions(ctx, "state = 'open' AND alert = 'due' ORDER BY asked_at, rowid")
}

func (r *Repo) AlertSent(ctx context.Context, id string) error {
	return r.write(ctx, func(tx *sql.Tx) (bool, error) {
		_, err := tx.ExecContext(ctx, `UPDATE questions SET alert = '' WHERE id = ?`, id)
		return err == nil, err
	})
}

// HeldQuestions returns the open questions an owner has to handle, oldest
// first; every owner's with "".
func (r *Repo) HeldQuestions(ctx context.Context, ownerID string) ([]Question, error) {
	return r.readQuestions(ctx, `state = 'open' AND owner_state = 'held' AND (? = '' OR owner_id = ?) ORDER BY asked_at, rowid`, ownerID, ownerID)
}

// NextOwnerDueAt is when the next held question passes to the user, 0 if none.
func (r *Repo) NextOwnerDueAt(ctx context.Context) (int64, error) {
	rd, err := r.reader()
	if err != nil || rd == nil {
		return 0, err
	}
	var next sql.NullInt64
	err = rd.QueryRowContext(ctx, `SELECT MIN(owner_at) FROM questions WHERE state = 'open' AND owner_state = 'held'`).Scan(&next)
	return next.Int64, err
}
