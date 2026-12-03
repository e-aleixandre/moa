package recall

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

// From the adversarial review of #199 (P2-4): a call returns within its
// deadline even when it cannot get a connection, and says how to narrow the
// query instead of hanging the turn.
func TestQueryTimeout_BoundsACallThatCannotRun(t *testing.T) {
	f := newFixture(t)
	r := f.repo("r")
	s := f.newSession(r, "s", nil)
	s.say("user", "the grebe note", nil)
	f.sync()
	c := caller(s, false)
	f.svc.cfg.QueryTimeout = 300 * time.Millisecond

	db, err := f.svc.reader(c.CodebaseKey)
	if err != nil || db == nil {
		t.Fatalf("reader: %v", err)
	}
	// Every connection of the pool is taken, as by four slow queries.
	var held []*sql.Conn
	for range 4 {
		conn, err := db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
	}
	t.Cleanup(func() {
		for _, conn := range held {
			_ = conn.Close()
		}
	})
	for _, params := range []map[string]any{
		{"action": "search", "query": "grebe"},
		{"action": "sessions"},
		{"action": "read", "ref": "sess:" + s.s.ID + "#m001"},
	} {
		start := time.Now()
		res, err := f.svc.Tool(c).Execute(context.Background(), params, nil)
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("%v took %v past a 300ms deadline", params, d)
		}
		if err != nil || !res.IsError || !strings.Contains(res.Content[0].Text, "took too long") {
			t.Fatalf("%v: err=%v %+v", params, err, res)
		}
	}

	// The caller's own cancellation is not reported as a slow query.
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	if _, err := f.svc.Tool(c).Execute(ctx, map[string]any{"action": "search", "query": "grebe"}, nil); err == nil {
		t.Fatal("a cancelled call returned no error")
	}
}
