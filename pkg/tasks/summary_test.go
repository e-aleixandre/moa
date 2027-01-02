package tasks

import (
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

func statusPtr(s string) *string { return &s }
