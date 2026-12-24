package agent

import (
	"errors"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/toolsearch"
)

// ColdReturn plans against exactly the prefix StartFresh would discard. Only
// an explicit apply may replace it. The caller serializes the edit with tree
// sync and records the originals before any save can read the projection.
func (a *Agent) ColdReturn(provider string, apply bool, recorded uint64) (q core.ColdReturn, p *core.PrunePayload, originals []core.AgentMessage, err error) {
	var evt core.AgentEvent
	var changed bool
	defer func() { a.emitBG(evt, changed) }()
	a.lockCut()
	defer a.unlockCut()
	model := a.config.Model
	if _, native := core.AsNativeContext(a.config.Provider); native || provider != model.Provider || a.cancel != nil || (apply && a.trimsEmitted.Load() != recorded) {
		return q, nil, nil, errors.New("context changed; try again")
	}
	msgs := a.state.Messages
	specs, deferred := requestTools(a.config.Provider, model.ID, a.tools.Specs(), a.tools)
	// Unloaded definitions aren't part of the prompt. Removing an old
	// tool_search result can change which definitions are loaded.
	estimateFor := func(ms []core.AgentMessage, epoch int) core.ContextEstimate {
		active := specs
		if len(deferred) > 0 {
			refs := toolsearch.Referenced(ms)
			active = nil
			for _, s := range specs {
				if !s.Deferred || refs[s.Name] {
					active = append(active, s)
				}
			}
		}
		return core.EstimateContextTokens(ms, a.config.SystemPrompt, active, epoch)
	}
	estimate := estimateFor(msgs, a.state.CompactionEpoch)
	before := estimate.Tokens
	price := func(n int) float64 { return core.ColdInputCost(model, a.config.Fast, a.config.CacheTTL == "1h", n) }
	q.BeforeUSD = price(before)
	spec := core.PlanToolWork(msgs, a.freshCutLocked())
	if spec.IsEmpty() {
		return q, nil, nil, nil
	}
	kept := core.ApplyPrune(msgs, spec)
	projected := estimateFor(kept, -1)
	after := projected.Tokens
	// Like prune.BuildUnits, scale the estimated conversation to actual
	// usage. A change of epoch alone must never look like a saving.
	if estimate.UsageTokens > 0 {
		raw := core.EstimateContextTokens(msgs, "", nil, -1).Tokens
		overhead := estimate.OverheadTokens
		if raw > 0 && before > overhead {
			after = projected.OverheadTokens + int(float64(projected.TrailingTokens)*float64(before-overhead)/float64(raw))
		}
	}
	q.AfterUSD = price(after)
	q.CanDrop = worthDropping(q, before, after)
	if !apply || !q.CanDrop {
		return q, nil, nil, nil
	}
	evt, changed = a.invalidateBackgroundCompactionLocked()
	a.state.Messages = kept
	a.state.CompactionEpoch++
	p = &core.PrunePayload{ID: core.NewMsgID(), Spec: spec, PruneTelemetry: core.PruneTelemetry{Manual: true, Model: model.ID, TokensBefore: before, TokensAfterEst: after}}
	return q, p, msgs, nil
}

// Require both a meaningful fraction and an absolute saving. When either
// price is unknown, 30K tokens is roughly $0.25 at Opus 5.6's 1h rate.
func worthDropping(q core.ColdReturn, before, after int) bool {
	if after <= 0 || after >= before {
		return false
	}
	if q.BeforeUSD <= 0 || q.AfterUSD <= 0 {
		return 4*after <= 3*before && before-after >= 30_000
	}
	return q.AfterUSD <= .75*q.BeforeUSD && q.BeforeUSD-q.AfterUSD >= .25
}
