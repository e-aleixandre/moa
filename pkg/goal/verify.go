package goal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/agent"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/tool"
)

// DefaultVerifierSpec is the model used to judge the objective (run at low
// thinking). It must sustain a couple of dozen tool-using inspection turns
// without losing the thread: a verifier that runs out of turns produces no
// verdict at all, which is worse than a slightly pricier judge. Anthropic only,
// per decisions/solo-anthropic.md and decisions/unhobbling-y-hooks.md.
const DefaultVerifierSpec = "claude-sonnet-5-5"

// DefaultVerifyTimeout bounds a whole verifier run (wall-clock, across all its
// tool-using turns). Callers may override it (see VerifyConfig.Timeout); 0
// selects this default.
const DefaultVerifyTimeout = 5 * time.Minute

// Verifier guardrail defaults. The verifier is a read-only mini-agent: it reads
// the plan/state it's judging and checks a handful of requirements against the
// real repo, so it needs a few turns but must not run away.
const (
	// defaultVerifierMaxTurns must be generous enough for the verifier to read a
	// plan and check its requirements one by one: with 10 turns, real goals
	// systematically ran out mid-inspection and returned no verdict.
	defaultVerifierMaxTurns = 25
	// DefaultVerifierMaxBudget caps a single verifier run's spend (USD). Exported
	// so the driver can clamp it against the goal's remaining budget pool.
	//
	// Sized against the default verifier: Sonnet 5.5 bills $2/Mtok input,
	// $0.10 cache read, $2.50 cache write and $10 output (pkg/core/models.go).
	// With the prompt cached as it grows from ~20K to ~100K tokens and ~1K output
	// per turn, 25 turns cost ≈ 1.5M cached reads ($0.15) + 100K written ($0.25)
	// + 25K output ($0.25) ≈ $0.65. The exhaustion retry below runs a second
	// 50-turn round out of the SAME pool, starting a fresh cache (≈ $1.45 on the
	// same arithmetic), so the cap covers both rounds; otherwise the retry would
	// die on budget and hand the maker a verdict nobody ever reached.
	DefaultVerifierMaxBudget = 2.50
)

// verifyMaxAttempts is how many times Verify retries a run that failed WITHOUT
// producing any assistant output (a transient stream/network blip). A run that
// produced output — even a bad verdict — is not retried.
const verifyMaxAttempts = 2

// oneShotMaxAttempts retries the legacy tool-less one-shot verifier. It's a
// cheap single call, so retrying transient failures costs cents.
const oneShotMaxAttempts = 3

// verifyExhaustionRounds is how many full rounds the agentic verifier gets to
// reach a verdict. Round 2 runs with double the turns after round 1 exhausted
// its guardrails without judging anything.
const verifyExhaustionRounds = 2

// verifyRetryMinRemaining is the wall-clock slack the agentic verifier needs to
// be worth retrying after an exhausted round. Below it, a second round would
// just hit the shared deadline and burn tokens for nothing.
const verifyRetryMinRemaining = 30 * time.Second

// Verdict is the verifier's decision.
type Verdict struct {
	Satisfied bool   `json:"satisfied"`
	Feedback  string `json:"feedback"`
	// Exhausted marks a run that never actually judged the objective: it used up
	// its inspection turns / wall-clock / got stuck, even after the retry. The
	// Satisfied=false above is then a conservative placeholder, NOT a verdict —
	// callers must not feed Feedback back to the maker as if it were one. It is
	// never decoded from the model's JSON (json:"-").
	Exhausted bool `json:"-"`
}

// VerifyStats reports what a verifier run consumed, so the driver can charge it
// against the goal budget.
type VerifyStats struct {
	CostUSD float64
	Usage   *core.Usage
	Turns   int
}

// ProviderFactory builds a provider for a given model. Callers pass the same
// factory they use elsewhere (it handles auth/OAuth refresh).
type ProviderFactory func(core.Model) (core.Provider, error)

// VerifyConfig configures a verifier run.
type VerifyConfig struct {
	Factory       ProviderFactory
	VerifierSpec  string        // model spec; "" = DefaultVerifierSpec
	Objective     string        // the goal objective (verbatim /goal text)
	Evidence      string        // initial hint (diff + checks); NOT authoritative
	PriorFeedback string        // summary of earlier iterations' verdicts (memory); may be empty
	StatePath     string        // path to the goal's STATE.md (shown to the verifier)
	WorkDir       string        // read-only sandbox root for the verifier's tools
	Timeout       time.Duration // wall-clock TOTAL per run; 0 = DefaultVerifyTimeout
	MaxTurns      int           // 0 = defaultVerifierMaxTurns
	MaxBudget     float64       // 0 = DefaultVerifierMaxBudget
	OneShot       bool          // legacy tool-less one-shot mode
}

const verifierSystemPrompt = `You are a strict completion auditor in an autonomous coding loop. You did NOT write the work — your only job is to judge whether the stated OBJECTIVE has actually been met, and to report precisely what is missing if it has not.

You have READ-ONLY tools: read, grep, find, ls. USE THEM to check the real state of the repository. Follow this protocol:

1. If the OBJECTIVE references a plan or a document (or a GOAL STATE FILE is given), READ it first and derive a concrete list of the requirements / phases it demands.
2. Check each requirement against the ACTUAL state of the repo — read the files, search for the symbols or strings that would prove it's done. Judge the code, not the worker's claims.
3. The INITIAL EVIDENCE (a git diff, status, and build/test output) is only a hint to orient you. Verify anything doubtful or outside the diff yourself.

Be skeptical:
- A requirement that isn't demonstrably done is NOT satisfied — do not give the benefit of the doubt.
- If checks (build/tests) failed, or were "not run" when the objective needs them, it is NOT satisfied.
- A worker's self-report ("I did X, tests pass") is not evidence. Confirm it.

You have a limited turn budget. Be efficient: read only what you need, and do not re-read large files repeatedly.

When you have reached a verdict, STOP calling tools and reply with ONLY this JSON object — no prose, no markdown fences:
{"satisfied": <true|false>, "feedback": "<if not satisfied: list each unmet requirement concretely, naming the file or phase; if satisfied: a brief confirmation>"}`

// Verify judges whether the objective is satisfied. In the default (agentic)
// mode it runs a read-only mini-agent that can read the plan/state and check
// requirements against the real repo before returning a verdict. In OneShot
// mode it makes a single tool-less call (legacy behaviour).
//
// It returns the verdict, stats about what the run consumed (for budgeting),
// and an error only for genuine infrastructure failures. Running out of
// turns/time/patience is not an error and not a verdict either: the agentic
// path retries once with double the turns, and if that also fails to reach a
// verdict it returns a not-satisfied Verdict with Exhausted set, so the caller
// pauses instead of relaying a non-verdict to the maker. A budget cap keeps the
// plain not-satisfied semantics — the goal's budget backstop settles that case.
func Verify(ctx context.Context, cfg VerifyConfig) (Verdict, VerifyStats, error) {
	if cfg.Factory == nil {
		return Verdict{}, VerifyStats{}, fmt.Errorf("goal verify: nil provider factory")
	}
	spec := cfg.VerifierSpec
	if spec == "" {
		spec = DefaultVerifierSpec
	}
	model, ok := core.ResolveModel(spec)
	if !ok {
		return Verdict{}, VerifyStats{}, fmt.Errorf("goal verify: cannot resolve model %q", spec)
	}
	prov, err := cfg.Factory(model)
	if err != nil {
		return Verdict{}, VerifyStats{}, fmt.Errorf("goal verify: provider: %w", err)
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultVerifyTimeout
	}

	if cfg.OneShot {
		verdict, stats, err := verifyOneShot(ctx, prov, model, cfg.Objective, cfg.Evidence, cfg.PriorFeedback, timeout)
		return verdict, stats, err
	}
	// The agentic verifier's tools are confined to WorkDir. An empty root would
	// make tool.safePath treat every path as allowed (YOLO), defeating the
	// read-only sandbox — refuse rather than expose the filesystem. Require an
	// existing directory too, so the verifier can't emit a verdict without ever
	// being able to inspect the workspace.
	if strings.TrimSpace(cfg.WorkDir) == "" {
		return Verdict{}, VerifyStats{}, fmt.Errorf("goal verify: WorkDir is required for the sandboxed verifier")
	}
	if info, err := os.Stat(cfg.WorkDir); err != nil || !info.IsDir() {
		return Verdict{}, VerifyStats{}, fmt.Errorf("goal verify: WorkDir %q is not an existing directory", cfg.WorkDir)
	}
	return verifyAgentic(ctx, prov, model, cfg, timeout)
}

// verifyAgentic runs the verifier as a read-only mini-agent.
func verifyAgentic(ctx context.Context, prov core.Provider, model core.Model, cfg VerifyConfig, timeout time.Duration) (Verdict, VerifyStats, error) {
	reg, err := newVerifierRegistry(cfg.WorkDir, cfg.StatePath)
	if err != nil {
		return Verdict{}, VerifyStats{}, fmt.Errorf("goal verify: registry: %w", err)
	}

	maxTurns := cfg.MaxTurns
	if maxTurns <= 0 {
		maxTurns = defaultVerifierMaxTurns
	}
	// A budget can only be enforced when the model has pricing. A custom model
	// without pricing degrades to no $ cap (the turn/time caps still bound it).
	maxBudget := cfg.MaxBudget
	if maxBudget <= 0 {
		maxBudget = DefaultVerifierMaxBudget
	}
	if model.Pricing == nil {
		maxBudget = 0
	}

	user := buildVerifierPrompt(cfg.Objective, cfg.StatePath, cfg.Evidence, cfg.PriorFeedback)

	// A single wall-clock instant bounds the WHOLE verifier call — every round
	// and every retry inside it shares it, so the total never exceeds the
	// configured timeout regardless of how many attempts run. Each round derives
	// its own context from the PARENT with the time still left, so an exhausted
	// round's spent context never bounds the next one. The per-agent
	// MaxRunDuration is left at 0 (unlimited): these contexts are the bound.
	deadline := time.Now().Add(timeout)

	// The budget pool is shared across rounds: each one is capped at what's
	// left, so a retry can't re-grant the full budget.
	remainingBudget := maxBudget
	// spentSoFar accumulates the real cost billed across every round so the
	// verdict we return charges the goal for all of it (including retried
	// attempts that produced no assistant message but still billed usage).
	var spentSoFar float64
	var stats VerifyStats
	turns := maxTurns
	var lastCap error

	// Round 1 judges the objective; round 2 exists only because running out of
	// turns/time/patience is NOT a verdict — it's a verifier that never finished
	// looking. Retrying once with double the turns is far cheaper than telling
	// the maker "not done yet" on no evidence at all.
	for round := 0; round < verifyExhaustionRounds; round++ {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			lastCap = context.DeadlineExceeded
			break
		}
		if round > 0 && remaining < verifyRetryMinRemaining {
			// Not enough wall-clock left for a second look: the retry would just
			// burn tokens into the deadline.
			break
		}
		roundCtx, cancel := context.WithTimeout(ctx, remaining)
		verdict, roundStats, capErr, err := runVerifierRound(roundCtx, verifierRound{
			prov:      prov,
			model:     model,
			reg:       reg,
			workDir:   cfg.WorkDir,
			user:      user,
			maxTurns:  turns,
			maxBudget: remainingBudget,
		})
		cancel()

		spentSoFar += roundStats.CostUSD
		remainingBudget = subtractBudget(remainingBudget, roundStats.CostUSD)
		roundStats.CostUSD = spentSoFar
		stats = roundStats

		if err != nil {
			return Verdict{}, stats, err
		}
		if capErr == nil {
			return verdict, stats, nil
		}
		lastCap = capErr
		// A budget cap is not worth retrying: the pool is what it is, so a second
		// round would stop at the same place having spent the rest of the money.
		if errors.Is(capErr, agent.ErrBudgetExceeded) {
			break
		}
		turns *= 2
	}

	// Every round ended on a cap: no verdict was ever reached. Return the
	// conservative not-satisfied placeholder as before, but flag it as exhausted
	// so the driver can pause instead of feeding a non-verdict back to the maker.
	// A budget cap keeps the old semantics: the goal's own budget backstop is
	// what should settle that case.
	exhausted := !errors.Is(lastCap, agent.ErrBudgetExceeded)
	_, feedback := cappedRunFeedback(lastCap)
	if exhausted {
		feedback = exhaustedFeedback(lastCap)
	}
	return Verdict{Satisfied: false, Feedback: feedback, Exhausted: exhausted}, stats, nil
}

// exhaustedFeedback describes a verifier that never reached a verdict, for the
// human reading the paused goal. It deliberately does NOT tell the maker to
// "continue the work": nothing was judged, so there is no finding to act on.
func exhaustedFeedback(err error) string {
	reason := "ran out of inspection turns"
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		reason = "ran out of time"
	case errors.Is(err, agent.ErrDoomLoop):
		reason = "got stuck repeating the same inspection"
	}
	return "The verifier could not reach a verdict: it " + reason +
		" twice (the second attempt had double the turns). This is not a judgement on the work — nothing was verified, so the goal is paused instead of continuing on a non-verdict."
}

// verifierRound is one attempt-set at reaching a verdict: a fixed turn budget
// and money pool, retried internally only for transient failures.
type verifierRound struct {
	prov      core.Provider
	model     core.Model
	reg       *core.Registry
	workDir   string
	user      string
	maxTurns  int
	maxBudget float64
}

// runVerifierRound runs one round of the agentic verifier under ctx (which
// carries the round's wall-clock bound), retrying only failures that produced
// no assistant output at all.
//
// It returns the parsed verdict; the round's OWN cost/usage; capErr, non-nil
// when the round ended on a guardrail cap (turns / budget / time / doom loop)
// without reaching a verdict; and err for genuine infrastructure failures.
func runVerifierRound(ctx context.Context, r verifierRound) (Verdict, VerifyStats, error, error) {
	// The budget pool is shared across retries: each attempt is capped at what's
	// left, so recreating the agent can't re-grant the full budget.
	remainingBudget := r.maxBudget
	// spentSoFar accumulates the real cost billed across every attempt of this
	// round, including retried attempts that produced no assistant message but
	// still billed usage.
	var spentSoFar float64

	var lastErr error
	for attempt := 0; attempt < verifyMaxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			// The shared deadline expired between attempts. If we already produced
			// real output on an earlier attempt this wouldn't be reached; here it
			// means we ran out of time — a cap, not an infrastructure failure.
			if errors.Is(err, context.DeadlineExceeded) {
				return Verdict{}, VerifyStats{CostUSD: spentSoFar}, context.DeadlineExceeded, nil
			}
			return Verdict{}, VerifyStats{CostUSD: spentSoFar}, nil, fmt.Errorf("goal verify: %w", err)
		}

		child, err := agent.New(agent.AgentConfig{
			Provider:            r.prov,
			Model:               r.model,
			SystemPrompt:        verifierSystemPrompt,
			ThinkingLevel:       "low",
			Tools:               r.reg,
			WorkspaceRoot:       r.workDir,
			MaxTurns:            r.maxTurns,
			MaxToolCallsPerTurn: 10,
			MaxBudget:           remainingBudget,
			// Compaction disabled: a read-only verifier of a few dozen turns won't
			// exhaust the context window, and a compaction call bills a
			// summarization request that wouldn't be reflected in the returned
			// assistant messages — i.e. cost the goal budget can't see. Keeping it
			// off makes the returned stats the true, complete cost of the run.
			Compaction: &core.CompactionSettings{Enabled: false},
		})
		if err != nil {
			return Verdict{}, VerifyStats{CostUSD: spentSoFar}, nil, fmt.Errorf("goal verify: agent: %w", err)
		}

		msgs, runErr := child.Run(ctx, r.user)
		// child.RunCost() is the authoritative spend for this attempt (it counts
		// empty/failed-turn usage the loop billed but never surfaced as a
		// message). Accumulate it so the returned cost covers every attempt.
		spentSoFar += child.RunCost()
		remainingBudget = subtractBudget(remainingBudget, child.RunCost())
		stats := statsFrom(spentSoFar, msgs)

		// The parent context was cancelled (goal stopped / new run took over):
		// surface it so the driver bails instead of treating it as a verdict.
		if errors.Is(ctx.Err(), context.Canceled) {
			return Verdict{}, stats, nil, fmt.Errorf("goal verify: %w", ctx.Err())
		}
		// Our own deadline expired mid-run: a cap, not an infrastructure failure,
		// whether or not a turn completed.
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return Verdict{}, stats, context.DeadlineExceeded, nil
		}

		hadOutput := hadRealAssistantTurn(msgs)

		if runErr != nil {
			// Running out of turns/budget/time (or a doom loop) is not an
			// infrastructure failure: report it as a cap so the caller can retry
			// with more room, or pause the goal. A cap only counts if the verifier
			// actually produced a real turn — a Stream that failed before any
			// assistant output is an infrastructure failure (retried), even if it
			// surfaces as a deadline.
			if hadOutput {
				if capped, _ := cappedRunFeedback(runErr); capped {
					return Verdict{}, stats, runErr, nil
				}
			} else {
				// No real turn: transient/infrastructure failure — retry (within
				// the round's deadline).
				lastErr = fmt.Errorf("goal verify: run: %w", runErr)
				continue
			}
			// Output was produced despite the error — fall through and try to
			// parse a verdict from it.
		}

		out := core.ExtractFinalAssistantText(msgs)
		// Conservative fallback when the model didn't emit clean JSON:
		// not-satisfied, keeping whatever text it produced as a signal.
		// extractJSONObject already tolerates prose/fences around the object, so
		// a well-behaved verifier parses even without a dedicated reprompt (which
		// we avoid — a second Send would re-grant fresh turn/budget caps).
		return parseVerdict(out), stats, nil, nil
	}
	return Verdict{}, VerifyStats{CostUSD: spentSoFar}, nil, lastErr
}

// hadRealAssistantTurn reports whether a run produced a genuine assistant turn
// (one with recorded token usage). The agent appends a synthetic "(stopped: …)"
// assistant marker when a run fails before any tokens; that marker carries no
// Usage, so requiring Usage distinguishes a real (capped) run from an
// infrastructure failure that produced nothing.
func hadRealAssistantTurn(msgs []core.AgentMessage) bool {
	for _, m := range msgs {
		if m.Role == "assistant" && m.Usage != nil {
			return true
		}
	}
	return false
}

// subtractBudget lowers a remaining budget by spent, never below a tiny floor
// (a 0 or negative MaxBudget would mean "unlimited" to the agent, so we keep a
// positive sliver to preserve the cap semantics across retries).
func subtractBudget(remaining, spent float64) float64 {
	if remaining <= 0 {
		return remaining // 0 = unlimited (no pricing); leave as-is
	}
	r := remaining - spent
	if r < 0.0001 {
		return 0.0001
	}
	return r
}

// buildVerifierPrompt assembles the user message with the objective, the goal
// state file path, and the initial evidence hint.
func buildVerifierPrompt(objective, statePath, evidence, priorFeedback string) string {
	var b strings.Builder
	b.WriteString("OBJECTIVE:\n")
	b.WriteString(strings.TrimSpace(objective))
	if strings.TrimSpace(statePath) != "" {
		b.WriteString("\n\nGOAL STATE FILE: ")
		b.WriteString(strings.TrimSpace(statePath))
	}
	if pf := strings.TrimSpace(priorFeedback); pf != "" {
		b.WriteString("\n\nEARLIER VERIFICATIONS (your own prior verdicts — recheck whether each point is now addressed; do NOT assume it still holds without looking):\n")
		b.WriteString(pf)
	}
	b.WriteString("\n\nINITIAL EVIDENCE (a hint — verify it yourself):\n")
	b.WriteString(strings.TrimSpace(evidence))
	return b.String()
}

// cappedRunFeedback reports whether a run error is a guardrail cap (turns /
// budget / wall-clock) rather than an infrastructure failure, and returns
// feedback the maker can act on.
func cappedRunFeedback(err error) (bool, string) {
	if errors.Is(err, agent.ErrBudgetExceeded) {
		return true, "The verifier ran out of budget before reaching a verdict. Treating the objective as NOT yet satisfied. If the work looks complete, re-run; otherwise keep going."
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true, "The verifier ran out of time before reaching a verdict. Treating the objective as NOT yet satisfied. Continue the work."
	}
	if errors.Is(err, agent.ErrMaxTurnsExceeded) {
		return true, "The verifier ran out of inspection turns before reaching a verdict. Treating the objective as NOT yet satisfied. Continue the work."
	}
	if errors.Is(err, agent.ErrDoomLoop) {
		return true, "The verifier got stuck repeating the same inspection without reaching a verdict. Treating the objective as NOT yet satisfied. Continue the work."
	}
	return false, ""
}

// statsFrom sums usage across a run's assistant messages for reporting. The
// authoritative cost is passed in (child.RunCost()): it includes usage the loop
// billed for empty/failed turns that never surface as an assistant message, so
// re-deriving cost from msgs alone would undercount.
func statsFrom(runCost float64, msgs []core.AgentMessage) VerifyStats {
	var usage core.Usage
	var turns int
	found := false
	for _, m := range msgs {
		if m.Role == "assistant" && m.Usage != nil {
			found = true
			turns++
			usage.Input += m.Usage.Input
			usage.Output += m.Usage.Output
			usage.CacheRead += m.Usage.CacheRead
			usage.CacheWrite += m.Usage.CacheWrite
			usage.CacheWrite1h += m.Usage.CacheWrite1h
			usage.TotalTokens += m.Usage.TotalTokens
		}
	}
	stats := VerifyStats{CostUSD: runCost, Turns: turns}
	if found {
		stats.Usage = &usage
	}
	return stats
}

// newVerifierRegistry builds a read-only tool registry (read, grep, find, ls)
// sandboxed to workDir. It's a whitelist built from scratch — not a filtered
// copy of the session registry — so a newly-added tool can never leak in, and
// the tools resolve paths against the goal's own working directory.
//
// It builds its OWN restricted PathPolicy rooted at workDir rather than reusing
// the session policy: the session may be unrestricted (yolo) or carry extra
// allowed paths the maker was granted, and the verifier — which streams whatever
// it reads to a remote provider — must stay confined to the goal's worktree.
//
// readable lists individual files outside workDir the verifier may also read
// (the goal's STATE.md, which lives in the session CWD when the maker moved
// the work to another worktree). Each is granted as that exact regular file;
// one that is missing or a symlink grants nothing.
func newVerifierRegistry(workDir string, readable ...string) (*core.Registry, error) {
	pp := tool.NewPathPolicy(workDir, nil, false)
	for _, f := range readable {
		if strings.TrimSpace(f) != "" {
			_ = pp.AllowFile(f)
		}
	}
	cfg := tool.ToolConfig{WorkspaceRoot: workDir, PathPolicy: pp}
	reg := core.NewRegistry()
	if err := tool.RegisterRead(reg, cfg); err != nil {
		return nil, err
	}
	if err := tool.RegisterGrep(reg, cfg); err != nil {
		return nil, err
	}
	if err := tool.RegisterFind(reg, cfg); err != nil {
		return nil, err
	}
	if err := tool.RegisterLs(reg, cfg); err != nil {
		return nil, err
	}
	return reg, nil
}

// verifyOneShot is the legacy tool-less verifier: a single call with objective +
// evidence, no history and no tools. Kept for --verify-oneshot. It reports the
// TOTAL usage/cost across all attempts (including billed failed retries) so the
// driver charges the goal for everything spent, and shares one wall-clock
// deadline across retries.
func verifyOneShot(ctx context.Context, prov core.Provider, model core.Model, objective, evidence, priorFeedback string, timeout time.Duration) (Verdict, VerifyStats, error) {
	user := fmt.Sprintf("OBJECTIVE:\n%s", strings.TrimSpace(objective))
	if pf := strings.TrimSpace(priorFeedback); pf != "" {
		user += "\n\nEARLIER VERIFICATIONS (your own prior verdicts — recheck each point, don't assume it still holds):\n" + pf
	}
	user += "\n\nEVIDENCE:\n" + strings.TrimSpace(evidence)
	req := core.Request{
		Model:    model,
		System:   verifierSystemPrompt,
		Messages: []core.Message{core.NewUserMessage(user)},
		Options:  core.StreamOptions{ThinkingLevel: "off"},
	}

	// One deadline for the whole call, shared by every retry.
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Accumulate real spend across attempts (a failed attempt can still bill
	// usage), so the returned cost covers every one — mirroring the agentic path.
	var spentSoFar float64
	// deadlineCap builds the conservative not-satisfied verdict for a total
	// timeout, carrying whatever we've spent so far.
	deadlineCap := func() (Verdict, VerifyStats, error) {
		_, feedback := cappedRunFeedback(context.DeadlineExceeded)
		return Verdict{Satisfied: false, Feedback: feedback}, VerifyStats{CostUSD: spentSoFar}, nil
	}

	var lastErr error
	for attempt := 0; attempt < oneShotMaxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			// Ran out of the shared wall-clock budget: a cap, not an
			// infrastructure failure — return a conservative not-satisfied verdict
			// so the healthy goal keeps going. A real cancellation stays an error.
			if errors.Is(err, context.DeadlineExceeded) {
				return deadlineCap()
			}
			return Verdict{}, VerifyStats{CostUSD: spentSoFar}, fmt.Errorf("goal verify: %w", err)
		}
		verdict, stats, err := oneShotAttempt(ctx, prov, model, req)
		spentSoFar += stats.CostUSD
		if err == nil {
			return verdict, VerifyStats{CostUSD: spentSoFar, Turns: stats.Turns, Usage: stats.Usage}, nil
		}
		lastErr = err
		// The attempt failed because the shared deadline expired: treat as a cap.
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return deadlineCap()
		}
	}
	return Verdict{}, VerifyStats{CostUSD: spentSoFar}, lastErr
}

// oneShotAttempt runs a single tool-less verifier attempt and reports its
// usage/cost — including for an error path when the failing event still carries
// billable usage (e.g. an empty-response error), so callers can charge it.
func oneShotAttempt(ctx context.Context, prov core.Provider, model core.Model, req core.Request) (Verdict, VerifyStats, error) {
	ch, err := prov.Stream(ctx, req)
	if err != nil {
		return Verdict{}, VerifyStats{}, fmt.Errorf("goal verify: stream: %w", err)
	}

	var text strings.Builder
	var finalMsg *core.Message
	// Select on ctx.Done() so a provider that fails to close its channel after
	// cancellation can't outlive the shared deadline.
	for {
		select {
		case <-ctx.Done():
			return Verdict{}, VerifyStats{}, fmt.Errorf("goal verify: %w", ctx.Err())
		case event, ok := <-ch:
			if !ok {
				goto done
			}
			switch event.Type {
			case core.ProviderEventTextDelta:
				text.WriteString(event.Delta)
			case core.ProviderEventDone:
				finalMsg = event.Message
			case core.ProviderEventError:
				// A failed turn can still have billed usage (empty-response
				// error): surface its cost so the caller charges it.
				return Verdict{}, oneShotErrorStats(model, event.Error), fmt.Errorf("goal verify: %w", event.Error)
			}
		}
	}
done:

	out := text.String()
	if strings.TrimSpace(out) == "" && finalMsg != nil {
		for _, c := range finalMsg.Content {
			if c.Type == "text" {
				out += c.Text
			}
		}
	}

	var stats VerifyStats
	if finalMsg != nil && finalMsg.Usage != nil {
		stats.Turns = 1
		stats.Usage = finalMsg.Usage
		if model.Pricing != nil {
			stats.CostUSD = model.Pricing.Cost(*finalMsg.Usage)
		}
	}
	return parseVerdict(out), stats, nil
}

// oneShotErrorStats extracts billable usage from a failed-turn error (e.g. an
// empty-response error that still consumed input tokens) so the caller can
// charge it. Returns a zero VerifyStats when the error carries no usage.
func oneShotErrorStats(model core.Model, err error) VerifyStats {
	var emptyErr *core.EmptyResponseError
	if !errors.As(err, &emptyErr) || emptyErr.Usage == nil {
		return VerifyStats{}
	}
	stats := VerifyStats{Turns: 1, Usage: emptyErr.Usage}
	if model.Pricing != nil {
		stats.CostUSD = model.Pricing.Cost(*emptyErr.Usage)
	}
	return stats
}

// tryParseVerdict parses a strict verdict, reporting whether a JSON object was
// actually found and decoded (so callers can distinguish "clean verdict" from
// "no JSON, fall back").
func tryParseVerdict(s string) (Verdict, bool) {
	if raw := extractJSONObject(s); raw != "" {
		var v Verdict
		if err := json.Unmarshal([]byte(raw), &v); err == nil {
			return v, true
		}
	}
	return Verdict{}, false
}

// parseVerdict extracts the JSON verdict. On any parse failure it conservatively
// returns not-satisfied, keeping the raw text as feedback so the maker still
// gets a signal.
func parseVerdict(s string) Verdict {
	if v, ok := tryParseVerdict(s); ok {
		return v
	}
	return Verdict{Satisfied: false, Feedback: strings.TrimSpace(s)}
}

// extractJSONObject returns the substring from the first '{' to the last '}',
// tolerating markdown fences or surrounding prose. Returns "" if none found.
func extractJSONObject(s string) string {
	i := strings.IndexByte(s, '{')
	j := strings.LastIndexByte(s, '}')
	if i < 0 || j < 0 || j < i {
		return ""
	}
	return s[i : j+1]
}
