package serve

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/provider/antigravity"
)

type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (b bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if b.token != "" {
		clone.Header.Set("Authorization", "Bearer "+b.token)
	}
	rt := b.base
	if rt == nil {
		rt = http.DefaultTransport
	}
	return rt.RoundTrip(clone)
}

func antigravityBearerToken(setup antigravity.SessionConfig) string {
	if len(setup.MCPServers) == 0 {
		return ""
	}
	for _, h := range setup.MCPServers[0].Headers {
		if strings.EqualFold(h.Name, "Authorization") {
			tok, _ := strings.CutPrefix(h.Value, "Bearer ")
			return tok
		}
	}
	return ""
}

func connectTestAntigravityMCP(t *testing.T, ctx context.Context, setup antigravity.SessionConfig) *sdkmcp.ClientSession {
	t.Helper()
	if len(setup.MCPServers) == 0 {
		t.Fatal("expected at least one MCP server in SessionConfig")
	}
	tok := antigravityBearerToken(setup)
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test-agy", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &sdkmcp.StreamableClientTransport{
		Endpoint:             setup.MCPServers[0].URL,
		HTTPClient:           &http.Client{Transport: bearerTransport{token: tok}},
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("connect MCP client to %s: %v", setup.MCPServers[0].URL, err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func mcpToolSet(t *testing.T, ctx context.Context, cs *sdkmcp.ClientSession) map[string]bool {
	t.Helper()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	got := make(map[string]bool, len(res.Tools))
	for _, tool := range res.Tools {
		got[tool.Name] = true
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatalf("marshal %s input schema: %v", tool.Name, err)
		}
		var schema antigravityMCPSchema
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("decode %s input schema: %v", tool.Name, err)
		}
		schema.checkEnums(t, tool.Name)
	}
	return got
}

type antigravityMCPSchema struct {
	Properties map[string]antigravityMCPSchema `json:"properties"`
	Items      *antigravityMCPSchema           `json:"items"`
	Enum       []any                           `json:"enum"`
}

func (s antigravityMCPSchema) checkEnums(t *testing.T, path string) {
	t.Helper()
	// An empty enum value in one declaration can prevent Gemini from starting any turn.
	for i, v := range s.Enum {
		if v == nil || v == "" {
			t.Errorf("%s.enum[%d]: use omission for optional values, not %#v", path, i, v)
		}
	}
	for name, p := range s.Properties {
		p.checkEnums(t, path+"."+name)
	}
	if s.Items != nil {
		s.Items.checkEnums(t, path+"[]")
	}
}

func postRawMCP(url, authHeader string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	return (&http.Client{Timeout: 3 * time.Second}).Do(req)
}

func TestAntigravityMCP_AuthAndAllowlist(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	on, off := true, false

	// Manager with async questions enabled.
	mgrAsync := newTestManagerWithConfig(t, ctx, newMockProvider(simpleResponseHandler("ok")), t.TempDir(), core.MoaConfig{
		DisableSandbox:    true,
		AutoTitleModel:    "off",
		SessionBriefModel: "off",
		AskUserAsync:      &on,
	})
	childAsync, err := mgrAsync.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if !childAsync.askAsync {
		t.Fatal("expected askAsync = true when MOA_CONFIG_DIR and AskUserAsync=true are set")
	}

	setup := mgrAsync.AntigravitySessionSetup(childAsync.ID)
	if len(setup.MCPServers) != 1 || setup.MCPServers[0].Name != "moa" {
		t.Fatalf("unexpected child MCP setup: %+v", setup)
	}
	endpoint := setup.MCPServers[0].URL

	// Missing / wrong bearer token is rejected with 401.
	for _, auth := range []string{"", "Bearer wrong-token", "Basic xyz"} {
		resp, err := postRawMCP(endpoint, auth)
		if err != nil {
			t.Fatalf("raw MCP request (%q): %v", auth, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("auth %q status = %d, want 401", auth, resp.StatusCode)
		}
	}

	cs := connectTestAntigravityMCP(t, ctx, setup)
	tools := mcpToolSet(t, ctx, cs)
	for _, want := range []string{"send_file", "read_session", "tasks", "moa_docs", "ask_user"} {
		if !tools[want] {
			t.Errorf("async child MCP missing allowlisted tool %q (got %v)", want, tools)
		}
	}
	for _, forbidden := range []string{"read", "write", "edit", "bash", "grep", "find", "ls", "subagent", "sessions", "verify"} {
		if tools[forbidden] {
			t.Errorf("child MCP exposed forbidden tool %q", forbidden)
		}
	}

	// Verify real domain tool call over loopback MCP.
	callRes, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "moa_docs",
		Arguments: map[string]any{"page": "configuration"},
	})
	if err != nil || callRes.IsError {
		t.Fatalf("moa_docs call failed: res=%+v err=%v", callRes, err)
	}

	// Blocking ask_user must NOT be exposed over MCP because ACP times out at 3 minutes.
	mgrSync := newTestManagerWithConfig(t, ctx, newMockProvider(simpleResponseHandler("ok")), t.TempDir(), core.MoaConfig{
		DisableSandbox:    true,
		AutoTitleModel:    "off",
		SessionBriefModel: "off",
		AskUserAsync:      &off,
	})
	childSync, err := mgrSync.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if childSync.askAsync {
		t.Fatal("expected askAsync = false when AskUserAsync=false")
	}
	csSync := connectTestAntigravityMCP(t, ctx, mgrSync.AntigravitySessionSetup(childSync.ID))
	syncTools := mcpToolSet(t, ctx, csSync)
	if syncTools["ask_user"] || syncTools["request_call"] {
		t.Fatalf("blocking ask_user/request_call exposed when askAsync=false: %v", syncTools)
	}
}

func TestAntigravityMCP_OwnerToolsRevocationAndSwitch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	p := antigravity.Default("test")
	mock := newMockProvider(
		simpleResponseHandler("owner sonnet reply 1"),
		simpleResponseHandler("owner sonnet reply 2"),
	)
	mgr, wire := newAntigravityRoutingManager(t, ctx, func(m core.Model) (core.Provider, error) {
		if m.Provider == antigravity.ProviderName {
			return p, nil
		}
		return mock, nil
	})
	saveAntigravityHooks(t, p, mgr)

	projectDir := t.TempDir()
	own, err := mgr.CreateOwner(CreateOwnerOpts{Root: projectDir, Name: "ProjectOwner"})
	if err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}

	setup := mgr.AntigravitySessionSetup(own.SessionID)
	if len(setup.MCPServers) != 1 || setup.MCPServers[0].Name != "moa" {
		t.Fatalf("owner MCPServers = %+v", setup.MCPServers)
	}
	if len(setup.EagerMCPServers) != 1 || setup.EagerMCPServers[0] != "moa" {
		t.Fatalf("owner EagerMCPServers = %v", setup.EagerMCPServers)
	}
	if !strings.Contains(setup.SystemAppend, "You are the owner of this project") || !strings.Contains(setup.SystemAppend, "ProjectOwner") {
		t.Fatalf("owner SystemAppend missing expected role content:\n%s", setup.SystemAppend)
	}

	cs := connectTestAntigravityMCP(t, ctx, setup)
	tools := mcpToolSet(t, ctx, cs)
	for _, want := range []string{"book", "sessions", "tasks", "send_file", "moa_docs"} {
		if !tools[want] {
			t.Errorf("owner MCP missing %q (got %v)", want, tools)
		}
	}
	for _, forbidden := range []string{"read", "write", "edit", "bash", "grep", "find", "ls", "subagent"} {
		if tools[forbidden] {
			t.Errorf("owner MCP exposed coding/subagent tool %q", forbidden)
		}
	}

	// Write and read back a book sheet via MCP.
	writeRes, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "book",
		Arguments: map[string]any{"action": "write", "path": "notes/mcp-check.md", "content": "hello from mcp"},
	})
	if err != nil || writeRes.IsError {
		t.Fatalf("book write via MCP failed: res=%+v err=%v", writeRes, err)
	}
	readRes, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "book",
		Arguments: map[string]any{"action": "read", "path": "notes/mcp-check.md"},
	})
	if err != nil || readRes.IsError {
		t.Fatalf("book read via MCP failed: res=%+v err=%v", readRes, err)
	}
	txt, _ := readRes.Content[0].(*sdkmcp.TextContent)
	if txt == nil || !strings.Contains(txt.Text, "hello from mcp") {
		t.Fatalf("unexpected book read text: %#v", readRes.Content)
	}

	// Call sessions list via MCP.
	sessRes, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "sessions",
		Arguments: map[string]any{"action": "list"},
	})
	if err != nil || sessRes.IsError {
		t.Fatalf("sessions list via MCP failed: res=%+v err=%v", sessRes, err)
	}

	// Owner conversation switches Sonnet -> Gemini -> Sonnet end-to-end.
	ownerSess, ok := mgr.Get(own.SessionID)
	if !ok {
		t.Fatal("owner session not loaded")
	}
	reviewSend(t, mgr, own.SessionID, "owner planning on sonnet")
	reviewWaitIdle(t, mgr, own.SessionID, 10*time.Second)

	if err := ownerSess.runtime.Bus.Execute(bus.SwitchModel{ModelSpec: "gemini"}); err != nil {
		t.Fatalf("owner switch sonnet -> gemini: %v", err)
	}
	reviewSend(t, mgr, own.SessionID, "owner review on gemini")
	reviewWaitIdle(t, mgr, own.SessionID, 10*time.Second)

	wBytes, err := os.ReadFile(wire)
	if err != nil {
		t.Fatalf("read wire.log: %v", err)
	}
	w := string(wBytes)
	if !strings.Contains(w, `"--process-per-session"`) {
		t.Errorf("wire log missing --process-per-session:\n%s", w)
	}
	var sawNewWithExt, sawPromptWithBridge bool
	for _, line := range strings.Split(w, "\n") {
		var rpc struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal([]byte(line), &rpc) != nil {
			continue
		}
		switch rpc.Method {
		case "session/new":
			var np struct {
				MCPServers []antigravity.MCPServer `json:"mcpServers"`
				Meta       struct {
					Antigravity struct {
						EagerMCPServers []string `json:"eagerMcpServers"`
						SystemPrompt    struct {
							Append string `json:"append"`
						} `json:"systemPrompt"`
					} `json:"antigravity"`
				} `json:"_meta"`
			}
			if json.Unmarshal(rpc.Params, &np) == nil {
				if len(np.MCPServers) == 1 && np.MCPServers[0].Name == "moa" &&
					len(np.Meta.Antigravity.EagerMCPServers) == 1 &&
					strings.Contains(np.Meta.Antigravity.SystemPrompt.Append, "You are the owner of this project") {
					sawNewWithExt = true
				}
			}
		case "session/prompt":
			var sp struct {
				Prompt []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			}
			if json.Unmarshal(rpc.Params, &sp) == nil && len(sp.Prompt) >= 2 {
				joined := sp.Prompt[0].Text + "\n" + sp.Prompt[1].Text
				if strings.Contains(joined, "<prior_conversation_context>") &&
					strings.Contains(joined, "owner planning on sonnet") &&
					strings.Contains(joined, "owner review on gemini") {
					sawPromptWithBridge = true
				}
			}
		}
	}
	if !sawNewWithExt {
		t.Errorf("owner session/new missing mcpServers or _meta.antigravity.systemPrompt.append:\n%s", filepath.Base(wire))
	}
	if !sawPromptWithBridge {
		t.Errorf("owner session/prompt missing prior_conversation_context bridge:\n%s", w)
	}

	if err := ownerSess.runtime.Bus.Execute(bus.SwitchModel{ModelSpec: "sonnet"}); err != nil {
		t.Fatalf("owner switch gemini -> sonnet: %v", err)
	}
	reviewSend(t, mgr, own.SessionID, "back to sonnet")
	reviewWaitIdle(t, mgr, own.SessionID, 10*time.Second)

	// CloseSession revokes the owner session's bearer token.
	endpoint := setup.MCPServers[0].URL
	tok := antigravityBearerToken(setup)
	if err := mgr.CloseSession(own.SessionID); err != nil {
		t.Fatalf("CloseSession owner: %v", err)
	}
	resp, err := postRawMCP(endpoint, "Bearer "+tok)
	if err != nil {
		t.Fatalf("post after CloseSession: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status after CloseSession = %d, want 401", resp.StatusCode)
	}
}

func TestAntigravityMCP_ShutdownClosesServer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	moaCfg := core.MoaConfig{
		DisableSandbox:    true,
		AutoTitleModel:    "off",
		SessionBriefModel: "off",
	}
	mgr := NewManager(ctx, ManagerConfig{
		ProviderFactory: func(core.Model) (core.Provider, error) {
			return newMockProvider(simpleResponseHandler("ok")), nil
		},
		DefaultModel:   core.Model{ID: "claude-haiku-4-5-20251001", Provider: "anthropic"},
		WorkspaceRoot:  t.TempDir(),
		MoaCfg:         moaCfg,
		ConfigLoader:   isolatedTestConfigLoader(t, moaCfg),
		SessionBaseDir: t.TempDir(),
		SchedulePath:   filepath.Join(t.TempDir(), "schedules.json"),
	})
	sess, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		mgr.Shutdown()
		t.Fatal(err)
	}
	setup := mgr.AntigravitySessionSetup(sess.ID)
	if len(setup.MCPServers) == 0 {
		mgr.Shutdown()
		t.Fatal("expected MCP server in setup")
	}
	endpoint := setup.MCPServers[0].URL
	tok := antigravityBearerToken(setup)

	mgr.Shutdown()
	if resp, err := postRawMCP(endpoint, "Bearer "+tok); err == nil {
		_ = resp.Body.Close()
		t.Fatalf("expected connection error after Shutdown, got status %d", resp.StatusCode)
	}
}
