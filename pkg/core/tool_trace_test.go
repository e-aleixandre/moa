package core

import (
	"strings"
	"testing"
)

func TestToolTrace(t *testing.T) {
	longPath := "/tmp/" + strings.Repeat("deep/", 20) + "two  spaces.png"
	image := ImageContent("QUJD", "image/png")
	for _, tc := range []struct {
		name  string
		tool  string
		args  map[string]any
		out   []Content
		isErr bool
		want  string
		human bool
	}{
		{"denial without error prefix", "bash", map[string]any{"command": "publish"},
			[]Content{TextContent("Permission denied: not yet")}, true, "bash publish → Permission denied: not yet", true},
		{"user denial", "bash", map[string]any{"command": "git push --force"},
			[]Content{TextContent("Error: Permission denied: never force-push,\nopen a PR")}, true,
			"bash git push --force → Error: Permission denied: never force-push,\nopen a PR", true},
		{"bare user denial", "bash", map[string]any{"command": "x"},
			[]Content{TextContent("Error: Permission denied: denied by user")}, true,
			"bash x → Error: Permission denied: denied by user", true},
		{"policy denial", "read", map[string]any{"path": ".env"},
			[]Content{TextContent("Error: Permission denied: denied by policy")}, true,
			"read .env → Error: Permission denied: denied by policy", false},
		{"secret denial", "run_with_secret", map[string]any{"command": "sudo x"},
			[]Content{TextContent("Error: The user denied the request; the command did not run.")}, true,
			"run_with_secret sudo x → Error: The user denied the request; the command did not run.", true},
		{"output that mentions a denial", "bash", map[string]any{"command": "x"},
			[]Content{TextContent("Error: Permission denied: publickey")}, false, "bash x", false},
		{"approval feedback", "bash", map[string]any{"command": "make deploy"},
			[]Content{TextContent("noise\nExit code: 2\n\nPermission feedback: only staging,\nnever production")}, false,
			"bash make deploy · Exit code: 2 → Permission feedback: only staging,\nnever production", true},
		{"feedback on an image", "read", map[string]any{"path": "a.png"},
			[]Content{image, TextContent("Permission feedback: crop it")}, false,
			"read a.png · image not in history: read the path again → Permission feedback: crop it", true},
		{"async receipt", "bash", map[string]any{"command": "gh run watch", "async": true},
			[]Content{TextContent("Job ID: bash-f2\nBackground bash started (notified on completion).")}, false,
			"bash gh run watch · Job ID: bash-f2 (started in background)", false},
		{"forked skill receipt", "load_skill", map[string]any{"name": "audit"},
			[]Content{TextContent("Job ID: sa-1\nSubagent started in background.")}, false,
			"load_skill audit · Job ID: sa-1 (started in background)", false},
		{"wait timeout", "bash_wait", map[string]any{"job_id": "bash-f2"},
			[]Content{TextContent("Job bash-f2 still running after timeout.\nCommand: x")}, false,
			"bash_wait bash-f2 · Job bash-f2 still running after timeout.", false},
		{"finished job", "subagent_wait", map[string]any{"job_id": "sa-1"},
			[]Content{TextContent("Status: completed\n\nResult:\nreport")}, false,
			"subagent_wait sa-1 · Status: completed", false},
		{"error", "edit", map[string]any{"path": "a.go"},
			[]Content{TextContent("Error: oldText not found")}, true, "edit a.go · ERROR", false},
		{"success", "edit", map[string]any{"path": "a.go"},
			[]Content{TextContent("Edited a.go")}, false, "edit a.go", false},
		{"kept error", "tasks", map[string]any{"action": "create", "title": ""},
			[]Content{TextContent("Error: bad")}, true, `tasks {"action":"create"} → Error: bad`, false},
		{"image path", "read", map[string]any{"path": longPath},
			[]Content{image}, false, "read " + longPath + " · image not in history: read the path again", false},
		{"image without path", "browser_take_screenshot", nil,
			[]Content{image}, false, "browser_take_screenshot · image not in history", false},
		{"question", "ask_user", map[string]any{"text": "which?"},
			[]Content{TextContent("blue")}, false, `ask_user {"text":"which?"} → blue`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := ToolCallContent("c", tc.tool, tc.args)
			r := Message{Role: "tool_result", ToolCallID: "c", ToolName: tc.tool, IsError: tc.isErr, Content: tc.out}
			if got := toolTrace(c, r); got != tc.want {
				t.Errorf("trace = %q, want %q", got, tc.want)
			}
			if got := toolTraceHuman(c, r); got != tc.human {
				t.Errorf("human = %v, want %v", got, tc.human)
			}
		})
	}
}
