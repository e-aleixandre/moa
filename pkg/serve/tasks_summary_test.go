package serve

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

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
	_ = context.Background()
}
