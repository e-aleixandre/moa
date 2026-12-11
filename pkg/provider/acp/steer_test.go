package acp

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

// A message the user queues while agy's turn runs waits for that turn and is
// sent when it ends. The turn's closing reply and the reply to the queued
// message are two replies: the stream must not run them together into one
// assistant message (incident 11/12: "...en curso).Genial: ...").
func TestQueuedMessageReplyIsNotJoinedToTheTurnBefore(t *testing.T) {
	p, wire := startFake(t)
	gates := t.TempDir()
	t.Setenv("FAKE_AGY_MODE", "steer")
	t.Setenv("FAKE_GATE_DIR", gates)

	a := core.NewUserMessage("A")
	ch, err := p.Stream(context.Background(), request("steer1", a))
	if err != nil {
		t.Fatal(err)
	}
	m1, _ := drain(t, ch)
	if m1.StopReason != "tool_use" {
		t.Fatalf("first leg stop %q, want the mirrored call", m1.StopReason)
	}
	tr1 := runMirror(t, p, m1)

	// The loop hands the queued Q over at the tool boundary, while agy is
	// still writing its turn's reply.
	q := core.NewUserMessage("Q")
	ch, err = p.Stream(context.Background(), request("steer1", a, *m1, tr1, q))
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(gates, "reply"), nil, 0o600)

	m2, text := drain(t, ch)
	if text != "first reply." {
		t.Fatalf("the turn's reply is %q, want %q", text, "first reply.")
	}
	if m2.StopReason != "continue" {
		t.Fatalf("the turn's reply ends with %q, want continue: the reply to Q follows", m2.StopReason)
	}

	ch, err = p.Stream(context.Background(), request("steer1", a, *m1, tr1, q, *m2))
	if err != nil {
		t.Fatal(err)
	}
	m3, text := drain(t, ch)
	if text != "reply" || m3.StopReason != "stop" {
		t.Fatalf("the reply to Q is %q (stop %q), want %q (stop)", text, m3.StopReason, "reply")
	}
	if n := countPrompts(readWire(wire), "Q"); n != 1 {
		t.Errorf("agy received Q %d times", n)
	}
}
