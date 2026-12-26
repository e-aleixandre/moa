package serve

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
)

func (s *ManagedSession) coldProvider() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	window := cacheWindow(s.lastRunProvider, s.cacheTTL)
	if window == 0 || s.lastRunAt.IsZero() || time.Now().Before(s.lastRunAt.Add(window)) {
		return ""
	}
	return s.lastRunProvider
}

func (s *ManagedSession) keepingToolWork() bool {
	return s.persister != nil && s.persister.keepToolWork.Load()
}

// Only a directly admitted human prompt spends the opt-out. Recheck the
// clock here even if a client saw an offer: another device, a task or a
// keep-alive may have warmed the prompt since then.
func (s *ManagedSession) onHumanAdmission(offerVisible bool) {
	s.onTurnAdmission(true, offerVisible)
}

// Non-human wakes (events, scheduled tasks, owners, reports, job completions,
// question answers, restart notices) cut automatically when cold, respecting
// Keep it without spending it.
func (s *ManagedSession) onWakeAdmission() {
	s.onTurnAdmission(false, false)
}

func (s *ManagedSession) onTurnAdmission(human, offerVisible bool) {
	// A panic after admission must not strand the run slot before launch.
	defer func() {
		if cause := recover(); cause != nil {
			slog.Warn("cold return skipped at turn admission", "session", s.ID, "panic", cause)
		}
	}()
	if s.persister == nil {
		return
	}
	if human {
		if s.persister.keepToolWork.Swap(false) || !offerVisible {
			return
		}
	} else if s.persister.keepToolWork.Load() {
		return
	}
	if provider := s.coldProvider(); provider != "" {
		_, _ = s.runtime.ColdReturn(provider, true)
	}
}

func (s *ManagedSession) coldQuote() (core.ColdReturn, error) {
	state := s.runtime.State.Current()
	if provider := s.coldProvider(); provider != "" && (state == bus.StateIdle || state == bus.StateError) {
		return s.runtime.ColdReturn(provider, false)
	}
	return core.ColdReturn{}, bus.ErrSessionBusy
}

func handleColdReturn(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		s, ok := mgr.Get(r.PathValue("id"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		s.lifecycle.RLock()
		defer s.lifecycle.RUnlock()
		if s.closing.Load() {
			http.NotFound(w, r)
			return
		}
		q, err := s.coldQuote()
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		if r.Method == http.MethodPost {
			var body struct {
				Keep *bool `json:"keep"`
			}
			limitBody(w, r, 1024)
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Keep == nil {
				http.Error(w, "keep required", http.StatusBadRequest)
				return
			}
			// The state lock orders the choice against reserveRunSlot, not just
			// against other taps. A send that got there first owns this turn.
			if !q.CanDrop || s.persister == nil || !s.runtime.State.DoIfIdle(func() {
				s.persister.keepToolWork.Store(*body.Keep)
				cmd := "cold-return-undo"
				if *body.Keep {
					cmd = "cold-return-keep"
				}
				s.runtime.Bus.Publish(bus.CommandExecuted{SessionID: s.ID, Command: cmd})
			}) {
				http.Error(w, "conversation changed", http.StatusConflict)
				return
			}
			if err := s.runtime.Flush(); err != nil {
				http.Error(w, "Choice applied, but not saved to disk", http.StatusInternalServerError)
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]bool{"can_drop": q.CanDrop, "keep": s.keepingToolWork()})
	}
}
