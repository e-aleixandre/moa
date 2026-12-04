package bootstrap

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) lines(msg string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, s := range strings.Split(l.b.String(), "\n") {
		if strings.Contains(s, `msg="`+msg+`"`) {
			out = append(out, s)
		}
	}
	return out
}

// panicToolProvider calls the panicking tool once, then ends the turn.
type panicToolProvider struct {
	mu    sync.Mutex
	calls int
}

func (p *panicToolProvider) Stream(_ context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
	p.mu.Lock()
	p.calls++
	first := p.calls == 1
	p.mu.Unlock()
	msg := core.Message{Role: "assistant", Content: []core.Content{core.TextContent("done")}, StopReason: "end_turn", Timestamp: time.Now().Unix()}
	if first {
		msg = core.Message{Role: "assistant", StopReason: "tool_use", Timestamp: time.Now().Unix(),
			Content: []core.Content{core.ToolCallContent("c1", "zz_panic", map[string]any{})}}
	}
	ch := make(chan core.AssistantEvent, 2)
	ch <- core.AssistantEvent{Type: core.ProviderEventStart, Partial: &msg}
	ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: &msg}
	close(ch)
	return ch, nil
}

// The agent of a session and the agents of its subagents log through loggers
// that name them (the "context prune" and "context trim" lines among them):
// the session's own lines carry session=<id>, a child's add subagent=<job>.
func TestBuildSessionLoggersNameSessionAndSubagent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var buf lockedBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	cfg := minimalConfig(t)
	cfg.SessionID = "sess-logger"
	cfg.Provider = fingerprintingProvider{}
	cfg.ProviderFactory = func(core.Model) (core.Provider, error) { return &panicToolProvider{}, nil }
	sess, err := BuildSession(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.ToolReg.Register(core.Tool{Name: "zz_panic", Parameters: []byte(`{"type":"object"}`), Effect: core.EffectReadOnly,
		Execute: func(context.Context, map[string]any, func(core.Result)) (core.Result, error) { panic("boom") }}); err != nil {
		t.Fatal(err)
	}

	// The session's agent: a panicking subscriber is logged by its emitter.
	sess.Agent.Subscribe(func(core.AgentEvent) { panic("subscriber") })
	if _, err := sess.Agent.Send(context.Background(), "hi"); err != nil {
		t.Fatal(err)
	}
	sess.Agent.Drain(5 * time.Second)
	if ls := buf.lines("subscriber panic"); len(ls) == 0 || !strings.Contains(ls[0], "session=sess-logger") {
		t.Fatalf("session agent lines (%d) start with %q", len(ls), append(ls, "")[0])
	}

	// A subagent: its tool panic is logged by the child's agent.
	sub, ok := sess.ToolReg.Get("subagent")
	if !ok {
		t.Fatal("subagent tool not registered")
	}
	res, err := sub.Execute(context.Background(), map[string]any{"task": "look"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	jobID, _ := res.Custom["subagent_job_id"].(string)
	ls := buf.lines("tool panic recovered")
	if jobID == "" || len(ls) == 0 || !strings.Contains(ls[0], "session=sess-logger") || !strings.Contains(ls[0], "subagent="+jobID) {
		t.Fatalf("child line %q (job %q)", ls, jobID)
	}
}
