package agent

import (
	"context"
	"log/slog"

	"github.com/e-aleixandre/moa/pkg/core"
)

// nativeCompactRetryDivisor sets how much usage must grow past a hold before
// another automatic native compaction is attempted: a quarter of the
// threshold. Small enough to retry within a few long turns, large enough that
// a backend which cannot shrink below the threshold is not asked every turn.
const nativeCompactRetryDivisor = 4

// nativeCompactThreshold is the compaction threshold moa enforces on a backend
// that keeps its own context: the session's compact_at, else the global one,
// floored like EffectiveWindow so a tiny value cannot compact every turn. 0
// (auto) leaves compaction to the backend.
func nativeCompactThreshold(c *core.CompactionSettings) int {
	if c == nil || !c.Enabled {
		return 0
	}
	threshold := core.ResolveCompactAt(c.CompactAt, c.DefaultCompactAt)
	if threshold <= 0 {
		return 0
	}
	return max(threshold, c.MinCompactAt())
}

// nativeCompactDue reports whether used warrants an automatic compaction
// under threshold and the current hold, and the hold to keep: it is released
// as soon as the backend reports usage under the threshold again (its own
// compaction, a manual /compact, a fresh start).
func nativeCompactDue(used, threshold, hold int) (due bool, newHold int) {
	if used < threshold {
		return false, 0
	}
	if hold > 0 && used < hold+threshold/nativeCompactRetryDivisor {
		return false, hold
	}
	return true, hold
}

// autoCompactNative has a backend that keeps its own context (an ACP agent)
// compact it once the usage it reports reaches the session's compact_at. It
// runs at the loop's compaction check, so the backend is idle (its previous
// turn has finished) and the request about to be sent is not on it yet.
//
// Only a cancelled ctx is returned as an error, plus a compaction that ran
// but could not be saved, which stops the run as it does for moa's own
// compactions. Any other failure (no compact command, the backend refusing)
// is logged and announced, and the turn goes on uncompacted.
func autoCompactNative(ctx context.Context, cfg *loopConfig, nc core.NativeContext, settings *core.CompactionSettings) error {
	a := cfg.agent
	threshold := nativeCompactThreshold(settings)
	if a == nil || threshold <= 0 || midBackendTurn(cfg.history()) {
		return nil
	}
	key := cfg.streamOpts.PromptCacheKey
	used, _, ok := nc.ContextUsage(key)
	if !ok {
		return nil
	}
	a.mu.Lock()
	due, hold := nativeCompactDue(used, threshold, a.nativeCompactHold)
	a.nativeCompactHold = hold
	a.mu.Unlock()
	if !due {
		return nil
	}
	setHold := func(v int) {
		a.mu.Lock()
		a.nativeCompactHold = v
		a.mu.Unlock()
	}

	emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventCompactionStart})
	if err := nc.CompactContext(ctx, key); err != nil {
		emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventCompactionEnd, Error: err})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		slog.Warn("automatic native compaction failed; continuing uncompacted",
			"provider", cfg.model.Provider, "used", used, "threshold", threshold, "error", err)
		setHold(used)
		return nil
	}
	after, _, _ := nc.ContextUsage(key)
	if after >= threshold {
		slog.Warn("automatic native compaction left the context over the threshold",
			"provider", cfg.model.Provider, "before", used, "after", after, "threshold", threshold)
		setHold(after)
	} else {
		setHold(0)
	}

	cfg.stateMu.Lock()
	// The commit records these as the originals the kept messages are cut
	// from, so their identities must be final.
	ensureMsgIDs(cfg.state.Messages)
	captured := append([]core.AgentMessage(nil), cfg.state.Messages...)
	cfg.stateMu.Unlock()
	if len(captured) == 0 {
		emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventCompactionEnd})
		return nil
	}
	compacted, payload := nativeCompaction(cfg.model.Provider, captured, used, after)
	if cfg.commitCompaction != nil {
		if err := commitCompaction(cfg, ctx, captured, payload, nil); err != nil {
			emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventCompactionEnd, Error: err, Compaction: payload})
			return err
		}
	}
	cfg.stateMu.Lock()
	cfg.state.Messages = keepAppendedRecords(compacted, captured, cfg.state.Messages)
	cfg.state.CompactionEpoch++
	cfg.stateMu.Unlock()
	emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventCompactionEnd, Compaction: payload})
	return nil
}

// midBackendTurn reports whether the backend's turn is still open: the last
// assistant message asked for tools (an approval the backend is waiting on),
// so this iteration answers it rather than starting a new prompt, and the
// backend cannot compact now.
func midBackendTurn(msgs []core.AgentMessage) bool {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role != "assistant" {
			continue
		}
		for _, c := range msgs[i].Content {
			if c.Type == "tool_call" {
				return true
			}
		}
		return false
	}
	return false
}
