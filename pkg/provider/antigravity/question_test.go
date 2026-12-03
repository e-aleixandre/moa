package antigravity

import (
	"context"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// A mirrored call whose turn agy has already ended can never complete:
// waiting on it leaves the turn closed and lastUsed frozen, so the idle
// reaper kills agy 15 minutes later and the call reports "Antigravity
// stopped." (session 36842b4f, 3/12). The watch must end with the turn.
func TestWatchEndsWhenAgyEndsTheTurnOnAnOpenCall(t *testing.T) {
	p, _ := startFake(t)
	t.Setenv("FAKE_AGY_MODE", "question")
	user := core.NewUserMessage("show me the design")

	ch, err := p.Stream(context.Background(), request("sessq", user))
	if err != nil {
		t.Fatal(err)
	}
	msg, _ := drain(t, ch)
	call := msg.Content[len(msg.Content)-1]
	if msg.StopReason != "tool_use" || call.ToolName != MirrorTool {
		t.Fatalf("stop %q, call %+v", msg.StopReason, call)
	}

	s := p.existing("sessq")
	deadline := time.Now().Add(5 * time.Second)
	for s.turnRunning() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if s.turnRunning() {
		t.Fatal("agy's turn did not end")
	}

	tool, _ := core.ProviderTool(p, call.ToolName)
	ctx, cancel := context.WithTimeout(core.WithToolCallID(context.Background(), call.ToolCallID), 3*time.Second)
	defer cancel()
	res, err := tool.Execute(ctx, nil, nil)
	if err != nil {
		t.Fatalf("watch still waits on a call of an ended turn (the reaper's case): %v", err)
	}
	if res.IsError || res.Content[0].Text != "Gemini is waiting for your answer: reply in a message." {
		t.Fatalf("result = %+v", res)
	}

	ch, err = p.Stream(context.Background(), request("sessq", user, *msg, core.NewToolResultMessage(call.ToolCallID, MirrorTool, res.Content, res.IsError)))
	if err != nil {
		t.Fatal(err)
	}
	msg, _ = drain(t, ch)
	if msg.StopReason != "stop" {
		t.Fatalf("the ended turn did not end the message: stop %q", msg.StopReason)
	}
}
