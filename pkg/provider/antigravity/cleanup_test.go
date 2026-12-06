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
