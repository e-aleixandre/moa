package tasks

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSummaryMatchesList(t *testing.T) {
	r := newRepo(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	r.SetClock(func() time.Time { return now })

	// Mix of every kind of task: own note, agent request, backlog, agent
	// checklists (owner + ordinary), completed, archived, and a scheduled template.
	ownNote := note(t, r, "Own note")
	_ = backlog(t, r, "Backlog A", "proj-a")
	_ = backlog(t, r, "Backlog B", "proj-b")
	doneBacklog := backlog(t, r, "Done backlog", "proj-a")
	if _, err := r.Update(bg, doneBacklog.ID, doneBacklog.Revision, Patch{Status: statusPtr(StatusDone)}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.AgentAsk(bg, actor("sess-1", "proj-a"), AgentInput{Title: "Need approval"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.AgentCreate(bg, actor("owner-1", "proj-a"), AgentInput{Title: "Owner checklist item"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.AgentCreate(bg, actor("agent-1", "proj-a"), AgentInput{Title: "Agent checklist item"}); err != nil {
		t.Fatal(err)
	}
	// Scheduled template in You: must NOT increment Counts.You.
	due := now.Add(2 * time.Hour).UnixMilli()
	if _, err := r.Create(bg, CreateInput{
		Title: "Scheduled check",
		Place: PlaceYou,
		Schedule: &ScheduleDef{
			When: When{Kind: WhenOnce, At: due},
			TZ:   "UTC",
			Target: Target{
				Kind: TargetSession,
				ID:   "owner-1",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Age doneBacklog past archive window and trigger archival via List.
	r.SetClock(func() time.Time { return now.Add(8 * 24 * time.Hour) })
	_, err := r.List(bg, Filter{IncludeAgents: true})
	if err != nil {
		t.Fatal(err)
	}
	_ = ownNote

	filters := []Filter{
		{},
		{IncludeAgents: true},
		{AgentSessions: []string{"owner-1"}},
		{ProjectKey: "proj-a"},
		{ProjectKey: "proj-a", AgentSessions: []string{"owner-1"}},
		{IncludeArchived: true, IncludeAgents: true},
	}
	for i, f := range filters {
		listRes, err := r.List(bg, f)
		if err != nil {
			t.Fatalf("filter %d List: %v", i, err)
		}
		sumRes, err := r.Summary(bg, f)
		if err != nil {
			t.Fatalf("filter %d Summary: %v", i, err)
		}
		if sumRes.Revision != listRes.Revision {
			t.Errorf("filter %d revision: summary=%d list=%d", i, sumRes.Revision, listRes.Revision)
		}
		if sumRes.Counts != listRes.Counts {
			t.Errorf("filter %d counts: summary=%+v list=%+v", i, sumRes.Counts, listRes.Counts)
		}
	}
}

func TestTitlesLookup(t *testing.T) {
	r := newRepo(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	r.SetClock(func() time.Time { return now })

	a := note(t, r, "Active task")
	b := backlog(t, r, "Archived task", "proj-a")
	if _, err := r.Update(bg, b.ID, b.Revision, Patch{Status: statusPtr(StatusDone)}); err != nil {
		t.Fatal(err)
	}
	r.SetClock(func() time.Time { return now.Add(8 * 24 * time.Hour) })
	_, _ = r.List(bg, Filter{}) // archives b

	titles, err := r.Titles(bg, []int64{a.ID, b.ID, a.ID, -1, 0, 99999})
	if err != nil {
		t.Fatal(err)
	}
	if len(titles) != 2 || titles[a.ID] != "Active task" || titles[b.ID] != "Archived task" {
		t.Fatalf("titles = %+v, want {%d:Active task, %d:Archived task}", titles, a.ID, b.ID)
	}

	empty, err := r.Titles(bg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(empty) != 0 {
		t.Fatalf("empty titles = %+v", empty)
	}
}

// B4: SummaryWithStaleCutoff must read Counts and StaleAgentChecklists from
// the same SQLite read snapshot so concurrent writes/deletes between the two
// queries never produce an inconsistent agent count.
func TestSummaryStaleSnapshotConsistency(t *testing.T) {
	r := newRepo(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	old := now.Add(-60 * 24 * time.Hour)
	cutoffMs := now.Add(-30 * 24 * time.Hour).UnixMilli()

	r.SetClock(func() time.Time { return old })
	stale1, err := r.Create(bg, CreateInput{
		Title: "Stale 1", Place: PlaceAgent, ProjectKey: "proj-a", AssigneeSessionID: "sess-closed",
	})
	if err != nil {
		t.Fatal(err)
	}
	stale2, err := r.Create(bg, CreateInput{
		Title: "Stale 2", Place: PlaceAgent, ProjectKey: "proj-a", AssigneeSessionID: "sess-closed",
	})
	if err != nil {
		t.Fatal(err)
	}
	r.SetClock(func() time.Time { return now })
	if _, err := r.Create(bg, CreateInput{
		Title: "Fresh 1", Place: PlaceAgent, ProjectKey: "proj-a", AssigneeSessionID: "sess-live",
	}); err != nil {
		t.Fatal(err)
	}

	revBefore, err := r.Revision(bg)
	if err != nil {
		t.Fatal(err)
	}

	// Inject concurrent deletes and a stale insert between the Counts query and
	// the StaleAgentChecklists query inside SummaryWithStaleCutoff.
	hookRan := false
	r.hookSummaryBeforeStale = func() {
		hookRan = true
		if err := r.Delete(bg, stale1.ID, stale1.Revision, ""); err != nil {
			t.Errorf("concurrent delete stale1: %v", err)
		}
		if err := r.Delete(bg, stale2.ID, stale2.Revision, ""); err != nil {
			t.Errorf("concurrent delete stale2: %v", err)
		}
		r.SetClock(func() time.Time { return old })
		defer r.SetClock(func() time.Time { return now })
		if _, err := r.Create(bg, CreateInput{
			Title: "Stale concurrent", Place: PlaceAgent, ProjectKey: "proj-a", AssigneeSessionID: "sess-other",
		}); err != nil {
			t.Errorf("concurrent create stale3: %v", err)
		}
	}
	defer func() { r.hookSummaryBeforeStale = nil }()

	res, err := r.SummaryWithStaleCutoff(bg, Filter{IncludeAgents: true, ProjectKey: "proj-a"}, cutoffMs)
	if err != nil {
		t.Fatal(err)
	}
	if !hookRan {
		t.Fatal("expected hookSummaryBeforeStale to run")
	}
	// Snapshot at revBefore must still see all 3 agent tasks and both stale
	// checklists for sess-closed, and must NOT see sess-other.
	if res.Revision != revBefore {
		t.Fatalf("revision = %d, want %d", res.Revision, revBefore)
	}
	if res.Counts.Agents != 3 {
		t.Fatalf("counts.agents = %d, want 3", res.Counts.Agents)
	}
	if len(res.StaleAgentChecklists) != 1 || res.StaleAgentChecklists["sess-closed"] != 2 {
		t.Fatalf("StaleAgentChecklists = %+v, want map[sess-closed:2]", res.StaleAgentChecklists)
	}

	// Internal stale breakdown must not leak into JSON responses.
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "StaleAgentChecklists") || strings.Contains(string(raw), "sess-closed") {
		t.Fatalf("StaleAgentChecklists leaked into JSON: %s", raw)
	}

	// A subsequent read sees the committed concurrent writes consistently.
	r.hookSummaryBeforeStale = nil
	res2, err := r.SummaryWithStaleCutoff(bg, Filter{IncludeAgents: true, ProjectKey: "proj-a"}, cutoffMs)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Revision <= revBefore {
		t.Fatalf("revision2 = %d, want > %d", res2.Revision, revBefore)
	}
	if res2.Counts.Agents != 2 {
		t.Fatalf("counts2.agents = %d, want 2", res2.Counts.Agents)
	}
	if len(res2.StaleAgentChecklists) != 1 || res2.StaleAgentChecklists["sess-other"] != 1 {
		t.Fatalf("StaleAgentChecklists2 = %+v, want map[sess-other:1]", res2.StaleAgentChecklists)
	}
}

func statusPtr(s string) *string { return &s }
