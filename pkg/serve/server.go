package serve

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/attachment"
	"github.com/e-aleixandre/moa/pkg/auth"
	"github.com/e-aleixandre/moa/pkg/bootstrap"
	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/goal"
	"github.com/e-aleixandre/moa/pkg/mcp"
	"github.com/e-aleixandre/moa/pkg/owner"
	"github.com/e-aleixandre/moa/pkg/secrets"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/subagent"
	"github.com/e-aleixandre/moa/pkg/tasks"
	"github.com/e-aleixandre/moa/pkg/usage"
)

//go:embed static
var staticFS embed.FS

// serverOptions holds optional hardening configuration for NewServer.
type serverOptions struct {
	allowedHosts    []string
	token           string
	automationToken string
	secureCookie    bool
	devicePath      string
	deviceAuth      bool
	realtimeKey     RealtimeAPIKeyFunc
	realtimeHTTP    *http.Client
	preview         *PreviewController
	providerStore   *auth.Store
	providerLogins  *auth.ProviderLoginManager
	voice           VoiceCallOptions
	remoteMCP       *RemoteMCP
}

// RealtimeAPIKeyFunc returns only a normal OpenAI API key. ok must be false
// for missing credentials and OAuth credentials.
type RealtimeAPIKeyFunc func() (key string, ok bool)

// WithRealtimeClientSecretBroker supplies the narrowly scoped capability used
// to mint OpenAI Realtime client secrets. The key is never retained by Serve.
func WithRealtimeClientSecretBroker(key RealtimeAPIKeyFunc, client *http.Client) ServerOption {
	return func(o *serverOptions) {
		o.realtimeKey = key
		o.realtimeHTTP = client
	}
}

// ServerOption configures optional NewServer behavior.
type ServerOption func(*serverOptions)

// WithAllowedHosts adds extra hostnames accepted by the anti DNS-rebinding Host
// check (on top of localhost and any IP literal). Use it for named hosts such as
// a Tailscale MagicDNS name.
func WithAllowedHosts(hosts []string) ServerOption {
	return func(o *serverOptions) { o.allowedHosts = hosts }
}

// WithAuthToken enables opt-in shared-token authentication. An empty token
// leaves the server unauthenticated (current behavior). secureCookie marks the
// session cookie Secure and should be true only when served over TLS.
func WithAuthToken(token string, secureCookie bool) ServerOption {
	return func(o *serverOptions) {
		o.token = token
		o.secureCookie = secureCookie
	}
}

// WithDeviceStorePath overrides the private device credential store. It is
// primarily useful for embedded deployments and tests; normal Serve uses
// ~/.config/moa/devices.json (or MOA_CONFIG_DIR/devices.json).
func WithDeviceStorePath(path string) ServerOption {
	return func(o *serverOptions) {
		o.devicePath = path
		o.deviceAuth = true
	}
}

// WithDeviceAuthentication enables Pulse device pairing and credentials when
// Serve is embedded without a shared token. The CLI enables it by default;
// tests and other embedders opt in explicitly.
func WithDeviceAuthentication() ServerOption {
	return func(o *serverOptions) { o.deviceAuth = true }
}

// WithPreviewController wires the Live Preview proxy's lifecycle. The listener
// is not opened here: the controller binds a port when someone first opens a
// preview, and ties each paired device's previews to its pairing.
func WithPreviewController(controller *PreviewController) ServerOption {
	return func(o *serverOptions) { o.preview = controller }
}

// NewServer returns an http.Handler wired to the given manager.
func NewServer(manager *Manager, opts ...ServerOption) http.Handler {
	var o serverOptions
	for _, opt := range opts {
		opt(&o)
	}

	mux := http.NewServeMux()

	static := newStaticServer()

	mux.HandleFunc("GET /api/models", handleListModels(manager))
	mux.HandleFunc("GET /api/model-preferences", handleModelPreferences(manager))
	mux.HandleFunc("PATCH /api/model-preferences", handleModelPreferences(manager))
	mux.HandleFunc("GET /api/subagent-models", handleSubagentModels(manager))
	mux.HandleFunc("PATCH /api/subagent-models", handleSubagentModels(manager))
	mux.HandleFunc("GET /api/compact-at", handleCompactAt(manager))
	mux.HandleFunc("PATCH /api/compact-at", handleCompactAt(manager))
	mux.HandleFunc("GET /api/compact-model", handleCompactModel(manager))
	mux.HandleFunc("PATCH /api/compact-model", handleCompactModel(manager))
	mux.HandleFunc("GET /api/dreaming-models", handleDreamingModels(manager))
	mux.HandleFunc("PATCH /api/dreaming-models", handleDreamingModels(manager))
	mux.HandleFunc("GET /api/cache-keepalive", handleCacheKeepAlive(manager))
	mux.HandleFunc("PATCH /api/cache-keepalive", handleCacheKeepAlive(manager))
	mux.HandleFunc("GET /api/compact-strategy", handleCompactStrategy(manager))
	mux.HandleFunc("PATCH /api/compact-strategy", handleCompactStrategy(manager))
	mux.HandleFunc("GET /api/sessions/{id}/cold-return", handleColdReturn(manager))
	mux.HandleFunc("POST /api/sessions/{id}/cold-return", handleColdReturn(manager))
	mux.HandleFunc("GET /api/sessions/{id}/fast", handleSessionFast(manager))
	mux.HandleFunc("PATCH /api/sessions/{id}/fast", handleSessionFast(manager))
	mux.HandleFunc("GET /api/sessions/{id}/daybreak", handleSessionDaybreak(manager))
	mux.HandleFunc("PATCH /api/sessions/{id}/daybreak", handleSessionDaybreak(manager))
	mux.HandleFunc("GET /api/version", handleVersion(manager, static.buildID))
	mux.HandleFunc("POST /api/chat-error", handleChatError())
	mux.HandleFunc("GET /api/fs/complete", handleFSComplete())
	mux.HandleFunc("GET /api/attention", handleAttention(manager))
	mux.HandleFunc("GET /api/for-you", withGzip(handleForYou(manager)))
	mux.HandleFunc("POST /api/for-you/news/read", handleNewsRead(manager))
	mux.HandleFunc("GET /api/sessions", withGzip(handleListSessions(manager)))
	mux.HandleFunc("GET /api/owners", withGzip(handleListOwners(manager)))
	mux.HandleFunc("GET /api/share/destinations", handleShareDestinations(manager))
	mux.HandleFunc("POST /api/owners", handleCreateOwner(manager))
	mux.HandleFunc("GET /api/owners/{id}", handleGetOwner(manager))
	mux.HandleFunc("PATCH /api/owners/{id}", handleUpdateOwner(manager))
	mux.HandleFunc("DELETE /api/owners/{id}", handleDeleteOwner(manager))
	mux.HandleFunc("GET /api/owners/{id}/book", handleOwnerBook(manager))
	mux.HandleFunc("GET /api/owners/{id}/book-search", handleSearchOwnerBook(manager))
	mux.HandleFunc("GET /api/owners/{id}/book/{path...}", handleGetOwnerBookFile(manager))
	mux.HandleFunc("PUT /api/owners/{id}/book/{path...}", handlePutOwnerBookFile(manager))
	mux.HandleFunc("GET /api/owners/{id}/conversations", handleOwnerThreads(manager))
	mux.HandleFunc("GET /api/owners/{id}/conversations/{other}", handleOwnerThread(manager))
	mux.HandleFunc("GET /api/owner-conversations/{tid}", handleOwnerThreadByID(manager))
	mux.HandleFunc("POST /api/owner-conversations/{tid}/stop", handleOwnerThreadAction(manager, "stop"))
	mux.HandleFunc("POST /api/owner-conversations/{tid}/continue", handleOwnerThreadAction(manager, "continue"))
	mux.HandleFunc("POST /api/sessions", handleCreateSession(manager))
	mux.HandleFunc("GET /api/sessions/{id}", handleGetSession(manager))
	mux.HandleFunc("GET /api/sessions/{id}/messages", withGzip(handleConversationMessages(manager)))
	mux.HandleFunc("GET /api/sessions/{id}/history", withGzip(handleHistory(manager)))
	mux.HandleFunc("GET /api/sessions/{id}/search", withGzip(handleSessionSearch(manager)))
	mux.HandleFunc("GET /api/sessions/{id}/search/around", withGzip(handleSessionSearchAround(manager)))
	mux.HandleFunc("GET /api/search/messages", withGzip(handleGlobalMessageSearch(manager)))
	mux.HandleFunc("DELETE /api/sessions/{id}", handleDeleteSession(manager))
	mux.HandleFunc("POST /api/sessions/{id}/close", handleCloseSession(manager))
	mux.HandleFunc("POST /api/sessions/{id}/send", handleSend(manager))
	mux.HandleFunc("POST /api/sessions/{id}/voice-send", handleVoiceSend(manager))
	mux.HandleFunc("POST /api/sessions/{id}/reactions", handleReaction(manager))
	mux.HandleFunc("POST /api/sessions/{id}/secrets", handleStashSecrets(manager))
	mux.HandleFunc("POST /api/sessions/{id}/steers/cancel", handleCancelSteers(manager))
	mux.HandleFunc("POST /api/sessions/{id}/steers/redirect", handleRedirectSteers(manager))
	mux.HandleFunc("POST /api/sessions/{id}/permission", handlePermissionDecision(manager))
	mux.HandleFunc("POST /api/sessions/{id}/ask", handleAskUserResponse(manager))
	mux.HandleFunc("POST /api/sessions/{id}/questions/{qid}/dismiss", handleDismissQuestion(manager))
	mux.HandleFunc("POST /api/sessions/{id}/questions/{qid}/messages", handleQuestionMessage(manager))
	mux.HandleFunc("GET /api/sessions/{id}/questions/{qid}", handleQuestionOutcome(manager))
	mux.HandleFunc("POST /api/sessions/{id}/secret-requests/{reqId}", handleSecretRequestResponse(manager))
	mux.HandleFunc("GET /api/remembered-secrets", withGzip(handleRememberedSecrets(manager)))
	mux.HandleFunc("DELETE /api/remembered-secrets", handleForgetSecrets(manager))
	mux.HandleFunc("POST /api/sessions/{id}/resume", handleResumeSession(manager))
	mux.HandleFunc("POST /api/sessions/{id}/read", handleReadSession(manager))
	mux.HandleFunc("POST /api/sessions/{id}/read-cursor", handleReadCursor(manager))
	mux.HandleFunc("POST /api/sessions/{id}/unread-summary", handleUnreadSummary(manager))
	mux.HandleFunc("POST /api/sessions/{id}/cancel", handleCancel(manager))
	mux.HandleFunc("POST /api/sessions/{id}/cancel-and-recall", handleCancelAndRecall(manager))
	mux.HandleFunc("POST /api/sessions/{id}/subagents/{jobID}/cancel", handleCancelSubagent(manager))
	mux.HandleFunc("POST /api/sessions/{id}/bash-jobs/{jobID}/cancel", handleCancelBashJob(manager))
	mux.HandleFunc("POST /api/sessions/{id}/subagents/{jobID}/promote", handlePromoteSubagent(manager))
	mux.HandleFunc("PATCH /api/sessions/{id}/subagents/{jobID}", handleReconfigureSubagent(manager))
	mux.HandleFunc("POST /api/sessions/{id}/subagents/{jobID}/steer", handleSteerSubagent(manager))
	mux.HandleFunc("POST /api/sessions/{id}/subagents/{jobID}/steers/redirect", handleRedirectSubagentSteers(manager))
	mux.HandleFunc("POST /api/sessions/{id}/subagents/{jobID}/steers/cancel", handleCancelSubagentSteers(manager))
	mux.HandleFunc("GET /api/sessions/{id}/subagents", withGzip(handleSubagentList(manager)))
	mux.HandleFunc("GET /api/sessions/{id}/subagents/{jobID}", withGzip(handleSubagentConversation(manager)))
	mux.HandleFunc("POST /api/sessions/{id}/trust-mcp", handleTrustMCP(manager))
	mux.HandleFunc("GET /api/sessions/{id}/mcp", handleMCPStatus(manager))
	mux.HandleFunc("GET /api/sessions/{id}/skills", handleSessionSkills(manager))
	mux.HandleFunc("PATCH /api/sessions/{id}/mcp/{server}", handleMCPToggle(manager))
	mux.HandleFunc("POST /api/sessions/{id}/mcp/{server}/restart", handleMCPRestart(manager))
	mux.HandleFunc("POST /api/sessions/{id}/mcp/{server}/oauth/start", handleMCPOAuthStart(manager))
	mux.HandleFunc("POST /api/sessions/{id}/mcp/{server}/oauth/finish", handleMCPOAuthFinish(manager))
	mux.HandleFunc("POST /api/sessions/{id}/mcp/{server}/oauth/signout", handleMCPOAuthSignOut(manager))
	mux.HandleFunc("PATCH /api/sessions/{id}/config", handleConfig(manager))
	mux.HandleFunc("POST /api/sessions/{id}/owner", handleSessionOwner(manager))
	mux.HandleFunc("POST /api/sessions/{id}/command", handleCommand(manager))
	mux.HandleFunc("POST /api/sessions/{id}/shell", handleShell(manager))
	mux.HandleFunc("POST /api/sessions/{id}/branch", handleBranch(manager))
	mux.HandleFunc("GET /api/sessions/{id}/branches", withGzip(handleListBranches(manager)))
	mux.HandleFunc("GET /api/sessions/{id}/files", handleListFiles(manager))
	mux.HandleFunc("GET /api/sessions/{id}/mention-sessions", handleMentionSessions(manager))
	mux.HandleFunc("GET /api/sessions/{id}/files/{fileID}", handleDownloadFile(manager))
	mux.HandleFunc("HEAD /api/sessions/{id}/files/{fileID}", handleDownloadFile(manager))
	mux.HandleFunc("GET /api/sessions/{id}/artifacts", withGzip(handleListArtifacts(manager)))
	mux.HandleFunc("GET /api/sessions/{id}/attachments/{attID}", handleGetAttachment(manager))
	mux.HandleFunc("HEAD /api/sessions/{id}/attachments/{attID}", handleGetAttachment(manager))
	mux.HandleFunc("GET /api/sessions/{id}/ws", handleWebSocket(manager))
	mux.HandleFunc("GET /api/sessions/{id}/tasks", withGzip(handleSessionTasks(manager)))
	// Global tasks: the owner sees and edits everything. Agents reach tasks only
	// through the tasks tool, never through these routes.
	mux.HandleFunc("GET /api/tasks", withGzip(handleListTasks(manager)))
	mux.HandleFunc("POST /api/tasks", handleCreateTask(manager))
	mux.HandleFunc("GET /api/tasks/projects", handleTaskProjects(manager))
	mux.HandleFunc("GET /api/tasks/titles", handleTaskTitles(manager))
	mux.HandleFunc("GET /api/tasks/ws", handleTasksWebSocket(manager))
	mux.HandleFunc("GET /api/tasks/{id}", handleGetTask(manager))
	mux.HandleFunc("PATCH /api/tasks/{id}", handlePatchTask(manager))
	mux.HandleFunc("DELETE /api/tasks/{id}", handleDeleteTask(manager))
	mux.HandleFunc("GET /api/tasks/{id}/comments", handleTaskComments(manager))
	mux.HandleFunc("POST /api/tasks/{id}/comments", handleAddTaskComment(manager))
	mux.HandleFunc("POST /api/tasks/{id}/handoff", handleResolveHandoff(manager))
	mux.HandleFunc("POST /api/tasks/notices/{id}/deliver", handleDeliverNotice(manager))
	// Scheduled tasks: the same owner surface, no new credential.
	mux.HandleFunc("POST /api/tasks/when/parse", handleParseWhen(manager))
	mux.HandleFunc("POST /api/tasks/{id}/run-now", handleRunNow(manager))
	mux.HandleFunc("POST /api/tasks/{id}/skip", handleSkipNext(manager))
	mux.HandleFunc("POST /api/tasks/{id}/pause", handlePauseResume(manager, false))
	mux.HandleFunc("POST /api/tasks/{id}/resume", handlePauseResume(manager, true))
	mux.HandleFunc("POST /api/tasks/{id}/keep", handleKeepSchedule(manager))
	mux.HandleFunc("POST /api/tasks/occurrences/{oid}/confirm", handleConfirmOccurrence(manager))
	mux.HandleFunc("POST /api/tasks/occurrences/{oid}/reroute", handleRerouteOccurrence(manager))
	mux.HandleFunc("GET /api/commands", handleListCommands())
	mux.HandleFunc("GET /api/capabilities", handleCapabilities(manager))
	mux.HandleFunc("GET /api/preview/target", handlePreviewTarget(o.preview))
	mux.HandleFunc("PUT /api/preview/target", handlePreviewTarget(o.preview))
	mux.HandleFunc("GET /api/preview/servers", handlePreviewServers(o.preview))
	mux.HandleFunc("GET /api/usage", handleUsage(manager))
	mux.HandleFunc("POST /api/quick-shell", handleQuickShell(manager))
	mux.HandleFunc("POST /api/transcribe", handleTranscribe(manager))
	// Voice calls: one registry per server, owned by the Manager lifecycle.
	voiceRegistry := newVoiceCallRegistry(manager, o.providerStore, o.voice)
	manager.attachVoiceCalls(voiceRegistry)
	mux.HandleFunc("POST /api/voice/calls", voiceRegistry.handleCreate)
	mux.HandleFunc("GET /api/voice/calls/{id}/ws", voiceRegistry.handleWS)
	mux.HandleFunc("POST /api/voice/calls/{id}/hangup", voiceRegistry.handleHangup)
	mux.HandleFunc("GET /api/voice/status", voiceRegistry.handleStatus)
	mux.HandleFunc("GET /api/voice/directory", voiceRegistry.handleDirectory)
	mux.HandleFunc("POST /api/voice/owners/{id}/call", voiceRegistry.handleOwnerCall)
	mux.HandleFunc("POST /api/voice/invites", voiceRegistry.handleInviteCreate)
	mux.HandleFunc("GET /api/voice/invites/{id}", voiceRegistry.handleInviteStatus)
	mux.HandleFunc("POST /api/voice/invites/{id}/answer", voiceRegistry.handleInviteAnswer)
	mux.HandleFunc("POST /api/voice/invites/{id}/decline", voiceRegistry.handleInviteDecline)
	mux.HandleFunc("GET /api/voice/requests", handleCallRequests(manager))
	mux.HandleFunc("GET /api/voice/requests/ws", handleCallRequestsWS(manager))
	mux.HandleFunc("POST /api/voice/requests/{id}/write", handleCallRequestWrite(manager))
	mux.HandleFunc("POST /api/voice/requests/{id}/accept", handleCallRequestAccept(manager))
	mux.HandleFunc("GET /api/activity", handleActivity(manager))
	mux.HandleFunc("PATCH /api/voice/settings", voiceRegistry.handleSettings)
	mux.HandleFunc("GET /api/push/vapid-public-key", handlePushVAPIDKey(manager))
	mux.HandleFunc("POST /api/push/subscribe", handlePushSubscribe(manager))
	mux.HandleFunc("POST /api/push/unsubscribe", handlePushUnsubscribe(manager))
	mux.HandleFunc("POST /api/push/native", handlePushNativeRegister(manager, alertDestination))
	mux.HandleFunc("DELETE /api/push/native", handlePushNativeDelete(manager, alertDestination))
	mux.HandleFunc("GET /api/push/native/status", handlePushNativeStatus(manager, alertDestination))
	mux.HandleFunc("POST /api/push/voip", handlePushNativeRegister(manager, voipDestination))
	mux.HandleFunc("DELETE /api/push/voip", handlePushNativeDelete(manager, voipDestination))
	mux.HandleFunc("GET /api/push/voip/status", handlePushNativeStatus(manager, voipDestination))
	// wake-on-event: the owner's inbox. Deciding where an event goes is the
	// owner's call, so these sit on the normal browser auth, not the automation
	// token — that token may write events and nothing else.
	mux.HandleFunc("GET /api/events", withGzip(handleListEvents(manager)))
	mux.HandleFunc("GET /api/events/{id}", withGzip(handleGetEvent(manager)))
	mux.HandleFunc("POST /api/events/dismiss", handleDismissEventSource(manager))
	mux.HandleFunc("POST /api/events/{id}/route", handleRouteEvent(manager))
	mux.HandleFunc("POST /api/events/{id}/dismiss", handleDismissEvent(manager))
	// Its hooks hold credentials: owner-admin routes, outside /api/events so
	// that nothing allowed to act on an event can reach them.
	mux.HandleFunc("GET /api/event-hooks", handleListEventHooks(manager))
	mux.HandleFunc("POST /api/event-hooks", handleCreateEventHook(manager))
	mux.HandleFunc("PATCH /api/event-hooks", handleEventHooksAddress(manager))
	mux.HandleFunc("PATCH /api/event-hooks/{name}", handlePatchEventHook(manager))
	mux.HandleFunc("DELETE /api/event-hooks/{name}", handleDeleteEventHook(manager))
	mux.HandleFunc("POST /api/event-hooks/{name}/url", handleEventHookURL(manager))
	mux.HandleFunc("POST /api/event-hooks/{name}/rotate", handleRotateEventHook(manager))

	// Remote MCP: its tools dispatch to these same routes, in process, and
	// Settings administers its clients here (owner-admin routes).
	o.remoteMCP.attach(manager, mux)
	mux.HandleFunc("GET /api/remote-mcp", handleRemoteMCPStatus(o.remoteMCP))
	mux.HandleFunc("PATCH /api/remote-mcp", handleRemoteMCPSwitch(o.remoteMCP))
	mux.HandleFunc("POST /api/remote-mcp/tokens", handleRemoteMCPCreateToken(o.remoteMCP))
	mux.HandleFunc("POST /api/remote-mcp/clients/{id}/revoke", handleRemoteMCPRevoke(o.remoteMCP))
	mux.HandleFunc("POST /api/remote-mcp/authorizations/approve", handleRemoteMCPAuthorization(o.remoteMCP))
	mux.HandleFunc("POST /api/remote-mcp/webhooks", handleRemoteMCPAddWebhook(o.remoteMCP))
	mux.HandleFunc("DELETE /api/remote-mcp/webhooks/{id}", handleRemoteMCPDeleteWebhook(o.remoteMCP))
	mux.HandleFunc("POST /api/remote-mcp/webhooks/{id}/test", handleRemoteMCPTestWebhook(o.remoteMCP))
	mux.HandleFunc("DELETE /api/remote-mcp/watches/{id}", handleRemoteMCPDeleteWatch(o.remoteMCP))

	mux.Handle("GET /", static.handler)
	// The manifest needs its own content type; everything else the file server
	// types correctly from its extension.
	mux.Handle("GET /manifest.webmanifest", withManifestType(static.handler))

	var devices *deviceStore
	if o.token != "" || o.deviceAuth {
		path := o.devicePath
		if path == "" {
			path = defaultDeviceStorePath()
		}
		var err error
		devices, err = openDeviceStore(path)
		if err != nil {
			slog.Warn("device authentication disabled", "error", err)
		}
	}
	manager.attachNativePush(devices)
	o.preview.attachDevices(devices)
	// Device handlers receive the store selected above; the rest of Serve stays
	// independent of device pairing.
	mux.HandleFunc("POST /api/pulse/pairings", handlePulsePairing(devices))
	mux.HandleFunc("POST /api/pulse/pairings/claim", handlePulsePairingClaim(devices))
	mux.HandleFunc("POST /api/pulse/device-session", handlePulseDeviceSession(devices))
	mux.HandleFunc("POST /api/pulse/device/revoke", handlePulseCurrentDeviceRevoke(devices))
	mux.HandleFunc("GET /api/pulse/devices", handlePulseDevices(devices))
	mux.HandleFunc("POST /api/pulse/devices/{id}/revoke", handlePulseDeviceRevoke(devices))
	mux.HandleFunc("POST /api/pulse/realtime/client-secret", handleRealtimeClientSecret(devices, o.realtimeKey, o.realtimeHTTP))
	mux.HandleFunc("GET /api/pulse/guardian/ws", handleGuardianWebSocket(manager, devices))

	providers := &providerCredentials{store: o.providerStore, logins: o.providerLogins, secureCookie: o.secureCookie, usage: manager.usagePoller}
	if o.providerStore != nil {
		manager.quotaAccounts = providers.accounts
	}
	if providers.store == nil || providers.logins == nil {
		providers.store, providers.logins = nil, nil
	}
	handler := routeAuthorizationMiddleware(csrfMiddleware(bodyTimeoutMiddleware(providersRouter(providers, mux))))
	// Token auth (when configured) sits under the Host check but above route
	// authorization and CSRF, so it also guards the WebSocket, push, and static
	// routes via the cookie.
	if o.token != "" {
		handler = authMiddleware(o.token, o.secureCookie, devices, handler)
	} else {
		// Without a shared token, Serve's selected network boundary
		// (localhost/Tailscale) is the owner boundary. Device credentials remain
		// individually revocable while sharing the generic owner API.
		handler = networkOwnerMiddleware(devices, handler)
	}
	// The Automation API is a separate surface with its own bearer token: it
	// bypasses browser auth and the CSRF header (a bearer header cannot be sent
	// by a cross-site form) but stays under the Host check below.
	automationRoutes := http.NewServeMux()
	automationRoutes.HandleFunc("POST /api/automation/runs", handleAutomationRun(manager))
	// Interaction endpoints, scoped to sessions the Automation API created
	// (see automationCreatedMeta): anything else answers 404.
	automationRoutes.HandleFunc("POST /api/automation/sessions/{id}/reply", handleAutomationReply(manager))
	automationRoutes.HandleFunc("POST /api/automation/sessions/{id}/ask-response", handleAutomationAskResponse(manager))
	automationRoutes.HandleFunc("POST /api/automation/sessions/{id}/permission", handleAutomationPermission(manager))
	handler = automationMiddleware(o.automationToken, bodyTimeoutMiddleware(automationRoutes), handler)
	// wake-on-event ingress: POST /hooks/<source>/<secret>. The path secret is
	// the credential, so this sits outside browser auth and CSRF — same shape
	// as the Automation API, still under the Host check below.
	hookRoutes := http.NewServeMux()
	hookRoutes.HandleFunc("POST /hooks/{source}/{secret}", handleHook(manager))
	handler = hookMiddleware(bodyTimeoutMiddleware(hookRoutes), handler)
	// Host validation is the outermost middleware so it protects every route,
	// including the WebSocket upgrade, against DNS rebinding.
	return providersHeadersMiddleware(pulseNoStoreMiddleware(hostMiddleware(o.allowedHosts, handler)))
}

// pulseNoStoreMiddleware covers responses that may carry short-lived Pulse
// secrets before authentication and Host validation, including errors emitted
// by those outer security boundaries.
func pulseNoStoreMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/pulse/realtime/client-secret", "/api/pulse/pairings", "/api/pulse/pairings/claim", "/api/pulse/device-session", "/api/push/native", "/api/push/native/status", "/api/push/voip", "/api/push/voip/status":
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func handleVersion(mgr *Manager, buildID func() string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		// The bundle id must not be cached: it is the signal a client polls to
		// learn that the code it is running is no longer the code being served.
		w.Header().Set("Cache-Control", "no-store")
		result := mgr.Version()
		result.BuildID = buildID()
		writeJSON(w, http.StatusOK, result)
	}
}

// bodyTimeoutMiddleware bounds how long a request body may take to arrive,
// closing the slowloris-on-body hole: headers pass ReadHeaderTimeout, then the
// body is dribbled to pin a goroutine indefinitely. WebSocket upgrades are
// exempt — they are long-lived and manage their own deadlines — so this does not
// sever them, which a global http.Server.ReadTimeout would. The deadline governs
// only reads from the client, so streaming (SSE) responses are unaffected.
func bodyTimeoutMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isWebSocketUpgrade(r) {
			// Best-effort: SetReadDeadline is unsupported on a few ResponseWriter
			// wrappers; ignore the error and proceed without a deadline.
			_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(30 * time.Second))
		}
		next.ServeHTTP(w, r)
	})
}

func isWebSocketUpgrade(r *http.Request) bool {
	if r.Method != http.MethodGet || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || r.Header.Get("Sec-WebSocket-Key") == "" || r.Header.Get("Sec-WebSocket-Version") != "13" {
		return false
	}
	for _, value := range r.Header.Values("Connection") {
		for _, token := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
				return true
			}
		}
	}
	return false
}

// authCookieName holds the shared token once a client has authenticated via
// ?token=. It is HttpOnly so page scripts cannot read it.
const authCookieName = "moa_auth"

// authCookieMaxAge makes the auth cookie persistent rather than session-scoped:
// the client is an installed mobile PWA, where session cookies evaporate often
// and would force re-visiting ?token= constantly. 90 days keeps re-auth
// acceptably sporadic.
const authCookieMaxAge = int(90 * 24 * time.Hour / time.Second)

// authMiddleware accepts the existing shared-token cookie/query flow and, when
// configured, a revocable device credential. Query-token authentication keeps
// its redirect behavior so the shared secret does not remain in a URL.
func tokenEqual(got, want string) bool {
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// hostMiddleware rejects requests whose Host header is not allowed, defeating
// DNS-rebinding attacks (where a malicious page resolves an attacker domain to
// 127.0.0.1 to reach a local server). Origin checks do not help here: for a
// rebinding attack Origin and Host both belong to the attacker's domain.
//
// Always allowed: localhost and any IP literal (a fixed IP cannot be rebound).
// Extra named hosts (e.g. a Tailscale MagicDNS name) come from --allowed-hosts.
// The port is ignored when comparing.
func hostMiddleware(allowedHosts []string, next http.Handler) http.Handler {
	allowed := map[string]bool{"localhost": true}
	for _, h := range allowedHosts {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			allowed[h] = true
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := hostnameOnly(r.Host)
		if allowed[host] || net.ParseIP(host) != nil {
			next.ServeHTTP(w, r)
			return
		}
		http.Error(w, fmt.Sprintf("forbidden host %q: pass --allowed-hosts to permit it", host), http.StatusForbidden)
	})
}

// hostnameOnly strips the port from a Host header value and lowercases it,
// handling bracketed IPv6 literals with or without a port.
func hostnameOnly(hostport string) string {
	if hostport == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return strings.ToLower(h)
	}
	// No port present: may still be a bracketed IPv6 literal like "[::1]".
	h := strings.TrimSuffix(strings.TrimPrefix(hostport, "["), "]")
	return strings.ToLower(h)
}

func csrfMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" && r.Method != "HEAD" {
			if r.Header.Get("X-Moa-Request") == "" {
				http.Error(w, "missing X-Moa-Request header", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func handleListModels(mgr *Manager) http.HandlerFunc {
	type modelInfo struct {
		Retired          bool     `json:"retired,omitempty"`
		ProviderName     string   `json:"provider_name,omitempty"`
		Thinking         []string `json:"thinking,omitempty"`
		ID               string   `json:"id"`
		Name             string   `json:"name"`
		Provider         string   `json:"provider"`
		Alias            string   `json:"alias,omitempty"`
		MaxInput         int      `json:"max_input,omitempty"`
		ReasoningEfforts []string `json:"reasoning_efforts,omitempty"`
		// Catalog order cannot tell clients which route a legacy bare ID authorizes.
		BareIDMatches bool `json:"bare_id_matches"`
		// NoThinking marks a model that offers no thinking levels at all, so
		// the selector offers none.
		NoThinking bool `json:"no_thinking,omitempty"`
		// Agent marks a model an ACP agent runs (Antigravity, acp_agents):
		// its thinking positions are the agent's own levels, from low up.
		Agent bool `json:"agent,omitempty"`
		// DaybreakSupported is set only when the account's catalog is known
		// to offer Daybreak on this model over the selected transport.
		DaybreakSupported bool `json:"daybreak_supported,omitempty"`
		// DaybreakPending is set while the catalog hasn't been read yet on
		// the plan transport, so a client asks again instead of keeping this
		// answer.
		DaybreakPending bool `json:"daybreak_pending,omitempty"`
	}
	return func(w http.ResponseWriter, _ *http.Request) {
		// Reload the global overlay as well as listing runtime provider models.
		core.LoadGlobalConfig()
		entries := core.SessionModelCatalog()
		var availability core.DaybreakAvailability
		if mgr != nil && mgr.daybreakCatalog != nil {
			availability = mgr.daybreakCatalog()
		}
		models := make([]modelInfo, len(entries))
		for i, e := range entries {
			p, _ := core.CustomProviderFor(e.Model.Provider)
			efforts := core.ReasoningEffortsForModel(e.Model)
			models[i] = modelInfo{
				Retired:      e.Model.Retired,
				ProviderName: p.Name, Thinking: core.CustomThinking(e.Model),
				ID:                e.Model.ID,
				BareIDMatches:     core.IsModelAllowed(e.Model, []string{e.Model.ID}),
				Name:              e.Model.Name,
				Provider:          e.Model.Provider,
				Alias:             e.Alias,
				MaxInput:          e.Model.MaxInput,
				ReasoningEfforts:  efforts,
				NoThinking:        efforts != nil && len(efforts) == 0,
				Agent:             core.IsAgentProvider(e.Model.Provider),
				DaybreakSupported: availability.Known && availability.Sendable(e.Model),
				DaybreakPending:   !availability.Known && availability.Sendable(e.Model),
			}
		}
		writeJSON(w, http.StatusOK, models)
	}
}

func handleListSessions(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Owner conversations are hidden by default: they are not work waiting
		// for the user. ?include=owners is for the client that shows them.
		q := r.URL.Query()
		opts := ListOptions{IncludeOwners: q.Get("include") == "owners"}
		lite := q.Get("saved") == "counts"
		since := strings.TrimSpace(r.Header.Get("X-Moa-Sessions-Since"))
		if lite {
			since = ""
		}
		tracker := mgr.sessionRosterTracker(opts.IncludeOwners)
		list, rev, upserted, deleted, isDelta, err := tracker.observe(r.Context(), since, func() ([]SessionInfo, error) {
			return mgr.ListWith(opts), nil
		})
		if err != nil {
			return
		}
		w.Header().Set("X-Moa-Sessions-Rev", rev)
		w.Header().Add("Vary", "X-Moa-Sessions-Since")
		if isDelta {
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, sessionRosterDelta{
				Delta:    true,
				Revision: rev,
				Upserted: upserted,
				Deleted:  deleted,
			})
			return
		}
		if lite {
			var also []string
			if raw := q.Get("also"); raw != "" {
				also = strings.Split(raw, ",")
			}
			sessions, counts := mgr.liteRoster(r.Context(), list, also)
			writeJSONConditional(w, r, sessionRosterLite{
				Sessions:    sessions,
				Revision:    rev,
				SavedCounts: counts,
			})
			return
		}
		writeJSONConditional(w, r, list)
	}
}

func handleCreateSession(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limitBody(w, r, maxJSONBodySize)
		var opts CreateOpts
		if err := json.NewDecoder(r.Body).Decode(&opts); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		sess, err := mgr.CreateSession(opts)
		if err != nil {
			if errors.Is(err, ErrInvalidCWD) || errors.Is(err, ErrInvalidModel) || errors.Is(err, ErrInvalidThinking) || errors.Is(err, ErrInvalidPermissionMode) || errors.Is(err, ErrInvalidTimezone) {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusCreated, mgr.sessionInfo(sess))
	}
}

func handleGetSession(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := mgr.Get(r.PathValue("id"))
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, mgr.sessionInfo(sess))
	}
}

func handleDeleteSession(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := mgr.Delete(r.PathValue("id"))
		if errors.Is(err, ErrNotFound) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if errors.Is(err, ErrOwnerSession) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// handleCloseSession unloads a session from memory, leaving it on disk. This is
// the "close" of the UI: the conversation stays in the list as saved and can be
// reopened, unlike DELETE which is irreversible.
func handleCloseSession(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := mgr.CloseSession(r.PathValue("id"))
		if errors.Is(err, session.ErrNotFound) || errors.Is(err, ErrNotFound) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if errors.Is(err, ErrBusy) {
			http.Error(w, "session is busy; cancel the run before closing it", http.StatusConflict)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

func handleSend(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limitBody(w, r, maxSendBodySize)
		var body struct {
			ColdReturnVisible bool         `json:"cold_return_visible"`
			Text              string       `json:"text"`
			Attachments       []Attachment `json:"attachments"`
			SteerID           string       `json:"steer_id"`
			MsgID             string       `json:"msg_id"`
			// SessionMentions are the sessions the human explicitly selected
			// (@). Only this list mints the read_session receipt; the text
			// never does.
			SessionMentions json.RawMessage `json:"session_mentions"`
			// Redirect, when the session is busy, withdraws the run's tool
			// calls not yet started so this message is read first. Without
			// it the message waits for the current tool batch.
			Redirect bool `json:"redirect"`
			// Once says msg_id identifies this message however it is delivered,
			// so sending it again is the same message: the answer is then a
			// success with "duplicate", and nothing is sent. Clients that omit
			// it keep the older meaning, where a used msg_id is re-minted.
			Once bool `json:"once"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		if body.Text == "" && len(body.Attachments) == 0 {
			http.Error(w, "text required", http.StatusBadRequest)
			return
		}
		mentions, err := parseSessionMentions(body.SessionMentions)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		sessionID := r.PathValue("id")
		// Authorship comes from the authenticated connection only: nothing in
		// the request body can claim to be a remote MCP client.
		var via map[string]any
		if identity, ok := requestAuthIdentity(r); ok && identity.Kind == "mcp" {
			via = remoteMCPCustom(identity.Client)
		}
		action, acceptedID, descriptors, err := mgr.sendHumanMessage(sessionID, body.Text, body.Attachments, body.SteerID, body.MsgID, mentions, body.Redirect, via, body.ColdReturnVisible, body.Once)
		switch {
		case errors.Is(err, bus.ErrMessageAlreadyAccepted):
			writeJSON(w, http.StatusAccepted, map[string]any{
				"action": "send", "msg_id": body.MsgID, "duplicate": true, "attachments": []AttachmentDTO{},
			})
		case errors.Is(err, ErrNotFound):
			http.Error(w, "not found", http.StatusNotFound)
		case errors.Is(err, ErrBadAttachment):
			http.Error(w, err.Error(), http.StatusBadRequest)
		case errors.Is(err, bus.ErrSteerQueueFull):
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		default:
			resp := struct {
				Action      string          `json:"action"`
				SteerID     string          `json:"steer_id,omitempty"`
				MsgID       string          `json:"msg_id,omitempty"`
				Attachments []AttachmentDTO `json:"attachments"`
			}{Action: action, Attachments: make([]AttachmentDTO, 0, len(descriptors))}
			// The accepted identity is a chip ID for a steer and a message ID
			// for a direct send. Echo it under the right name: a client-supplied
			// msg_id that was malformed or already taken was re-minted server
			// side, and the sender needs the effective one to reconcile its
			// optimistic message (otherwise the broadcast would double it).
			if action == "steer" {
				resp.SteerID = acceptedID
			} else {
				resp.MsgID = acceptedID
			}
			for _, d := range descriptors {
				resp.Attachments = append(resp.Attachments, attachmentDTO(sessionID, d))
			}
			writeJSON(w, http.StatusAccepted, resp)
		}
	}
}

// handleStashSecrets accepts credential values without adding them to a chat
// message. The staged directory note, not the values, is what reaches the
// agent. This is not a vault: the agent runs as the same Unix user and can
// read the staged files.
func handleStashSecrets(mgr *Manager) http.HandlerFunc {
	type secretDTO struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	type request struct {
		Secrets []secretDTO `json:"secrets"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		limitBody(w, r, maxJSONBodySize)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		var body request
		if err := decoder.Decode(&body); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		if decoder.Decode(&struct{}{}) != io.EOF {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		entries := make([]secrets.Entry, len(body.Secrets))
		for i, secret := range body.Secrets {
			entries[i] = secrets.Entry{Name: secret.Name, Value: secret.Value}
		}
		dir, names, err := mgr.stashSecrets(r.PathValue("id"), entries)
		switch {
		case errors.Is(err, ErrNotFound):
			http.Error(w, "not found", http.StatusNotFound)
		case errors.Is(err, bus.ErrSteerQueueFull):
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		case err != nil:
			// pkg/secrets errors name aliases only, never values. Do not log this
			// path: a request body must never become a credential log sink.
			http.Error(w, err.Error(), http.StatusBadRequest)
		default:
			writeJSON(w, http.StatusAccepted, struct {
				Directory string   `json:"directory"`
				Aliases   []string `json:"aliases"`
			}{Directory: dir, Aliases: names})
		}
	}
}

// AttachmentDTO is the public metadata returned for attachments created by a
// send. The URL is served by the attachment endpoint.
type AttachmentDTO struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Mime   string `json:"mime"`
	Size   int64  `json:"size"`
	Kind   string `json:"kind"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	URL    string `json:"url"`
}

func attachmentDTO(sessionID string, d attachment.Descriptor) AttachmentDTO {
	return AttachmentDTO{
		ID: d.ID, Name: d.Name, Mime: d.Mime, Size: d.Size, Kind: d.Kind,
		Width: d.Width, Height: d.Height,
		URL: fmt.Sprintf("/api/sessions/%s/attachments/%s", sessionID, d.ID),
	}
}

func handlePermissionDecision(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := mgr.Get(r.PathValue("id"))
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		limitBody(w, r, maxJSONBodySize)
		var body struct {
			ID       string `json:"id"`
			Approved bool   `json:"approved"`
			Feedback string `json:"feedback"`
			Allow    string `json:"allow"`
			Rule     string `json:"rule"`
			Action   string `json:"action"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		if body.ID == "" {
			http.Error(w, "permission request ID is required", http.StatusBadRequest)
			return
		}
		if body.Action == "add_rule" {
			if err := sess.runtime.Bus.Execute(bus.AddPermissionRule{
				PermissionID: body.ID, Rule: body.Rule,
			}); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if err := sess.runtime.Bus.Execute(bus.ResolvePermission{
			PermissionID: body.ID,
			Approved:     body.Approved,
			Feedback:     body.Feedback,
			AllowPattern: body.Allow,
		}); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func handleAskUserResponse(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sessionID := r.PathValue("id")
		sess, live := mgr.Get(sessionID)
		limitBody(w, r, maxJSONBodySize)
		var body struct {
			ID      string   `json:"id"`
			Answers []string `json:"answers"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			if !live {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		responder := askuser.Responder{Kind: askuser.ResponderUser}
		if identity, ok := requestAuthIdentity(r); ok {
			responder.Via = identity.auditID()
		}
		// A durable question is answered through the store, loaded or not: the
		// session it names, and only that one, is woken by the answer.
		if mgr.questions.engaged() {
			stored, err := mgr.tasks.GetQuestion(r.Context(), body.ID)
			switch {
			case err == nil:
				answerErr := mgr.questions.Answer(r.Context(), sessionID, body.ID, body.Answers, responder)
				if answerErr == nil {
					texts := make([]string, 0, len(stored.Questions))
					for _, q := range stored.Questions {
						texts = append(texts, q.Text)
					}
					mgr.tellOwnerUserSaid(sessionID, userSaid{kind: owner.UserSaidAnswer, text: strings.Join(body.Answers, " | "), ref: body.ID, question: askQuestionText(texts)})
				}
				writeQuestionResult(w, answerErr)
				return
			case !errors.Is(err, tasks.ErrQuestionNotFound):
				http.Error(w, "questions unavailable", http.StatusInternalServerError)
				return
			}
		}
		if !live {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		var asked []string
		if ask := sess.runtime.Context().Approvals.PendingInfo().Ask; ask != nil && ask.ID == body.ID {
			for _, q := range ask.Questions {
				asked = append(asked, q.Text)
			}
		}
		if err := sess.runtime.Bus.Execute(bus.ResolveAskUser{AskID: body.ID, Answers: body.Answers, Responder: responder}); err != nil {
			if errors.Is(err, errFenceBarred) {
				writeFenceBarred(w)
				return
			}
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mgr.tellOwnerUserSaid(sessionID, userSaid{kind: owner.UserSaidAnswer, text: strings.Join(body.Answers, " | "), ref: body.ID, question: askQuestionText(asked)})
		w.WriteHeader(http.StatusNoContent)
	}
}

// handleDismissQuestion closes an open question without answering it: the
// human's way to put a question away. No model call, no event, idempotent.
func handleDismissQuestion(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if mgr.questions == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		writeQuestionResult(w, mgr.questions.Dismiss(r.Context(), r.PathValue("id"), r.PathValue("qid")))
	}
}

// writeQuestionResult maps the question store's outcomes to the status the
// contract names: 204 done (or already done the same way), 404 unknown or
// another session's, 409 closed otherwise, 400 refused, 503 retry (the
// session's last Stop is not saved yet).
func writeQuestionResult(w http.ResponseWriter, err error) {
	var conflict *tasks.ErrQuestionConflict
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, tasks.ErrQuestionNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.As(err, &conflict), errors.Is(err, tasks.ErrQuestionThreadFull):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, askuser.ErrRequiresTap), errors.Is(err, tasks.ErrAnswerCount):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, errFenceBarred):
		writeFenceBarred(w)
	default:
		slog.Warn("questions: request failed", "error", err)
		http.Error(w, "question store error", http.StatusInternalServerError)
	}
}

// writeFenceBarred answers a request refused because the session's last Stop is
// not saved yet: the same request succeeds once it is.
func writeFenceBarred(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "2")
	http.Error(w, "The last Stop is not saved yet; retry the answer in a moment.", http.StatusServiceUnavailable)
}

func handleConfig(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := mgr.Get(r.PathValue("id"))
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		limitBody(w, r, maxJSONBodySize)
		var body struct {
			Model          string `json:"model"`
			Thinking       string `json:"thinking"`
			PermissionMode string `json:"permission_mode"`
			// Pointer: 0 is a real value here ("compact at the model window"),
			// so only nil can mean "this request isn't changing the threshold".
			CompactAt *int `json:"compact_at"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}

		result := map[string]any{}

		if body.PermissionMode != "" {
			mode, err := mgr.SetPermissionMode(sess.ID, body.PermissionMode)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			result["permission_mode"] = mode
		}

		if body.Model != "" || body.Thinking != "" {
			reconf, err := mgr.ReconfigureSession(sess.ID, body.Model, body.Thinking)
			if err != nil {
				if errors.Is(err, ErrBusy) {
					http.Error(w, "session is busy", http.StatusConflict)
					return
				}
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			for k, v := range reconf {
				result[k] = v
			}
		}

		if body.CompactAt != nil {
			tokens, err := mgr.SetCompactAt(sess.ID, *body.CompactAt)
			if err != nil {
				if errors.Is(err, ErrBusy) {
					http.Error(w, "session is busy", http.StatusConflict)
					return
				}
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			result["compact_at"] = tokens
		}

		writeJSON(w, http.StatusOK, result)
	}
}

func handleWebSocket(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := mgr.Get(r.PathValue("id"))
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}

		conn, err := websocket.Accept(w, r, wsAcceptOptions())
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "") //nolint:errcheck
		lease, err := deviceLeaseForWebSocket(r, func(string) {
			_ = conn.CloseNow() // revoke/expiry must not wait for a peer close handshake
		})
		if err != nil {
			_ = conn.CloseNow()
			return
		}
		if lease != nil {
			defer lease.release()
		}
		var leaseDone <-chan struct{}
		if lease != nil {
			leaseDone = lease.Done()
		}
		sess.wsConns.Add(1)
		defer sess.wsConns.Add(-1)

		// Whether this viewer actually has the session on screen is what push
		// asks (see subscribePush). A connected socket alone proves nothing: a
		// backgrounded tab keeps its socket, and a phone keeps it for ~90 s
		// after the screen locks.
		viewer := sess.presence.join()
		defer sess.presence.leave(viewer)

		// The client speaks on this socket only to report presence. Reading is
		// also what answers the keepalive pings, as CloseRead used to.
		// It may also probe the socket (see wsProbe); the answer goes out from
		// the writer loop below, behind anything already queued.
		ctx, stopReading := context.WithCancel(r.Context())
		defer stopReading()
		conn.SetReadLimit(presenceMaxMessage)
		probes := make(chan struct{}, 1)
		go func() {
			defer stopReading()
			for {
				kind, data, err := conn.Read(ctx)
				if err != nil {
					return
				}
				if kind != websocket.MessageText {
					continue
				}
				if isWSProbe(data) {
					select {
					case probes <- struct{}{}:
					default: // one answer already pending covers this probe too
					}
					continue
				}
				viewer.apply(data)
			}
		}()
		query := r.URL.Query()

		// Subscribe before taking the init snapshot. Events published while the
		// snapshot is assembled are queued by the reactor and sent immediately
		// after init, rather than being lost in the old snapshot→subscribe gap.
		reactor := newWsReactor(sess.runtime.Bus, sess.infra.sessionCtx, sess.CWD, &sess.editStartLines)
		defer reactor.cleanup()

		// The sequence cut and the in-flight state (streaming aggregate + live
		// tool calls) are captured TOGETHER under the session's streamMu
		// (SnapshotInFlightWithCut), so an accumulative streamed delta is either
		// already folded into the aggregate AND at/below the cut, or absent AND
		// published above it — never both (which would double-render the partial
		// reply). The same gate covers the live tool calls: a call must not be
		// missing from the snapshot while the events announcing it are at/below
		// the cut (never replayed), or its row would come back nameless. Events
		// at or before the cut are represented by init and must not be replayed;
		// events after it are already queued in the reactor, even during a slow
		// write.
		streaming, liveTools, cut := sess.runtime.Context().SnapshotInFlightWithCut()
		sinceMsg := query.Get("since_msg")
		initData := buildInitData(sess, streaming, liveTools, sinceMsg)
		initData.LastSeq = cut
		// Resolve once, outside the ordered bus subscriber. The owner's socket
		// snapshots carry the same projection as REST; roster_changed remains
		// the signal for a batch change without a session state transition.
		var reportKey string
		if sess.Kind == session.KindOwner {
			ref := mgr.ownerRefFor(sess.codebaseKey, sess.CWD)
			if ref.sessionID == sess.ID {
				reportKey = ref.key
				initData.PendingReports = mgr.reports.pendingFor(reportKey)
			}
		}
		if cursor, err := mgr.ReadCursor(sess.ID); err == nil {
			initData.ReadThroughMsgID = &cursor
		}
		abortInit := func() bool {
			if deviceLeaseClosed(lease) {
				return true
			}
			select {
			case <-reactor.Done():
				return true
			default:
				return false
			}
		}
		chunked := query.Get("init_chunks") == "1"
		if deviceLeaseClosed(lease) || writeInit(ctx, conn, Event{Type: "init", Data: initData, Seq: cut}, chunked, abortInit) != nil {
			return
		}

		// Keepalive: ping periodically so a silently half-open connection (common
		// on mobile network switches, where no close frame ever arrives) is
		// detected. A dead ping (see wsMaxMissedPongs) cancels ctx and returns
		// from the handler, which decrements wsConns via defer — otherwise a
		// zombie viewer would freeze the session AND keep counting as a live
		// viewer. It runs beside the writer because waiting for a pong can take
		// up to wsPongTimeout, and events must keep flowing meanwhile.
		pingDone := make(chan struct{})
		go func() {
			defer close(pingDone)
			wsKeepalive(ctx, conn, wsPingInterval, wsPongTimeout, wsMaxMissedPongs)
			stopReading()
		}()
		defer func() {
			stopReading()
			<-pingDone
		}()

		streamV2 := query.Get("stream") == "2"
		write := func(evt Event) bool {
			if deviceLeaseClosed(lease) {
				return false
			}
			if reportKey != "" && evt.Type == "state_change" {
				if data, ok := evt.Data.(StateChangeData); ok {
					data.PendingReports = mgr.reports.pendingFor(reportKey)
					evt.Data = data
				}
			}
			if streamV2 {
				evt = streamV2Event(evt)
			}
			if wsWriteJSON(ctx, conn, evt) != nil {
				return false
			}
			sess.ttft.wsWritten(evt.Type)
			return true
		}
		// Deltas are coalesced on a trailing window: the first one after a
		// quiet spell goes out at once, those arriving within wsDeltaWindow
		// wait in held and leave together. Any other event flushes held
		// first, so ordering is unchanged.
		var held *Event
		window := time.NewTimer(wsDeltaWindow)
		window.Stop()
		windowOpen := false
		defer window.Stop()

		for {
			select {
			case evt := <-reactor.Events():
				// Bus sequences deliberately use ordinary ordering everywhere they
				// cross this protocol: a uint64 wrap is not plausible during one
				// process lifetime, and the frontend JSON number would cease being
				// exact far earlier. The one ambiguous wrap value fails closed by
				// reconnecting instead of comparing it as an old event.
				if evt.Seq == 0 {
					return
				}
				if evt.Seq <= cut {
					continue
				}
				if coalescibleWsEvent(evt.Type) {
					if held != nil && mergeWsDelta(held, evt) {
						continue
					}
					if held != nil {
						if !write(*held) {
							return
						}
						held = nil
					}
					if windowOpen {
						held = &evt
						continue
					}
					if !write(evt) {
						return
					}
					window.Reset(wsDeltaWindow)
					windowOpen = true
					continue
				}
				if held != nil {
					if !write(*held) {
						return
					}
					held = nil
				}
				if !write(evt) {
					return
				}
			case <-window.C:
				windowOpen = false
				if held != nil {
					if !write(*held) {
						return
					}
					held = nil
					window.Reset(wsDeltaWindow)
					windowOpen = true
				}
			case <-probes:
				// Behind anything already queued, including a held delta.
				if held != nil {
					if !write(*held) {
						return
					}
					held = nil
				}
				if err := wsWriteJSON(ctx, conn, wsProbeAck); err != nil {
					return
				}
			case <-reactor.Done():
				conn.Close(websocket.StatusGoingAway, "session closed") //nolint:errcheck
				return
			case <-leaseDone:
				return
			case <-ctx.Done():
				return
			}
		}
	}
}

func handleTrustMCP(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := mgr.Get(r.PathValue("id"))
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}

		cwd := sess.CWD
		mcpPath := fmt.Sprintf("%s/.mcp.json", cwd)
		if _, err := core.LoadMCPFile(mcpPath); err != nil {
			http.Error(w, fmt.Sprintf("invalid .mcp.json: %v", err), http.StatusBadRequest)
			return
		}

		// Hold configMutationMu across the trust write AND the reload: a concurrent
		// GLOBAL ToggleMCPServer also does a read-modify-write of the global
		// config, so the two must not interleave (lost update / temp-file
		// collision). ToggleMCPServer takes configMutationMu then the per-session
		// lifecycle guard; we take the same order below.
		mgr.configMutationMu.Lock()
		defer mgr.configMutationMu.Unlock()

		if err := core.SaveGlobalConfig(func(cfg *core.MoaConfig) {
			if core.IsMCPPathTrusted(*cfg, cwd) {
				return
			}
			cfg.TrustedMCPPaths = append(cfg.TrustedMCPPaths, cwd)
		}); err != nil {
			http.Error(w, "failed to save trust", http.StatusInternalServerError)
			return
		}

		sessionCfg := mgr.loadConfig(cwd)
		// Serialize the reload with this session's reconcile/restart via the
		// per-session lifecycle guard: reloadMCP swaps the manager/controller and
		// mutates the shared tool registry, which must not overlap a deferred
		// reconcile or a restart.
		sess.mcpLifecycleMu.Lock()
		err := sess.reloadMCP(sessionCfg)
		sess.mcpLifecycleMu.Unlock()
		if err != nil {
			if errors.Is(err, ErrBusy) {
				http.Error(w, "session is busy; try again when idle", http.StatusConflict)
				return
			}
			http.Error(w, fmt.Sprintf("MCP reload failed: %v", err), http.StatusInternalServerError)
			return
		}

		writeJSON(w, http.StatusOK, mgr.sessionInfo(sess))
	}
}

// handleMCPStatus returns the policy-decorated health snapshot of a session's
// MCP servers, plus any disabled preferences that
// don't match a configured server.
func handleMCPStatus(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := mgr.Get(r.PathValue("id"))
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		// Always an array (never null) so the client can render an empty panel.
		status := sess.MCPStatus()
		if status == nil {
			status = []mcp.ControllerStatus{}
		}
		unmatched := sess.mcpUnmatchedDisabled()
		if unmatched == nil {
			unmatched = []mcp.UnmatchedDisabled{}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"servers":            status,
			"unmatched_disabled": unmatched,
		})
	}
}

// handleMCPRestart restarts a single MCP server for a session and returns its
// post-restart decorated status.
func handleMCPRestart(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := mgr.Get(r.PathValue("id"))
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		server := r.PathValue("server")
		if _, err := sess.RestartMCPServer(server); err != nil {
			switch {
			case errors.Is(err, ErrNoMCP):
				http.Error(w, "session has no MCP servers", http.StatusNotFound)
			case errors.Is(err, mcp.ErrUnknownServer):
				http.Error(w, fmt.Sprintf("unknown MCP server %q", server), http.StatusNotFound)
			case errors.Is(err, mcp.ErrServerDisabled):
				http.Error(w, "server is disabled; enable it before restarting", http.StatusConflict)
			case errors.Is(err, mcp.ErrRestartUnsupported):
				http.Error(w, "restarting a single MCP server is not supported on this platform", http.StatusNotImplemented)
			case errors.Is(err, ErrBusy):
				http.Error(w, "session is busy; try again when it is idle", http.StatusConflict)
			default:
				http.Error(w, fmt.Sprintf("restart failed: %v", err), http.StatusInternalServerError)
			}
			return
		}
		// Return the decorated snapshot so the client sees the same shape as GET.
		st, _ := sess.mcpServerStatus(server)
		writeJSON(w, http.StatusOK, st)
	}
}

// handleMCPToggle applies a disable/enable preference for one server in one
// scope, persisting project/global scopes and fanning the change out to every
// affected open session.
func handleMCPToggle(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := mgr.Get(r.PathValue("id"))
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		server := r.PathValue("server")
		if server == "" {
			http.Error(w, "empty server name", http.StatusBadRequest)
			return
		}

		var body struct {
			Scope    string `json:"scope"`
			Disabled bool   `json:"disabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON body", http.StatusBadRequest)
			return
		}
		scope, err := parseMCPScope(body.Scope)
		if err != nil {
			http.Error(w, "scope must be one of session, project, global", http.StatusBadRequest)
			return
		}
		if !sess.mcpServerConfigured(server) {
			http.Error(w, fmt.Sprintf("unknown MCP server %q", server), http.StatusNotFound)
			return
		}

		res, err := mgr.ToggleMCPServer(sess, mcpDisableParams{Scope: scope, Disabled: body.Disabled}, server)
		if err != nil {
			switch {
			case errors.Is(err, ErrScopeInvalid):
				http.Error(w, "scope must be one of session, project, global", http.StatusBadRequest)
			default:
				http.Error(w, fmt.Sprintf("saving preference failed: %v", err), http.StatusInternalServerError)
			}
			return
		}

		st, _ := sess.mcpServerStatus(server)
		status := http.StatusOK
		if res.pending > 0 {
			status = http.StatusAccepted
		}
		writeJSON(w, status, map[string]any{
			"server":            st,
			"affected_sessions": res.affected,
			"pending_sessions":  res.pending,
		})
	}
}

func handleResumeSession(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, err := mgr.ResumeSession(r.PathValue("id"))
		if err != nil {
			if errors.Is(err, session.ErrNotFound) {
				http.Error(w, "saved session not found", http.StatusNotFound)
				return
			}
			if errors.Is(err, ErrBusy) {
				http.Error(w, "session already active", http.StatusConflict)
				return
			}
			if errors.Is(err, ErrInvalidCWD) || errors.Is(err, ErrInvalidModel) {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, mgr.sessionInfo(sess))
	}
}

func handleReadSession(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		throughSeq, err := strconv.ParseUint(r.URL.Query().Get("through_seq"), 10, 64)
		if err != nil {
			http.Error(w, "invalid through_seq", http.StatusBadRequest)
			return
		}
		if err := mgr.MarkSessionRead(r.PathValue("id"), throughSeq, r.URL.Query().Get("attention_namespace")); err != nil {
			if errors.Is(err, ErrNotFound) {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			if errors.Is(err, ErrStaleAttentionNamespace) {
				http.Error(w, "stale attention namespace", http.StatusConflict)
				return
			}
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func handleCancel(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := mgr.Cancel(r.PathValue("id"))
		switch {
		case errors.Is(err, ErrNotFound):
			http.Error(w, "not found", http.StatusNotFound)
		case err != nil:
			http.Error(w, err.Error(), http.StatusBadRequest)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
}

// handleCancelAndRecall is the interactive frontend variant of cancel. It
// preserves the public cancel endpoint's no-content contract while returning
// only the steers the server atomically discarded, so a client can recall them
// to its composer without resending a steer that already reached history. The
// items travel with their text: a steer admitted after the client's queue
// snapshot must come back too. An optional stop_id is echoed in the reply and
// in the steers_canceled broadcast, so the client that stopped can tell its
// own discards from anyone else's.
func handleCancelAndRecall(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		op, err := readSteerOperation(w, r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		discarded, err := mgr.CancelWithDiscardedSteers(r.PathValue("id"), op.StopID)
		// The run did stop: the steers it discarded must still reach the
		// composer, with the storage failure reported beside them.
		fenceErr := ""
		if errors.Is(err, errFenceNotSaved) {
			fenceErr, err = err.Error(), nil
		}
		switch {
		case errors.Is(err, ErrNotFound):
			http.Error(w, "not found", http.StatusNotFound)
		case err != nil:
			http.Error(w, err.Error(), http.StatusBadRequest)
		default:
			ids := make([]string, 0, len(discarded))
			for _, steer := range discarded {
				// A task notice or an event is not the owner's text: it is
				// kept in the transcript instead, so it must not come back to
				// the composer. Neither is a voice call's record.
				if !returnsToComposer(steer) {
					continue
				}
				ids = append(ids, steer.ID)
			}
			resp := map[string]any{
				"discarded_steer_ids": ids,
				"discarded_steers":    recallableSteers(discarded),
				"stop_id":             op.StopID,
			}
			if fenceErr != "" {
				resp["fence_error"] = fenceErr
			}
			writeJSON(w, http.StatusOK, resp)
		}
	}
}

// handleRedirectSteers marks the session's whole queue Redirect: the run reads
// it before its next tool starts. It answers the IDs marked, empty when the
// queue had already been read or recalled.
func handleRedirectSteers(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := mgr.Get(r.PathValue("id"))
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		ids := []string{}
		if err := sess.runtime.Bus.Execute(bus.RedirectQueue{Redirected: &ids}); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if ids == nil {
			ids = []string{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"redirected_steer_ids": ids})
	}
}

// handleCancelSteers is the queue recall: it drops the steer messages and
// commands still queued (not yet delivered) for a session's agent, leaving
// incoming items (events, task notices, reports) queued for the run. Clients that opt in receive the exact items removed,
// so a recall never loses a steer that arrived after their queue snapshot.
// The historical 204 remains the default for installed and third-party clients.
// An optional recall_id is echoed like cancel-and-recall's stop_id.
func handleCancelSteers(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := mgr.Get(r.PathValue("id"))
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		op, err := readSteerOperation(w, r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// A recall must not leave an accepted answer free to start a run.
		fenceErr := mgr.questions.Fence(mgr.baseCtx, sess.ID, false)
		var discarded []core.SteerItem
		if err := sess.runtime.Bus.Execute(bus.CancelSteer{DiscardedSteers: &discarded, RecallID: op.RecallID}); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if fenceErr != nil {
			// The steers are withdrawn; only the answers' fence failed.
			slog.Warn("recall: steers withdrawn but the answer fence was not saved", "session", sess.ID, "error", fenceErr)
		}
		if r.Header.Get("X-Moa-Steers-Cancel-Response") == "discarded" {
			steers := recallableSteers(discarded)
			ids := make([]string, len(steers))
			for i, steer := range steers {
				ids[i] = steer.ID
			}
			reply := map[string]any{
				"discarded_steer_ids": ids,
				"discarded_steers":    steers,
				"recall_id":           op.RecallID,
			}
			// The recall happened; only the decision about accepted answers is
			// not saved. The client has to be able to tell its user.
			if fenceErr != nil {
				reply["fence_error"] = fenceErr.Error()
			}
			writeJSON(w, http.StatusOK, reply)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// steerOperation is the optional body of a Stop or queue recall: the client's
// correlation ID for it. Bodiless requests remain valid.
type steerOperation struct {
	StopID   string `json:"stop_id"`
	RecallID string `json:"recall_id"`
}

const maxSteerOperationID = 128

func readSteerOperation(w http.ResponseWriter, r *http.Request) (steerOperation, error) {
	var op steerOperation
	limitBody(w, r, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&op); err != nil && !errors.Is(err, io.EOF) {
		return op, fmt.Errorf("invalid body: %w", err)
	}
	if len(op.StopID) > maxSteerOperationID || len(op.RecallID) > maxSteerOperationID {
		return op, fmt.Errorf("operation id too long")
	}
	return op, nil
}

// recallableSteers projects discarded steers to what a client may put back in
// the composer. Task notices stay in the transcript instead, and internal
// steers were never the owner's text.
func recallableSteers(discarded []core.SteerItem) []PendingSteerData {
	steers := make([]PendingSteerData, 0, len(discarded))
	for _, steer := range discarded {
		if steer.Internal || !returnsToComposer(steer) {
			continue
		}
		steers = append(steers, PendingSteerData{
			ID:              steer.ID,
			Text:            steer.Text,
			Command:         steer.IsBarrier(),
			Images:          countImageContent(steer.Content),
			SessionMentions: steerSessionMentions(steer),
		})
	}
	return steers
}

// returnsToComposer reports whether a withdrawn steer is text the owner may
// get back in the composer. Incoming items (events, task notices, reports),
// question answers, voice records and reactions never are.
func returnsToComposer(steer core.SteerItem) bool {
	_, voice := voiceQueuedText(steer.Custom)
	return !steer.IsIncoming() && !isAdmissionReceipt(steer.Custom) && !voice && steer.Custom["source"] != core.SourceReaction
}

// incomingLabel names an incoming queued item in a few words for the queue
// marker: "tareas-winerim · message.posted", "Message from BiteRim",
// "Scheduled task #4773", "Report". Never the prompt the agent reads.
func incomingLabel(custom map[string]any) string {
	str := func(key string) string {
		v, _ := custom[key].(string)
		return oneLineTitle(sanitizeEventHeader(v))
	}
	label := ""
	switch {
	case custom["source"] == reportSource:
		label = "Report"
		n, _ := custom["count"].(int)
		if f, ok := custom["count"].(float64); ok {
			n = int(f)
		}
		if n > 1 {
			label = fmt.Sprintf("%d reports", n)
		}
	case isTaskNotice(custom):
		label = str("title")
	default:
		name, title := str("source_name"), str("title")
		switch {
		case name != "" && title != "":
			label = name + " · " + title
		default:
			label = name + title
		}
	}
	if label == "" {
		label = "Incoming"
	}
	if r := []rune(label); len(r) > 120 {
		label = string(r[:119]) + "…"
	}
	return label
}

func handleCancelSubagent(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := mgr.CancelSubagent(r.PathValue("id"), r.PathValue("jobID"))
		switch {
		case errors.Is(err, ErrNotFound):
			http.Error(w, "not found", http.StatusNotFound)
		case err != nil:
			http.Error(w, err.Error(), http.StatusBadRequest)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
}

func handleCancelBashJob(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := mgr.CancelBashJob(r.PathValue("id"), r.PathValue("jobID"))
		if errors.Is(err, ErrNotFound) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func handlePromoteSubagent(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := mgr.PromoteSubagent(r.PathValue("id"), r.PathValue("jobID"))
		switch {
		case err == nil:
			writeJSON(w, http.StatusOK, map[string]any{})
		case errors.Is(err, ErrNotFound):
			http.Error(w, "not found", http.StatusNotFound)
		case errors.Is(err, subagent.ErrNotSync):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "subagent is already async"})
		case errors.Is(err, subagent.ErrNotRunning):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "subagent already finished"})
		default:
			http.Error(w, err.Error(), http.StatusBadRequest)
		}
	}
}

func handleReconfigureSubagent(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model    string `json:"model"`
			Thinking string `json:"thinking"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
		result, err := mgr.ReconfigureSubagent(r.PathValue("id"), r.PathValue("jobID"), body.Model, body.Thinking)
		switch {
		case errors.Is(err, ErrNotFound):
			http.Error(w, "not found", http.StatusNotFound)
		case errors.Is(err, subagent.ErrNotRunning):
			http.Error(w, "subagent is not running", http.StatusConflict)
		case err != nil:
			http.Error(w, err.Error(), http.StatusBadRequest)
		default:
			writeJSON(w, http.StatusOK, result)
		}
	}
}

func handleSteerSubagent(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text string `json:"text"`
			// Redirect withdraws the child's tool calls not yet started, as
			// /send's does for the session's own run.
			Redirect bool `json:"redirect"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
		queued, err := mgr.SteerSubagent(r.PathValue("id"), r.PathValue("jobID"), body.Text, body.Redirect)
		switch {
		case errors.Is(err, ErrNotFound):
			http.Error(w, "not found", http.StatusNotFound)
		case err != nil:
			http.Error(w, err.Error(), http.StatusBadRequest)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]bool{"queued": queued})
		}
	}
}

// handleRedirectSubagentSteers is handleRedirectSteers for a subagent's child:
// its whole queue is read before the child's next tool starts.
func handleRedirectSubagentSteers(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ids, err := mgr.RedirectSubagentQueue(r.PathValue("id"), r.PathValue("jobID"))
		switch {
		case errors.Is(err, ErrNotFound):
			http.Error(w, "not found", http.StatusNotFound)
		case err != nil:
			http.Error(w, err.Error(), http.StatusBadRequest)
		default:
			if ids == nil {
				ids = []string{}
			}
			writeJSON(w, http.StatusOK, map[string]any{"redirected_steer_ids": ids})
		}
	}
}

// handleCancelSubagentSteers is the queue recall for a subagent's child: it
// answers the items withdrawn in the shape handleCancelSteers gives clients
// that opt in, so they go back to that subagent's composer.
func handleCancelSubagentSteers(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		op, err := readSteerOperation(w, r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		discarded, err := mgr.RecallSubagentQueue(r.PathValue("id"), r.PathValue("jobID"), op.RecallID)
		switch {
		case errors.Is(err, ErrNotFound):
			http.Error(w, "not found", http.StatusNotFound)
		case err != nil:
			http.Error(w, err.Error(), http.StatusBadRequest)
		default:
			steers := recallableSteers(discarded)
			ids := make([]string, len(steers))
			for i, steer := range steers {
				ids[i] = steer.ID
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"discarded_steer_ids": ids,
				"discarded_steers":    steers,
				"recall_id":           op.RecallID,
			})
		}
	}
}

func handleCapabilities(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		goalFlags := make([]map[string]string, 0, len(goal.Flags()))
		for _, f := range goal.Flags() {
			goalFlags = append(goalFlags, map[string]string{
				"name":        f.Name,
				"placeholder": f.Placeholder,
				"desc":        f.Desc,
			})
		}
		// voice_live stays in the payload, always false: the browser Live
		// call it advertised was retired for /api/voice/calls, and an
		// installed client that still reads it must hide that button rather
		// than offer a call whose route is gone.
		caps := map[string]any{
			"transcribe":    mgr.transcriber != nil,
			"voice_live":    false,
			"workspaceRoot": mgr.workspaceRoot,
			"homeDir":       userHomeDir(),
			"defaultModel":  bootstrap.FullModelSpec(mgr.defaultModel),
			"goal_flags":    goalFlags,
		}
		writeJSON(w, http.StatusOK, caps)
	}
}

// usageResponse is versioned provider-qualified usage data. The legacy fields
// remain populated for Anthropic clients while frontend callers use providers.
type usageResponse struct {
	Available      bool                            `json:"available"`
	Error          string                          `json:"error,omitempty"`
	Version        int                             `json:"version"`
	Providers      map[string]*usage.Snapshot      `json:"providers,omitempty"`
	ProviderStatus map[string]usage.ProviderStatus `json:"provider_status,omitempty"`
	*usage.Snapshot
}

func handleUsage(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if mgr.usagePoller == nil {
			writeJSON(w, http.StatusOK, usageResponse{Available: false, Version: 2})
			return
		}
		// ?refresh=<provider>[,…] reads now the on-demand providers (Gemini's
		// runs agy), which an ordinary poll only serves from their last read.
		// ?force=1 bypasses the poller cache interval (up to a short debounce).
		refresh := map[string]bool{}
		for _, name := range strings.Split(r.URL.Query().Get("refresh"), ",") {
			if name != "" {
				refresh[name] = true
			}
		}
		var forceMap map[string]bool
		if qf := r.URL.Query().Get("force"); qf == "1" || qf == "true" {
			forceMap = refresh
		}
		providers, statuses := mgr.usagePoller.GetAllRefreshingWithForce(r.Context(), refresh, forceMap)
		resp := usageResponse{Available: len(providers) > 0, Version: 2, Providers: providers, ProviderStatus: statuses, Snapshot: providers["anthropic"]}
		if resp.Snapshot == nil && statuses["anthropic"].Reason == "temporarily_unavailable" {
			resp.Error = "usage temporarily unavailable"
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

func handleTranscribe(mgr *Manager) http.HandlerFunc {
	// Bound how many audio uploads can hold the extended 3-minute read deadline
	// at once. Each upload is capped at 25 MB, but the longer deadline widens the
	// slowloris window (dribble an incomplete multipart to pin a connection), so
	// without a ceiling a handful of clients could tie up goroutines/connections.
	// A small non-blocking limit sheds excess load with 503 rather than queueing.
	const maxConcurrentTranscribes = 4
	sem := make(chan struct{}, maxConcurrentTranscribes)
	return func(w http.ResponseWriter, r *http.Request) {
		if mgr.transcriber == nil {
			http.Error(w, "transcription not available (no OpenAI API key configured)", http.StatusServiceUnavailable)
			return
		}
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		default:
			http.Error(w, "too many transcriptions in progress, try again in a moment", http.StatusServiceUnavailable)
			return
		}
		// Audio uploads are large (up to 25 MB) and reach us over Tailscale from
		// mobile networks, so the whole body can take well past the global 30s
		// body-read deadline (bodyTimeoutMiddleware) to arrive — a longer voice
		// note then fails mid-upload inside ParseMultipartForm. Extend the read
		// deadline for this route only. Slowloris stays bounded: MaxBytesReader
		// caps the body at 25 MB and the semaphore above caps concurrency, so a
		// stalled client can pin at most a few connections for this window, not
		// unboundedly and not indefinitely.
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(3 * time.Minute))
		r.Body = http.MaxBytesReader(w, r.Body, 25<<20)
		if err := r.ParseMultipartForm(25 << 20); err != nil {
			http.Error(w, "invalid multipart form: "+err.Error(), http.StatusBadRequest)
			return
		}
		file, header, err := r.FormFile("audio")
		if err != nil {
			http.Error(w, "missing audio file: "+err.Error(), http.StatusBadRequest)
			return
		}
		defer file.Close() //nolint:errcheck
		opts := core.TranscribeOptions{
			Language: core.GetSTTLanguage(mgr.moaCfg),
			Model:    core.GetSTTModel(mgr.moaCfg),
			Prompt:   core.BuildSTTPrompt(mgr.moaCfg.STTVocabulary),
		}
		text, err := mgr.transcriber.Transcribe(r.Context(), file, header.Filename, opts)
		if err != nil {
			slog.Warn("transcription failed",
				"filename", header.Filename,
				"size", header.Size,
				"content_type", header.Header.Get("Content-Type"),
				"error", err)
			http.Error(w, "transcription failed: "+err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"text": text})
	}
}

func handleListCommands() http.HandlerFunc {
	type cmdDef struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Args        string `json:"args,omitempty"`
	}

	// commandMeta provides display metadata for the API. Descriptions and
	// args live here (not in commandRegistry) because handlers don't need them.
	commandMeta := map[string]cmdDef{
		"clear":           {Description: "Clear conversation history"},
		"compact":         {Description: "Compact conversation to reduce context size"},
		"handoff":         {Description: "Start a fresh session with a generated handoff", Args: "[--model <spec>] [--thinking <level>]"},
		"prepare-compact": {Description: "Prepare handoff then compact conversation"},
		"model":           {Description: "Switch model", Args: "<model>"},
		"thinking":        {Description: "Set thinking level", Args: "<off|low|medium|high|xhigh>"},
		"permissions":     {Description: "Set permission mode", Args: "<yolo|ask|auto>"},
		"path":            {Description: "Manage path access scope", Args: "[list|add <dir>|rm <dir>|scope workspace|unrestricted]"},
		"goal":            {Description: "Autonomous maker→verifier loop toward an objective", Args: "<objective> [flags]|stop|status"},
		"tasks":           {Description: "View/manage tasks", Args: "[done <id> | reset]"},
		"undo":            {Description: "Undo last file change"},
		"verify":          {Description: "Run verification checks"},
		"rename":          {Description: "Rename this session", Args: "<new title>"},
	}

	// Build the list from commandRegistry to stay in sync.
	// Sorted for stable JSON output.
	var commands []cmdDef
	for name := range commandRegistry {
		meta, ok := commandMeta[name]
		if !ok {
			meta = cmdDef{Description: "/" + name}
		}
		meta.Name = name
		commands = append(commands, meta)
	}
	// Sort alphabetically for stable output.
	sort.Slice(commands, func(i, j int) bool { return commands[i].Name < commands[j].Name })

	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, commands)
	}
}

func handleCommand(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := mgr.Get(r.PathValue("id"))
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		limitBody(w, r, maxJSONBodySize)
		var body struct {
			Command string `json:"command"`
			ID      string `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		if body.Command == "" {
			http.Error(w, "command required", http.StatusBadRequest)
			return
		}
		result, err := mgr.ExecCommand(sess.ID, body.Command, body.ID)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			if errors.Is(err, ErrBusy) {
				http.Error(w, "session is busy", http.StatusConflict)
				return
			}
			if errors.Is(err, bus.ErrSteerQueueFull) {
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, result)
	}
}

func handleBranch(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := mgr.Get(r.PathValue("id"))
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		limitBody(w, r, maxJSONBodySize)
		var body struct {
			EntryID string `json:"entry_id"`
			// Before rewinds to just before a user message and hands the
			// message back, so the client can put it in the composer.
			Before bool `json:"before"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		if body.EntryID == "" {
			http.Error(w, "entry_id required", http.StatusBadRequest)
			return
		}

		// Read the message first: entries are immutable, and a branch that
		// succeeded but could not report what it rewound would strand the text.
		var rewound *rewoundMessage
		if body.Before {
			msg, err := bus.QueryTyped[bus.GetBranchOriginal, core.AgentMessage](sess.runtime.Bus, bus.GetBranchOriginal{EntryID: body.EntryID})
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			rewound = newRewoundMessage(msg.Message)
			rewound.SessionMentions = trustedSessionMentions(&msg)
		}
		if err := mgr.questions.branch(sess, bus.BranchTo{EntryID: body.EntryID, Before: body.Before}); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mgr.resetReadCursor(sess.ID)

		// The bounded branch snapshot is delivered by CommandExecuted over the
		// session WebSocket. Do not duplicate an unbounded history in this REST
		// response, which can exhaust a mobile browser before WS reconnects.
		if rewound != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": rewound})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

func handleListBranches(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := mgr.Get(r.PathValue("id"))
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		points, err := bus.QueryTyped[bus.GetBranchPoints, []bus.BranchPoint](sess.runtime.Bus, bus.GetBranchPoints{Ctx: r.Context()})
		if err != nil && r.Context().Err() != nil {
			return // the client left; nobody is waiting for the answer
		}
		writeJSON(w, http.StatusOK, points)
	}
}

func handleShell(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := mgr.Get(r.PathValue("id"))
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		limitBody(w, r, maxJSONBodySize)
		var body struct {
			Command string `json:"command"`
			Silent  bool   `json:"silent"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		if body.Command == "" {
			http.Error(w, "command required", http.StatusBadRequest)
			return
		}

		res := bus.RunUserShell(r.Context(), sess.runtime.Context(), body.Command, body.Silent)

		resp := map[string]any{
			"output":    res.Output,
			"exit_code": res.ExitCode,
			"timed_out": res.TimedOut,
			"delivered": string(res.Delivered),
		}
		if res.DeliveryErr != nil {
			resp["delivery_error"] = res.DeliveryErr.Error()
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

const maxJSONBodySize = 1 << 20

// maxSendBodySize bounds POST /api/sessions/{id}/send, which may carry base64
// attachments inline (see attachments.go) — much larger than other JSON
// bodies. Downstream, buildAttachmentContent enforces per-file
// (maxAttachmentFileBytes, 32 MB) and aggregate (maxRequestBytes, 64 MB)
// decoded-size limits; this body cap allows for base64 overhead (~4/3x).
const maxSendBodySize = 90 << 20

func limitBody(w http.ResponseWriter, r *http.Request, maxBytes int64) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
}

// withManifestType sets the canonical PWA manifest content type on responses
// for *.webmanifest requests (http.FileServer serves that extension as
// text/plain). Other paths pass through untouched.
func withManifestType(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".webmanifest") {
			w.Header().Set("Content-Type", "application/manifest+json")
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Debug("write JSON response", "status", status, "error", err)
	}
}

// writeJSONConditional answers a polled read route with a weak ETag derived
// from the serialized body, and a bodyless 304 when the client already holds
// that exact body. The tag is a hash of what would be sent, so anything a
// client can see changing changes the tag: there is no separate version
// counter that a new field could forget to bump. A request without
// If-None-Match gets the plain 200 it always got.
func writeJSONConditional(w http.ResponseWriter, r *http.Request, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "encode response", http.StatusInternalServerError)
		return
	}
	body = append(body, '\n') // same bytes json.Encoder produced before
	sum := sha256.Sum256(body)
	etag := `W/"` + hex.EncodeToString(sum[:12]) + `"`
	h := w.Header()
	h.Set("ETag", etag)
	// no-cache = "store it, but revalidate every time": browsers then send
	// If-None-Match themselves and hand the page the cached body on a 304.
	h.Set("Cache-Control", "no-cache")
	if etagMatches(strings.Join(r.Header.Values("If-None-Match"), ", "), etag) {
		if gz, ok := w.(*gzipResponseWriter); ok {
			gz.skipBody()
		}
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// etagMatches implements the weak comparison of If-None-Match against etag.
// The header is parsed as a list of entity tags, not split on commas, because
// a quoted opaque tag may itself contain commas or '*'. '*' matches only when
// it is the whole header. Empty list elements are tolerated; any other
// malformed list never matches, even if it contains the current tag.
func etagMatches(header, etag string) bool {
	header = strings.Trim(header, " \t")
	if header == "*" {
		return true
	}
	want := strings.TrimPrefix(etag, "W/")
	matched := false
	for {
		header = strings.TrimLeft(header, " \t,")
		if header == "" {
			return matched
		}
		tag, rest, ok := scanETag(header)
		if !ok {
			return false
		}
		if strings.TrimPrefix(tag, "W/") == want {
			matched = true
		}
		header = strings.TrimLeft(rest, " \t")
		if header != "" && header[0] != ',' {
			return false
		}
	}
}

// scanETag reads one [W/]"opaque-tag" from the start of s, as net/http does
// for its own conditional requests.
func scanETag(s string) (tag, remain string, ok bool) {
	start := 0
	if strings.HasPrefix(s, "W/") {
		start = 2
	}
	if len(s) < start+2 || s[start] != '"' {
		return "", "", false
	}
	for i := start + 1; i < len(s); i++ {
		switch c := s[i]; {
		case c == 0x21 || c >= 0x23 && c <= 0x7E || c >= 0x80:
		case c == '"':
			return s[:i+1], s[i+1:], true
		default:
			return "", "", false
		}
	}
	return "", "", false
}

// wsAcceptOptions is the upgrade configuration shared by every WebSocket this
// server accepts. permessage-deflate is negotiated because the payloads are
// repetitive JSON — the init snapshot alone compresses by about two thirds —
// and these sockets are mostly served to phones. NoContextTakeover compresses a
// little worse than context takeover but keeps no 32 KB sliding window per
// connection, which matters with many long-lived, seldom-written sessions.
//
// Safari does offer the extension, contrary to what the old library's docs
// claimed, and it is strict about how the message arrives: nhooyr.io/websocket
// flushed the deflate writer on every internal chunk, so one compressed message
// went out as a long run of alternating ~236/4-byte continuation frames, and
// iOS answered by closing the socket right after the init (WebKit #228296).
// coder/websocket buffers and sends a single frame. See
// TestCompressedMessageIsNotFragmented, which asserts that shape on the wire.
func wsAcceptOptions() *websocket.AcceptOptions {
	return &websocket.AcceptOptions{CompressionMode: websocket.CompressionNoContextTakeover}
}

// Session sockets are pinged so a silently half-open one is noticed. The ping
// travels behind whatever is still queued for the peer — on a weak mobile link
// that can be tens of seconds of init — so a single late pong is not proof of a
// dead socket: only wsMaxMissedPongs consecutive misses are (about 100 s).
// Variables so tests can shrink them.
var (
	wsPingInterval   = 30 * time.Second
	wsPongTimeout    = 10 * time.Second
	wsMaxMissedPongs = 3
)

// wsKeepalive pings conn every interval until ctx ends or the peer is judged
// dead (maxMissed consecutive pongs not back within timeout). coder/websocket
// allows Ping concurrently with Write; the pong is consumed by the handler's
// reader goroutine.
func wsKeepalive(ctx context.Context, conn *websocket.Conn, interval, timeout time.Duration, maxMissed int) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	missed := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		pingCtx, cancel := context.WithTimeout(ctx, timeout)
		err := conn.Ping(pingCtx)
		cancel()
		switch {
		case err == nil:
			missed = 0
		case ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) && missed+1 < maxMissed:
			// A pong can only come back once the peer has read everything
			// sent before the ping, so on a slow link it is late, not lost.
			missed++
		default:
			return
		}
	}
}

// A protocol ping is answered by the browser itself, so page code never learns
// whether its socket is alive: after a network switch iOS can keep a dead socket
// OPEN indefinitely. A client back from a short time in the background sends
// {"type":"probe"} and keeps the socket only if probe_ack arrives.
// Older servers ignore the probe, so that client falls back to reconnecting.
var wsProbeAck = map[string]string{"type": "probe_ack"}

func isWSProbe(data []byte) bool {
	var msg struct {
		Type string `json:"type"`
	}
	return json.Unmarshal(data, &msg) == nil && msg.Type == "probe"
}

// wsWriteTimeout bounds a single WebSocket message write. A stalled client (its
// receive buffer full) must not block the writer goroutine forever; on timeout
// the write fails and the handler tears the connection down.
const wsWriteTimeout = 30 * time.Second

func wsWriteJSON(ctx context.Context, conn *websocket.Conn, v any) error {
	ctx, cancel := context.WithTimeout(ctx, wsWriteTimeout)
	defer cancel()
	return wsjson.Write(ctx, conn, v)
}
