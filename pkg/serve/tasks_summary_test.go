package serve

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

func TestTasksAPISummaryAndTitles(t *testing.T) {
	srv, mgr, cancel := newTestServer(t)
	defer cancel()

	// Auth check on the new /api/tasks/titles endpoint.
	authHandler := NewServer(mgr, WithAuthToken("owner", false))
	req := httptest.NewRequest("GET", "/api/tasks/titles?ids=1", nil)
	req.Host = "localhost"
	rec := httptest.NewRecorder()
	authHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/tasks/titles without auth = %d, want 401", rec.Code)
	}

	t1 := decode[tasks.Record](t, apiReq(t, srv, "POST", "/api/tasks", `{"title":"First task","place":"you"}`))
	t2 := decode[tasks.Record](t, apiReq(t, srv, "POST", "/api/tasks", `{"title":"Second task","place":"backlog","project_key":"p1"}`))

	full := decode[tasks.ListResult](t, apiReq(t, srv, "GET", "/api/tasks?include_owners=1", ""))
	sumResp := apiReq(t, srv, "GET", "/api/tasks?include_owners=1&summary=1", "")
	if sumResp.StatusCode != http.StatusOK {
		t.Fatalf("summary status = %d", sumResp.StatusCode)
	}
	sumRaw := decode[map[string]any](t, sumResp)
	if _, hasTasks := sumRaw["tasks"]; hasTasks {
		t.Fatalf("summary response must not include tasks array: %+v", sumRaw)
	}
	sum := decode[tasks.SummaryResult](t, apiReq(t, srv, "GET", "/api/tasks?include_owners=1&summary=1", ""))
	if sum.Revision != full.Revision || sum.Counts != full.Counts {
		t.Fatalf("summary %+v != full counts=%+v rev=%d", sum, full.Counts, full.Revision)
	}

	titlesResp := decode[struct {
		Titles map[string]string `json:"titles"`
	}](t, apiReq(t, srv, "GET", "/api/tasks/titles?ids="+strconv.FormatInt(t1.ID, 10)+",bad,0,"+strconv.FormatInt(t2.ID, 10)+",9999", ""))
	if len(titlesResp.Titles) != 2 ||
		titlesResp.Titles[strconv.FormatInt(t1.ID, 10)] != "First task" ||
		titlesResp.Titles[strconv.FormatInt(t2.ID, 10)] != "Second task" {
		t.Fatalf("titles = %+v", titlesResp.Titles)
	}

	// B6b: duplicate IDs must be deduplicated BEFORE applying the 200-ID cap.
	dups := make([]string, 0, maxTaskTitleIDs+10)
	for i := 0; i < maxTaskTitleIDs+5; i++ {
		dups = append(dups, strconv.FormatInt(t1.ID, 10))
	}
	dups = append(dups, strconv.FormatInt(t2.ID, 10))
	dedupResp := decode[struct {
		Titles map[string]string `json:"titles"`
	}](t, apiReq(t, srv, "GET", "/api/tasks/titles?ids="+strings.Join(dups, ","), ""))
	if len(dedupResp.Titles) != 2 ||
		dedupResp.Titles[strconv.FormatInt(t1.ID, 10)] != "First task" ||
		dedupResp.Titles[strconv.FormatInt(t2.ID, 10)] != "Second task" {
		t.Fatalf("dedup titles = %+v, want both t1 and t2", dedupResp.Titles)
	}
}

// B1: ?summary=1 must return unreviewed agent-created recurring templates that
// have run >=3 times so For you renders "Running on its own" on cold start.
func TestTasksSummaryIncludesRecurringWatch(t *testing.T) {
	a := newSchedAPI(t, "2026-09-30T14:40:00Z")
	live := a.h.session().ID
	ctx := context.Background()

	rule := tasks.Rule{Freq: tasks.FreqDaily, H: 9}
	watchRec, err := a.h.repo().AgentSchedule(ctx,
		tasks.Actor{SessionID: live, ProjectKey: "p1", ProjectCWD: "/tmp/p1"},
		tasks.AgentInput{Title: "Agent recurring 3x"},
		tasks.When{Kind: tasks.WhenRepeat, Rule: &rule}, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	onlyTwo, err := a.h.repo().AgentSchedule(ctx,
		tasks.Actor{SessionID: live, ProjectKey: "p1", ProjectCWD: "/tmp/p1"},
		tasks.AgentInput{Title: "Agent recurring 2x"},
		tasks.When{Kind: tasks.WhenRepeat, Rule: &rule}, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	humanRec := expect[tasks.Record](a, 201, "POST", "/api/tasks", dailyBody("Human recurring 3x", sessionTarget(live)))

	runTimes := func(tmpl tasks.Record, n int) tasks.Record {
		t.Helper()
		cur := tmpl
		for i := 0; i < n; i++ {
			occ := expect[tasks.Occurrence](a, 200, "POST", rev(cur.ID)+"/run-now", map[string]any{
				"revision": cur.Revision,
				"due_at":   cur.Next,
			})
			waitOcc(t, a.h.repo(), occ.ID, "run delivered", func(o tasks.Occurrence) bool { return o.AdmittedAt != 0 })
			cur = a.rec(cur.ID)
		}
		return cur
	}

	watchRec = runTimes(watchRec, 3)
	_ = runTimes(onlyTwo, 2)
	_ = runTimes(humanRec, 3)

	sum := expect[tasks.SummaryResult](a, 200, "GET", "/api/tasks?include_owners=1&summary=1", nil)
	if len(sum.RecurringWatch) != 1 || sum.RecurringWatch[0].ID != watchRec.ID {
		t.Fatalf("recurring_watch = %+v, want only #%d", sum.RecurringWatch, watchRec.ID)
	}
	got := sum.RecurringWatch[0]
	if got.RunStats == nil || got.RunStats.Ran != 3 || got.CreatedBySessionID != live || got.When == nil {
		t.Fatalf("recurring_watch record incomplete: %+v", got)
	}

	// Keep removes it from recurring_watch on subsequent summary reads.
	expect[tasks.Record](a, 200, "POST", rev(watchRec.ID)+"/keep", map[string]any{"revision": watchRec.Revision})
	sumAfter := expect[tasks.SummaryResult](a, 200, "GET", "/api/tasks?include_owners=1&summary=1", nil)
	if len(sumAfter.RecurringWatch) != 0 {
		t.Fatalf("recurring_watch after keep = %+v, want empty", sumAfter.RecurringWatch)
	}
}

// B4: ?summary=1&include_agents=1 must hide stale >30d checklists of closed
// sessions just like the full list, so counts.agents matches full exactly.
func TestTasksSummaryMatchesFullStaleChecklistCounts(t *testing.T) {
	ctx := context.Background()
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	clock := frozenClock{now: time.Now().Truncate(time.Millisecond)}
	root := t.TempDir()
	mgr := newTestManagerWithClock(t, ctx, newMockProvider(simpleResponseHandler("hello")), t.TempDir(),
		core.MoaConfig{DisableSandbox: true, AutoTitleModel: "off", SessionBriefModel: "haiku"}, clock)
	key := core.CodebaseKey(root)
	old := clock.now.Add(-60 * 24 * time.Hour)
	closed := savedSessionAt(t, mgr, root, old)
	recent := savedSessionAt(t, mgr, root, clock.now.Add(-24*time.Hour))

	create := func(title string, assignee string, at time.Time) {
		t.Helper()
		mgr.tasks.SetClock(func() time.Time { return at })
		defer mgr.tasks.SetClock(clock.Now)
		if _, err := mgr.tasks.Create(ctx, tasks.CreateInput{
			Title: title, Place: tasks.PlaceAgent, ProjectKey: key, AssigneeSessionID: assignee,
		}); err != nil {
			t.Fatal(err)
		}
	}
	create("stale-closed", closed, old)
	create("orphan-closed", "deleted-session", old)
	create("recent-session", recent, old)
	create("fresh-on-closed", closed, clock.now)

	get := func(query string, out any) {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/tasks"+query, nil)
		rec := httptest.NewRecorder()
		handleListTasks(mgr)(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", query, rec.Code, rec.Body)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}

	var sum tasks.SummaryResult
	get("?include_agents=1&summary=1", &sum)
	var full tasks.ListResult
	get("?include_agents=1", &full)
	if sum.Counts != full.Counts || sum.Counts.Agents != 2 {
		t.Fatalf("summary counts %+v != full counts %+v (want agents=2)", sum.Counts, full.Counts)
	}

	// With include_archived=1, stale checklists are included in both.
	var sumArch tasks.SummaryResult
	get("?include_agents=1&include_archived=1&summary=1", &sumArch)
	var fullArch tasks.ListResult
	get("?include_agents=1&include_archived=1", &fullArch)
	if sumArch.Counts != fullArch.Counts || sumArch.Counts.Agents != 4 {
		t.Fatalf("archived summary counts %+v != full counts %+v (want agents=4)", sumArch.Counts, fullArch.Counts)
	}
}

// B5: ?summary=1 must execute archiveDue and ArchiveStaleOnce without List
// having been called first, returning the same revision and counts as List.
func TestTasksSummaryRunsArchivalMaintenanceBeforeList(t *testing.T) {
	a := newSchedAPI(t, "2026-09-30T14:00:00Z")
	live := a.h.session().ID
	ctx := context.Background()

	// 1. A completed task that will become due for archiveDue after >7d.
	doneTask := expect[tasks.Record](a, 201, "POST", "/api/tasks", map[string]any{
		"title": "Completed long ago", "place": "you",
	})
	expect[tasks.Record](a, 200, "PATCH", rev(doneTask.ID), map[string]any{
		"revision": doneTask.Revision, "status": "done",
	})

	// 2. A one-off schedule whose run finishes and will become due for ArchiveStaleOnce after >7d.
	onceAt := a.h.clock.Now().Add(time.Hour).UnixMilli()
	onceTask := expect[tasks.Record](a, 201, "POST", "/api/tasks", map[string]any{
		"title": "Stale once", "place": "you",
		"when":   map[string]any{"kind": "once", "at": onceAt},
		"tz":     "UTC",
		"target": sessionTarget(live),
	})
	occ := expect[tasks.Occurrence](a, 200, "POST", rev(onceTask.ID)+"/run-now", map[string]any{
		"revision": onceTask.Revision, "due_at": onceTask.Next,
	})
	waitOcc(t, a.h.repo(), occ.ID, "once run delivered", func(o tasks.Occurrence) bool { return o.AdmittedAt != 0 })
	// Wait until the target session finishes its run so ArchiveStaleOnce is
	// eligible when summary=1 runs (a running session intentionally defers archival).
	deadline := time.Now().Add(5 * time.Second)
	for {
		running := false
		for _, id := range a.h.mgr.runningTaskSessions() {
			if id == live {
				running = true
				break
			}
		}
		if !running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("target session %s stayed running", live)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Advance clock by 10 days so both tasks are past archiveAfter (7d).
	a.h.clock.Set(a.h.clock.Now().Add(10 * 24 * time.Hour))

	// Call summary=1 FIRST (never having called List after advancing the clock).
	sum := expect[tasks.SummaryResult](a, 200, "GET", "/api/tasks?include_owners=1&summary=1", nil)
	full := expect[tasks.ListResult](a, 200, "GET", "/api/tasks?include_owners=1", nil)

	if sum.Revision != full.Revision {
		t.Fatalf("summary revision %d != full revision %d (summary skipped archival maintenance)", sum.Revision, full.Revision)
	}
	if sum.Counts != full.Counts {
		t.Fatalf("summary counts %+v != full counts %+v", sum.Counts, full.Counts)
	}
	// Verify both records were actually archived.
	gotDone, err := a.h.repo().Get(ctx, doneTask.ID)
	if err != nil || gotDone.ArchivedAt == 0 {
		t.Fatalf("done task should be archived: rec=%+v err=%v", gotDone, err)
	}
	gotOnce, err := a.h.repo().Get(ctx, onceTask.ID)
	if err != nil || gotOnce.ArchivedAt == 0 {
		t.Fatalf("stale once task should be archived: rec=%+v err=%v", gotOnce, err)
	}
}
