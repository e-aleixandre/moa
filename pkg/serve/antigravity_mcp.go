package serve

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/provider/antigravity"
)

const (
	antigravityMCPServerName = "moa"
	antigravitySystemFraming = "## Integration with moa\n\n" +
		"You are running inside moa. Keep using your built-in tools for repo files, search, and commands. " +
		"Use the `moa` MCP server's session-scoped tools (`load_skill`, `memory`, `history`, `verify`, `book`, `tasks`, etc.) instead of internal moa files — " +
		"and always use `run_with_secret` for commands prompting for passwords or secrets (never ask for or pass secrets in chat, flags, env vars, or files).\n\n" +
		"Never use agy's built-in `schedule`, `ask_question` or `swarm` tools: they overlap with moa. " +
		"To wait for session reports or user replies, just end your turn (moa wakes you automatically); " +
		"to schedule reminders or recurring work, use `tasks` with `when`; to ask the user, use `ask_user`."
)

var antigravityAlwaysAllowedTools = []string{
	"book",
	"converse",
	"dreaming_undo",
	"history",
	"load_skill",
	"memory",
	"moa_docs",
	"notify",
	"read_session",
	"recall",
	"run_with_secret",
	"send_file",
	"sessions",
	"tasks",
	"verify",
}

var antigravityAsyncOnlyTools = []string{
	"ask_user",
	"request_call",
}

type antigravityMCPSession struct {
	token  string
	ctx    context.Context
	cancel context.CancelFunc
}

// antigravityMCPHost manages the loopback-only HTTP MCP listener and per-session
// bearer tokens for sessions running on Antigravity. Zero-value safe.
type antigravityMCPHost struct {
	mu       sync.Mutex
	srv      *http.Server
	baseURL  string
	sessions map[string]*antigravityMCPSession
	closed   bool
}

func (h *antigravityMCPHost) ensureStarted(m *Manager) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return "", errors.New("antigravity mcp host is shut down")
	}
	if h.srv != nil {
		return h.baseURL, nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("listen antigravity mcp: %w", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp/{id}", m.antigravityMCPHandler())
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	h.srv = srv
	h.baseURL = "http://" + ln.Addr().String()
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Warn("antigravity mcp server stopped unexpectedly", "error", err)
		}
	}()
	return h.baseURL, nil
}

func (h *antigravityMCPHost) tokenFor(sessionID string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return "", errors.New("antigravity mcp host is shut down")
	}
	if entry := h.sessions[sessionID]; entry != nil && entry.token != "" {
		return entry.token, nil
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate antigravity mcp token: %w", err)
	}
	tok := hex.EncodeToString(raw[:])
	if h.sessions == nil {
		h.sessions = make(map[string]*antigravityMCPSession)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.sessions[sessionID] = &antigravityMCPSession{token: tok, ctx: ctx, cancel: cancel}
	return tok, nil
}

func (h *antigravityMCPHost) verifyToken(sessionID, got string) (context.Context, bool) {
	h.mu.Lock()
	entry := h.sessions[sessionID]
	h.mu.Unlock()
	if entry == nil || entry.token == "" || got == "" {
		return nil, false
	}
	if subtle.ConstantTimeCompare([]byte(entry.token), []byte(got)) != 1 {
		return nil, false
	}
	return entry.ctx, true
}

func (h *antigravityMCPHost) revoke(sessionID string) {
	h.mu.Lock()
	entry := h.sessions[sessionID]
	delete(h.sessions, sessionID)
	h.mu.Unlock()
	if entry != nil && entry.cancel != nil {
		entry.cancel()
	}
}

func (h *antigravityMCPHost) close() {
	h.mu.Lock()
	h.closed = true
	cancels := make([]context.CancelFunc, 0, len(h.sessions))
	for _, entry := range h.sessions {
		if entry != nil && entry.cancel != nil {
			cancels = append(cancels, entry.cancel)
		}
	}
	clear(h.sessions)
	srv := h.srv
	h.srv = nil
	h.baseURL = ""
	h.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
}

// AntigravitySessionSetup returns the official ACP extensions (loopback HTTP
// domain MCP server + additive _meta.antigravity.systemPrompt.append context)
// for sessionID.
func (m *Manager) AntigravitySessionSetup(sessionID string) antigravity.SessionConfig {
	sess, ok := m.Get(sessionID)
	if !ok || sess == nil || sess.closing.Load() || sess.deleted.Load() {
		return antigravity.SessionConfig{}
	}
	tools := antigravityAllowlistedTools(sess)
	sysAppend := buildAntigravitySystemAppend(sess, len(tools) > 0)
	if len(tools) == 0 && sysAppend == "" {
		return antigravity.SessionConfig{}
	}

	cfg := antigravity.SessionConfig{
		SystemAppend: sysAppend,
	}
	var mcpURL, mcpTok string
	if len(tools) > 0 {
		baseURL, err := m.antigravityMCP.ensureStarted(m)
		if err != nil {
			slog.Warn("antigravity mcp startup failed", "session", sessionID, "error", err)
		} else if tok, err := m.antigravityMCP.tokenFor(sessionID); err != nil {
			slog.Warn("antigravity mcp token generation failed", "session", sessionID, "error", err)
		} else {
			mcpURL = baseURL + "/mcp/" + sessionID
			mcpTok = tok
			cfg.MCPServers = []antigravity.MCPServer{{
				Type: "http",
				Name: antigravityMCPServerName,
				URL:  mcpURL,
				Headers: []antigravity.MCPHeader{{
					Name:  "Authorization",
					Value: "Bearer " + tok,
				}},
			}}
			cfg.EagerMCPServers = []string{antigravityMCPServerName}
		}
	}

	h := sha256.New()
	for _, t := range tools {
		_, _ = fmt.Fprintf(h, "%s\n", t.Name)
	}
	_, _ = fmt.Fprintf(h, "\x00%s\x00%s\x00%s", sysAppend, mcpURL, mcpTok)
	cfg.ConfigDigest = hex.EncodeToString(h.Sum(nil))
	return cfg
}

func antigravityAllowlistedTools(sess *ManagedSession) []core.Tool {
	if sess == nil || sess.infra.toolReg == nil {
		return nil
	}
	var out []core.Tool
	for _, name := range antigravityAlwaysAllowedTools {
		if t, ok := sess.infra.toolReg.Get(name); ok {
			out = append(out, t)
		}
	}
	if sess.askAsync {
		// Synchronous ask_user/request_call can block past ACP's fixed 3-minute
		// MCP tool call timeout; expose them only when asynchronous questions are active.
		for _, name := range antigravityAsyncOnlyTools {
			if t, ok := sess.infra.toolReg.Get(name); ok {
				out = append(out, t)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func buildAntigravitySystemAppend(sess *ManagedSession, hasTools bool) string {
	if sess == nil {
		return ""
	}
	var agentsMD, skillsIndex, memoryIndex, role, book string
	if src := sess.infra.promptSources; src != nil {
		rawAgents, rawSkills, rawMemory := src.Snapshot()
		agentsMD = strings.TrimSpace(rawAgents)
		skillsIndex = strings.TrimSpace(rawSkills)
		memoryIndex = strings.TrimSpace(rawMemory)
		role = strings.TrimSpace(src.OwnerRole())
		book = strings.TrimSpace(src.OwnerBook())
	}
	if !hasTools && agentsMD == "" && skillsIndex == "" && memoryIndex == "" && role == "" && book == "" {
		return ""
	}
	parts := []string{antigravitySystemFraming}
	if agentsMD != "" {
		parts = append(parts, "# Project Context\n\nProject-specific instructions and guidelines:\n\n"+agentsMD)
	}
	if memoryIndex != "" {
		parts = append(parts, "## Memory\n\nFacts saved from earlier sessions (an index). Read a fact's full text with the memory MCP tool (read action) when its line is relevant:\n\n"+memoryIndex)
	}
	if skillsIndex != "" {
		parts = append(parts, skillsIndex)
	}
	if role != "" {
		parts = append(parts, role)
	}
	if book != "" {
		parts = append(parts, book)
	}
	return strings.Join(parts, "\n\n")
}

func (m *Manager) antigravityMCPHandler() http.Handler {
	mcpHandler := sdkmcp.NewStreamableHTTPHandler(func(r *http.Request) *sdkmcp.Server {
		id := r.PathValue("id")
		sess, ok := m.Get(id)
		if !ok || sess == nil || sess.closing.Load() || sess.deleted.Load() {
			return nil
		}
		return buildAntigravityMCPServer(sess, r.Context())
	}, &sdkmcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if id == "" {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		mcpCtx, valid := m.antigravityMCP.verifyToken(id, tok)
		if !ok || !valid {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		sess, exists := m.Get(id)
		if !exists || sess == nil || sess.closing.Load() || sess.deleted.Load() {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		sess.lifecycle.RLock()
		defer sess.lifecycle.RUnlock()
		if sess.closing.Load() || sess.deleted.Load() {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		// Tie the HTTP request context to mcpCtx so revoke() unwinds in-flight
		// MCP calls holding sess.lifecycle.RLock without cancelling sessionCtx early.
		reqCtx, reqCancel := context.WithCancel(r.Context())
		defer reqCancel()
		if mcpCtx != nil {
			stopRevoke := context.AfterFunc(mcpCtx, reqCancel)
			defer stopRevoke()
		}
		mcpHandler.ServeHTTP(w, r.WithContext(reqCtx))
	})
}

func buildAntigravityMCPServer(sess *ManagedSession, reqCtx context.Context) *sdkmcp.Server {
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: antigravityMCPServerName, Version: "1"}, nil)
	for _, tool := range antigravityAllowlistedTools(sess) {
		t := tool
		spec := t.Spec()
		schema := json.RawMessage(bytes.TrimSpace(spec.Parameters))
		if len(schema) == 0 || string(schema) == "null" {
			schema = json.RawMessage(`{"type":"object"}`)
		}
		server.AddTool(&sdkmcp.Tool{
			Name:        spec.Name,
			Description: spec.Description,
			InputSchema: schema,
		}, func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			params := map[string]any{}
			if req != nil && req.Params != nil {
				if raw := bytes.TrimSpace(req.Params.Arguments); len(raw) > 0 && string(raw) != "null" {
					if err := json.Unmarshal(raw, &params); err != nil {
						return &sdkmcp.CallToolResult{
							IsError: true,
							Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: fmt.Sprintf("invalid arguments: %v", err)}},
						}, nil
					}
				}
			}
			// Stateless StreamableHTTPHandler detaches the HTTP request context inside
			// jsonrpc2, so tie callCtx to reqCtx, sessionCtx, and the active runCtx:
			// if ACP cancels the HTTP call (e.g. its 3-minute MCP timeout), the user
			// presses Stop, or the session closes, blocked tools (run_with_secret
			// broker/PTY, verify, etc.) unwind immediately without leaking.
			callCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			if reqCtx != nil {
				stopReq := context.AfterFunc(reqCtx, cancel)
				defer stopReq()
			}
			if sess.infra.sessionCtx != nil {
				stopSess := context.AfterFunc(sess.infra.sessionCtx, cancel)
				defer stopSess()
			}
			if sess.runtime != nil {
				if runCtx := sess.runtime.Context().ActiveRunContext(); runCtx != nil {
					stopRun := context.AfterFunc(runCtx, cancel)
					defer stopRun()
				}
			}

			// Enforce explicit deny rules and extension OnToolCall hooks (e.g. owner
			// book/action gates) without triggering duplicate ModeAsk prompts.
			if sess.runtime != nil {
				sctx := sess.runtime.Context()
				if gate := sctx.GetGate(); gate != nil {
					if d := gate.CheckDeny(t.Name, params); d != nil && d.Block {
						reason := d.Reason
						if reason == "" {
							reason = "denied by policy"
						}
						return &sdkmcp.CallToolResult{
							IsError: true,
							Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: reason}},
						}, nil
					}
				}
				if hooker, ok := sctx.Agent.(interface {
					FireToolCall(context.Context, string, map[string]any) *core.ToolCallDecision
				}); ok {
					if d := hooker.FireToolCall(callCtx, t.Name, params); d != nil && d.Block {
						reason := d.Reason
						if reason == "" {
							reason = "blocked by hook"
						}
						return &sdkmcp.CallToolResult{
							IsError: true,
							Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: reason}},
						}, nil
					}
				}
			}

			res, err := t.Execute(callCtx, params, func(core.Result) {})
			if err != nil {
				return &sdkmcp.CallToolResult{
					IsError: true,
					Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: err.Error()}},
				}, nil
			}
			if sess.runtime != nil {
				if hooker, ok := sess.runtime.Context().Agent.(interface {
					FireToolResult(context.Context, string, map[string]any, core.Result, bool) core.Result
				}); ok {
					res = hooker.FireToolResult(callCtx, t.Name, params, res, res.IsError)
				}
			}
			return mcpCallToolResult(res), nil
		})
	}
	return server
}

func mcpCallToolResult(res core.Result) *sdkmcp.CallToolResult {
	content := make([]sdkmcp.Content, 0, len(res.Content))
	for _, c := range res.Content {
		switch c.Type {
		case "text":
			content = append(content, &sdkmcp.TextContent{Text: c.Text})
		case "image":
			if raw, err := base64.StdEncoding.DecodeString(c.Data); err == nil {
				content = append(content, &sdkmcp.ImageContent{Data: raw, MIMEType: c.MimeType})
			}
		}
	}
	if len(content) == 0 {
		content = []sdkmcp.Content{&sdkmcp.TextContent{Text: ""}}
	}
	return &sdkmcp.CallToolResult{
		Content: content,
		IsError: res.IsError,
	}
}
