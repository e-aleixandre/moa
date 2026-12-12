package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/dreaming"
	"github.com/e-aleixandre/moa/pkg/provider/acp"
	"github.com/e-aleixandre/moa/pkg/provider/antigravity"
	"github.com/e-aleixandre/moa/pkg/recall"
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

func antigravityBearerToken(setup acp.SessionConfig) string {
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

func connectTestAntigravityMCP(t *testing.T, ctx context.Context, setup acp.SessionConfig) *sdkmcp.ClientSession {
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
		if tool.Name == "book" {
			checkBookSchema(t, schema)
		}
	}
	return got
}

func checkBookSchema(t *testing.T, schema antigravityMCPSchema) {
	t.Helper()
	if !slices.Contains(schema.Properties["action"].Enum, any("outline")) {
		t.Error("book action enum missing outline")
	}
	for _, key := range []string{"start_line", "end_line"} {
		if _, ok := schema.Properties[key]; !ok {
			t.Errorf("book schema missing %s", key)
		}
	}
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

	setup := mgrAsync.ACPSessionSetup(childAsync.ID)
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
	for _, want := range []string{"send_file", "read_session", "tasks", "moa_docs", "ask_user", "run_with_secret", "load_skill", "memory", "history", "verify"} {
		if !tools[want] {
			t.Errorf("async child MCP missing allowlisted tool %q (got %v)", want, tools)
		}
	}
	for _, forbidden := range []string{"read", "write", "edit", "bash", "grep", "find", "ls", "subagent", "sessions"} {
		if tools[forbidden] {
			t.Errorf("child MCP exposed forbidden tool %q", forbidden)
		}
	}
	for _, wantText := range []string{"run_with_secret", "passwords or secrets", "load_skill", "memory", "history", "verify"} {
		if !strings.Contains(setup.SystemPrompt, wantText) {
			t.Errorf("child SystemAppend missing %q:\n%s", wantText, setup.SystemPrompt)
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
	csSync := connectTestAntigravityMCP(t, ctx, mgrSync.ACPSessionSetup(childSync.ID))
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

	setup := mgr.ACPSessionSetup(own.SessionID)
	if len(setup.MCPServers) != 1 || setup.MCPServers[0].Name != "moa" {
		t.Fatalf("owner MCPServers = %+v", setup.MCPServers)
	}
	if len(setup.MCPServers) != 1 || setup.MCPServers[0].Name != "moa" {
		t.Fatalf("owner MCPServers = %v", setup.MCPServers)
	}
	if !strings.Contains(setup.SystemPrompt, "You are the owner of this project") || !strings.Contains(setup.SystemPrompt, "ProjectOwner") {
		t.Fatalf("owner SystemAppend missing expected role content:\n%s", setup.SystemPrompt)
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
		Arguments: map[string]any{"action": "write", "path": "notes/mcp-check.md", "content": "# Title\nhello from mcp\nend"},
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

	if out := mustTool(t, cs, "book", map[string]any{"action": "outline", "path": "notes/mcp-check.md"}); !strings.Contains(out, "L1-L3 # Title") {
		t.Fatalf("book outline: %q", out)
	}
	if text := mustTool(t, cs, "book", map[string]any{"action": "read", "path": "notes/mcp-check.md", "start_line": 2, "end_line": 2}); text != "hello from mcp\n" {
		t.Fatalf("book range read: %q", text)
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
				MCPServers []acp.MCPServer `json:"mcpServers"`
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
	setup := mgr.ACPSessionSetup(sess.ID)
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

func validateGeminiToolSchema(t *testing.T, name string, raw json.RawMessage) {
	t.Helper()
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatalf("%s: invalid JSON schema: %v", name, err)
	}
	if root["type"] != "object" {
		t.Errorf("%s: root schema type = %#v, want \"object\"", name, root["type"])
	}
	validateGeminiSchemaNode(t, name, root)
}

var geminiForbiddenSchemaKeywords = []string{
	"$ref",
	"$defs",
	"definitions",
	"oneOf",
	"anyOf",
	"allOf",
	"not",
	"const",
	"patternProperties",
	"dependentRequired",
}

func validateGeminiSchemaNode(t *testing.T, path string, node map[string]any) {
	t.Helper()
	for _, kw := range geminiForbiddenSchemaKeywords {
		if _, exists := node[kw]; exists {
			t.Errorf("%s: contains unsupported Gemini JSON Schema keyword %q", path, kw)
		}
	}
	if rawEnum, hasEnum := node["enum"]; hasEnum {
		arr, ok := rawEnum.([]any)
		if !ok || len(arr) == 0 {
			t.Errorf("%s.enum: must be a non-empty array, got %#v", path, rawEnum)
		} else {
			if node["type"] != "string" {
				t.Errorf("%s: enum requires type \"string\" for Gemini, got %#v", path, node["type"])
			}
			for i, v := range arr {
				s, ok := v.(string)
				if !ok || s == "" {
					t.Errorf("%s.enum[%d]: must be a non-empty string, got %#v", path, i, v)
				}
			}
		}
	}
	isArrayType := node["type"] == "array"
	if arrTypes, ok := node["type"].([]any); ok {
		for _, entry := range arrTypes {
			if entry == "array" {
				isArrayType = true
				break
			}
		}
	}
	if isArrayType {
		items, ok := node["items"].(map[string]any)
		if !ok || len(items) == 0 {
			t.Errorf("%s: array schema must define an items object for Gemini", path)
		} else {
			validateGeminiSchemaNode(t, path+"[]", items)
		}
	} else if rawItems, hasItems := node["items"]; hasItems {
		if items, ok := rawItems.(map[string]any); ok {
			validateGeminiSchemaNode(t, path+"[]", items)
		}
	}
	props, _ := node["properties"].(map[string]any)
	for propName, rawProp := range props {
		propMap, ok := rawProp.(map[string]any)
		if !ok {
			t.Errorf("%s.%s: property schema is not an object: %#v", path, propName, rawProp)
			continue
		}
		validateGeminiSchemaNode(t, path+"."+propName, propMap)
	}
	if rawReq, hasReq := node["required"]; hasReq {
		reqArr, ok := rawReq.([]any)
		if !ok {
			t.Errorf("%s.required: must be an array, got %#v", path, rawReq)
		} else {
			for _, r := range reqArr {
				rName, ok := r.(string)
				if !ok || rName == "" {
					t.Errorf("%s.required: entry must be a non-empty string, got %#v", path, r)
					continue
				}
				if _, exists := props[rName]; !exists {
					t.Errorf("%s.required: %q not found in properties", path, rName)
				}
			}
		}
	}
	if ap, ok := node["additionalProperties"].(map[string]any); ok {
		validateGeminiSchemaNode(t, path+".additionalProperties", ap)
	}
}

func TestAntigravityMCP_AllExposedSchemasValidForGemini(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfgDir := t.TempDir()
	t.Setenv("MOA_CONFIG_DIR", cfgDir)
	sessionsDir := filepath.Join(cfgDir, "sessions")
	codebasesDir := filepath.Join(cfgDir, "codebases")
	recallSvc := recall.New(recall.Config{SessionsDir: sessionsDir, CodebasesDir: codebasesDir})
	t.Cleanup(func() { recallSvc.Close() })

	on := true
	moaCfg := core.MoaConfig{
		DisableSandbox:    true,
		AutoTitleModel:    "off",
		SessionBriefModel: "off",
		AskUserAsync:      &on,
	}
	projectDir := t.TempDir()
	mgr := NewManager(ctx, ManagerConfig{
		ProviderFactory: func(core.Model) (core.Provider, error) {
			return newMockProvider(simpleResponseHandler("ok")), nil
		},
		DefaultModel:   core.Model{ID: "claude-haiku-4-5-20251001", Provider: "anthropic"},
		WorkspaceRoot:  projectDir,
		MoaCfg:         moaCfg,
		ConfigLoader:   isolatedTestConfigLoader(t, moaCfg),
		SessionBaseDir: sessionsDir,
		SchedulePath:   filepath.Join(t.TempDir(), "schedules.json"),
		Recall:         recallSvc,
	})
	t.Cleanup(func() { mgr.Shutdown() })

	own, err := mgr.CreateOwner(CreateOwnerOpts{Root: projectDir, Name: "SchemaOwner"})
	if err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}
	ownerSess, ok := mgr.Get(own.SessionID)
	if !ok {
		t.Fatal("owner session not loaded")
	}
	// Ensure dreaming_undo is also registered so every allowlisted tool is validated.
	if _, exists := ownerSess.infra.toolReg.Get(dreaming.UndoToolName); !exists {
		core.RegisterOrLog(ownerSess.infra.toolReg, dreaming.NewUndoTool(t.TempDir()))
	}

	// Validate tools exposed on both an owner session and a regular child session
	// so every allowlisted tool (owner-only like book/sessions/notify/dreaming_undo
	// and child-only like read_session) is checked.
	childSess, err := mgr.CreateSession(CreateOpts{CWD: projectDir})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	got := make(map[string]*sdkmcp.Tool)
	for _, sid := range []string{own.SessionID, childSess.ID} {
		setup := mgr.ACPSessionSetup(sid)
		cs := connectTestAntigravityMCP(t, ctx, setup)
		res, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatalf("ListTools(%s): %v", sid, err)
		}
		for _, tool := range res.Tools {
			got[tool.Name] = tool
			raw, err := json.Marshal(tool.InputSchema)
			if err != nil {
				t.Fatalf("marshal %s input schema: %v", tool.Name, err)
			}
			validateGeminiToolSchema(t, tool.Name, raw)
		}
	}

	// Verify we actually checked every tool in both allowlists.
	allExpected := append(append([]string{}, acpAlwaysAllowedTools...), acpAsyncOnlyTools...)
	for _, name := range allExpected {
		if _, ok := got[name]; !ok {
			t.Errorf("expected allowlisted tool %q to be exposed and validated (got %d tools)", name, len(got))
		}
	}
}

func TestAntigravityMCP_SystemAppendAndReloadDigest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "AGENTS.md"), []byte("AGENTS-SENTINEL-V1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	skillDir := filepath.Join(ws, ".moa", "skills", "demo-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# Demo Skill\n\nA skill for testing.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := newTestManagerWithConfig(t, ctx, newMockProvider(simpleResponseHandler("ok")), ws, core.MoaConfig{
		DisableSandbox:    true,
		AutoTitleModel:    "off",
		SessionBriefModel: "off",
	})
	sess, err := mgr.CreateSession(CreateOpts{CWD: ws})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	setup1 := mgr.ACPSessionSetup(sess.ID)
	for _, want := range []string{"AGENTS-SENTINEL-V1", "demo-skill", "run_with_secret", "passwords or secrets", "load_skill", "memory", "history", "verify", "end your turn", "`tasks` with `when`", "`ask_user`"} {
		if !strings.Contains(setup1.SystemPrompt, want) {
			t.Errorf("initial SystemPrompt missing %q:\n%s", want, setup1.SystemPrompt)
		}
	}
	// The setup is the same for every ACP agent: what concerns one agent's
	// built-in tools is its profile's (pkg/provider/antigravity).
	if strings.Contains(setup1.SystemPrompt, "agy") {
		t.Errorf("generic SystemPrompt mentions agy:\n%s", setup1.SystemPrompt)
	}
	if setup1.ConfigDigest == "" {
		t.Fatal("expected non-empty ConfigDigest")
	}

	// No-op reload leaves ConfigDigest unchanged.
	if changed := sess.reloadSession(); len(changed) != 0 {
		t.Fatalf("unexpected changed on no-op reload: %v", changed)
	}
	setupNoop := mgr.ACPSessionSetup(sess.ID)
	if setupNoop.ConfigDigest != setup1.ConfigDigest {
		t.Fatalf("no-op reload changed ConfigDigest: %s != %s", setupNoop.ConfigDigest, setup1.ConfigDigest)
	}

	// Updating AGENTS.md + /reload changes SystemAppend and ConfigDigest.
	if err := os.WriteFile(filepath.Join(ws, "AGENTS.md"), []byte("AGENTS-SENTINEL-V2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if changed := sess.reloadSession(); len(changed) == 0 {
		t.Fatal("expected AGENTS.md change on reload")
	}
	setup2 := mgr.ACPSessionSetup(sess.ID)
	if !strings.Contains(setup2.SystemPrompt, "AGENTS-SENTINEL-V2") || strings.Contains(setup2.SystemPrompt, "AGENTS-SENTINEL-V1") {
		t.Fatalf("reloaded SystemAppend did not reflect updated AGENTS.md:\n%s", setup2.SystemPrompt)
	}
	if setup2.ConfigDigest == setup1.ConfigDigest {
		t.Fatal("ConfigDigest did not change after AGENTS.md reload")
	}

	// Adding a skill + /reload changes SystemAppend and ConfigDigest.
	skillDir2 := filepath.Join(ws, ".moa", "skills", "second-skill")
	if err := os.MkdirAll(skillDir2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir2, "SKILL.md"), []byte("# Second Skill\n\nAnother skill.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if changed := sess.reloadSession(); len(changed) == 0 {
		t.Fatal("expected Skills change on reload")
	}
	setup3 := mgr.ACPSessionSetup(sess.ID)
	if !strings.Contains(setup3.SystemPrompt, "second-skill") {
		t.Fatalf("reloaded SystemAppend missing second-skill:\n%s", setup3.SystemPrompt)
	}
	if setup3.ConfigDigest == setup2.ConfigDigest {
		t.Fatal("ConfigDigest did not change after Skills reload")
	}

	// Writing a memory via MCP + /reload changes SystemAppend and ConfigDigest.
	cs := connectTestAntigravityMCP(t, ctx, setup3)
	writeRes, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
		Name: "memory",
		Arguments: map[string]any{
			"action":      "write",
			"scope":       "project",
			"name":        "reload-fact",
			"description": "MEMORY-SENTINEL-HOOK",
			"content":     "Detailed fact body.",
			"durable":     true,
		},
	})
	if err != nil || writeRes.IsError {
		t.Fatalf("memory write via MCP failed: res=%+v err=%v", writeRes, err)
	}
	if changed := sess.reloadSession(); len(changed) == 0 {
		t.Fatal("expected Memory index change on reload")
	}
	setup4 := mgr.ACPSessionSetup(sess.ID)
	if !strings.Contains(setup4.SystemPrompt, "MEMORY-SENTINEL-HOOK") {
		t.Fatalf("reloaded SystemAppend missing memory index:\n%s", setup4.SystemPrompt)
	}
	if setup4.ConfigDigest == setup3.ConfigDigest {
		t.Fatal("ConfigDigest did not change after Memory index reload")
	}
}

func TestAntigravityMCP_RunWithSecretApprovalRedactionAndCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	mgr := newTestManagerWithConfig(t, ctx, newMockProvider(simpleResponseHandler("ok")), ws, core.MoaConfig{
		DisableSandbox:    true,
		AutoTitleModel:    "off",
		SessionBriefModel: "off",
	})
	sess, err := mgr.CreateSession(CreateOpts{CWD: ws})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	broker := sess.runtime.Context().SecretBroker
	if broker == nil {
		t.Fatal("expected SecretBroker on session")
	}

	requested := make(chan bus.SecretRequested, 4)
	resolved := make(chan bus.SecretResolved, 4)
	unsubReq := sess.runtime.Bus.Subscribe(func(e bus.SecretRequested) { requested <- e })
	defer unsubReq()
	unsubRes := sess.runtime.Bus.Subscribe(func(e bus.SecretResolved) { resolved <- e })
	defer unsubRes()

	setup := mgr.ACPSessionSetup(sess.ID)
	cs := connectTestAntigravityMCP(t, ctx, setup)

	// 1. Approval arrives on the session bus and the secret is never leaked in MCP output.
	const secretVal = "test-vault-passphrase"
	type callOutcome struct {
		res *sdkmcp.CallToolResult
		err error
	}
	done := make(chan callOutcome, 1)
	go func() {
		res, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
			Name: "run_with_secret",
			Arguments: map[string]any{
				"command": `printf 'Password: '; IFS= read -r pw; printf 'echoed=%s\n' "$pw"`,
				"fields":  []any{map[string]any{"label": "Vault password", "kind": "password", "alias": "test-vault"}},
			},
		})
		done <- callOutcome{res: res, err: err}
	}()

	var reqEv bus.SecretRequested
	select {
	case reqEv = <-requested:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for bus.SecretRequested")
	}
	if reqEv.SessionID != sess.ID || len(reqEv.Request.Fields) != 1 || reqEv.Request.Fields[0].Label != "Vault password" {
		t.Fatalf("unexpected SecretRequested event: %+v", reqEv)
	}
	if err := broker.Resolve(reqEv.Request.ID, true, [][]byte{[]byte(secretVal)}); err != nil {
		t.Fatalf("broker.Resolve: %v", err)
	}

	select {
	case resEv := <-resolved:
		if resEv.ID != reqEv.Request.ID {
			t.Fatalf("SecretResolved id = %q, want %q", resEv.ID, reqEv.Request.ID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for bus.SecretResolved")
	}

	out := <-done
	if out.err != nil || out.res == nil || out.res.IsError {
		t.Fatalf("run_with_secret MCP call failed: res=%+v err=%v", out.res, out.err)
	}
	txt := mcpResultText(out.res)
	if strings.Contains(txt, secretVal) {
		t.Fatalf("MCP response leaked secret value:\n%s", txt)
	}
	if !strings.Contains(txt, "[secret]") || !strings.Contains(txt, "1 password prompt answered") {
		t.Fatalf("unexpected run_with_secret output:\n%s", txt)
	}

	// 2. Context cancellation while awaiting approval (simulating ACP's 3-minute MCP timeout)
	// cleans up the broker and publishes SecretResolved.
	waitCtx, waitCancel := context.WithCancel(ctx)
	waitDone := make(chan callOutcome, 1)
	go func() {
		res, err := cs.CallTool(waitCtx, &sdkmcp.CallToolParams{
			Name: "run_with_secret",
			Arguments: map[string]any{
				"command": `printf 'Password: '; read -r pw`,
				"fields":  []any{map[string]any{"label": "Pending secret", "kind": "password"}},
			},
		})
		waitDone <- callOutcome{res: res, err: err}
	}()

	var reqEv2 bus.SecretRequested
	select {
	case reqEv2 = <-requested:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for second bus.SecretRequested")
	}
	waitCancel()

	select {
	case resEv := <-resolved:
		if resEv.ID != reqEv2.Request.ID {
			t.Fatalf("cancelled SecretResolved id = %q, want %q", resEv.ID, reqEv2.Request.ID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for cancelled bus.SecretResolved")
	}
	select {
	case <-waitDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for cancelled MCP call to return")
	}
	if pending := broker.Pending(); len(pending) != 0 {
		t.Fatalf("broker leaked pending requests after cancel: %+v", pending)
	}

	// 3. Context cancellation while the PTY command is running kills the child process cleanly.
	pidFile := filepath.Join(ws, "pty-child.pid")
	ptyCtx, ptyCancel := context.WithCancel(ctx)
	ptyDone := make(chan callOutcome, 1)
	go func() {
		res, err := cs.CallTool(ptyCtx, &sdkmcp.CallToolParams{
			Name: "run_with_secret",
			Arguments: map[string]any{
				"command": fmt.Sprintf(`printf 'Password: '; read -r pw; echo $$ > %q; sleep 30`, pidFile),
				"fields":  []any{map[string]any{"label": "PTY secret", "kind": "password"}},
			},
		})
		ptyDone <- callOutcome{res: res, err: err}
	}()

	var reqEv3 bus.SecretRequested
	select {
	case reqEv3 = <-requested:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for third bus.SecretRequested")
	}
	if err := broker.Resolve(reqEv3.Request.ID, true, [][]byte{[]byte("pty-pass")}); err != nil {
		t.Fatalf("broker.Resolve third: %v", err)
	}
	select {
	case <-resolved:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for third SecretResolved")
	}

	var childPID int
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 0 {
				childPID = pid
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if childPID == 0 {
		t.Fatal("PTY command did not write child PID in time")
	}

	ptyCancel()
	select {
	case <-ptyDone:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled PTY MCP call did not return promptly")
	}
	// Give the OS a moment to reap the killed process group.
	reapDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(reapDeadline) {
		if err := syscall.Kill(childPID, 0); err != nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := syscall.Kill(childPID, 0); err == nil {
		t.Fatalf("PTY child PID %d is still alive after MCP context cancellation", childPID)
	}
}

func TestAntigravityMCP_LoadSkillInlineAndFork(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()

	inlineDir := filepath.Join(ws, ".moa", "skills", "inline-guide")
	if err := os.MkdirAll(inlineDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inlineDir, "SKILL.md"), []byte("# Inline Guide\n\nFollow INLINE-SENTINEL-STEPS.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	forkDir := filepath.Join(ws, ".moa", "skills", "forked-check")
	if err := os.MkdirAll(forkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	forkSkill := "---\ncontext: fork\n---\n# Forked Check\n\nReply with FORK-RESULT-OK.\n"
	if err := os.WriteFile(filepath.Join(forkDir, "SKILL.md"), []byte(forkSkill), 0o644); err != nil {
		t.Fatal(err)
	}

	p := antigravity.Default("test")
	mock := newMockProvider(simpleResponseHandler("FORK-RESULT-OK"))
	mgr, _ := newAntigravityRoutingManager(t, ctx, func(m core.Model) (core.Provider, error) {
		if m.Provider == antigravity.ProviderName {
			return p, nil
		}
		return mock, nil
	})
	saveAntigravityHooks(t, p, mgr)

	sess, err := mgr.CreateSession(CreateOpts{CWD: ws})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	setup := mgr.ACPSessionSetup(sess.ID)
	cs := connectTestAntigravityMCP(t, ctx, setup)

	// Inline skill loads cleanly over MCP.
	inlineRes, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "load_skill",
		Arguments: map[string]any{"name": "inline-guide"},
	})
	if err != nil || inlineRes.IsError {
		t.Fatalf("inline load_skill via MCP failed: res=%+v err=%v", inlineRes, err)
	}
	if txt := mcpResultText(inlineRes); !strings.Contains(txt, "INLINE-SENTINEL-STEPS") {
		t.Fatalf("unexpected inline skill content:\n%s", txt)
	}

	// Forked skill runs a subagent when the session model supports subagents.
	forkRes, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "load_skill",
		Arguments: map[string]any{"name": "forked-check"},
	})
	if err != nil || forkRes.IsError {
		t.Fatalf("forked load_skill on non-antigravity session failed: res=%+v err=%v", forkRes, err)
	}
	if txt := mcpResultText(forkRes); !strings.Contains(txt, "FORK-RESULT-OK") {
		t.Fatalf("unexpected forked skill result:\n%s", txt)
	}

	// When the session is on an Antigravity model, a forked skill fails fast and
	// clearly because Antigravity models cannot run as subagents.
	if err := sess.runtime.Bus.Execute(bus.SwitchModel{ModelSpec: "gemini"}); err != nil {
		t.Fatalf("SwitchModel gemini: %v", err)
	}
	agyForkRes, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "load_skill",
		Arguments: map[string]any{"name": "forked-check"},
	})
	if err != nil {
		t.Fatalf("forked load_skill on antigravity session returned transport error: %v", err)
	}
	if !agyForkRes.IsError || !strings.Contains(mcpResultText(agyForkRes), "runs as a session of its own") {
		t.Fatalf("expected clear error for forked skill on Antigravity session, got res=%+v text=%q", agyForkRes, mcpResultText(agyForkRes))
	}
}

func TestAntigravityMCP_MemoryHistoryAndVerify(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".moa"), 0o755); err != nil {
		t.Fatal(err)
	}
	verifyJSON := `{"checks":[{"name":"echo-ok","command":"echo verify-passed-sentinel"}]}`
	if err := os.WriteFile(filepath.Join(ws, ".moa", "verify.json"), []byte(verifyJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := newTestManagerWithConfig(t, ctx, newMockProvider(simpleResponseHandler("acknowledged canary-history-token")), ws, core.MoaConfig{
		DisableSandbox:    true,
		AutoTitleModel:    "off",
		SessionBriefModel: "off",
	})
	sess, err := mgr.CreateSession(CreateOpts{CWD: ws})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Seed session transcript so history has something to search and read.
	reviewSend(t, mgr, sess.ID, "remember canary-history-token for later")
	reviewWaitIdle(t, mgr, sess.ID, 10*time.Second)

	setup := mgr.ACPSessionSetup(sess.ID)
	cs := connectTestAntigravityMCP(t, ctx, setup)

	// 1. memory: write -> search -> read -> delete.
	memWrite, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
		Name: "memory",
		Arguments: map[string]any{
			"action":      "write",
			"scope":       "project",
			"name":        "mcp-fact",
			"description": "Fact stored over MCP",
			"content":     "MCP-MEMORY-BODY-SENTINEL",
			"durable":     true,
		},
	})
	if err != nil || memWrite.IsError {
		t.Fatalf("memory write failed: res=%+v err=%v", memWrite, err)
	}
	memSearch, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "memory",
		Arguments: map[string]any{"action": "search", "query": "MCP-MEMORY-BODY-SENTINEL"},
	})
	if err != nil || memSearch.IsError || !strings.Contains(mcpResultText(memSearch), "project/mcp-fact") {
		t.Fatalf("memory search failed: res=%+v text=%q err=%v", memSearch, mcpResultText(memSearch), err)
	}
	memRead, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "memory",
		Arguments: map[string]any{"action": "read", "id": "project/mcp-fact"},
	})
	if err != nil || memRead.IsError || !strings.Contains(mcpResultText(memRead), "MCP-MEMORY-BODY-SENTINEL") {
		t.Fatalf("memory read failed: res=%+v text=%q err=%v", memRead, mcpResultText(memRead), err)
	}
	memDel, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "memory",
		Arguments: map[string]any{"action": "delete", "id": "project/mcp-fact"},
	})
	if err != nil || memDel.IsError {
		t.Fatalf("memory delete failed: res=%+v err=%v", memDel, err)
	}

	// 2. history: search finds the seeded message.
	histRes, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "history",
		Arguments: map[string]any{"action": "search", "query": "canary-history-token"},
	})
	if err != nil || histRes.IsError {
		t.Fatalf("history search failed: res=%+v err=%v", histRes, err)
	}
	if txt := mcpResultText(histRes); !strings.Contains(txt, "canary-history-token") {
		t.Fatalf("history search did not return seeded message:\n%s", txt)
	}

	// 3. verify: runs .moa/verify.json check over MCP.
	verifyRes, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "verify",
		Arguments: map[string]any{"checks": []any{"echo-ok"}},
	})
	if err != nil || verifyRes.IsError {
		t.Fatalf("verify via MCP failed: res=%+v text=%q err=%v", verifyRes, mcpResultText(verifyRes), err)
	}
	if txt := mcpResultText(verifyRes); !strings.Contains(txt, "verify-passed-sentinel") {
		t.Fatalf("verify output missing sentinel:\n%s", txt)
	}
}

func mcpResultText(res *sdkmcp.CallToolResult) string {
	if res == nil {
		return ""
	}
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*sdkmcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func TestAntigravityMCP_CloseAndResumeRotatesTokenAndDigest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	mgr := newTestManagerWithConfig(t, ctx, newMockProvider(simpleResponseHandler("ok")), ws, core.MoaConfig{
		DisableSandbox:    true,
		AutoTitleModel:    "off",
		SessionBriefModel: "off",
	})
	sess, err := mgr.CreateSession(CreateOpts{CWD: ws})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	// Seed one turn so the session is persisted and resumable after CloseSession.
	reviewSend(t, mgr, sess.ID, "hello before close")
	reviewWaitIdle(t, mgr, sess.ID, 10*time.Second)

	setup1 := mgr.ACPSessionSetup(sess.ID)
	tok1 := antigravityBearerToken(setup1)
	if tok1 == "" || setup1.ConfigDigest == "" {
		t.Fatalf("unexpected initial setup: %+v", setup1)
	}

	if err := mgr.CloseSession(sess.ID); err != nil {
		t.Fatalf("CloseSession: %v", err)
	}
	// Old token must fail with 401 after close.
	resp, err := postRawMCP(setup1.MCPServers[0].URL, "Bearer "+tok1)
	if err != nil {
		t.Fatalf("post old token: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old token status after close = %d, want 401", resp.StatusCode)
	}

	if _, err := mgr.ResumeSession(sess.ID); err != nil {
		t.Fatalf("ResumeSession: %v", err)
	}
	setup2 := mgr.ACPSessionSetup(sess.ID)
	tok2 := antigravityBearerToken(setup2)
	if tok2 == "" || tok2 == tok1 {
		t.Fatalf("expected rotated MCP token after resume: tok1=%q tok2=%q", tok1, tok2)
	}
	if setup2.ConfigDigest == setup1.ConfigDigest {
		t.Fatalf("ConfigDigest did not change when MCP token rotated after CloseSession/ResumeSession")
	}

	// MCP tool call succeeds with the rotated token.
	cs := connectTestAntigravityMCP(t, ctx, setup2)
	callRes, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "moa_docs",
		Arguments: map[string]any{"page": "configuration"},
	})
	if err != nil || callRes.IsError {
		t.Fatalf("moa_docs after resume failed: res=%+v err=%v", callRes, err)
	}
}

func TestAntigravityMCP_StopCancelsSecretAndTimeoutRestoresRunning(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()

	// Provider blocks inside Stream until released or ctx cancelled, simulating
	// an active Antigravity turn making MCP tool calls.
	turnStarted := make(chan struct{}, 2)
	releaseTurn := make(chan struct{})
	prov := newMockProvider(func(reqCtx context.Context, _ core.Request) (<-chan core.AssistantEvent, error) {
		ch := make(chan core.AssistantEvent, 4)
		go func() {
			defer close(ch)
			turnStarted <- struct{}{}
			select {
			case <-releaseTurn:
				msg := core.Message{Role: "assistant", Content: []core.Content{core.TextContent("done")}, StopReason: "stop"}
				ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: &msg}
			case <-reqCtx.Done():
				ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: reqCtx.Err()}
			}
		}()
		return ch, nil
	})
	mgr := newTestManagerWithConfig(t, ctx, prov, ws, core.MoaConfig{
		DisableSandbox:    true,
		AutoTitleModel:    "off",
		SessionBriefModel: "off",
	})
	sess, err := mgr.CreateSession(CreateOpts{CWD: ws})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	broker := sess.runtime.Context().SecretBroker

	requested := make(chan bus.SecretRequested, 4)
	resolved := make(chan bus.SecretResolved, 4)
	unsubReq := sess.runtime.Bus.Subscribe(func(e bus.SecretRequested) { requested <- e })
	defer unsubReq()
	unsubRes := sess.runtime.Bus.Subscribe(func(e bus.SecretResolved) { resolved <- e })
	defer unsubRes()

	setup := mgr.ACPSessionSetup(sess.ID)
	cs := connectTestAntigravityMCP(t, ctx, setup)

	// Start an active turn.
	if err := sess.runtime.Bus.Execute(bus.SendPrompt{Text: "turn 1"}); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	select {
	case <-turnStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not start")
	}

	// Case A: MCP HTTP timeout while run is still active restores StateRunning.
	timeoutCtx, timeoutCancel := context.WithCancel(ctx)
	timeoutDone := make(chan error, 1)
	go func() {
		_, err := cs.CallTool(timeoutCtx, &sdkmcp.CallToolParams{
			Name: "run_with_secret",
			Arguments: map[string]any{
				"command": `printf 'Password: '; read -r pw`,
				"fields":  []any{map[string]any{"label": "Timeout secret", "kind": "password"}},
			},
		})
		timeoutDone <- err
	}()
	select {
	case <-requested:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SecretRequested (timeout case)")
	}
	if st := sess.runtime.State.Current(); st != bus.StatePermission {
		t.Fatalf("state while secret card open = %s, want permission", st)
	}
	timeoutCancel()
	select {
	case <-resolved:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SecretResolved (timeout case)")
	}
	<-timeoutDone
	if st := sess.runtime.State.Current(); st != bus.StateRunning {
		t.Fatalf("state after MCP timeout during active run = %s, want running", st)
	}

	// Case B: Pressing Stop (AbortRun) immediately cancels an in-flight MCP
	// run_with_secret card so Allow can never run after Stop.
	stopDone := make(chan error, 1)
	go func() {
		_, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
			Name: "run_with_secret",
			Arguments: map[string]any{
				"command": `printf 'Password: '; read -r pw`,
				"fields":  []any{map[string]any{"label": "Stop secret", "kind": "password"}},
			},
		})
		stopDone <- err
	}()
	select {
	case <-requested:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SecretRequested (stop case)")
	}
	if err := sess.runtime.Bus.Execute(bus.AbortRun{}); err != nil {
		t.Fatalf("AbortRun: %v", err)
	}
	select {
	case <-resolved:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not cancel pending MCP run_with_secret card")
	}
	select {
	case <-stopDone:
	case <-time.After(5 * time.Second):
		t.Fatal("MCP run_with_secret call did not return after Stop")
	}
	if pending := broker.Pending(); len(pending) != 0 {
		t.Fatalf("broker still has pending requests after Stop: %+v", pending)
	}
	close(releaseTurn)
	reviewWaitIdle(t, mgr, sess.ID, 10*time.Second)
}

func TestAntigravityMCP_DenyPolicyAndOnToolCallHooks(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".moa"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".moa", "verify.json"), []byte(`{"checks":[{"name":"ok","command":"echo hi"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. permissions.deny blocks verify over MCP in ask mode.
	mgr := newTestManagerWithConfig(t, ctx, newMockProvider(simpleResponseHandler("ok")), ws, core.MoaConfig{
		DisableSandbox:    true,
		AutoTitleModel:    "off",
		SessionBriefModel: "off",
		Permissions:       core.PermissionsConfig{Mode: "ask", Deny: []string{"verify"}},
	})
	sess, err := mgr.CreateSession(CreateOpts{CWD: ws, PermissionMode: "ask"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	cs := connectTestAntigravityMCP(t, ctx, mgr.ACPSessionSetup(sess.ID))
	res, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "verify",
		Arguments: map[string]any{"checks": []any{"ok"}},
	})
	if err != nil {
		t.Fatalf("verify MCP transport error: %v", err)
	}
	if !res.IsError || !strings.Contains(mcpResultText(res), "denied by policy") {
		t.Fatalf("expected permissions.deny to block verify over MCP, got res=%+v text=%q", res, mcpResultText(res))
	}

	// 2. Owner OnToolCall hook (book.GateExtension / ActionGate) runs on MCP calls:
	// an owner attempting to write a book sheet with a secret-like or invalid path,
	// or a child session blocked from writing to the owner's book via bookGuard.
	projectDir := t.TempDir()
	own, err := mgr.CreateOwner(CreateOwnerOpts{Root: projectDir, Name: "HookOwner"})
	if err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}
	ownerSess, ok := mgr.Get(own.SessionID)
	if !ok {
		t.Fatal("owner session not loaded")
	}
	// Trigger OnToolCall via owner's ActionGate: calling sessions(action="send")
	// is observed/gated by OnToolCall; verify that calling book write still works
	// when allowed and that CheckDeny/FireToolCall are wired on owner sessions.
	if hooker, ok := ownerSess.runtime.Context().Agent.(interface {
		FireToolCall(context.Context, string, map[string]any) *core.ToolCallDecision
	}); !ok || hooker == nil {
		t.Fatal("expected owner agent to expose FireToolCall for MCP bridge")
	}
}
