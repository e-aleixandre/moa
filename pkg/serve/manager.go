// Package serve provides an HTTP/WebSocket server for managing multiple
// agent sessions through a web dashboard.
package serve

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/e-aleixandre/moa/pkg/agent"
	"github.com/e-aleixandre/moa/pkg/attachment"
	"github.com/e-aleixandre/moa/pkg/attention"
	"github.com/e-aleixandre/moa/pkg/bus"
	agentcontext "github.com/e-aleixandre/moa/pkg/context"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/events" // wake-on-event
	"github.com/e-aleixandre/moa/pkg/files"
	"github.com/e-aleixandre/moa/pkg/mcp"
	"github.com/e-aleixandre/moa/pkg/owner"
	"github.com/e-aleixandre/moa/pkg/permission"
	"github.com/e-aleixandre/moa/pkg/push"
	"github.com/e-aleixandre/moa/pkg/recall"
	"github.com/e-aleixandre/moa/pkg/release"
	"github.com/e-aleixandre/moa/pkg/secretaction"
	"github.com/e-aleixandre/moa/pkg/secrets"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/subagent"
	"github.com/e-aleixandre/moa/pkg/tasks"
	"github.com/e-aleixandre/moa/pkg/tool"
	"github.com/e-aleixandre/moa/pkg/usage"
)

// SessionState describes the current state of a managed session.
type SessionState string

const (
	StateIdle       SessionState = "idle"       // waiting for user input
	StateRunning    SessionState = "running"    // agent is executing
	StatePermission SessionState = "permission" // blocked on permission approval
	StateError      SessionState = "error"      // last run errored (still usable)
	StateSaved      SessionState = "saved"      // on disk but not loaded into memory
)

// ManagedSession wraps a bus.SessionRuntime with metadata for the web dashboard.
type ManagedSession struct {
	// ttft times the first human send's path to the first streamed content.
	ttft *ttftTracker
	// askAsync: this session posts durable questions instead of blocking on
	// them. Fixed when the session is built.
	askAsync       bool
	subagentSaveMu sync.Mutex
	// voiceAdmission admits each voice call delivery once (voice_call_delivery.go).
	voiceAdmission voiceAdmission
	// Immutable after construction.
	ID      string    `json:"id"`
	CWD     string    `json:"cwd"`
	Created time.Time `json:"created"`
	// codebaseKey is the project recorded in the session, "" for none. It
	// wins over CWD (core.SessionCodebaseKey).
	codebaseKey string
	// Origin is who created the session ("user" for a human, or a caller-chosen
	// label for automation). Mirrors session.Session metadata.
	Origin string `json:"origin"`
	// Kind classifies a session that is not an ordinary conversation
	// (session.KindOwner). Empty for every user session.
	Kind string `json:"kind,omitempty"`
	// automationCreated is true only for sessions the Automation API created
	// itself (see automationCreatedMeta). Unlike Origin, which is a free-form
	// label any creator may pass, it is what authorizes the automation token to
	// interact with the session.
	automationCreated bool
	// ownerDetached mirrors session.MetaOwnerDetached for the hot paths that
	// must not read disk: every report emission and every owner listing
	// consults it. Written only by SetOwnerDetached.
	ownerDetached atomic.Bool
	// work records this session's work on the tasks it executes
	// (live_tasks.go). Set once, when the session is built.
	work *sessionWork

	// replyAnnounced: this run's answer beside a question sent a notification.
	replyAnnounced atomic.Bool
	// missedCallFrom is the owner whose call request went unanswered, set
	// while its written question is open: that question's push then reads
	// «Missed call from <owner>» in place of the ringing notification it
	// replaces (same tag). Empty otherwise. An asynchronous written question
	// returns before its push is sent, so it names its question (askID) and
	// only that push takes it; a blocking one leaves askID empty.
	missedCallFrom atomic.Pointer[missedCall]
	// ownerDetachMu linearizes detach with report admission: a report that has
	// not entered the coordinator before detach returns cannot enter afterward.
	ownerDetachMu sync.Mutex
	// serverInstance identifies the Manager process that assigned this
	// runtime's process-local attention generations. It is sent with snapshots
	// and session info so clients do not compare generations across a restart.
	serverInstance string
	// attentionNamespace identifies this runtime incarnation for read cursors.
	// It changes when a saved session is resumed because bus sequence numbers
	// begin again at zero in the new runtime.
	attentionNamespace string

	// pathPolicy is the runtime-mutable path access policy shared with the
	// session's tools; attachments-to-disk add the session's attachment dir
	// to it so the agent can read/write files it was given.
	pathPolicy *tool.PathPolicy

	// attachMu serializes per-session attachment processing so the on-disk
	// quota check is atomic against concurrent /send requests.
	attachMu        sync.Mutex
	attachmentScope *attachment.Scope

	// Mutable under mu.
	mu            sync.Mutex
	Title         string
	TitleSource   string // "manual" | "auto" | "" (legacy=auto); see session.TitleSource
	Updated       time.Time
	modelProvider string // current model provider; updated with idle model switches
	// briefAttempting/briefProgress are the cheap LLM-generated status prose
	// (what the session is attempting, how it's going) surfaced to voice/mobile
	// clients. This is prose that can age; the actionable state (idle/running/
	// permission, pending asks) is NOT here — it's derived live in info() so it
	// never lies even when the prose is stale. briefUpdated is the freshness
	// stamp the client uses. See brief.go. TODO: persist across restarts.
	briefAttempting string
	briefProgress   string
	briefUpdated    time.Time
	// briefLastAttempt rate-limits brief generation after noisy events or
	// provider failures. Protected by mu; see briefCooldown in brief.go.
	briefLastAttempt time.Time
	// lastRunAt is when the last request that warmed a prompt cache reached the
	// provider, and lastRunProvider which provider that was. The cache stays
	// warm until lastRunAt + cacheWindow(lastRunProvider); the UI uses this to
	// warn when writing would incur a fresh cache-write cost. Zero means "no
	// run yet".
	lastRunAt       time.Time
	lastRunProvider string
	// keepAlive counts this session's cache keep-alive pings and wakes
	// (keepalive.go). Guarded by mu.
	keepAlive KeepAliveInfo
	// runStartedAt is when the current run began (set on RunStarted, cleared on
	// RunEnded). The UI turns this into the elapsed-time counter on the activity
	// indicator; surfacing it from the server keeps the counter correct across
	// WebSocket reconnects instead of restarting from zero. Zero means idle.
	runStartedAt time.Time
	// runStartedGen is the RunGen that anchored runStartedAt. RunStarted and
	// RunEnded are delivered on independent bus subscriptions, so a late
	// RunEnded from a finished run can race the RunStarted of the next one; we
	// only clear the anchor when the ending run matches the one we recorded, so
	// a stale RunEnded can't wipe an already-started newer run's timer.
	runStartedGen uint64
	// cacheTTL is the prompt-cache retention window (5m default, or 1h when
	// configured). Immutable after creation; read alongside lastRunAt.
	cacheTTL time.Duration
	// Auxiliary models are resolved when this session is created, from its own
	// merged project config.
	autoTitleModel      core.Model
	autoTitleEnabled    bool
	sessionBriefModel   core.Model
	sessionBriefEnabled bool

	// Bus runtime — owns all session state.
	runtime *bus.SessionRuntime
	// editStartLines is shared by this session's WebSocket reactors.
	editStartLines editStartLines

	// subagents is the handle onto the subagent job store (bootstrap.Session.Subagents),
	// used to answer the GetSubagents query and future cancellation from the UI.
	subagents *subagent.Jobs
	bashJobs  *tool.BashJobs
	// restartRole and restartKey place the session in its project for the
	// restart ledger (restart_resume.go); set once, before it can run.
	restartRole string
	restartKey  string

	// Serve-specific persistence.
	persister *servePersister

	// Serve-specific infrastructure (MCP, toolReg — not agent).
	infra serveInfra
	// mcpCtrl mirrors infra.mcpController for the persister, which must not
	// take s.mu from the persistence reactor.
	mcpCtrl atomic.Pointer[mcp.Controller]

	// artifactStore is the session's durable catalog of files delivered with
	// send_file. Writer instance: it is the one the tool publishes through, and
	// the one Delete tombstones.
	artifactStore *session.ArtifactStore

	// Web Push: live count of WebSocket clients watching this session (gates
	// non-blocking notifications), a "deleted" guard against late pushes, and
	// the bus unsubscribe funcs registered by subscribePush.
	wsConns atomic.Int32
	// presence tracks which of those viewers actually have the session visible
	// (see presence.go); it, not wsConns, is what push asks.
	presence presenceSet
	deleted  atomic.Bool
	// lastEventNanos is when the session's bus last carried a sign of progress
	// (see silence.go); zero until the session is wired.
	lastEventNanos atomic.Int64
	// closing marks a session whose runtime is being torn down by CloseSession.
	// Set atomically with respect to run-start (under the state lock) so a /send
	// admitted just before cannot begin a run into a runtime that is going away,
	// and stays set: the session is dropped from the manager, never reused.
	closing atomic.Bool
	// lifecycle guards the window in which a request may USE the runtime.
	// Operations that can start a run (Send) hold it for read across their whole
	// body; CloseSession takes it for write before admitting the close, so it
	// waits for in-flight senders and no new one can slip between the quiescence
	// check and the teardown. Checking `closing` alone is not enough: the check
	// and the run-start are two steps, and this is what makes them one.
	lifecycle sync.RWMutex
	// fastConfigMu serializes fast-mode changes with configuration changes that
	// can replace the model. This keeps the model used to clamp fast mode, the
	// agent state, and the ConfigChanged event in one ordered operation.
	fastConfigMu sync.Mutex
	// daybreakCatalog is the manager's account catalog (nil = never loaded).
	daybreakCatalog func() core.DaybreakAvailability
	// beforeFastConfigLock and afterFastConfigLock are test hooks around the
	// fast/configuration serialization boundary.
	beforeFastConfigLock func()
	// afterFastConfigLock is a test hook called while fastConfigMu is held.
	afterFastConfigLock func()
	// sendGeneration advances only after Send has accepted work, while it still
	// holds lifecycle. CloseSession snapshots it before waiting for lifecycle's
	// write lock: if a send it had to wait for settled unusually quickly, closing
	// must still lose that race instead of treating the now-idle runtime as one
	// that was never used.
	sendGeneration atomic.Uint64
	autoTitled     atomic.Bool // guards one-shot auto-title generation (see autotitle.go)
	// briefGen serializes brief regeneration (see brief.go): briefPending marks
	// a coalesced regeneration request; briefRunning is the one-flight guard so
	// two generations for the same session never overlap.
	briefPending atomic.Bool
	briefRunning atomic.Bool
	pushUnsubs   []func()
	usageUnsub   func()
	unreadUnsub  func()
	// runProvider is the fallback provider used for a RateLimitUpdated event
	// that predates event-level Provider tagging (see subscribeUsageCache).
	runProvider string

	// ownerObserver turns this session's completed turns into the project
	// owner's reports. Nil unless the session is a child of a codebase that
	// has an owner. Held so shutdown can flush the turns that have not been
	// reported yet, and delete can discard them. Guarded by mu.
	ownerObserver *ownerReportObserver
	// outcomeWorkers tracks the goroutines subscribeRunOutcomes launches (the
	// automation callback's), behind an explicit admission gate: admission and
	// the Add happen together under outcomeMu, so once admission is closed no
	// Add can follow and Wait cannot race one. A bare WaitGroup could not give
	// that guarantee, because the Add happens on a bus subscriber goroutine.
	outcomeMu      sync.Mutex
	outcomeClosed  bool
	outcomeWorkers sync.WaitGroup

	// verifyRunning serializes the web /verify command: two concurrent POSTs
	// must not run verify.Execute at once and interleave AutoVerify events.
	verifyRunning atomic.Bool
	// mcpReconcilePending is the one-flight guard for the deferred-reconcile
	// worker: set while the worker goroutine is alive so toggles coalesce onto
	// it. mcpReconcileDirty records that desired policy changed since the last
	// reconcile; the worker loops until it observes a clean state under a
	// release/re-check handshake, so a toggle that arrives just as the worker is
	// exiting is never dropped.
	mcpReconcilePending atomic.Bool
	mcpReconcileDirty   atomic.Bool
	pendingMCPMu        sync.Mutex
	pendingMCPSync      map[string]struct{}
	// mcpLifecycleMu serializes every MCP lifecycle operation for this session —
	// reconcile (immediate and deferred), restart, and reload — so they never
	// mutate the shared tool registry or the manager/controller concurrently. It
	// must be acquired WITHOUT holding s.mu or the runtime state lock; the
	// reconcile it guards is still made run-atomic separately via DoIfQuiescent.
	mcpLifecycleMu sync.Mutex
}

// title returns the current session title under lock.
func (s *ManagedSession) title() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Title
}

// titleState reports the authoritative title, its source, and whether this
// runtime is being torn down. It is the persister's single source of truth for
// out-of-band title writes, so a writer can never persist a value it read
// before another one changed it.
func (s *ManagedSession) titleState() (string, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Title, s.TitleSource, s.closing.Load()
}

// contextWindow is the window the context indicator measures against: the
// one a backend that keeps its own context reports, else the model's.
func (s *ManagedSession) contextWindow(model core.Model) int {
	if agent := s.runtime.Context().Agent; agent != nil {
		if _, window, ok := bus.NativeContextWindow(agent); ok {
			return window
		}
	}
	return model.MaxInput
}

func (s *ManagedSession) setProviderName(provider string) {
	s.mu.Lock()
	s.modelProvider = provider
	s.mu.Unlock()
}

// serveInfra holds serve-layer infrastructure that doesn't belong in the bus.
type serveInfra struct {
	sessionCtx    context.Context
	sessionCancel context.CancelFunc
	toolReg       *core.Registry
	mcpMgr        *mcp.Manager
	mcpController *mcp.Controller
	mcpPolicy     core.MCPDisablePolicy
	// buildBasePrompt rebuilds the base system prompt from a tool-spec set. Kept
	// so a manager swap (reloadMCP) can rewire a fresh controller's refresh.
	buildBasePrompt func([]core.ToolSpec) string
	// promptSources holds the on-disk prompt inputs (AGENTS.md, skill and
	// memory indexes) so /reload can re-read them for a live session.
	promptSources *agentcontext.Sources
	UntrustedMCP  bool
}

// MCPSummary is the glanceable MCP health for the status line. Total counts all
// configured servers (including disabled ones); Disabled is the count in the
// intentionally-off state (neutral, not an alarm); Unhealthy counts only servers
// that are enabled yet failed/exited (the alert color); Pending counts servers
// mid-transition (desired differs from applied); AuthRequired counts servers
// waiting for the user to sign in, which need the user but are not down. The
// indicator shows whenever Total > 0 and turns to an alert color only when
// Unhealthy > 0.
type MCPSummary struct {
	Total        int `json:"total"`
	Ready        int `json:"ready"`
	Disabled     int `json:"disabled"`
	Unhealthy    int `json:"unhealthy"`
	Pending      int `json:"pending"`
	AuthRequired int `json:"auth_required"`
}

// SessionInfo is the public representation returned by List/Get endpoints.
type SessionInfo struct {
	KeepToolWork      bool                   `json:"keep_tool_work"`
	ProviderExecution core.ProviderExecution `json:"provider_execution"`
	ID                string                 `json:"id"`
	Title             string                 `json:"title"`
	State             SessionState           `json:"state"`
	Model             string                 `json:"model"`
	Provider          string                 `json:"provider"`
	Thinking          string                 `json:"thinking"`
	// Fast is whether this session buys premium speed, and FastSupported
	// whether the model it is on can serve it at all.
	Fast          bool   `json:"fast,omitempty"`
	FastSupported bool   `json:"fast_supported,omitempty"`
	FastNote      string `json:"fast_note,omitempty"`
	// Daybreak is whether this session asks for the Daybreak program, and
	// DaybreakSupported whether its current model would carry it.
	Daybreak          bool      `json:"daybreak,omitempty"`
	DaybreakSupported bool      `json:"daybreak_supported,omitempty"`
	CWD               string    `json:"cwd"`
	Created           time.Time `json:"created"`
	Updated           time.Time `json:"updated"`
	Origin            string    `json:"origin,omitempty"` // who created it; omitted for ordinary user sessions
	Kind              string    `json:"kind,omitempty"`   // session.KindOwner for an owner conversation; empty otherwise
	// OwnerID / OwnerName name the project owner this session reports to, when
	// its codebase has one. Additive and per-session because that is what the
	// chip in a child's header asks: "does THIS conversation belong to a
	// project with an owner, and which". A client cannot derive it — the
	// answer needs core.CodebaseKey, which resolves git worktrees through an
	// exec — and it is resolved at the same moment the session's book and its
	// reporting were, so the three cannot disagree.
	OwnerID   string `json:"owner_id,omitempty"`
	OwnerName string `json:"owner_name,omitempty"`
	// DetachedOwnerID / DetachedOwnerName name the owner the user detached
	// this session from, in place of OwnerID/OwnerName. Separate fields rather
	// than a flag next to owner_id so a client that predates detaching stops
	// counting the session under its owner instead of misreporting it.
	DetachedOwnerID   string `json:"detached_owner_id,omitempty"`
	DetachedOwnerName string `json:"detached_owner_name,omitempty"`
	// ownerDetached carries the persisted detach marker into withOwnerRef,
	// which is the only place that turns it into the fields above.
	ownerDetached bool
	// codebaseKey is the project recorded in the session (see
	// core.SessionCodebaseKey), "" for sessions that have none.
	codebaseKey string
	// PendingSince is when this session started waiting on the user (the
	// ask_user or permission it is blocked on was requested then), and
	// PendingID is what it is waiting on. Both are zero/empty when nothing is
	// pending. Additive, and deliberately not derived from Updated: that one is
	// the last time something was sent TO the session, so an old conversation
	// asking a question right now would look like it had been blocked for
	// hours.
	PendingSince time.Time `json:"pending_since,omitzero"`
	PendingID    string    `json:"pending_id,omitempty"`
	Error        string    `json:"error,omitempty"`
	// ErrorDetail structures Error when it is a credential failure.
	ErrorDetail        *core.ProviderErrorDetail `json:"error_detail,omitempty"`
	Unseen             bool                      `json:"unseen"`
	UnseenSeq          uint64                    `json:"unseen_seq,omitempty"`
	ServerInstance     string                    `json:"server_instance"`
	AttentionNamespace string                    `json:"attention_namespace,omitempty"`
	UntrustedMCP       bool                      `json:"untrusted_mcp,omitempty"`
	// PendingSecretIDs names the open password requests, and nothing else. The
	// roster is all a client has for a session it holds no socket to, and the
	// id is what tells a new request from one it already announced.
	PendingSecretIDs []string `json:"pending_secret_ids,omitempty"`
	// OpenQuestionIDs names the session's open asynchronous questions, read
	// from the question store, so a client marks a session that asked even
	// when it holds no socket to it or the session is not loaded. IDs only,
	// like PendingSecretIDs; the text is GET /api/for-you's.
	OpenQuestionIDs []string `json:"open_question_ids,omitempty"`
	// OwnerQuestion is the session's open question that its owner has, so
	// nothing is asked of the user (question_routing.go).
	OwnerQuestion *OwnerQuestion `json:"owner_question,omitempty"`
	// PendingReports is, on an owner conversation, the child reports accepted
	// and not yet confirmed in it (see OwnerInfo.PendingReports).
	PendingReports *PendingReports `json:"pending_reports,omitempty"`
	// BackgroundJobs counts the live async subagents and background bash jobs.
	// A turn that ended with jobs still running is idle, so this is the only
	// word a client without a socket to the session has that it still works.
	// Additive; in memory only, so a restart reports 0 for jobs that died.
	BackgroundJobs int `json:"background_jobs,omitempty"`
	// SilentSince is the last sign of progress of a run that has gone quiet:
	// set only while the session runs, asks nothing of the user and has no
	// background job, and nothing has happened for silenceThreshold. Stable
	// while the silence lasts, so a client polling it sees no change until
	// the run moves again. See silence.go.
	SilentSince time.Time `json:"silent_since,omitzero"`
	// MCP summarizes this session's MCP servers for the status line: a count and
	// whether any is unhealthy, so the indicator can appear only when servers
	// exist and turn red when one has failed or exited. The full per-server
	// detail is fetched on demand from GET /api/sessions/{id}/mcp. Omitted when
	// the session has no MCP servers.
	MCP            *MCPSummary `json:"mcp,omitempty"`
	ContextPercent int         `json:"context_percent"` // 0-100, -1 if unknown
	// ContextWindow is the model's usable input window in tokens — the
	// denominator ContextPercent is measured against, and the scale CompactAt
	// is expressed on, so a UI can show the limit as a percentage of the ring.
	ContextWindow int `json:"context_window,omitempty"`
	// CompactAt is the soft compaction threshold in tokens; 0 means the session
	// compacts only when it approaches ContextWindow.
	CompactAt int `json:"compact_at,omitempty"`
	// CompactAtMin is the lowest threshold the engine honors, in tokens. A UI
	// picking a threshold must not offer below it — the engine would raise the
	// value and compact somewhere other than where the control says.
	CompactAtMin   int                        `json:"compact_at_min,omitempty"`
	PermissionMode string                     `json:"permission_mode"` // "yolo", "ask", "auto"
	CostUSD        float64                    `json:"cost_usd"`        // accumulated session spend (main run + subagents)
	Activity       *attention.SessionActivity `json:"activity,omitempty"`
	// CacheExpiresAt is when the prompt cache for this session goes cold (last
	// request + the provider's window, see cacheWindow). Zero/omitted when not
	// applicable (no run yet, or a provider without a known window). The UI
	// warns once this time has passed that a new message pays a cache write.
	CacheExpiresAt time.Time `json:"cache_expires_at,omitzero"`
	// KeepAlive is the cache keep-alive activity, apart from the rest of the
	// usage; omitted while there has been none.
	KeepAlive *KeepAliveInfo `json:"keepalive,omitempty"`
	// RunStartedAt is when the in-progress run began; zero/omitted when idle.
	// The UI anchors the activity-indicator elapsed counter to it so the counter
	// stays correct across reconnects. Only meaningful while State is running or
	// permission.
	RunStartedAt time.Time `json:"run_started_at,omitzero"`
	// BriefAttempting/BriefProgress are the cheap LLM-generated status prose:
	// what the session is attempting and how it's going. Prose that can age;
	// the actionable state is State/PermissionMode above (derived live), never
	// baked into this prose. BriefUpdated is the freshness stamp. Empty until
	// the first brief is generated. See brief.go.
	BriefAttempting string    `json:"brief_attempting,omitempty"`
	BriefProgress   string    `json:"brief_progress,omitempty"`
	BriefUpdated    time.Time `json:"brief_updated,omitzero"`
}

const (
	maxTitleLength = 80 // auto-generated session title cap
)

// clientIDPattern bounds a client-supplied identifier (msg_id) to the shape the
// server itself mints: hex, or the "c-<uuid>" the SPA produces. Anything else —
// unbounded length, control characters, JSON-hostile payloads — is rejected and
// re-minted, since the ID is echoed to every connected client.
var clientIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// sanitizeClientMsgID returns a client-supplied message ID when it is safe to
// use verbatim, and "" when the caller must be given a server-minted one. It
// only judges shape: an unbounded or JSON-hostile ID is unsafe to rebroadcast
// to every viewer. Uniqueness is NOT decided here — a check made now could not
// be atomic with the append that takes the ID, so the bus claims the identity
// at the point it accepts the run (bus.SendPrompt.AcceptedMsgID) and reports
// the effective one back.
func sanitizeClientMsgID(msgID string) string {
	if !clientIDPattern.MatchString(msgID) {
		return ""
	}
	return msgID
}

// History returns a copy of the session's conversation messages.
func (s *ManagedSession) History() []core.AgentMessage {
	msgs, _ := bus.QueryTyped[bus.GetMessages, []core.AgentMessage](s.runtime.Bus, bus.GetMessages{})
	return msgs
}

// persistSubagentTranscript writes a finished subagent's transcript to the
// side store so it survives restarts and can be reopened. Best-effort: logged
// and dropped on error. Metadata (task/model/async/messages) comes from the
// live Jobs handle, which still holds the job at OnChildEnd time.
func (s *ManagedSession) persistSubagentTranscript(jobID, status, result, resultErr string, finishedAt time.Time, usage *core.Usage, costUSD float64) {
	if err := s.saveSubagentTranscript(jobID, status, result, resultErr, finishedAt, usage, costUSD); err != nil {
		slog.Warn("subagent transcript save failed", "session", s.ID, "job", jobID, "error", err)
	}
}

func (s *ManagedSession) saveSubagentWait(jobID string, msgs []core.AgentMessage) error {
	return s.saveSubagentTranscript(jobID, "running", "", "", time.Time{}, nil, 0)
}

func (s *ManagedSession) saveSubagentTranscript(jobID, status, result, resultErr string, finishedAt time.Time, usage *core.Usage, costUSD float64) error {
	s.subagentSaveMu.Lock()
	defer s.subagentSaveMu.Unlock()
	if s.persister == nil || s.subagents == nil {
		return core.ErrProviderWaitNotSaved
	}
	store := s.persister.subagentStore(s.ID)
	if store == nil {
		return core.ErrProviderWaitNotSaved
	}
	if finishedAt.IsZero() {
		finishedAt = time.Now()
	}
	t := session.SubagentTranscript{
		JobID:      jobID,
		Status:     status,
		Result:     result,
		Error:      resultErr,
		Usage:      usage,
		CostUSD:    costUSD,
		FinishedAt: finishedAt,
		Messages:   s.subagents.Messages(jobID),
		// The prompt the child runs with, or the one it was saved with when
		// the job is no longer tracked here.
		SystemPrompt: s.subagents.SystemPrompt(jobID),
	}
	for _, info := range s.subagents.Snapshot() {
		if info.JobID == jobID {
			if status == "running" && info.Status != "running" {
				return core.ErrProviderWaitNotSaved
			}
			t.Task = info.Task
			t.Title = info.Title
			t.Model = info.Model
			t.Thinking = info.Thinking
			t.Daybreak = info.Daybreak
			t.Async = info.Async
			t.StartedAt = info.StartedAt
			pct := info.ContextPercent
			t.ContextPercent = &pct
			break
		}
	}
	if previous, err := store.Load(jobID); err == nil {
		if previous.Title != "" && t.Title == "" {
			t.Title = previous.Title
		}
		if t.SystemPrompt == "" {
			t.SystemPrompt = previous.SystemPrompt
		}
	}
	return s.persister.saveSubagentTranscript(s.ID, t)
}

// contextTokens is the context size in tokens, derived from how full the
// window is: an approximation ("~Nk"), and 0 when the percentage or the window
// is unknown.
func (i SessionInfo) contextTokens() int {
	if i.ContextPercent <= 0 || i.ContextWindow <= 0 {
		return 0
	}
	return i.ContextWindow / 100 * i.ContextPercent
}

// contextNote is "model · ~Nk ctx · cache warm|cold" for rosters; parts that
// are unknown are left out.
func (i SessionInfo) contextNote(now time.Time) string {
	return core.ContextNote(i.Model, i.contextTokens(), core.CacheWarmth(i.CacheExpiresAt, now))
}

// info returns the session info via bus queries.
func (s *ManagedSession) info() SessionInfo {
	b := s.runtime.Bus
	model, _ := bus.QueryTyped[bus.GetModel, core.Model](b, bus.GetModel{})
	thinking, _ := bus.QueryTyped[bus.GetThinkingLevel, string](b, bus.GetThinkingLevel{})
	ctxPct, _ := bus.QueryTyped[bus.GetContextUsage, int](b, bus.GetContextUsage{})
	permMode, _ := bus.QueryTyped[bus.GetPermissionMode, string](b, bus.GetPermissionMode{})
	state, _ := bus.QueryTyped[bus.GetSessionState, string](b, bus.GetSessionState{})
	stateErr, _ := bus.QueryTyped[bus.GetSessionError, string](b, bus.GetSessionError{})
	stateErrDetail, _ := bus.QueryTyped[bus.GetSessionErrorDetail, *core.ProviderErrorDetail](b, bus.GetSessionErrorDetail{})
	cost, _ := bus.QueryTyped[bus.GetSessionCost, float64](b, bus.GetSessionCost{})
	compactAt, _ := bus.QueryTyped[bus.GetCompactAt, int](b, bus.GetCompactAt{})
	compactAtMin, _ := bus.QueryTyped[bus.GetCompactAtFloor, int](b, bus.GetCompactAtFloor{})

	fastOn, daybreakOn := false, false
	if agent := s.runtime.Context().Agent; agent != nil {
		fastOn = agent.Fast()
		daybreakOn = agent.Daybreak()
	}
	daybreakSupported := s.daybreakAvailability().Sendable(model)

	mcpSummary := s.mcpSummary()

	s.mu.Lock()
	lastRun := s.lastRunAt
	cacheWindow := cacheWindow(s.lastRunProvider, s.cacheTTL)
	cacheProvider := s.lastRunProvider
	var pendingSecrets []string
	if broker := s.runtime.Context().SecretBroker; broker != nil {
		for _, req := range broker.Pending() {
			pendingSecrets = append(pendingSecrets, req.ID)
		}
	}
	info := SessionInfo{
		KeepToolWork:     s.keepingToolWork(),
		PendingSecretIDs: pendingSecrets,
		ProviderExecution: func() core.ProviderExecution {
			streaming, _, _ := s.runtime.Context().SnapshotInFlightWithCut()
			return streaming.ProviderExecution
		}(),
		ID:                s.ID,
		Title:             s.Title,
		State:             SessionState(state),
		Model:             modelDisplayName(model),
		Provider:          model.Provider,
		Thinking:          thinking,
		Fast:              fastOn,
		FastSupported:     core.SupportsFast(model.ID),
		FastNote:          core.FastNote(model.ID),
		Daybreak:          daybreakOn,
		DaybreakSupported: daybreakSupported,
		CWD:               s.CWD,
		Created:           s.Created,
		Updated:           s.Updated,
		Origin:            nonUserOrigin(s.Origin),
		Kind:              s.Kind,
		ownerDetached:     s.ownerDetached.Load(),
		codebaseKey:       s.codebaseKey,
		Error:             stateErr,
		ErrorDetail:       stateErrDetail,
		UntrustedMCP:      s.infra.UntrustedMCP,
		MCP:               mcpSummary,
		ContextPercent:    ctxPct,
		ContextWindow:     s.contextWindow(model),
		CompactAt:         compactAt,
		CompactAtMin:      compactAtMin,
		PermissionMode:    permMode,
		CostUSD:           cost,
		ServerInstance:    s.serverInstance,
		BackgroundJobs:    s.runtime.BackgroundJobs(),

		BriefAttempting: s.briefAttempting,
		BriefProgress:   s.briefProgress,
		BriefUpdated:    s.briefUpdated,
	}
	if ka := s.keepAlive; ka.Pings > 0 || ka.Wakes > 0 || ka.Errors > 0 {
		info.KeepAlive = &ka
	}
	s.mu.Unlock()
	// Only surface an expiry once a request has warmed the cache, for a
	// provider with a known window, and while the session still uses that
	// provider: another provider's cache is not this model's.
	if !lastRun.IsZero() && cacheWindow > 0 && model.Provider == cacheProvider {
		info.CacheExpiresAt = lastRun.Add(cacheWindow)
	}
	// Surface the run-start time only while a run is in flight so the client can
	// show (and keep) an accurate elapsed counter across reconnects.
	if runStartedAt := s.runtime.Context().RunStartedAt(); !runStartedAt.IsZero() && (info.State == StateRunning || info.State == StatePermission) {
		info.RunStartedAt = runStartedAt
	}
	// What it is blocked on, and since when: the owner's heartbeat and its
	// sessions listing both answer "how long has this been waiting" from here.
	if pending, err := bus.QueryTyped[bus.GetPendingApproval, bus.PendingApprovalInfo](b, bus.GetPendingApproval{}); err == nil {
		switch {
		case pending.Ask != nil:
			info.PendingID, info.PendingSince = pending.Ask.ID, pending.Ask.RequestedAt
		case pending.Permission != nil:
			info.PendingID, info.PendingSince = pending.Permission.ID, pending.Permission.RequestedAt
		}
	}
	info.SilentSince = s.silentSince(info, time.Now())
	return info
}

/* ── Which owner a session belongs to ─────────────────────────────────────

   The roster is polled, and resolving a codebase key shells out to git, so the
   answer is memoized per working directory. The memo is dropped whenever an
   owner is created or deleted — the only two events that can change it — so a
   session never wears a chip pointing at an owner that no longer exists.

   A directory with no owner is cached too: "no owner" is the common answer and
   is exactly the one whose exec we most want to pay only once. */

// ownerRef is what a session says about its owner in the API.
type ownerRef struct {
	id   string
	name string
	// key and sessionID let an owner's own conversation find its pending
	// reports without reading the owners again.
	key       string
	sessionID string
}

// ownerRefKey is what an owner was resolved from: the recorded key alone when
// there is one, else the directory.
type ownerRefKey struct{ recorded, cwd string }

// ownerRefFor is the owner of a session, given by its recorded project key
// and its directory (core.SessionCodebaseKey).
func (m *Manager) ownerRefFor(recordedKey, cwd string) ownerRef {
	memo := ownerRefKey{recorded: recordedKey}
	if recordedKey == "" {
		if cwd == "" {
			return ownerRef{}
		}
		memo.cwd = cwd
	}
	// The lock is held across the resolution, not only around the map. It
	// used to be released while disk was read, and an owner created in that
	// gap was overwritten by the answer in flight: the invalidation its
	// creation fired happened first, so the codebase went on looking
	// unwatched until the next owner was created or deleted. Serializing is
	// what makes "the memo never outlives an invalidation" true, and it also
	// makes concurrent pollers of a cold directory pay for one git exec
	// instead of one each.
	m.ownerRefMu.Lock()
	defer m.ownerRefMu.Unlock()
	if ref, ok := m.ownerRefs[memo]; ok {
		return ref
	}
	ref := ownerRef{}
	if store, err := m.ownerStore(); err == nil {
		if own, found, err := store.FindBySession(recordedKey, cwd); err == nil && found {
			ref = ownerRef{id: own.ID, name: own.Name, key: own.CodebaseKey, sessionID: own.SessionID}
		}
	}
	if m.ownerRefs == nil {
		m.ownerRefs = map[ownerRefKey]ownerRef{}
	}
	m.ownerRefs[memo] = ref
	return ref
}

// invalidateOwnerRefs drops the memo after an owner is created or deleted.
func (m *Manager) invalidateOwnerRefs() {
	m.ownerRefMu.Lock()
	m.ownerRefs = nil
	m.ownerRefMu.Unlock()
}

// withOwnerRef stamps the owner of an ordinary session onto its info. An owner
// conversation is left alone: it is not its own child. A detached session
// names its owner only in the detached fields, so nothing that groups by
// owner_id counts it.
func (m *Manager) withOwnerRef(info SessionInfo) SessionInfo {
	if info.Kind == session.KindOwner {
		return info
	}
	ref := m.ownerRefFor(info.codebaseKey, info.CWD)
	if info.ownerDetached {
		info.DetachedOwnerID, info.DetachedOwnerName = ref.id, ref.name
		return info
	}
	info.OwnerID, info.OwnerName = ref.id, ref.name
	return info
}

// ownerPendingReports is the pending reports of an owner's own conversation,
// nil for any other session. The memoized owner ref resolves the codebase, and
// nothing is resolved at all while no codebase has reports pending.
func (m *Manager) ownerPendingReports(info SessionInfo) *PendingReports {
	if info.Kind != session.KindOwner || !m.reports.anyPending() {
		return nil
	}
	ref := m.ownerRefFor(info.codebaseKey, info.CWD)
	if ref.sessionID != info.ID {
		return nil
	}
	return m.reports.pendingFor(ref.key)
}

// nonUserOrigin normalizes an origin for the API: a plain user session carries
// no origin field, so clients only ever see a value worth showing.
func nonUserOrigin(origin string) string {
	if origin == "" || origin == session.OriginUser {
		return ""
	}
	return origin
}

// sessionInfo uses attention as the single owner of live activity, avoiding a
// second, potentially divergent event tracker in ManagedSession.
func (m *Manager) sessionInfo(s *ManagedSession) SessionInfo {
	info := m.withOwnerRef(s.info())
	info.Unseen, info.UnseenSeq, info.AttentionNamespace = m.attentionState(s)
	info.PendingReports = m.ownerPendingReports(info)
	if m.attention == nil {
		return info
	}
	for _, brief := range m.attention.Roster() {
		if brief.SessionID == s.ID {
			info.Activity = brief.Activity
			break
		}
	}
	return info
}

func (m *Manager) attentionState(sess *ManagedSession) (bool, uint64, string) {
	m.unseenMu.RLock()
	defer m.unseenMu.RUnlock()
	if m.attentionRuntime[sess.ID] != sess {
		return false, 0, ""
	}
	return m.unseen[sess.ID], m.unseenSeq[sess.ID], sess.attentionNamespace
}

func (m *Manager) markAttention(sess *ManagedSession, seq uint64) {
	m.unseenMu.Lock()
	defer m.unseenMu.Unlock()
	if m.attentionRuntime[sess.ID] != sess {
		return
	}
	if sess.deleted.Load() {
		return
	}
	if seq <= m.readThroughSeq[sess.ID] {
		return
	}
	if m.unseen == nil {
		m.unseen = make(map[string]bool)
	}
	if m.unseenSeq == nil {
		m.unseenSeq = make(map[string]uint64)
	}
	m.unseen[sess.ID] = true
	if seq > m.unseenSeq[sess.ID] {
		m.unseenSeq[sess.ID] = seq
	}
}

func (m *Manager) forgetUnseen(id string) {
	m.unseenMu.Lock()
	delete(m.unseen, id)
	delete(m.unseenSeq, id)
	delete(m.readThroughSeq, id)
	m.unseenMu.Unlock()
}

// MarkSessionRead advances a runtime's process-local bus read cursor.
// Runtime identity, namespace, the bus sequence cap, and the cursor mutation
// share unseenMu so a close/resume cannot redirect a request from an old
// runtime onto its replacement.
func (m *Manager) MarkSessionRead(id string, throughSeq uint64, namespace string) error {
	m.unseenMu.Lock()
	defer m.unseenMu.Unlock()
	sess := m.attentionRuntime[id]
	if sess == nil {
		return ErrNotFound
	}
	if namespace != sess.attentionNamespace {
		return ErrStaleAttentionNamespace
	}
	if m.beforeReadThroughAdvance != nil {
		m.beforeReadThroughAdvance()
	}
	if throughSeq > sess.runtime.Bus.LastSeq() {
		return ErrInvalidAttentionCursor
	}
	if throughSeq > m.readThroughSeq[id] {
		if m.readThroughSeq == nil {
			m.readThroughSeq = make(map[string]uint64)
		}
		m.readThroughSeq[id] = throughSeq
	}
	if m.unseenSeq[id] <= m.readThroughSeq[id] {
		delete(m.unseen, id)
		delete(m.unseenSeq, id)
	}
	return nil
}

// activityIndex snapshots the attention roster once and indexes live activity
// by session id, so List() doesn't round-trip to the actor per session.
func (m *Manager) activityIndex() map[string]*attention.SessionActivity {
	if m.attention == nil {
		return nil
	}
	roster := m.attention.Roster()
	idx := make(map[string]*attention.SessionActivity, len(roster))
	for _, brief := range roster {
		if brief.Activity != nil {
			idx[brief.SessionID] = brief.Activity
		}
	}
	return idx
}

// Manager owns all active sessions.
type Manager struct {
	mu                   sync.RWMutex
	sessions             map[string]*ManagedSession
	resuming             map[string]struct{}
	unseenMu             sync.RWMutex
	unseen               map[string]bool // process-local; never persisted with a session
	unseenSeq            map[string]uint64
	readThroughSeq       map[string]uint64
	attentionRuntime     map[string]*ManagedSession
	attentionIncarnation map[string]uint64
	serverInstance       string
	bookIndex            typedBookIndex
	baseCtx              context.Context
	secretReaperCancel   context.CancelFunc
	secretReaperDone     <-chan struct{}

	conversationKey []byte // process-local HMAC key for read cursors

	// readCursorMu serializes moves of the persisted read cursors (see
	// read_cursor.go), so each compare-and-write is one step.
	readCursorMu sync.Mutex

	// voiceCalls are the voice call registries of this Manager's servers;
	// Shutdown ends their calls before any session is torn down.
	voiceCallsMu sync.Mutex
	voiceCalls   []*voiceCallRegistry
	// callReqs are the owners' call requests (request_call), made on first use.
	callReqOnce sync.Once
	callReqs    *callRequestRegistry

	providerFactory   func(model core.Model) (core.Provider, error)
	planSearchers     func() []tool.PlanSearcher
	compactSummarizer func(sessionModel core.Model) (core.Provider, core.Model, string)
	// providerCredentialAvailable reports whether a provider has a usable
	// completion credential right now. nil = unknown.
	providerCredentialAvailable func(provider string) bool
	transcriber                 core.Transcriber         // nil when no speech-to-text is available
	usagePoller                 *usage.MultiPoller       // nil when plan usage tracking is unavailable
	quotaAccounts               func() []providerAccount // Anthropic accounts, for per-account quota lines; may be nil
	pushStore                   *push.Store              // nil when Web Push is unavailable
	pushDispatcher              *push.Dispatcher         // nil when Web Push is unavailable
	pushPolicy                  *push.Policy             // decides what reaches the transports; nil without any
	pushReady                   atomic.Bool              // NewServer connected the transports; before it a send reaches nobody
	pushNative                  *push.NativeSender       // nil when native push is unavailable
	pushVoIP                    *push.NativeSender       // incoming-call destinations; never in the notification policy
	// wake-on-event: the external event inbox and the file backing it. events is
	// nil when that file could not be opened, which disables the feature instead
	// of the server.
	events                 *events.Store
	eventsPath             string
	eventRateMu            sync.Mutex
	eventRateHits          map[string][]time.Time
	eventRateNotified      map[string]bool
	defaultModel           core.Model
	defaultDaybreak        bool
	daybreakCatalog        func() core.DaybreakAvailability
	workspaceRoot          string
	secretMemory           *secretaction.Memory // remembered secrets; process memory only, a restart empties it
	moaCfg                 core.MoaConfig
	configLoader           func(cwd string) core.MoaConfig
	keepAlive              *keepAliveService
	auxiliaryModelResolver func(spec string) (core.Model, bool, error)
	// mcpSourcesLoader resolves the provenance (global vs project) of MCP disable
	// vetoes for a cwd. nil when a custom ConfigLoader is in use (tests), in which
	// case bootstrap falls back to treating the merged list as global.
	mcpSourcesLoader func(cwd string) *core.MCPDisableSources
	sessionBaseDir   string // root for session stores; empty = default (~/.config/moa/sessions/)
	attachStore      *attachment.Store
	secretMu         sync.Mutex
	secretBatches    map[string][]string // process-local; values never enter session persistence

	// recall backs the recall tool; nil leaves the tool out.
	recall *recall.Service
	// remoteWatches is the remote MCP watch engine; nil when remote control
	// is off.
	remoteWatches atomic.Pointer[remoteWatches]

	// savedCache caches the result of session.ListAll to avoid
	// re-scanning disk on every poll (frontend polls every 3s).
	savedCacheMu  sync.Mutex
	savedCache    []session.Summary
	savedCacheAt  time.Time
	savedCacheTTL time.Duration // default 30s, configurable for tests
	// savedSummaries makes each sweep behind savedCache incremental: only
	// session files that changed since the previous sweep are re-read.
	savedSummaries session.SummaryCache

	// fileScanner is shared across /api/sessions/{id}/files requests.
	// Invalidated on successful edit tool completions.
	fileScanner *files.Scanner
	// schedulePath is the retired /schedule store, read once at startup by
	// the legacy import; "" when unresolvable.
	schedulePath string
	// attention normalizes cross-session blocking state for future voice and
	// digest clients. It owns no session state and is stopped on Shutdown.
	attention *attention.Service
	// tasks is the shared task database (also written by the CLI). taskHub fans
	// its changes out to /api/tasks/ws; projectKeys memoizes CodebaseKey, which
	// runs git.
	tasks       *tasks.Repo
	taskHub     changeHub[int64]
	rosterHub   changeHub[struct{}]

	deltaTrackersMu sync.Mutex
	sessionTrackers map[string]*deltaTracker[string, SessionInfo]
	taskTrackers    map[string]*deltaTracker[int64, tasks.Record]
	projectKeys sync.Map
	tasksCancel context.CancelFunc
	// tasksWatcherDone closes once the task watcher has returned (nil when it
	// never started): cancelling it only asks it to stop, and until it returns
	// it may still open the task database.
	tasksWatcherDone chan struct{}
	// testOwnerPrechecked runs in CreateOwner between its check for loaded
	// sessions and the owner's creation: a scheduling point tests hold open.
	// Set before the manager is used; nil in production.
	testOwnerPrechecked func()
	// testTaskNoticeDecided runs under a child's work gate between deciding a
	// report's linked tasks and persisting it (admitTaskNotices). Set before
	// the report it holds is made; nil in production.
	testTaskNoticeDecided func()
	// ownerObserverInstall serializes installing an owner observer on a child
	// that was loaded before its project had an owner (ensureOwnerObserver).
	ownerObserverInstall sync.Mutex
	// runsCtx is the lifetime of every session's runs: the caller's context,
	// ended with why. endRuns ends it saying moa is stopping
	// (bus.ErrStopRestart), when that context ends or at Shutdown.
	runsCtx context.Context
	endRuns context.CancelCauseFunc
	// restart records which sessions a restart cuts, so the next process can
	// wake them (restart_resume.go). Nil when resume_after_restart is off.
	restart *restartLedger
	// newsGate admits the per-request News reads of the agent runs. A run
	// can outlive Delete (the session leaves m.sessions without a join), so
	// Shutdown closes the gate and waits for the reads in flight instead of
	// relying on WaitSettled, which no longer sees that session.
	newsGate   sync.RWMutex
	newsClosed bool
	// notices delivers task notices; one dispatcher per serve process.
	notices *noticeDispatcher
	// questions owns the sessions' asynchronous ask_user questions; nil when
	// the task database is unavailable, and sessions then ask synchronously.
	questions *questionService
	// planner materializes scheduled tasks and assigns their runs; clock is
	// its time source and the task repository's.
	planner *taskScheduler
	clock   taskClock
	// promptClock: see ManagerConfig.promptClock.
	promptClock func() time.Time
	// questionCalls holds the questions whose escalation this process is
	// firing (see escalateQuestions); questionCallHooks are its test seams.
	questionCalls     sync.Map
	questionCallHooks questionCallHooks
	// escalationCalls holds, by attempt, the calls the user answered for an
	// escalation, while they last: Stop hangs them up.
	escalationCalls sync.Map
	// reports batches the run outcomes of a project's sessions and delivers
	// them to its owner. nil when owners are unavailable (no config dir).
	reports *reportCoordinator
	// userSaid tracks the relays of what the user said to an owner (see
	// owner_hears_user.go) so Shutdown can drain them before closing reports.
	userSaid userSaidRelays
	// heartbeat wakes an owner when the project changed without anyone talking
	// to it. nil when owners are unavailable.
	heartbeat *heartbeatService
	// dreaming consolidates the books of owners that turned it on, nightly.
	dreaming *dreamingService
	// ownerRefs memoizes which owner a working directory reports to, keyed by
	// cwd. Dropped whole whenever an owner is created, renamed or deleted.
	// ownerRefMu is held across the resolution, not only around the map: see
	// ownerRefFor.
	ownerRefMu sync.Mutex
	ownerRefs  map[ownerRefKey]ownerRef
	// ownerEdit serializes read-modify-write edits of an owner's identity, so
	// two concurrent renames cannot each save a whole owner and drop the
	// other's field. See UpdateOwner.
	ownerEdit sync.Mutex
	versionMu sync.RWMutex
	version   release.Result

	// configMutationMu serializes global and project configuration mutations
	// across the process: the core persistence helpers atomically replace a file,
	// but concurrent read-modify-write operations could still lose an update. It
	// also serializes MCP preference fan-out to open sessions.
	configMutationMu sync.Mutex

	// automation indexes Automation API idempotency keys; automationMu makes
	// check-create-record atomic so two retries of the same webhook cannot both
	// create a session.
	automation   *automationIndex
	automationMu sync.Mutex

	// acpMCP serves moa's session-scoped domain tools over loopback HTTP
	// to the ACP agents sessions run on.
	acpMCP acpMCPHost

	// Test hooks coordinate deterministic attention tracker and cursor races.
	beforeAttentionMark               func()
	afterAttentionMark                func()
	beforeReadThroughAdvance          func()
	attentionRuntimeDeactivateBlocked func()
	beforeCloseSessionLifecycleLock   func()
	// afterAutoTitleGeneration reports that a title goroutine finished, so a
	// test can join it instead of polling for a write that may never come.
	afterAutoTitleGeneration func(*ManagedSession)
}

func (m *Manager) initializeAttentionRuntimeLocked(sess *ManagedSession) {
	if m.attentionIncarnation == nil {
		m.attentionIncarnation = make(map[string]uint64)
	}
	m.attentionIncarnation[sess.ID]++
	sess.attentionNamespace = fmt.Sprintf("%s:%d", m.serverInstance, m.attentionIncarnation[sess.ID])
	m.unseenMu.Lock()
	if m.attentionRuntime == nil {
		m.attentionRuntime = make(map[string]*ManagedSession)
	}
	m.attentionRuntime[sess.ID] = sess
	delete(m.unseen, sess.ID)
	delete(m.unseenSeq, sess.ID)
	delete(m.readThroughSeq, sess.ID)
	m.unseenMu.Unlock()
}

func (m *Manager) deactivateAttentionRuntime(sess *ManagedSession) {
	if m.attentionRuntimeDeactivateBlocked != nil {
		if !m.unseenMu.TryLock() {
			m.attentionRuntimeDeactivateBlocked()
		} else {
			m.unseenMu.Unlock()
		}
	}
	m.unseenMu.Lock()
	if m.attentionRuntime[sess.ID] == sess {
		delete(m.attentionRuntime, sess.ID)
	}
	m.unseenMu.Unlock()
}

// ManagerConfig configures a Manager.
type ManagerConfig struct {
	ProviderFactory func(model core.Model) (core.Provider, error)
	Transcriber     core.Transcriber   // optional; enables POST /api/transcribe
	UsagePoller     *usage.MultiPoller // optional; enables GET /api/usage
	PushStore       *push.Store        // optional; enables Web Push
	PushDispatcher  *push.Dispatcher   // optional; enables Web Push
	PushNative      *push.NativeSender // optional; enables native push through the relay
	PushVoIP        *push.NativeSender // optional; VoIP destinations that ring incoming calls
	DefaultModel    core.Model
	PlanSearchers   func() []tool.PlanSearcher // optional; connected plans web_search can search through
	// DefaultDaybreak turns Daybreak on for new sessions on the default model
	// (the "daybreak" spec as the default).
	DefaultDaybreak bool
	// DaybreakCatalog snapshots the account's model catalog for Daybreak; nil
	// behaves as a catalog that was never loaded.
	DaybreakCatalog func() core.DaybreakAvailability
	WorkspaceRoot   string
	MoaCfg          core.MoaConfig
	// AuxiliaryModelResolver resolves auto-title/session-brief settings against
	// normal completion credentials. A nil resolver leaves auto unavailable;
	// explicit specs continue to work through the core resolver.
	AuxiliaryModelResolver func(spec string) (core.Model, bool, error)
	// CompactSummarizer routes compaction summaries to the globally configured
	// `compact_model`, with its own provider. A nil resolver keeps compaction on
	// the session's own model, which is the behaviour that predates the setting.
	CompactSummarizer func(sessionModel core.Model) (core.Provider, core.Model, string)
	// ProviderCredentialAvailable reports whether a provider has a usable
	// completion credential, so Settings only offers reachable models. A nil
	// probe offers none rather than guessing.
	ProviderCredentialAvailable func(provider string) bool
	// ConfigLoader loads configuration for an individual session CWD. When
	// nil, core.LoadMoaConfig preserves the normal global/project lookup.
	ConfigLoader   func(cwd string) core.MoaConfig
	SessionBaseDir string // root for session stores; empty = default
	// Tasks overrides the shared task database. Empty follows SessionBaseDir
	// (tasks.sqlite beside it) or, with no override at all, the config directory.
	Tasks *tasks.Repo
	// SchedulePath overrides the retired /schedule file, imported once into
	// the task database at startup. Empty looks for it beside the session
	// base directory.
	SchedulePath string
	// EventsPath overrides the wake-on-event inbox file. Empty stores it beside
	// the session base directory.
	EventsPath         string // wake-on-event
	ReleaseInfo        release.Info
	UpdateChecker      *release.Checker
	UpdateCheckEnabled bool
	// Recall is the per-project transcript index behind the recall tool. nil
	// leaves the tool out: tests and embedders that do not run the indexer.
	Recall *recall.Service
	// RemoteMCP, when remote control is on, is given here so every session
	// is wired to its watches from the first one built, including those
	// resumed at startup. NewServer's WithRemoteMCP still wires its routes.
	RemoteMCP *RemoteMCP

	// clock replaces the scheduler's (and the task repository's) time
	// source; schedulerHooks are its test seams. Tests only.
	clock          taskClock
	schedulerHooks taskSchedulerHooks
	// promptClock replaces the clock a session's prompt is dated with. Tests
	// only: a restart on another day must be reproducible.
	promptClock func() time.Time
}

// NewManager creates a Manager. The context controls the lifetime of all agent
// runs — cancelling it aborts every active session.
func NewManager(ctx context.Context, cfg ManagerConfig) *Manager {
	configLoader := cfg.ConfigLoader
	// mcpSourcesLoader is wired only for the standard config loader; a custom
	// ConfigLoader (tests) leaves it nil, and bootstrap then treats disabled
	// servers as global-scoped.
	var mcpSourcesLoader func(cwd string) *core.MCPDisableSources
	if configLoader == nil {
		configLoader = core.LoadMoaConfig
		mcpSourcesLoader = func(cwd string) *core.MCPDisableSources {
			src := core.LoadMoaConfigResolved(cwd).MCPDisabled
			return &src
		}
	}
	schedulePath := cfg.SchedulePath
	if schedulePath == "" {
		baseDir := cfg.SessionBaseDir
		if baseDir == "" {
			baseDir = core.ConfigSubdir("sessions")
			if baseDir == "" {
				slog.Warn("schedule storage disabled: cannot resolve config directory")
			}
		}
		if baseDir != "" {
			schedulePath = filepath.Join(filepath.Dir(baseDir), "schedules.json")
		}
	}
	// wake-on-event: the inbox file sits beside schedules.json, and a failure
	// to open it disables the feature (handlers answer 503) rather than the
	// server.
	eventsPath := cfg.EventsPath
	if eventsPath == "" {
		baseDir := cfg.SessionBaseDir
		if baseDir == "" {
			baseDir = core.ConfigSubdir("sessions")
		}
		if baseDir != "" {
			eventsPath = filepath.Join(filepath.Dir(baseDir), "events.json")
		}
	}
	var eventStore *events.Store
	if eventsPath == "" {
		slog.Warn("event inbox disabled: cannot resolve config directory")
	} else {
		var err error
		eventStore, err = events.NewStore(eventsPath)
		if err != nil {
			slog.Warn("event inbox disabled", "path", eventsPath, "error", err)
		}
	}
	attachBaseDir := ""
	var attachErr error
	if cfg.SessionBaseDir != "" {
		attachBaseDir = filepath.Join(filepath.Dir(cfg.SessionBaseDir), "attachments", "v1")
	} else {
		attachBaseDir, attachErr = attachment.DefaultBaseDir()
	}
	var attachStore *attachment.Store
	if attachErr != nil {
		slog.Warn("attachment storage disabled: cannot resolve base directory", "error", attachErr)
	} else if attachBaseDir != "" {
		attachStore, attachErr = attachment.New(attachBaseDir)
		if attachErr != nil {
			slog.Warn("attachment storage disabled", "path", attachBaseDir, "error", attachErr)
		}
	}
	conversationKey, err := newConversationKey()
	if err != nil {
		// A nil key only makes cursors unusable; reads without a cursor remain
		// safe. Do not reuse a user-provided secret or persist transcript state.
		slog.Warn("conversation cursor key unavailable", "error", err)
	}
	taskRepo := cfg.Tasks
	if taskRepo == nil {
		if cfg.SessionBaseDir != "" {
			taskRepo = tasks.New(filepath.Join(filepath.Dir(cfg.SessionBaseDir), tasks.DatabaseName))
		} else {
			taskRepo = tasks.Shared()
		}
	}
	tasksCtx, tasksCancel := context.WithCancel(ctx)
	// The runs' lifetime is the caller's, tagged with its cause: a child of
	// ctx would be cancelled by ctx itself, without one, before any tag.
	runsCtx, endRuns := context.WithCancelCause(context.WithoutCancel(ctx))
	m := &Manager{
		tasks:                       taskRepo,
		secretMemory:                secretaction.NewMemory(),
		tasksCancel:                 tasksCancel,
		sessions:                    make(map[string]*ManagedSession),
		resuming:                    make(map[string]struct{}),
		serverInstance:              newServerInstanceID(),
		baseCtx:                     ctx,
		runsCtx:                     runsCtx,
		endRuns:                     endRuns,
		providerFactory:             cfg.ProviderFactory,
		planSearchers:               cfg.PlanSearchers,
		transcriber:                 cfg.Transcriber,
		usagePoller:                 cfg.UsagePoller,
		pushStore:                   cfg.PushStore,
		pushDispatcher:              cfg.PushDispatcher,
		eventsPath:                  eventsPath, // wake-on-event
		events:                      eventStore, // wake-on-event
		defaultModel:                cfg.DefaultModel,
		defaultDaybreak:             cfg.DefaultDaybreak,
		daybreakCatalog:             cfg.DaybreakCatalog,
		workspaceRoot:               cfg.WorkspaceRoot,
		moaCfg:                      cfg.MoaCfg,
		configLoader:                configLoader,
		keepAlive:                   newKeepAliveService(cfg.ConfigLoader, cfg.SessionBaseDir),
		auxiliaryModelResolver:      cfg.AuxiliaryModelResolver,
		compactSummarizer:           cfg.CompactSummarizer,
		providerCredentialAvailable: cfg.ProviderCredentialAvailable,
		mcpSourcesLoader:            mcpSourcesLoader,
		sessionBaseDir:              cfg.SessionBaseDir,
		recall:                      cfg.Recall,
		attachStore:                 attachStore,
		secretBatches:               make(map[string][]string),
		savedCacheTTL:               30 * time.Second,
		fileScanner:                 files.NewScanner(),
		schedulePath:                schedulePath,
		attention:                   attention.New(attention.Config{Lang: core.GetSTTLanguage(cfg.MoaCfg)}),
		conversationKey:             conversationKey,
		version:                     release.Result{Current: cfg.ReleaseInfo.DisplayVersion()},
	}
	if w := cfg.RemoteMCP.watchEngine(); w != nil {
		m.remoteWatches.Store(w)
	}
	// One policy for every transport: the PWA and the native app get the same
	// notifications.
	var senders push.Senders
	if cfg.PushDispatcher != nil {
		senders = append(senders, cfg.PushDispatcher)
	}
	if cfg.PushNative != nil {
		m.pushNative = cfg.PushNative
		senders = append(senders, cfg.PushNative)
	}
	m.pushVoIP = cfg.PushVoIP
	if len(senders) > 0 {
		m.pushPolicy = push.NewPolicy(senders, push.PolicyConfig{
			Summaries: push.ParseSummaries(cfg.MoaCfg.PushSummaries),
		})
	}
	// A crash can leave session journals (<id>.wal.jsonl). Fold them before
	// anything reads a session, so the disk holds only session files: what a
	// binary without journals reads, should this one be rolled back.
	if n, err := session.FoldJournals(cfg.SessionBaseDir); err != nil {
		slog.Warn("folding session journals at start failed; they stay on disk and are merged on load", "error", err, "folded", n)
	} else if n > 0 {
		slog.Info("folded session journals left by a crash", "sessions", n)
	}
	// After the journals are folded and before any session can run: the
	// ledger records every run from here on.
	if path := restartLedgerPath(cfg.SessionBaseDir); path != "" {
		m.restart = openRestartLedger(path, core.IsResumeAfterRestartEnabled(cfg.MoaCfg))
	}
	// What the stop cuts is recorded while its calls and queues still exist,
	// then every run is cut saying why.
	context.AfterFunc(ctx, func() {
		m.captureRestart()
		endRuns(bus.ErrStopRestart)
	})
	// Read the persisted roster once for all startup consumers. The automation
	// index requires the read error to preserve its fail-closed behavior; the
	// attachment reconciler likewise only runs after a complete roster read.
	summaries, summariesErr := m.loadSavedSessions()
	m.automation = newAutomationIndexFromSummaries(cfg.SessionBaseDir, summaries, summariesErr)
	if cfg.UpdateCheckEnabled && cfg.UpdateChecker != nil {
		go func() {
			check := func() {
				result, _ := cfg.UpdateChecker.Check(ctx) // update checks are deliberately best-effort and silent
				m.versionMu.Lock()
				m.version = result
				m.versionMu.Unlock()
			}
			check()
			ticker := time.NewTicker(release.CheckInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					check()
				}
			}
		}()
	}
	m.attention.Start()
	m.clock = cfg.clock
	m.promptClock = cfg.promptClock
	if m.clock == nil {
		m.clock = systemClock{}
	} else if m.tasks != nil {
		m.tasks.SetClock(m.clock.Now)
	}
	// A night that crashed is finished or rolled back before any session,
	// task or dispatcher can resume and write the book.
	m.dreaming = newDreamingService(m)
	if m.tasks != nil {
		m.questions = newQuestionService(m)
		// Before anything can admit or continue an answer: a Stop the last
		// process could not fence is applied first.
		m.questions.replayJournal()
		m.questions.settleHalfPairs()
		m.notices = newNoticeDispatcher(m)
		m.planner = newTaskScheduler(m, m.clock, cfg.schedulerHooks)
		m.recoverScheduledTasks(tasksCtx)
	}
	// The coordinator reads its outbox at startup, so it must exist before any
	// session is resumed and starts reporting.
	m.reports = newReportCoordinator(ctx, m)
	// Before any session is resumed or a task worker starts one: a linked task
	// whose session was working when the last process died is the owner's to
	// decide (live_tasks.go), and no executor works again before it is said.
	m.reportInterruptedExecutions()
	m.startTasksWatcher(tasksCtx)
	if m.tasks != nil {
		go m.notices.run(tasksCtx)
		go m.planner.run(tasksCtx)
	}
	// The heartbeat reads the same outbox, so it starts after the coordinator
	// has recovered it.
	m.heartbeat = newHeartbeatService(m)
	m.heartbeat.Start()
	m.dreaming.Start()
	reapStaleAttachments()
	secrets.Reap()
	// The manager, rather than its caller's context, owns this process-wide
	// maintenance goroutine. An embedding caller may keep ctx alive after
	// shutting down a manager.
	reaperCtx, reaperCancel := context.WithCancel(context.Background())
	m.secretReaperCancel = reaperCancel
	m.secretReaperDone = secrets.StartReaper(reaperCtx)
	if m.attachStore != nil {
		live := make(map[string]bool)
		if summariesErr != nil {
			slog.Warn("attachment startup reconcile: list sessions", "error", summariesErr)
		} else {
			for _, summary := range summaries {
				live[summary.ID] = true
			}
			if err := m.attachStore.ReconcileExisting(live); err != nil {
				slog.Warn("attachment startup reconcile", "error", err)
			}
		}
	}
	// Calls the last process lost become minutes before the owed-voice
	// pass, which then finds nothing more to wake for them.
	m.recoverVoiceJournals()
	if summariesErr == nil {
		m.recoverOwedVoice(summaries)
	}
	// Last: waking a session needs the reports coordinator, the task
	// database and the News it publishes to.
	m.startRestartWake()
	return m
}

var serverInstanceFallback atomic.Uint64

// newServerInstanceID creates an opaque process epoch for attention occurrence
// IDs. It deliberately is not persisted: the client must discard its
// generation high-water marks after every server restart.
func newServerInstanceID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err == nil {
		return hex.EncodeToString(b)
	}
	return fmt.Sprintf("%x-%x", time.Now().UnixNano(), serverInstanceFallback.Add(1))
}

func newConversationKey() ([]byte, error) {
	key := make([]byte, 32)
	_, err := rand.Read(key)
	return key, err
}

// Version returns the build version and last best-effort update result.
func (m *Manager) Version() release.Result {
	m.versionMu.RLock()
	defer m.versionMu.RUnlock()
	return m.version
}

func (m *Manager) loadConfig(cwd string) core.MoaConfig {
	return m.configLoader(cwd)
}

// resolveAuxiliaryModel deliberately degrades invalid settings and unavailable
// credentials to disabled: a background convenience must never prevent a
// session from being usable. Explicit settings are resolved once only; callers
// do not retry another vendor after a provider failure.
func (m *Manager) resolveAuxiliaryModel(spec, sessionID, feature string) (core.Model, bool) {
	resolver := m.auxiliaryModelResolver
	if resolver == nil {
		resolver = func(spec string) (core.Model, bool, error) {
			return core.ResolveAuxiliaryModel(spec, nil)
		}
	}
	model, enabled, err := resolver(spec)
	if err != nil {
		slog.Warn("auxiliary model disabled", "session", sessionID, "feature", feature, "error", err)
		return core.Model{}, false
	}
	return model, enabled
}

// Send delivers a user message (with optional attachments) to a session.
// If idle: starts a new agent run via bus.
// If running/permission: steers the running agent (attachments not allowed there).
// steerID, when non-empty, is the client-minted stable ID for the queued
// message: the client shows its optimistic chip under that same ID, so there is
// no window where a chip lacks an authoritative identity (closes the
// double-send and cancel-vs-in-flight races). When empty (e.g. CLI), the
// handler mints one.
// msgID plays the same role for a direct send: the client mints it for its
// optimistic echo, and the user message enters the conversation under it, so
// the UserMessageAppended broadcast dedups against that echo instead of
// doubling the message on the sending client. A malformed or already-used msgID
// is replaced by a server-minted one rather than rejected (see validClientID):
// the prompt must reach the agent either way.
//
// Returns the action taken ("send" or "steer") and the effective ID the message
// was accepted under — the chip ID for a steer, the message ID for a direct
// send — so the caller can reconcile its optimistic view by identity even when
// the server re-minted it.
func (m *Manager) Send(sessionID, text string, atts []Attachment, steerID, msgID string) (action, id string, descriptors []attachment.Descriptor, err error) {
	return m.send(sessionID, text, atts, steerID, msgID, nil)
}

// send delivers a user message with optional transcript provenance. The public
// Send entrypoint deliberately remains the ordinary-user path.
func (m *Manager) send(sessionID, text string, atts []Attachment, steerID, msgID string, custom map[string]any) (action, id string, descriptors []attachment.Descriptor, err error) {
	return m.sendValidated(sessionID, text, atts, steerID, msgID, custom, false, nil)
}

// sendValidated binds an optional authorization check to the exact runtime
// that receives the message. Callers which may load a saved session before
// sending cannot safely authorize only its earlier roster entry: the same ID
// may resolve to a different persisted record when it is resumed. redirect is
// SendHuman's: a busy session then withdraws its unstarted tool calls.
func (m *Manager) sendValidated(sessionID, text string, atts []Attachment, steerID, msgID string, custom map[string]any, redirect bool, validate func(*ManagedSession) error) (action, id string, descriptors []attachment.Descriptor, err error) {
	return m.sendCore(sessionID, text, atts, steerID, msgID, custom, nil, redirect, nil, validate)
}

// SendHuman is Send for the human /send endpoint: mentions are the sessions the
// human explicitly selected, recorded as a receipt on the message only once it
// enters the transcript (a queued steer carries it until delivery). It is the
// only producer of that receipt.
//
// redirect only matters while the session is busy: the queued message then
// withdraws the run's tool calls not yet started instead of waiting for them.
func (m *Manager) SendHuman(sessionID, text string, atts []Attachment, steerID, msgID string, mentions []string, redirect bool) (action, id string, descriptors []attachment.Descriptor, err error) {
	return m.SendHumanVia(sessionID, text, atts, steerID, msgID, mentions, redirect, nil)
}

// remoteMCPCustom is the authorship stamp of a message a remote MCP client
// sent: built only from the authenticated connection's identity.
func remoteMCPCustom(client string) map[string]any {
	name := cleanRemoteName(client)
	if name == "" {
		name = "Remote MCP"
	}
	return map[string]any{"source": core.SourceRemoteMCP, "client_name": name}
}

// SendHumanVia is SendHuman for a message carrying an authorship stamp
// (nil for the user's own typing).
func (m *Manager) SendHumanVia(sessionID, text string, atts []Attachment, steerID, msgID string, mentions []string, redirect bool, custom map[string]any) (action, id string, descriptors []attachment.Descriptor, err error) {
	return m.sendHumanMessage(sessionID, text, atts, steerID, msgID, mentions, redirect, custom, false)
}

func (m *Manager) sendHumanMessage(sessionID, text string, atts []Attachment, steerID, msgID string, mentions []string, redirect bool, custom map[string]any, offerVisible bool) (action, id string, descriptors []attachment.Descriptor, err error) {
	// nil: not a human send. False: human, but no visible offer; this still
	// spends Keep. Only the composer can opt a send into a cold return.
	var coldOffer *bool
	if custom == nil {
		coldOffer = &offerVisible
	}
	action, id, descriptors, err = m.sendCore(sessionID, text, atts, steerID, msgID, custom, mentions, redirect, coldOffer, nil)
	if err == nil {
		said := userSaid{kind: owner.UserSaidMessage, text: userSaidMessageText(text, len(atts))}
		if action == "send" {
			said.ref = id
		}
		m.tellOwnerUserSaid(sessionID, said)
		m.resetOwnerBursts(sessionID)
		m.readThroughTail(sessionID)
	}
	return action, id, descriptors, err
}

func (m *Manager) sendCore(sessionID, text string, atts []Attachment, steerID, msgID string, custom map[string]any, mentions []string, redirect bool, coldOffer *bool, validate func(*ManagedSession) error) (action, id string, descriptors []attachment.Descriptor, err error) {
	sess, ok := m.Get(sessionID)
	if !ok {
		return "", "", nil, ErrNotFound
	}
	// Hold the lifecycle read lock for the whole send: a close cannot be
	// admitted while this runs, so the quiescence check it makes and the run
	// this may start cannot interleave. `closing` is then a stable read.
	sess.lifecycle.RLock()
	defer func() {
		// Record acceptance before releasing lifecycle. A very fast provider can
		// settle a run before Execute returns; CloseSession still needs to see
		// that this sender won the lifecycle race rather than unload its runtime.
		if err == nil && action != "" {
			sess.sendGeneration.Add(1)
			// An accepted steer doesn't start a new turn and never clears work,
			// but still spends a choice made for this human message.
			if coldOffer != nil && action == "steer" && sess.persister != nil {
				sess.persister.keepToolWork.Store(false)
			}
		}
		sess.lifecycle.RUnlock()
	}()
	// A close won the race: the runtime is gone (or going). The session is no
	// longer in the manager, so this reads as "not found" — which is what a
	// client that raced a close sees.
	if sess.closing.Load() {
		return "", "", nil, ErrNotFound
	}
	if validate != nil {
		if err := validate(sess); err != nil {
			return "", "", nil, err
		}
	}

retryAfterTerminalRun:
	state := sess.runtime.State.Current()
	busy := state == bus.StateRunning || state == bus.StatePermission || sess.runtime.Context().Agent.IsRunning()
	// Direct send requires BOTH an idle session AND an empty queue rail: a queued
	// barrier/steer ahead of us means a new run would jump the queue and break
	// strict send order. When either holds, enqueue as a steer instead (the pump
	// delivers it in turn). Query the queue only when idle — while busy we steer
	// regardless.
	queued := false
	if !busy {
		ql, _ := bus.QueryTyped[bus.GetQueueLen, int](sess.runtime.Bus, bus.GetQueueLen{})
		queued = ql > 0
	}
	if busy || queued {
		// Steer under the client-minted ID (the handler mints one if the client
		// didn't). Every client reconciles the queued chip by ID, and the
		// reconnect snapshot lists it under the same ID. A full queue is surfaced
		// as an error so the client doesn't confirm a message that would never be
		// delivered. Attachments are allowed here now: they are built into the
		// steer's content just like an idle send.
		if steerID == "" {
			steerID = core.NewSteerID()
		}
		if len(atts) == 0 {
			if err := sess.runtime.Bus.Execute(bus.SteerAgent{ID: steerID, Text: text, Custom: steerCustom(custom, mentions), Redirect: redirect}); err != nil {
				if errors.Is(err, agent.ErrSteerAdmissionClosed) && sess.runtime.WaitSettled(m.baseCtx) {
					goto retryAfterTerminalRun
				}
				return "", "", nil, err
			}
			return "steer", steerID, nil, nil
		}
		// Serialize attachment processing per session so the on-disk quota check
		// is atomic against concurrent /send requests (see the idle path below).
		sess.attachMu.Lock()
		priorNativeDoc := priorNativeDocBytes(sess)
		content, writtenFiles, descriptors, err := buildAttachmentContentContext(sess.infra.sessionCtx, atts, sessionID, sess.pathPolicy, priorNativeDoc, m.attachStore)
		if err != nil {
			sess.attachMu.Unlock()
			return "", "", nil, err
		}
		if text != "" {
			content = append(content, core.TextContent(text))
		}
		if err := sess.runtime.Bus.Execute(bus.SteerAgent{ID: steerID, Text: text, Content: content, Custom: steerCustom(custom, mentions), Redirect: redirect}); err != nil {
			// The steer was rejected (e.g. full queue) — roll back any files
			// written for it so they don't orphan and count against the quota.
			for _, p := range writtenFiles {
				_ = os.Remove(p)
			}
			m.releaseAttachmentRefs(sessionID, descriptors)
			sess.attachMu.Unlock()
			if errors.Is(err, agent.ErrSteerAdmissionClosed) && sess.runtime.WaitSettled(m.baseCtx) {
				goto retryAfterTerminalRun
			}
			return "", "", nil, err
		}
		sess.attachMu.Unlock()
		return "steer", steerID, descriptors, nil
	}

	// Set title on first message: from the text, or from the first
	// attachment's name if the text is empty.
	sess.mu.Lock()
	if sess.Title == "" {
		title := text
		if title == "" && len(atts) > 0 {
			title = atts[0].Name
		}
		if len(title) > maxTitleLength {
			title = title[:maxTitleLength] + "…"
		}
		sess.Title = title
	}
	sess.Updated = time.Now()
	sess.mu.Unlock()
	// Resolve the message identity ONCE for both direct-send paths: the client's
	// ID when it is well-formed, discarded otherwise. Whether it is actually
	// free is decided by the bus handler, atomically with accepting the run, and
	// reported back through AcceptedMsgID.
	msgID = sanitizeClientMsgID(msgID)
	accepted := msgID
	// The queue rail can fill between the check above and the bus accepting the
	// prompt; the handler then converts it into a steer and reports the chip ID
	// through AcceptedSteerID. Hand it the client's chip identity so its
	// optimistic chip (if any) and the Steered event agree, and report the
	// action the prompt was ACTUALLY accepted under — reporting a chip ID as a
	// msg_id makes the client reconcile the wrong rail.
	var onAdmission func()
	if coldOffer != nil {
		onAdmission = func() { sess.onHumanAdmission(*coldOffer) }
	}
	acceptedSteer := ""
	if custom == nil || custom["source"] == core.SourceRemoteMCP {
		model, _ := bus.QueryTyped[bus.GetModel, core.Model](sess.runtime.Bus, bus.GetModel{})
		sess.ttft.arm(model.ID)
		// Only a send accepted as a new run keeps its measurement.
		defer func() {
			if err != nil || action != "send" {
				sess.ttft.disarm()
			}
		}()
	}
	if len(atts) == 0 {
		if err := sess.runtime.Bus.Execute(bus.SendPrompt{
			Text: text, MsgID: msgID, AcceptedMsgID: &accepted,
			SteerID: steerID, AcceptedSteerID: &acceptedSteer, Custom: custom, HumanMentions: mentions,
			Redirect: redirect, OnHumanAdmission: onAdmission,
		}); err != nil {
			if errors.Is(err, agent.ErrSteerAdmissionClosed) && sess.runtime.WaitSettled(m.baseCtx) {
				goto retryAfterTerminalRun
			}
			return "", "", nil, err
		}
		if acceptedSteer != "" {
			return "steer", acceptedSteer, nil, nil
		}
		return "send", accepted, nil, nil
	}

	// Serialize attachment processing per session so the per-session on-disk
	// quota check and insertion into conversation are atomic against concurrent
	// /send requests to the same idle session. Native PDFs only count once the
	// prompt is accepted, so releasing this before Execute would let multiple
	// requests each observe the same previous total.
	sess.attachMu.Lock()
	priorNativeDoc := priorNativeDocBytes(sess)
	content, writtenFiles, descriptors, err := buildAttachmentContentContext(sess.infra.sessionCtx, atts, sessionID, sess.pathPolicy, priorNativeDoc, m.attachStore)
	if err != nil {
		sess.attachMu.Unlock()
		return "", "", nil, err
	}
	if text != "" {
		content = append(content, core.TextContent(text))
	}
	if err := sess.runtime.Bus.Execute(bus.SendPromptWithContent{
		Content: content, MsgID: msgID, AcceptedMsgID: &accepted,
		SteerID: steerID, AcceptedSteerID: &acceptedSteer, Custom: custom, HumanMentions: mentions,
		Redirect: redirect, OnHumanAdmission: onAdmission,
	}); err != nil {
		// The message never entered the conversation — roll back any files
		// written for it so they don't orphan and count against the quota.
		for _, p := range writtenFiles {
			_ = os.Remove(p)
		}
		m.releaseAttachmentRefs(sessionID, descriptors)
		sess.attachMu.Unlock()
		if errors.Is(err, agent.ErrSteerAdmissionClosed) && sess.runtime.WaitSettled(m.baseCtx) {
			goto retryAfterTerminalRun
		}
		return "", "", nil, err
	}
	sess.attachMu.Unlock()
	if acceptedSteer != "" {
		return "steer", acceptedSteer, descriptors, nil
	}
	return "send", accepted, descriptors, nil
}

// steerCustom is the Custom of a queued steer: the caller's provenance, or the
// human receipt when this is a human send (the two never coexist).
func steerCustom(custom map[string]any, mentions []string) map[string]any {
	if custom == nil {
		return core.HumanSessionMentionsCustom(mentions)
	}
	return custom
}

func (m *Manager) releaseAttachmentRefs(sessionID string, descriptors []attachment.Descriptor) {
	if m.attachStore == nil {
		return
	}
	for _, d := range descriptors {
		if err := m.attachStore.RemoveRef(sessionID, d.ID); err != nil {
			slog.Warn("rollback attachment reference", "session", sessionID, "attachment", d.ID, "error", err)
		}
	}
}

func (m *Manager) releaseAttachmentIDs(sessionID string, attachmentIDs []string) {
	if m.attachStore == nil {
		return
	}
	for _, attachmentID := range attachmentIDs {
		if err := m.attachStore.RemoveRef(sessionID, attachmentID); err != nil {
			slog.Warn("release attachment reference", "session", sessionID, "attachment", attachmentID, "error", err)
		}
	}
}

// ListOptions selects which sessions a listing includes.
type ListOptions struct {
	// IncludeOwners adds the owner conversations, which every other caller
	// wants out of the way: an owner is not work waiting for the user, and
	// showing it among the sessions would also make it a routing candidate.
	IncludeOwners bool
}

// List returns info for all ordinary sessions, sorted by updated time
// descending. Owner conversations are excluded; see ListWith.
func (m *Manager) List() []SessionInfo {
	return m.ListWith(ListOptions{})
}

// ListWith is List with explicit options.
func (m *Manager) ListWith(opts ListOptions) []SessionInfo {
	m.mu.RLock()
	active := make(map[string]*ManagedSession, len(m.sessions))
	for id, s := range m.sessions {
		active[id] = s
	}
	m.mu.RUnlock()

	list := make([]SessionInfo, 0)
	activity := m.activityIndex()
	for _, s := range active {
		if info, ok := m.activeInfo(s, activity, opts.IncludeOwners); ok {
			list = append(list, info)
		}
	}

	// Merge saved sessions from all project directories (cached).
	saved := m.cachedSavedSessions()
	unseenIDs := m.unseenSnapshot()
	for _, sum := range saved {
		if _, isActive := active[sum.ID]; isActive {
			continue
		}
		if info, ok := m.savedInfoFromSummary(sum, unseenIDs[sum.ID], opts.IncludeOwners); ok {
			list = append(list, info)
		}
	}

	m.finalizeRosterList(list, opts)
	return list
}

const liteRecentSavedLimit = 12

func sessionProjectKey(cwd string) string {
	if cwd == "" {
		return ""
	}
	if trimmed := strings.TrimRight(cwd, "/"); trimmed != "" {
		return trimmed
	}
	return "/"
}

func isOrdinarySessionInfo(info SessionInfo) bool {
	return info.Kind != session.KindOwner && (info.Origin != "owner" || info.OwnerID == "")
}

func (m *Manager) activeInfo(s *ManagedSession, activity map[string]*attention.SessionActivity, includeOwners bool) (SessionInfo, bool) {
	if s == nil || (s.Kind == session.KindOwner && !includeOwners) {
		return SessionInfo{}, false
	}
	info := s.info()
	info.Unseen, info.UnseenSeq, info.AttentionNamespace = m.attentionState(s)
	info.Activity = activity[s.ID]
	return m.withOwnerRef(info), true
}

func (m *Manager) unseenSnapshot() map[string]bool {
	m.unseenMu.RLock()
	defer m.unseenMu.RUnlock()
	if len(m.unseen) == 0 {
		return nil
	}
	out := make(map[string]bool, len(m.unseen))
	for id, u := range m.unseen {
		if u {
			out[id] = true
		}
	}
	return out
}

func (m *Manager) savedInfoFromSummary(sum session.Summary, unseen bool, includeOwners bool) (SessionInfo, bool) {
	model, _ := sum.Metadata["model"].(string)
	cwd, _ := sum.Metadata["cwd"].(string)
	origin, _ := sum.Metadata[session.MetaOrigin].(string)
	kind, _ := sum.Metadata[session.MetaKind].(string)
	if kind == session.KindOwner && !includeOwners {
		return SessionInfo{}, false
	}
	return m.withOwnerRef(SessionInfo{
		ID:             sum.ID,
		Title:          sum.Title,
		State:          StateSaved,
		Model:          model,
		CWD:            cwd,
		Origin:         nonUserOrigin(origin),
		Kind:           kind,
		ownerDetached:  session.OwnerDetachedIn(sum.Metadata),
		codebaseKey:    session.CodebaseKeyIn(sum.Metadata),
		Created:        sum.Created,
		Updated:        sum.Updated,
		Unseen:         unseen,
		ServerInstance: m.serverInstance,
	}), true
}

func (m *Manager) finalizeRosterList(list []SessionInfo, opts ListOptions) {
	if open := m.openQuestionsBySession(); open.user != nil {
		for i := range list {
			list[i].OpenQuestionIDs, list[i].OwnerQuestion = open.user[list[i].ID], open.owner[list[i].ID]
		}
	}
	if opts.IncludeOwners {
		for i := range list {
			list[i].PendingReports = m.ownerPendingReports(list[i])
		}
	}
	// The ID tie-break keeps the order (and so the roster's ETag) stable when
	// two sessions share an Updated stamp; map iteration order is random.
	sort.Slice(list, func(i, j int) bool {
		if !list[i].Updated.Equal(list[j].Updated) {
			return list[i].Updated.After(list[j].Updated)
		}
		return list[i].ID < list[j].ID
	})
}

// ListByIDs resolves a specific set of session IDs (active or saved) without
// building or transferring the full saved archive.
func (m *Manager) ListByIDs(ids []string, opts ListOptions) []SessionInfo {
	wanted := make(map[string]struct{}, len(ids))
	for _, raw := range ids {
		if id := strings.TrimSpace(raw); id != "" {
			wanted[id] = struct{}{}
		}
	}
	if len(wanted) == 0 {
		return []SessionInfo{}
	}

	out := make([]SessionInfo, 0, len(wanted))
	activity := m.activityIndex()
	remaining := make(map[string]struct{}, len(wanted))
	for id := range wanted {
		if s, ok := m.Get(id); ok {
			if info, keep := m.activeInfo(s, activity, opts.IncludeOwners); keep {
				out = append(out, info)
			}
		} else {
			remaining[id] = struct{}{}
		}
	}

	if len(remaining) > 0 {
		unseenIDs := m.unseenSnapshot()
		m.savedCacheMu.Lock()
		warm := m.savedCache != nil && time.Since(m.savedCacheAt) < m.savedCacheTTL
		m.savedCacheMu.Unlock()

		if warm || len(remaining) > 16 {
			for _, sum := range m.cachedSavedSessions() {
				if _, want := remaining[sum.ID]; want {
					if info, ok := m.savedInfoFromSummary(sum, unseenIDs[sum.ID], opts.IncludeOwners); ok {
						out = append(out, info)
					}
				}
			}
		} else if m.sessionBaseDir != "" {
			for id := range remaining {
				if sum, _, err := session.FindSessionSummaryReadOnly(m.sessionBaseDir, id); err == nil {
					if info, ok := m.savedInfoFromSummary(sum, unseenIDs[id], opts.IncludeOwners); ok {
						out = append(out, info)
					}
				}
			}
		}
	}

	m.finalizeRosterList(out, opts)
	return out
}

func (m *Manager) forYouReferencedSessionIDs(ctx context.Context) map[string]bool {
	if m.tasks == nil {
		return nil
	}
	qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out := make(map[string]bool)
	if reqs, err := m.tasks.OpenTaskRequests(qctx); err == nil {
		for _, r := range reqs {
			if r.RequesterSessionID != "" {
				out[r.RequesterSessionID] = true
			}
		}
	}
	if news, err := m.tasks.ListNews(qctx); err == nil {
		for _, n := range news {
			if n.ReadAt == 0 && n.SessionID != "" {
				out[n.SessionID] = true
			}
		}
	}
	return out
}

// ListLiteWith builds the cold-start / polling roster without the bulk of
// parked saved sessions, returning the active + needed sessions along with the
// exact saved counts for the sidebar, project groups and owner overviews.
func (m *Manager) ListLiteWith(ctx context.Context, opts ListOptions, keepID func(string) bool) ([]SessionInfo, savedSessionCounts) {
	all := m.ListWith(opts)
	forYouIDs := m.forYouReferencedSessionIDs(ctx)
	counts := savedSessionCounts{
		ByProject: make(map[string]int),
	}
	var byOwner map[string]savedOwnerCount
	included := make([]SessionInfo, 0, 256)
	recentSaved := 0

	for _, info := range all {
		if info.State != StateSaved {
			included = append(included, info)
			continue
		}
		if info.Kind != session.KindOwner && info.OwnerID != "" {
			if byOwner == nil {
				byOwner = make(map[string]savedOwnerCount)
			}
			cur := byOwner[info.OwnerID]
			cur.Count++
			if info.Updated.After(cur.LatestUpdated) {
				cur.LatestUpdated = info.Updated
			}
			byOwner[info.OwnerID] = cur
		}
		waitsOnUser := len(info.OpenQuestionIDs) > 0
		if isOrdinarySessionInfo(info) {
			counts.AllOrdinary++
			if !waitsOnUser {
				counts.Total++
				counts.ByProject[sessionProjectKey(info.CWD)]++
			}
		}
		needsInclude := info.Kind == session.KindOwner ||
			waitsOnUser ||
			info.Unseen ||
			info.OwnerQuestion != nil ||
			forYouIDs[info.ID] ||
			(keepID != nil && keepID(info.ID))
		if !needsInclude && isOrdinarySessionInfo(info) && recentSaved < liteRecentSavedLimit {
			recentSaved++
			needsInclude = true
		} else if needsInclude && isOrdinarySessionInfo(info) && !waitsOnUser {
			recentSaved++
		}
		if needsInclude {
			included = append(included, info)
		}
	}
	counts.ByOwner = byOwner
	return included, counts
}

// cachedSavedSessions returns saved sessions from disk, using a TTL cache.
func (m *Manager) cachedSavedSessions() []session.Summary {
	saved, _ := m.loadSavedSessions()
	return saved
}

// loadSavedSessions returns saved sessions from disk, using the same TTL cache
// as List. It retains List's best-effort error handling while allowing startup
// consumers that need it to distinguish a complete roster from a partial one.
func (m *Manager) loadSavedSessions() ([]session.Summary, error) {
	m.savedCacheMu.Lock()
	defer m.savedCacheMu.Unlock()
	if m.savedCache != nil && time.Since(m.savedCacheAt) < m.savedCacheTTL {
		return m.savedCache, nil
	}
	saved, err := listSavedSessions(&m.savedSummaries, m.sessionBaseDir)
	m.savedCache = saved
	m.savedCacheAt = time.Now()
	return saved, err
}

// invalidateSavedCache forces the next List() call to re-scan disk.
func (m *Manager) invalidateSavedCache() {
	m.savedCacheMu.Lock()
	m.savedCache = nil
	m.savedCacheMu.Unlock()
}

// anyViewerVisible reports whether any client has any conversation visible
// right now (see presence.go).
func (m *Manager) anyViewerVisible() bool {
	return m.anyPresence((*presenceSet).watched)
}

// anyPresence reports whether the viewers of any session meet a condition.
func (m *Manager) anyPresence(meets func(*presenceSet) bool) bool {
	m.mu.RLock()
	sessions := make([]*ManagedSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		if s != nil {
			sessions = append(sessions, s)
		}
	}
	m.mu.RUnlock()
	for _, s := range sessions {
		if meets(&s.presence) {
			return true
		}
	}
	return false
}

// Get returns a managed session by ID.
func (m *Manager) Get(id string) (*ManagedSession, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.sessions[id]
	if s == nil {
		return nil, false // nil placeholder during resume
	}
	return s, ok
}

// InvalidateFileCache invalidates the file scanner cache for a given CWD.
// Called after successful file edits to keep file suggestions fresh.
func (m *Manager) InvalidateFileCache(cwd string) {
	if m.fileScanner != nil && cwd != "" {
		m.fileScanner.Invalidate(cwd)
	}
}

// FileScanner returns the shared file scanner instance.
func (m *Manager) FileScanner() *files.Scanner {
	return m.fileScanner
}

// CommandResult is the response from executing a slash command.
type CommandResult struct {
	OK           bool   `json:"ok"`
	Message      string `json:"message"`
	NewSessionID string `json:"newSessionId,omitempty"`
	// Queued marks a command whose OUTCOME IS NOT IN THIS RESPONSE. Two shapes:
	// enqueued as a barrier in the unified queue rail (issued while the session
	// was busy), where ID is the queued chip's authoritative ID so the client
	// reconciles its optimistic command chip by it; or accepted and started now
	// (/compact, /prepare-compact) with no ID, since no command_dequeued will
	// follow. Either way the result arrives as WS events, never here.
	Queued bool   `json:"queued,omitempty"`
	ID     string `json:"id,omitempty"`
}

// missedCall is what the written question of an unanswered call request
// carries into its push (see ManagedSession.missedCallFrom).
type missedCall struct {
	askID string
	from  string
}

// FullAccess reports whether session id approves every tool call itself
// (permission mode yolo).
func (m *Manager) FullAccess(id string) bool {
	sess, ok := m.Get(id)
	if !ok || sess.runtime == nil {
		return false
	}
	g := sess.runtime.Context().GetGate()
	return g != nil && g.Mode() == permission.ModeYolo
}
