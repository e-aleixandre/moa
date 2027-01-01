package serve

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

// frozenClock keeps the age cutoff still, so the boundary can be asserted.
type frozenClock struct {
	systemClock
	now time.Time
}

func (c frozenClock) Now() time.Time { return c.now }

// savedSessionAt stores an unloaded session last updated at the given time.
func savedSessionAt(t *testing.T, mgr *Manager, cwd string, updated time.Time) string {
	t.Helper()
	store, err := session.NewFileStore(mgr.sessionBaseDir, cwd)
	if err != nil {
		t.Fatal(err)
	}
	sess := store.Create()
	sess.Metadata = map[string]any{session.MetaCWD: cwd}
	sess.Created, sess.Updated = updated, updated
	if err := store.SaveKeepingUpdated(sess); err != nil {
		t.Fatal(err)
	}
	mgr.invalidateSavedCache()
	return sess.ID
}

func TestTasksListHidesStaleChecklistsOfClosedSessions(t *testing.T) {
	ctx := context.Background()
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	clock := frozenClock{now: time.Now().Truncate(time.Millisecond)}
	root := t.TempDir()
	mgr := newTestManagerWithClock(t, ctx, newMockProvider(simpleResponseHandler("hello")), t.TempDir(),
		core.MoaConfig{DisableSandbox: true, AutoTitleModel: "off", SessionBriefModel: "haiku"}, clock)
	key := core.CodebaseKey(root)
	_, ownerSess := ownerWithSession(t, mgr, root, "Winerim")
	loaded := ownerChild(t, mgr, root, "loaded")
	old := clock.now.Add(-60 * 24 * time.Hour)
	boundary := clock.now.Add(-staleChecklistAge)
	closed := savedSessionAt(t, mgr, root, old)
	recent := savedSessionAt(t, mgr, root, clock.now.Add(-24*time.Hour))
	unreadable := savedSessionAt(t, mgr, root, old)
	paths, err := filepath.Glob(filepath.Join(mgr.sessionBaseDir, "*", unreadable+".json"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("session file: %v %v", paths, err)
	}
	if err := os.WriteFile(paths[0], []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	create := func(title string, place tasks.Place, assignee string, at time.Time) tasks.Record {
		t.Helper()
		mgr.tasks.SetClock(func() time.Time { return at })
		defer mgr.tasks.SetClock(clock.Now)
		rec, err := mgr.tasks.Create(ctx, tasks.CreateInput{Title: title, Place: place,
			ProjectKey: key, AssigneeSessionID: assignee})
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	stale := create("stale", tasks.PlaceAgent, closed, old)
	create("orphan", tasks.PlaceAgent, "deleted-session", old)
	create("fresh task", tasks.PlaceAgent, closed, clock.now)
	create("exactly 30 days", tasks.PlaceAgent, closed, boundary)
	overdue := create("just over 30 days", tasks.PlaceAgent, closed, boundary.Add(-time.Millisecond))
	create("unreadable session", tasks.PlaceAgent, unreadable, old)
	create("recent session", tasks.PlaceAgent, recent, old)
	create("loaded", tasks.PlaceAgent, loaded.ID, old)
	create("owner", tasks.PlaceAgent, ownerSess.ID, old)
	create("backlog", tasks.PlaceBacklog, "", old)

	get := func(query, since string, out any) string {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/tasks"+query, nil)
		if since != "" {
			req.Header.Set("X-Moa-Tasks-Since", since)
		}
		rec := httptest.NewRecorder()
		handleListTasks(mgr)(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", query, rec.Code, rec.Body)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
		return rec.Header().Get("X-Moa-Tasks-Rev")
	}
	titles := func(recs []tasks.Record) []string {
		var out []string
		for _, r := range recs {
			out = append(out, r.Title)
		}
		slices.Sort(out)
		return out
	}
	visible := []string{"backlog", "exactly 30 days", "fresh task", "loaded", "owner", "recent session", "unreadable session"}
	all := []string{"backlog", "exactly 30 days", "fresh task", "just over 30 days", "loaded", "orphan", "owner",
		"recent session", "stale", "unreadable session"}

	var full tasks.ListResult
	rev := get("?include_agents=1", "", &full)
	if got := titles(full.Tasks); !slices.Equal(got, visible) || full.Counts.Agents != 6 || full.Counts.Backlog != 1 {
		t.Fatalf("list: %v %+v", got, full.Counts)
	}
	var project tasks.ListResult
	get("?include_agents=1&project="+key, "", &project)
	if got := titles(project.Tasks); !slices.Equal(got, visible) || project.Counts.Agents != 6 {
		t.Fatalf("project list: %v %+v", got, project.Counts)
	}
	var archived tasks.ListResult
	get("?include_agents=1&include_archived=1", "", &archived)
	if got := titles(archived.Tasks); !slices.Equal(got, all) || archived.Counts.Agents != 9 {
		t.Fatalf("include_archived: %v %+v", got, archived.Counts)
	}
	one := httptest.NewRequest("GET", "/api/tasks/x", nil)
	one.SetPathValue("id", strconv.FormatInt(stale.ID, 10))
	res := httptest.NewRecorder()
	handleGetTask(mgr)(res, one)
	if res.Code != http.StatusOK {
		t.Fatalf("get hidden task = %d", res.Code)
	}

	// A session coming into memory brings its tasks back in the next delta,
	// and leaving it takes them out again, with the counts of each moment.
	mgr.mu.Lock()
	mgr.resuming[closed] = struct{}{}
	mgr.mu.Unlock()
	var delta tasksListDelta
	rev = get("?include_agents=1", rev, &delta)
	if !delta.Delta || !slices.Contains(titles(delta.Upserted), "stale") || len(delta.Deleted) != 0 || delta.Counts.Agents != 8 {
		t.Fatalf("delta while resuming: %+v", delta)
	}
	mgr.mu.Lock()
	delete(mgr.resuming, closed)
	mgr.mu.Unlock()
	delta = tasksListDelta{}
	get("?include_agents=1", rev, &delta)
	if !delta.Delta || slices.Contains(titles(delta.Upserted), "stale") || !slices.Equal(delta.Deleted, []int64{stale.ID, overdue.ID}) || delta.Counts.Agents != 6 {
		t.Fatalf("delta after close: %+v", delta)
	}
}
