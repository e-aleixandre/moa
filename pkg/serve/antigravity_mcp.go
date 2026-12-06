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
		"You are running inside moa. Keep using your own built-in tools for repository files, search, and commands. " +
		"moa exposes its session-scoped domain tools (such as `book`, `sessions`, `tasks`, `recall`, `send_file`, `read_session`, `notify`, `ask_user`, and `request_call` when enabled) through the `moa` MCP server; use those MCP tools for moa state instead of accessing internal moa files."
)

var antigravityAlwaysAllowedTools = []string{
	"book",
	"dreaming_undo",
	"moa_docs",
	"notify",
	"read_session",
	"recall",
	"send_file",
	"sessions",
	"tasks",
}

var antigravityAsyncOnlyTools = []string{
	"ask_user",
	"request_call",
}

// antigravityMCPHost manages the loopback-only HTTP MCP listener and per-session
// bearer tokens for sessions running on Antigravity. Zero-value safe.
type antigravityMCPHost struct {
	mu      sync.Mutex
	srv     *http.Server
	baseURL string
	tokens  map[string]string
	closed  bool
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
	if tok := h.tokens[sessionID]; tok != "" {
		return tok, nil
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate antigravity mcp token: %w", err)
	}
	tok := hex.EncodeToString(raw[:])
	if h.tokens == nil {
		h.tokens = make(map[string]string)
	}
	h.tokens[sessionID] = tok
	return tok, nil
}

func (h *antigravityMCPHost) verifyToken(sessionID, got string) bool {
	h.mu.Lock()
	want := h.tokens[sessionID]
	h.mu.Unlock()
	if want == "" || got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1
}

func (h *antigravityMCPHost) revoke(sessionID string) {
	h.mu.Lock()
	delete(h.tokens, sessionID)
	h.mu.Unlock()
}

func (h *antigravityMCPHost) close() {
	h.mu.Lock()
	h.closed = true
	clear(h.tokens)
	srv := h.srv
	h.srv = nil
	h.baseURL = ""
	h.mu.Unlock()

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
	sysAppend := buildAntigravitySystemAppend(sess)
	if len(tools) == 0 && sysAppend == "" {
		return antigravity.SessionConfig{}
	}

	h := sha256.New()
	for _, t := range tools {
		_, _ = fmt.Fprintf(h, "%s\n", t.Name)
	}
	_, _ = fmt.Fprintf(h, "\x00%s", sysAppend)
	digest := hex.EncodeToString(h.Sum(nil))

	cfg := antigravity.SessionConfig{
		SystemAppend: sysAppend,
		ConfigDigest: digest,
	}
	if len(tools) > 0 {
		baseURL, err := m.antigravityMCP.ensureStarted(m)
		if err != nil {
			slog.Warn("antigravity mcp startup failed", "session", sessionID, "error", err)
			return cfg
		}
		tok, err := m.antigravityMCP.tokenFor(sessionID)
		if err != nil {
			slog.Warn("antigravity mcp token generation failed", "session", sessionID, "error", err)
			return cfg
		}
		cfg.MCPServers = []antigravity.MCPServer{{
			Type: "http",
			Name: antigravityMCPServerName,
			URL:  baseURL + "/mcp/" + sessionID,
			Headers: []antigravity.MCPHeader{{
				Name:  "Authorization",
				Value: "Bearer " + tok,
			}},
		}}
		cfg.EagerMCPServers = []string{antigravityMCPServerName}
	}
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

func buildAntigravitySystemAppend(sess *ManagedSession) string {
	if sess == nil || sess.infra.promptSources == nil {
		return ""
	}
	role := strings.TrimSpace(sess.infra.promptSources.OwnerRole())
	book := strings.TrimSpace(sess.infra.promptSources.OwnerBook())
	if role == "" && book == "" {
		return ""
	}
	parts := []string{antigravitySystemFraming}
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
		return buildAntigravityMCPServer(sess)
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
		if !ok || !m.antigravityMCP.verifyToken(id, tok) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		sess, exists := m.Get(id)
		if !exists || sess == nil || sess.closing.Load() || sess.deleted.Load() {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	})
}

func buildAntigravityMCPServer(sess *ManagedSession) *sdkmcp.Server {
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
			callCtx := ctx
			var cancel context.CancelFunc
			var stopWatch func() bool
			if sess.infra.sessionCtx != nil {
				callCtx, cancel = context.WithCancel(ctx)
				stopWatch = context.AfterFunc(sess.infra.sessionCtx, cancel)
			}
			if stopWatch != nil {
				defer stopWatch()
			}
			if cancel != nil {
				defer cancel()
			}

			res, err := t.Execute(callCtx, params, func(core.Result) {})
			if err != nil {
				return &sdkmcp.CallToolResult{
					IsError: true,
					Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: err.Error()}},
				}, nil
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
