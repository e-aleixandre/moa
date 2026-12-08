package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/extension"
	"github.com/e-aleixandre/moa/pkg/sessioncheckpoint"
)

func TestAgent_StopHook_RetryCapOfTwo(t *testing.T) {
	dir := t.TempDir()
	var stopCalls atomic.Int32
	var seenRetries []int

	stopExt := &testExtension{initFunc: func(api extension.API) error {
		api.OnBeforeAgentEnd(func(_ context.Context, info core.StopContext) *core.BeforeAgentEndDecision {
			stopCalls.Add(1)
			seenRetries = append(seenRetries, info.RetryCount)
			return &core.BeforeAgentEndDecision{
				Block:  true,
				Reason: "still failing checks",
			}
		})
		return nil
	}}

	// Provider always tries to stop with plain text (3 turns total: initial + 2 retries).
	prov := NewMockProvider(
		simpleTextResponse("first attempt"),
		simpleTextResponse("second attempt"),
		simpleTextResponse("third attempt"),
	)

	ag, err := New(AgentConfig{
		Provider:      prov,
		Model:         core.Model{ID: "test-model"},
		Tools:         core.NewRegistry(),
		WorkspaceRoot: dir,
		Extensions:    []extension.Extension{stopExt},
	})
	if err != nil {
		t.Fatal(err)
	}

	var emittedStopEvents atomic.Int32
	unsub := ag.Subscribe(func(ev core.AgentEvent) {
		if ev.Type == core.AgentEventUserMessage && ev.Message.Custom["source"] == "stop_hook" && ev.Message.Custom["internal"] == true {
			emittedStopEvents.Add(1)
		}
	})
	defer unsub()

	msgs, err := ag.Run(context.Background(), "finish the task")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if got := stopCalls.Load(); got != 2 {
		t.Fatalf("expected Stop hook to fire exactly 2 times (retry cap), got %d", got)
	}
	if len(seenRetries) != 2 || seenRetries[0] != 0 || seenRetries[1] != 1 {
		t.Fatalf("expected retry counts [0 1], got %v", seenRetries)
	}
	if prov.calls != 3 {
		t.Fatalf("expected 3 provider turns (1 initial + 2 retries), got %d", prov.calls)
	}
	if got := emittedStopEvents.Load(); got != 2 {
		t.Fatalf("expected 2 live stop_hook user_message events with internal=true, got %d", got)
	}

	feedbackCount := 0
	for _, m := range msgs {
		if m.Custom["source"] == "stop_hook" && m.Custom["internal"] == true && len(m.Content) > 0 && strings.Contains(m.Content[0].Text, "still failing checks") {
			feedbackCount++
		}
	}
	if feedbackCount != 2 {
		t.Fatalf("expected 2 internal stop hook feedback messages in transcript, got %d", feedbackCount)
	}
}

func TestAgent_StopHook_DeclarativeAllowAfterRetryAndToolsUsed(t *testing.T) {
	dir := t.TempDir()
	cfg := &extension.DeclarativeConfig{
		Stop: []extension.HookRule{
			{
				Command: `if [ "$MOA_STOP_RETRY" = "0" ]; then echo "please verify" >&2; exit 2; fi; exit 0`,
				Timeout: "5s",
			},
		},
	}

	prov := NewMockProvider(
		simpleTextResponse("done without verify"),
		simpleTextResponse("verified and done"),
	)

	ag, err := New(AgentConfig{
		Provider:      prov,
		Model:         core.Model{ID: "test-model"},
		Tools:         core.NewRegistry(),
		WorkspaceRoot: dir,
		Extensions:    []extension.Extension{extension.NewDeclarativeExtension(cfg, dir, nil, nil)},
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = ag.Run(context.Background(), "work")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if prov.calls != 2 {
		t.Fatalf("expected 2 provider calls (1 retry then allow), got %d", prov.calls)
	}
}

func TestAgent_StopHook_CancelDuringHookUnwindsImmediately(t *testing.T) {
	dir := t.TempDir()
	cfg := &extension.DeclarativeConfig{
		Stop: []extension.HookRule{
			{
				Command: `sleep 30`,
				Timeout: "10s",
			},
		},
	}

	prov := NewMockProvider(simpleTextResponse("done"))
	ag, err := New(AgentConfig{
		Provider:      prov,
		Model:         core.Model{ID: "test-model"},
		Tools:         core.NewRegistry(),
		WorkspaceRoot: dir,
		Extensions:    []extension.Extension{extension.NewDeclarativeExtension(cfg, dir, nil, nil)},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err = ag.Run(ctx, "work")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	if elapsed > 3*time.Second {
		t.Fatalf("cancelled Stop hook took too long: %v", elapsed)
	}
}

func TestAgent_PreToolUseRunsAfterPermissionCheck(t *testing.T) {
	dir := t.TempDir()
	var hookRan atomic.Bool
	ext := &testExtension{initFunc: func(api extension.API) error {
		api.OnToolCall(func(_ context.Context, name string, _ map[string]any) *core.ToolCallDecision {
			hookRan.Store(true)
			return &core.ToolCallDecision{Block: true, Reason: "hook blocked"}
		})
		return nil
	}}

	reg := core.NewRegistry()
	_ = reg.Register(core.Tool{
		Name: "echo",
		Execute: func(_ context.Context, _ map[string]any, _ func(core.Result)) (core.Result, error) {
			return core.TextResult("ran"), nil
		},
	})

	prov := NewMockProvider(
		toolCallResponse("tc1", "echo", map[string]any{}),
		simpleTextResponse("ok"),
	)

	ag, err := New(AgentConfig{
		Provider:      prov,
		Model:         core.Model{ID: "test-model"},
		Tools:         reg,
		WorkspaceRoot: dir,
		PermissionCheck: func(_ context.Context, _ string, _ map[string]any) *core.ToolCallDecision {
			return &core.ToolCallDecision{Block: true, Reason: "denied by permission"}
		},
		Extensions: []extension.Extension{ext},
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = ag.Run(context.Background(), "call echo")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if hookRan.Load() {
		t.Fatal("expected PreToolUse hook not to run when PermissionCheck already denied the call")
	}
}

func TestAgent_PrepareCompactDoesNotFireStopHooks(t *testing.T) {
	var stopCalls atomic.Int32
	host := extension.NewHost(core.NewRegistry(), nil)
	if err := host.Load(&testExtension{initFunc: func(api extension.API) error {
		api.OnBeforeAgentEnd(func(_ context.Context, _ core.StopContext) *core.BeforeAgentEndDecision {
			stopCalls.Add(1)
			return &core.BeforeAgentEndDecision{Block: true, Reason: "should never fire during prepare_compact"}
		})
		return nil
	}}); err != nil {
		t.Fatal(err)
	}

	prov := NewMockProvider(simpleTextResponse("prepared"))
	ag, err := New(AgentConfig{
		Provider: prov,
		Model:    core.Model{ID: "test-model"},
		Tools:    core.NewRegistry(),
	})
	if err != nil {
		t.Fatal(err)
	}

	cfg := &loopConfig{
		provider: prov,
		tools:    core.NewRegistry(),
		hooks:    host,
		emitter:  NewEmitter(nil),
		state:    &AgentState{Messages: []core.AgentMessage{core.WrapMessage(core.NewUserMessage("hi"))}},
		stateMu:  &ag.mu,
		model:    core.Model{ID: "test-model"},
	}

	if err := runAutoPrepare(context.Background(), cfg, sessioncheckpoint.New()); err != nil {
		t.Fatalf("runAutoPrepare failed: %v", err)
	}
	if got := stopCalls.Load(); got != 0 {
		t.Fatalf("expected Stop hooks not to fire during runAutoPrepare, got %d calls", got)
	}
}

func TestAgent_PostToolUseSkippedAfterHumanRejection(t *testing.T) {
	dir := t.TempDir()
	cfg := &extension.DeclarativeConfig{
		PostToolUse: []extension.HookRule{
			{
				Matcher: "*",
				Command: `echo "post-hook-ran"`,
				Timeout: "5s",
			},
		},
	}

	reg := core.NewRegistry()
	_ = reg.Register(core.Tool{
		Name: "ask_like",
		Execute: func(_ context.Context, _ map[string]any, _ func(core.Result)) (core.Result, error) {
			res := core.ErrorResult("user rejected")
			res.Custom = map[string]any{"rejected": true}
			return res, nil
		},
	})

	prov := NewMockProvider(
		toolCallResponse("tc1", "ask_like", map[string]any{}),
		simpleTextResponse("ok"),
	)

	ag, err := New(AgentConfig{
		Provider:      prov,
		Model:         core.Model{ID: "test-model"},
		Tools:         reg,
		WorkspaceRoot: dir,
		Extensions:    []extension.Extension{extension.NewDeclarativeExtension(cfg, dir, nil, nil)},
	})
	if err != nil {
		t.Fatal(err)
	}

	msgs, err := ag.Run(context.Background(), "try tool")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, m := range msgs {
		for _, c := range m.Content {
			if strings.Contains(c.Text, "post-hook-ran") {
				t.Fatal("expected declarative PostToolUse hook NOT to run after a human rejection")
			}
		}
	}
}

// The loop hands Stop hooks the final text and the session facts from the
// config, and PostToolUse hooks the input of the call they follow.
func TestAgent_HookPayloadsCarrySessionFactsAndToolInput(t *testing.T) {
	dir := t.TempDir()
	stopFile := filepath.Join(dir, "stop.json")
	postFile := filepath.Join(dir, "post.json")
	hooks := extension.NewDeclarativeExtension(&extension.DeclarativeConfig{
		PostToolUse: []extension.HookRule{{Matcher: "echo", Command: `cat > "` + postFile + `"`}},
		Stop:        []extension.HookRule{{Command: `cat > "` + stopFile + `"`}},
	}, dir, nil, nil)

	reg := core.NewRegistry()
	if err := reg.Register(core.Tool{
		Name:       "echo",
		Parameters: json.RawMessage(`{"type":"object"}`),
		Execute: func(context.Context, map[string]any, func(core.Result)) (core.Result, error) {
			return core.TextResult("ok"), nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	ag, err := New(AgentConfig{
		Provider:        NewMockProvider(toolCallResponse("tc-1", "echo", map[string]any{"path": "a.go"}), simpleTextResponse("all done")),
		Model:           core.Model{ID: "test-model"},
		Tools:           reg,
		WorkspaceRoot:   dir,
		Extensions:      []extension.Extension{hooks},
		SessionRole:     core.SessionRoleSession,
		HasProjectOwner: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ag.Run(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}

	var stop struct {
		LastAssistantText string   `json:"last_assistant_text"`
		SessionRole       string   `json:"session_role"`
		HasProjectOwner   bool     `json:"has_project_owner"`
		ToolsUsed         []string `json:"tools_used"`
	}
	readJSON(t, stopFile, &stop)
	if stop.LastAssistantText != "all done" || stop.SessionRole != "session" || !stop.HasProjectOwner || len(stop.ToolsUsed) != 1 {
		t.Fatalf("unexpected Stop payload: %+v", stop)
	}
	var post struct {
		ToolInput map[string]any `json:"tool_input"`
	}
	readJSON(t, postFile, &post)
	if post.ToolInput["path"] != "a.go" {
		t.Fatalf("unexpected PostToolUse tool_input: %+v", post.ToolInput)
	}
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
}
