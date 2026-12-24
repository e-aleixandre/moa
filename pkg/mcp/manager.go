package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/e-aleixandre/moa/pkg/attachment"
	"github.com/e-aleixandre/moa/pkg/auth"
	"github.com/e-aleixandre/moa/pkg/core"
)

const serverStartTimeout = 15 * time.Second

// toolLifecycleWait bounds how long a tool call waits for its server's start,
// restart or enable in progress: the connect deadline plus a margin.
var toolLifecycleWait = serverStartTimeout + 5*time.Second

var errLifecycleWait = errors.New("timed out waiting for the connection")

// lockWithin acquires mu unless ctx ends or d passes first.
func lockWithin(ctx context.Context, mu *sync.Mutex, d time.Duration) error {
	if mu.TryLock() {
		return nil
	}
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errLifecycleWait
		case <-tick.C:
			if mu.TryLock() {
				return nil
			}
		}
	}
}

// remoteToolCallTimeout caps a tool call against a REMOTE server when the
// caller's context carries no deadline. A local stdio server dies with its
// process, so a hung call there resolves itself; a remote peer can accept the
// request and never answer, which would block the agent run forever. The cap is
// deliberately generous — legitimate remote tools may do slow work — it exists
// only so a dead endpoint cannot wedge a session permanently.
var remoteToolCallTimeout = 10 * time.Minute

// ToolPrefix is the namespace prefix for MCP tool names ("mcp__<server>__<tool>").
// Exported so other packages can detect MCP tools without hardcoding the prefix.
const ToolPrefix = "mcp__"

// ServerToolPrefix returns the sanitized name prefix shared by every registered
// tool of a given server, so callers can match a server's tools in a registry.
// It mirrors the sanitization wrapTool applies, so it stays correct even for
// server names containing characters that get rewritten.
func ServerToolPrefix(server string) string {
	return sanitizeToolName(ToolPrefix + server + "__")
}

// ServerState is the lifecycle state of a single MCP server, surfaced to the UI.
type ServerState string

const (
	// StateReady means the server is connected and its tools are callable.
	StateReady ServerState = "ready"
	// StateIdle retains discovered tools but has no live connection.
	StateIdle ServerState = "idle"
	// StateFailed means the server never connected (or a restart failed).
	StateFailed ServerState = "failed"
	// StateExited means the server was connected but its process has since died.
	StateExited ServerState = "exited"
	// StateRestarting means a restart is in progress.
	StateRestarting ServerState = "restarting"
	// StateStarting means an enable is in progress (initial connect after being
	// disabled). Distinct from restarting so the UI doesn't imply a prior run.
	StateStarting ServerState = "starting"
	// StateDisabling means a disable is in progress: the process tree is being
	// torn down. It exists so we never report a server as fully disabled while
	// its resources are still being released.
	StateDisabling ServerState = "disabling"
	// StateDisabled means the server is configured but intentionally not
	// running (no process, no tools). It is an expected state, not a failure.
	StateDisabled ServerState = "disabled"
	// StateAuthRequired means a remote server answered 401 and only the user
	// can fix it by authorizing moa (see ServerStatus.AuthAction).
	StateAuthRequired ServerState = "auth_required"
)

// authRequiredMessage is the error shown for StateAuthRequired; the UI offers
// the Connect/Reconnect action next to it.
const authRequiredMessage = "sign-in required"

// ServerStatus is an immutable snapshot of one server's health, for the UI.
type ServerStatus struct {
	Name        string      `json:"name"`
	State       ServerState `json:"state"`
	ToolCount   int         `json:"tool_count"`
	ToolNames   []string    `json:"tool_names,omitempty"`
	Error       string      `json:"error,omitempty"`
	Lazy        bool        `json:"lazy"`
	IdleTimeout string      `json:"idle_timeout"`
	// AuthAction is set only in StateAuthRequired: "connect" when moa has
	// never been authorized for this server, "reconnect" when it had been.
	AuthAction string `json:"auth_action,omitempty"`
	// OAuthAuthenticated reports that this live connection uses stored OAuth
	// credentials rather than only configured static headers.
	OAuthAuthenticated bool `json:"oauth_authenticated,omitempty"`
	// StartedAt is when the server last connected; zero if it never has.
	StartedAt time.Time `json:"started_at,omitempty"`
	// ChangedAt is when the state last changed.
	ChangedAt time.Time `json:"changed_at,omitempty"`
}

// Manager owns MCP client sessions and their lifecycle.
//
// It is safe for concurrent use: tool calls run the moment the agent schedules
// them, while restarts and exit-detection mutate server state from other
// goroutines. Callers observe changes through the OnChange callback (set once
// before Start) plus Status snapshots.
type Manager struct {
	logger *slog.Logger
	cwd    string

	// Close cancels pending initialization/discovery without changing how
	// already connected sessions are shut down.
	closeCtx     context.Context
	stopConnects context.CancelFunc

	mu       sync.Mutex
	servers  []*serverSession // stable order = config discovery order
	byName   map[string]*serverSession
	configs  map[string]core.MCPServer // last config per server, for restart
	onChange func(ServerStatus)        // notified on any state transition (may be nil)
	closed   bool
	// seed is a restored session's snapshot of the tools it was offering,
	// by server; nil when there is none (see SeedTools).
	seed map[string][]ToolDef

	// oauthStore holds the OAuth tokens of remote servers; process-wide, so an
	// authorization done from one session reaches every manager.
	oauthStore *auth.MCPOAuthStore
	// startCtx is the Start context, reused for reconnects after sign-in.
	startCtx context.Context
	// unsubscribeOAuth stops store notifications; set by Start, run by Close.
	unsubscribeOAuth        func()
	unsubscribeOAuthSignOut func()
}

// serverSession holds one MCP server subprocess and its live connection. The
// connection lives behind the mutex so a restart can swap it without the tool
// closures (which route through the session by name) capturing a dead
// generation.
type serverSession struct {
	name        string
	lazy        bool
	idleTimeout string

	// lifecycle serializes an entire start/restart/close transition for this
	// server: teardown of the old process, the dial, and the final state write.
	// It is deliberately coarser than mu — which only guards the short snapshot
	// of fields — so two restarts (or a restart racing Close) can never both
	// spawn a process and orphan one, while Status() can still read state under
	// mu without blocking on a 15s dial.
	lifecycle sync.Mutex

	mu      sync.Mutex
	cmd     *exec.Cmd
	client  *sdkmcp.Client
	session *sdkmcp.ClientSession
	state   ServerState
	// remote records the transport of the last connect, so a tool call can tell
	// a remote peer (which may hang indefinitely) from a local subprocess.
	remote    bool
	err       string
	tools     []toolInfo
	startedAt time.Time
	changedAt time.Time
	// gen increments on every (re)connect. The exit watcher captures the gen it
	// was started for and ignores its notification if a newer generation has
	// already taken over — so a slow Wait() from an old process can't clobber
	// the state of a fresh restart.
	gen       uint64
	active    int
	idleTimer *time.Timer
	idleSeq   uint64
	used      bool
	lostState bool

	// oauth is the handler of the live remote connection, so a late auth-loss
	// callback can tell whether it still refers to the current connection.
	oauth *oauthHandler
	// authAction is reported with StateAuthRequired ("connect"/"reconnect").
	authAction string
	// oauthAuthenticated distinguishes a live OAuth connection from one that
	// succeeded solely with configured static headers.
	oauthAuthenticated bool
}

// toolInfo is the discovered metadata for one MCP tool, kept so tools can be
// rebuilt (identically) after a restart without re-listing.
type toolInfo struct {
	name        string
	description string
	params      json.RawMessage
}

// ToolDef is one MCP tool exactly as a server listed it: its own name (not
// the prefixed registry name), description and input schema bytes.
type ToolDef struct {
	Name        string
	Description string
	Params      json.RawMessage
}

func toolInfosFromDefs(defs []ToolDef) []toolInfo {
	out := make([]toolInfo, 0, len(defs))
	for _, d := range defs {
		out = append(out, toolInfo{name: d.Name, description: d.Description, params: d.Params})
	}
	return out
}

// SeedTools gives Start a restored session's snapshot of the tools it was
// offering, by server. Start offers exactly those for each configured server
// (none for a server absent from it) until the server answers. A nil seed
// keeps the default: no tools before the handshake, except a lazy server's
// discovery cache. Call it before Start.
func (m *Manager) SeedTools(seed map[string][]ToolDef) {
	m.mu.Lock()
	m.seed = seed
	m.mu.Unlock()
}

type cachedTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Params      json.RawMessage `json:"params"`
}

func (m *Manager) toolsCachePath(name string, cfg core.MCPServer) string {
	root, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	cwd, err := filepath.Abs(m.cwd)
	if err != nil {
		return ""
	}
	// The hash includes the entire configuration, including credentials. Only
	// its digest is written to the filesystem; raw config is never persisted.
	key, err := json.Marshal(struct {
		Version int            `json:"version"`
		Name    string         `json:"name"`
		CWD     string         `json:"cwd"`
		Config  core.MCPServer `json:"config"`
	}{1, name, cwd, cfg})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(key)
	return filepath.Join(root, "moa", "mcp-tools", hex.EncodeToString(sum[:])+".json")
}

func (m *Manager) loadTools(name string, cfg core.MCPServer) ([]toolInfo, bool) {
	if cfg.IsRemote() {
		return nil, false
	}
	path := m.toolsCachePath(name, cfg)
	if path == "" {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	var cached []cachedTool
	if err := json.NewDecoder(f).Decode(&cached); err != nil || cached == nil {
		return nil, false
	}
	tools := make([]toolInfo, 0, len(cached))
	for _, t := range cached {
		if t.Name == "" || (len(t.Params) > 0 && !json.Valid(t.Params)) {
			return nil, false
		}
		tools = append(tools, toolInfo{t.Name, t.Description, t.Params})
	}
	return tools, true
}

func (m *Manager) saveTools(name string, cfg core.MCPServer, tools []toolInfo) {
	if !cfg.Lazy || cfg.IsRemote() {
		return
	}
	path := m.toolsCachePath(name, cfg)
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	cached := make([]cachedTool, 0, len(tools))
	for _, t := range tools {
		cached = append(cached, cachedTool{t.name, t.description, t.params})
	}
	data, err := json.Marshal(cached)
	if err != nil {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".metadata-*")
	if err != nil {
		return
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return
	}
	_, err = f.Write(data)
	if err != nil {
		_ = f.Close()
		return
	}
	if err = f.Close(); err != nil {
		return
	}
	_ = os.Rename(f.Name(), path)
}

func stopIdleLocked(s *serverSession) {
	s.idleSeq++
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
}

func (m *Manager) armIdle(sess *serverSession, cfg core.MCPServer) {
	if cfg.IsRemote() {
		return
	}
	d, err := time.ParseDuration(cfg.IdleTimeout)
	if err != nil || d <= 0 {
		return
	}
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return
	}
	sess.mu.Lock()
	if sess.active != 0 || sess.state != StateReady || sess.session == nil {
		sess.mu.Unlock()
		return
	}
	stopIdleLocked(sess)
	seq := sess.idleSeq
	sess.idleTimer = time.AfterFunc(d, func() {
		sess.lifecycle.Lock()
		defer sess.lifecycle.Unlock()
		m.mu.Lock()
		closed := m.closed
		m.mu.Unlock()
		if closed {
			return
		}
		sess.mu.Lock()
		valid := sess.idleSeq == seq && sess.state == StateReady && sess.active == 0
		sess.mu.Unlock()
		if valid {
			m.parkIdle(sess)
		}
	})
	sess.mu.Unlock()
}

// parkIdle requires lifecycle, preserving tool metadata and registry specs.
func (m *Manager) parkIdle(sess *serverSession) {
	sess.mu.Lock()
	if sess.state != StateReady || sess.active != 0 {
		sess.mu.Unlock()
		return
	}
	stopIdleLocked(sess)
	sess.gen++
	sess.lostState = sess.used
	sess.used = false
	oldSession, oldCmd := sess.session, sess.cmd
	sess.session, sess.cmd, sess.client, sess.oauth = nil, nil, nil, nil
	sess.oauthAuthenticated = false
	sess.state = StateIdle
	sess.changedAt = time.Now()
	st := sess.statusLocked()
	sess.mu.Unlock()
	if oldSession != nil {
		_ = oldSession.Close()
	}
	if oldCmd != nil {
		killProcGroup(oldCmd)
	}
	m.notify(st)
}

// NewManager creates a Manager whose servers run in cwd. Pass nil for the
// default logger; an empty cwd inherits the process working directory.
func NewManager(logger *slog.Logger, cwd string) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	closeCtx, stopConnects := context.WithCancel(context.Background())
	return &Manager{
		logger:       logger,
		cwd:          cwd,
		closeCtx:     closeCtx,
		stopConnects: stopConnects,
		byName:       map[string]*serverSession{},
	}
}

// SetOAuthStore replaces the OAuth token store. It must be called before
// Start; tests use it to point at a temporary file. Without it, Start opens
// the default store only when some server is remote.
func (m *Manager) SetOAuthStore(s *auth.MCPOAuthStore) {
	m.mu.Lock()
	m.oauthStore = s
	m.mu.Unlock()
}

// OAuthStore returns the store this manager reads OAuth tokens from.
func (m *Manager) OAuthStore() *auth.MCPOAuthStore {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.oauthStore
}

// ServerURL returns the endpoint of a configured remote server; ok is false
// for an unknown or command-based server.
func (m *Manager) ServerURL(name string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg, ok := m.configs[name]
	if !ok || !cfg.IsRemote() {
		return "", false
	}
	return cfg.URL, true
}

// OnChange registers a callback fired whenever a server's state changes
// (connect, exit, restart). It must be set before Start and is not called
// concurrently for the same server. A nil callback disables notifications.
func (m *Manager) OnChange(fn func(ServerStatus)) {
	m.mu.Lock()
	m.onChange = fn
	m.mu.Unlock()
}

// Start registers every configured server and begins connecting them in the
// background. It returns without waiting for the handshake: a slow server
// (Playwright spawning Chromium) must not block opening a saved session.
// Call WaitSettled when the caller needs tools or a terminal state.
//
// initiallyDisabled names servers that are configured but must not be spawned:
// they get a StateDisabled placeholder (visible in Status, no process, no
// tools) so the UI can offer to enable them. A nil map starts everything.
func (m *Manager) Start(ctx context.Context, servers map[string]core.MCPServer, initiallyDisabled map[string]bool) {
	// Parallel start: a slow server no longer serializes the 15s timeout behind
	// every other one. Names are sorted for a stable server order in the UI.
	names := make([]string, 0, len(servers))
	var defaultStore *auth.MCPOAuthStore
	for name, cfg := range servers {
		names = append(names, name)
		if cfg.IsRemote() && defaultStore == nil && m.OAuthStore() == nil {
			defaultStore = auth.DefaultMCPOAuthStore()
		}
	}
	sortStrings(names)
	// A restored session's own snapshot says which tools it was offering, so
	// they are offered again right away, byte for byte, instead of waiting
	// for (or racing) the handshake: changing them would rewrite the prompt
	// cache. Without a snapshot, lazy servers fall back to their discovery
	// cache.
	m.mu.Lock()
	seed := m.seed
	m.mu.Unlock()
	cached := make(map[string][]toolInfo)
	for _, name := range names {
		if initiallyDisabled[name] {
			continue
		}
		if seed != nil {
			if defs, ok := seed[name]; ok && len(defs) > 0 {
				cached[name] = toolInfosFromDefs(defs)
			}
			continue
		}
		if servers[name].Lazy && !servers[name].IsRemote() {
			if tools, ok := m.loadTools(name, servers[name]); ok {
				cached[name] = tools
			}
		}
	}

	// One critical section with Close: either Close already ran and nothing
	// is registered or subscribed, or Close will see and undo all of it.
	now := time.Now()
	sessions := make([]*serverSession, len(names))
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.configs = make(map[string]core.MCPServer, len(servers))
	for name, cfg := range servers {
		m.configs[name] = cfg
	}
	m.startCtx = ctx
	if m.oauthStore == nil {
		m.oauthStore = defaultStore
	}
	if m.oauthStore != nil && m.unsubscribeOAuth == nil {
		m.unsubscribeOAuth = m.oauthStore.Subscribe(m.onOAuthAuthorized)
		m.unsubscribeOAuthSignOut = m.oauthStore.SubscribeSignOut(m.onOAuthSignedOut)
	}
	for i, name := range names {
		var sess *serverSession
		cfg := servers[name]
		if initiallyDisabled[name] {
			sess = newDisabledSession(name, cfg)
		} else {
			sess = &serverSession{name: name, lazy: cfg.Lazy, idleTimeout: cfg.IdleTimeout, state: StateStarting, changedAt: now}
			if tools, ok := cached[name]; ok {
				sess.tools = tools
				if cfg.Lazy && !cfg.IsRemote() {
					sess.state = StateIdle
				}
			}
		}
		sessions[i] = sess
		m.servers = append(m.servers, sess)
		m.byName[name] = sess
	}
	m.mu.Unlock()

	for i, name := range names {
		sess := sessions[i]
		st := sess.status()
		if st.State == StateDisabled {
			m.logger.Info("MCP server disabled", "server", st.Name)
			m.notify(st)
			continue
		}
		m.notify(st)
		cfg := servers[name]
		if sess.state == StateStarting {
			// Taken here, not in the goroutine: a call to a cached tool made
			// before the handshake runs then waits for it on this lock instead
			// of finding the server still starting.
			sess.lifecycle.Lock()
			go m.finishStart(ctx, sess, cfg)
		}
	}
}

// WaitSettled blocks until every server has left a transient state
// (starting/restarting/disabling), or ctx is done. Failed and ready both count
// as settled: the handshake finished, even if it failed.
func (m *Manager) WaitSettled(ctx context.Context) error {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if m.settled() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (m *Manager) settled() bool {
	for _, st := range m.Status() {
		switch st.State {
		case StateStarting, StateRestarting, StateDisabling:
			return false
		}
	}
	return true
}

// finishStart connects a server whose lifecycle lock Start already holds.
func (m *Manager) finishStart(ctx context.Context, sess *serverSession, cfg core.MCPServer) {
	defer sess.lifecycle.Unlock()

	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return
	}

	if err := m.connect(ctx, sess, cfg); err != nil {
		m.setConnectFailed(sess, cfg, err)
		st := sess.status()
		m.logger.Warn("MCP server failed to start", "server", st.Name, "error", st.Error)
		m.notify(st)
		return
	}
	st := sess.status()
	m.logger.Info("MCP server connected", "server", st.Name, "tools", st.ToolCount)
	m.notify(st)
	if cfg.Lazy && !cfg.IsRemote() {
		m.parkIdle(sess)
	} else {
		m.armIdle(sess, cfg)
	}
}

// newDisabledSession builds a placeholder for a configured-but-disabled server:
// no process, no connection, no tools, in StateDisabled.
func newDisabledSession(name string, cfg core.MCPServer) *serverSession {
	now := time.Now()
	return &serverSession{name: name, lazy: cfg.Lazy, idleTimeout: cfg.IdleTimeout, state: StateDisabled, changedAt: now}
}

// connect starts the server (subprocess for a command-based one, nothing to
// start for a remote one), performs the handshake, discovers tools, and arms
// the exit watcher. On success the session is left in StateReady. The caller
// owns the serverSession; connect takes its lock internally.
func (m *Manager) connect(ctx context.Context, sess *serverSession, cfg core.MCPServer) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := m.closeCtx.Err(); err != nil {
		return err
	}
	startCtx, cancel := context.WithTimeout(ctx, serverStartTimeout)
	defer cancel()
	stopOnClose := context.AfterFunc(m.closeCtx, cancel)
	defer stopOnClose()

	// A remote server has no process: cmd stays nil and every teardown path
	// (killProcGroup, Close, the exit watcher) tolerates that, so the whole
	// lifecycle collapses to closing the client session.
	var cmd *exec.Cmd
	var transport sdkmcp.Transport
	var startup *startupCommandTransport
	var oauth *oauthHandler
	if cfg.IsRemote() {
		// Every remote connect carries the handler: that is what turns a 401
		// into StateAuthRequired, with or without stored tokens.
		m.mu.Lock()
		store := m.oauthStore
		m.mu.Unlock()
		if store != nil {
			h := &oauthHandler{store: store, key: auth.MCPOAuthKey(cfg.URL)}
			h.onAuthRequired = func() { go m.handleAuthLost(sess, h) }
			oauth = h
		}
		t := &sdkmcp.StreamableClientTransport{
			Endpoint:   cfg.URL,
			HTTPClient: remoteHTTPClient(cfg.Headers),
		}
		if oauth != nil {
			t.OAuthHandler = oauth
		}
		transport = t
	} else {
		cmd = exec.Command(cfg.Command, cfg.Args...)
		if m.cwd != "" {
			cmd.Dir = m.cwd
		}
		if len(cfg.Env) > 0 {
			cmd.Env = os.Environ()
			for k, v := range cfg.Env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
		}
		setProcGroup(cmd)
		startup = &startupCommandTransport{CommandTransport: sdkmcp.CommandTransport{Command: cmd}}
		transport = startup
	}

	client := sdkmcp.NewClient(&sdkmcp.Implementation{
		Name:    "moa",
		Version: "0.1.0",
	}, nil)

	session, err := client.Connect(startCtx, transport, nil)
	if err != nil {
		if startup != nil {
			startup.finish()
			err = startupError(startCtx, err)
		}
		killProcGroup(cmd)
		if authFailed(oauth, err) {
			return errAuthRequired
		}
		return fmt.Errorf("connect: %w", err)
	}

	listResult, err := session.ListTools(startCtx, nil)
	if startup != nil {
		startup.finish()
		// The transport may have aborted just as the tools arrived. Never
		// publish the killed process as ready.
		err = startupError(startCtx, err)
	}
	if err != nil {
		killProcGroup(cmd)
		_ = session.Close()
		if authFailed(oauth, err) {
			return errAuthRequired
		}
		return fmt.Errorf("list tools: %w", err)
	}

	var tools []toolInfo
	for _, mcpTool := range listResult.Tools {
		var params json.RawMessage
		if mcpTool.InputSchema != nil {
			params, _ = json.Marshal(mcpTool.InputSchema)
		}
		tools = append(tools, toolInfo{
			name:        mcpTool.Name,
			description: mcpTool.Description,
			params:      params,
		})
	}

	sess.mu.Lock()
	stopIdleLocked(sess)
	sess.cmd = cmd
	sess.client = client
	sess.session = session
	sess.remote = cfg.IsRemote()
	sess.oauth = oauth
	sess.oauthAuthenticated = false
	if oauth != nil {
		exists, needsReauth := oauth.store.Has(oauth.key)
		sess.oauthAuthenticated = exists && !needsReauth
	}
	sess.tools = tools
	sess.state = StateReady
	sess.err = ""
	now := time.Now()
	sess.startedAt = now
	sess.changedAt = now
	sess.gen++
	gen := sess.gen
	sess.mu.Unlock()

	m.saveTools(sess.name, cfg, tools)
	m.watchExit(sess, session, cmd, gen, cfg.IsRemote())
	return nil
}

// watchExit blocks (in a goroutine) until the connection dies, then marks the
// server exited — unless a newer generation already replaced it.
func (m *Manager) watchExit(sess *serverSession, session *sdkmcp.ClientSession, cmd *exec.Cmd, gen uint64, remote bool) {
	go func() {
		_ = session.Wait()
		// Reap any grandchildren the SDK's Close left behind (or that outlived a
		// crash of the direct child). A no-op for a remote server.
		killProcGroup(cmd)

		sess.mu.Lock()
		if sess.gen != gen || sess.state != StateReady {
			// Superseded by a restart; its own connect already set fresh state.
			sess.mu.Unlock()
			return
		}
		sess.state = StateExited
		sess.err = "server process exited"
		if remote {
			sess.err = "connection to the remote server was lost"
		}
		sess.tools = nil
		stopIdleLocked(sess)
		sess.changedAt = time.Now()
		st := sess.statusLocked()
		sess.mu.Unlock()

		m.logger.Warn("MCP server exited", "server", sess.name)
		m.notify(st)
	}()
}

// Tools returns all discovered MCP tools wrapped as core.Tool. The wrapped
// closures route calls through the Manager by server name, so they keep working
// across a restart (which swaps the underlying session) and return a clear
// error when the server is down.
func (m *Manager) Tools() []core.Tool {
	m.mu.Lock()
	defer m.mu.Unlock()
	var all []core.Tool
	for _, s := range m.servers {
		s.mu.Lock()
		tools := append([]toolInfo(nil), s.tools...)
		s.mu.Unlock()
		for _, ti := range tools {
			all = append(all, m.wrapTool(s, ti))
		}
	}
	return all
}

// ToolsForServer returns the wrapped tools of one server, and whether that
// server is managed. Callers use it to re-sync a registry after a per-server
// transition (restart/enable/disable) by exact tool name, rather than matching
// a sanitized textual prefix — which is unreliable for long server names, where
// the truncating hash of the prefix differs from the hash of a full tool name.
func (m *Manager) ToolsForServer(name string) ([]core.Tool, bool) {
	m.mu.Lock()
	sess, ok := m.byName[name]
	m.mu.Unlock()
	if !ok {
		return nil, false
	}
	sess.mu.Lock()
	tools := append([]toolInfo(nil), sess.tools...)
	sess.mu.Unlock()
	out := make([]core.Tool, 0, len(tools))
	for _, ti := range tools {
		out = append(out, m.wrapTool(sess, ti))
	}
	return out, true
}

// toolsAndDefsForServer is ToolsForServer plus the definitions those tools
// were built from, read in one step so the two always agree.
func (m *Manager) toolsAndDefsForServer(name string) ([]core.Tool, []ToolDef) {
	m.mu.Lock()
	sess, ok := m.byName[name]
	m.mu.Unlock()
	if !ok {
		return nil, nil
	}
	sess.mu.Lock()
	infos := append([]toolInfo(nil), sess.tools...)
	sess.mu.Unlock()
	tools := make([]core.Tool, 0, len(infos))
	defs := make([]ToolDef, 0, len(infos))
	for _, ti := range infos {
		tools = append(tools, m.wrapTool(sess, ti))
		defs = append(defs, ToolDef{Name: ti.name, Description: ti.description, Params: ti.params})
	}
	return tools, defs
}

// Status returns an immutable snapshot of every server's health, in config
// discovery order, for the UI.
func (m *Manager) Status() []ServerStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ServerStatus, 0, len(m.servers))
	for _, s := range m.servers {
		out = append(out, s.status())
	}
	return out
}

// ErrUnknownServer is returned by RestartServer for a name the Manager does not
// manage.
var ErrUnknownServer = errors.New("unknown MCP server")

// ErrServerDisabled is returned when an operation (e.g. restart) is attempted on
// a server that is currently disabled by policy; enable it first.
var ErrServerDisabled = errors.New("MCP server is disabled")

// ErrRestartUnsupported is returned by RestartServer on platforms that cannot
// reap a subprocess's whole tree (Windows). Restarting there would risk
// orphaning the old process tree, so it is refused; a full session restart
// recreates servers instead.
var ErrRestartUnsupported = errors.New("restarting a single MCP server is not supported on this platform")

// RestartServer tears down one server's process tree and starts it again,
// re-discovering its tools. Other servers are untouched. The returned status is
// the post-restart snapshot; a failed restart leaves the server in StateFailed
// (still restartable). Tool names may differ across generations, so the caller
// should re-sync its tool registry from Tools() afterwards.
// It also refreshes lazy metadata cached from an external package (for example
// a command using @latest), whose changes cannot be inferred from configuration.
func (m *Manager) RestartServer(ctx context.Context, name string) (ServerStatus, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return ServerStatus{}, errors.New("manager closed")
	}
	sess, ok := m.byName[name]
	cfg, hasCfg := m.configs[name]
	m.mu.Unlock()
	if !ok || !hasCfg {
		return ServerStatus{}, ErrUnknownServer
	}
	if !procGroupSupported && !cfg.IsRemote() {
		// Refuse rather than orphan: without process-group cleanup, tearing the
		// old tree down before re-dialing cannot be guaranteed (see
		// proc_windows.go). A remote server owns no process, so nothing can be
		// orphaned and the restriction does not apply to it.
		return ServerStatus{}, ErrRestartUnsupported
	}

	// Hold the per-server lifecycle lock across the ENTIRE transition (state
	// flip, old-process teardown, dial, final state). This serializes two
	// concurrent restarts of the same server — otherwise both could dial and
	// one freshly spawned process would be orphaned (unreachable by Close or a
	// later restart) — and it lets Close wait for an in-flight restart instead
	// of racing it.
	sess.lifecycle.Lock()
	defer sess.lifecycle.Unlock()

	// Re-check closed now that we hold the lifecycle lock: Close sets closed
	// under m.mu before it reaps servers, so if it won the race we must not
	// spawn a process it will never see.
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return ServerStatus{}, errors.New("manager closed")
	}

	// Restart honors policy: a disabled server must be enabled first, not
	// silently spawned by a restart. The state read is a snapshot; the
	// lifecycle lock we hold prevents a concurrent enable/disable from racing.
	sess.mu.Lock()
	disabled := sess.state == StateDisabled
	sess.mu.Unlock()
	if disabled {
		return sess.status(), ErrServerDisabled
	}

	// Mark restarting and grab the old connection to tear down.
	sess.mu.Lock()
	stopIdleLocked(sess)
	sess.state = StateRestarting
	sess.err = ""
	sess.changedAt = time.Now()
	sess.gen++ // invalidate the old exit watcher
	sess.lostState = false
	sess.used = false
	oldSession := sess.session
	oldCmd := sess.cmd
	sess.session = nil
	restartStatus := sess.statusLocked()
	sess.mu.Unlock()
	m.notify(restartStatus)

	// Tear the old process tree down fully before re-dialing so a fixed-port or
	// single-profile server (e.g. Playwright) doesn't collide with itself.
	if oldSession != nil {
		_ = oldSession.Close()
	}
	if oldCmd != nil {
		killProcGroup(oldCmd)
	}

	err := m.connect(ctx, sess, cfg)
	if err != nil {
		m.setConnectFailed(sess, cfg, err)
		st := sess.status()
		m.logger.Warn("MCP server restart failed", "server", name, "error", err)
		m.notify(st)
		return st, nil
	}
	st := sess.status()
	m.logger.Info("MCP server restarted", "server", name, "tools", st.ToolCount)
	m.notify(st)
	if cfg.Lazy && !cfg.IsRemote() {
		m.parkIdle(sess)
	} else {
		m.armIdle(sess, cfg)
	}
	return st, nil
}

// SetServerEnabled applies an enable/disable transition to one server, honoring
// the same per-server lifecycle serialization as RestartServer.
//
// Disabling tears the process tree down and leaves the server in StateDisabled
// (no process, no tools, no error). Enabling dials it exactly like a start;
// success yields StateReady, failure StateFailed (the preference stays enabled,
// so the failure is visible and retryable rather than silently reverted).
//
// It is idempotent: enabling an already-running server or disabling an
// already-disabled one is a no-op that returns the current status. Tool sets
// change across this transition, so the caller must re-sync its tool registry
// from Tools() afterwards.
func (m *Manager) SetServerEnabled(ctx context.Context, name string, enabled bool) (ServerStatus, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return ServerStatus{}, errors.New("manager closed")
	}
	sess, ok := m.byName[name]
	cfg, hasCfg := m.configs[name]
	m.mu.Unlock()
	if !ok || !hasCfg {
		return ServerStatus{}, ErrUnknownServer
	}

	sess.lifecycle.Lock()
	defer sess.lifecycle.Unlock()

	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return ServerStatus{}, errors.New("manager closed")
	}

	sess.mu.Lock()
	currentlyDisabled := sess.state == StateDisabled
	sess.mu.Unlock()

	if enabled {
		if !currentlyDisabled {
			// Already running (or failed/exited). Enabling is a no-op here; use
			// RestartServer to recover an unhealthy-but-enabled server.
			return sess.status(), nil
		}
		return m.enableLocked(ctx, sess, cfg), nil
	}

	if currentlyDisabled {
		return sess.status(), nil // already disabled
	}
	return m.disableLocked(sess), nil
}

// enableLocked dials a disabled server. The caller must hold sess.lifecycle.
func (m *Manager) enableLocked(ctx context.Context, sess *serverSession, cfg core.MCPServer) ServerStatus {
	sess.mu.Lock()
	sess.state = StateStarting
	sess.err = ""
	sess.changedAt = time.Now()
	sess.mu.Unlock()
	m.notify(sess.status())

	if err := m.connect(ctx, sess, cfg); err != nil {
		m.setConnectFailed(sess, cfg, err)
		st := sess.status()
		m.logger.Warn("MCP server enable failed", "server", sess.name, "error", err)
		m.notify(st)
		return st
	}
	st := sess.status()
	m.logger.Info("MCP server enabled", "server", sess.name, "tools", st.ToolCount)
	m.notify(st)
	if cfg.Lazy && !cfg.IsRemote() {
		m.parkIdle(sess)
	} else {
		m.armIdle(sess, cfg)
	}
	return st
}

// disableLocked tears down a running server and marks it disabled. The caller
// must hold sess.lifecycle.
func (m *Manager) disableLocked(sess *serverSession) ServerStatus {
	sess.mu.Lock()
	stopIdleLocked(sess)
	sess.state = StateDisabling
	sess.err = ""
	sess.changedAt = time.Now()
	sess.gen++ // invalidate the old exit watcher so it won't report StateExited
	sess.lostState = false
	sess.used = false
	oldSession := sess.session
	oldCmd := sess.cmd
	sess.session = nil
	sess.tools = nil
	sess.mu.Unlock()
	m.notify(sess.status())

	if oldSession != nil {
		_ = oldSession.Close()
	}
	if oldCmd != nil {
		killProcGroup(oldCmd)
	}

	sess.mu.Lock()
	sess.state = StateDisabled
	sess.changedAt = time.Now()
	st := sess.statusLocked()
	sess.mu.Unlock()
	m.logger.Info("MCP server disabled", "server", sess.name)
	m.notify(st)
	return st
}

// Close gracefully shuts down all server sessions and kills their process trees.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	m.stopConnects()
	servers := m.servers
	m.servers = nil
	m.byName = map[string]*serverSession{}
	unsubscribe := m.unsubscribeOAuth
	m.unsubscribeOAuth = nil
	unsubscribeSignOut := m.unsubscribeOAuthSignOut
	m.unsubscribeOAuthSignOut = nil
	m.mu.Unlock()
	if unsubscribe != nil {
		unsubscribe()
	}
	if unsubscribeSignOut != nil {
		unsubscribeSignOut()
	}

	for _, s := range servers {
		// Take the lifecycle lock so we serialize against an in-flight restart:
		// either it already committed a fresh connection (which we then tear
		// down here) or it has not yet re-checked closed and will bail before
		// spawning. Without this, a restart could commit a new process AFTER we
		// reaped this session, orphaning it once the owning session is gone.
		s.lifecycle.Lock()
		s.mu.Lock()
		stopIdleLocked(s)
		session := s.session
		cmd := s.cmd
		s.session = nil
		s.mu.Unlock()
		if session != nil {
			if err := session.Close(); err != nil {
				m.logger.Warn("MCP session close error", "server", s.name, "error", err)
			}
		}
		if cmd != nil {
			killProcGroup(cmd)
		}
		s.lifecycle.Unlock()
	}
}

func (m *Manager) notify(st ServerStatus) {
	m.mu.Lock()
	fn := m.onChange
	m.mu.Unlock()
	if fn != nil {
		fn(st)
	}
}

// --- serverSession helpers ---

func (s *serverSession) setFailed(msg string) {
	s.mu.Lock()
	stopIdleLocked(s)
	s.state = StateFailed
	s.err = msg
	s.tools = nil
	s.session = nil
	s.oauth = nil
	s.changedAt = time.Now()
	s.mu.Unlock()
}

func (s *serverSession) setAuthRequired(action string) {
	s.mu.Lock()
	stopIdleLocked(s)
	s.state = StateAuthRequired
	s.err = authRequiredMessage
	s.authAction = action
	s.tools = nil
	s.session = nil
	s.oauth = nil
	s.oauthAuthenticated = false
	s.changedAt = time.Now()
	s.mu.Unlock()
}

func (s *serverSession) status() ServerStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.statusLocked()
}

func (s *serverSession) statusLocked() ServerStatus {
	names := make([]string, len(s.tools))
	for i, t := range s.tools {
		names[i] = t.name
	}
	st := ServerStatus{
		Name:               s.name,
		State:              s.state,
		ToolCount:          len(s.tools),
		ToolNames:          names,
		Error:              s.err,
		Lazy:               s.lazy,
		IdleTimeout:        s.idleTimeout,
		StartedAt:          s.startedAt,
		ChangedAt:          s.changedAt,
		OAuthAuthenticated: s.oauthAuthenticated,
	}
	if s.state == StateAuthRequired {
		st.AuthAction = s.authAction
	}
	return st
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j-1] > s[j]; j-- {
			s[j-1], s[j] = s[j], s[j-1]
		}
	}
}

// sanitizeToolName converts arbitrary strings to provider-safe tool names.
// OpenAI requires ^[a-zA-Z0-9_-]{1,64}$. Invalid chars become '_', truncated to 64.
func sanitizeToolName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	result := b.String()
	if len(result) > 64 {
		// A blind [:64] cut can collapse two distinct long names into the same
		// tool, silently shadowing one. Keep a short hash of the full name so
		// the truncated form stays unique (55 + "_" + 8 hex = 64 chars).
		h := fnv.New32a()
		_, _ = h.Write([]byte(result))
		result = fmt.Sprintf("%s_%08x", result[:55], h.Sum32())
	}
	if result == "" {
		result = "unnamed"
	}
	return result
}

// wrapTool builds a core.Tool whose Execute routes through the serverSession by
// reading its current connection under lock. This is what lets a tool survive a
// restart: the closure never captures a specific *ClientSession, so after a
// restart swaps sess.session the same tool calls the fresh generation.
func (m *Manager) wrapTool(sess *serverSession, ti toolInfo) core.Tool {
	fullName := sanitizeToolName(ToolPrefix + sess.name + "__" + ti.name)
	label := sess.name + "/" + ti.name
	toolName := ti.name

	// Effect defaults to EffectUnknown (zero value), which the scheduler
	// treats as a barrier — safe for external tools with unknown side effects.
	return core.Tool{
		Name:        fullName,
		Label:       label,
		Description: ti.description,
		Parameters:  ti.params,
		Deferrable:  true,
		Execute: func(ctx context.Context, args map[string]any, onUpdate func(core.Result)) (core.Result, error) {
			m.mu.Lock()
			cfg := m.configs[sess.name]
			closed := m.closed
			m.mu.Unlock()
			if closed {
				return core.ErrorResult("MCP manager closed"), nil
			}
			// lifecycle serializes cold starts; a second caller finds the first
			// caller's connection instead of spawning another process. It is
			// also held by a start, restart or enable in progress, so a call to
			// a restored tool waits here for its server; the wait has its own
			// bound because a handshake can outlast its connect deadline.
			if err := lockWithin(ctx, &sess.lifecycle, toolLifecycleWait); err != nil {
				return core.ErrorResult(fmt.Sprintf("MCP server %s is still connecting (%v); try again later", sess.name, err)), nil
			}
			sess.mu.Lock()
			idle := sess.state == StateIdle
			sess.mu.Unlock()
			if idle {
				m.mu.Lock()
				closed = m.closed
				m.mu.Unlock()
				if !closed {
					sess.mu.Lock()
					sess.state = StateStarting
					sess.changedAt = time.Now()
					sess.mu.Unlock()
					m.notify(sess.status())
					if err := m.connect(ctx, sess, cfg); err != nil {
						if !errors.Is(err, errAuthRequired) && (ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
							sess.mu.Lock()
							sess.state = StateIdle
							sess.changedAt = time.Now()
							sess.mu.Unlock()
						} else {
							m.setConnectFailed(sess, cfg, err)
						}
					}
					m.notify(sess.status())
				}
			}
			sess.mu.Lock()
			session := sess.session
			state := sess.state
			remote := sess.remote
			lostState := idle && session != nil && sess.lostState
			if lostState {
				sess.lostState = false
			}
			present, changed := false, false
			for _, tool := range sess.tools {
				if tool.name == toolName {
					present = true
					// The model was given ti; a server that came back with a
					// different definition must not receive arguments built
					// for the old one. The registry takes the new definition
					// once the turn ends.
					changed = tool.description != ti.description || canonicalJSON(tool.params) != canonicalJSON(ti.params)
					break
				}
			}
			errText := sess.err
			if session != nil {
				if present && !changed {
					stopIdleLocked(sess)
					sess.active++
				}
			}
			sess.mu.Unlock()
			if session != nil && (!present || changed) && idle && cfg.Lazy && cfg.IdleTimeout == "" {
				m.parkIdle(sess)
			}
			sess.lifecycle.Unlock()
			if session == nil {
				msg := fmt.Sprintf("MCP server %s is %s", sess.name, state)
				if errText != "" {
					msg += ": " + errText
				}
				return core.ErrorResult(msg), nil
			}
			if changed {
				if cfg.IdleTimeout != "" {
					m.armIdle(sess, cfg)
				}
				return noteLostMCPState(core.ErrorResult(fmt.Sprintf("MCP tool %s changed its definition when the server reconnected; the updated definition is available from the next turn", label)), lostState), nil
			}
			if !present {
				if cfg.IdleTimeout != "" {
					m.armIdle(sess, cfg)
				}
				return noteLostMCPState(core.ErrorResult(fmt.Sprintf("MCP tool %s is no longer available", label)), lostState), nil
			}
			defer func() {
				sess.mu.Lock()
				sess.active--
				sess.mu.Unlock()
				m.armIdle(sess, cfg)
			}()
			if _, hasDeadline := ctx.Deadline(); remote && !hasDeadline {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, remoteToolCallTimeout)
				defer cancel()
			}
			if remote {
				ctx = withSlowResponse(ctx)
			}
			// ClientSession.CallTool is concurrency-safe (jsonrpc2 uses
			// internal locking for writes, request IDs for response routing).
			result, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
				Name:      toolName,
				Arguments: args,
			})
			if err != nil {
				return noteLostMCPState(core.ErrorResult(fmt.Sprintf("MCP tool %s failed: %v", label, err)), lostState), nil
			}
			sess.mu.Lock()
			if sess.session == session {
				sess.used = true
			}
			sess.mu.Unlock()
			return noteLostMCPState(convertMCPResult(ctx, result), lostState), nil
		},
	}
}

func noteLostMCPState(result core.Result, lost bool) core.Result {
	if lost {
		result.Content = append([]core.Content{core.TextContent("MCP server woke from idle; previous state (including open pages and logins) is gone.\n")}, result.Content...)
	}
	return result
}

// convertMCPResult turns an MCP result into moa content. It takes the ctx of
// THIS invocation on purpose: the attachment capability is read from there and
// is never captured by NewManager or by the tool wrapper. MCP tools are shared
// objects reused across agents (and rebuilt on reload), so a captured
// capability would externalize on behalf of an agent that must stay inline.
func convertMCPResult(ctx context.Context, r *sdkmcp.CallToolResult) core.Result {
	if r == nil {
		return core.TextResult("(no result)")
	}

	scope := attachment.ScopeFromContext(ctx)
	var content []core.Content
	for _, c := range r.Content {
		switch v := c.(type) {
		case *sdkmcp.TextContent:
			content = append(content, core.TextContent(v.Text))
		case *sdkmcp.ImageContent:
			content = append(content, mcpImageContent(ctx, scope, v))
		default:
			// Unknown content type (audio, resource, etc.) — JSON fallback.
			if data, err := json.Marshal(c); err == nil {
				content = append(content, core.TextContent(string(data)))
			}
		}
	}

	if len(content) == 0 {
		content = []core.Content{core.TextContent("(empty result)")}
	}

	return core.Result{
		Content: content,
		IsError: r.IsError,
	}
}

// mcpImageContent externalizes an MCP image when the invoking agent brought
// the capability, and returns plain inline base64 otherwise. A descriptor is
// only produced after the blob is durably stored: any storage error falls back
// to inline instead of surfacing an error, because a valid image must never
// become a user-visible failure, and a reference with no blob behind it would
// reach the provider as an empty image.
func mcpImageContent(ctx context.Context, scope *attachment.Scope, v *sdkmcp.ImageContent) core.Content {
	encodedSize := base64.StdEncoding.EncodedLen(len(v.Data))
	if encodedSize > core.MaxImageBase64Bytes {
		return core.TextContent(fmt.Sprintf("MCP image too large after base64 encoding (%d MB, max %d MB); return a smaller image.", encodedSize/(1024*1024), core.MaxImageBase64Bytes/(1024*1024)))
	}
	if scope != nil {
		mimeType := v.MIMEType
		if actual := core.ImageMimeFromBytes(v.Data); actual != "" {
			mimeType = actual
		}
		width, height := core.ImageDimensions(v.Data)
		descriptor, err := scope.PutContext(ctx, v.Data, attachment.PutMeta{
			Mime:   mimeType,
			Kind:   "image",
			Width:  width,
			Height: height,
		})
		if err == nil {
			return core.Content{
				Type:           "image",
				MimeType:       descriptor.Mime,
				AttachmentID:   descriptor.ID,
				AttachmentSize: descriptor.Size,
			}
		}
		slog.Warn("mcp: could not externalize image, falling back to inline", "error", err)
	}
	return core.InlineImageContent(ctx, v.Data, v.MIMEType)
}
