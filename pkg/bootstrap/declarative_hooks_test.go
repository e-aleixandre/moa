package bootstrap

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestBuildSession_DeclarativeHooks_WiredAndDegradesCleanly(t *testing.T) {
	t.Run("valid .moa/hooks.json wires PreToolUse and PostToolUse", func(t *testing.T) {
		cfg := minimalConfig(t)
		moaDir := filepath.Join(cfg.CWD, ".moa")
		if err := os.MkdirAll(moaDir, 0o755); err != nil {
			t.Fatal(err)
		}
		hooksJSON := `{
			"PreToolUse": [
				{"matcher": "bash", "command": "echo no-bash >&2; exit 2", "timeout": "5s"}
			],
			"PostToolUse": [
				{"matcher": "edit", "command": "echo post-edit-note", "timeout": "5s"}
			]
		}`
		if err := os.WriteFile(filepath.Join(moaDir, "hooks.json"), []byte(hooksJSON), 0o644); err != nil {
			t.Fatal(err)
		}

		sess, err := BuildSession(cfg)
		if err != nil {
			t.Fatalf("BuildSession failed: %v", err)
		}

		// PreToolUse blocks bash and allows read.
		d := sess.Agent.FireToolCall(context.Background(), "bash", map[string]any{"command": "ls"})
		if d == nil || !d.Block || d.Reason != "no-bash" {
			t.Fatalf("expected bash to be blocked with 'no-bash', got %+v", d)
		}
		if d := sess.Agent.FireToolCall(context.Background(), "read", map[string]any{"path": "a.go"}); d != nil {
			t.Fatalf("expected read to be allowed, got %+v", d)
		}

		// PostToolUse appends feedback for edit.
		res := sess.Agent.FireToolResult(context.Background(), "edit", core.TextResult("edited"), false)
		if len(res.Content) != 2 || !strings.Contains(res.Content[1].Text, "post-edit-note") {
			t.Fatalf("expected post-edit-note feedback, got %+v", res.Content)
		}
	})

	t.Run("invalid .moa/hooks.json degrades cleanly without breaking session", func(t *testing.T) {
		cfg := minimalConfig(t)
		moaDir := filepath.Join(cfg.CWD, ".moa")
		if err := os.MkdirAll(moaDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(moaDir, "hooks.json"), []byte(`{invalid json`), 0o644); err != nil {
			t.Fatal(err)
		}

		sess, err := BuildSession(cfg)
		if err != nil {
			t.Fatalf("expected BuildSession to degrade cleanly on invalid hooks.json, got %v", err)
		}
		if d := sess.Agent.FireToolCall(context.Background(), "bash", nil); d != nil {
			t.Fatalf("expected no block when hooks.json is invalid, got %+v", d)
		}
	})
}
