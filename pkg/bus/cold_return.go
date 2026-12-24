package bus

import (
	"fmt"

	"github.com/e-aleixandre/moa/pkg/core"
)

// ColdReturn is only used from the composer. Don't make listing sessions pay
// for a projection of every owner's context, or queue an edit behind a run.
func (r *SessionRuntime) ColdReturn(provider string, apply bool) (q core.ColdReturn, err error) {
	s := r.sctx
	ts := s.treeSyncer
	a, ok := s.Agent.(interface {
		ColdReturn(string, bool, uint64) (core.ColdReturn, *core.PrunePayload, []core.AgentMessage, error)
	})
	if !ok || ts == nil {
		return q, ErrNothingToCut
	}
	if !apply {
		q, _, _, err = a.ColdReturn(provider, false, 0)
		return q, err
	}
	var marker *core.AgentMessage
	if !r.State.DoIfIdle(func() {
		// Same lock order as a background compaction commit. In particular a
		// late RunEnded must not sync the text-only copy as an original.
		ts.mu.Lock()
		defer ts.mu.Unlock()
		s.trimsRecorded.mu.Lock()
		recorded := s.trimsRecorded.n
		s.trimsRecorded.mu.Unlock()
		var p *core.PrunePayload
		var originals []core.AgentMessage
		q, p, originals, err = a.ColdReturn(provider, true, recorded)
		if err != nil {
			return
		}
		if p == nil {
			err = ErrNothingToCut
			return
		}
		marker = NewPruneMarker(p)
		ts.recordPruneLocked(ContextTrimmed{Marker: marker, Prune: p, Originals: originals})
	}) {
		return q, ErrSessionBusy
	}
	if err != nil {
		return q, err
	}
	// This entry is already recorded. An asynchronous ContextTrimmed event
	// would both duplicate it and advance the automatic trim barrier.
	r.Bus.Publish(CommandExecuted{SessionID: s.SessionID, Command: "cold-return", Messages: []core.AgentMessage{*marker}})
	if err := r.Flush(); err != nil {
		return q, fmt.Errorf("old tool work dropped, but not saved yet: %w", err)
	}
	return q, nil
}
