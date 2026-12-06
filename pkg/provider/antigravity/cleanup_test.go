package antigravity

import (
	"context"
	"testing"
)

func TestAgySessionNext_ResetsQueueWhenEmpty(t *testing.T) {
	s := &agySession{
		gen:    1,
		signal: make(chan struct{}, 1),
		conn:   &rpcConn{done: make(chan struct{})},
	}
	s.push(turnEvent{kind: "text", text: "first"})
	s.push(turnEvent{kind: "text", text: "second"})

	ev1, err := s.next(context.Background())
	if err != nil || ev1.text != "first" {
		t.Fatalf("ev1 = %+v, err = %v", ev1, err)
	}
	ev2, err := s.next(context.Background())
	if err != nil || ev2.text != "second" {
		t.Fatalf("ev2 = %+v, err = %v", ev2, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.queue != nil {
		t.Fatalf("expected s.queue to reset to nil when drained, got cap=%d len=%d", cap(s.queue), len(s.queue))
	}
}

func TestProviderCloseSession_PurgesCallsAndUsage(t *testing.T) {
	p := &Provider{
		sessions: map[string]*agySession{},
		calls:    map[string]call{},
		usage:    map[string][2]int{},
	}
	s := &agySession{key: "sess-a"}
	p.sessions["sess-a"] = s
	p.calls["c1"] = call{session: "sess-a", s: s, toolID: "t1"}
	p.calls["c2"] = call{session: "sess-b", toolID: "t2"}
	p.usage["sess-a"] = [2]int{100, 1000}
	p.usage["sess-b"] = [2]int{50, 1000}

	p.CloseSession("sess-a")

	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.calls["c1"]; ok {
		t.Fatal("expected CloseSession to purge p.calls for closed session")
	}
	if _, ok := p.calls["c2"]; !ok {
		t.Fatal("expected CloseSession to preserve p.calls for other sessions")
	}
	if _, ok := p.usage["sess-a"]; ok {
		t.Fatal("expected CloseSession to purge p.usage for closed session")
	}
	if _, ok := p.usage["sess-b"]; !ok {
		t.Fatal("expected CloseSession to preserve p.usage for other sessions")
	}
}

func TestSaveMarkForSession_SkipsSupersededOrClosedSession(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const sid = "sess-mark-guard"

	// Initial ACP session writes its mark.
	openDone := make(chan struct{})
	saveACP(sid, "acp-1")
	saveMarkForSession(sid, "acp-1", "mark-1", openDone)
	if got := loadEntry(sid).Mark; got != "mark-1" {
		t.Fatalf("mark = %q, want mark-1", got)
	}

	// A newer ACP session supersedes the old one (e.g. forceNew / StartFresh).
	updateEntry(sid, func(e *entry) { e.ACP, e.Mark = "acp-2", "" })

	// Delayed saveMarkForSession from acp-1 must NOT overwrite acp-2's cleared mark.
	saveMarkForSession(sid, "acp-1", "stale-mark", openDone)
	if got := loadEntry(sid).Mark; got != "" {
		t.Fatalf("stale ACP session overwrote mark: got %q, want empty", got)
	}

	// Closed session done channel must also skip writing.
	closedDone := make(chan struct{})
	close(closedDone)
	saveMarkForSession(sid, "acp-2", "mark-after-close", closedDone)
	if got := loadEntry(sid).Mark; got != "" {
		t.Fatalf("closed session overwrote mark: got %q, want empty", got)
	}
}

func TestExisting_PurgesCallsOnDeadConn(t *testing.T) {
	p := &Provider{
		sessions: map[string]*agySession{},
		calls:    map[string]call{},
		usage:    map[string][2]int{},
	}
	done := make(chan struct{})
	close(done)
	s := &agySession{key: "sess-dead", conn: &rpcConn{done: done}}
	p.sessions["sess-dead"] = s
	p.calls["c-dead"] = call{session: "sess-dead", s: s, toolID: "t1"}

	if got := p.existing("sess-dead"); got != nil {
		t.Fatalf("expected nil for exited session, got %v", got)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.calls["c-dead"]; ok {
		t.Fatal("expected existing() to purge p.calls for exited session")
	}
}
