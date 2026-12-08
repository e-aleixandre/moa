package agent

import (
	"fmt"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// A run's limits (active time, turns, spend) used to reach the model only when
// they stopped it. These reminders let it pace itself instead: once per
// threshold, as an internal message appended to the conversation. Appending is
// what keeps the cached prefix intact; the system prompt is never touched.
const (
	timeNoticeEarly = 0.75
	timeNoticeLate  = 0.90
	countNoticeAt   = 0.80
	// Below this many turns an 80% reminder would land on the first turns and
	// say nothing a short run can act on.
	minTurnsForNotice = 5
)

// runClock is a run's active-time limit: what it was granted and how much of
// it is used.
type runClock interface {
	Total() time.Duration
	Elapsed() time.Duration
}

// wallClock is the limit of a run whose deadline is plain wall-clock time.
type wallClock struct {
	started time.Time
	total   time.Duration
}

func (c wallClock) Total() time.Duration { return c.total }

func (c wallClock) Elapsed() time.Duration { return min(time.Since(c.started), c.total) }

// budgetReading is a run's position against its limits at a turn boundary.
// Zero totals mean no limit.
type budgetReading struct {
	elapsed, total time.Duration
	turn, maxTurns int
	spent, limit   float64
}

// budgetSignals records which reminders a run has already been given.
type budgetSignals struct {
	timeEarly, timeLate, turns, spend bool
}

// next returns the reminder due at r, or "" when none is, and marks what it
// reports as given. A reading past both time thresholds gives the late one
// only: the early one would arrive already out of date.
func (s *budgetSignals) next(r budgetReading) string {
	var lines []string
	late := false
	if r.total > 0 {
		used := float64(r.elapsed) / float64(r.total)
		left := max(r.total-r.elapsed, 0)
		switch {
		case used >= timeNoticeLate && !s.timeLate:
			s.timeEarly, s.timeLate, late = true, true, true
			lines = append(lines, fmt.Sprintf("Active time: %s of %s used, %s left.", humanDuration(r.elapsed), humanDuration(r.total), humanDuration(left)))
		case used >= timeNoticeEarly && !s.timeEarly:
			s.timeEarly = true
			lines = append(lines, fmt.Sprintf("Active time: %s of %s used, %s left.", humanDuration(r.elapsed), humanDuration(r.total), humanDuration(left)))
		}
	}
	if r.maxTurns >= minTurnsForNotice && !s.turns && float64(r.turn) >= countNoticeAt*float64(r.maxTurns) {
		s.turns = true
		lines = append(lines, fmt.Sprintf("Turns: this is turn %d of %d.", r.turn, r.maxTurns))
	}
	if r.limit > 0 && !s.spend && r.spent >= countNoticeAt*r.limit {
		s.spend = true
		lines = append(lines, fmt.Sprintf("Spend: $%.2f of the $%.2f budget used.", r.spent, r.limit))
	}
	if len(lines) == 0 {
		return ""
	}
	advice := "Plan to finish within what is left. If the rest does not fit, finish a coherent step and leave it resumable."
	if late {
		advice = "Wrap up now: finish the current step, then report what is done, what is verified and what remains, so the work can be resumed."
	}
	return "<system-reminder>\n" + strings.Join(lines, "\n") + "\n" + advice + " The run stops when a limit is reached.\n</system-reminder>"
}

// RunBudgetNotice states the limits of this agent's runs before one starts, so
// the model can plan from turn zero (subagents place it ahead of the task). It
// is a message, not system prompt text, because children share their system
// prompt for caching. ok is false when there is no limit to state.
func (a *Agent) RunBudgetNotice() (msg core.AgentMessage, ok bool) {
	a.mu.Lock()
	maxTurns, maxRunDuration := a.config.MaxTurns, a.config.MaxRunDuration
	a.mu.Unlock()
	return runBudgetNotice(maxTurns, maxRunDuration)
}

func runBudgetNotice(maxTurns int, maxRunDuration time.Duration) (msg core.AgentMessage, ok bool) {
	var limits []string
	if maxRunDuration > 0 {
		limits = append(limits, humanDuration(maxRunDuration)+" of active time")
	}
	if maxTurns > 0 {
		limits = append(limits, fmt.Sprintf("%d turns", maxTurns))
	}
	if len(limits) == 0 {
		return core.AgentMessage{}, false
	}
	return budgetNotice("<system-reminder>\nRun budget for the task that follows: " + strings.Join(limits, " and ") + ". Plan the work to fit; you will be reminded as it runs low.\n</system-reminder>"), true
}

// budgetNotice wraps a reminder as moa's own message, marked like the other
// internal reminders so the UI and recall tell it apart from the user.
func budgetNotice(text string) core.AgentMessage {
	msg := core.WrapMessage(core.NewUserMessage(text))
	msg.Custom = map[string]any{"source": "budget_notice", "internal": true}
	return msg
}

// appendBudgetNotice adds the reminder due before this turn's request, if any.
func (cfg *loopConfig) appendBudgetNotice(turn int) {
	if cfg.signals == nil {
		return
	}
	r := budgetReading{turn: turn, maxTurns: cfg.maxTurns}
	if cfg.clock != nil {
		r.total, r.elapsed = cfg.clock.Total(), cfg.clock.Elapsed()
	}
	if cfg.budget != nil {
		r.spent, r.limit = cfg.budget.status()
	}
	text := cfg.signals.next(r)
	if text == "" {
		return
	}
	notice := budgetNotice(text)
	notice.EnsureMsgID()
	cfg.appendState(notice)
	emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventUserMessage, Message: notice, MsgID: notice.MsgID})
}

// humanDuration renders a duration to the second, without the trailing zero
// units Go prints ("10m", not "10m0s").
func humanDuration(d time.Duration) string {
	d = d.Round(time.Second)
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}
