// Package bootstrap wires up a complete agent session: tool registry, MCP,
// permissions, subagents, skills, verify, and system prompt.
//
// Both the CLI (cmd/moa) and the HTTP server (pkg/serve) call BuildSession
// to avoid duplicating the 14-step setup sequence.
package bootstrap

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/e-aleixandre/moa/pkg/agent"
	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/attachment"
	"github.com/e-aleixandre/moa/pkg/book"
	agentcontext "github.com/e-aleixandre/moa/pkg/context"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/dreaming"
	"github.com/e-aleixandre/moa/pkg/extension"
	"github.com/e-aleixandre/moa/pkg/friction"
	"github.com/e-aleixandre/moa/pkg/goal"
	"github.com/e-aleixandre/moa/pkg/history"
	"github.com/e-aleixandre/moa/pkg/mcp"
	"github.com/e-aleixandre/moa/pkg/memory"
	"github.com/e-aleixandre/moa/pkg/moadocs"
	"github.com/e-aleixandre/moa/pkg/owner"
	"github.com/e-aleixandre/moa/pkg/permission"
	"github.com/e-aleixandre/moa/pkg/secretaction"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/sessioncheckpoint"
	"github.com/e-aleixandre/moa/pkg/skill"
	"github.com/e-aleixandre/moa/pkg/subagent"
	"github.com/e-aleixandre/moa/pkg/tasks"
	"github.com/e-aleixandre/moa/pkg/tool"
	"github.com/e-aleixandre/moa/pkg/verify"
)

// SessionConfig configures a session build. Most fields have sensible defaults.
type SessionConfig struct {
	// Required.
	CWD             string                                  // Working directory. Must exist and be a directory.
	Model           core.Model                              // Resolved LLM model.
	Provider        core.Provider                           // LLM provider for the primary model.
	ProviderFactory func(core.Model) (core.Provider, error) // Creates providers for subagents, plan review, etc.
	// ProviderCredentialAvailable optionally reports whether a provider has
	// usable credentials ready (e.g. for cross-provider subagent defaults).
	ProviderCredentialAvailable func(provider string) bool

	// PlanSearchers lists the connected plan sign-ins web_search may search
	// through, each bound to its sign-in only (see tool.PlanSearcher). nil =
	// no plan search. Called again on every search.
	PlanSearchers func() []tool.PlanSearcher

	// CompactSummarizer optionally routes compaction summaries to a different
	// model (the global `compact_model`). nil = summarize with the session's
	// own model, which is how compaction behaved before this existed.
	// Subagents inherit it: their compactions are summaries too.
	CompactSummarizer func(sessionModel core.Model) (core.Provider, core.Model, string)

	// Config overrides. When nil, loaded from disk via core.LoadMoaConfig(CWD).
	MoaCfg *core.MoaConfig

	// SessionID identifies this conversation for prompt-cache routing on the
	// Responses providers. Empty (the default) sends no key, which is the
	// right behavior for one-off agents that have no conversation to pin.
	SessionID string

	// CreatorTZ is the IANA zone of the device that created the session, ""
	// when unknown. The task tool schedules in it.
	CreatorTZ string

	// Tasks is the shared task repository. nil = the process-wide one for the
	// current config directory (tasks.Shared). Serve passes its own so tests
	// and alternative session base directories stay isolated.
	Tasks *tasks.Repo

	// MCPDisableSources gives the provenance (global/project) of MCP disable
	// vetoes when MoaCfg is injected. The merged MoaCfg.DisabledMCPServers loses
	// which scope each name came from, so callers that inject MoaCfg should also
	// pass the resolved sources; otherwise a project-only veto would be
	// misattributed to global and could never be cleared by editing Project.
	// Ignored when MoaCfg is nil (bootstrap resolves provenance from disk).
	MCPDisableSources *core.MCPDisableSources

	// ExtraMCPServers are session-scoped MCP servers merged on top of the
	// configured ones. They come from the caller (the Automation API attaches
	// per-run servers this way), live and die with the session, and are never
	// written to any config file. A name already taken by a configured server is
	// the caller's responsibility to reject: the merge would silently override
	// operator config.
	ExtraMCPServers map[string]core.MCPServer
	// MCPToolSeed is a restored session's snapshot of the MCP tools it was
	// offering, by server (see mcp.Manager.SeedTools). Nil when there is none.
	MCPToolSeed map[string][]mcp.ToolDef
	// PromptClock dates a freshly built prompt. Nil means time.Now; tests
	// set it to rebuild a session on another day.
	PromptClock func() time.Time
	// FrozenPrompt is a restored session's frozen prompt (see
	// session.PromptContext). When usable, the session starts with that
	// prompt byte for byte and with its inputs instead of today's.
	FrozenPrompt *session.PromptContext

	// Context for MCP servers and subagent async jobs. Required.
	Ctx context.Context

	// DaybreakCatalog snapshots the account's model catalog for Daybreak; nil
	// behaves as a catalog that was never loaded.
	DaybreakCatalog func() core.DaybreakAvailability

	// Agent tuning. Zero values use package defaults.
	ThinkingLevel       string        // Default: "medium"
	Fast                bool          // Premium speed for this session when the model supports it.
	Daybreak            bool          // Ask for the Daybreak program on OpenAI requests.
	MaxTurns            int           // 0 = unlimited (default). Overrides config.json.
	MaxToolCallsPerTurn int           // 0 = unlimited (default). Overrides config.json.
	MaxRunDuration      time.Duration // 0 = unlimited (default). Overrides config.json.
	MaxBudget           float64       // Default: from config. 0 = unlimited.
	DisableSandbox      bool          // Overrides config (OR'd). Deprecated: use PathScope.

	// PathScope override. Empty = derive from config/permissions.
	// Valid values: "workspace", "unrestricted".
	PathScope string
	// ExtraAllowedPaths are merged with config allowed_paths (from --allow-path flags).
	ExtraAllowedPaths []string

	// Permission mode override. Empty = from config or "yolo".
	PermissionMode string
	// Model spec for auto-mode AI evaluator. Empty = "haiku".
	PermissionEvalModel string
	// Headless denies unresolved permissions instead of blocking (no user to approve).
	Headless bool
	// ExtraAllowPatterns are merged with config allow patterns (from --allow flags).
	ExtraAllowPatterns []string

	// Feature toggles. All default to true.
	EnableAskUser bool // Register ask_user tool. Default: true.
	// EnableSecretActions registers run_with_secret (and browser_fill_secret
	// when a browser MCP is present). Only for frontends that can answer a
	// secret request (serve); the CLI cannot, so it stays off.
	EnableSecretActions bool
	// SecretMemory holds the secrets the owner chose to remember, shared by every
	// session; nil turns it off.
	SecretMemory *secretaction.Memory

	// OwnerSession marks this build as a project owner's own conversation, so
	// it gets the owner role prompt and the writable half of the book. Every
	// other session of the same codebase is a child: it reads the book, and is
	// told so in its prompt, but never writes it.
	OwnerSession bool

	// CodebaseKey is the project recorded in the session's metadata, which
	// names it even after CWD is gone. "" resolves it from CWD.
	CodebaseKey string
	// SessionTitle names a session by id, for the owner's tasks list to say
	// which session executes each task. Nil where there is no roster.
	SessionTitle func(id string) string

	// AsyncQuestions marks a session whose ask_user does not wait for the
	// answer (see agentcontext.SystemPromptOptions.AsyncQuestions).
	AsyncQuestions bool

	// ForYouSnapshot is AgentConfig.ForYouSnapshot for this session.
	ForYouSnapshot func() (text string, empty bool)

	// OnWork is AgentConfig.OnWork for this session.
	OnWork func(agent.WorkEntry) error

	// BeforeWrite is called before write/edit tools modify a file.
	// Used by the checkpoint system to capture pre-edit state.
	BeforeWrite func(path string) error

	// MaterializeContent rehydrates byte-free attachment references before a
	// provider request. Nil preserves legacy inline content unchanged.
	MaterializeContent func(context.Context, []core.Message) ([]core.Message, error)

	// AttachmentScope is the session's attachment capability (store + owning
	// session ID) as ONE value. It is handed whole to the main agent and to the
	// subagent tool, so producing references and resolving them always travel
	// together and no constructor can wire one half only. Nil = inline.
	AttachmentScope *attachment.Scope

	// Subagent callbacks. All optional (nil = no-op).
	OnAsyncJobChange func(count int)
	OnAsyncComplete  func(jobID, task, status, resultTail string, truncated bool)

	// OnSubagentStart/OnSubagentEvent/OnSubagentUsage/OnSubagentEnd are the
	// rich, per-child streaming sinks (subagent.Config.OnChildStart/
	// OnChildEvent/OnChildUsage/OnChildEnd). The caller wires these into its
	// own bus (see cmd/moa's preBus, pkg/serve's session_lifecycle closure)
	// since bootstrap has no bus reference of its own. All optional (nil =
	// no-op).
	OnSubagentStart      func(jobID, task, model, thinking, originToolCallID string, async bool, startedAt time.Time, accentIndex int)
	OnSubagentEvent      func(jobID string, inner any)
	SaveSubagentWait     func(context.Context, string, []core.AgentMessage) error
	OnSubagentUsage      func(jobID string, usage *core.Usage, costUSD float64, contextPct int)
	SubagentKeepAlive    func(jobID string) *agent.KeepAliveConfig
	OnSubagentEnd        func(jobID, task string, async bool, status, result, resultErr string, finishedAt time.Time, usage *core.Usage, costUSD, runCostUSD float64, goalActivation uint64)
	SubagentTitleModel   core.Model
	SubagentTitleEnabled bool
	OnSubagentTitle      func(jobID, title string)
	// OnSubagentRequestFingerprint receives content-free request fingerprints
	// of subagent provider calls (see subagent.Config.OnChildRequestFingerprint).
	OnSubagentRequestFingerprint func(jobID, resumedFrom string, count uint64, first core.RequestFingerprint, last *core.RequestFingerprint)

	// Background bash callbacks feed the shared session bus/UI. Output is a
	// lossy live delta; end carries the authoritative bounded log.
	OnBashJobStart  func(job tool.BashJobInfo)
	OnBashJobOutput func(job tool.BashJobInfo, delta string)
	OnBashJobEnd    func(job tool.BashJobInfo)

	// SubagentTranscriptLoader loads a finished subagent's persisted transcript
	// (messages plus the model/thinking it ran under) by job ID, enabling the
	// subagent tool's "resume" parameter. Optional (nil = resume unsupported).
	// The caller wires this to its transcript store (see pkg/serve's
	// SubagentStore).
	SubagentTranscriptLoader func(jobID string) (subagent.ResumedTranscript, error)

	// SubagentOutcomeLoader recovers a finished subagent's terminal outcome
	// (status/result/error, never its messages) by job ID, so subagent_status
	// can answer for a job whose in-memory record is gone. Optional.
	SubagentOutcomeLoader func(jobID string) (subagent.PersistedOutcome, error)

	// SnapshotTranscript freezes the parent's active conversation branch and
	// returns an absolute path the child can read. Nil in the CLI: a forked
	// skill that asks for parent-transcript: snapshot then errors instead of
	// inventing a complete history.
	SnapshotTranscript func() (path string, err error)
}

// Session is a fully wired session ready for agent.Run/Send.
type Session struct {
	// DaybreakCatalog is SessionConfig.DaybreakCatalog, handed to the runtime.
	DaybreakCatalog func() core.DaybreakAvailability

	Agent         *agent.Agent
	ToolReg       *core.Registry
	TaskStore     *tasks.Scope
	Goal          *goal.Goal
	AskBridge     *askuser.Bridge
	SecretBroker  *secretaction.Broker // nil unless EnableSecretActions
	Gate          *permission.Gate
	MCPManager    *mcp.Manager
	MCPController *mcp.Controller
	MCPPolicy     core.MCPDisablePolicy
	PathPolicy    *tool.PathPolicy
	AgentsMD      string
	Skills        []skill.Skill
	SkillsIndex   string
	SystemPrompt  string
	// BuildBasePrompt regenerates the base system prompt from a tool-spec set,
	// reading the on-disk inputs (AGENTS.md, skill and memory indexes) through
	// Sources so a rebuild reflects a reload rather than the values the session
	// started with. The MCP controller uses it after a server is
	// enabled/disabled, so the model is never told about a tool that is no
	// longer registered.
	BuildBasePrompt func([]core.ToolSpec) string
	// Sources holds those on-disk inputs, so /reload can re-read them without
	// restarting the session.
	Sources *agentcontext.Sources
	// PromptRestored is true when the session started with its frozen
	// prompt: whoever registers more tools must not rebuild it.
	PromptRestored    bool
	MemoryStore       *memory.Store
	SessionCheckpoint *sessioncheckpoint.Slot
	HasVerify         bool
	Model             core.Model
	MoaCfg            core.MoaConfig
	CWD               string // workspace directory

	// UntrustedMCP is true when .mcp.json exists but CWD is not in TrustedMCPPaths.
	UntrustedMCP bool

	// Headless is true when the session was created in headless mode (no user
	// to approve permissions). Preserved so RuntimeConfig() can set GateConfig
	// correctly even when Gate is nil (yolo mode).
	Headless bool

	// HasProjectOwner is true when the session's codebase has an owner, as
	// resolved when the session was built.
	HasProjectOwner bool

	// agentHolder stores the atomic agent pointer for subagent closures.
	// Set by BuildSession; updated internally on reconfiguration.
	agentHolder atomic.Pointer[agent.Agent]

	// Subagents is the handle onto the subagent job store, returned by
	// subagent.RegisterAll. Used for the init snapshot (reconnect), the agent
	// tray, and cancellation.
	Subagents *subagent.Jobs
	BashJobs  *tool.BashJobs

	// transcript is what the history tool reads, bound once the runtime that
	// owns the transcript exists (see BindTranscript).
	transcript atomic.Pointer[history.Visitor]
}

// BindTranscript points the history tool at the session's transcript, which
// lives in the runtime built after the session. Until then it reports that
// the history is not available.
func (s *Session) BindTranscript(visit history.Visitor) {
	s.transcript.Store(&visit)
}

// BuildSession wires up a complete agent session. The returned Session
// contains everything needed to run the agent. Caller owns cleanup:
// - MCPManager.Close() if non-nil
// - Context cancellation for subagent jobs
//
// BuildSession does NOT create the agent — it returns all the pieces needed
// to create one. This allows callers to customize the AgentConfig (e.g.,
// compose permission checks) before calling agent.New.
func BuildSession(cfg SessionConfig) (*Session, error) {
	if cfg.CWD == "" {
		return nil, fmt.Errorf("bootstrap: CWD is required")
	}
	if cfg.Provider == nil {
		return nil, fmt.Errorf("bootstrap: Provider is required")
	}
	if cfg.ProviderFactory == nil {
		return nil, fmt.Errorf("bootstrap: ProviderFactory is required")
	}
	if cfg.Ctx == nil {
		return nil, fmt.Errorf("bootstrap: Ctx is required")
	}
	// Spills intentionally outlive an individual tool call so the agent can
	// inspect them. Prune expired ones whenever a session is brought up.
	if err := tool.CleanupSpillFiles(); err != nil {
		slog.Warn("cleanup tool output spills", "error", err)
	}

	// Apply defaults.
	if cfg.ThinkingLevel == "" {
		cfg.ThinkingLevel = "medium"
	}
	var err error
	cfg.ThinkingLevel, err = core.EffectiveThinkingLevel(cfg.Model, cfg.ThinkingLevel)
	if err != nil {
		return nil, fmt.Errorf("bootstrap: thinking level: %w", err)
	}
	// MaxTurns, MaxToolCallsPerTurn, MaxRunDuration: 0 = unlimited.
	// Explicit values from CLI flags take precedence; otherwise fall through
	// to config.json values loaded below.

	// 1. Load config.
	var moaCfg core.MoaConfig
	var mcpDisableSources core.MCPDisableSources
	if cfg.MoaCfg != nil {
		moaCfg = *cfg.MoaCfg
		if cfg.MCPDisableSources != nil {
			// Caller supplied resolved provenance (global vs project); use it so
			// scope editing and the panel tell the truth.
			mcpDisableSources = *cfg.MCPDisableSources
		} else {
			// No provenance available: the merged list can only be treated as
			// global for resolution purposes.
			mcpDisableSources = core.MCPDisableSources{Global: moaCfg.DisabledMCPServers}
		}
	} else {
		resolved := core.LoadMoaConfigResolved(cfg.CWD)
		moaCfg = resolved.Config
		mcpDisableSources = resolved.MCPDisabled
	}

	// Budget: config default, overridden by explicit SessionConfig value.
	maxBudget := moaCfg.MaxBudget
	if cfg.MaxBudget > 0 {
		maxBudget = cfg.MaxBudget
	}

	// Guardrails: config defaults, overridden by explicit SessionConfig values.
	// 0 = unlimited for all three.
	maxTurns := moaCfg.MaxTurns
	if cfg.MaxTurns > 0 {
		maxTurns = cfg.MaxTurns
	}
	maxToolCallsPerTurn := moaCfg.MaxToolCallsPerTurn
	if cfg.MaxToolCallsPerTurn > 0 {
		maxToolCallsPerTurn = cfg.MaxToolCallsPerTurn
	}
	maxRunDuration := core.GetMaxRunDuration(moaCfg)
	if cfg.MaxRunDuration > 0 {
		maxRunDuration = cfg.MaxRunDuration
	}

	// 2. Tool registry.
	// Resolve permission mode early — needed for path scope derivation.
	permMode := permission.Mode(moaCfg.Permissions.Mode)
	if cfg.PermissionMode != "" {
		permMode = permission.Mode(cfg.PermissionMode)
	}
	// moa's default posture is yolo (unrestricted): a single-user local tool.
	// An unset mode resolves to yolo here BEFORE ResolvePathScope, so the
	// effective default path scope is unrestricted (see ResolvePathScope's note).
	if permMode == "" {
		permMode = permission.ModeYolo
	}

	// Resolve path scope: explicit > legacy > derived from permissions.
	effectivePermMode := string(permMode)
	pathScope := cfg.PathScope
	if pathScope == "" {
		pathScope = moaCfg.PathScope
	}
	resolvedScope := core.ResolvePathScope(pathScope, cfg.DisableSandbox || moaCfg.DisableSandbox, effectivePermMode)
	isUnrestricted := resolvedScope == "unrestricted"

	allAllowed := append([]string(nil), moaCfg.AllowedPaths...)
	allAllowed = append(allAllowed, cfg.ExtraAllowedPaths...)
	allAllowed = append(allAllowed, tool.SpillOutputDir())
	pathPolicy := tool.NewPathPolicy(cfg.CWD, allAllowed, isUnrestricted)

	fileTracker := tool.NewFileTracker()
	bashJobs := tool.NewBashJobs(cfg.Ctx, cfg.OnBashJobStart, cfg.OnBashJobOutput, cfg.OnBashJobEnd)
	var bashState *tool.BashState
	if core.IsPersistentShellEnabled(moaCfg) {
		bashState = tool.NewBashState()
	}
	toolReg := core.NewRegistry()
	sessionCheckpoint := sessioncheckpoint.New()
	// The session's own plan searches first; the model can change after
	// bootstrap, so it is read from the agent at search time.
	var searchAgent atomic.Pointer[agent.Agent]
	planSearch := tool.NewPlanSearch(tool.PlanSearchConfig{
		Plans: cfg.PlanSearchers,
		SessionProvider: func() string {
			if a := searchAgent.Load(); a != nil {
				return a.Model().Provider
			}
			return cfg.Model.Provider
		},
	})
	if err := tool.RegisterBuiltins(toolReg, tool.ToolConfig{
		WorkspaceRoot: cfg.CWD,
		PathPolicy:    pathPolicy,
		BashTimeout:   5 * time.Minute,
		BraveAPIKey:   moaCfg.BraveAPIKey,
		WebSearch:     moaCfg.WebSearch,
		PlanSearch:    planSearch,
		BeforeWrite:   cfg.BeforeWrite,
		FileTracker:   fileTracker,
		BashState:     bashState,
		BashJobs:      bashJobs,
	}); err != nil {
		return nil, fmt.Errorf("register builtins: %w", err)
	}

	// 2b. Script tools from .moa/tools/*.json. These run `bash -c <command>` from
	// the repo, so — like .mcp.json and repo-local config — they are only loaded
	// for directories the user has explicitly trusted. Untrusted repos cannot
	// register shell-executing tools that auto-run at the first prompt.
	if core.IsProjectPathTrusted(moaCfg, cfg.CWD) {
		if err := tool.RegisterScriptTools(toolReg, cfg.CWD); err != nil {
			fmt.Fprintf(os.Stderr, "warning: script tools: %v\n", err)
		}
	}

	// 3. Tasks — always available. One repository shared by every session, the
	// CLI and serve; this session only gets a scope with its own identity, so
	// the tool never trusts an ID or project the model supplies.
	taskRepo := cfg.Tasks
	if taskRepo == nil {
		taskRepo = tasks.Shared()
	}
	taskSessionID := cfg.SessionID
	if taskSessionID == "" {
		taskSessionID = core.NewSteerID()
	}
	// An owner's conversation may also send tasks to other owners; the tool
	// still checks the session against owner.json on every send.
	taskStore := tasks.NewScope(taskRepo, taskSessionID, cfg.CWD).WithProjectKey(cfg.CodebaseKey).WithTZ(cfg.CreatorTZ).
		WithOwners(ownerDirectory{}, cfg.OwnerSession).WithSessionTitles(cfg.SessionTitle)
	core.RegisterOrLog(toolReg, tasks.NewTool(taskStore))

	// 3b. moa's own documentation, embedded in the binary. Always available:
	// someone who installed the binary has no copy of the repository, and
	// questions about how to configure or integrate moa can come up in any
	// session, not just one opened inside this repo.
	core.RegisterOrLog(toolReg, moadocs.NewTool())

	// 3c. report_friction: deferred, so it costs no schema until an unattended
	// run needs it. Subagents inherit it from this registry.
	core.RegisterOrLog(toolReg, friction.NewTool(""))

	// 4. Verify tool. Registered even when the session's own directory has no
	// config: in multi-repo work the code being changed often lives in another
	// worktree, and the tool can target it with cwd. Without this the tool
	// would be missing from exactly the sessions that need it most.
	verifyCfg, verifyErr := verify.LoadConfig(cfg.CWD)
	if verifyErr != nil {
		fmt.Fprintf(os.Stderr, "warning: invalid .moa/verify.json in %s: %v\n", cfg.CWD, verifyErr)
	}
	hasVerify := verifyCfg != nil
	core.RegisterOrLog(toolReg, verify.NewTool(cfg.CWD, pathPolicy))

	// 5. AGENTS.md.
	agentsMD, _ := agentcontext.LoadAgentsMD(cfg.CWD, "")

	// 5b. Memory (global + project). Only the index is injected into the prompt;
	// full facts are read on demand via the memory tool.
	var memStore *memory.Store
	var memoryIndex string
	if core.IsMemoryEnabled(moaCfg) {
		if dir := core.ConfigDir(); dir == "" {
			slog.Warn("memory: cannot determine config directory")
		} else {
			memStore = memory.New(dir, cfg.CWD)
			// Migrations run here, not in New: New is also called by tools and
			// tests that only want the paths, while this is the one place with
			// exactly one call per session start — the "once, before anything
			// reads a fact" they need.
			//
			// A failure is not fatal, and it does not have to be: the migration
			// records what it copied in an explicit marker written last, so a
			// failed run leaves the codebase store unsealed and the legacy
			// stores untouched, and the next start picks up exactly where this
			// one stopped. What the session must not do is refuse to work —
			// memory is an aid, and a user who cannot open a session cannot
			// even ask what went wrong. It continues with whatever the store
			// already holds, which after a partial copy is a subset of the
			// facts, never a wrong one.
			if err := memStore.Migrate(); err != nil {
				slog.Warn("memory: migration failed, will retry on the next start", "error", err)
			}
			memoryIndex = memStore.FormatIndex(memStore.List())
		}
	}
	if memStore != nil {
		if err := tool.RegisterMemory(toolReg, tool.ToolConfig{
			WorkspaceRoot: cfg.CWD,
			MemoryStore:   memStore,
		}); err != nil {
			slog.Warn("memory: failed to register tool", "error", err)
		}
	}

	// 6. Permission gate. Keep it in yolo mode too: yolo auto-approves normal
	// calls, but the gate still enforces hard-coded prompt-injection exceptions.
	allow := append([]string(nil), moaCfg.Permissions.Allow...)
	allow = append(allow, cfg.ExtraAllowPatterns...)
	// "Always allow" approvals are this user's, not the project's, so they are
	// stored outside the repository and merged in here. Deny still wins over
	// them, exactly as it does for the patterns declared in config.
	if projectState, err := core.LoadProjectState(cfg.CWD); err != nil {
		slog.Warn("project state: cannot read saved approvals", "error", err)
	} else {
		allow = append(allow, projectState.PermissionAllow...)
	}
	permCfg := permission.Config{
		Allow:    allow,
		Deny:     moaCfg.Permissions.Deny,
		Rules:    moaCfg.Permissions.Rules,
		Headless: cfg.Headless,
	}
	if permMode == permission.ModeAuto {
		evalModelSpec := moaCfg.Permissions.Model
		if cfg.PermissionEvalModel != "" {
			evalModelSpec = cfg.PermissionEvalModel
		}
		if evalModelSpec == "" {
			evalModelSpec = "haiku"
		}
		evalModel, _ := core.ResolveModel(evalModelSpec)
		evalProv, evalErr := cfg.ProviderFactory(evalModel)
		if evalErr == nil {
			permCfg.Evaluator = permission.NewEvaluator(evalProv, evalModel)
		} else {
			fmt.Fprintf(os.Stderr, "warning: could not create permission evaluator for %q: %v (falling back to ask mode)\n", evalModelSpec, evalErr)
		}
	}
	gate := permission.New(permMode, permCfg)

	// 7. MCP servers.
	untrustedMCP := false
	mcpPath := filepath.Join(cfg.CWD, ".mcp.json")
	if _, statErr := os.Stat(mcpPath); statErr == nil {
		if core.IsMCPPathTrusted(moaCfg, cfg.CWD) {
			projectServers, loadErr := core.LoadMCPFile(mcpPath)
			if loadErr == nil {
				moaCfg.MCPServers = core.MergeMCPServers(moaCfg.MCPServers, projectServers)
			}
		} else {
			untrustedMCP = true
		}
	}
	// Caller-supplied, session-scoped servers. They are explicitly trusted by
	// whoever passed them (they never come from a file on disk), so they do not
	// participate in the .mcp.json trust gate.
	if len(cfg.ExtraMCPServers) > 0 {
		moaCfg.MCPServers = core.MergeMCPServers(moaCfg.MCPServers, cfg.ExtraMCPServers)
	}
	var secretBroker *secretaction.Broker
	if cfg.EnableSecretActions && !cfg.Headless {
		secretBroker = secretaction.NewBroker(cfg.SessionID)
	}
	var mcpMgr *mcp.Manager
	var mcpController *mcp.Controller
	mcpPolicy := core.NewMCPDisablePolicy(mcpDisableSources)
	if len(moaCfg.MCPServers) > 0 {
		mcpMgr = mcp.NewManager(nil, cfg.CWD)
		mcpMgr.SeedTools(cfg.MCPToolSeed)
		// Resolve the disabled set BEFORE spawning so a vetoed server never
		// starts a process (e.g. never launches a Chrome for a disabled
		// Playwright). Disabled servers still get a placeholder for the panel.
		mcpMgr.Start(cfg.Ctx, moaCfg.MCPServers, mcpPolicy.DisabledSet())
		// The Controller registers the manager's tools and coordinates
		// policy + registry + prompt on top of the manager. refreshPrompt is wired by the frontend once its runtime
		// exists (SetRefreshPrompt); until then reconciles just skip the refresh.
		mcpController = mcp.NewController(mcp.ControllerConfig{
			Manager:  mcpMgr,
			Registry: toolReg,
			Policy:   mcpPolicy,
			AfterSync: func() {
				secretaction.SyncBrowserFillTool(toolReg, secretBroker)
			},
		})
	}
	if secretBroker != nil {
		core.RegisterOrLog(toolReg, tool.NewRunWithSecretMemory(tool.ToolConfig{
			WorkspaceRoot: cfg.CWD,
			PathPolicy:    pathPolicy,
			BashTimeout:   5 * time.Minute,
			BashState:     bashState,
		}, secretBroker, cfg.SecretMemory))
		secretaction.SyncBrowserFillTool(toolReg, secretBroker)
	}

	// 8. Skills index. load_skill is registered after subagents so it can launch
	// isolated children through the subagent tool without an import cycle.
	//
	// Built-in skills are offered to the owner's own conversation: they exist
	// because the owner's role prompt relies on them, and they would mean
	// nothing in a session that is writing code. Subagents of the owner inherit
	// this index, which is the owner's own work tree and costs them one line.
	skills := skill.Discover(cfg.CWD, skill.Options{Builtin: cfg.OwnerSession})
	skillsIndex := skill.FormatIndex(skills)

	// One holder for the on-disk prompt inputs, shared by the base prompt
	// builder and by subagents, so a reload reaches every consumer at once.
	promptSources := agentcontext.NewSources(cfg.CWD, memStore, agentsMD, skillsIndex, memoryIndex)

	// 8b. Project owner. The owner of a codebase is resolved from the same key
	// memory is scoped by, so every worktree of the repository reads the same
	// book without anything being linked by hand. A codebase with no owner adds
	// nothing to the prompt.
	projectOwner, ownerStore := loadProjectOwner(cfg.CodebaseKey, cfg.CWD)
	var bookGuard extension.Extension
	var actionGate extension.Extension
	if projectOwner.ID != "" && ownerStore != nil {
		if cfg.OwnerSession {
			// The role carries book/OWNER.md and the canonical ref, both of
			// which the user edits by hand while the owner is running, so it
			// is a loader like the book and not a string captured here.
			key := projectOwner.CodebaseKey
			name := projectOwner.Name
			promptSources.WithOwnerRole(func() string {
				canonical := projectOwner.CanonicalRef
				if current, found, err := ownerStore.FindByCodebase(key); err == nil && found {
					canonical = current.CanonicalRef
				}
				return owner.RolePrompt(name, canonical, ownerStore.OwnerPrefs(key))
			})
		}
		// Read through the store on every build and reload: the owner edits the
		// book from its own turns, so a value captured here would go stale in
		// exactly the session that changed it.
		ownerSession := cfg.OwnerSession
		promptSources.WithOwnerBook(func() string {
			index := ownerStore.ProjectIndex(projectOwner.CodebaseKey)
			if ownerSession {
				return owner.OwnerBookSection(index)
			}
			return owner.BookSection(projectOwner.Name, index)
		})
		// The book tool is registered in every session of the codebase, writable
		// only in the owner's own conversation: one author is what keeps the book
		// a record rather than a scratchpad.
		repoDir := cfg.CWD
		if repoDir == "" {
			repoDir = projectOwner.Root
		}
		core.RegisterOrLog(toolReg, book.NewTool(ownerStore.BookDir(projectOwner.CodebaseKey), cfg.OwnerSession, book.WithRepoDir(repoDir)))
		if cfg.OwnerSession {
			// The tool carries the size limits; a shell redirect into the
			// directory would skip them, so the owner's calls are guarded.
			bookGuard = book.GuardExtension(ownerStore.BookDir(projectOwner.CodebaseKey), func(ctx context.Context, tool string, args map[string]any) string {
				// File tools resolve against the workspace root, not the shell.
				if !strings.EqualFold(tool, "bash") {
					return cfg.CWD
				}
				// Where the shell will start: the call's own cwd, else the
				// directory a previous call left it in, else the project root.
				if c, _ := args["cwd"].(string); c != "" {
					if !filepath.IsAbs(c) {
						c = filepath.Join(cfg.CWD, c)
					}
					return c
				}
				if bashState != nil {
					if c, _ := bashState.Snapshot(core.AgentIDFromContext(ctx)); c != "" {
						return c
					}
				}
				return cfg.CWD
			})
			// Off unless the owner's own switch is on; read on every turn so
			// flipping it needs no restart.
			key := projectOwner.CodebaseKey
			actionGate = book.GateExtension(book.GateConfig{
				Dir:     ownerStore.BookDir(key),
				LogPath: ownerStore.ActionGateLogPath(key),
				Enabled: func() bool {
					current, found, err := ownerStore.FindByCodebase(key)
					return err == nil && found && current.ActionGate
				},
			})
		}
		if cfg.OwnerSession && projectOwner.Dreaming != nil {
			core.RegisterOrLog(toolReg, dreaming.NewUndoTool(ownerStore.CodebaseDir(projectOwner.CodebaseKey)))
		}
	}

	// 9. Ask user bridge.
	var askBridge *askuser.Bridge
	if cfg.EnableAskUser {
		askBridge = askuser.NewBridge()
		core.RegisterOrLog(toolReg, askuser.NewTool(askBridge))
	}

	// Build the session struct early so subagent closures can reference it.
	sess := &Session{
		DaybreakCatalog:   cfg.DaybreakCatalog,
		ToolReg:           toolReg,
		SessionCheckpoint: sessionCheckpoint,
		TaskStore:         taskStore,
		AskBridge:         askBridge,
		SecretBroker:      secretBroker,
		Gate:              gate,
		MCPManager:        mcpMgr,
		MCPController:     mcpController,
		MCPPolicy:         mcpPolicy,
		PathPolicy:        pathPolicy,
		AgentsMD:          agentsMD,
		Skills:            skills,
		SkillsIndex:       skillsIndex,
		HasVerify:         hasVerify,
		MemoryStore:       memStore,
		Model:             cfg.Model,
		MoaCfg:            moaCfg,
		CWD:               cfg.CWD,
		UntrustedMCP:      untrustedMCP,
		Headless:          cfg.Headless,
		HasProjectOwner:   projectOwner.ID != "",
	}

	// The session's own transcript, read-only, for every principal session
	// (served, owner and the headless CLI). Children never inherit it (see the
	// subagent exclusions): they see only what their task carried.
	core.RegisterOrLog(toolReg, history.NewTool(func(fn func(*core.AgentMessage)) error {
		visit := sess.transcript.Load()
		if visit == nil {
			return fmt.Errorf("this session's history is not available")
		}
		return (*visit)(fn)
	}))

	// Pin date and git once for the session. Parent rebuilds (MCP) and
	// sibling subagents all reuse this snapshot so GPT-5.6 can read the
	// shared instructions prefix; a live clock or last-commit restamp
	// would miss it. Porcelain is already omitted from git.Context.
	//
	// The pin lives in Sources with the other inputs: a restored session
	// gets the date and commit it was frozen with, and only a regeneration
	// (compaction, Start fresh, reload) moves them.
	promptSources.WithClock(cfg.PromptClock)
	frozen := cfg.FrozenPrompt.Usable(cfg.CWD)
	if frozen {
		promptSources.Restore(*cfg.FrozenPrompt)
	}
	promptBuilder := func(opts agentcontext.SystemPromptOptions) string {
		now, gitCtx := promptSources.Pinned()
		opts.Now = now
		opts.Git = &gitCtx
		return agentcontext.BuildSystemPrompt(opts)
	}

	// Logs of the agent and its subagents name the session they belong to.
	sessionLogger := slog.Default()
	if cfg.SessionID != "" {
		sessionLogger = sessionLogger.With("session", cfg.SessionID)
	}

	// Declarative hooks from ~/.config/moa/hooks.json (global, always trusted)
	// and <cwd>/.moa/hooks.json (project, gated by trusted_project_paths like
	// .moa/config.json and .moa/tools/*). Shared with subagents so project
	// guardrails apply consistently to child runs as well.
	var declarativeHooks extension.Extension
	if h := extension.LoadDeclarativeHooks(cfg.CWD, core.IsProjectPathTrusted(moaCfg, cfg.CWD), pathPolicy, sessionLogger); h != nil {
		declarativeHooks = h
	}
	var childExtensions []extension.Extension
	if declarativeHooks != nil {
		childExtensions = append(childExtensions, declarativeHooks)
	}

	// 10. Subagents.
	subagentJobs, err := subagent.RegisterAll(toolReg, subagent.Config{
		DefaultModel: cfg.Model,
		Extensions:   childExtensions,
		CurrentModel: func() core.Model {
			if a := sess.agentHolder.Load(); a != nil {
				return a.Model()
			}
			return cfg.Model
		},
		CurrentThinkingLevel: func() string {
			if a := sess.agentHolder.Load(); a != nil {
				return a.ThinkingLevel()
			}
			return cfg.ThinkingLevel
		},
		CurrentDaybreak: func() bool {
			if a := sess.agentHolder.Load(); a != nil {
				return a.Daybreak()
			}
			return cfg.Daybreak
		},
		DaybreakCatalog: cfg.DaybreakCatalog,
		CurrentPermissionCheck: func() func(ctx context.Context, name string, args map[string]any) *core.ToolCallDecision {
			if a := sess.agentHolder.Load(); a != nil {
				return a.PermissionCheck()
			}
			if gate != nil {
				return gate.Check
			}
			return nil
		},
		ProviderFactory:             cfg.ProviderFactory,
		ProviderCredentialAvailable: cfg.ProviderCredentialAvailable,
		CompactSummarizer:           cfg.CompactSummarizer,
		AgentsMD:            agentsMD,
		ParentTools:         toolReg,
		AppCtx:              cfg.Ctx,
		WorkspaceRoot:       cfg.CWD,
		SkillsIndex:         skillsIndex,
		MemoryIndex:         memoryIndex,
		Sources:             promptSources,
		PromptBuilder:       promptBuilder,
		PromptCacheKey:      core.PromptCacheKey(cfg.SessionID),
		Logger:              sessionLogger,
		BashState:           bashState,
		AttachmentScope:     cfg.AttachmentScope,
		HasProjectOwner:     sess.HasProjectOwner,
		OnAsyncJobChange:    cfg.OnAsyncJobChange,
		OnAsyncComplete:     cfg.OnAsyncComplete,
		ChildMaxTurns:       moaCfg.SubagentMaxTurns,
		ChildMaxRunDuration: core.GetSubagentMaxRunDuration(moaCfg),
		MaxConcurrentAsync: moaCfg.SubagentMaxConcurrent,
		LoadDefaultSubagentModel: func() string {
			return core.LoadGlobalConfig().SubagentDefaultModel
		},
		LoadAllowedModels: func() []string {
			return core.LoadGlobalConfig().SubagentAllowedModels
		},
		// Read live from the parent, with the global default as fallback: the
		// parent's threshold changes mid-session (a slider drag, a model switch
		// that rescales it), and a child spawned afterwards must run under the
		// value in force now, not the one at session start.
		InheritedCompactAt: func() int {
			return inheritedCompactAt(sess, core.GetCompactAt(moaCfg))
		},
		// Children inherit the parent's mode as read from the config this
		// session was built with: loaded when serve created or reopened the
		// session, or when the CLI process started. Unlike the threshold it is
		// not re-read per child, so a config change reaches the children of a
		// running session only once that session is rebuilt (a restart).
		ContextMode:               core.GetContextMode(moaCfg),
		OnChildStart:              cfg.OnSubagentStart,
		OnChildEvent:              cfg.OnSubagentEvent,
		SaveChildWait:             cfg.SaveSubagentWait,
		OnChildUsage:              cfg.OnSubagentUsage,
		ChildKeepAlive:            cfg.SubagentKeepAlive,
		OnChildEnd:                cfg.OnSubagentEnd,
		OnChildRequestFingerprint: cfg.OnSubagentRequestFingerprint,
		TitleModel:                cfg.SubagentTitleModel,
		TitleEnabled:              cfg.SubagentTitleEnabled,
		OnChildTitle:              cfg.OnSubagentTitle,
		TranscriptLoader:          cfg.SubagentTranscriptLoader,
		OutcomeLoader:             cfg.SubagentOutcomeLoader,
	})
	if err != nil {
		if mcpMgr != nil {
			mcpMgr.Close()
		}
		return nil, fmt.Errorf("bootstrap: subagent registration: %w", err)
	}
	sess.Subagents = subagentJobs
	sess.BashJobs = bashJobs

	sess.Goal = goal.New()

	// load_skill is registered after subagents so forked skills can spawn
	// isolated children. Discovery still happens per call, so a skill written
	// mid-session is loadable without a restart.
	subTool, _ := toolReg.Get("subagent")
	core.RegisterOrLog(toolReg, skill.NewTool(cfg.CWD, skill.ToolConfig{
		Fork:     NewSkillFork(subTool),
		Snapshot: cfg.SnapshotTranscript,
		Builtin:  cfg.OwnerSession,
	}))

	// 11. System prompt (after ALL tools registered).
	sess.BuildBasePrompt = func(specs []core.ToolSpec) string {
		// Read through Sources rather than the values captured above: a reload
		// updates them, and a later rebuild (an MCP server toggling, a
		// compaction) must not reinstate the prompt the session started with.
		agentsMD, skillsIndex, memoryIndex := promptSources.Snapshot()
		prompt := promptBuilder(agentcontext.SystemPromptOptions{
			AgentsMD:    agentsMD,
			Tools:       specs,
			CWD:         cfg.CWD,
			HasVerify:   hasVerify,
			MemoryIndex: memoryIndex,
			SkillsIndex: skillsIndex,
			OwnerRole:   promptSources.OwnerRole(),
			OwnerBook:   promptSources.OwnerBook(),

			AsyncQuestions: cfg.AsyncQuestions,
		})
		// Every build is installed by its caller (a reload reverts the record
		// when it cannot install it), so the last one is what the session runs
		// with and what it freezes.
		promptSources.RecordBuilt(prompt)
		return prompt
	}
	sess.Sources = promptSources
	var systemPrompt string
	if frozen {
		systemPrompt = cfg.FrozenPrompt.System
		sess.PromptRestored = true
	} else {
		systemPrompt = sess.BuildBasePrompt(toolReg.Specs())
	}
	sess.SystemPrompt = systemPrompt

	// 12. Agent.
	agentCfg := agent.AgentConfig{
		Provider:       cfg.Provider,
		Model:          cfg.Model,
		SystemPrompt:   systemPrompt,
		ThinkingLevel:  cfg.ThinkingLevel,
		Fast:           cfg.Fast,
		Daybreak:       cfg.Daybreak,
		CacheTTL:       core.GetCacheTTL(moaCfg),
		PromptCacheKey: core.PromptCacheKey(cfg.SessionID),
		Logger:         sessionLogger,
		// nil unless MOA_DEBUG_CACHE=1: per-request body fingerprint diff.
		OnRequestFingerprint: agent.NewCacheDiag(core.PromptCacheKey(cfg.SessionID)),
		Tools:                toolReg,
		CompactStrategy:      core.GetCompactStrategy(moaCfg),
		WorkspaceRoot:        cfg.CWD,
		SessionRole:          sessionRole(cfg.OwnerSession),
		HasProjectOwner:      sess.HasProjectOwner,
		MaxTurns:             maxTurns,
		MaxToolCallsPerTurn:  maxToolCallsPerTurn,
		MaxRunDuration:       maxRunDuration,
		MaxBudget:            maxBudget,
		MaterializeContent:   cfg.MaterializeContent,
		AttachmentScope:      cfg.AttachmentScope,
		SessionCheckpoint:    sessionCheckpoint,
		ForYouSnapshot:       cfg.ForYouSnapshot,
		OnWork:               cfg.OnWork,
		// The GLOBAL default only. A resumed session's own compact_at is applied
		// afterwards via SetCompactAt, and the agent keeps the two apart, which is
		// what lets a session's own choice win here without erasing the global
		// value for the sessions that never made one.
		Compaction: core.CompactionFromConfig(core.GetCompactAt(moaCfg), core.GetTrimDisabled(moaCfg), core.GetContextMode(moaCfg)),
		// Global too: which model writes the summaries. Read through the
		// resolver on every compaction rather than captured here, so changing
		// the setting takes effect without restarting live sessions.
		CompactSummarizer: cfg.CompactSummarizer,
	}
	if gate != nil {
		agentCfg.PermissionCheck = gate.Check
	}
	if bookGuard != nil {
		agentCfg.Extensions = append(agentCfg.Extensions, bookGuard)
	}
	if actionGate != nil {
		agentCfg.Extensions = append(agentCfg.Extensions, actionGate)
	}
	if declarativeHooks != nil {
		agentCfg.Extensions = append(agentCfg.Extensions, declarativeHooks)
	}
	ag, err := agent.New(agentCfg)
	if err != nil {
		if mcpMgr != nil {
			mcpMgr.Close()
		}
		return nil, fmt.Errorf("bootstrap: agent: %w", err)
	}

	sess.Agent = ag
	sess.agentHolder.Store(ag)
	searchAgent.Store(ag)
	return sess, nil
}

// inheritedCompactAt resolves the compaction threshold a subagent spawned from
// sess should run under. It reads the parent's EFFECTIVE value — its own choice
// when it made one, otherwise the global default it currently holds — because a
// global change is pushed into loaded agents, so the parent is the live source.
// globalCompactAt is only the fallback for a session with no agent yet: it was
// captured when the process built this session and is stale on a server that
// stays up for days. Split out of the closure so the rule can be tested without
// standing up a whole session.
func inheritedCompactAt(sess *Session, globalCompactAt int) int {
	if a := sess.agentHolder.Load(); a != nil {
		if effective := a.EffectiveCompactAt(); effective > 0 {
			return effective
		}
	}
	return core.ResolveCompactAt(0, globalCompactAt)
}

// NewSkillFork returns the callback load_skill uses to spawn an isolated child
// through the existing subagent tool. A forked skill is an ordinary subagent:
// it reports its result back the same way. Nested forks are refused in
// LaunchFork because every child already carries an AgentID.
func NewSkillFork(sub core.Tool) skill.ForkFunc {
	return func(ctx context.Context, req skill.ForkRequest, onUpdate func(core.Result)) (core.Result, error) {
		if sub.Execute == nil {
			return core.ErrorResult("forked skills require a subagent runtime"), nil
		}
		params := map[string]any{"task": req.Task}
		if req.Async {
			params["async"] = true
		}
		ctx = subagent.WithReadOnlyFiles(ctx, req.ReadOnlyFiles)
		return sub.Execute(ctx, params, onUpdate)
	}
}

// FormatSubagentNotification produces the text injected into the agent's
// conversation when an async subagent completes. Shared between CLI and
// serve. The truncated flag indicates that resultTail is only a portion of
// the full output.
func FormatSubagentNotification(jobID, task, status, resultTail string, truncated bool) string {
	switch status {
	case "completed":
		label := "Result:\n"
		if truncated {
			label = "Result (truncated — use subagent_status for full output):\n"
		}
		return fmt.Sprintf("[subagent completed] Job %s finished.\nTask: %s\n\n%s%s", jobID, task, label, resultTail)
	case "failed":
		return fmt.Sprintf("[subagent failed] Job %s failed.\nTask: %s\nError: %s", jobID, task, resultTail)
	case "cancelled":
		return fmt.Sprintf("[subagent cancelled] Job %s was cancelled.\nTask: %s", jobID, task)
	default:
		return ""
	}
}

// bashNotificationTailLines is how many trailing lines of a completed async
// bash job's output are reinjected into the agent's conversation. Mirrors the
// subagent async result tail.
const bashNotificationTailLines = 50

// FormatBashNotification produces the text injected into the agent's
// conversation when an async background bash job completes. Mirrors
// FormatSubagentNotification so the CLI and serve reinjection paths stay
// symmetric. output is the job's full captured output (already capped at 50KB
// by BashJobs); it is truncated here to the trailing lines with a pointer to
// bash_status for the rest.
func FormatBashNotification(jobID, command, status, output string) string {
	command = firstLine(command)
	switch status {
	case "completed":
		tail, truncated := tailLines(output, bashNotificationTailLines)
		label := "Output:\n"
		if truncated {
			label = "Output (truncated — use bash_status for full output):\n"
		}
		if tail == "" {
			tail = "(no output)"
		}
		return fmt.Sprintf("[bash job completed] Job %s finished.\nCommand: %s\n\n%s%s", jobID, command, label, tail)
	case "failed":
		tail, truncated := tailLines(output, bashNotificationTailLines)
		label := "Output:\n"
		if truncated {
			label = "Output (truncated — use bash_status for full output):\n"
		}
		return fmt.Sprintf("[bash job failed] Job %s failed.\nCommand: %s\n%s%s", jobID, command, label, tail)
	case "cancelled":
		return fmt.Sprintf("[bash job cancelled] Job %s was cancelled.\nCommand: %s", jobID, command)
	default:
		return ""
	}
}

// firstLine returns the first line of s, capped to ~120 runes, so a multi-line
// or very long command stays a stable single-line header.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 120 {
		s = s[:120] + "…"
	}
	return s
}

func tailLines(s string, n int) (string, bool) {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s, false
	}
	return strings.Join(lines[len(lines)-n:], "\n"), true
}

// loadProjectOwner resolves the owner of a session (see
// owner.Store.FindBySession). A store
// that cannot be opened, or a codebase with no owner, yields a zero Owner: the
// feature is opt-in per project and its absence must never fail a build.
func loadProjectOwner(codebaseKey, cwd string) (owner.Owner, *owner.Store) {
	store, err := owner.Default()
	if err != nil {
		slog.Warn("owners unavailable", "error", err)
		return owner.Owner{}, nil
	}
	own, found, err := store.FindBySession(codebaseKey, cwd)
	if err != nil {
		slog.Warn("owners: cannot read the owner of this codebase", "cwd", cwd, "error", err)
		return owner.Owner{}, store
	}
	if !found {
		return owner.Owner{}, store
	}
	return own, store
}

// sessionRole is how Stop hooks see a principal session.
func sessionRole(owner bool) string {
	if owner {
		return core.SessionRoleOwner
	}
	return core.SessionRoleSession
}
