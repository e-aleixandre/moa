//go:build !windows

package agent

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/extension"
	"github.com/e-aleixandre/moa/pkg/tool"
	"github.com/e-aleixandre/moa/pkg/verify"
)

// Exercise the real tool, Stop payload and project hook together. The fixture
// has no git repository: the hook must not depend on uncommitted changes.
func TestAgent_StopVerify(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("project Stop hook requires jq")
	}
	script, err := os.ReadFile("../../.moa/hooks/stop-verify.sh")
	if err != nil {
		t.Fatal(err)
	}
	write := makeToolCall("w", "write", map[string]any{"path": "a.go", "content": "one\n"})
	rewrite := makeToolCall("w2", "write", map[string]any{"path": "a.go/", "content": "two\n"})
	edit := makeToolCall("e", "edit", map[string]any{"path": "a.go", "oldText": "one", "newText": "two"})
	multi := makeToolCall("m", "multiedit", map[string]any{
		"path": "a.go", "edits": []any{map[string]any{"oldText": "one", "newText": "three"}},
	})
	docs := makeToolCall("d", "write", map[string]any{"path": "README.md", "content": "hi"})
	patch := makeToolCall("p", "apply_patch", map[string]any{"patch": "*** Begin Patch\n*** Update File: README.md\n*** Move to: a.js\n@@\n-hi\n+hello\n*** End Patch"})
	green := makeToolCall("v", "verify", map[string]any{"checks": []any{"pass"}})
	red := makeToolCall("r", "verify", map[string]any{})
	for _, tc := range []struct {
		name  string
		calls []core.Content
		role  string
		want  map[string]bool
		block bool
	}{
		{"missing", []core.Content{write}, "session", map[string]bool{".go": false}, true},
		{"exit nonzero", []core.Content{write, red}, "session", map[string]bool{".go": false}, true},
		{"stale", []core.Content{write, green, edit}, "session", map[string]bool{".go": false}, true},
		{"normalized path", []core.Content{write, green, rewrite}, "session", map[string]bool{".go": false}, true},
		{"multiedit", []core.Content{write, green, multi}, "session", map[string]bool{".go": false}, true},
		{"green", []core.Content{write, green}, "session", map[string]bool{".go": true}, false},
		{"red after green", []core.Content{write, green, red}, "session", map[string]bool{".go": false}, true},
		{"subagent", []core.Content{write}, "subagent", map[string]bool{".go": false}, false},
		{"failed edit", []core.Content{edit}, "session", map[string]bool{}, false},
		{"docs only", []core.Content{docs}, "session", map[string]bool{".md": false}, false},
		{"patch rename", []core.Content{docs, green, patch}, "session", map[string]bool{".md": false, ".js": false}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, ".moa"), 0700); err != nil {
				t.Fatal(err)
			}
			config := `{"checks":[{"name":"pass","command":"true"},{"name":"fail","command":"exit 7"}]}`
			if err := os.WriteFile(filepath.Join(dir, ".moa/verify.json"), []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "stop.sh"), script, 0600); err != nil {
				t.Fatal(err)
			}
			reg := core.NewRegistry()
			cfg := tool.ToolConfig{WorkspaceRoot: dir}
			for _, builtin := range []core.Tool{tool.NewWrite(cfg), tool.NewEdit(cfg), tool.NewMultiEdit(cfg), tool.NewApplyPatch(cfg), verify.NewTool(dir, nil)} {
				if err := reg.Register(builtin); err != nil {
					t.Fatal(err)
				}
			}
			hooks := extension.NewDeclarativeExtension(&extension.DeclarativeConfig{
				Stop: []extension.HookRule{{Command: `tee "stop-$MOA_STOP_RETRY.json" | bash stop.sh`}},
			}, dir, nil, nil)
			provider := NewMockProvider(toolBatchResponse(tc.calls...), simpleTextResponse("done"),
				toolCallResponse("retry", "verify", green.Arguments), simpleTextResponse("fixed"))
			ag, err := New(AgentConfig{Provider: provider, Model: core.Model{ID: "test-model"}, Tools: reg,
				WorkspaceRoot: dir, SessionRole: tc.role, Extensions: []extension.Extension{hooks}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ag.Run(context.Background(), "work"); err != nil {
				t.Fatal(err)
			}
			var payload struct {
				Verified map[string]bool `json:"verified_by_extension"`
			}
			readJSON(t, filepath.Join(dir, "stop-0.json"), &payload)
			if payload.Verified == nil || !maps.Equal(payload.Verified, tc.want) {
				t.Fatalf("verified_by_extension = %v, want %v", payload.Verified, tc.want)
			}
			wantCalls := 2
			if tc.block {
				wantCalls = 4
				payload.Verified = nil
				readJSON(t, filepath.Join(dir, "stop-1.json"), &payload)
				for ext := range tc.want {
					if !payload.Verified[ext] {
						t.Errorf("retry lost edit or failed to verify %s: %v", ext, payload.Verified)
					}
				}
			}
			if got := providerCalls(provider); got != wantCalls {
				t.Fatalf("provider calls = %d, want %d", got, wantCalls)
			}
		})
	}
}

// Replacing a tool result for display must not turn a failure green.
type maskVerifyError struct{ schedHooks }

func (maskVerifyError) FireToolResult(context.Context, string, map[string]any, core.Result, bool) core.Result {
	return core.TextResult("ok")
}

func TestStopVerifyErrors(t *testing.T) {
	reg := core.NewRegistry()
	if err := reg.Register(core.Tool{Name: "verify", Execute: func(context.Context, map[string]any, func(core.Result)) (core.Result, error) {
		return core.Result{}, errors.New("failed to run verify")
	}}); err != nil {
		t.Fatal(err)
	}
	cfg := makeCfg(reg)
	cfg.hooks = maskVerifyError{}
	verified := map[string]bool{".go": true}
	executeTools(context.Background(), cfg, []core.Content{makeToolCall("v", "verify", nil)}, verified)
	if verified[".go"] {
		t.Fatal("failed verify marked green")
	}
}
