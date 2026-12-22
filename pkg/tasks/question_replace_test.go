package tasks

import (
	"database/sql"
	"fmt"
	"testing"
)

// A new version never calls a user who said not to, missed the call, or had it
// cut, however many versions follow and even if one asked for no call. A call
// still pending is this version's own.
func TestReplaceQuestionInheritsNoCall(t *testing.T) {
	due := func(call string, at int64) Question {
		q := newQuestion("s1", call)
		q.CallDueAt = at
		return q
	}
	for state, want := range map[CallState]CallState{CallCancelled: CallCancelled, CallMissed: CallMissed, CallInterrupted: CallInterrupted, CallPending: CallPending} {
		r := newRepo(t)
		q, _, err := r.InsertQuestion(bg, due("tc1", 1000))
		if err != nil {
			t.Fatal(err)
		}
		if err := r.write(bg, func(tx *sql.Tx) (bool, error) {
			_, err := tx.Exec(`UPDATE questions SET call_state = ? WHERE id = ?`, string(state), q.ID)
			return true, err
		}); err != nil {
			t.Fatal(err)
		}
		for i, at := range []int64{0, 5000} { // the second version asks for no call, the third does
			next, _, err := r.ReplaceQuestion(bg, q.ID, due(fmt.Sprint("next", i), at))
			if err != nil {
				t.Fatal(err)
			}
			if q, err = r.GetQuestion(bg, next.ID); err != nil || q.CallState != next.CallState {
				t.Fatalf("%s: stored %q, returned %q, %v", state, q.CallState, next.CallState, err)
			}
		}
		if q.CallState != want || (want == CallPending) != (q.CallDueAt == 5000) {
			t.Fatalf("after %s the third version has call %q due %d", state, q.CallState, q.CallDueAt)
		}
	}
}
