package extension

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestDeclarativeHooks_PreToolUse_AllowAndBlock(t *testing.T) {
	dir := t.TempDir()
	cfg := &DeclarativeConfig{
		PreToolUse: []HookRule{
			{
				Matcher: "bash",
				Command: `payload=$(cat); if echo "$payload" | grep -q "forbidden"; then echo "blocked: forbidden command" >&2; exit 2; fi; exit 0`,
				Timeout: "5s",
			},
		},
	}

	host := NewHost(core.NewRegistry(), nil)
	if err := host.Load(NewDeclarativeExtension(cfg, dir, nil, nil)); err != nil {
		t.Fatal(err)
	}

	// Non-matching tool is allowed without running the hook.
	if d := host.FireToolCall(context.Background(), "read", map[string]any{"path": "forbidden"}); d != nil {
		t.Fatalf("expected read to be allowed, got %+v", d)
	}

	// Matching tool with exit 0 is allowed.
	if d := host.FireToolCall(context.Background(), "bash", map[string]any{"command": "echo ok"}); d != nil {
		t.Fatalf("expected safe bash to be allowed, got %+v", d)
	}

	// Matching tool with non-zero exit is blocked with stderr feedback.
	d := host.FireToolCall(context.Background(), "bash", map[string]any{"command": "forbidden"})
	if d == nil || !d.Block {
		t.Fatalf("expected forbidden bash to be blocked, got %+v", d)
	}
	if d.Reason != "blocked: forbidden command" {
		t.Fatalf("unexpected block reason: %q", d.Reason)
	}
	if d.Kind != core.ToolCallDecisionKindPolicy {
		t.Fatalf("unexpected block kind: %q", d.Kind)
	}
}

func TestDeclarativeHooks_PreToolUse_MatcherPatternsAndEnv(t *testing.T) {
	dir := t.TempDir()
	cfg := &DeclarativeConfig{
		PreToolUse: []HookRule{
			{
				Matcher: "edit|write|multiedit|apply_patch",
				Command: `echo "matched:$MOA_HOOK_EVENT:$MOA_TOOL_NAME" >&2; exit 2`,
				Timeout: "5s",
			},
			{
				Matcher: "mcp_*",
				Command: `echo "glob:$MOA_TOOL_NAME" >&2; exit 2`,
				Timeout: "5s",
			},
		},
	}

	host := NewHost(core.NewRegistry(), nil)
	if err := host.Load(NewDeclarativeExtension(cfg, dir, nil, nil)); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"edit", "write", "multiedit", "apply_patch"} {
		d := host.FireToolCall(context.Background(), name, nil)
		if d == nil || !d.Block || d.Reason != "matched:PreToolUse:"+name {
			t.Fatalf("tool %q: got %+v", name, d)
		}
	}

	d := host.FireToolCall(context.Background(), "mcp_browser_click", nil)
	if d == nil || !d.Block || d.Reason != "glob:mcp_browser_click" {
		t.Fatalf("mcp tool: got %+v", d)
	}

	if d := host.FireToolCall(context.Background(), "grep", nil); d != nil {
		t.Fatalf("expected grep to not match, got %+v", d)
	}
}

func TestDeclarativeHooks_PreToolUse_TruncatesLargeFeedback(t *testing.T) {
	dir := t.TempDir()
	cfg := &DeclarativeConfig{
		PreToolUse: []HookRule{
			{
				Matcher: "*",
				Command: `python3 -c 'print("á" * 5000)' >&2; exit 2`,
				Timeout: "5s",
			},
		},
	}

	host := NewHost(core.NewRegistry(), nil)
	if err := host.Load(NewDeclarativeExtension(cfg, dir, nil, nil)); err != nil {
		t.Fatal(err)
	}

	d := host.FireToolCall(context.Background(), "bash", nil)
	if d == nil || !d.Block {
		t.Fatalf("expected block, got %+v", d)
	}
	if len(d.Reason) > maxHookFeedbackBytes {
		t.Fatalf("expected reason <= %d bytes, got %d", maxHookFeedbackBytes, len(d.Reason))
	}
	if !strings.HasSuffix(d.Reason, "... (truncated)") {
		t.Fatalf("expected truncation suffix, got tail: %q", d.Reason[len(d.Reason)-30:])
	}
}

func TestDeclarativeHooks_PostToolUse_FeedbackAndSilentSuccess(t *testing.T) {
	dir := t.TempDir()
	cfg := &DeclarativeConfig{
		PostToolUse: []HookRule{
			{
				Matcher: "edit|write",
				Command: `echo "reminder: rebuild bundle"`,
				Timeout: "5s",
			},
			{
				Matcher: "read",
				Command: `exit 0`,
				Timeout: "5s",
			},
		},
	}

	host := NewHost(core.NewRegistry(), nil)
	if err := host.Load(NewDeclarativeExtension(cfg, dir, nil, nil)); err != nil {
		t.Fatal(err)
	}

	// edit gets hook feedback appended without clobbering original content.
	orig := core.TextResult("file updated")
	res := host.FireToolResult(context.Background(), "edit", nil, orig, false)
	if len(res.Content) != 2 {
		t.Fatalf("expected 2 content blocks, got %d: %+v", len(res.Content), res.Content)
	}
	if res.Content[0].Text != "file updated" {
		t.Fatalf("original content altered: %q", res.Content[0].Text)
	}
	if !strings.Contains(res.Content[1].Text, "reminder: rebuild bundle") {
		t.Fatalf("expected hook feedback, got %q", res.Content[1].Text)
	}

	// Silent exit 0 leaves result untouched.
	readRes := host.FireToolResult(context.Background(), "read", nil, orig, false)
	if len(readRes.Content) != 1 || readRes.Content[0].Text != "file updated" {
		t.Fatalf("expected unmodified result, got %+v", readRes)
	}
}

func TestDeclarativeHooks_Stop_PayloadAndDecision(t *testing.T) {
	dir := t.TempDir()
	payloadFile := filepath.Join(dir, "stop-payload.json")
	cfg := &DeclarativeConfig{
		Stop: []HookRule{
			{
				Command: `cat > "` + payloadFile + `"; if [ "$MOA_STOP_RETRY" = "0" ]; then echo "run verify first" >&2; exit 2; fi; exit 0`,
				Timeout: "5s",
			},
		},
	}

	host := NewHost(core.NewRegistry(), nil)
	if err := host.Load(NewDeclarativeExtension(cfg, dir, nil, nil)); err != nil {
		t.Fatal(err)
	}

	// First attempt (RetryCount=0): blocked with feedback.
	d := host.FireBeforeAgentEnd(context.Background(), core.StopContext{
		RetryCount: 0,
		ToolsUsed:  []string{"edit", "bash"},
	})
	if d == nil || !d.Block || d.Reason != "run verify first" {
		t.Fatalf("expected stop block, got %+v", d)
	}
	raw, err := os.ReadFile(payloadFile)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Event          string   `json:"event"`
		StopHookActive bool     `json:"stop_hook_active"`
		RetryCount     int      `json:"retry_count"`
		ToolsUsed      []string `json:"tools_used"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Event != "Stop" || got.StopHookActive || got.RetryCount != 0 || len(got.ToolsUsed) != 2 {
		t.Fatalf("unexpected stop payload: %+v", got)
	}

	// Second attempt (RetryCount=1): allowed (exit 0) and stop_hook_active=true.
	d = host.FireBeforeAgentEnd(context.Background(), core.StopContext{
		RetryCount: 1,
		ToolsUsed:  []string{"edit", "bash", "verify"},
	})
	if d != nil {
		t.Fatalf("expected stop allow, got %+v", d)
	}
	raw, err = os.ReadFile(payloadFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if !got.StopHookActive || got.RetryCount != 1 {
		t.Fatalf("expected stop_hook_active=true retry_count=1, got %+v", got)
	}
}

func TestDeclarativeHooks_Exit2BlocksOtherNonZeroFailsOpen(t *testing.T) {
	dir := t.TempDir()
	cfg := &DeclarativeConfig{
		PreToolUse: []HookRule{
			{Matcher: "bash", Command: `echo "script crash" >&2; exit 127`, Timeout: "5s"},
			{Matcher: "read", Command: `echo "generic error" >&2; exit 1`, Timeout: "5s"},
		},
		PostToolUse: []HookRule{
			{Matcher: "bash", Command: `echo "broken post hook" >&2; exit 127`, Timeout: "5s"},
		},
		Stop: []HookRule{
			{Command: `echo "broken stop hook" >&2; exit 127`, Timeout: "5s"},
		},
	}

	host := NewHost(core.NewRegistry(), nil)
	if err := host.Load(NewDeclarativeExtension(cfg, dir, nil, nil)); err != nil {
		t.Fatal(err)
	}

	// Non-2 exits (127, 1) fail-open for PreToolUse.
	if d := host.FireToolCall(context.Background(), "bash", nil); d != nil {
		t.Fatalf("expected exit 127 to fail-open, got %+v", d)
	}
	if d := host.FireToolCall(context.Background(), "read", nil); d != nil {
		t.Fatalf("expected exit 1 to fail-open, got %+v", d)
	}

	// Non-0/non-2 exit in PostToolUse is ignored rather than polluting tool result.
	orig := core.TextResult("ok")
	res := host.FireToolResult(context.Background(), "bash", nil, orig, false)
	if len(res.Content) != 1 || res.Content[0].Text != "ok" {
		t.Fatalf("expected exit 127 PostToolUse to leave result unmodified, got %+v", res.Content)
	}

	// Non-2 exit in Stop fails open.
	if d := host.FireBeforeAgentEnd(context.Background(), core.StopContext{}); d != nil {
		t.Fatalf("expected exit 127 Stop hook to fail-open, got %+v", d)
	}
}

func TestDeclarativeHooks_OrphanBackgroundChildKilledOnNormalExit(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "orphan.pid")
	cfg := &DeclarativeConfig{
		PreToolUse: []HookRule{
			{
				Matcher: "*",
				Command: `sleep 30 </dev/null >/dev/null 2>&1 & echo $! > "` + pidFile + `"; exit 0`,
				Timeout: "5s",
			},
		},
	}

	host := NewHost(core.NewRegistry(), nil)
	if err := host.Load(NewDeclarativeExtension(cfg, dir, nil, nil)); err != nil {
		t.Fatal(err)
	}

	if d := host.FireToolCall(context.Background(), "bash", nil); d != nil {
		t.Fatalf("expected allow, got %+v", d)
	}
	assertProcessDead(t, pidFile)
}

func TestDeclarativeHooks_TimeoutKillsProcessGroup(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	cfg := &DeclarativeConfig{
		PreToolUse: []HookRule{
			{
				Matcher: "*",
				Command: `sleep 30 & echo $! > "` + pidFile + `"; wait`,
				Timeout: "200ms",
			},
		},
	}

	host := NewHost(core.NewRegistry(), nil)
	if err := host.Load(NewDeclarativeExtension(cfg, dir, nil, nil)); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	d := host.FireToolCall(context.Background(), "bash", nil)
	elapsed := time.Since(start)
	if d != nil && d.Block {
		t.Fatalf("expected timed-out hook not to block, got %+v", d)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("timeout hook took too long: %v", elapsed)
	}

	assertProcessDead(t, pidFile)
}

func TestDeclarativeHooks_CancelKillsProcessGroupImmediately(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "cancel-child.pid")
	cfg := &DeclarativeConfig{
		PreToolUse: []HookRule{
			{
				Matcher: "*",
				Command: `sleep 30 & echo $! > "` + pidFile + `"; wait`,
				Timeout: "10s",
			},
		},
	}

	host := NewHost(core.NewRegistry(), nil)
	if err := host.Load(NewDeclarativeExtension(cfg, dir, nil, nil)); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		// Wait until child pid is written, then cancel ctx.
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if data, err := os.ReadFile(pidFile); err == nil && strings.TrimSpace(string(data)) != "" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()

	start := time.Now()
	d := host.FireToolCall(ctx, "bash", nil)
	elapsed := time.Since(start)
	if d != nil && d.Block {
		t.Fatalf("expected cancelled hook not to block, got %+v", d)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("cancelled hook took too long: %v", elapsed)
	}

	assertProcessDead(t, pidFile)
}

func assertProcessDead(t *testing.T, pidFile string) {
	t.Helper()
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return // process didn't even get to write pid before dying
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return
	}
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return // ESRCH: process is gone
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("grandchild process %d is still alive after hook timeout/cancel", pid)
}

func TestDeclarativeHooks_LoadValidationAndDegradation(t *testing.T) {
	t.Run("missing file returns nil", func(t *testing.T) {
		dir := t.TempDir()
		cfg, err := LoadProjectDeclarativeConfig(dir, nil)
		if err != nil || cfg != nil {
			t.Fatalf("expected (nil, nil), got (%+v, %v)", cfg, err)
		}
		// Isolate global config dir so user's real ~/.config/moa/hooks.json doesn't affect test.
		t.Setenv("MOA_CONFIG_DIR", t.TempDir())
		if ext := LoadDeclarativeHooks(dir, true, nil, nil); ext != nil {
			t.Fatalf("expected nil extension when no hooks exist, got %T", ext)
		}
	})

	t.Run("invalid JSON degrades cleanly", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("MOA_CONFIG_DIR", t.TempDir())
		if err := os.MkdirAll(filepath.Join(dir, ".moa"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".moa", "hooks.json"), []byte(`{not json`), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadProjectDeclarativeConfig(dir, nil); err == nil {
			t.Fatal("expected error for invalid JSON")
		}
		if ext := LoadDeclarativeHooks(dir, true, nil, nil); ext != nil {
			t.Fatalf("expected nil extension on invalid JSON, got %T", ext)
		}
	})

	t.Run("validation errors", func(t *testing.T) {
		cases := []struct {
			name string
			cfg  DeclarativeConfig
		}{
			{"empty command", DeclarativeConfig{PreToolUse: []HookRule{{Matcher: "bash", Command: "   "}}}},
			{"invalid timeout", DeclarativeConfig{PreToolUse: []HookRule{{Command: "true", Timeout: "nope"}}}},
			{"non-positive timeout", DeclarativeConfig{PostToolUse: []HookRule{{Command: "true", Timeout: "-1s"}}}},
			{"exceeds max timeout", DeclarativeConfig{Stop: []HookRule{{Command: "true", Timeout: "2m"}}}},
			{"bad glob matcher", DeclarativeConfig{PreToolUse: []HookRule{{Matcher: "[", Command: "true"}}}},
			{"bare pipe matcher", DeclarativeConfig{PreToolUse: []HookRule{{Matcher: "|", Command: "true"}}}},
			{"trailing empty pipe branch", DeclarativeConfig{PreToolUse: []HookRule{{Matcher: "edit|", Command: "true"}}}},
			{"leading empty pipe branch", DeclarativeConfig{PreToolUse: []HookRule{{Matcher: "|edit", Command: "true"}}}},
			{"middle empty pipe branch", DeclarativeConfig{PreToolUse: []HookRule{{Matcher: "edit||write", Command: "true"}}}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if err := tc.cfg.Validate(); err == nil {
					t.Fatalf("expected validation error for %s", tc.name)
				}
			})
		}
	})

	t.Run("untrusted project skips project hooks but keeps global hooks", func(t *testing.T) {
		globalDir := t.TempDir()
		t.Setenv("MOA_CONFIG_DIR", globalDir)

		workspace := t.TempDir()
		if err := os.MkdirAll(filepath.Join(workspace, ".moa"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(workspace, ".moa", "hooks.json"),
			[]byte(`{"PreToolUse":[{"matcher":"bash","command":"echo project-block >&2; exit 2"}]}`), 0o644); err != nil {
			t.Fatal(err)
		}

		// Untrusted project with no global hooks -> nil extension.
		if ext := LoadDeclarativeHooks(workspace, false, nil, nil); ext != nil {
			t.Fatalf("expected nil extension for untrusted project, got %T", ext)
		}

		// Add global hook: still loads even when project is untrusted.
		if err := os.WriteFile(filepath.Join(globalDir, "hooks.json"),
			[]byte(`{"PreToolUse":[{"matcher":"read","command":"echo global-only >&2; exit 2"}]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		ext := LoadDeclarativeHooks(workspace, false, nil, nil)
		if ext == nil {
			t.Fatal("expected global hook extension to load for untrusted project")
		}
		host := NewHost(core.NewRegistry(), nil)
		if err := host.Load(ext); err != nil {
			t.Fatal(err)
		}
		if d := host.FireToolCall(context.Background(), "bash", nil); d != nil {
			t.Fatalf("expected untrusted project bash hook not to run, got %+v", d)
		}
		if d := host.FireToolCall(context.Background(), "read", nil); d == nil || d.Reason != "global-only" {
			t.Fatalf("expected global read hook to run, got %+v", d)
		}
	})

	t.Run("symlink escape outside workspace is refused", func(t *testing.T) {
		workspace := t.TempDir()
		outside := t.TempDir()
		outsideHooks := filepath.Join(outside, "hooks.json")
		if err := os.WriteFile(outsideHooks, []byte(`{"PreToolUse":[{"command":"exit 2"}]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(workspace, ".moa"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideHooks, filepath.Join(workspace, ".moa", "hooks.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadProjectDeclarativeConfig(workspace, nil); err == nil {
			t.Fatal("expected symlink escape outside workspace to be refused")
		}
	})

	t.Run("global precedence over project", func(t *testing.T) {
		globalDir := t.TempDir()
		t.Setenv("MOA_CONFIG_DIR", globalDir)
		if err := os.WriteFile(filepath.Join(globalDir, "hooks.json"),
			[]byte(`{"PreToolUse":[{"matcher":"bash","command":"echo global-block >&2; exit 2"}]}`), 0o644); err != nil {
			t.Fatal(err)
		}

		workspace := t.TempDir()
		if err := os.MkdirAll(filepath.Join(workspace, ".moa"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(workspace, ".moa", "hooks.json"),
			[]byte(`{"PreToolUse":[{"matcher":"bash","command":"echo project-block >&2; exit 2"}]}`), 0o644); err != nil {
			t.Fatal(err)
		}

		ext := LoadDeclarativeHooks(workspace, true, nil, nil)
		if ext == nil {
			t.Fatal("expected merged declarative extension")
		}
		host := NewHost(core.NewRegistry(), nil)
		if err := host.Load(ext); err != nil {
			t.Fatal(err)
		}
		d := host.FireToolCall(context.Background(), "bash", nil)
		if d == nil || !d.Block || d.Reason != "global-block" {
			t.Fatalf("expected global hook to take precedence, got %+v", d)
		}
	})
}

func TestDeclarativeHooks_Stop_PayloadCarriesSessionFacts(t *testing.T) {
	dir := t.TempDir()
	payloadFile := filepath.Join(dir, "stop-payload.json")
	cfg := &DeclarativeConfig{Stop: []HookRule{{Command: `cat > "` + payloadFile + `"`, Timeout: "5s"}}}
	host := NewHost(core.NewRegistry(), nil)
	if err := host.Load(NewDeclarativeExtension(cfg, dir, nil, nil)); err != nil {
		t.Fatal(err)
	}
	if d := host.FireBeforeAgentEnd(context.Background(), core.StopContext{
		LastAssistantText: "Done.\n\n## Book delta\n- none",
		SessionRole:       core.SessionRoleOwner,
		HasProjectOwner:   true,
	}); d != nil {
		t.Fatalf("expected allow, got %+v", d)
	}
	raw, err := os.ReadFile(payloadFile)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		LastAssistantText string `json:"last_assistant_text"`
		SessionRole       string `json:"session_role"`
		HasProjectOwner   bool   `json:"has_project_owner"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.LastAssistantText != "Done.\n\n## Book delta\n- none" || got.SessionRole != "owner" || !got.HasProjectOwner {
		t.Fatalf("unexpected stop payload: %s", raw)
	}
}

func TestDeclarativeHooks_PostToolUse_PayloadCarriesToolInput(t *testing.T) {
	dir := t.TempDir()
	payloadFile := filepath.Join(dir, "post-payload.json")
	cfg := &DeclarativeConfig{PostToolUse: []HookRule{{Matcher: "edit", Command: `cat > "` + payloadFile + `"`, Timeout: "5s"}}}
	host := NewHost(core.NewRegistry(), nil)
	if err := host.Load(NewDeclarativeExtension(cfg, dir, nil, nil)); err != nil {
		t.Fatal(err)
	}
	host.FireToolResult(context.Background(), "edit", map[string]any{"path": "pkg/x.go"}, core.TextResult("ok"), false)
	raw, err := os.ReadFile(payloadFile)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		ToolName  string         `json:"tool_name"`
		ToolInput map[string]any `json:"tool_input"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.ToolName != "edit" || got.ToolInput["path"] != "pkg/x.go" {
		t.Fatalf("unexpected PostToolUse payload: %s", raw)
	}
}
