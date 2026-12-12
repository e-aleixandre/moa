package serve

import (
	"context"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

// No conversation socket: this client can be looking at any other session.
func TestGlobalSocketMidTurn(t *testing.T) {
	f1Isolate(t)
	ask, finish := make(chan core.AssistantEvent, 2), make(chan core.AssistantEvent, 2)
	e := f1NewEnv(t, t.TempDir(), t.TempDir(), &f1Provider{script: func(req core.Request) <-chan core.AssistantEvent {
		if f1HasResult(req) {
			return finish
		}
		return ask
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, e.srv.URL+"/api/tasks/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow() //nolint:errcheck
	wait := func(kind string) {
		t.Helper()
		for {
			var msg map[string]any
			if err := wsjson.Read(ctx, conn, &msg); err != nil {
				t.Fatalf("waiting for %s: %v", kind, err)
			}
			if msg["type"] == "roster_changed" && len(msg) != 1 {
				t.Fatalf("unexpected roster payload: %v", msg)
			}
			if msg["type"] == kind {
				return
			}
		}
	}
	wait("tasks_changed") // greeting
	s := e.session(f1KindHuman)
	wait("roster_changed")
	e.send(s, "F1-TRIGGER")
	wait("roster_changed")
	if sessState(s) != StateRunning {
		t.Fatal("run not visible")
	}
	child := e.session(f1KindHuman)
	wait("roster_changed")
	if got := e.mgr.List(); len(got) != 2 {
		t.Fatalf("roster size = %d", len(got))
	}
	for ev := range f1ToolCall(map[string]any{"questions": []any{map[string]any{"question": f1Question}}}) {
		ask <- ev
	}
	close(ask)
	wait("tasks_changed")
	items := e.mgr.ForYou(ctx)
	if len(items) != 1 || items[0].SessionID != s.ID || !items[0].Async || sessState(s) != StateRunning {
		t.Fatalf("mid-turn For you: %+v, state %v", items, sessState(s))
	}
	if _, err := e.mgr.publishNews(ctx, tasks.NewsInput{SessionID: s.ID, Kind: "info", Title: "Progress", Body: "Step one"}); err != nil {
		t.Fatal(err)
	}
	wait("tasks_changed")
	for ev := range f1Text("finished") {
		finish <- ev
	}
	close(finish)
	f1Settle(t, s)
	wait("roster_changed")
	if err := e.mgr.CloseSession(child.ID); err != nil {
		t.Fatal(err)
	}
	wait("roster_changed")
	if _, err := e.mgr.ResumeSession(child.ID); err != nil {
		t.Fatal(err)
	}
	wait("roster_changed")
	if err := e.mgr.Delete(child.ID); err != nil {
		t.Fatal(err)
	}
	wait("roster_changed")
}

func TestRosterInvalidationCoalescesWithoutReadFeedback(t *testing.T) {
	_, mgr, cancel := newTestServer(t)
	defer cancel()
	s, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	changes, stop := mgr.rosterHub.subscribe()
	defer stop()
	for range 20 {
		s.runtime.Bus.Publish(bus.PermissionRequested{SessionID: s.ID})
	}
	s.runtime.Bus.Drain(2 * time.Second)
	if len(changes) != 1 {
		t.Fatalf("pending invalidations: %d", len(changes))
	}
	<-changes
	mgr.List()
	mgr.ForYou(context.Background())
	s.runtime.Bus.Publish(bus.BashJobOutput{SessionID: s.ID})
	s.runtime.Bus.Drain(2 * time.Second)
	if len(changes) != 0 {
		t.Fatal("a read or stream delta triggered another invalidation")
	}
}
