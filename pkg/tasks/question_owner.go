package tasks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/askuser"
)

// A question asked by a session that a project owner started is the owner's to
// handle first. The owner answers it, or raises it: asks the user in its own
// words with a question of its own whose Raises names the original. What the
// owner does not handle by OwnerAt passes to the user as it was written. A
// question that requires a tap is never the owner's.
//
// Two questions tied by Raises settle in one transaction, whichever ends
// first, so nobody answers the same thing twice (AnswerQuestion,
// CloseQuestion).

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
	OwnerNeedsTap = "tap"      // it turned out to need the user's own tap
)

// ReasonOriginalClosed closes a question whose original ended on its own.
const ReasonOriginalClosed = "original_closed"

// answeredThrough, followed by an ID, is the reason of a question answered
// through the one that raised it.
const answeredThrough = "through:"

// AnsweredThrough is the question whose answer closed this one, "" if it was
// answered itself.
func (q Question) AnsweredThrough() string {
	if id, ok := strings.CutPrefix(q.Reason, answeredThrough); ok && q.State == QuestionAnswered {
		return id
	}
	return ""
}

// WithOwner says an open question is not asked of the user: the owner has it,
// or asks with a question of its own.
func (q Question) WithOwner() bool {
	return q.OwnerState == OwnerHeld || q.OwnerState == OwnerRaised
}

// ErrRaisedToUser refuses an owner's answer to a question it raised: it is the
// user's to answer.
var ErrRaisedToUser = errors.New("this question was raised to the user: only they can answer it")

// ErrAlreadyRaised means the original already has a question asking the user.
type ErrAlreadyRaised struct{ ID string }

func (e *ErrAlreadyRaised) Error() string { return "already raised to the user by question " + e.ID }

// raise marks original as asked to the user by the question being posted. Only
// the owner it belongs to can, and never one that requires a tap: that one is
// already the user's, as written.
func (r *Repo) raise(ctx context.Context, tx *sql.Tx, original, ownerID string, now int64) error {
	qs, err := r.queryQuestions(ctx, tx, "id = ?", original)
	switch {
	case err != nil:
		return err
	case len(qs) == 0 || ownerID == "" || qs[0].State == QuestionOpen && !qs[0].RequiresTap && qs[0].OwnerID != ownerID:
		return ErrQuestionNotFound
	case qs[0].State != QuestionOpen:
		return &ErrQuestionConflict{State: qs[0].State}
	case qs[0].RequiresTap:
		return askuser.ErrRequiresTap
	case qs[0].OwnerReason == OwnerDetached:
		return ErrQuestionNotFound
	}
	if qs[0].OwnerState == OwnerRaised {
		by, err := r.queryQuestions(ctx, tx, "raises = ? AND state = 'open'", original)
		if err != nil {
			return err
		}
		if len(by) > 0 {
			return &ErrAlreadyRaised{ID: by[0].ID}
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE questions SET owner_state = 'raised', owner_at = ?, owner_reason = '', updated_at = ? WHERE id = ?`,
		now, now, original)
	return err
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

// releaseRaised gives the raised questions matching where back to their owner
// for another OwnerHold, or to the user when it cannot have them.
func releaseRaised(ctx context.Context, tx *sql.Tx, where string, now int64, args ...any) error {
	args = append([]any{now, now + OwnerHold.Milliseconds(), OwnerDetached, OwnerNeedsTap, now}, args...)
	_, err := tx.ExecContext(ctx, `UPDATE questions SET
		owner_state = CASE WHEN requires_tap = 1 OR owner_reason = 'detached' THEN 'passed' ELSE 'held' END,
		owner_at = CASE WHEN requires_tap = 1 OR owner_reason = 'detached' THEN ? ELSE ? END,
		owner_reason = CASE WHEN owner_reason = 'detached' THEN ? WHEN requires_tap = 1 THEN ? ELSE '' END,
		updated_at = ?
		WHERE state = 'open' AND owner_state = 'raised' AND `+where, args...)
	return err
}

// unraised matches a raised question that nothing raises any more. No write of
// this binary leaves one; an older one can.
const unraised = `NOT EXISTS (SELECT 1 FROM questions r WHERE r.raises = questions.id AND r.state = 'open')`

// RouteQuestions passes to the user every question whose owner's time is up
// and releases the raised ones that nothing raises. It returns the questions
// it changed, as they are now.
func (r *Repo) RouteQuestions(ctx context.Context) ([]Question, error) {
	now := r.now().UnixMilli()
	return r.reroute(ctx, `(owner_state = 'held' AND owner_at <= ?) OR (owner_state = 'raised' AND `+unraised+`)`, []any{now},
		func(tx *sql.Tx) error {
			if err := passHeld(ctx, tx, "owner_at <= ?", OwnerTimeout, now, now); err != nil {
				return err
			}
			return releaseRaised(ctx, tx, unraised, now)
		})
}

// PassOwnerQuestions passes to the user everything ownerID holds, because it
// cannot handle it.
func (r *Repo) PassOwnerQuestions(ctx context.Context, ownerID, reason string) ([]Question, error) {
	now := r.now().UnixMilli()
	return r.reroute(ctx, `owner_state = 'held' AND owner_id = ?`, []any{ownerID}, func(tx *sql.Tx) error {
		return passHeld(ctx, tx, "owner_id = ?", reason, now, ownerID)
	})
}

// DetachQuestions is the user taking the session away from its owner: what the
// owner held is the user's now. A question already raised is in front of the
// user, so it stays; if it goes, the original no longer returns to the owner.
func (r *Repo) DetachQuestions(ctx context.Context, sessionID string) ([]Question, error) {
	now := r.now().UnixMilli()
	return r.reroute(ctx, `owner_state IN ('held','raised') AND session_id = ?`, []any{sessionID}, func(tx *sql.Tx) error {
		if err := passHeld(ctx, tx, "session_id = ?", OwnerDetached, now, sessionID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE questions SET owner_reason = ?, updated_at = ?
			WHERE state = 'open' AND owner_state = 'raised' AND session_id = ?`, OwnerDetached, now, sessionID)
		return err
	})
}

func passHeld(ctx context.Context, tx *sql.Tx, where, reason string, now int64, args ...any) error {
	_, err := tx.ExecContext(ctx, `UPDATE questions SET owner_state = 'passed', owner_reason = ?, owner_at = ?, updated_at = ?
		WHERE state = 'open' AND owner_state = 'held' AND `+where, append([]any{reason, now, now}, args...)...)
	return err
}

// reroute runs change on the open questions matching where and returns them as
// it leaves them. With none it writes nothing, so it can run on every pass.
func (r *Repo) reroute(ctx context.Context, where string, args []any, change func(*sql.Tx) error) ([]Question, error) {
	where = "state = 'open' AND (" + where + ")"
	if found, err := r.readQuestions(ctx, where, args...); err != nil || len(found) == 0 {
		return nil, err
	}
	var out []Question
	err := r.write(ctx, func(tx *sql.Tx) (bool, error) {
		out = nil
		found, err := r.queryQuestions(ctx, tx, where+" ORDER BY asked_at, rowid", args...)
		if err != nil || len(found) == 0 {
			return false, err
		}
		if err := change(tx); err != nil {
			return false, err
		}
		for _, q := range found {
			now, err := r.queryQuestions(ctx, tx, "id = ?", q.ID)
			if err != nil {
				return false, err
			}
			out = append(out, now...)
		}
		return true, nil
	})
	if err != nil {
		return nil, fmt.Errorf("routing questions: %w", err)
	}
	return out, nil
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

// TiedQuestion is the other half of a raised question: the original of one
// that raises, or the latest that raised an original.
func (r *Repo) TiedQuestion(ctx context.Context, q Question) (Question, bool, error) {
	where, arg := "raises = ? ORDER BY asked_at DESC, rowid DESC LIMIT 1", q.ID
	if q.Raises != "" {
		where, arg = "id = ?", q.Raises
	}
	qs, err := r.readQuestions(ctx, where, arg)
	if err != nil || len(qs) == 0 {
		return Question{}, false, err
	}
	return qs[0], true, nil
}
