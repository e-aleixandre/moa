package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/core"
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

func TestTasksDeltaCarriesScheduledLastRunTransitions(t *testing.T) {
	repo := tasks.New(filepath.Join(t.TempDir(), "tasks.sqlite"))
	t.Cleanup(func() { _ = repo.Close() })
	mgr := &Manager{serverInstance: "inst", tasks: repo}
	srv := httptest.NewServer(handleListTasks(mgr))
	defer srv.Close()
	ctx := context.Background()
	control, err := mgr.tasks.Create(ctx, tasks.CreateInput{Title: "untouched", Place: tasks.PlaceBacklog, ProjectKey: "p1"})
	if err != nil {
		t.Fatal(err)
	}
	dueMs := time.Now().Add(1 * time.Hour).UnixMilli()
	const sessA = "abcdef0123456789abcdef01"
	const sessB = "abcdef0123456789abcdef02"
	mkOnce := func(title, sid, savedPolicy string) tasks.Record {
		rec, err := mgr.tasks.Create(ctx, tasks.CreateInput{
			Title:      title,
			Place:      tasks.PlaceYou,
			ProjectKey: "p1",
			ProjectCWD: "/work/p1",
			Schedule: &tasks.ScheduleDef{
				When:     tasks.When{Kind: tasks.WhenOnce, At: dueMs},
				TZ:       "UTC",
				Target:   tasks.Target{Kind: tasks.TargetSession, ID: sid},
				Delivery: tasks.Delivery{Busy: tasks.BusyWait, Saved: savedPolicy, Late: tasks.LateRun},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	tRun := mkOnce("once-run", sessA, tasks.DeliverHold)
	tHeld := mkOnce("once-held", sessB, tasks.DeliverHold)

	const path = "/api/tasks?include_owners=1"
	first := getWithSinceHeader(t, srv, path, "X-Moa-Tasks-Since", "")
	_ = readMaybeGzipBody(t, first)
	first.Body.Close() //nolint:errcheck
	rev1 := first.Header.Get("X-Moa-Tasks-Rev")
	if rev1 == "" {
		t.Fatal("missing initial X-Moa-Tasks-Rev")
	}

	readDelta := func(since string) (string, map[int64]tasks.Record) {
		t.Helper()
		resp := getWithSinceHeader(t, srv, path, "X-Moa-Tasks-Since", since)
		body := readMaybeGzipBody(t, resp)
		resp.Body.Close() //nolint:errcheck
		var d struct {
			Delta    bool           `json:"delta"`
			SyncRev  string         `json:"sync_rev"`
			Upserted []tasks.Record `json:"upserted"`
		}
		if err := json.Unmarshal([]byte(body), &d); err != nil || !d.Delta {
			t.Fatalf("delta decode since %q: err=%v body=%s", since, err, body)
		}
		got := make(map[int64]tasks.Record, len(d.Upserted))
		for _, r := range d.Upserted {
			if r.ID == control.ID {
				t.Fatalf("untouched control task #%d unexpectedly resent in delta", control.ID)
			}
			got[r.ID] = r
		}
		return d.SyncRev, got
	}

	// 1. Trigger and assign tRun to sessA (not yet admitted -> Waiting to start):
	occRun, err := mgr.tasks.RunNow(ctx, tRun.ID, tRun.Revision, tRun.Next)
	if err != nil {
		t.Fatal(err)
	}
	assignedRun, err := mgr.tasks.AssignOccurrence(ctx, occRun.ID, tasks.Destination{SessionID: sessA, ProjectKey: "p1", ProjectCWD: "/work/p1"})
	if err != nil {
		t.Fatal(err)
	}
	rev2, up2 := readDelta(rev1)
	if last := up2[tRun.ID].RunStats.Last; last == nil || last.State != tasks.OccAssigned || last.SessionID != sessA || last.AdmittedAt != 0 || last.Withdrawn {
		t.Fatalf("after assign delta last = %+v, want assigned to %s without admission", last, sessA)
	}

	// 2. Admit notice into sessA (AdmittedAt > 0 -> Running while sessA runs):
	if ok, err := mgr.tasks.SetNoticeState(ctx, assignedRun.NoticeID, tasks.NoticeChange{
		From: []string{tasks.NoticePending, tasks.NoticeHeld}, State: tasks.NoticeSent, Admitted: true,
	}); err != nil || !ok {
		t.Fatalf("SetNoticeState admitted: ok=%v err=%v", ok, err)
	}
	rev3, up3 := readDelta(rev2)
	if last := up3[tRun.ID].RunStats.Last; last == nil || last.SessionID != sessA || last.AdmittedAt == 0 || last.Withdrawn {
		t.Fatalf("after admission delta last = %+v, want AdmittedAt > 0", last)
	}

	// 3. Assign tHeld, then complete and reopen its child (Withdrawn == true -> history):
	occHeld, err := mgr.tasks.RunNow(ctx, tHeld.ID, tHeld.Revision, tHeld.Next)
	if err != nil {
		t.Fatal(err)
	}
	assignedHeld, err := mgr.tasks.AssignOccurrence(ctx, occHeld.ID, tasks.Destination{SessionID: sessB, ProjectKey: "p1", ProjectCWD: "/work/p1"})
	if err != nil {
		t.Fatal(err)
	}
	rev4, up4 := readDelta(rev3)
	if last := up4[tHeld.ID].RunStats.Last; last == nil || last.Withdrawn {
		t.Fatalf("held before withdraw delta last = %+v", last)
	}
	for _, st := range []string{tasks.StatusDone, tasks.StatusPending} {
		child, err := mgr.tasks.Get(ctx, assignedHeld.ChildTaskID)
		if err != nil {
			t.Fatal(err)
		}
		s := st
		if _, err := mgr.tasks.Update(ctx, child.ID, child.Revision, tasks.Patch{Status: &s}); err != nil {
			t.Fatal(err)
		}
	}
	_, up5 := readDelta(rev4)
	if last := up5[tHeld.ID].RunStats.Last; last == nil || !last.Withdrawn || last.AdmittedAt != 0 {
		t.Fatalf("after withdrawn delivery delta last = %+v, want Withdrawn=true", last)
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

func TestRVReusedRevision(t *testing.T) {
	m := &Manager{serverInstance: "i"}
	list := []tasks.Record{{ID: 1, Title: "a0"}, {ID: 2, Title: "b0"}}
	get := func(since string) (string, []tasks.Record, bool) {
		_, rev, up, _, d, _ := m.tasksListTracker("main").observe(context.Background(), since, func() ([]tasks.Record, error) {
			return append([]tasks.Record(nil), list...), nil
		})
		return rev, up, d
	}
	get("")
	list[0].Title = "a1"
	rev, _, _ := get("") // phone sleeps holding rev 2
	list[1].Title = "b1" // changes while it sleeps
	for i := 0; i < 16; i++ {
		m.tasksListTracker(fmt.Sprint("p", i))
	}
	get("") // another client, tracker reborn at 1
	for i := 0; i < 2; i++ {
		list[0].Title = fmt.Sprint("a", i+2)
		get("")
	}
	r, up, delta := get(rev)
	t.Logf("phone since=%s -> rev=%s delta=%v upserted=%v", rev, r, delta, up)
	if delta && len(up) != 2 {
		t.Fatal("incomplete delta: task 2 (b1) never reaches the phone")
	}
}

func TestTasksProjectFilterSkipsDelta(t *testing.T) {
	srv, mgr, cancel := newTestServer(t)
	defer cancel()
	if mgr.tasks == nil {
		repo := tasks.New(filepath.Join(t.TempDir(), "tasks.sqlite"))
		t.Cleanup(func() { _ = repo.Close() })
		mgr.tasks = repo
	}
	ctx := context.Background()
	if _, err := mgr.tasks.Create(ctx, tasks.CreateInput{Title: "p1-task", Place: tasks.PlaceBacklog, ProjectKey: "p1"}); err != nil {
		t.Fatal(err)
	}
	first := getWithSinceHeader(t, srv, "/api/tasks?project=p1&include_owners=1", "X-Moa-Tasks-Since", "")
	_ = readMaybeGzipBody(t, first)
	first.Body.Close() //nolint:errcheck
	if rev := first.Header.Get("X-Moa-Tasks-Rev"); rev != "" {
		t.Fatalf("filtered /api/tasks?project=p1 emitted X-Moa-Tasks-Rev=%q, want none", rev)
	}
	mgr.deltaTrackersMu.Lock()
	nTrackers := len(mgr.taskTrackers)
	mgr.deltaTrackersMu.Unlock()
	if nTrackers != 0 {
		t.Fatalf("filtered /api/tasks?project=p1 allocated %d delta trackers, want 0", nTrackers)
	}
}

func TestDeltaTrackerTombstonePruning(t *testing.T) {
	ctx := context.Background()
	tr := newDeltaTracker("inst:", func(v int) int { return v }, func(a, b int) bool { return a == b })
	const total = maxDeltaTombstones + 200
	items := make([]int, total)
	for i := range items {
		items[i] = i + 1
	}
	_, rev1, _, _, _, err := tr.observe(ctx, "", func() ([]int, error) {
		return slices.Clone(items), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Delete > maxDeltaTombstones in a single revision: tombstones must be pruned
	// AND clients already at rev2 must STILL get deltas (minRev must not exceed rev).
	items = items[maxDeltaTombstones+50:]
	_, rev2, _, _, _, err := tr.observe(ctx, "", func() ([]int, error) {
		return slices.Clone(items), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.deleted) > maxDeltaTombstones/2 {
		t.Fatalf("len(deleted) after single-batch prune = %d, want <= %d", len(tr.deleted), maxDeltaTombstones/2)
	}
	// Old client at rev1 (before pruned tombstones) must fall back to full list:
	full, _, _, _, isDelta, err := tr.observe(ctx, rev1, func() ([]int, error) {
		return slices.Clone(items), nil
	})
	if err != nil || isDelta || !slices.Equal(full, items) {
		t.Fatalf("stale rev1 after prune: isDelta=%v len(full)=%d err=%v, want full fallback", isDelta, len(full), err)
	}
	// Client at rev2 must still receive delta=true (not get stuck in full snapshots):
	_, _, up, del, isDelta, err := tr.observe(ctx, rev2, func() ([]int, error) {
		return slices.Clone(items), nil
	})
	if err != nil || !isDelta || len(up) != 0 || len(del) != 0 {
		t.Fatalf("current rev2 after prune: isDelta=%v up=%v del=%v err=%v, want empty delta", isDelta, up, del, err)
	}

	// Also verify gradual deletions across many revisions: clients >= minRev still receive exact deltas.
	tr2 := newDeltaTracker("inst:", func(v int) int { return v }, func(a, b int) bool { return a == b })
	grad := make([]int, maxDeltaTombstones+20)
	for i := range grad {
		grad[i] = i + 1
	}
	_, oldRev, _, _, _, _ := tr2.observe(ctx, "", func() ([]int, error) { return slices.Clone(grad), nil })
	var recentRev string
	var recentExpected []int
	for i := 0; i < maxDeltaTombstones+5; i++ {
		removed := grad[0]
		grad = grad[1:]
		_, rev, _, _, _, _ := tr2.observe(ctx, "", func() ([]int, error) { return slices.Clone(grad), nil })
		if i == maxDeltaTombstones-10 {
			recentRev = rev
		} else if recentRev != "" {
			recentExpected = append(recentExpected, removed)
		}
	}
	if len(tr2.deleted) != maxDeltaTombstones/2+4 {
		t.Fatalf("gradual prune len(deleted) = %d, want %d", len(tr2.deleted), maxDeltaTombstones/2+4)
	}
	_, _, _, _, oldIsDelta, _ := tr2.observe(ctx, oldRev, func() ([]int, error) { return slices.Clone(grad), nil })
	if oldIsDelta {
		t.Fatalf("oldRev=%s before minRev should fall back to full list", oldRev)
	}
	_, _, _, recentDel, recentIsDelta, _ := tr2.observe(ctx, recentRev, func() ([]int, error) { return slices.Clone(grad), nil })
	if !recentIsDelta || !slices.Equal(recentDel, recentExpected) {
		t.Fatalf("recentRev delta=%v deleted=%v, want true %v", recentIsDelta, recentDel, recentExpected)
	}
}

func TestObserveSkipsBuildWhenContextCanceled(t *testing.T) {
	tr := newDeltaTracker("inst:", func(v int) int { return v }, func(a, b int) bool { return a == b })
	started := make(chan struct{})
	release := make(chan struct{})
	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		_, _, _, _, _, _ = tr.observe(context.Background(), "", func() ([]int, error) {
			close(started)
			<-release
			return []int{1}, nil
		})
	}()
	<-started

	ctx, cancel := context.WithCancel(context.Background())
	var cancelledBuilds atomic.Int32
	done2 := make(chan error, 1)
	go func() {
		_, _, _, _, _, err := tr.observe(ctx, "", func() ([]int, error) {
			cancelledBuilds.Add(1)
			return []int{1, 2}, nil
		})
		done2 <- err
	}()
	// Let goroutine 2 queue on d.mu.Lock(), then cancel its context before releasing goroutine 1.
	time.Sleep(15 * time.Millisecond)
	cancel()
	close(release)
	<-done1
	if err := <-done2; err == nil {
		t.Fatal("observe with canceled context returned nil error, want context.Canceled")
	}
	if n := cancelledBuilds.Load(); n != 0 {
		t.Fatalf("canceled observe called build() %d times, want 0", n)
	}
}

func TestRVEveryField(t *testing.T) {
	base := SessionInfo{ID: "s", State: StateSaved}
	rt := reflect.TypeFor[SessionInfo]()
	for i := 0; i < rt.NumField(); i++ {
		x := base
		f := reflect.ValueOf(&x).Elem().Field(i)
		if !f.CanSet() {
			continue
		}
		switch f.Kind() {
		case reflect.Bool:
			f.SetBool(!f.Bool())
		case reflect.String:
			f.SetString("zz")
		case reflect.Int:
			f.SetInt(9)
		case reflect.Uint64:
			f.SetUint(9)
		case reflect.Float64:
			f.SetFloat(9)
		case reflect.Pointer:
			f.Set(reflect.New(f.Type().Elem()))
		case reflect.Slice:
			f.Set(reflect.MakeSlice(f.Type(), 1, 1))
		case reflect.Struct:
			if f.Type() == reflect.TypeFor[time.Time]() {
				f.Set(reflect.ValueOf(time.Now()))
			} else {
				x.ProviderExecution = core.ProviderExecution{}
				f.Field(0).Set(func() reflect.Value {
					if f.Field(0).Kind() == reflect.Pointer {
						return reflect.New(f.Field(0).Type().Elem())
					}
					v := reflect.New(f.Field(0).Type()).Elem()
					if v.Kind() == reflect.String {
						v.SetString("q")
					}
					return v
				}())
			}
		}
		if sameSessionInfo(base, x) {
			t.Errorf("%s not compared", rt.Field(i).Name)
		}
	}
}

func benchInfos() ([]SessionInfo, []SessionInfo) {
	a := make([]SessionInfo, 5400)
	for i := range a {
		a[i] = SessionInfo{ID: fmt.Sprintf("0123456789abcdef%08d", i), Title: "Some ordinary conversation title", State: StateSaved, CWD: "/home/x/dev/project", Model: "claude-opus-5-5", OwnerID: "owner", OwnerName: "Moa", Created: time.Now(), Updated: time.Now(), ServerInstance: "inst"}
	}
	return a, append([]SessionInfo(nil), a...)
}

func BenchmarkRVFast(b *testing.B) {
	x, y := benchInfos()
	for b.Loop() {
		for i := range x {
			if !sameSessionInfo(x[i], y[i]) {
				b.Fatal()
			}
		}
	}
}

func BenchmarkRVDeepEqual(b *testing.B) {
	x, y := benchInfos()
	for b.Loop() {
		for i := range x {
			if !reflect.DeepEqual(x[i], y[i]) {
				b.Fatal()
			}
		}
	}
}

func TestSessionRosterLiteSavedCountsAndDeltas(t *testing.T) {
	dir := t.TempDir()
	projA := filepath.Join(dir, "proj-a")
	projB := filepath.Join(dir, "proj-b")
	if err := os.MkdirAll(projA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projB, 0o755); err != nil {
		t.Fatal(err)
	}
	sessionBase := filepath.Join(dir, "sessions")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	prov := newMockProvider(simpleResponseHandler("ok"))
	repo := tasks.New(filepath.Join(dir, "tasks.sqlite"))
	t.Cleanup(func() { _ = repo.Close() })

	mgr := startTestManager(t, ctx, ManagerConfig{
		ProviderFactory: func(_ core.Model) (core.Provider, error) { return prov, nil },
		DefaultModel:    core.Model{ID: "test-model", Provider: "mock"},
		WorkspaceRoot:   projA,
		MoaCfg:          core.MoaConfig{DisableSandbox: true},
		ConfigLoader:    isolatedTestConfigLoader(t, core.MoaConfig{DisableSandbox: true}),
		SessionBaseDir:  sessionBase,
		Tasks:           repo,
	})
	srv := httptest.NewServer(NewServer(mgr))
	defer srv.Close()

	storeA, err := session.NewFileStore(sessionBase, projA)
	if err != nil {
		t.Fatal(err)
	}
	storeB, err := session.NewFileStore(sessionBase, projB)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	saveOnDisk := func(st *session.FileStore, cwd, title, kind, origin string, updated time.Time) *session.Session {
		s := st.Create()
		s.Title = title
		s.SetRuntimeMetadata("test-model", cwd, "yolo", "medium")
		if kind != "" {
			s.Metadata[session.MetaKind] = kind
		}
		if origin != "" {
			s.Metadata[session.MetaOrigin] = origin
		}
		s.Created = updated.Add(-time.Hour)
		s.Updated = updated
		if err := st.SaveKeepingUpdated(s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	// 1 closed owner conversation + 20 user-origin saved sessions (only 12 recent should enter lite)
	closedOwner := saveOnDisk(storeA, projA, "Closed Owner A", session.KindOwner, "", now.Add(-100*time.Hour))
	var savedOrdinary []*session.Session
	for i := 0; i < 20; i++ {
		st, cwd := storeA, projA
		if i%2 == 1 {
			st, cwd = storeB, projB
		}
		s := saveOnDisk(st, cwd, fmt.Sprintf("saved-%02d", i), "", "", now.Add(-time.Duration(i+1)*time.Hour))
		savedOrdinary = append(savedOrdinary, s)
	}
	// Old saved session with an open question, one with unseen=true, and one referenced by News:
	savedAsking := saveOnDisk(storeA, projA, "saved-asking", "", "", now.Add(-80*time.Hour))
	insertOpenQuestion(t, repo, savedAsking.ID, askuser.Question{Text: "Approve?"})

	savedUnseen := saveOnDisk(storeB, projB, "saved-unseen", "", "", now.Add(-85*time.Hour))
	mgr.unseenMu.Lock()
	if mgr.unseen == nil {
		mgr.unseen = make(map[string]bool)
	}
	mgr.unseen[savedUnseen.ID] = true
	mgr.unseenMu.Unlock()

	savedNews := saveOnDisk(storeA, projA, "saved-news", "", "", now.Add(-90*time.Hour))
	if _, err := repo.PublishNews(ctx, tasks.NewsInput{
		SessionID: savedNews.ID, Key: "k1", Kind: "done", Title: "News item", Body: "body", Origin: "m:t",
	}); err != nil {
		t.Fatal(err)
	}

	// Active session whose Updated timestamp is older than the 12 recent saved sessions:
	openOld, err := mgr.CreateSession(CreateOpts{Title: "open-old", CWD: projA})
	if err != nil {
		t.Fatal(err)
	}
	openOld.mu.Lock()
	openOld.Updated = now.Add(-72 * time.Hour)
	openOld.mu.Unlock()
	mgr.invalidateSavedCache()

	// 1. Cold lite GET: omits bulk parked saved sessions, keeps active + closed owner + 12 recent + asking + unseen + news, and reports exact counts.
	const litePath = "/api/sessions?include=owners&saved=counts"
	r1 := getWithSinceHeader(t, srv, litePath, "X-Moa-Sessions-Since", "")
	b1 := readMaybeGzipBody(t, r1)
	r1.Body.Close() //nolint:errcheck
	rev1 := r1.Header.Get("X-Moa-Sessions-Rev")
	if r1.StatusCode != http.StatusOK || !strings.Contains(rev1, ":owners-lite:") {
		t.Fatalf("cold lite status=%d rev=%q", r1.StatusCode, rev1)
	}
	var lite sessionRosterLite
	if err := json.Unmarshal([]byte(b1), &lite); err != nil {
		t.Fatalf("unmarshal lite: %v\nbody=%s", err, b1)
	}
	gotIDs := make(map[string]SessionInfo, len(lite.Sessions))
	for _, s := range lite.Sessions {
		gotIDs[s.ID] = s
	}
	for _, must := range []string{openOld.ID, closedOwner.ID, savedAsking.ID, savedUnseen.ID, savedNews.ID, savedOrdinary[0].ID} {
		if _, ok := gotIDs[must]; !ok {
			t.Fatalf("lite response missing required session %s", must)
		}
	}
	// Old parked saved sessions beyond top-12 limit must be omitted!
	for _, omitted := range []*session.Session{savedOrdinary[15], savedOrdinary[18], savedOrdinary[19]} {
		if _, ok := gotIDs[omitted.ID]; ok {
			t.Fatalf("lite response included parked old saved session %s (%s)", omitted.ID, omitted.Title)
		}
	}
	// Total ordinary saved: 20 savedOrdinary + savedAsking + savedUnseen + savedNews = 23 AllOrdinary;
	// savedAsking waits on user, so Total parked saved = 22 (11 in projA: 10 even + savedNews; 11 in projB: 10 odd + savedUnseen).
	if lite.SavedCounts.AllOrdinary != 23 || lite.SavedCounts.Total != 22 {
		t.Fatalf("SavedCounts = %+v, want Total=22 AllOrdinary=23", lite.SavedCounts)
	}
	if lite.SavedCounts.ByProject[projA] != 11 || lite.SavedCounts.ByProject[projB] != 11 {
		t.Fatalf("ByProject = %+v, want projA=11 projB=11", lite.SavedCounts.ByProject)
	}

	// 2. Closing openOld (whose Updated is 72h old) MUST emit openOld in upserted as StateSaved (NEVER in deleted!) and increment SavedCounts.Total!
	if err := mgr.CloseSession(openOld.ID); err != nil {
		t.Fatal(err)
	}
	r2 := getWithSinceHeader(t, srv, litePath, "X-Moa-Sessions-Since", rev1)
	b2 := readMaybeGzipBody(t, r2)
	r2.Body.Close() //nolint:errcheck
	var d2 sessionRosterDelta
	if err := json.Unmarshal([]byte(b2), &d2); err != nil || !d2.Delta || d2.SavedCounts == nil {
		t.Fatalf("d2 decode: err=%v body=%s", err, b2)
	}
	if slices.Contains(d2.Deleted, openOld.ID) {
		t.Fatalf("closing openOld emitted it in deleted=%v instead of upserted as saved", d2.Deleted)
	}
	var closedInfo *SessionInfo
	for i := range d2.Upserted {
		if d2.Upserted[i].ID == openOld.ID {
			closedInfo = &d2.Upserted[i]
		}
	}
	if closedInfo == nil || closedInfo.State != StateSaved {
		t.Fatalf("openOld in upserted = %+v, want StateSaved", closedInfo)
	}
	if d2.SavedCounts.Total != 23 {
		t.Fatalf("SavedCounts.Total after close = %d, want 23", d2.SavedCounts.Total)
	}

	// 3. Reopening an omitted old saved session (savedOrdinary[18]) emits it in upserted as StateIdle and decrements SavedCounts.Total!
	reopenedID := savedOrdinary[18].ID
	resResp := apiReq(t, srv, http.MethodPost, "/api/sessions/"+reopenedID+"/resume", "")
	resResp.Body.Close() //nolint:errcheck
	if resResp.StatusCode != http.StatusOK {
		t.Fatalf("resume status=%d", resResp.StatusCode)
	}
	r3 := getWithSinceHeader(t, srv, litePath, "X-Moa-Sessions-Since", d2.Revision)
	b3 := readMaybeGzipBody(t, r3)
	r3.Body.Close() //nolint:errcheck
	var d3 sessionRosterDelta
	if err := json.Unmarshal([]byte(b3), &d3); err != nil || !d3.Delta || d3.SavedCounts == nil {
		t.Fatalf("d3 decode: err=%v body=%s", err, b3)
	}
	var reopenedInfo *SessionInfo
	for i := range d3.Upserted {
		if d3.Upserted[i].ID == reopenedID {
			reopenedInfo = &d3.Upserted[i]
		}
	}
	if reopenedInfo == nil || reopenedInfo.State != StateIdle {
		t.Fatalf("reopened omitted session in upserted = %+v, want StateIdle", reopenedInfo)
	}
	if d3.SavedCounts.Total != 22 {
		t.Fatalf("SavedCounts.Total after reopen = %d, want 22", d3.SavedCounts.Total)
	}

	// 4. Deleting another omitted old saved session (savedOrdinary[19]) emits its ID in deleted and decrements SavedCounts.Total!
	deletedOmittedID := savedOrdinary[19].ID
	if err := mgr.Delete(deletedOmittedID); err != nil {
		t.Fatal(err)
	}
	r4 := getWithSinceHeader(t, srv, litePath, "X-Moa-Sessions-Since", d3.Revision)
	b4 := readMaybeGzipBody(t, r4)
	r4.Body.Close() //nolint:errcheck
	var d4 sessionRosterDelta
	if err := json.Unmarshal([]byte(b4), &d4); err != nil || !d4.Delta || d4.SavedCounts == nil {
		t.Fatalf("d4 decode: err=%v body=%s", err, b4)
	}
	if !slices.Contains(d4.Deleted, deletedOmittedID) {
		t.Fatalf("deleting omitted saved session %s did not emit it in deleted=%v", deletedOmittedID, d4.Deleted)
	}
	if d4.SavedCounts.Total != 21 {
		t.Fatalf("SavedCounts.Total after delete = %d, want 21", d4.SavedCounts.Total)
	}

	// 5. Legacy full GET /api/sessions?include=owners remains a plain []SessionInfo array with all 24 remaining sessions.
	rFull := getWithSinceHeader(t, srv, "/api/sessions?include=owners", "X-Moa-Sessions-Since", d4.Revision)
	bFull := readMaybeGzipBody(t, rFull)
	rFull.Body.Close() //nolint:errcheck
	var fullArr []SessionInfo
	if err := json.Unmarshal([]byte(bFull), &fullArr); err != nil || len(fullArr) != 24 {
		t.Fatalf("full endpoint with lite revision header must fall back to full []SessionInfo (24), got err=%v len=%d", err, len(fullArr))
	}
}

func TestGetSessionAndListByIDsResolveSavedSessions(t *testing.T) {
	dir := t.TempDir()
	sessionBase := filepath.Join(dir, "sessions")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	prov := newMockProvider(simpleResponseHandler("ok"))
	repo := tasks.New(filepath.Join(dir, "tasks.sqlite"))
	t.Cleanup(func() { _ = repo.Close() })

	mgr := startTestManager(t, ctx, ManagerConfig{
		ProviderFactory: func(_ core.Model) (core.Provider, error) { return prov, nil },
		DefaultModel:    core.Model{ID: "test-model", Provider: "mock"},
		WorkspaceRoot:   dir,
		MoaCfg:          core.MoaConfig{DisableSandbox: true},
		ConfigLoader:    isolatedTestConfigLoader(t, core.MoaConfig{DisableSandbox: true}),
		SessionBaseDir:  sessionBase,
		Tasks:           repo,
	})
	srv := httptest.NewServer(NewServer(mgr))
	defer srv.Close()

	st, err := session.NewFileStore(sessionBase, dir)
	if err != nil {
		t.Fatal(err)
	}
	saved := st.Create()
	saved.Title = "deep-linked-saved"
	saved.SetRuntimeMetadata("test-model", dir, "yolo", "medium")
	if err := st.Save(saved); err != nil {
		t.Fatal(err)
	}
	qid := insertOpenQuestion(t, repo, saved.ID, askuser.Question{Text: "Question on saved?"})
	active, err := mgr.CreateSession(CreateOpts{Title: "live-one", CWD: dir})
	if err != nil {
		t.Fatal(err)
	}

	// GET /api/sessions/{id} only resolves active loaded sessions (404 for saved or unknown):
	mgr.invalidateSavedCache()
	respSaved404 := apiReq(t, srv, http.MethodGet, "/api/sessions/"+saved.ID, "")
	respSaved404.Body.Close() //nolint:errcheck
	if respSaved404.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /api/sessions/{saved} status = %d, want 404", respSaved404.StatusCode)
	}
	resp404 := apiReq(t, srv, http.MethodGet, "/api/sessions/does-not-exist-0000", "")
	resp404.Body.Close() //nolint:errcheck
	if resp404.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /api/sessions/missing status = %d, want 404", resp404.StatusCode)
	}

	// Single-id ?ids= with cold savedCache == nil (FindSessionSummaryReadOnly fast path):
	respCold := apiReq(t, srv, http.MethodGet, "/api/sessions?include=owners&ids="+saved.ID, "")
	defer respCold.Body.Close() //nolint:errcheck
	if respCold.StatusCode != http.StatusOK {
		t.Fatalf("cold GET /api/sessions?ids={saved} status = %d, want 200", respCold.StatusCode)
	}
	var gotCold []SessionInfo
	if err := json.NewDecoder(respCold.Body).Decode(&gotCold); err != nil || len(gotCold) != 1 {
		t.Fatalf("cold ?ids= len=%d err=%v, want 1", len(gotCold), err)
	}
	if gotCold[0].ID != saved.ID || gotCold[0].State != StateSaved || gotCold[0].Title != "deep-linked-saved" || !slices.Equal(gotCold[0].OpenQuestionIDs, []string{qid}) {
		t.Fatalf("cold ?ids= got %+v", gotCold[0])
	}

	// Batch ?ids= resolves both active and saved (with warm savedCache too) and ignores unknown IDs:
	_ = mgr.cachedSavedSessions()
	respBatch := apiReq(t, srv, http.MethodGet, "/api/sessions?include=owners&ids="+saved.ID+","+active.ID+",missing-id", "")
	defer respBatch.Body.Close() //nolint:errcheck
	if respBatch.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/sessions?ids=... status = %d", respBatch.StatusCode)
	}
	var batch []SessionInfo
	if err := json.NewDecoder(respBatch.Body).Decode(&batch); err != nil || len(batch) != 2 {
		t.Fatalf("batch len=%d err=%v, want 2", len(batch), err)
	}
}

func newLiteRosterTestFixture(t *testing.T) (*Manager, *httptest.Server, func(title, origin string, age time.Duration) *session.Session) {
	t.Helper()
	dir := t.TempDir()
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
	st, err := session.NewFileStore(filepath.Join(dir, "sessions"), dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	return mgr, srv, func(title, origin string, age time.Duration) *session.Session {
		s := st.Create()
		s.Title = title
		s.SetRuntimeMetadata("test-model", dir, "yolo", "medium")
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

func TestSessionRosterLiteRecentSavedIncludesOwnerlessOrdinarySessions(t *testing.T) {
	mgr, _, save := newLiteRosterTestFixture(t)
	want := save("detached child", "owner", time.Minute)
	for i := 0; i < 14; i++ {
		save(fmt.Sprintf("s%d", i), "", time.Duration(i+1)*time.Hour)
	}
	list, _ := mgr.ListLiteWith(context.Background(), ListOptions{IncludeOwners: true}, nil)
	for _, s := range list {
		if s.ID == want.ID {
			return
		}
	}
	t.Fatal("the most recent ordinary saved session is missing from the cold-start list")
}

func TestSessionRosterLiteKeepIDPreventsFalseDeletionWhenPushedOutOfRecents(t *testing.T) {
	mgr, srv, save := newLiteRosterTestFixture(t)
	old := save("held by the client", "", 100*time.Hour)
	path := "/api/sessions?include=owners&saved=counts"
	r := getWithSinceHeader(t, srv, path, "X-Moa-Sessions-Since", "")
	r.Body.Close() //nolint:errcheck
	for i := 0; i < 15; i++ {
		save(fmt.Sprintf("newer %d", i), "", time.Duration(i)*time.Hour)
	}
	mgr.invalidateSavedCache()
	r = getWithSinceHeader(t, srv, path, "X-Moa-Sessions-Since", r.Header.Get("X-Moa-Sessions-Rev"))
	defer r.Body.Close() //nolint:errcheck
	var d sessionRosterDelta
	if err := json.Unmarshal([]byte(readMaybeGzipBody(t, r)), &d); err != nil || !d.Delta {
		t.Fatal(err, d)
	}
	if slices.Contains(d.Deleted, old.ID) {
		t.Fatal("a saved session that exists was announced as deleted")
	}
}

func TestListByIDsMatchesListWithProjectionAndRejectsTraversal(t *testing.T) {
	mgr, _, save := newLiteRosterTestFixture(t)
	var ids []string
	for i := 0; i < 20; i++ {
		ids = append(ids, save(fmt.Sprintf("s%d", i), "", time.Duration(i)*time.Hour).ID)
	}
	live, err := mgr.CreateSession(CreateOpts{Title: "live"})
	if err != nil {
		t.Fatal(err)
	}
	ids = append(ids, live.ID)
	want := map[string]string{}
	for _, s := range mgr.ListWith(ListOptions{IncludeOwners: true}) {
		b, _ := json.Marshal(s)
		want[s.ID] = string(b)
	}
	for _, cold := range []bool{true, false} {
		for i := 0; i < len(ids); i += 7 {
			if cold {
				mgr.invalidateSavedCache()
			}
			for _, s := range mgr.ListByIDs(ids[i:min(i+7, len(ids))], ListOptions{IncludeOwners: true}) {
				if b, _ := json.Marshal(s); string(b) != want[s.ID] {
					t.Errorf("cold=%v\n ids  %s\n list %s", cold, b, want[s.ID])
				}
			}
		}
	}
	if got := mgr.ListByIDs(strings.Split("../../x,..,%2e%2e/a,/etc/passwd", ","), ListOptions{IncludeOwners: true}); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestSessionRosterLiteAndFullConcurrentPollsAndDeletes(t *testing.T) {
	mgr, srv, save := newLiteRosterTestFixture(t)
	var ids []string
	for i := 0; i < 40; i++ {
		ids = append(ids, save(fmt.Sprintf("s%d", i), "", time.Duration(i)*time.Hour).ID)
	}
	done := make(chan struct{}, 6)
	for w := 0; w < 6; w++ {
		w := w
		go func() {
			defer func() { done <- struct{}{} }()
			path := "/api/sessions?include=owners"
			if w%2 == 0 {
				path += "&saved=counts"
			}
			have, since := map[string]bool{}, ""
			for i := 0; i < 25; i++ {
				req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
				req.Header.Set("X-Moa-Request", "1")
				if since != "" {
					req.Header.Set("X-Moa-Sessions-Since", since)
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Error(err)
					return
				}
				since = resp.Header.Get("X-Moa-Sessions-Rev")
				var raw json.RawMessage
				_ = json.NewDecoder(resp.Body).Decode(&raw)
				resp.Body.Close() //nolint:errcheck
				var d struct {
					Delta              bool
					Sessions, Upserted []SessionInfo
					Deleted            []string
				}
				if raw[0] == '[' {
					_ = json.Unmarshal(raw, &d.Sessions)
				} else {
					_ = json.Unmarshal(raw, &d)
				}
				if !d.Delta {
					have = map[string]bool{}
				}
				for _, s := range append(d.Sessions, d.Upserted...) {
					have[s.ID] = true
				}
				for _, id := range d.Deleted {
					delete(have, id)
				}
			}
			for _, id := range ids[30:35] {
				if have[id] {
					t.Errorf("client %d still lists deleted %s", w, id)
				}
			}
			if !have[ids[0]] {
				t.Errorf("client %d lost %s", w, ids[0])
			}
		}()
	}
	for _, id := range ids[30:35] {
		if err := mgr.Delete(id); err != nil {
			t.Error(err)
		}
		mgr.ListByIDs(ids, ListOptions{IncludeOwners: true})
	}
	for i := 0; i < 6; i++ {
		<-done
	}
}


