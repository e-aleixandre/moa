package tasks

import (
	"database/sql"
	"fmt"
	"testing"
)

// A decision calls once at most, through all its versions: a call still
// scheduled keeps its time, and one that rang or was refused is never made
// again, whatever each version asks for.
func TestReplaceQuestionInheritsTheCall(t *testing.T) {
	const first, asked = 1000, 5000
	due := func(call string, at int64) Question {
		q := newQuestion("s1", call)
		q.CallDueAt = at
		return q
	}
	for state, want := range map[CallState]struct {
		state CallState
		due   int64
	}{
		CallNone:        {CallPending, asked}, // its first call
		CallPending:     {CallPending, first},
		CallCalling:     {CallCancelled, 0}, // the one ringing is hung up
		CallDone:        {CallDone, 0},
		CallMissed:      {CallMissed, 0},
		CallInterrupted: {CallInterrupted, 0},
		CallCancelled:   {CallCancelled, 0},
	} {
		t.Run("after "+string(state), func(t *testing.T) {
			r := newRepo(t)
			at := int64(first)
			if state == CallNone {
				at = 0
			}
			q, _, err := r.InsertQuestion(bg, due("tc1", at))
			if err != nil {
				t.Fatal(err)
			}
			if err := r.write(bg, func(tx *sql.Tx) (bool, error) {
				_, err := tx.Exec(`UPDATE questions SET call_state = ? WHERE id = ?`, string(state), q.ID)
				return true, err
			}); err != nil {
				t.Fatal(err)
			}
			for i, at := range []int64{0, asked} { // the second version asks for no call, the third does
				next, _, err := r.PostQuestion(bg, due(fmt.Sprint("next", i), at), PostOptions{Replaces: q.ID})
				if err != nil {
					t.Fatal(err)
				}
				if q, err = r.GetQuestion(bg, next.ID); err != nil || q.CallState != next.CallState || q.CallDueAt != next.CallDueAt {
					t.Fatalf("stored %q due %d, returned %q due %d, %v", q.CallState, q.CallDueAt, next.CallState, next.CallDueAt, err)
				}
				if state != CallNone && (q.CallState != want.state || q.CallDueAt != want.due) {
					t.Fatalf("version %d has call %q due %d, want %q due %d", i+2, q.CallState, q.CallDueAt, want.state, want.due)
				}
			}
			if q.CallState != want.state || q.CallDueAt != want.due {
				t.Fatalf("the last version has call %q due %d, want %q due %d", q.CallState, q.CallDueAt, want.state, want.due)
			}
		})
	}
}
