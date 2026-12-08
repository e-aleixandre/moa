package agent

import (
	"context"
	"fmt"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/sessioncheckpoint"
	"github.com/e-aleixandre/moa/pkg/tool"
)

// autoPreparePrompt mirrors the manual /prepare-compact instruction
// (pkg/bus/handlers.go). Same words on purpose: the two paths should produce
// the same kind of turn, and a divergence between them would be invisible.
const autoPreparePrompt = "Prepare this conversation for imminent compaction. Do not continue the user's task. Only update existing relevant tracking or docs; never create docs merely for compaction. Use the ephemeral checkpoint for active non-reconstructible data, never memory. You may do nothing. Briefly report what you prepared."

// maxPrepareTurns caps the preparation turn. Preparing is writing down what is
// already known, not new work: a handful of tool calls is plenty, and the cap
// keeps a confused model from spending the run's budget here.
const maxPrepareTurns = 3

// runAutoPrepare gives the agent one turn to persist unsaved work before its
// context is summarized, from inside the run that is about to compact.
//
// It cannot go through SendPrepareCompact: that path takes the run slot, and an
// automatic compaction happens while the agent is already running. Instead it
// does what the compaction call beside it does — drives the provider directly
// with its own ephemeral state — but with the real tool registry, because
// preparing means writing files and using the checkpoint.
//
// The transcript is throwaway: what survives is the side effects (files, tasks,
// the checkpoint slot). Nothing here is appended to the conversation, which is
// about to be replaced by a summary anyway.
func runAutoPrepare(ctx context.Context, cfg *loopConfig, slot *sessioncheckpoint.Slot) error {
	if slot == nil {
		return fmt.Errorf("prepare requires a checkpoint slot")
	}
	// The checkpoint is granted here the same way the manual path grants it:
	// built from the slot, never accepted from a caller.
	overlay, err := cfg.tools.WithInternalTools(tool.NewSessionCheckpoint(slot))
	if err != nil {
		return err
	}

	msg := core.WrapMessage(core.NewUserMessage(autoPreparePrompt))
	msg.Custom = map[string]any{"source": "prepare_compact", "internal": true}

	// A copy: the preparation turn must not land in the conversation the
	// summarizer is about to read, and must not outlive this call.
	st := cfg.stateSnapshot()
	scratch := &AgentState{
		Messages:        append(append([]core.AgentMessage{}, st.Messages...), msg),
		Model:           st.Model,
		CompactionEpoch: st.CompactionEpoch,
	}

	sub := *cfg
	sub.state = scratch
	sub.tools = overlay
	sub.maxTurns = maxPrepareTurns
	// No compaction and no checkpoint read inside the preparation turn: the
	// first would recurse into the compaction that is calling us, the second
	// would consume the slot this turn is still filling. Nil settings also
	// keep the preparation on the model of the compaction it precedes.
	sub.settings = nil
	sub.readCheckpoint = nil
	sub.compactStrategy = nil
	// Steers and barriers belong to the parent run: draining them here would
	// swallow a user's message into a transcript that is discarded.
	sub.drainSteers = nil
	// For you is observed by the conversation that goes on, not by a
	// transcript this call throws away.
	sub.forYouSnapshot = nil
	sub.settleSteers = nil
	sub.registerSteerWait = nil
	sub.claimSteers = nil
	// A private emitter with no subscribers: the preparation turn is internal
	// and must not stream into the user's conversation, but the loop emits
	// unconditionally, so it needs somewhere to emit to.
	sub.emitter = NewEmitter(nil)
	// Nothing on that emitter reaches the owner, so nothing here may count as
	// a trim it must record, nor commit a compaction.
	sub.trims = nil
	sub.commitCompaction = nil
	// Internal preparation turn: never fire Stop hooks on this ephemeral sub-loop.
	sub.disableStopHooks = true
	// The preparation turn is discarded; a limit reminder belongs to the run
	// that goes on.
	sub.signals = nil

	err = agentLoop(ctx, &sub)

	// Cost is real regardless of the outcome, and belongs to the parent run's
	// budget: a preparation that overran must not buy the run extra headroom.
	cfg.runCost += sub.runCost - cfg.runCost
	// The preparation already charged its spend to the shared pool.
	cfg.budgetCharged = sub.budgetCharged

	return err
}

// strategyIsPrepare reports whether this run should take a full preparation
// turn before an automatic compaction. Subagents never do: the strategy
// resolves to plain for them (they have no memory or checkpoint to write to).
func strategyIsPrepare(cfg *loopConfig) bool {
	return cfg.compactStrategy != nil && cfg.compactStrategy() == core.CompactPrepare
}

// alreadyWarned reports whether the conversation already carries a compaction
// notice for the CURRENT context epoch.
//
// The state that matters is the transcript, not the run: every user message
// starts a new run, so a per-run flag warned again on each of them while the
// context stayed in the band — which is what happened in production, twice in a
// row with the user's message in between. A compaction clears the history the
// notice lived in, so the next fill warns again on its own.
//
// A trim clears nothing, though: the notice survives it. Comparing the epoch is
// what makes the next fill warn again, instead of the agent walking into a
// compaction it was never told about. A notice written before epochs were
// stamped reads as epoch 0, which is where it was emitted.
func alreadyWarned(msgs []core.AgentMessage, epoch int) bool {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Custom == nil || msgs[i].Custom["source"] != "compaction_notice" {
			continue
		}
		if noticeEpoch(msgs[i].Custom) == epoch {
			return true
		}
	}
	return false
}

// noticeEpoch reads the epoch stamped on a notice, accepting both int and
// float64 because Custom round-trips through JSON when a session is persisted.
func noticeEpoch(custom map[string]any) int {
	switch v := custom["epoch"].(type) {
	case int:
		return v
	case float64:
		return int(v)
	}
	return 0
}
