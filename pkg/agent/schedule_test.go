package agent

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// --- test helpers ---

// schedHooks is a minimal Hooks implementation for schedule tests.
type schedHooks struct{}

func (h schedHooks) FireBeforeAgentStart(context.Context) []core.AgentMessage { return nil }
func (h schedHooks) FireBeforeAgentEnd(context.Context, core.StopContext) *core.BeforeAgentEndDecision {
	return nil
}
func (h schedHooks) FireToolCall(context.Context, string, map[string]any) *core.ToolCallDecision {
	return nil
}
func (h schedHooks) FireToolResult(_ context.Context, _ string, _ map[string]any, r core.Result, _ bool) core.Result {
	return r
}
func (h schedHooks) FireContext(_ context.Context, msgs []core.AgentMessage) []core.AgentMessage {
	return msgs
}
func (h schedHooks) FireObserver(core.AgentEvent) {}

// schedBarrier is a mock tool execution that signals when it starts and
// waits for permission to finish. This lets tests assert concurrency /
// ordering deterministically without time.Sleep.
type schedBarrier struct {
	started chan struct{}
	proceed chan struct{}
}

func newBarrier() *schedBarrier {
	return &schedBarrier{
		started: make(chan struct{}),
		proceed: make(chan struct{}),
	}
}

func (b *schedBarrier) execute(_ context.Context, _ map[string]any, _ func(core.Result)) (core.Result, error) {
	close(b.started)
	<-b.proceed
	return core.TextResult("ok"), nil
}

// release lets the barrier finish and returns immediately.
func (b *schedBarrier) release() { close(b.proceed) }

// makeCfg builds a minimal loopConfig for schedule tests.
func makeCfg(tools *core.Registry) *loopConfig {
	return &loopConfig{
		tools:   tools,
		hooks:   schedHooks{},
		emitter: NewEmitter(slog.Default()),
		state:   &AgentState{},
		stateMu: &sync.Mutex{},
	}
}

// makeToolCall creates a tool_call Content.
func makeToolCall(id, name string, args map[string]any) core.Content {
	return core.ToolCallContent(id, name, args)
}

// runExecuteTools calls executeTools in a goroutine and returns a channel
// that closes when it completes.
func runExecuteTools(ctx context.Context, cfg *loopConfig, calls []core.Content) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		executeTools(ctx, cfg, calls, make(map[string]bool))
	}()
	return done
}

// assertStarted waits for a barrier to start within a timeout.
func assertStarted(t *testing.T, b *schedBarrier, label string) {
	t.Helper()
	select {
	case <-b.started:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s: did not start within timeout", label)
	}
}

// assertNotStarted checks a barrier has NOT started yet.
func assertNotStarted(t *testing.T, b *schedBarrier, label string) {
	t.Helper()
	select {
	case <-b.started:
		t.Fatalf("%s: started unexpectedly", label)
	case <-time.After(50 * time.Millisecond):
		// good — not started
	}
}

// --- tests ---

func TestSchedule_TwoReadsParallel(t *testing.T) {
	b1, b2 := newBarrier(), newBarrier()
	reg := core.NewRegistry()
	_ = reg.Register(core.Tool{Name: "r1", Effect: core.EffectReadOnly, Execute: b1.execute})
	_ = reg.Register(core.Tool{Name: "r2", Effect: core.EffectReadOnly, Execute: b2.execute})

	cfg := makeCfg(reg)
	calls := []core.Content{
		makeToolCall("1", "r1", nil),
		makeToolCall("2", "r2", nil),
	}

	done := runExecuteTools(context.Background(), cfg, calls)

	// Both should start concurrently.
	assertStarted(t, b1, "r1")
	assertStarted(t, b2, "r2")

	b1.release()
	b2.release()
	<-done
}

func TestSchedule_TwoWritesSamePath_Sequential(t *testing.T) {
	b1, b2 := newBarrier(), newBarrier()
	reg := core.NewRegistry()
	_ = reg.Register(core.Tool{
		Name: "w", Effect: core.EffectWritePath,
		LockKey: func(args map[string]any) string { return "/a.go" },
		Execute: b1.execute,
	})
	// Second instance — same tool name, same key. We need two different
	// executions, so register one tool but use two barriers via an atomic counter.
	var callCount atomic.Int32
	reg.Unregister("w")
	_ = reg.Register(core.Tool{
		Name: "w", Effect: core.EffectWritePath,
		LockKey: func(args map[string]any) string { return "/a.go" },
		Execute: func(ctx context.Context, args map[string]any, onUpdate func(core.Result)) (core.Result, error) {
			n := callCount.Add(1)
			if n == 1 {
				return b1.execute(ctx, args, onUpdate)
			}
			return b2.execute(ctx, args, onUpdate)
		},
	})

	cfg := makeCfg(reg)
	calls := []core.Content{
		makeToolCall("1", "w", nil),
		makeToolCall("2", "w", nil),
	}

	done := runExecuteTools(context.Background(), cfg, calls)

	assertStarted(t, b1, "w-first")
	assertNotStarted(t, b2, "w-second (should wait)")

	b1.release()
	assertStarted(t, b2, "w-second (should start after first)")

	b2.release()
	<-done
}

func TestSchedule_ReadWaitsForSamePathWriter(t *testing.T) {
	b1, b2 := newBarrier(), newBarrier()
	reg := core.NewRegistry()
	_ = reg.Register(core.Tool{
		Name: "w", Effect: core.EffectWritePath,
		LockKey: func(args map[string]any) string { return "/a.go" },
		Execute: b1.execute,
	})
	_ = reg.Register(core.Tool{
		Name: "r", Effect: core.EffectReadOnly,
		LockKey: func(args map[string]any) string { return "/a.go" },
		Execute: b2.execute,
	})

	cfg := makeCfg(reg)
	calls := []core.Content{
		makeToolCall("1", "w", nil),
		makeToolCall("2", "r", nil),
	}

	done := runExecuteTools(context.Background(), cfg, calls)

	assertStarted(t, b1, "w")
	assertNotStarted(t, b2, "r (debe esperar al writer)")

	b1.release()
	assertStarted(t, b2, "r tras el writer")

	b2.release()
	<-done
}

func TestSchedule_TwoWritesDifferentPaths_Parallel(t *testing.T) {
	b1, b2 := newBarrier(), newBarrier()
	reg := core.NewRegistry()
	_ = reg.Register(core.Tool{
		Name: "wa", Effect: core.EffectWritePath,
		LockKey: func(args map[string]any) string { return "/a.go" },
		Execute: b1.execute,
	})
	_ = reg.Register(core.Tool{
		Name: "wb", Effect: core.EffectWritePath,
		LockKey: func(args map[string]any) string { return "/b.go" },
		Execute: b2.execute,
	})

	cfg := makeCfg(reg)
	calls := []core.Content{
		makeToolCall("1", "wa", nil),
		makeToolCall("2", "wb", nil),
	}

	done := runExecuteTools(context.Background(), cfg, calls)

	assertStarted(t, b1, "wa")
	assertStarted(t, b2, "wb")

	b1.release()
	b2.release()
	<-done
}

func TestSchedule_ShellWaitsForPriorWrite(t *testing.T) {
	bWrite, bShell := newBarrier(), newBarrier()
	reg := core.NewRegistry()
	_ = reg.Register(core.Tool{
		Name: "w", Effect: core.EffectWritePath,
		LockKey: func(args map[string]any) string { return "/a.go" },
		Execute: bWrite.execute,
	})
	_ = reg.Register(core.Tool{Name: "sh", Effect: core.EffectShell, Execute: bShell.execute})

	cfg := makeCfg(reg)
	calls := []core.Content{
		makeToolCall("1", "w", nil),
		makeToolCall("2", "sh", nil),
	}

	done := runExecuteTools(context.Background(), cfg, calls)

	assertStarted(t, bWrite, "write")
	assertNotStarted(t, bShell, "shell (should wait for write)")

	bWrite.release()
	assertStarted(t, bShell, "shell (should start after write)")

	bShell.release()
	<-done
}

func TestSchedule_WriteAfterShellWaits(t *testing.T) {
	bShell, bWrite := newBarrier(), newBarrier()
	reg := core.NewRegistry()
	_ = reg.Register(core.Tool{Name: "sh", Effect: core.EffectShell, Execute: bShell.execute})
	_ = reg.Register(core.Tool{
		Name: "w", Effect: core.EffectWritePath,
		LockKey: func(args map[string]any) string { return "/a.go" },
		Execute: bWrite.execute,
	})

	cfg := makeCfg(reg)
	calls := []core.Content{
		makeToolCall("1", "sh", nil),
		makeToolCall("2", "w", nil),
	}

	done := runExecuteTools(context.Background(), cfg, calls)

	assertStarted(t, bShell, "shell")
	assertNotStarted(t, bWrite, "write (should wait for shell)")

	bShell.release()
	assertStarted(t, bWrite, "write (should start after shell)")

	bWrite.release()
	<-done
}

func TestSchedule_MixedBashFirst(t *testing.T) {
	// [bash, write /a] → bash runs first, write waits.
	bBash, bWrite := newBarrier(), newBarrier()
	reg := core.NewRegistry()
	_ = reg.Register(core.Tool{Name: "bash", Effect: core.EffectShell, Execute: bBash.execute})
	_ = reg.Register(core.Tool{
		Name: "w", Effect: core.EffectWritePath,
		LockKey: func(args map[string]any) string { return "/a.go" },
		Execute: bWrite.execute,
	})

	cfg := makeCfg(reg)
	calls := []core.Content{
		makeToolCall("1", "bash", nil),
		makeToolCall("2", "w", nil),
	}

	done := runExecuteTools(context.Background(), cfg, calls)

	assertStarted(t, bBash, "bash")
	assertNotStarted(t, bWrite, "write (should wait for bash)")

	bBash.release()
	assertStarted(t, bWrite, "write (should start after bash)")

	bWrite.release()
	<-done
}

func TestSchedule_WriteBashWrite(t *testing.T) {
	// [write /a, bash, write /a] → write starts, bash waits, second write waits for bash.
	var callCount atomic.Int32
	b1, bBash, b2 := newBarrier(), newBarrier(), newBarrier()

	reg := core.NewRegistry()
	_ = reg.Register(core.Tool{
		Name: "w", Effect: core.EffectWritePath,
		LockKey: func(args map[string]any) string { return "/a.go" },
		Execute: func(ctx context.Context, args map[string]any, onUpdate func(core.Result)) (core.Result, error) {
			n := callCount.Add(1)
			if n == 1 {
				return b1.execute(ctx, args, onUpdate)
			}
			return b2.execute(ctx, args, onUpdate)
		},
	})
	_ = reg.Register(core.Tool{Name: "bash", Effect: core.EffectShell, Execute: bBash.execute})

	cfg := makeCfg(reg)
	calls := []core.Content{
		makeToolCall("1", "w", nil),
		makeToolCall("2", "bash", nil),
		makeToolCall("3", "w", nil),
	}

	done := runExecuteTools(context.Background(), cfg, calls)

	assertStarted(t, b1, "write-1")
	assertNotStarted(t, bBash, "bash (should wait for write-1)")
	assertNotStarted(t, b2, "write-2 (should wait for bash)")

	b1.release()
	assertStarted(t, bBash, "bash (should start after write-1)")
	assertNotStarted(t, b2, "write-2 (should still wait for bash)")

	bBash.release()
	assertStarted(t, b2, "write-2 (should start after bash)")

	b2.release()
	<-done
}

func TestSchedule_UnknownEffectTreatedAsShell(t *testing.T) {
	bWrite, bUnknown := newBarrier(), newBarrier()
	reg := core.NewRegistry()
	_ = reg.Register(core.Tool{
		Name: "w", Effect: core.EffectWritePath,
		LockKey: func(args map[string]any) string { return "/a.go" },
		Execute: bWrite.execute,
	})
	// Effect zero value = EffectUnknown — should serialize like shell.
	_ = reg.Register(core.Tool{Name: "unk", Execute: bUnknown.execute})

	cfg := makeCfg(reg)
	calls := []core.Content{
		makeToolCall("1", "w", nil),
		makeToolCall("2", "unk", nil),
	}

	done := runExecuteTools(context.Background(), cfg, calls)

	assertStarted(t, bWrite, "write")
	assertNotStarted(t, bUnknown, "unknown (should wait like shell)")

	bWrite.release()
	assertStarted(t, bUnknown, "unknown (should start after write)")

	bUnknown.release()
	<-done
}

func TestSchedule_InteractiveTreatedAsBarrier(t *testing.T) {
	bWrite, bAsk := newBarrier(), newBarrier()
	reg := core.NewRegistry()
	_ = reg.Register(core.Tool{
		Name: "w", Effect: core.EffectWritePath,
		LockKey: func(args map[string]any) string { return "/a.go" },
		Execute: bWrite.execute,
	})
	_ = reg.Register(core.Tool{Name: "ask_user", Effect: core.EffectInteractive, Execute: bAsk.execute})

	cfg := makeCfg(reg)
	calls := []core.Content{
		makeToolCall("1", "w", nil),
		makeToolCall("2", "ask_user", nil),
	}

	done := runExecuteTools(context.Background(), cfg, calls)

	assertStarted(t, bWrite, "write")
	assertNotStarted(t, bAsk, "ask_user (should wait like shell)")

	bWrite.release()
	assertStarted(t, bAsk, "ask_user (should start after write)")

	bAsk.release()
	<-done
}

func TestSchedule_WriteAfterInteractiveWaits(t *testing.T) {
	// [ask_user, write /a] → write must wait for ask_user to complete
	// (an interactive call is a barrier for anything that follows it).
	bAsk, bWrite := newBarrier(), newBarrier()
	reg := core.NewRegistry()
	_ = reg.Register(core.Tool{Name: "ask_user", Effect: core.EffectInteractive, Execute: bAsk.execute})
	_ = reg.Register(core.Tool{
		Name: "w", Effect: core.EffectWritePath,
		LockKey: func(args map[string]any) string { return "/a.go" },
		Execute: bWrite.execute,
	})

	cfg := makeCfg(reg)
	calls := []core.Content{
		makeToolCall("1", "ask_user", nil),
		makeToolCall("2", "w", nil),
	}

	done := runExecuteTools(context.Background(), cfg, calls)

	assertStarted(t, bAsk, "ask_user")
	assertNotStarted(t, bWrite, "write (should wait for ask_user barrier)")

	bAsk.release()
	assertStarted(t, bWrite, "write (should start after ask_user)")

	bWrite.release()
	<-done
}

func TestSchedule_WritePathNilLockKey_FallsBackToShell(t *testing.T) {
	// WritePath with nil LockKey can't be registered (panics).
	// So this tests the runtime fallback when LockKey returns "".
	bWrite, bBad := newBarrier(), newBarrier()
	reg := core.NewRegistry()
	_ = reg.Register(core.Tool{
		Name: "w", Effect: core.EffectWritePath,
		LockKey: func(args map[string]any) string { return "/a.go" },
		Execute: bWrite.execute,
	})
	_ = reg.Register(core.Tool{
		Name: "bad", Effect: core.EffectWritePath,
		LockKey: func(args map[string]any) string { return "" }, // empty = fallback
		Execute: bBad.execute,
	})

	cfg := makeCfg(reg)
	calls := []core.Content{
		makeToolCall("1", "w", nil),
		makeToolCall("2", "bad", nil),
	}

	done := runExecuteTools(context.Background(), cfg, calls)

	assertStarted(t, bWrite, "write")
	assertNotStarted(t, bBad, "bad-lockkey (should fallback to shell)")

	bWrite.release()
	assertStarted(t, bBad, "bad-lockkey (should start after write)")

	bBad.release()
	<-done
}

func TestRegister_WritePathNilLockKey_ReturnsError(t *testing.T) {
	reg := core.NewRegistry()
	err := reg.Register(core.Tool{
		Name: "bad", Effect: core.EffectWritePath,
		// LockKey intentionally nil
		Execute: func(context.Context, map[string]any, func(core.Result)) (core.Result, error) {
			return core.TextResult("ok"), nil
		},
	})
	if err == nil {
		t.Fatal("expected error for WritePath with nil LockKey")
	}
}

func TestSchedule_ReadDoesNotBlockShell(t *testing.T) {
	bRead, bShell := newBarrier(), newBarrier()
	reg := core.NewRegistry()
	_ = reg.Register(core.Tool{Name: "r", Effect: core.EffectReadOnly, Execute: bRead.execute})
	_ = reg.Register(core.Tool{Name: "sh", Effect: core.EffectShell, Execute: bShell.execute})

	cfg := makeCfg(reg)
	calls := []core.Content{
		makeToolCall("1", "r", nil),
		makeToolCall("2", "sh", nil),
	}

	done := runExecuteTools(context.Background(), cfg, calls)

	// Both should start — shell doesn't wait for reads.
	assertStarted(t, bRead, "read")
	assertStarted(t, bShell, "shell (should not wait for read)")

	bRead.release()
	bShell.release()
	<-done
}

// TestSchedule_ResultsInOriginalOrder verifies Phase 3 collects results
// in the original tool call order regardless of execution completion order.
func TestSchedule_ResultsInOriginalOrder(t *testing.T) {
	started := make(chan struct{})
	proceed := make(chan struct{})

	reg := core.NewRegistry()
	// "slow" signals started and blocks; "fast" completes immediately.
	_ = reg.Register(core.Tool{
		Name: "slow", Effect: core.EffectReadOnly,
		Execute: func(_ context.Context, _ map[string]any, _ func(core.Result)) (core.Result, error) {
			close(started)
			<-proceed
			return core.TextResult("slow"), nil
		},
	})
	_ = reg.Register(core.Tool{
		Name: "fast", Effect: core.EffectReadOnly,
		Execute: func(_ context.Context, _ map[string]any, _ func(core.Result)) (core.Result, error) {
			return core.TextResult("fast"), nil
		},
	})

	cfg := makeCfg(reg)
	calls := []core.Content{
		makeToolCall("1", "slow", nil), // first in order, finishes last
		makeToolCall("2", "fast", nil), // second in order, finishes first
	}

	done := runExecuteTools(context.Background(), cfg, calls)

	<-started      // slow has started
	close(proceed) // let slow finish
	<-done         // wait for executeTools to complete

	// Phase 3 always appends in original order, so messages should be:
	// [0] = slow result, [1] = fast result
	if len(cfg.state.Messages) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(cfg.state.Messages))
	}
	if cfg.state.Messages[0].Content[0].Text != "slow" {
		t.Errorf("first result should be 'slow', got %q", cfg.state.Messages[0].Content[0].Text)
	}
	if cfg.state.Messages[1].Content[0].Text != "fast" {
		t.Errorf("second result should be 'fast', got %q", cfg.state.Messages[1].Content[0].Text)
	}
}

// TestSchedule_EndEmittedWhenToolFinishes verifies a tool's end event is not
// withheld until a slower sibling in the same batch finishes: a quick call
// batched with a long wait (subagent_wait, bash_wait) must stop reading as
// running as soon as it is done.
func TestSchedule_EndEmittedWhenToolFinishes(t *testing.T) {
	proceed := make(chan struct{})
	reg := core.NewRegistry()
	_ = reg.Register(core.Tool{
		Name: "slow", Effect: core.EffectReadOnly,
		Execute: func(_ context.Context, _ map[string]any, _ func(core.Result)) (core.Result, error) {
			<-proceed
			return core.TextResult("slow"), nil
		},
	})
	_ = reg.Register(core.Tool{
		Name: "fast", Effect: core.EffectReadOnly,
		Execute: func(_ context.Context, _ map[string]any, _ func(core.Result)) (core.Result, error) {
			return core.TextResult("fast"), nil
		},
	})

	cfg := makeCfg(reg)
	ends := make(chan string, 4)
	unsub := cfg.emitter.Subscribe(func(e core.AgentEvent) {
		if e.Type == core.AgentEventToolExecEnd {
			ends <- e.ToolCallID
		}
	})
	defer unsub()

	done := runExecuteTools(context.Background(), cfg, []core.Content{
		makeToolCall("fast-1", "fast", nil),
		makeToolCall("slow-2", "slow", nil),
	})
	defer func() {
		close(proceed)
		<-done
	}()

	select {
	case id := <-ends:
		if id != "fast-1" {
			t.Fatalf("first end event = %q, want fast-1", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fast tool's end event was withheld while its sibling was still running")
	}
}

// TestSchedule_RejectionEndedBeforeSiblingFinishes: a rejected call never
// runs, so its end must not wait for an approved sibling either — and its
// result still lands in call order.
func TestSchedule_RejectionEndedBeforeSiblingFinishes(t *testing.T) {
	proceed := make(chan struct{})
	reg := core.NewRegistry()
	_ = reg.Register(core.Tool{
		Name: "slow", Effect: core.EffectReadOnly,
		Execute: func(_ context.Context, _ map[string]any, _ func(core.Result)) (core.Result, error) {
			<-proceed
			return core.TextResult("slow"), nil
		},
	})

	cfg := makeCfg(reg)
	ends := make(chan core.AgentEvent, 4)
	unsub := cfg.emitter.Subscribe(func(e core.AgentEvent) {
		if e.Type == core.AgentEventToolExecEnd {
			ends <- e
		}
	})
	defer unsub()

	done := runExecuteTools(context.Background(), cfg, []core.Content{
		makeToolCall("slow-1", "slow", nil),
		makeToolCall("missing-2", "missing", nil),
	})

	select {
	case e := <-ends:
		if e.ToolCallID != "missing-2" || !e.IsError {
			t.Fatalf("first end event = %+v, want the rejected missing-2", e)
		}
	case <-time.After(2 * time.Second):
		close(proceed)
		<-done
		t.Fatal("rejected call's end event was withheld while its sibling was still running")
	}
	close(proceed)
	<-done

	if len(cfg.state.Messages) != 2 {
		t.Fatalf("expected 2 results, got %d", len(cfg.state.Messages))
	}
	if cfg.state.Messages[0].ToolCallID != "slow-1" || cfg.state.Messages[1].ToolCallID != "missing-2" {
		t.Fatalf("results out of call order: %s, %s", cfg.state.Messages[0].ToolCallID, cfg.state.Messages[1].ToolCallID)
	}
	if !cfg.state.Messages[1].IsError {
		t.Fatal("rejected call's result is not an error")
	}
}

func TestRunTool_PanicRecovery(t *testing.T) {
	reg := core.NewRegistry()
	_ = reg.Register(core.Tool{
		Name: "boom", Effect: core.EffectReadOnly,
		Execute: func(context.Context, map[string]any, func(core.Result)) (core.Result, error) {
			panic("kaboom")
		},
	})

	cfg := makeCfg(reg)
	tc := makeToolCall("1", "boom", nil)

	result, isError := runTool(context.Background(), cfg, tc)
	if !isError {
		t.Fatal("expected isError=true after panic")
	}
	if len(result.Content) == 0 {
		t.Fatal("expected non-empty result content")
	}
	text := result.Content[0].Text
	if text == "" {
		t.Fatal("expected error message in result")
	}
	if !strings.Contains(text, "panicked") || !strings.Contains(text, "kaboom") {
		t.Errorf("expected panic message, got %q", text)
	}
}

func TestRunToolAttachesToolCallIDToContext(t *testing.T) {
	reg := core.NewRegistry()
	_ = reg.Register(core.Tool{
		Name: "inspect-context", Effect: core.EffectReadOnly,
		Execute: func(ctx context.Context, _ map[string]any, _ func(core.Result)) (core.Result, error) {
			return core.TextResult(core.ToolCallIDFromContext(ctx)), nil
		},
	})

	result, isError := runTool(context.Background(), makeCfg(reg), makeToolCall("toolu_origin", "inspect-context", nil))
	if isError {
		t.Fatal("runTool returned an error")
	}
	if got := result.Content[0].Text; got != "toolu_origin" {
		t.Fatalf("ToolCallIDFromContext = %q, want toolu_origin", got)
	}
}

func TestSchedule_ParallelToolsReceiveOwnToolCallIDContext(t *testing.T) {
	reg := core.NewRegistry()
	started := make(chan struct{}, 2)
	proceed := make(chan struct{})
	var mu sync.Mutex
	captured := make(map[string]string)
	register := func(name string) {
		_ = reg.Register(core.Tool{
			Name: name, Effect: core.EffectReadOnly,
			Execute: func(ctx context.Context, _ map[string]any, _ func(core.Result)) (core.Result, error) {
				mu.Lock()
				captured[name] = core.ToolCallIDFromContext(ctx)
				mu.Unlock()
				started <- struct{}{}
				<-proceed
				return core.TextResult("ok"), nil
			},
		})
	}
	register("first")
	register("second")

	done := runExecuteTools(context.Background(), makeCfg(reg), []core.Content{
		makeToolCall("toolu_first", "first", nil),
		makeToolCall("toolu_second", "second", nil),
	})
	for range 2 {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("parallel tools did not both start")
		}
	}
	close(proceed)
	<-done

	mu.Lock()
	defer mu.Unlock()
	if got := captured["first"]; got != "toolu_first" {
		t.Errorf("first ToolCallIDFromContext = %q, want toolu_first", got)
	}
	if got := captured["second"]; got != "toolu_second" {
		t.Errorf("second ToolCallIDFromContext = %q, want toolu_second", got)
	}
	if captured["first"] == captured["second"] {
		t.Errorf("parallel tools shared ToolCallIDFromContext %q", captured["first"])
	}
}
