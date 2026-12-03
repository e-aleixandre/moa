package serve

import (
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// ttftTracker times one human send from the server's point of view and logs a
// single line when the first streamed content reaches a client. It never
// records message content.
//
// Stages (all measured on the server clock):
//
//	queue_ms       send accepted -> the agent starts its first turn (moa-side:
//	               bus handling, prompt admission)
//	provider_ms    turn start -> first content event from the provider. It
//	               includes request assembly in moa, so it is an upper bound
//	               of the provider's own latency.
//	ws_write_ms    that event published -> first successful WebSocket write
//	               (bus fan-out, reactor queue, write); only the first client
//	               to write counts. -1 when no client was connected.
//
// provider_ms is -1 when the run ended without any content.
type ttftTracker struct {
	sessionID string
	// viewers counts the session's connected WebSocket clients.
	viewers *atomic.Int32

	// phase gates the hot paths with one atomic load: 0 idle, 1 armed (waiting
	// for content), 2 content seen (waiting for the first client write).
	phase atomic.Int32

	mu        sync.Mutex
	model     string
	sent      time.Time
	turnStart time.Time
	content   time.Time
	turnSeen  bool
}

// arm starts timing a human send. A previous unfinished measurement is
// dropped: only the latest send of an idle session is of interest.
func (t *ttftTracker) arm(model string) {
	if t == nil {
		return
	}
	now := time.Now()
	t.mu.Lock()
	t.model, t.sent = model, now
	t.turnStart, t.content, t.turnSeen = time.Time{}, time.Time{}, false
	t.phase.Store(1)
	t.mu.Unlock()
}

// disarm cancels a measurement whose send was not accepted as a new run.
func (t *ttftTracker) disarm() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.phase.Store(0)
	t.mu.Unlock()
}

// observe is called synchronously for every agent event (bus.SessionContext.Observe).
func (t *ttftTracker) observe(e core.AgentEvent) {
	ph := t.phase.Load()
	if ph == 0 {
		return
	}
	switch e.Type {
	case core.AgentEventTurnStart:
		if ph == 1 {
			t.mu.Lock()
			if !t.turnSeen && t.phase.Load() == 1 {
				t.turnSeen, t.turnStart = true, time.Now()
			}
			t.mu.Unlock()
		}
	case core.AgentEventMessageUpdate:
		if ph != 1 || e.AssistantEvent == nil {
			return
		}
		switch e.AssistantEvent.Type {
		case core.ProviderEventTextDelta, core.ProviderEventThinkingDelta, core.ProviderEventToolCallStart:
			t.mu.Lock()
			if t.turnSeen && t.phase.Load() == 1 {
				t.content = time.Now()
				t.phase.Store(2)
			}
			t.mu.Unlock()
		}
	case core.AgentEventEnd, core.AgentEventError:
		// Close the measurement when no write can still come: the run ended
		// without content, or content was published and nobody is connected.
		// With a client connected, a fast run may end before its first delta
		// is written; the writer then logs it.
		t.mu.Lock()
		if t.turnSeen && t.phase.Load() != 0 && (t.phase.Load() == 1 || t.viewers == nil || t.viewers.Load() == 0) {
			t.logLocked(time.Time{})
		}
		t.mu.Unlock()
	}
}

// wsWritten is called by the WebSocket writer after each event it sent.
func (t *ttftTracker) wsWritten(eventType string) {
	if t == nil || t.phase.Load() != 2 {
		return
	}
	switch eventType {
	case "text_delta", "thinking_delta", "tool_call_start":
	default:
		return
	}
	now := time.Now()
	t.mu.Lock()
	if t.phase.Load() == 2 {
		t.logLocked(now)
	}
	t.mu.Unlock()
}

func (t *ttftTracker) logLocked(written time.Time) {
	ms := func(from, to time.Time) int64 {
		if from.IsZero() || to.IsZero() {
			return -1
		}
		return to.Sub(from).Milliseconds()
	}
	slog.Info("ttft",
		"session", t.sessionID, "model", t.model,
		"queue_ms", ms(t.sent, t.turnStart),
		"provider_ms", ms(t.turnStart, t.content),
		"ws_write_ms", ms(t.content, written),
		"total_ms", ms(t.sent, firstNonZero(written, t.content, t.turnStart)),
	)
	t.phase.Store(0)
}

func firstNonZero(ts ...time.Time) time.Time {
	for _, v := range ts {
		if !v.IsZero() {
			return v
		}
	}
	return time.Time{}
}
