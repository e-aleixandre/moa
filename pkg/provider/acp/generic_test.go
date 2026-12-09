package acp

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// startGeneric registers "fakeagent" from an acp_agents entry, run by the
// fake as an agent without Antigravity's extensions (FAKE_ACP_GENERIC).
func startGeneric(t *testing.T) (*Provider, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	wire := dir + "/wire.log"
	t.Setenv("MOA_CONFIG_DIR", dir)
	RegisterConfigured(map[string]core.ACPAgentConfig{"fakeagent": {
		Command: exe,
		Args:    []string{"acp"},
		Env:     map[string]string{"FAKE_AGY": "1", "FAKE_ACP_GENERIC": "1", "FAKE_AGY_LOG": wire},
		Label:   "Fake Agent",
	}}, "test")
	t.Cleanup(func() { RegisterConfigured(nil, "test") })
	p, ok := Lookup("fakeagent")
	if !ok {
		t.Fatal("fakeagent not registered")
	}
	cwd := t.TempDir()
	p.CWD = func(string) string { return cwd }
	return p, wire
}

func genericRequest(t *testing.T, sessionID, model string, msgs ...core.Message) core.Request {
	return genericRequestAt(t, sessionID, model, "medium", msgs...)
}

func genericRequestAt(t *testing.T, sessionID, model, level string, msgs ...core.Message) core.Request {
	t.Helper()
	m, ok := core.ResolveModel(model)
	if !ok {
		t.Fatalf("model %q does not resolve", model)
	}
	return core.Request{
		Model:    m,
		Messages: msgs,
		Options:  core.StreamOptions{PromptCacheKey: core.PromptCacheKey(sessionID), ThinkingLevel: level},
	}
}

// wireCalls returns the params of every request of method on the wire.
func wireCalls(wire, method string) []json.RawMessage {
	var out []json.RawMessage
	for _, line := range strings.Split(readWire(wire), "\n") {
		var rpc struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal([]byte(line), &rpc) == nil && rpc.Method == method {
			out = append(out, rpc.Params)
		}
	}
	return out
}

// A configured agent runs with no code of its own: moa's MCP server goes in
// session/new as an HTTP server with its bearer header, moa's context as the
// first prompt's assistant-audience block, the model and effort through the
// options the agent advertised (model values with "/" included), and its
// permission request as an approval card under the generic tool names.
func TestGenericAgentTurn(t *testing.T) {
	p, wire := startGeneric(t)
	p.SessionSetup = func(id string) SessionConfig {
		return SessionConfig{
			MCPServers:   []MCPServer{{Type: "http", Name: "moa", URL: "http://127.0.0.1:1/mcp/" + id, Headers: []MCPHeader{{Name: "Authorization", Value: "Bearer tok-1"}}}},
			SystemPrompt: "You are the owner of project X.",
			ConfigDigest: "d1",
		}
	}
	user := core.NewUserMessage("list files")
	ch, err := p.Stream(context.Background(), genericRequest(t, "g1", "fakeagent/vendor/carbon", user))
	if err != nil {
		t.Fatal(err)
	}
	msg, text := drain(t, ch)
	if text != "hello" || msg.StopReason != "tool_use" || msg.Provider != "fakeagent" {
		t.Fatalf("first leg: %q %q %q", text, msg.StopReason, msg.Provider)
	}
	call := msg.Content[len(msg.Content)-1]
	if call.ToolName != core.ACPApprovalTool || call.Arguments["agent"] != "Fake Agent" || call.Arguments["title"] != "Run ls" {
		t.Fatalf("call = %+v", call)
	}
	tool, ok := core.ProviderTool(p, call.ToolName)
	if !ok || tool.Label != "Fake Agent" {
		t.Fatalf("approval tool = %+v, %v", tool, ok)
	}
	if _, ok := core.ProviderTool(p, MirrorTool); ok {
		t.Fatal("a generic agent must not resolve Antigravity's tools")
	}
	res, err := tool.Execute(core.WithToolCallID(context.Background(), call.ToolCallID), nil, nil)
	if err != nil || res.IsError || res.Content[0].Text != "file.txt" {
		t.Fatalf("result = %+v, %v", res, err)
	}
	ch, err = p.Stream(context.Background(), genericRequest(t, "g1", "fakeagent/vendor/carbon", user, *msg, core.NewToolResultMessage(call.ToolCallID, call.ToolName, res.Content, false)))
	if err != nil {
		t.Fatal(err)
	}
	if _, text := drain(t, ch); text != "done" {
		t.Fatalf("second leg: %q", text)
	}

	w := readWire(wire)
	if !strings.Contains(w, `{"argv":["acp"]}`) {
		t.Fatalf("argv:\n%s", w)
	}
	var open struct {
		MCPServers []MCPServer     `json:"mcpServers"`
		Meta       json.RawMessage `json:"_meta"`
	}
	news := wireCalls(wire, "session/new")
	if len(news) != 1 || json.Unmarshal(news[0], &open) != nil {
		t.Fatalf("session/new:\n%s", w)
	}
	if len(open.MCPServers) != 1 || open.MCPServers[0].Type != "http" || open.MCPServers[0].Headers[0].Value != "Bearer tok-1" || len(open.Meta) != 0 {
		t.Fatalf("session/new params = %s", news[0])
	}
	if !strings.Contains(w, `"configId":"effort","sessionId":"s1","value":"medium"`) || !strings.Contains(w, `{"state":{"level":"medium","model":"carbon"}}`) {
		t.Fatalf("model and effort not set:\n%s", w)
	}
	var prompt struct {
		Prompt []struct {
			Text        string `json:"text"`
			Annotations struct {
				Audience []string `json:"audience"`
			} `json:"annotations"`
		} `json:"prompt"`
	}
	prompts := wireCalls(wire, "session/prompt")
	if len(prompts) != 1 || json.Unmarshal(prompts[0], &prompt) != nil || len(prompt.Prompt) != 2 {
		t.Fatalf("prompts:\n%s", w)
	}
	sys, said := prompt.Prompt[0], prompt.Prompt[1]
	if !strings.Contains(sys.Text, "You are the owner of project X.") || !slices.Equal(sys.Annotations.Audience, []string{"assistant"}) {
		t.Fatalf("context block = %+v", sys)
	}
	if said.Text != "list files" || said.Annotations.Audience != nil {
		t.Fatalf("user block = %+v", said)
	}

	// The models it advertised are moa models, with their own efforts.
	m, ok := core.ResolveModel("fakeagent/vendor/neon")
	if !ok || m.Name != "Gemini 4 Neon (Fake Agent)" {
		t.Fatalf("learned model = %+v, %v", m, ok)
	}
	if got := core.ReasoningEffortsForModel(m); strings.Join(got, ",") != "Low,Medium,High,Extra" {
		t.Fatalf("efforts = %v", got)
	}
}

// An agent that runs its calls without asking is mirrored as it goes; the
// permission mode does not change its command line, so switching it does
// not restart the agent.
func TestGenericAgentWithoutPermissionRequests(t *testing.T) {
	p, wire := startGeneric(t)
	t.Setenv("FAKE_ACP_NO_PERMISSION", "1")
	full := false
	p.FullAccess = func(string) bool { return full }
	user := core.NewUserMessage("list files")
	ch, err := p.Stream(context.Background(), genericRequest(t, "g2", "fakeagent", user))
	if err != nil {
		t.Fatal(err)
	}
	msg, _ := drain(t, ch)
	call := msg.Content[len(msg.Content)-1]
	if msg.StopReason != "tool_use" || call.ToolName != core.ACPMirrorTool {
		t.Fatalf("message = %+v", msg)
	}
	tool, _ := core.ProviderTool(p, call.ToolName)
	res, err := tool.Execute(core.WithToolCallID(context.Background(), call.ToolCallID), nil, nil)
	if err != nil || res.Content[0].Text != "file.txt" {
		t.Fatalf("result = %+v, %v", res, err)
	}
	ch, err = p.Stream(context.Background(), genericRequest(t, "g2", "fakeagent", user, *msg, core.NewToolResultMessage(call.ToolCallID, call.ToolName, res.Content, false)))
	if err != nil {
		t.Fatal(err)
	}
	m2, text := drain(t, ch)
	if text != "done" {
		t.Fatalf("rest of the turn: %q", text)
	}
	full = true
	ch, err = p.Stream(context.Background(), genericRequest(t, "g2", "fakeagent", user, *msg, core.NewToolResultMessage(call.ToolCallID, call.ToolName, res.Content, false), *m2, core.NewUserMessage("again")))
	if err != nil {
		t.Fatal(err)
	}
	drain(t, ch)
	if n := strings.Count(readWire(wire), `{"argv":`); n != 1 {
		t.Fatalf("processes = %d, want 1 (yolo needs no restart)", n)
	}
	// The default model leaves the choice to the agent (the fake's is neon).
	if !strings.Contains(readWire(wire), `{"state":{"level":"medium","model":"neon"}}`) {
		t.Fatalf("the default model must keep the agent's:\n%s", readWire(wire))
	}
}

// After a restart, an agent that offers session/load (not resume) reopens the
// conversation: the history it replays does not reach moa, and the context
// it was already given is not sent again.
func TestGenericAgentReopensWithSessionLoad(t *testing.T) {
	p, wire := startGeneric(t)
	t.Setenv("FAKE_AGY_MODE", "plain")
	p.SessionSetup = func(string) SessionConfig {
		return SessionConfig{SystemPrompt: "Owner context.", ConfigDigest: "d1"}
	}
	u1 := core.NewUserMessage("first")
	ch, err := p.Stream(context.Background(), genericRequest(t, "g3", "fakeagent/vendor/neon", u1))
	if err != nil {
		t.Fatal(err)
	}
	m1, _ := drain(t, ch)
	p.CloseSession("g3") // moa restarted, or the agent idled out

	ch, err = p.Stream(context.Background(), genericRequest(t, "g3", "fakeagent/vendor/neon", u1, *m1, core.NewUserMessage("second")))
	if err != nil {
		t.Fatal(err)
	}
	_, text := drain(t, ch)
	if text != "reply" {
		t.Fatalf("reply after reopening = %q (the replayed history leaked)", text)
	}
	loads := wireCalls(wire, "session/load")
	if len(loads) != 1 || !strings.Contains(string(loads[0]), `"sessionId":"s1"`) {
		t.Fatalf("session/load:\n%s", readWire(wire))
	}
	if n := len(wireCalls(wire, "session/new")); n != 1 {
		t.Fatalf("session/new = %d, want 1", n)
	}
	prompts := wireCalls(wire, "session/prompt")
	if len(prompts) != 2 || !strings.Contains(string(prompts[0]), "Owner context.") || strings.Contains(string(prompts[1]), "Owner context.") {
		t.Fatalf("context sent again after reopening:\n%s", readWire(wire))
	}
	if !strings.Contains(string(prompts[1]), `"text":"second"`) || strings.Contains(string(prompts[1]), `"text":"first"`) {
		t.Fatalf("second prompt = %s", prompts[1])
	}

	// It compacts with the command it advertised.
	if err := p.CompactContext(context.Background(), core.PromptCacheKey("g3")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readWire(wire), `"text":"/compact"`) {
		t.Fatal("no /compact sent")
	}
}

// A newly configured agent's models are listed before any session runs on it.
func TestDiscoverLearnsModelsOfConfiguredAgents(t *testing.T) {
	startGeneric(t)
	if _, ok := core.ResolveModel("fakeagent/vendor/carbon"); !ok {
		t.Fatal("an explicit model resolves before discovery")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	Discover(ctx)
	m, ok := core.ResolveModel("fakeagent/vendor/carbon")
	if !ok || m.Name != "Gemini 4 Carbon (Fake Agent)" {
		t.Fatalf("after discovery: %+v, %v", m, ok)
	}
	var names []string
	for _, e := range core.ListModels() {
		if e.Model.Provider == "fakeagent" {
			names = append(names, e.Model.ID)
		}
	}
	slices.Sort(names)
	want := []string{"fakeagent", "fakeagent/vendor/carbon", "fakeagent/vendor/neon", "fakeagent/vendor/orchestrator"}
	if !slices.Equal(names, want) {
		t.Fatalf("listed = %v, want %v", names, want)
	}
	if _, err := os.Stat(testAgentModels("fakeagent")); err != nil {
		t.Fatalf("catalog not cached: %v", err)
	}
	// Unregistering removes the agent and its models.
	RegisterConfigured(nil, "test")
	if _, ok := core.ResolveModel("fakeagent/vendor/carbon"); ok || core.IsAgentProvider("fakeagent") {
		t.Fatal("agent still registered")
	}
}

func testAgentModels(name string) string {
	a := Agent{Name: name}
	return a.statePath("models")
}

// A model the agent does not offer is refused, not replaced by the agent's
// current one: that could run on another plan's quota.
func TestGenericAgentRefusesAModelItDoesNotOffer(t *testing.T) {
	p, wire := startGeneric(t)
	_, err := p.Stream(context.Background(), genericRequest(t, "g4", "fakeagent/other/neon", core.NewUserMessage("hi")))
	if err == nil || !strings.Contains(err.Error(), `Fake Agent doesn't offer the model "other/neon"`) {
		t.Fatalf("err = %v", err)
	}
	if len(wireCalls(wire, "session/prompt")) != 0 {
		t.Fatal("a prompt was sent")
	}
}
