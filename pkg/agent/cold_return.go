package agent

import (
	"errors"

	"github.com/e-aleixandre/moa/pkg/core"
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
	specs := a.tools.Specs()
	estimate := core.EstimateContextTokens(msgs, a.config.SystemPrompt, specs, a.state.CompactionEpoch)
	before := estimate.Tokens
	price := func(n int) float64 { return core.ColdInputCost(model, a.config.Fast, a.config.CacheTTL == "1h", n) }
	q.BeforeUSD = price(before)
	spec := core.PlanToolWork(msgs[:a.freshCutLocked()])
	if spec.IsEmpty() {
		return q, nil, nil, nil
	}
	kept := core.ApplyPrune(msgs, spec)
	after := core.EstimateContextTokens(kept, a.config.SystemPrompt, specs, a.state.CompactionEpoch+1).Tokens
	// Like prune.BuildUnits, scale the estimated conversation to actual
	// usage. A change of epoch alone must never look like a saving.
	if estimate.UsageTokens > 0 {
		raw := core.EstimateContextTokens(msgs, "", nil, -1).Tokens
		overhead := estimate.OverheadTokens
		if raw > 0 && before > overhead {
			after = overhead + int(float64(after-overhead)*float64(before-overhead)/float64(raw))
		}
	}
	q.AfterUSD = price(after)
	q.CanDrop = after > 0 && after*2 <= before
	if q.BeforeUSD > 0 && q.AfterUSD > 0 {
		q.CanDrop = after < before && q.AfterUSD*2 <= q.BeforeUSD
	}
	if !apply || !q.CanDrop {
		return q, nil, nil, nil
	}
	evt, changed = a.invalidateBackgroundCompactionLocked()
	a.state.Messages = kept
	a.state.CompactionEpoch++
	p = &core.PrunePayload{ID: core.NewMsgID(), Spec: spec, PruneTelemetry: core.PruneTelemetry{Manual: true, Model: model.ID, TokensBefore: before, TokensAfterEst: after}}
	return q, p, msgs, nil
}
