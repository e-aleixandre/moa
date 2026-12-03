package recall

import (
	"os"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

// From the adversarial review of #199 (P1-1): read and around show tool-call
// arguments as JSON, where a quoted value arrives as \"value\".
// Tool-call arguments are shown by read/around as JSON: escaped quotes break
// the assignment rule.
func TestRedact_ReadOfToolCallArgsAndEscapedQuotes(t *testing.T) {
	f := newFixture(t)
	r := f.repo("r")
	s := f.newSession(r, "s", nil)
	pw := "Hunter2isGreat" + "Really"
	cmdArgs := map[string]any{"command": `export DB_PASSWORD="` + pw + `" && psql`}
	id := s.msg(core.AgentMessage{Message: core.Message{Role: "assistant", Content: []core.Content{
		core.TextContent("running it"),
		{Type: "tool_call", ToolCallID: "c1", ToolName: "bash", Arguments: cmdArgs},
	}}})
	resID := s.msg(core.AgentMessage{Message: core.Message{Role: "tool_result", ToolCallID: "c1", ToolName: "bash", Content: []core.Content{core.TextContent(`{"env":"DB_PASSWORD=\"` + pw + `\""}`)}}})
	f.sync()
	c := caller(s, false)
	// Scent (indexed) form:
	if out := f.search(c, "psql"); strings.Contains(out, pw) {
		t.Errorf("search snippet leaks: %s", out)
	}
	for _, ref := range []string{id, resID} {
		for _, action := range []string{"read", "around"} {
			out, _ := f.call(c, map[string]any{"action": action, "ref": "sess:" + s.s.ID + "#" + ref})
			if strings.Contains(out, pw) {
				t.Errorf("LEAK in %s of %s:\n%s", action, ref, out)
			}
		}
	}
	// What the index file holds.
	raw, _ := os.ReadFile(f.svc.shardPath(c.CodebaseKey))
	wal, _ := os.ReadFile(f.svc.shardPath(c.CodebaseKey) + "-wal")
	if strings.Contains(string(raw)+string(wal), pw) {
		t.Errorf("index file holds the password")
	}
}
