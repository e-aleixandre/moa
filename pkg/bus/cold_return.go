package bus

import "github.com/e-aleixandre/moa/pkg/core"

// ColdReturn previews an edit, or applies it only at prompt admission, with
// the run slot already held. No disk write or second run on the send path.
func (r *SessionRuntime) ColdReturn(provider string, apply bool) (core.ColdReturn, error) {
	s := r.sctx
	ts := s.treeSyncer
	a, ok := s.Agent.(interface {
		ColdReturn(string, bool, uint64) (core.ColdReturn, *core.PrunePayload, []core.AgentMessage, error)
	})
	if !ok || ts == nil {
		return core.ColdReturn{}, ErrNothingToCut
	}
	if !apply {
		q, _, _, err := a.ColdReturn(provider, false, 0)
		return q, err
	}
	// Same order as a background compaction commit. A late RunEnded must
	// never sync projected messages instead of their originals.
	ts.mu.Lock()
	defer ts.mu.Unlock()
	s.trimsRecorded.mu.Lock()
	recorded := s.trimsRecorded.n
	s.trimsRecorded.mu.Unlock()
	q, p, originals, err := a.ColdReturn(provider, true, recorded)
	if err != nil || p == nil {
		return q, err
	}
	marker := NewPruneMarker(p)
	ts.recordPruneLocked(ContextTrimmed{Marker: marker, Prune: p, Originals: originals})
	// The normal command and run events drive saving. A second ContextTrimmed
	// would duplicate this entry and advance the automatic trim barrier.
	r.Bus.Publish(CommandExecuted{SessionID: s.SessionID, Command: "cold-return", Messages: []core.AgentMessage{*marker}})
	return q, nil
}
