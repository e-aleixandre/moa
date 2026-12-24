package agent

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/prune"
)

// Context pruning (context_mode = "prune"): where a compaction would run, the
// session's own model first gets one prune turn — the very request of an
// ordinary turn plus a final trigger message — and folds closed spans of its
// context into notes. Go validates the call with the v15 rules; a valid prune
// is applied like a trim (a projection, never a deletion), anything else falls
// back to the compaction of always.

const (
	// pruneMaxAttempts is how many counted replies a prune turn gets before
	// it falls back to compaction ("not valid after 2 applies"). The variant
	// ships with 3; the owner's decision is 2, plus the free retry.
	pruneMaxAttempts = 2
	// pruneMaxOutlines bounds the free outline calls, as in the experiment.
	pruneMaxOutlines = 4
	// pruneOutputTokens is the output cap of a prune reply (notes for up to a
	// few hundred thousand tokens of context, thinking included).
	pruneOutputTokens = 32000
)

const pruneOutsideTurn = "prune only runs when the harness asks for it"

// pruneTool is the prune tool as registered: always present in prune mode so
// the tool list, and the cached prefix with it, never changes between an
// ordinary turn and a prune turn. The prune turn answers the calls itself; a
// call from an ordinary turn reaches this and is refused.
func pruneTool() core.Tool {
	spec := prune.ToolSpec()
	return core.Tool{
		Name: spec.Name, Label: "Prune", Description: spec.Description, Parameters: spec.Parameters,
		Effect: core.EffectReadOnly,
		Execute: func(context.Context, map[string]any, func(core.Result)) (core.Result, error) {
			return core.ErrorResult(pruneOutsideTurn), nil
		},
	}
}

// pruneInput is everything one prune turn needs, captured at a request
// boundary: the worker of a background prune must not read the live loop.
type pruneInput struct {
	provider core.Provider
	req      core.Request        // the ordinary turn's request, trigger included
	msgs     []core.AgentMessage // the conversation the units index
	units    []prune.Unit
	texts    map[string]string
	variant  prune.Variant
	estimate int // the whole context: system prompt and tools included
	overhead int // system prompt and tools
	window   int
	settings core.CompactionSettings
	history  bool // the history tool can read the literal messages back
	log      *slog.Logger
}

// pruneOutcome is the result of a prune turn. spec is nil when the prune was
// not applied; tel.Reason then says why, except for a cancellation (err).
type pruneOutcome struct {
	spec      *core.PruneSpec
	id        string
	tel       core.PruneTelemetry
	predicted int // the context size after applying spec
	err       error
}

// pruneFailure is a prune that could not be applied in a context epoch. The
// compaction it falls back to records tel; a new prune waits for the next
// epoch.
type pruneFailure struct {
	epoch int
	tel   core.PruneTelemetry
}

func (cfg *loopConfig) pruneFailedAt(epoch int) bool {
	if cfg.agent == nil {
		return false
	}
	cfg.agent.mu.Lock()
	defer cfg.agent.mu.Unlock()
	f := cfg.agent.pruneFailed
	return f != nil && f.epoch == epoch
}

// markPruneFailedLocked records a failed prune for epoch. Caller holds a.mu.
func (a *Agent) markPruneFailedLocked(epoch int, tel core.PruneTelemetry) {
	a.pruneFailed = &pruneFailure{epoch: epoch, tel: tel.Clone()}
}

// pruneFallback is the telemetry of the prune that failed in epoch, which a
// compaction of that epoch records as its PruneFallback.
func (cfg *loopConfig) pruneFallback(epoch int) *core.PruneTelemetry {
	if cfg.agent == nil {
		return nil
	}
	cfg.agent.mu.Lock()
	defer cfg.agent.mu.Unlock()
	f := cfg.agent.pruneFailed
	if f == nil || f.epoch != epoch {
		return nil
	}
	tel := f.tel.Clone()
	return &tel
}

// preparePrune builds the prune turn over captured, the conversation as it
// stands at this boundary (every message with its final MsgID: a fold names
// its endpoints by it). It returns nil and the telemetry of the fallback when
// a prune cannot free enough room whatever the model writes (no call is made
// then).
func (cfg *loopConfig) preparePrune(ctx context.Context, captured []core.AgentMessage, settings *core.CompactionSettings, estimate core.ContextEstimate, window int, toolSpecs []core.ToolSpec) (*pruneInput, *core.PruneTelemetry) {
	v := prune.V15()
	v.Attempts = pruneMaxAttempts
	conv := max(estimate.Tokens-estimate.OverheadTokens, 0)
	us := prune.BuildUnits(captured, conv, v.KeepRecentUser)
	fail := func(reason string) (*pruneInput, *core.PruneTelemetry) {
		tel := core.PruneTelemetry{Model: cfg.model.ID, TokensBefore: estimate.Tokens, Reason: reason}
		logPrune(cfg.logger(), tel, 0)
		return nil, &tel
	}
	// The best any valid prune can do is keep the floor plus its notes. When
	// even that frees less than a trim must, or there are fewer foldable
	// ranges than a valid call needs, a call would only be paid to fail.
	// MaxKeepOverFloor is the minimum margin in the v15 target.
	floor := prune.Floor(us, v)
	best := estimate.OverheadTokens + floor + v.MaxKeepOverFloor
	// Validate rejects any result above MaxKeepRatio of the units' tokens.
	total := 0
	for _, u := range us {
		total += u.Tok
	}
	if float64(floor) > float64(total)*v.MaxKeepRatio {
		return fail(core.PruneFallbackInfeasible)
	}
	if len(prune.FoldRanges(us, v)) < v.MinFolds || !core.AcceptTrim(estimate.Tokens, estimate.Tokens-best, window, *settings) {
		return fail(core.PruneFallbackInfeasible)
	}

	messages := cfg.hooks.FireContext(ctx, captured)
	llm, err := cfg.llmMessages(ctx, messages)
	if err != nil {
		// The ordinary request would fail the same way; let it say so.
		cfg.logger().Warn("context prune: request not built", "error", err)
		return fail(core.PruneFallbackProviderError)
	}
	program := cfg.accessProgram()
	llm = withoutForeignThinking(llm, cfg.model, program)
	if !handlesMirrorTools(cfg.provider) {
		llm = withoutForeignMirrorTools(llm)
	}
	llm = slices.Clip(llm)
	trigger := core.NewUserMessage(prune.Trigger(us, estimate.Tokens, v))
	trigger.Timestamp = time.Now().UnixMilli()
	req := cfg.newRequest(append(llm, trigger), toolSpecs, program)
	// A side request: the fingerprint diff tracks the conversation's own.
	req.Options.OnRequestFingerprint = nil
	out := core.ResolveMaxOutputTokens(cfg.model, &[]int{pruneOutputTokens}[0])
	req.Options.MaxTokens = &out

	_, hasHistory := cfg.tools.Get("history")
	return &pruneInput{
		provider: cfg.provider, req: req, msgs: captured, units: us, texts: prune.Texts(captured, us),
		variant: v, estimate: estimate.Tokens, overhead: estimate.OverheadTokens, window: window,
		settings: *settings, history: hasHistory, log: cfg.logger(),
	}, nil
}

// runPruneTurn drives the prune turn: a port of the experiment's loop for v15.
// An outline is free (at most pruneMaxOutlines); the first validation
// rejection is free; a reply without a prune call, with another tool or with
// bad arguments counts. charge is called with the usage of every reply. The
// exchange never reaches the conversation.
func runPruneTurn(ctx context.Context, in *pruneInput, charge func(*core.Usage)) pruneOutcome {
	start := time.Now()
	v := in.variant
	out := pruneOutcome{tel: core.PruneTelemetry{Model: in.req.Model.ID, TokensBefore: in.estimate}}
	finish := func(reason string) pruneOutcome {
		out.tel.Reason = reason
		out.tel.DurationMS = time.Since(start).Milliseconds()
		logPrune(in.log, out.tel, out.predicted)
		return out
	}
	out.tel.TargetTokens = prune.Target(in.units, v)
	record := func(after int, codes ...string) {
		out.tel.AttemptDetails = append(out.tel.AttemptDetails, core.PruneAttempt{TokensAfterEst: after, Rejections: codes})
		out.tel.Rejections = append(out.tel.Rejections, codes...)
	}
	req := in.req
	req.Messages = slices.Clip(req.Messages)
	answer := func(tc core.Content, text string, isErr bool) {
		req.Messages = append(req.Messages, core.Message{Role: "tool_result", ToolCallID: tc.ToolCallID, ToolName: tc.ToolName, IsError: isErr,
			Content: []core.Content{core.TextContent(text)}, Timestamp: time.Now().UnixMilli()})
	}
	free := 0
	for attempt := 1; attempt <= v.Attempts; {
		out.tel.Calls++
		reply, err := pruneCall(ctx, in.provider, req)
		if reply != nil && reply.Usage != nil {
			u := *reply.Usage
			if out.tel.Usage == nil {
				out.tel.Usage = &core.Usage{}
			}
			addUsage(out.tel.Usage, u)
			charge(&u)
		}
		if ctx.Err() != nil {
			out.err = ctx.Err()
			out.tel.DurationMS = time.Since(start).Milliseconds()
			return out
		}
		if err != nil || reply == nil || reply.StopReason == "max_tokens" {
			if err != nil {
				in.log.Warn("context prune: provider call failed", "error", err)
			}
			return finish(core.PruneFallbackProviderError)
		}
		req.Messages = append(req.Messages, *reply)
		calls := extractToolCalls(reply)
		if len(calls) == 0 {
			attempt++
			out.tel.Attempts++
			record(0, "no_tool_call")
			req.Messages = append(req.Messages, core.NewUserMessage(`<system-reminder>[harness] Call prune with action "apply" now.</system-reminder>`))
			continue
		}
		// The first call decides, as in the experiment; every other call of
		// the reply still gets its result, or the next request is invalid.
		tc := calls[0]
		var text string
		isErr := true
		switch a, perr := prune.ParseArgs(tc.Arguments); {
		case tc.ToolName != prune.ToolName:
			attempt++
			out.tel.Attempts++
			record(0, "other_tool")
			text = `This tool is unavailable while pruning. Call prune with action "apply".`
		case perr != nil:
			attempt++
			out.tel.Attempts++
			record(0, "bad_args")
			text = "Invalid arguments: " + perr.Error()
		case a.Action == "outline" && free < pruneMaxOutlines:
			free++
			out.tel.Outlines++
			text, isErr = prune.Outline(in.units, v), false
		case a.Action != "apply":
			attempt++
			out.tel.Attempts++
			record(0, "bad_action")
			text = fmt.Sprintf("action %q is not available now; call prune with action \"apply\".", a.Action)
		default:
			attempt++
			out.tel.Attempts++
			freeFix := prune.FreeRetry(v, out.tel.FreeRetries)
			res, codes, verr := validatePrune(in, &a)
			if verr != nil {
				record(res.After, codes...)
				text = verr.Error()
			} else {
				predicted := in.overhead + res.After
				if core.AcceptTrim(in.estimate, in.estimate-predicted, in.window, in.settings) {
					record(res.After)
					out.predicted, out.tel.TokensAfterEst = predicted, predicted
					out.id = core.NewMsgID()
					spec := prune.Plan(in.msgs, in.units, a, res, out.id, in.history)
					out.spec = &spec
					return finish("")
				}
				// Keep no_gain out of the legacy list of validation errors.
				out.tel.AttemptDetails = append(out.tel.AttemptDetails, core.PruneAttempt{TokensAfterEst: res.After, Rejections: []string{core.PruneFallbackNoGain}})
				if res.After <= out.tel.TargetTokens || (attempt > v.Attempts && !freeFix) {
					out.predicted, out.tel.TokensAfterEst = predicted, predicted
					return finish(core.PruneFallbackNoGain)
				}
				// AcceptTrim requires the same margin below both the starting
				// size and the effective window. Use the existing retry budget.
				limit := min(in.estimate, in.window-in.settings.ReserveTokens) - core.TrimMinGain(in.window, in.settings)
				text = fmt.Sprintf("prune rejected: free at least %d more tokens; fold more ranges or elide heavy outputs.", predicted-limit)
			}
			if freeFix {
				out.tel.FreeRetries++
				out.tel.Attempts--
				attempt--
			}
		}
		answer(tc, text, isErr)
		for _, other := range calls[1:] {
			answer(other, "Ignored: only the first tool call of a reply is processed while pruning.", true)
		}
	}
	return finish(core.PruneFallbackInvalid)
}

// validatePrune resolves the ranges of a and validates it. It returns the
// rule code of every rejection and the error the model reads.
func validatePrune(in *pruneInput, a *prune.ApplyArgs) (prune.Result, []string, error) {
	if errs := prune.ResolveRanges(in.units, a, in.variant); len(errs) > 0 {
		codes := make([]string, len(errs))
		for i := range codes {
			codes[i] = "bad_range"
		}
		return prune.Result{}, codes, prune.RejectedError(errs)
	}
	res, err := prune.Validate(in.msgs, in.units, *a, in.variant, in.texts)
	return res, res.Codes, err
}

// pruneCall sends one request of the prune turn and returns the reply.
func pruneCall(ctx context.Context, p core.Provider, req core.Request) (*core.Message, error) {
	ch, err := p.Stream(ctx, req)
	if err != nil {
		return nil, err
	}
	// A private emitter: the prune turn never streams into the conversation.
	return consumeStream(ctx, ch, NewEmitter(nil))
}

func addUsage(dst *core.Usage, u core.Usage) {
	dst.Input += u.Input
	dst.Output += u.Output
	dst.CacheRead += u.CacheRead
	dst.CacheWrite += u.CacheWrite
	dst.CacheWrite1h += u.CacheWrite1h
	dst.TotalTokens += u.TotalTokens
}

// logger is the agent's logger (AgentConfig.Logger), which names the session
// or subagent; slog.Default for a loop built without an emitter.
func (cfg *loopConfig) logger() *slog.Logger {
	if cfg.emitter != nil && cfg.emitter.logger != nil {
		return cfg.emitter.logger
	}
	return slog.Default()
}

// logPrune writes one line per prune decision, accepted or not, to compare
// predicted_after with the usage the next response reports. log carries the
// session (and subagent) the decision belongs to.
func logPrune(log *slog.Logger, tel core.PruneTelemetry, predicted int) {
	gain := 0
	if predicted > 0 {
		gain = tel.TokensBefore - predicted
	}
	outcome := "applied"
	if tel.Reason != "" {
		outcome = "fallback"
	}
	log.Info("context prune",
		"before", tel.TokensBefore,
		"predicted_after", predicted,
		"gain", gain,
		"attempts", tel.Attempts,
		"free_retries", tel.FreeRetries,
		"outlines", tel.Outlines,
		"rejections", strings.Join(tel.Rejections, ","),
		"outcome", outcome,
		"reason", tel.Reason,
	)
}

// tryPrune runs a prune turn in the foreground, instead of a compaction. A
// valid prune is applied like a trim: the conversation is substituted, the
// epoch advances, and the event carries the originals so the tree records
// them before the prune. Otherwise it returns the telemetry the fallback
// compaction records (nil when ctx was cancelled: the run stops instead).
func tryPrune(ctx context.Context, cfg *loopConfig, settings *core.CompactionSettings, estimate core.ContextEstimate, window int, toolSpecs []core.ToolSpec) (bool, *core.PruneTelemetry) {
	cfg.stateMu.Lock()
	ensureMsgIDs(cfg.state.Messages)
	captured := slices.Clip(cfg.state.Messages)
	cfg.stateMu.Unlock()
	in, fallback := cfg.preparePrune(ctx, captured, settings, estimate, window, toolSpecs)
	if in == nil {
		return false, fallback
	}
	pricing := cfg.model.Pricing
	res := runPruneTurn(ctx, in, func(u *core.Usage) {
		// Paid whatever becomes of the prune: charged to this run, and
		// reported once for the session's own accounting.
		addRunCostAt(cfg, pricing, u)
		emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventCompactionUsage, Usage: u, Pricing: pricing, Origin: ctx})
	})
	if res.err != nil {
		return false, nil
	}
	if res.spec == nil {
		return false, &res.tel
	}
	cfg.stateMu.Lock()
	pre := make([]core.AgentMessage, len(cfg.state.Messages))
	copy(pre, cfg.state.Messages)
	cfg.state.Messages = keepAppendedRecords(core.ApplyPrune(in.msgs, *res.spec), in.msgs, cfg.state.Messages)
	// Same epoch as a trim and a compaction: the anchored usage describes a
	// request that no longer exists.
	cfg.state.CompactionEpoch++
	cfg.stateMu.Unlock()
	cfg.pendingTrimPrediction = res.predicted
	if cfg.trims != nil {
		cfg.trims.Add(1)
	}
	emitLifecycle(cfg, core.AgentEvent{
		Type:          core.AgentEventContextTrimmed,
		Prune:         &core.PrunePayload{ID: res.id, Spec: *res.spec, PruneTelemetry: res.tel},
		TrimOriginals: pre,
	})
	return true, nil
}
