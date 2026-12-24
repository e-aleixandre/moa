package serve

import (
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
)

// runOutcome is what a run ended up as, seen from outside the session. It is
// the shared vocabulary of every consumer that reacts to a session finishing
// or getting stuck: the automation callback (a POST to the caller) and the
// project owner's reports both describe exactly these three outcomes.
type runOutcome struct {
	Status    string // done | failed | needs_input
	RunGen    uint64
	FinalText string
	Err       string
	Pending   *CallbackPending
	// BackgroundCount is how much autonomous work was still running when the
	// outcome was decided. Only the owner-report policy sets it: it is the one
	// consumer that reports a finished turn without waiting for the session to
	// go quiet. Zero everywhere else, which is what it has always meant.
	BackgroundCount int
	// Owner reports only. InterruptedByRestart: the run was cut by moa
	// stopping; UserStopped: by a user's Stop. FollowUpOf: the At of the
	// report this one concludes. ReportedAt: when the observer decided the
	// report, which a follow-up names.
	InterruptedByRestart bool
	UserStopped          bool
	FollowUpOf           string
	ReportedAt           time.Time
	// EndedAt is when the outcome's text was final: the run's end, or the
	// moment a question was posted. A question answered after it is news to
	// the report (report_answers.go). Owner reports only.
	EndedAt time.Time
}

// subscribeRunOutcomes installs the observer that turns bus traffic into
// runOutcome values for one sink. It was extracted from the automation
// callback, which is now one of its sinks, so both consumers share the same
// (carefully tuned) trigger policy:
//
//   - RunEnded with Err == nil → "done", but only once the session is fully
//     quiescent (no background subagent/bash work that could still push another
//     run), so we don't report completion in the middle of an autonomous chain.
//   - RunEnded with Err != nil → "failed", immediately: the run is over.
//   - PermissionRequested / AskUserRequested → "needs_input", carrying the
//     pending interaction, at most once per run (a run can ask many times; the
//     consumer only needs to learn that somebody has to answer). A later
//     RunEnded still delivers done/failed.
//   - An asynchronous question is the exception on both sides: it is reported
//     once per question, whatever the run, and while it stays open the end of
//     a run is not "done" (the turn is waiting for the answer, which the
//     continuation will consume), though a failure is still reported.
//
// All four triggers are handled by ONE SubscribeAll subscriber: it sees events
// in publication order on a single goroutine, which is what makes the
// once-per-run guard exact. Separate typed subscriptions would each run on
// their own goroutine, so a late RunStarted could clear the guard after a
// needs_input was already emitted (double fire), or a stale blocking event
// from the previous run could fire against the new run's reset guard.
//
// The sink always runs on its own goroutine: it must never block the bus, the
// run, or shutdown. Each sink gets its own subscription (and therefore its own
// guard), so one consumer can never suppress another's outcome.
func subscribeRunOutcomes(sess *ManagedSession, sink func(runOutcome)) {
	// lastRunGen records the most recent run we saw end, so a "done" waiter that
	// was still waiting for quiescence when a newer run started drops out: the
	// newer run reports its own outcome.
	var lastRunGen atomic.Uint64
	// needsInputSent is cleared at the start of every run, so a run that asks
	// five times still produces one needs_input outcome. Only ever touched from
	// the single subscriber goroutine below, in publication order.
	var needsInputSent bool

	// Every sink goroutine is admitted and registered in one critical section
	// (admitOutcomeWorker), so shutdown can close admission and then wait
	// without racing an Add happening on this subscriber goroutine. A denied
	// worker simply does not run: the automation callback's contract is
	// best-effort and its caller retries, which is exactly why owner reports
	// do NOT share this gate and use their own barrier instead.
	go1 := func(fn func()) {
		if !sess.admitOutcomeWorker() {
			return
		}
		go func() {
			defer sess.outcomeWorkerDone()
			fn()
		}()
	}

	needsInput := func(runGen uint64, pending *CallbackPending) {
		if needsInputSent {
			return
		}
		needsInputSent = true
		slog.Info("run outcome emitted", "codebase", sess.CWD, "session", sess.ID, "owner", "", "status", callbackStatusNeedsInput, "run_gen", runGen, "batch", "", "n", 1)
		go1(func() { sink(runOutcome{Status: callbackStatusNeedsInput, RunGen: runGen, Pending: pending}) })
	}

	sess.pushUnsubs = append(sess.pushUnsubs, sess.runtime.Bus.SubscribeAll(func(event any) {
		switch e := event.(type) {
		case bus.RunStarted:
			needsInputSent = false
		case bus.PermissionRequested:
			needsInput(e.RunGen, permissionPending(e))
		case bus.AskUserRequested:
			if e.WithOwner != "" || e.Update && !e.JustPassed {
				return // nothing is asked of the user, or it was already told
			}
			if e.Async {
				// Posted once, so this is once per question. It does not
				// touch the run's guard: a permission asked later in the same
				// run is a different need.
				slog.Info("run outcome emitted", "codebase", sess.CWD, "session", sess.ID, "owner", "", "status", callbackStatusNeedsInput, "run_gen", e.RunGen, "batch", "", "n", 1)
				pending := askPending(e)
				go1(func() { sink(runOutcome{Status: callbackStatusNeedsInput, RunGen: e.RunGen, Pending: pending}) })
				return
			}
			needsInput(e.RunGen, askPending(e))
		case bus.RunEnded:
			lastRunGen.Store(e.RunGen)
			if e.Err != nil {
				slog.Info("run outcome emitted", "codebase", sess.CWD, "session", sess.ID, "owner", "", "status", callbackStatusFailed, "run_gen", e.RunGen, "batch", "", "n", 1)
				go1(func() {
					sink(runOutcome{
						Status:    callbackStatusFailed,
						RunGen:    e.RunGen,
						FinalText: e.FinalText,
						Err:       e.Err.Error(),
					})
				})
				return
			}
			go1(func() {
				// WaitQuiescent drains the bus, so it must not run on a
				// subscriber goroutine (it would wait on itself).
				if !sess.runtime.WaitQuiescent(sess.infra.sessionCtx) {
					slog.Info("run outcome discarded", "codebase", sess.CWD, "session", sess.ID, "owner", "", "status", callbackStatusDone, "run_gen", e.RunGen, "batch", "", "n", 0, "reason", "session going away")
					return // session is going away; nothing useful to report
				}
				if lastRunGen.Load() != e.RunGen {
					slog.Info("run outcome discarded", "codebase", sess.CWD, "session", sess.ID, "owner", "", "status", callbackStatusDone, "run_gen", e.RunGen, "batch", "", "n", 0, "reason", "superseded")
					return // superseded by a newer run, which reports for itself
				}
				// Checked after the wait so a question closed meanwhile (withdrawn,
				// dismissed) does not leave the caller without its done.
				if sess.runtime.Context().Approvals.HasOpenAsync() {
					slog.Info("run outcome discarded", "codebase", sess.CWD, "session", sess.ID, "owner", "", "status", callbackStatusDone, "run_gen", e.RunGen, "batch", "", "n", 0, "reason", "question open")
					return // the answer's continuation reports for itself
				}
				// An answer accepted but not read yet is still owed a run, and this
				// one ended without it.
				if owed := sess.runtime.Context().AnswerWorkOwed; owed != nil && owed() {
					slog.Info("run outcome discarded", "codebase", sess.CWD, "session", sess.ID, "owner", "", "status", callbackStatusDone, "run_gen", e.RunGen, "batch", "", "n", 0, "reason", "answer unread")
					return // the run that reads it reports for itself
				}
				slog.Info("run outcome emitted", "codebase", sess.CWD, "session", sess.ID, "owner", "", "status", callbackStatusDone, "run_gen", e.RunGen, "batch", "", "n", 1)
				sink(runOutcome{Status: callbackStatusDone, RunGen: e.RunGen, FinalText: e.FinalText})
			})
		}
	}))
}
