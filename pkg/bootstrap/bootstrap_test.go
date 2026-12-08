package bootstrap

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/permission"
	"github.com/e-aleixandre/moa/pkg/skill"
)

// nopProvider is a minimal provider that does nothing (for testing wiring only).
type nopProvider struct{}

func (nopProvider) Stream(context.Context, core.Request) (<-chan core.AssistantEvent, error) {
	ch := make(chan core.AssistantEvent)
	close(ch) // immediately closes — agent won't actually run
	return ch, nil
}

func nopFactory(core.Model) (core.Provider, error) {
	return nopProvider{}, nil
}

func minimalConfig(t *testing.T) SessionConfig {
	t.Helper()
	// BuildSession reads global config, AGENTS.md and memory, and memory's v1
	// migration writes. Point it at a scratch directory so the suite cannot
	// read or modify the developer's real ~/.config/moa.
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	return SessionConfig{
		CWD:             t.TempDir(),
		Model:           core.Model{ID: "test-model", Name: "test"},
		Provider:        nopProvider{},
		ProviderFactory: nopFactory,
		Ctx:             context.Background(),
	}
}

func TestBuildSession_Minimal(t *testing.T) {
	cfg := minimalConfig(t)
	sess, err := BuildSession(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if sess.Agent == nil {
		t.Fatal("expected Agent to be non-nil")
	}
	if sess.ToolReg == nil {
		t.Fatal("expected ToolReg to be non-nil")
	}

	// Check that key builtins are registered. moa_docs is in the list because
	// it is what lets a user who only installed the binary ask how to
	// configure moa: if the registration is dropped, every session silently
	// goes back to answering that from memory.
	for _, name := range []string{"bash", "read", "write", "edit", "grep", "find", "ls", "tasks", "moa_docs"} {
		if _, ok := sess.ToolReg.Get(name); !ok {
			t.Errorf("expected tool %q to be registered", name)
		}
	}
	if _, ok := sess.ToolReg.Get("checkpoint"); ok {
		t.Fatal("normal registry must not contain the internal checkpoint tool")
	}
	for _, spec := range sess.ToolReg.Specs() {
		if spec.Name == "checkpoint" {
			t.Fatal("normal tool specs must not expose checkpoint")
		}
	}
	if strings.Contains(sess.SystemPrompt, "checkpoint") {
		t.Fatal("normal system prompt must not mention checkpoint availability")
	}
}

func TestBuildSession_XAIUnknownThinkingFails(t *testing.T) {
	cfg := minimalConfig(t)
	cfg.Model = core.Model{ID: "grok-4.5", Provider: "xai"}
	cfg.ThinkingLevel = "unknown"
	if _, err := BuildSession(cfg); err == nil {
		t.Fatal("expected invalid xAI thinking error")
	}
}

func TestBuildSession_RequiredFields(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*SessionConfig)
	}{
		{"missing CWD", func(c *SessionConfig) { c.CWD = "" }},
		{"missing Provider", func(c *SessionConfig) { c.Provider = nil }},
		{"missing ProviderFactory", func(c *SessionConfig) { c.ProviderFactory = nil }},
		{"missing Ctx", func(c *SessionConfig) { c.Ctx = nil }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := minimalConfig(t)
			tt.mutate(&cfg)
			_, err := BuildSession(cfg)
			if err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestBuildSession_WithAskUser(t *testing.T) {
	cfg := minimalConfig(t)
	cfg.EnableAskUser = true
	sess, err := BuildSession(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if sess.AskBridge == nil {
		t.Error("expected AskBridge to be non-nil when EnableAskUser=true")
	}
	if _, ok := sess.ToolReg.Get("ask_user"); !ok {
		t.Error("expected ask_user tool to be registered")
	}
}

func TestBuildSession_PermissionModes(t *testing.T) {
	tests := []struct {
		mode     string
		wantGate bool
		wantMode permission.Mode
	}{
		{"yolo", true, permission.ModeYolo},
		{"ask", true, permission.ModeAsk},
		{"auto", true, permission.ModeAuto},
	}

	for _, tt := range tests {
		t.Run(tt.mode, func(t *testing.T) {
			cfg := minimalConfig(t)
			cfg.PermissionMode = tt.mode
			sess, err := BuildSession(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantGate {
				if sess.Gate == nil {
					t.Fatal("expected Gate to be non-nil")
				}
				if sess.Gate.Mode() != tt.wantMode {
					t.Errorf("expected mode %q, got %q", tt.wantMode, sess.Gate.Mode())
				}
			} else {
				if sess.Gate != nil {
					t.Error("expected Gate to be nil for yolo mode")
				}
			}
		})
	}
}

func TestBuildSession_BudgetPropagation(t *testing.T) {
	cfg := minimalConfig(t)
	cfg.Model.Pricing = &core.Pricing{Input: 1.0, Output: 1.0}
	cfg.MaxBudget = 5.0
	sess, err := BuildSession(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if sess.Agent == nil {
		t.Fatal("expected Agent to be non-nil")
	}
}

func TestBuildSession_BeforeWriteHook(t *testing.T) {
	var captured string
	cfg := minimalConfig(t)
	cfg.BeforeWrite = func(path string) error {
		captured = path
		return nil
	}
	sess, err := BuildSession(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// The hook is wired through ToolConfig — we can't easily invoke write
	// without an actual agent run, so just verify the session was created.
	if sess.Agent == nil {
		t.Fatal("expected Agent")
	}
	_ = captured // used only to verify the closure compiles
}

func TestFormatSubagentNotification(t *testing.T) {
	tests := []struct {
		name       string
		status     string
		resultTail string
		wantEmpty  bool
	}{
		{"completed", "completed", "result text", false},
		{"failed", "failed", "error details", false},
		{"cancelled", "cancelled", "", false},
		{"unknown", "unknown_status", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := FormatSubagentNotification("job-1", "do something", tt.status, tt.resultTail, false)
			if tt.wantEmpty && result != "" {
				t.Errorf("expected empty, got %q", result)
			}
			if !tt.wantEmpty && result == "" {
				t.Error("expected non-empty notification")
			}
		})
	}
}

func TestFormatBashNotification(t *testing.T) {
	tests := []struct {
		name        string
		status      string
		output      string
		wantEmpty   bool
		wantContain string
	}{
		{"completed", "completed", "hello world", false, "[bash job completed]"},
		{"failed", "failed", "boom", false, "[bash job failed]"},
		{"cancelled", "cancelled", "", false, "[bash job cancelled]"},
		{"unknown", "unknown_status", "", true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := FormatBashNotification("bash-1", "echo hi", tt.status, tt.output)
			if tt.wantEmpty {
				if result != "" {
					t.Errorf("expected empty, got %q", result)
				}
				return
			}
			if result == "" {
				t.Fatal("expected non-empty notification")
			}
			if !strings.Contains(result, tt.wantContain) {
				t.Errorf("expected %q in %q", tt.wantContain, result)
			}
			if !strings.Contains(result, "Command: echo hi") {
				t.Errorf("expected command header in %q", result)
			}
		})
	}
}

func TestFormatBashNotificationTruncates(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&sb, "line %d\n", i)
	}
	out := FormatBashNotification("bash-2", "seq 200", "completed", sb.String())
	if !strings.Contains(out, "truncated — use bash_status for full output") {
		t.Errorf("expected truncation pointer, got %q", out)
	}
	if strings.Contains(out, "line 0\n") {
		t.Error("expected earliest lines to be dropped")
	}
}

func TestFormatBashNotificationLongCommand(t *testing.T) {
	long := strings.Repeat("x", 300)
	out := FormatBashNotification("bash-3", long+"\nsecond line", "completed", "ok")
	// Header must be a single capped line (no embedded newline from command).
	header := strings.SplitN(out, "\n", 3)
	if len(header) < 2 || !strings.HasPrefix(header[1], "Command: ") {
		t.Fatalf("unexpected header layout: %q", out)
	}
	if strings.Contains(header[1], "second line") {
		t.Error("multi-line command must be reduced to first line")
	}
}

// A forked skill is an ordinary subagent: it reports its result to the parent.
// background means "do not stop the parent", not "hide the outcome from it" —
// a postmortem the parent never reads leaves its recommendations for the user
// to apply by hand. This asserts on the spawn params NewSkillFork builds,
// which is where the suppression flag used to be injected.
func TestNewSkillForkDoesNotSuppressParentNotification(t *testing.T) {
	var got map[string]any
	sub := core.Tool{
		Name: "subagent",
		Execute: func(_ context.Context, params map[string]any, _ func(core.Result)) (core.Result, error) {
			got = params
			return core.TextResult("Job ID: sa-1"), nil
		},
	}

	fork := NewSkillFork(sub)
	if _, err := fork(context.Background(), skill.ForkRequest{Task: "review", Async: true}, nil); err != nil {
		t.Fatal(err)
	}

	if _, suppressed := got["notify"]; suppressed {
		t.Errorf("skill fork must not suppress the parent notification: %+v", got)
	}
	if got["async"] != true {
		t.Errorf("async fork should spawn async: %+v", got)
	}
}

// Low-frequency tools stay behind tool_search on providers that defer; the
// everyday ones must keep their schemas in the request.
func TestBuildSession_DeferredTools(t *testing.T) {
	sess, err := BuildSession(minimalConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"moa_docs", "fetch_content", "apply_patch", "report_friction"} {
		tl, ok := sess.ToolReg.Get(name)
		if !ok || !tl.Deferrable {
			t.Errorf("%s: registered=%v deferrable=%v, want both true", name, ok, tl.Deferrable)
		}
	}
	for _, name := range []string{"bash", "read", "write", "edit", "multiedit", "grep", "tasks"} {
		if tl, ok := sess.ToolReg.Get(name); ok && tl.Deferrable {
			t.Errorf("%s must not be deferred", name)
		}
	}
}
