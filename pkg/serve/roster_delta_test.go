package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

func getWithSinceHeader(t *testing.T, srv *httptest.Server, path, headerName, sinceVal string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Moa-Request", "1")
	req.Header.Set("Accept-Encoding", "gzip")
	if sinceVal != "" {
		req.Header.Set(headerName, sinceVal)
	}
	resp, err := (&http.Client{Transport: &http.Transport{DisableCompression: true}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestSessionRosterIncrementalDelta(t *testing.T) {
	srv, mgr, cancel := newTestServer(t)
	defer cancel()
	if mgr.tasks == nil {
		repo := tasks.New(filepath.Join(t.TempDir(), "tasks.sqlite"))
		t.Cleanup(func() { _ = repo.Close() })
		mgr.tasks = repo
		mgr.questions = newQuestionService(mgr)
	}

	const path = "/api/sessions?include=owners"
	s1, err := mgr.CreateSession(CreateOpts{Title: "untouched-1"})
	if err != nil {
		t.Fatal(err)
	}
	s2, err := mgr.CreateSession(CreateOpts{Title: "mutable-2"})
	if err != nil {
		t.Fatal(err)
	}
	s3, err := mgr.CreateSession(CreateOpts{Title: "deletable-3"})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Cold GET without X-Moa-Sessions-Since returns full []SessionInfo + X-Moa-Sessions-Rev.
	firstResp := getWithSinceHeader(t, srv, path, "X-Moa-Sessions-Since", "")
	firstBody := readMaybeGzipBody(t, firstResp)
	firstResp.Body.Close() //nolint:errcheck
	rev1 := firstResp.Header.Get("X-Moa-Sessions-Rev")
	if firstResp.StatusCode != http.StatusOK || rev1 == "" {
		t.Fatalf("cold GET: status=%d rev=%q, want 200 with X-Moa-Sessions-Rev", firstResp.StatusCode, rev1)
	}
	var fullList []SessionInfo
	if err := json.Unmarshal([]byte(firstBody), &fullList); err != nil {
		t.Fatalf("cold GET must return plain []SessionInfo for backward compatibility: %v", err)
	}
	clientMap := make(map[string]SessionInfo, len(fullList))
	for _, s := range fullList {
		clientMap[s.ID] = s
	}

	// 2. Unchanged delta GET returns empty upserted/deleted with Cache-Control: no-store.
	unchangedResp := getWithSinceHeader(t, srv, path, "X-Moa-Sessions-Since", rev1)
	unchangedBody := readMaybeGzipBody(t, unchangedResp)
	unchangedResp.Body.Close() //nolint:errcheck
	if cc := unchangedResp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("delta Cache-Control = %q, want no-store", cc)
	}
	var d0 struct {
		Delta    bool          `json:"delta"`
		Revision string        `json:"revision"`
		Upserted []SessionInfo `json:"upserted"`
		Deleted  []string      `json:"deleted"`
	}
	if err := json.Unmarshal([]byte(unchangedBody), &d0); err != nil || !d0.Delta {
		t.Fatalf("unchanged delta decode failed: err=%v body=%s", err, unchangedBody)
	}
	if len(d0.Upserted) != 0 || len(d0.Deleted) != 0 || d0.Revision != rev1 {
		t.Fatalf("unchanged delta = %+v, want empty at %q", d0, rev1)
	}

	// 3. Rename s2, delete s3, create s4, and open then answer a question on s1 across revisions.
	if _, err := mgr.SetTitle(s2.ID, "renamed-2"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Delete(s3.ID); err != nil {
		t.Fatal(err)
	}
	s4, err := mgr.CreateSession(CreateOpts{Title: "created-4"})
	if err != nil {
		t.Fatal(err)
	}
	qid := insertOpenQuestion(t, mgr.tasks, s1.ID, askuser.Question{Text: "Proceed?"})

	deltaResp := getWithSinceHeader(t, srv, path, "X-Moa-Sessions-Since", rev1)
	deltaBody := readMaybeGzipBody(t, deltaResp)
	deltaResp.Body.Close() //nolint:errcheck
	var d1 struct {
		Delta    bool          `json:"delta"`
		Revision string        `json:"revision"`
		Upserted []SessionInfo `json:"upserted"`
		Deleted  []string      `json:"deleted"`
	}
	if err := json.Unmarshal([]byte(deltaBody), &d1); err != nil || !d1.Delta {
		t.Fatalf("d1 decode: err=%v body=%s", err, deltaBody)
	}
	if !slices.Equal(d1.Deleted, []string{s3.ID}) {
		t.Fatalf("deleted = %v, want [%s]", d1.Deleted, s3.ID)
	}
	for _, u := range d1.Upserted {
		clientMap[u.ID] = u
	}
	for _, del := range d1.Deleted {
		delete(clientMap, del)
	}
	if !slices.Equal(clientMap[s1.ID].OpenQuestionIDs, []string{qid}) {
		t.Fatalf("s1 OpenQuestionIDs = %v, want [%s]", clientMap[s1.ID].OpenQuestionIDs, qid)
	}
	if clientMap[s2.ID].Title != "renamed-2" || clientMap[s4.ID].Title != "created-4" {
		t.Fatalf("unexpected upserted titles: s2=%q s4=%q", clientMap[s2.ID].Title, clientMap[s4.ID].Title)
	}

	// 4. Dismiss/answer the question on another device, plus 25 intermediate polls by another client:
	// s1's answered question MUST clear (never stay stale) and d1.Revision must NOT be evicted!
	if _, _, err := mgr.tasks.CloseQuestion(context.Background(), s1.ID, qid, tasks.QuestionDismissed, "answered elsewhere"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 25; i++ {
		if _, err := mgr.SetTitle(s2.ID, fmt.Sprintf("renamed-step-%d", i)); err != nil {
			t.Fatal(err)
		}
		other := getWithSinceHeader(t, srv, path, "X-Moa-Sessions-Since", "")
		_ = readMaybeGzipBody(t, other)
		other.Body.Close() //nolint:errcheck
	}

	wakeResp := getWithSinceHeader(t, srv, path, "X-Moa-Sessions-Since", d1.Revision)
	wakeBody := readMaybeGzipBody(t, wakeResp)
	wakeResp.Body.Close() //nolint:errcheck
	var d2 struct {
		Delta    bool          `json:"delta"`
		Revision string        `json:"revision"`
		Upserted []SessionInfo `json:"upserted"`
		Deleted  []string      `json:"deleted"`
	}
	if err := json.Unmarshal([]byte(wakeBody), &d2); err != nil || !d2.Delta {
		t.Fatalf("wake delta after 25 polls failed (evicted?): err=%v body=%s", err, wakeBody)
	}
	// s4 did NOT change since d1.Revision, so s4 must NOT be resent!
	for _, u := range d2.Upserted {
		if u.ID == s4.ID {
			t.Fatalf("unchanged session s4 was unnecessarily resent in delta")
		}
		clientMap[u.ID] = u
	}
	for _, del := range d2.Deleted {
		delete(clientMap, del)
	}
	if len(clientMap[s1.ID].OpenQuestionIDs) != 0 {
		t.Fatalf("stale answered question remained on s1: %v", clientMap[s1.ID].OpenQuestionIDs)
	}

	// Reconstructed clientMap must match a fresh full GET exactly.
	freshResp := getWithSinceHeader(t, srv, path, "X-Moa-Sessions-Since", "")
	freshBody := readMaybeGzipBody(t, freshResp)
	freshResp.Body.Close() //nolint:errcheck
	var freshList []SessionInfo
	if err := json.Unmarshal([]byte(freshBody), &freshList); err != nil {
		t.Fatal(err)
	}
	freshMap := make(map[string]SessionInfo, len(freshList))
	for _, s := range freshList {
		freshMap[s.ID] = s
	}
	if !reflect.DeepEqual(clientMap, freshMap) {
		t.Fatalf("reconstructed map differs from full snapshot:\ngot:  %+v\nwant: %+v", clientMap, freshMap)
	}

	// 5. Foreign serverInstance or variant mismatch falls back to full []SessionInfo array.
	for _, bad := range []string{"foreign-instance:owners:1", strings.Replace(d2.Revision, ":owners:", ":ordinary:", 1)} {
		fbResp := getWithSinceHeader(t, srv, path, "X-Moa-Sessions-Since", bad)
		fbBody := readMaybeGzipBody(t, fbResp)
		fbResp.Body.Close() //nolint:errcheck
		var fbList []SessionInfo
		if err := json.Unmarshal([]byte(fbBody), &fbList); err != nil || len(fbList) != len(freshList) {
			t.Fatalf("fallback for %q: err=%v len=%d, want full list (%d)", bad, err, len(fbList), len(freshList))
		}
	}
}

func TestTasksListIncrementalDelta(t *testing.T) {
	srv, mgr, cancel := newTestServer(t)
	defer cancel()
	if mgr.tasks == nil {
		repo := tasks.New(filepath.Join(t.TempDir(), "tasks.sqlite"))
		t.Cleanup(func() { _ = repo.Close() })
		mgr.tasks = repo
	}
	ctx := context.Background()
	t1, err := mgr.tasks.Create(ctx, tasks.CreateInput{Title: "keep-1", Place: tasks.PlaceBacklog, ProjectKey: "p1"})
	if err != nil {
		t.Fatal(err)
	}
	t2, err := mgr.tasks.Create(ctx, tasks.CreateInput{Title: "edit-2", Place: tasks.PlaceBacklog, ProjectKey: "p1"})
	if err != nil {
		t.Fatal(err)
	}
	t3, err := mgr.tasks.Create(ctx, tasks.CreateInput{Title: "del-3", Place: tasks.PlaceBacklog, ProjectKey: "p1"})
	if err != nil {
		t.Fatal(err)
	}

	const path = "/api/tasks?include_owners=1"
	first := getWithSinceHeader(t, srv, path, "X-Moa-Tasks-Since", "")
	firstBody := readMaybeGzipBody(t, first)
	first.Body.Close() //nolint:errcheck
	syncRev1 := first.Header.Get("X-Moa-Tasks-Rev")
	if first.StatusCode != http.StatusOK || syncRev1 == "" {
		t.Fatalf("cold tasks GET: status=%d rev=%q", first.StatusCode, syncRev1)
	}
	var full tasks.ListResult
	if err := json.Unmarshal([]byte(firstBody), &full); err != nil || len(full.Tasks) != 3 {
		t.Fatalf("cold tasks decode: err=%v len=%d", err, len(full.Tasks))
	}

	newTitle := "edited-2"
	if _, err := mgr.tasks.Update(ctx, t2.ID, t2.Revision, tasks.Patch{Title: &newTitle}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.tasks.Delete(ctx, t3.ID, t3.Revision, ""); err != nil {
		t.Fatal(err)
	}

	deltaResp := getWithSinceHeader(t, srv, path, "X-Moa-Tasks-Since", syncRev1)
	deltaBody := readMaybeGzipBody(t, deltaResp)
	deltaResp.Body.Close() //nolint:errcheck
	var d struct {
		Delta    bool           `json:"delta"`
		SyncRev  string         `json:"sync_rev"`
		Revision int64          `json:"revision"`
		Counts   tasks.Counts   `json:"counts"`
		Upserted []tasks.Record `json:"upserted"`
		Deleted  []int64        `json:"deleted"`
	}
	if err := json.Unmarshal([]byte(deltaBody), &d); err != nil || !d.Delta {
		t.Fatalf("tasks delta decode: err=%v body=%s", err, deltaBody)
	}
	if len(d.Upserted) != 1 || d.Upserted[0].ID != t2.ID || d.Upserted[0].Title != "edited-2" {
		t.Fatalf("tasks upserted = %+v, want only t2 (not untouched t1=%d)", d.Upserted, t1.ID)
	}
	if !slices.Equal(d.Deleted, []int64{t3.ID}) {
		t.Fatalf("tasks deleted = %v, want [%d]", d.Deleted, t3.ID)
	}
}

func TestForYouOpenTaskRequestsEquivalenceAndNoFullScan(t *testing.T) {
	_, mgr, cancel := newTestServer(t)
	defer cancel()
	if mgr.tasks == nil {
		repo := tasks.New(filepath.Join(t.TempDir(), "tasks.sqlite"))
		t.Cleanup(func() { _ = repo.Close() })
		mgr.tasks = repo
	}
	ctx := context.Background()

	// Populate backlog noise, personal note, open agent request, and done agent request.
	for i := 0; i < 40; i++ {
		if _, err := mgr.tasks.Create(ctx, tasks.CreateInput{Title: fmt.Sprintf("backlog-%d", i), Place: tasks.PlaceBacklog, ProjectKey: "moa"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := mgr.tasks.Create(ctx, tasks.CreateInput{Title: "my own note", Place: tasks.PlaceYou}); err != nil {
		t.Fatal(err)
	}
	act := tasks.Actor{SessionID: "abcdef0123456789abcdef01", ProjectKey: "moa", ProjectCWD: "/work/moa"}
	openReq, err := mgr.tasks.AgentAsk(ctx, act, tasks.AgentInput{Title: "Approve DNS record", Description: "Point CNAME to edge"})
	if err != nil {
		t.Fatal(err)
	}
	doneReq, err := mgr.tasks.AgentAsk(ctx, act, tasks.AgentInput{Title: "Old request", Description: "Already handled"})
	if err != nil {
		t.Fatal(err)
	}
	doneStatus := tasks.StatusDone
	if _, err := mgr.tasks.Update(ctx, doneReq.ID, 1, tasks.Patch{Status: &doneStatus}); err != nil {
		t.Fatal(err)
	}

	var fullBareScans atomic.Int32
	hook := func(where string, recs []tasks.Record) {
		fullBareScans.Add(1)
	}
	tasks.AfterBareRead.Store(&hook)
	defer tasks.AfterBareRead.Store(nil)

	items := mgr.ForYou(ctx)
	if n := fullBareScans.Load(); n != 0 {
		t.Fatalf("ForYou triggered %d loadBare scans of the tasks table, want 0", n)
	}
	var reqItems []ForYouItem
	for _, it := range items {
		if it.Kind == "task_request" {
			reqItems = append(reqItems, it)
		}
	}
	if len(reqItems) != 1 || reqItems[0].TaskID != openReq.ID || reqItems[0].Title != "Approve DNS record" || reqItems[0].Project != "moa" {
		t.Fatalf("ForYou task_requests = %+v, want only openReq #%d", reqItems, openReq.ID)
	}
}

func TestSameSessionInfoCoversAllFields(t *testing.T) {
	// Guard fast equality against new fields added to SessionInfo.
	const expectedFields = 53
	if got := reflect.TypeFor[SessionInfo]().NumField(); got != expectedFields {
		t.Fatalf("SessionInfo has %d fields (expected %d): update sameSessionInfo and this count", got, expectedFields)
	}
	base := SessionInfo{ID: "s1", Title: "T", State: StateSaved, CWD: "/w"}
	if !sameSessionInfo(base, base) {
		t.Fatal("sameSessionInfo(base, base) = false")
	}
	withQ := base
	withQ.OpenQuestionIDs = []string{"q1"}
	if sameSessionInfo(base, withQ) {
		t.Fatal("sameSessionInfo missed OpenQuestionIDs change")
	}
}

func TestSetTitleKeepsSavedCache(t *testing.T) {
	ctx := context.Background()
	mgr := newTestManager(t, ctx, newMockProvider(simpleResponseHandler("hello")))
	sess, err := mgr.CreateSession(CreateOpts{Title: "before"})
	if err != nil {
		t.Fatal(err)
	}
	marker := []session.Summary{{ID: "saved-session", Title: "parked"}}
	mgr.savedCache = marker
	mgr.savedCacheAt = time.Now()

	if _, err := mgr.SetTitle(sess.ID, "after"); err != nil {
		t.Fatal(err)
	}

	mgr.savedCacheMu.Lock()
	gotCache := mgr.savedCache
	mgr.savedCacheMu.Unlock()
	if !reflect.DeepEqual(gotCache, marker) {
		t.Fatalf("renaming an active session invalidated savedCache: got %#v, want %#v", gotCache, marker)
	}
	// And mgr.List() + mgr.sessionTitle() reflect the new title from the live session immediately:
	if got := mgr.sessionTitle(sess.ID); got != "after" {
		t.Fatalf("sessionTitle = %q, want after", got)
	}
}


