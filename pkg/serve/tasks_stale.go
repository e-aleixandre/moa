package serve

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/e-aleixandre/moa/pkg/tasks"
)

// staleChecklistAge is how long a checklist task and its session must both
// have been untouched for the global list to leave the task out.
const staleChecklistAge = 30 * 24 * time.Hour

// listTasks is the repository listing as GET /api/tasks shows it: with the
// agents' checklists and without the archive, what closed sessions abandoned is
// left out. This filter is read-only; include_archived and the task's own
// reads still return it.
func (m *Manager) listTasks(ctx context.Context, f tasks.Filter) (tasks.ListResult, error) {
	m.tasks.ArchiveStaleOnce(ctx, m.runningTaskSessions())
	res, err := m.tasks.List(ctx, f)
	if err != nil || !f.IncludeAgents || f.IncludeArchived {
		return res, err
	}
	cutoff := m.clock.Now().Add(-staleChecklistAge)
	stale := func(r tasks.Record) bool {
		return r.Place == tasks.PlaceAgent && r.Status != tasks.StatusDone && r.When == nil &&
			r.AssigneeSessionID != "" && r.UpdatedAt < cutoff.UnixMilli()
	}
	if !slices.ContainsFunc(res.Tasks, stale) {
		return res, nil
	}

	keep, known, savedErr, ok := m.staleChecklistKeepSet(cutoff)
	if !ok {
		return res, nil
	}

	before := len(res.Tasks)
	res.Tasks = slices.DeleteFunc(res.Tasks, func(r tasks.Record) bool {
		id := r.AssigneeSessionID
		return stale(r) && !keep[id] && (savedErr == nil || known[id])
	})
	res.Counts.Agents -= before - len(res.Tasks)
	return res, nil
}

// summaryTasks is the lightweight counterpart of listTasks: it runs the same
// stale-schedule archival and applies the same inactive-checklist visibility
// rule to Counts.Agents when include_agents=1 without include_archived=1.
// Both Counts and the stale candidates come from the same SQLite read snapshot.
func (m *Manager) summaryTasks(ctx context.Context, f tasks.Filter) (tasks.SummaryResult, error) {
	m.tasks.ArchiveStaleOnce(ctx, m.runningTaskSessions())
	var cutoff time.Time
	var cutoffMs int64
	if f.IncludeAgents && !f.IncludeArchived {
		cutoff = m.clock.Now().Add(-staleChecklistAge)
		cutoffMs = cutoff.UnixMilli()
	}
	res, err := m.tasks.SummaryWithStaleCutoff(ctx, f, cutoffMs)
	if err != nil || len(res.StaleAgentChecklists) == 0 {
		return res, err
	}
	keep, known, savedErr, ok := m.staleChecklistKeepSet(cutoff)
	if !ok {
		return res, nil
	}
	for id, n := range res.StaleAgentChecklists {
		if !keep[id] && (savedErr == nil || known[id]) {
			res.Counts.Agents -= n
		}
	}
	return res, nil
}

// staleChecklistKeepSet builds the set of session IDs whose old checklists must
// remain visible (owners, recent saved sessions, unreadable sessions, and live
// or resuming sessions). Returns ok=false if owners could not be listed.
func (m *Manager) staleChecklistKeepSet(cutoff time.Time) (keep, known map[string]bool, savedErr error, ok bool) {
	// Without the owners, their checklists cannot be told apart: show all.
	store, err := m.ownerStore()
	if err != nil {
		slog.Warn("tasks: stale checklists not filtered", "error", err)
		return nil, nil, nil, false
	}
	owners, err := store.List()
	if err != nil {
		slog.Warn("tasks: stale checklists not filtered", "error", err)
		return nil, nil, nil, false
	}
	keep = map[string]bool{}
	for _, own := range owners {
		keep[own.SessionID] = true
	}
	// A partial roster cannot say that a session it lacks is gone.
	saved, savedErr := m.loadSavedSessions()
	known = map[string]bool{}
	for _, sum := range saved {
		known[sum.ID] = true
		if !sum.Updated.Before(cutoff) {
			keep[sum.ID] = true
		}
	}
	// A session whose file cannot be read is missing from the roster without
	// an error, and may well be recent.
	for _, id := range m.savedSummaries.UnreadableIDs() {
		keep[id] = true
	}
	m.mu.RLock()
	for id := range m.sessions {
		keep[id] = true
	}
	for id := range m.resuming {
		keep[id] = true
	}
	m.mu.RUnlock()
	return keep, known, savedErr, true
}
