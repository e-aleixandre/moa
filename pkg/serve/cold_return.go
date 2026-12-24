package serve

import (
	"net/http"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
)

func (s *ManagedSession) coldReturn(apply bool) (core.ColdReturn, error) {
	s.mu.Lock()
	last, provider, ttl := s.lastRunAt, s.lastRunProvider, s.cacheTTL
	s.mu.Unlock()
	window := cacheWindow(provider, ttl)
	if window == 0 || last.IsZero() || time.Now().Before(last.Add(window)) || s.runtime.State.Current() != bus.StateIdle {
		return core.ColdReturn{}, bus.ErrSessionBusy
	}
	// A manual cut invalidates the usage anchor. Use its saved estimate
	// until another message arrives, including after a reconnect.
	ctx := s.runtime.Context()
	if tree := ctx.Tree; !apply && tree != nil {
		if leaf, ok := tree.Entry(tree.LeafID()); ok && leaf.Prune.Telemetry.Manual {
			a := ctx.Agent
			return core.ColdReturn{BeforeUSD: core.ColdInputCost(a.Model(), a.Fast(), ttl == time.Hour, leaf.Prune.Telemetry.TokensAfterEst)}, nil
		}
	}
	return s.runtime.ColdReturn(provider, apply)
}

func handleColdReturn(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		sess, ok := mgr.Get(r.PathValue("id"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		sess.lifecycle.RLock()
		defer sess.lifecycle.RUnlock()
		if sess.closing.Load() {
			http.NotFound(w, r)
			return
		}
		q, err := sess.coldReturn(r.Method == http.MethodPost)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, q)
	}
}
