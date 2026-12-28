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


