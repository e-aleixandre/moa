package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

func numberedHistory(n int) []core.AgentMessage {
	messages := make([]core.AgentMessage, 0, n)
	for i := range n {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		messages = append(messages, historyMessage(role, fmt.Sprintf("m-%03d", i)))
	}
	return messages
}

func ids(messages []core.AgentMessage) []string {
	out := make([]string, len(messages))
	for i, m := range messages {
		out[i] = m.MsgID
	}
	return out
}

func indexOf(messages []core.AgentMessage, id string) int {
	for i, m := range messages {
		if m.MsgID == id {
			return i
		}
	}
	return -1
}

func TestHistoryAroundCentresTheTarget(t *testing.T) {
	messages := numberedHistory(400)
	for _, test := range []struct {
		name       string
		target     int
		wantStart  int
		wantLen    int
		wantOlder  bool
		wantNewer  bool
		nextBefore string
		nextAfter  string
	}{
		{"start", 0, 0, 20, false, true, "", "m-019"},
		{"near start", 4, 0, 20, false, true, "", "m-019"},
		{"middle", 200, 190, 20, true, true, "m-190", "m-209"},
		{"near end", 395, 385, 15, true, false, "m-385", ""},
		{"end", 399, 389, 11, true, false, "m-389", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			res, ok := historyAround(messages, messages[test.target].MsgID, 20)
			if !ok {
				t.Fatal("anchor rejected")
			}
			got := ids(res.Messages)
			if len(got) != test.wantLen || got[0] != messages[test.wantStart].MsgID {
				t.Fatalf("window = %v, want %d messages from %s", got, test.wantLen, messages[test.wantStart].MsgID)
			}
			if indexOf(res.Messages, messages[test.target].MsgID) < 0 {
				t.Fatalf("window %v lacks the target", got)
			}
			if res.HasMore != test.wantOlder || res.NextBefore != test.nextBefore {
				t.Fatalf("older = %v %q, want %v %q", res.HasMore, res.NextBefore, test.wantOlder, test.nextBefore)
			}
			if res.HasNewer != test.wantNewer || res.NextAfter != test.nextAfter {
				t.Fatalf("newer = %v %q, want %v %q", res.HasNewer, res.NextAfter, test.wantNewer, test.nextAfter)
			}
		})
	}
	if _, ok := historyAround(messages, "missing", 20); ok {
		t.Fatal("missing anchor accepted")
	}
}

func TestHistoryAroundKeepsToolGroupsWhole(t *testing.T) {
	messages := []core.AgentMessage{historyMessage("user", "u0")}
	messages = append(messages, historyMessage("assistant", "call-a"))
	for i := range 6 {
		messages = append(messages, historyMessage("tool_result", fmt.Sprintf("ra-%d", i)))
	}
	messages = append(messages, historyMessage("user", "target"), historyMessage("assistant", "call-b"))
	for i := range 6 {
		messages = append(messages, historyMessage("tool_result", fmt.Sprintf("rb-%d", i)))
	}
	messages = append(messages, historyMessage("user", "tail"))

	res, ok := historyAround(messages, "target", 12)
	if !ok {
		t.Fatal("anchor rejected")
	}
	got := ids(res.Messages)
	if got[0] != "call-a" {
		t.Fatalf("window starts at %s, want the assistant that owns the results: %v", got[0], got)
	}
	if got[len(got)-1] != "rb-5" {
		t.Fatalf("window ends at %s, want the last result of call-b: %v", got[len(got)-1], got)
	}
	if !res.HasNewer || res.NextAfter != "rb-5" || !res.HasMore || res.NextBefore != "call-a" {
		t.Fatalf("cursors = %+v", res)
	}
}

func TestHistoryAroundFallsBackToTheTargetWhenBoundsCutIt(t *testing.T) {
	huge := make([]byte, historyContentMaxBytes-1024)
	for i := range huge {
		huge[i] = 'x'
	}
	var messages []core.AgentMessage
	for i := range 40 {
		m := historyMessage("user", fmt.Sprintf("big-%02d", i))
		m.Content = []core.Content{core.TextContent(string(huge))}
		messages = append(messages, m)
	}
	messages = append(messages, historyMessage("assistant", "target"), historyMessage("user", "after"))
	res, ok := historyAround(messages, "target", 100)
	if !ok || indexOf(res.Messages, "target") < 0 {
		t.Fatalf("window %v lacks the target", ids(res.Messages))
	}
}

func TestHistoryAfterPagesToTheTail(t *testing.T) {
	messages := numberedHistory(57)
	res, ok := historyAround(messages, "m-010", 10)
	if !ok {
		t.Fatal("anchor rejected")
	}
	got := ids(res.Messages)
	for res.HasNewer {
		res, ok = historyAfter(messages, res.NextAfter, 10)
		if !ok {
			t.Fatal("cursor rejected")
		}
		if len(res.Messages) == 0 {
			t.Fatal("empty page while has_newer")
		}
		if !res.HasMore || res.NextBefore != res.Messages[0].MsgID {
			t.Fatalf("forward page older cursor = %v %q", res.HasMore, res.NextBefore)
		}
		got = append(got, ids(res.Messages)...)
	}
	if res.NextAfter != "" {
		t.Fatalf("last page next_after = %q", res.NextAfter)
	}
	want := ids(messages[5:])
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("forward walk = %v, want %v", got, want)
	}
	res, ok = historyAfter(messages, "m-056", 10)
	if !ok || len(res.Messages) != 0 || res.HasNewer {
		t.Fatalf("after the tail = %+v ok=%v", res, ok)
	}
	if _, ok := historyAfter(messages, "missing", 10); ok {
		t.Fatal("missing cursor accepted")
	}
}

// A saved session with two compactions: every result the session search
// returns, from before either compaction too, anchors a window with ?around=,
// and paging back and forth from it covers the whole transcript.
func TestHistoryEndpointAroundAndAfterAcrossCompactions(t *testing.T) {
	mgr := newTestManager(t, context.Background(), newMockProvider())
	store, err := session.NewFileStore(mgr.sessionBaseDir, "saved-project")
	if err != nil {
		t.Fatal(err)
	}
	saved := store.Create()
	parent := ""
	add := func(e session.Entry) {
		e.ParentID = parent
		saved.Entries = append(saved.Entries, e)
		parent = e.ID
	}
	for i := range 300 {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msg := core.WrapMessage(core.Message{Role: role, MsgID: fmt.Sprintf("m-%03d", i), Content: []core.Content{core.TextContent(fmt.Sprintf("word%03d needle", i))}})
		if i == 7 {
			// A legacy message without its own MsgID is addressed by its entry ID.
			msg.MsgID = ""
		}
		add(session.Entry{ID: fmt.Sprintf("e-%03d", i), Type: session.EntryMessage, Message: msg})
		if i == 100 || i == 200 {
			add(session.Entry{ID: fmt.Sprintf("compact-%d", i), Type: session.EntryCompaction, Compaction: session.CompactionData{Summary: "s", TokensBefore: 1000}})
		}
	}
	saved.LeafID = parent
	if err := store.Save(saved); err != nil {
		t.Fatal(err)
	}
	handler := NewServer(mgr)
	get := func(path string, out any) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "localhost"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if out != nil && rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
				t.Fatalf("decode %s: %v", path, err)
			}
		}
		return rec.Code
	}
	base := "/api/sessions/" + saved.ID

	sawBeforeCompact := false
	anchored := 0
	for _, q := range []string{"needle", "word007", "word050", "word150"} {
		var search searchResponse
		if code := get(base+"/search?q="+q+"&limit=50", &search); code != http.StatusOK || len(search.Matches) == 0 {
			t.Fatalf("search %s = %d with %d matches", q, code, len(search.Matches))
		}
		for _, match := range search.Matches {
			sawBeforeCompact = sawBeforeCompact || match.BeforeCompact
			var res historyResponse
			if code := get(base+"/history?around="+url.QueryEscape(match.ID)+"&limit=150", &res); code != http.StatusOK {
				t.Fatalf("around %s = %d", match.ID, code)
			}
			if indexOf(res.Messages, match.ID) < 0 {
				t.Fatalf("around %s lacks it", match.ID)
			}
			anchored++
		}
	}
	if anchored != 53 {
		t.Fatalf("anchored %d results, want 53", anchored)
	}
	var legacy historyResponse
	if code := get(base+"/history?around=e-007&limit=150", &legacy); code != http.StatusOK || indexOf(legacy.Messages, "e-007") < 0 {
		t.Fatalf("legacy anchor = %d", code)
	}
	if !sawBeforeCompact {
		t.Fatal("no match flagged before_compact")
	}

	// From the oldest message, forward pages reach the tail across both markers.
	var res historyResponse
	if code := get(base+"/history?around=m-000&limit=150", &res); code != http.StatusOK {
		t.Fatalf("around m-000 = %d", code)
	}
	if res.HasMore || res.NextBefore != "" {
		t.Fatalf("window at the start offers older history: %+v", res.NextBefore)
	}
	all := ids(res.Messages)
	for res.HasNewer {
		next := res.NextAfter
		res = historyResponse{}
		if code := get(base+"/history?after="+url.QueryEscape(next)+"&limit=150", &res); code != http.StatusOK {
			t.Fatalf("after %s = %d", next, code)
		}
		all = append(all, ids(res.Messages)...)
	}
	if len(all) != 302 || all[len(all)-1] != "m-299" {
		t.Fatalf("forward walk has %d messages ending %s", len(all), all[len(all)-1])
	}
	for _, marker := range []string{"compact-100", "compact-200"} {
		found := false
		for _, id := range all {
			found = found || id == marker
		}
		if !found {
			t.Fatalf("forward walk skipped %s", marker)
		}
	}

	// ?before= from a window keeps its old behaviour.
	var older historyResponse
	if code := get(base+"/history?before=m-150&limit=10", &older); code != http.StatusOK || len(older.Messages) != 10 || older.HasNewer {
		t.Fatalf("before page = %d %v", code, ids(older.Messages))
	}

	for _, test := range []struct {
		query string
		code  int
	}{
		{"?around=m-010&before=m-020", http.StatusBadRequest},
		{"?around=m-010&after=m-020", http.StatusBadRequest},
		{"?before=m-010&after=m-020", http.StatusBadRequest},
		{"?around=m-010&limit=151", http.StatusBadRequest},
		{"?around=off-branch", http.StatusGone},
		{"?after=off-branch", http.StatusGone},
	} {
		if code := get(base+"/history"+test.query, nil); code != test.code {
			t.Fatalf("GET history%s = %d, want %d", test.query, code, test.code)
		}
	}
	if code := get("/api/sessions/missing/history?around=m-010", nil); code != http.StatusNotFound {
		t.Fatalf("missing session = %d", code)
	}
}
