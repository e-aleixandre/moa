package core

import (
	"errors"
	"fmt"
	"time"
)

// QuotaExceededError is returned by a provider when the account's usage limit
// has been reached (e.g. a ChatGPT/Codex subscription 5-hour or weekly window),
// as opposed to a transient rate limit that a retry would clear. It is NOT a
// user cancellation: callers must surface it as an actionable "limit reached,
// resets in X" message rather than a generic error or an interruption marker.
type QuotaExceededError struct {
	// Provider is the provider name (e.g. "openai", "anthropic").
	Provider string
	// Message is the human-readable message from the provider, if any.
	Message string
	// PlanType is the subscription plan reported by the provider (may be empty).
	PlanType string
	// ResetsIn is the time until the exhausted window resets (0 if unknown).
	ResetsIn time.Duration
	// ResetsAt is the wall-clock reset time (zero if unknown).
	ResetsAt time.Time
	// Window labels which limit was hit ("5h", "weekly", or "" if unknown).
	Window string
	// Wait is populated only for a proven, automatically waitable rejection.
	Wait *ProviderWait
}

func (e *QuotaExceededError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = "usage limit reached"
	}
	prefix := "quota exceeded"
	if e.Provider != "" {
		prefix = e.Provider + " quota exceeded"
	}
	if e.ResetsIn > 0 {
		return fmt.Sprintf("%s: %s (resets in %s)", prefix, msg, humanizeDuration(e.ResetsIn))
	}
	return fmt.Sprintf("%s: %s", prefix, msg)
}

// Is reports whether target is a *QuotaExceededError, enabling errors.Is checks
// against the ErrQuotaExceeded sentinel.
func (e *QuotaExceededError) Is(target error) bool {
	_, ok := target.(*QuotaExceededError)
	return ok
}

// ErrQuotaExceeded is a sentinel for errors.Is(err, core.ErrQuotaExceeded).
var ErrQuotaExceeded = &QuotaExceededError{}

// ErrAnthropicLowCredit identifies an explicit HTTP 400 API credit refusal,
// not a generic API failure or a plan quota limit.
var ErrAnthropicLowCredit = errors.New("anthropic API credit balance too low")

// AsQuotaExceeded extracts a *QuotaExceededError from an error chain, if present.
func AsQuotaExceeded(err error) (*QuotaExceededError, bool) {
	var qe *QuotaExceededError
	if errors.As(err, &qe) {
		return qe, true
	}
	return nil, false
}

// EmptyResponseError is returned by a provider when a turn completed with no
// substantive content (no text and no tool call) and the backend gave no
// signal that it intends to continue. It is a distinct, typed condition so the
// agent loop can re-sample the same request once (a transient empty turn during
// polling often self-corrects) before surfacing it as a visible error, rather
// than ending the run in silence or failing on the first occurrence.
type EmptyResponseError struct {
	// Provider is the provider name (e.g. "openai").
	Provider string
	// Usage carries the token usage the provider reported for the empty
	// response, if any. An empty completed response can still bill input
	// tokens; the loop must account for this before retrying so a stall can't
	// silently bypass the budget. nil when the provider reported no usage.
	Usage *Usage
}

func (e *EmptyResponseError) Error() string {
	prefix := "model returned an empty response (no text or tool call)"
	if e.Provider != "" {
		return e.Provider + ": " + prefix
	}
	return prefix
}

// Is enables errors.Is(err, core.ErrEmptyResponse).
func (e *EmptyResponseError) Is(target error) bool {
	_, ok := target.(*EmptyResponseError)
	return ok
}

// ErrEmptyResponse is a sentinel for errors.Is(err, core.ErrEmptyResponse).
var ErrEmptyResponse = &EmptyResponseError{}

// ErrNoAutoRetry marks a stream error the loop must not repair by sending the
// request again: the backend is an agent that only acts on what it is told
// (Antigravity), so a resend would be moa prompting it on its own.
var ErrNoAutoRetry = errors.New("not retried automatically")

type noAutoRetry struct{ error }

func (e noAutoRetry) Unwrap() []error { return []error{e.error, ErrNoAutoRetry} }

// NoAutoRetry wraps err with ErrNoAutoRetry, keeping its message.
func NoAutoRetry(err error) error { return noAutoRetry{err} }

// humanizeDuration renders a duration as a compact "2h 36m" / "45m" / "30s"
// string for user-facing quota messages.
func humanizeDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	h := int(d / time.Hour)
	m := int((d % time.Hour) / time.Minute)
	if m == 0 {
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh %dm", h, m)
}

// StreamFailureError is an error a provider reported in the middle of a
// stream, classified by the provider, which is the only layer that knows what
// its error codes mean. Transient means the same request may succeed if sent
// again (an overload, a server error, a stalled connection); the agent loop
// then repairs the stream instead of ending the turn.
type StreamFailureError struct {
	Err       error
	Transient bool
}

func (e *StreamFailureError) Error() string { return e.Err.Error() }

func (e *StreamFailureError) Unwrap() error { return e.Err }

// AsStreamFailure extracts a *StreamFailureError from an error chain, if present.
func AsStreamFailure(err error) (*StreamFailureError, bool) {
	var sf *StreamFailureError
	if errors.As(err, &sf) {
		return sf, true
	}
	return nil, false
}
