package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

func firstPaintManager(t *testing.T) (*Manager, *httptest.Server, func(title, cwd, origin string, age time.Duration) *session.Session) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("MOA_CONFIG_DIR", filepath.Join(dir, "config"))
	repo := tasks.New(filepath.Join(dir, "tasks.sqlite"))
	t.Cleanup(func() { _ = repo.Close() })
	prov := newMockProvider(simpleResponseHandler("ok"))
	mgr := startTestManager(t, context.Background(), ManagerConfig{
		ProviderFactory: func(_ core.Model) (core.Provider, error) { return prov, nil },
		DefaultModel:    core.Model{ID: "test-model", Provider: "mock"},
		WorkspaceRoot:   dir,
		MoaCfg:          core.MoaConfig{DisableSandbox: true},
		ConfigLoader:    isolatedTestConfigLoader(t, core.MoaConfig{DisableSandbox: true}),
		SessionBaseDir:  filepath.Join(dir, "sessions"),
		Tasks:           repo,
	})
	srv := httptest.NewServer(NewServer(mgr))
	t.Cleanup(srv.Close)
	now := time.Now().UTC()
	return mgr, srv, func(title, cwd, origin string, age time.Duration) *session.Session {
		if cwd == "" {
			cwd = dir
		}
		st, err := session.NewFileStore(filepath.Join(dir, "sessions"), cwd)
		if err != nil {
			t.Fatal(err)
		}
		s := st.Create()
		s.Title = title
		s.SetRuntimeMetadata("test-model", cwd, "yolo", "medium")
		if origin != "" {
			s.Metadata[session.MetaOrigin] = origin
		}
		s.Updated = now.Add(-age)
		if err := st.SaveKeepingUpdated(s); err != nil {
			t.Fatal(err)
		}
		mgr.invalidateSavedCache()
		return s
	}
}

// Detached or ownerless sessions with origin="owner" are ordinary in the UI and
// must count among the cold-start recents.
func TestFirstPaintRecentSavedMatchesOrdinary(t *testing.T) {
	mgr, srv, save := firstPaintManager(t)
	want := save("detached child", "", "owner", time.Minute)
	for i := 0; i < 14; i++ {
		save(fmt.Sprintf("s%d", i), "", "", time.Duration(i+1)*time.Hour)
	}
	resp := getWithSinceHeader(t, srv, "/api/sessions?include=owners&saved=counts", "X-Moa-Sessions-Since", "")
	defer resp.Body.Close() //nolint:errcheck
	var lite sessionRosterLite
	if err := json.Unmarshal([]byte(readMaybeGzipBody(t, resp)), &lite); err != nil {
		t.Fatal(err)
	}
	_ = mgr
	for _, s := range lite.Sessions {
		if s.ID == want.ID {
			return
		}
	}
	t.Fatal("the most recent ordinary saved session is missing from the cold-start list")
}

// Cold-start short list, `also`, counts, For you (including read 7-day news),
// and deltas all share the single authoritative delta tracker.
func TestFirstPaintSharesSingleDeltaTrackerAndCounts(t *testing.T) {
	mgr, srv, save := firstPaintManager(t)
	ctx := context.Background()
	projA := filepath.Join(mgr.workspaceRoot, "alpha")
	projB := filepath.Join(mgr.workspaceRoot, "beta")
	if err := os.MkdirAll(projA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projB, 0o755); err != nil {
		t.Fatal(err)
	}

	own, err := mgr.CreateOwner(CreateOwnerOpts{Root: projA, Name: "Alpha"})
	if err != nil {
		t.Fatal(err)
	}

	var savedIDs []string
	for i := 0; i < 25; i++ {
		cwd := projB
		origin := ""
		if i%5 == 0 {
			cwd = projA
			origin = "owner"
		}
		s := save(fmt.Sprintf("saved-%d", i), cwd, origin, time.Duration(i+1)*time.Hour)
		savedIDs = append(savedIDs, s.ID)
	}

	// Old saved child with READ news (< 7 days) must still be in the short list
	// so Owner For you › Earlier news shows it even before the full list lands.
	readChild := save("old read news child", projA, "owner", 120*time.Hour)
	pub, err := mgr.tasks.PublishNews(ctx, tasks.NewsInput{
		SessionID: readChild.ID,
		Kind:      tasks.NewsDeployed,
		Title:     "Read news of an old child",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.tasks.ReadNews(ctx, []tasks.NewsAck{{ID: pub.ID, Revision: pub.Revision}}); err != nil {
		t.Fatal(err)
	}

	// Old ordinary saved session with an open task request in For you.
	reqSess := save("old requester", projB, "", 130*time.Hour)
	if _, err := mgr.tasks.AgentAsk(ctx, tasks.Actor{
		SessionID: reqSess.ID, ProjectKey: "beta", ProjectCWD: projB,
	}, tasks.AgentInput{Title: "Need review"}); err != nil {
		t.Fatal(err)
	}

	alsoTarget := savedIDs[len(savedIDs)-1] // old ordinary saved outside the 12 recents
	live, err := mgr.CreateSession(CreateOpts{Title: "live-now", CWD: projB})
	if err != nil {
		t.Fatal(err)
	}

	path := "/api/sessions?include=owners&saved=counts&also=" + alsoTarget
	resp := getWithSinceHeader(t, srv, path, "X-Moa-Sessions-Since", "")
	body := readMaybeGzipBody(t, resp)
	resp.Body.Close() //nolint:errcheck
	rev1 := resp.Header.Get("X-Moa-Sessions-Rev")
	if resp.StatusCode != http.StatusOK || rev1 == "" || strings.Contains(rev1, "-lite") {
		t.Fatalf("status=%d rev=%q, want shared full tracker revision", resp.StatusCode, rev1)
	}
	var lite sessionRosterLite
	if err := json.Unmarshal([]byte(body), &lite); err != nil {
		t.Fatalf("decode lite: %v", err)
	}
	if lite.Revision != rev1 {
		t.Fatalf("lite.Revision=%q != header %q", lite.Revision, rev1)
	}

	got := map[string]bool{}
	for _, s := range lite.Sessions {
		got[s.ID] = true
	}
	for name, id := range map[string]string{
		"live":       live.ID,
		"owner":      own.SessionID,
		"readChild":  readChild.ID,
		"reqSess":    reqSess.ID,
		"alsoTarget": alsoTarget,
	} {
		if !got[id] {
			t.Errorf("short list missing %s (%s)", name, id)
		}
	}

	// Verify exact counts against the full list.
	full := mgr.ListWith(ListOptions{IncludeOwners: true})
	wantTotal, wantAllOrd := 0, 0
	wantByProj := map[string]int{}
	wantOwnerCount := 0
	var wantOwnerLatest time.Time
	for _, info := range full {
		if info.State != StateSaved {
			continue
		}
		if info.Kind != session.KindOwner && info.OwnerID == own.ID {
			wantOwnerCount++
			if info.Updated.After(wantOwnerLatest) {
				wantOwnerLatest = info.Updated
			}
		}
		if isOrdinarySessionInfo(info) {
			wantAllOrd++
			if len(info.OpenQuestionIDs) == 0 && len(info.PendingSecretIDs) == 0 {
				wantTotal++
				wantByProj[sessionProjectKey(info.CWD)]++
			}
		}
	}
	if lite.SavedCounts.Total != wantTotal || lite.SavedCounts.AllOrdinary != wantAllOrd {
		t.Fatalf("counts total/all=%d/%d, want %d/%d", lite.SavedCounts.Total, lite.SavedCounts.AllOrdinary, wantTotal, wantAllOrd)
	}
	if lite.SavedCounts.ByProject[sessionProjectKey(projB)] != wantByProj[sessionProjectKey(projB)] {
		t.Fatalf("by_project=%v, want %v", lite.SavedCounts.ByProject, wantByProj)
	}
	if oc := lite.SavedCounts.ByOwner[own.ID]; oc.Count != wantOwnerCount || !oc.LatestUpdated.Equal(wantOwnerLatest) {
		t.Fatalf("by_owner=%+v, want count=%d latest=%v", oc, wantOwnerCount, wantOwnerLatest)
	}

	// Now delete an old saved session that was NOT in the short list and create a
	// new session: a standard delta poll using rev1 from the short list must
	// report both accurately!
	deletedOld := savedIDs[len(savedIDs)-2]
	if got[deletedOld] {
		t.Fatalf("expected %s to be omitted from short list", deletedOld)
	}
	if err := mgr.Delete(deletedOld); err != nil {
		t.Fatal(err)
	}
	createdAfter, err := mgr.CreateSession(CreateOpts{Title: "created-after", CWD: projB})
	if err != nil {
		t.Fatal(err)
	}

	dResp := getWithSinceHeader(t, srv, "/api/sessions?include=owners", "X-Moa-Sessions-Since", rev1)
	dBody := readMaybeGzipBody(t, dResp)
	dResp.Body.Close() //nolint:errcheck
	var delta sessionRosterDelta
	if err := json.Unmarshal([]byte(dBody), &delta); err != nil || !delta.Delta {
		t.Fatalf("expected delta from short rev %q: err=%v body=%s", rev1, err, dBody)
	}
	foundDel := false
	for _, id := range delta.Deleted {
		if id == deletedOld {
			foundDel = true
		}
	}
	foundAdd := false
	for _, info := range delta.Upserted {
		if info.ID == createdAfter.ID {
			foundAdd = true
		}
	}
	if !foundDel || !foundAdd {
		t.Fatalf("delta from short rev missed delete (%v) or create (%v): %+v", foundDel, foundAdd, delta)
	}
}

func TestFirstPaintConcurrentRace(t *testing.T) {
	mgr, srv, save := firstPaintManager(t)
	var ids []string
	for i := 0; i < 40; i++ {
		ids = append(ids, save(fmt.Sprintf("s%d", i), "", "", time.Duration(i)*time.Hour).ID)
	}
	deletesDone := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			have := map[string]bool{}
			// Boot with short list + also, then gap-fill with full, then poll deltas.
			r0 := getWithSinceHeader(t, srv, "/api/sessions?include=owners&saved=counts&also="+ids[len(ids)-1], "X-Moa-Sessions-Since", "")
			since := r0.Header.Get("X-Moa-Sessions-Rev")
			var lite sessionRosterLite
			_ = json.Unmarshal([]byte(readMaybeGzipBody(t, r0)), &lite)
			r0.Body.Close() //nolint:errcheck
			for _, s := range lite.Sessions {
				have[s.ID] = true
			}
			deleted := map[string]bool{}
			for i := 0; i < 20; i++ {
				if i == 8 && worker%2 == 0 {
					rf := getWithSinceHeader(t, srv, "/api/sessions?include=owners", "X-Moa-Sessions-Since", "")
					var full []SessionInfo
					_ = json.Unmarshal([]byte(readMaybeGzipBody(t, rf)), &full)
					rf.Body.Close() //nolint:errcheck
					for _, s := range full {
						if !have[s.ID] && !deleted[s.ID] {
							have[s.ID] = true
						}
					}
					continue
				}
				rd := getWithSinceHeader(t, srv, "/api/sessions?include=owners", "X-Moa-Sessions-Since", since)
				since = rd.Header.Get("X-Moa-Sessions-Rev")
				var d sessionRosterDelta
				_ = json.Unmarshal([]byte(readMaybeGzipBody(t, rd)), &d)
				rd.Body.Close() //nolint:errcheck
				for _, s := range d.Upserted {
					delete(deleted, s.ID)
					have[s.ID] = true
				}
				for _, id := range d.Deleted {
					deleted[id] = true
					delete(have, id)
				}
			}
			// Final full gap-fill if worker didn't run it mid-stream, then wait for
			// concurrent deletions to finish before the final settled delta check.
			if worker%2 == 1 {
				rf := getWithSinceHeader(t, srv, "/api/sessions?include=owners", "X-Moa-Sessions-Since", "")
				var full []SessionInfo
				_ = json.Unmarshal([]byte(readMaybeGzipBody(t, rf)), &full)
				rf.Body.Close() //nolint:errcheck
				for _, s := range full {
					if !have[s.ID] && !deleted[s.ID] {
						have[s.ID] = true
					}
				}
			}
			<-deletesDone
			rd := getWithSinceHeader(t, srv, "/api/sessions?include=owners", "X-Moa-Sessions-Since", since)
			var d sessionRosterDelta
			_ = json.Unmarshal([]byte(readMaybeGzipBody(t, rd)), &d)
			rd.Body.Close() //nolint:errcheck
			for _, s := range d.Upserted {
				have[s.ID] = true
			}
			for _, id := range d.Deleted {
				delete(have, id)
			}
			for _, id := range ids[30:35] {
				if have[id] {
					t.Errorf("worker %d still lists deleted %s", worker, id)
				}
			}
			if !have[ids[0]] || !have[ids[39]] {
				t.Errorf("worker %d missing surviving sessions (0=%v, 39=%v)", worker, have[ids[0]], have[ids[39]])
			}
		}(w)
	}
	for _, id := range ids[30:35] {
		if err := mgr.Delete(id); err != nil {
			t.Error(err)
		}
	}
	close(deletesDone)
	wg.Wait()
}
