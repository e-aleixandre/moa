package serve

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/provider/acp"
)

// registerFakeACPAgent configures "fakeagent" as acp_agents would, run by the
// test binary as a generic ACP agent (see fakeacp), wired like moa serve.
func registerFakeACPAgent(t *testing.T) (*acp.Provider, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wire := filepath.Join(t.TempDir(), "wire.log")
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	acp.RegisterConfigured(map[string]core.ACPAgentConfig{"fakeagent": {
		Command: exe,
		Args:    []string{"acp"},
		Env:     map[string]string{"FAKE_AGY": "1", "FAKE_ACP_GENERIC": "1", "FAKE_AGY_MODE": "plain", "FAKE_AGY_LOG": wire},
		Label:   "Fake Agent",
	}}, "test")
	t.Cleanup(func() { acp.RegisterConfigured(nil, "test") })
	p, ok := acp.Lookup("fakeagent")
	if !ok {
		t.Fatal("fakeagent not registered")
	}
	return p, wire
}

// An owner picks an ACP agent's model by "<agent>/<model id>", where the id
// holds "/" itself; the session runs on that agent (not on Antigravity, which
// may offer a model of the same name), with moa's MCP server and the owner's
// context.
func TestSessionsNewRunsOnTheACPAgentOfANestedModelID(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p, wire := registerFakeACPAgent(t)
	mock := newMockProvider(simpleResponseHandler("owner reply"))
	mgr, _ := newAntigravityRoutingManager(t, ctx, func(m core.Model) (core.Provider, error) {
		if ap, ok := acp.Lookup(m.Provider); ok {
			return ap, nil
		}
		return mock, nil
	})
	saveAntigravityHooks(t, p, mgr)

	root := t.TempDir()
	_, ownerSess := ownerWithSession(t, mgr, root, "Winerim")
	const spec = "fakeagent/vendor/neon"
	res := runSessionsTool(t, ownerSess, map[string]any{"action": "new", "cwd": root, "text": "check the build", "title": "on the agent", "task": "none", "model": spec})
	if res.IsError {
		t.Fatalf("sessions new: %s", toolText(res))
	}
	child := liveSessionTitled(t, mgr, "on the agent")
	if child == nil {
		t.Fatalf("no session created: %s", toolText(res))
	}
	if m := child.runtime.Context().Agent.Model(); m.ID != spec || m.Provider != "fakeagent" {
		t.Fatalf("child model = %+v", m)
	}

	deadline := time.Now().Add(15 * time.Second)
	for !strings.Contains(readFile(wire), `"text":"check the build"`) {
		if time.Now().After(deadline) {
			t.Fatalf("the agent never got the prompt:\n%s", readFile(wire))
		}
		time.Sleep(50 * time.Millisecond)
	}
	waitIdle(t, mgr, child.ID)
	w := readFile(wire)
	for _, want := range []string{`"configId":"model","sessionId":"s1","value":"vendor/neon"`, `"name":"moa","url":"http://127.0.0.1:`, `"value":"Bearer `, `"audience":["assistant"]`, "## Integration with moa"} {
		if !strings.Contains(w, want) {
			t.Errorf("wire missing %s:\n%s", want, w)
		}
	}

	// The MCP server the agent was given serves moa's tools for that session.
	setup := mgr.ACPSessionSetup(child.ID)
	tools := mcpToolSet(t, ctx, connectTestAntigravityMCP(t, ctx, setup))
	for _, name := range []string{"book", "tasks", "memory", "verify", "send_file"} {
		if !tools[name] {
			t.Errorf("MCP tools missing %s: %v", name, tools)
		}
	}

	// The UI's create path resolves the same spec; Antigravity's model of
	// the same name stays Antigravity's.
	sess, err := mgr.CreateSession(CreateOpts{Model: spec, CWD: root})
	if err != nil {
		t.Fatal(err)
	}
	if m := sess.runtime.Context().Agent.Model(); m.ID != spec || m.Provider != "fakeagent" {
		t.Fatalf("UI session model = %+v", m)
	}
	if m, ok := core.ResolveModel("antigravity/gemini-4-neon"); !ok || m.Provider != "antigravity" {
		t.Fatalf("antigravity/gemini-4-neon = %+v", m)
	}
}

func readFile(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}
