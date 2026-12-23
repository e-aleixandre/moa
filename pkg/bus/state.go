package bus

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/e-aleixandre/moa/pkg/core"
)

// ErrInvalidTransition is returned (wrapped) by StateMachine.Transition when the
// requested transition is not allowed from the current state. Callers use
// errors.Is to detect "the session was busy" precisely, instead of matching the
// error text.
var ErrInvalidTransition = errors.New("invalid state transition")

// SessionState represents the state of a session.
type SessionState string

const (
	StateIdle       SessionState = "idle"
	StateRunning    SessionState = "running"
	StatePermission SessionState = "permission"
	StateError      SessionState = "error"
)

// validTransitions defines which state transitions are legal.
var validTransitions = map[SessionState]map[SessionState]bool{
	StateIdle:       {StateRunning: true},
	StateRunning:    {StateIdle: true, StateError: true, StatePermission: true},
	StatePermission: {StateRunning: true, StateIdle: true, StateError: true},
	StateError:      {StateRunning: true, StateIdle: true},
}

// StateMachine manages session state with validated transitions.
// Thread-safe. Publishes StateChanged events on every transition.
type StateMachine struct {
	mu      sync.Mutex
	current SessionState
	// mirror is current, written under mu, for readers that must not take
	// mu (see SessionContext.rootIdleForCompaction).
	mirror    atomic.Value
	lastError string // most recent error message; cleared on non-error transition
	// lastErrorDetail is the structured form of lastError when it is a
	// credential failure; cleared with it.
	lastErrorDetail *core.ProviderErrorDetail
	bus             EventBus
	sid             string
}

// NewStateMachine creates a new state machine starting in StateIdle.
func NewStateMachine(bus EventBus, sessionID string) *StateMachine {
	return &StateMachine{current: StateIdle, bus: bus, sid: sessionID}
}

// Current returns the current state.
func (sm *StateMachine) Current() SessionState {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	return sm.current
}

// Transition moves to a new state. Returns error if the transition is invalid.
// Publishes StateChanged on success. Clears lastError.
func (sm *StateMachine) Transition(to SessionState) error {
	return sm.TransitionWithError(to, "")
}

// TransitionWithError moves to a new state with an optional error message.
// Returns error if the transition is invalid. Publishes StateChanged on success.
func (sm *StateMachine) TransitionWithError(to SessionState, errMsg string) error {
	return sm.TransitionWithErrorDetail(to, errMsg, nil)
}

// TransitionWithErrorDetail is TransitionWithError with the structured detail
// of a credential failure, which clients use to offer the right action.
func (sm *StateMachine) TransitionWithErrorDetail(to SessionState, errMsg string, detail *core.ProviderErrorDetail) error {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	return sm.transitionLocked(to, errMsg, detail)
}

// LeavePermission returns a session from StatePermission to StateRunning, unless
// blocked reports that something still waits for the user. Both are decided under
// the state lock: a run that settles meanwhile is never set running again, and a
// request registered meanwhile either is seen here or moves the state back
// itself. blocked must not call the state machine.
func (sm *StateMachine) LeavePermission(blocked func() bool) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if sm.current == StatePermission && !blocked() {
		_ = sm.transitionLocked(StateRunning, "", nil)
	}
}

func (sm *StateMachine) transitionLocked(to SessionState, errMsg string, detail *core.ProviderErrorDetail) error {
	if allowed := validTransitions[sm.current]; !allowed[to] {
		return fmt.Errorf("%w: %s → %s", ErrInvalidTransition, sm.current, to)
	}
	sm.current = to
	sm.mirror.Store(to)
	sm.lastError = errMsg
	sm.lastErrorDetail = detail
	sm.bus.Publish(StateChanged{
		SessionID:   sm.sid,
		State:       string(to),
		Error:       errMsg,
		ErrorDetail: detail,
	})
	return nil
}

// LastError returns the most recent error message. Empty if last transition
// was non-error or after a clear transition.
func (sm *StateMachine) LastError() string {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	return sm.lastError
}

// LastErrorDetail returns the structured detail of the most recent error, or
// nil when it was not a credential failure or was cleared.
func (sm *StateMachine) LastErrorDetail() *core.ProviderErrorDetail {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	return sm.lastErrorDetail
}

// MustTransition panics on invalid transitions. Use in code paths where
// the transition is guaranteed valid by construction.
func (sm *StateMachine) MustTransition(to SessionState) {
	if err := sm.Transition(to); err != nil {
		panic(err)
	}
}

// ForceState sets state without validation or events. For session restore only.
func (sm *StateMachine) ForceState(s SessionState) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	sm.current = s
	sm.mirror.Store(s)
}

// CurrentAtomic is Current without the state lock: the state as of the last
// completed transition.
func (sm *StateMachine) CurrentAtomic() SessionState {
	if s, ok := sm.mirror.Load().(SessionState); ok {
		return s
	}
	return StateIdle
}

// DoIfIdle runs fn while holding the state lock, but only if the current state
// is one from which a run may start (idle or error — not running, not
// permission). It returns whether fn ran. Holding the lock across fn makes the
// check and fn atomic with respect to state transitions: a run cannot start
// while fn executes, so a caller that mutates the live tool set under it cannot
// race a run beginning. The startable set matches WaitQuiescent's notion of
// quiescence (which also treats StateError as settled), so a deferred caller
// that waits for quiescence and then calls this does not busy-spin. fn must not
// call back into the state machine (it would deadlock) and should be short.
func (sm *StateMachine) DoIfIdle(fn func()) bool {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if sm.current == StateRunning || sm.current == StatePermission {
		return false
	}
	fn()
	return true
}
