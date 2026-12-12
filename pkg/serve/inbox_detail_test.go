package serve

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/events"
)

func TestInboxEventDetailReturnsOriginalNotSpillFile(t *testing.T) {
	srv, mgr := newHookTestServer(t, nil)
	body := strings.Repeat("long line\n", maxEventInlineBody/5) + "end of event"
	ev, _, err := mgr.events.Add(events.Event{Source: "ci", Title: "Build result", Body: body, Payload: json.RawMessage(`{"build":42}`), State: events.StateRouted, RoutedTo: "s1", MessageID: "msg_1"})
	if err != nil {
		t.Fatal(err)
	}
	_, note := mgr.eventBody(ev)
	path := filepath.Join(filepath.Dir(mgr.eventsPath), eventBodyDirName, ev.ID+".txt")
	if !strings.Contains(note, path) {
		t.Fatal("expected a spill file")
	}
	// The agent can change its copy. It must not be a read primitive or
	// change the original body shown in Events.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mgr.eventsPath, path); err != nil {
		t.Fatal(err)
	}
	get := func(suffix string, out any) {
		t.Helper()
		resp, err := http.Get(srv.URL + "/api/events" + suffix)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close() //nolint:errcheck
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	var list []inboxEvent
	get("", &list)
	if len(list) != 1 || !list[0].HasMore || list[0].MessageID != ev.MessageID || list[0].SessionID != ev.RoutedTo || list[0].RoutedTo != ev.RoutedTo {
		t.Fatalf("unexpected preview: %+v", list)
	}
	var full inboxEvent
	get("/"+ev.ID, &full)
	if full.HasMore || full.Body != body || string(full.Payload) != string(ev.Payload) || full.MessageID != ev.MessageID || full.SessionID != ev.RoutedTo || full.Source != ev.Source || !full.Created.Equal(ev.Created) || full.State != ev.State {
		t.Errorf("unexpected detail for %s: body %d bytes, payload %s", full.ID, len(full.Body), full.Payload)
	}
}

func TestInboxEventDetailRejectsUnknownAndTraversal(t *testing.T) {
	srv, _ := newHookTestServer(t, nil)
	for _, id := range []string{"unknown", "..%2Fevents.json"} {
		resp, err := http.Get(srv.URL + "/api/events/" + id)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close() //nolint:errcheck
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", id, resp.StatusCode)
		}
	}
}
