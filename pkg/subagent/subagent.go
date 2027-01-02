package subagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/agent"
	"github.com/e-aleixandre/moa/pkg/attachment"
	"github.com/e-aleixandre/moa/pkg/autotitle"
	"github.com/e-aleixandre/moa/pkg/book"
	"github.com/e-aleixandre/moa/pkg/bus"
	agentcontext "github.com/e-aleixandre/moa/pkg/context"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/extension"
	"github.com/e-aleixandre/moa/pkg/tasks"
	"github.com/e-aleixandre/moa/pkg/tool"
)

const (
	jobTTL = 30 * time.Minute

	// asyncResultTailLines is how many trailing lines of a completed async
	// subagent result are included in the notification to the parent.
	asyncResultTailLines = 50

	// defaultChildMaxTurns is the fallback per-child turn limit used when
	// Config.ChildMaxTurns is not set. Independent of the parent's own
	// MaxTurns. Was 30, which was too tight for non-trivial delegated tasks
	// (exploration + multi-file edits + build/test verification routinely
	// exceeded it, killing the subagent mid-task with no partial result).
	defaultChildMaxTurns = 100

	// defaultChildMaxRunDuration is the fallback per-child wall-clock budget
	// used when Config.ChildMaxRunDuration is not set.
	defaultChildMaxRunDuration = 10 * time.Minute

	// defaultMaxConcurrentAsync is the fallback cap on simultaneously running
	// async subagent jobs, used when Config.MaxConcurrentAsync is not set.
	defaultMaxConcurrentAsync = 5
)

// excludedTools prevents recursive subagent spawning.
// Subagents are leaf workers, not orchestrators.
var excludedTools = map[string]bool{
	"checkpoint":      true,
	"subagent":        true,
	"subagent_status": true,
	"subagent_wait":   true,
	"subagent_cancel": true,
	"subagent_steer":  true,
	"memory":          true,
	"ask_user":        true,
	// Directing the project's other sessions is the owner's own job; a child
	// only ever sees the slice of context its task carried.
	"sessions": true,
	// Writing to another owner is the owner's own conversation, never a
	// child's (the tool refuses a subagent too).
	"converse": true,
	// The history tool reads the session it is registered in, which for a
	// child would be its parent's.
	"history": true,
	// recall answers for the session it was built for: its identity and its
	// visibility rules would pass to the child.
	"recall": true,
	// read_session is authorized by the human mentions of the parent's own
	// conversation; a child that inherited the closure would inherit them.
	"read_session": true,
	// News is the parent's report to the user; a child reports to its parent.
	"notify": true,
	// Both belong to the owner's own conversation: a call goes through the
	// orchestrator's schedule and level, and undoing a dream is the owner's.
	"request_call":  true,
	"dreaming_undo": true,
}

// deferredTools are low-frequency built-in tools that leaf subagents rarely
// call. Marking them Deferrable only in the child registry moves their schemas
// behind tool_search on providers that support deferred loading, keeping the
// parent session and non-deferring providers unchanged.
var deferredTools = map[string]bool{
	"tasks":           true,
	"run_with_secret": true,
	"send_file":       true,
	"moa_docs":        true,
}

type readOnlyFilesKey struct{}

// WithReadOnlyFiles passes file-specific read capability to a child launch.
// It is deliberately context-bound rather than a subagent tool parameter: the
// model must not be able to request arbitrary paths for its child.
func WithReadOnlyFiles(ctx context.Context, files []string) context.Context {
	copy := append([]string(nil), files...)
	return context.WithValue(ctx, readOnlyFilesKey{}, copy)
}

func readOnlyFilesFromContext(ctx context.Context) []string {
	files, _ := ctx.Value(readOnlyFilesKey{}).([]string)
	return append([]string(nil), files...)
}

type Config struct {
	DefaultModel           core.Model
	CurrentModel           func() core.Model
	CurrentThinkingLevel   func() string
	CurrentPermissionCheck func() func(ctx context.Context, name string, args map[string]any) *core.ToolCallDecision
	Extensions             []extension.Extension // Extensions inherited by child agents (e.g. declarative .moa/hooks.json).
	ProviderFactory func(core.Model) (core.Provider, error)
	// ProviderCredentialAvailable optionally reports whether a provider has
	// usable credentials ready. Used to skip a cross-provider
	// subagent_default_model cleanly when ProviderFactory constructs providers
	// lazily without validating credentials upfront. nil = assume available.
	ProviderCredentialAvailable func(provider string) bool
	// CompactSummarizer optionally routes compaction summaries to the globally
	// configured model instead of the child's own. nil = the child's model.
	CompactSummarizer func(sessionModel core.Model) (core.Provider, core.Model, string)
	AgentsMD          string
	PromptBuilder     func(opts agentcontext.SystemPromptOptions) string
	ParentTools       *core.Registry
	AppCtx            context.Context
	WorkspaceRoot     string // CWD passed to system prompt builder
	SkillsIndex       string // pre-formatted skills index for system prompt
	MemoryIndex       string // pre-formatted memory index (one line per fact)
	// Sources, when set, supersedes AgentsMD/SkillsIndex/MemoryIndex: children
	// spawned after a /reload must inherit what the parent knows now, not the
	// prompt inputs captured when the session was built.
	Sources *agentcontext.Sources

	// PromptCacheKey is the PARENT's cache-routing key. Children of the same
	// session share one derived key: they reuse the same instructions+tools
	// prefix (measured: ~half of gpt-5.6-terra first requests already hit),
	// so splitting by job id would send siblings to different machines and
	// miss that prefix. Still distinct from the parent, whose tool set differs.
	// Empty = no key.
	PromptCacheKey string
	// Logger is the parent session's logger; a child adds its job id. Nil
	// uses slog.Default.
	Logger *slog.Logger
	// StreamRepairBackoff optionally overrides the waits before stream repair
	// attempts for child agents. Nil uses the agent production defaults.
	StreamRepairBackoff []time.Duration

	// BashState, when non-nil, is the per-agent persistent shell state. The
	// subagent seeds an isolated copy for the child (subshell semantics) and
	// drops it when the child finishes. nil = no shell-state isolation.
	BashState *tool.BashState

	// AttachmentScope is the PARENT session's attachment capability, handed to
	// every child agent through its own AgentConfig. It cannot be inherited from
	// the context: a child's context is derived from AppCtx, not from the tool
	// call that spawned it, so anything the parent's run installed is simply not
	// there. Children persist their sidecar transcript, so they do externalize —
	// always owned by the PARENT session ID, never the job ID: the store's GC
	// only knows main sessions, so a job-owned blob would be collected on
	// restart. nil = children work inline.
	AttachmentScope *attachment.Scope

	// HasProjectOwner is reported to the children's Stop hooks, like the
	// parent's own.
	HasProjectOwner bool

	// OnAsyncComplete is called when an async subagent finishes (completed, failed, or cancelled).
	// truncated is true when resultTail is only the last N lines of the full output.
	OnAsyncComplete func(jobID, task, status, resultTail string, truncated bool)

	// OnAsyncJobChange is called when an async job starts or finishes.
	// count is the current number of running jobs.
	OnAsyncJobChange func(count int)

	// OnChildStart is called right before a child agent (sync or async) begins
	// running, with its jobID/task/model/thinking level, whether it's async, its start
	// time (so live UIs can compute elapsed and reconcile it after a reconnect),
	// and its stable per-session creation ordinal (accentIndex) for a
	// deterministic accent color that survives reconnects.
	OnChildStart func(jobID, task, model, thinking, originToolCallID string, async bool, startedAt time.Time, accentIndex int)

	// OnChildEvent is called for each typed bus event produced by translating
	// the child's core.AgentEvent stream (via bus.TranslateAgentEvent). inner
	// is already a concrete bus.* type (e.g. bus.TextDelta), never a raw
	// core.AgentEvent — pkg/subagent imports pkg/bus directly (no import
	// cycle: pkg/bus does not import pkg/subagent), so translation happens
	// here rather than at the call site.
	OnChildEvent  func(jobID string, inner any)
	SaveChildWait func(context.Context, string, []core.AgentMessage) error

	// OnChildUsage is called each time a child closes a message (its
	// message_end), with the child's accumulated usage/cost so far (cost using
	// the CHILD's model pricing) and how full its own context window is
	// (0-100, or -1 when its model has no known window). It lets live UIs show
	// running tokens/cost/context before the terminal OnChildEnd. Same
	// aggregation as OnChildEnd, so the live value stays consistent with the
	// final total.
	OnChildUsage func(jobID string, usage *core.Usage, costUSD float64, contextPct int)

	// ChildKeepAlive returns the cache keep-alive of one child job's agent,
	// nil for none (see agent.SetKeepAlive). It lives only for that run.
	ChildKeepAlive func(jobID string) *agent.KeepAliveConfig

	// OnChildRequestFingerprint receives content-free fingerprints of the
	// final provider requests of one child job as a snapshot: count requests
	// were built, first is the first one, last the most recent (nil when it
	// could not be computed or when count is 1 and only first is known). It is
	// called once when the first request is built (count 1, last nil) and once
	// when the job ends (the final snapshot), always from the job's goroutine.
	// A crash before the end keeps only the first. resumedFrom is the job a
	// resumed child continues ("" for a fresh one). nil disables fingerprinting.
	OnChildRequestFingerprint func(jobID, resumedFrom string, count uint64, first core.RequestFingerprint, last *core.RequestFingerprint)

	// OnChildEnd is called once when a child agent (sync or async) finishes.
	// Result/Error are the terminal child outcome, not the one-time model
	// delivery claim used by subagent_wait and async notifications.
	// costUSD is the child's CUMULATIVE cost of the history it ends with, which
	// for a resumed child includes spend paid in earlier runs (and shrinks if
	// compaction replaced old messages). runCostUSD is what THIS run spent,
	// taken from the child agent's own run ledger; a ledger must add that,
	// never a difference of cumulative figures. goalActivation is the goal
	// activation of the run that launched or resumed the child (0 = none),
	// the one its spend is charged to.
	OnChildEnd func(jobID, task string, async bool, status, result, resultErr string, finishedAt time.Time, usage *core.Usage, costUSD, runCostUSD float64, goalActivation uint64)

	// Title generation is deliberately asynchronous: starting work must never
	// wait on a convenience model call. Resumed children keep their saved title.
	TitleModel   core.Model
	TitleEnabled bool
	OnChildTitle func(jobID, title string)

	// ChildMaxTurns caps the number of turns a child agent may take. 0 (or
	// negative) falls back to defaultChildMaxTurns.
	ChildMaxTurns int

	// ChildMaxRunDuration caps how long a child agent may run. 0 (or
	// negative) falls back to defaultChildMaxRunDuration.
	ChildMaxRunDuration time.Duration

	// MaxConcurrentAsync caps how many async subagent jobs may run at once.
	// 0 (or negative) falls back to defaultMaxConcurrentAsync.
	MaxConcurrentAsync int

	// AllowedModels restricts, by model ID, which models a subagent may be
	// launched with. Empty (the default) means no restriction: the allowlist
	// is opt-in and must not change behaviour for anyone who never set one.
	// It also filters what the tool advertises — a model the agent cannot use
	// must not be named in the schema or in an error, or the agent will keep
	// trying it.
	AllowedModels []string

	// CurrentDaybreak reports whether the launching session asks for the
	// Daybreak program; a child inherits it when it starts. nil = off.
	CurrentDaybreak func() bool
	// DaybreakCatalog snapshots the account's model catalog for Daybreak. nil
	// behaves as a catalog that was never loaded.
	DaybreakCatalog func() core.DaybreakAvailability

	// DefaultSubagentModel is the optional global default model spec/alias for
	// new subagents when the "model" parameter is omitted. Empty = step-down
	// from flagship or inherit parent.
	DefaultSubagentModel string

	// LoadDefaultSubagentModel reads the current global default subagent model
	// live (mirroring LoadAllowedModels), so config edits apply to already-open
	// sessions without a restart.
	LoadDefaultSubagentModel func() string

	// LoadAllowedModels reads the current global delegation policy. It keeps
	// already-open sessions subject to policy changes without recreating them.
	LoadAllowedModels func() []string

	// InheritedCompactAt is the soft compaction threshold (tokens) a child
	// should run under: the PARENT session's own threshold when it set one,
	// otherwise the global default. Resolved by the caller, which is the only
	// side that can see both. nil or 0 = compact at the child's model window.
	//
	// A child is a separate agent with its own history, so nothing reaches it
	// implicitly: without this a long delegated task would keep filling context
	// to the brim while the parent that spawned it compacts at 60%.
	InheritedCompactAt func() int

	// ContextMode is the parent's context mode (core.ContextModeCompact or
	// core.ContextModePrune), which its children run under too. "" = compact.
	ContextMode string

	// TranscriptLoader loads a persisted subagent transcript by job ID,
	// enabling the "resume" parameter to continue a finished subagent's
	// conversation instead of starting fresh. nil = resume unsupported (the
	// tool reports a clear error when resume is requested). The caller wires
	// this to its session-scoped transcript store (see pkg/serve).
	TranscriptLoader func(jobID string) (ResumedTranscript, error)

	// OutcomeLoader recovers a finished job's terminal outcome from durable
	// storage, for subagent_status to fall back on when the in-memory job is
	// gone. That happens routinely, not rarely: jobs expire after jobTTL, and
	// a synchronous child is dropped from the map the moment it delivers.
	// Without this, a context trim that elided a subagent's report would point
	// the model at a job ID that answers "unknown job ID".
	//
	// Session-scoped by construction — the caller binds it to its own store.
	// Job IDs are random identifiers, not capabilities: one session must not be
	// able to read another's children by guessing one.
	OutcomeLoader func(jobID string) (PersistedOutcome, error)
}

// PersistedOutcome is a finished subagent's verdict as recovered from disk:
// the header of its transcript, never its messages.
// runOwner is what a child inherits from the run whose tool call launched or
// resumed it.
type runOwner struct {
	budget         *agent.RunBudget
	goalActivation uint64
}

type PersistedOutcome struct {
	Task   string
	Model  string
	Status string
	Result string
	Error  string
}

// ResumedTranscript is what a TranscriptLoader hands back: the persisted
// child conversation plus the identity it ran under. Model/Thinking let a
// resume continue with the SAME model and thinking level the subagent already
// used instead of silently adopting the parent's; both are optional (empty on
// transcripts written before they were recorded, which fall back to the
// parent's settings, i.e. the historical behaviour).
type ResumedTranscript struct {
	Messages []core.AgentMessage
	Model    string
	Thinking string
	// Daybreak is whether the child ran with the Daybreak program; with its
	// recorded model it resumes in that mode.
	Daybreak bool
	// SystemPrompt is the prompt the child ran with. A resume sends it byte
	// for byte, so the child keeps its cached prefix and its signed thinking;
	// empty on transcripts saved before it was recorded, which get a new one.
	SystemPrompt string
}

// RegisterAll registers the subagent tools on reg and returns a handle onto
// the job store (for external consumers: init snapshot, tray UI, cancellation).
func RegisterAll(reg *core.Registry, cfg Config) (*Jobs, error) {
	if cfg.AppCtx == nil {
		return nil, errors.New("subagent: AppCtx is required")
	}
	jobs := newJobStore()
	jobs.onChildEvent = cfg.OnChildEvent
	for _, t := range []core.Tool{
		newSubagent(cfg, jobs),
		newSubagentStatus(jobs, cfg),
		newSubagentWait(jobs),
		newSubagentCancel(jobs),
		newSubagentSteer(jobs),
	} {
		if err := reg.Register(t); err != nil {
			return nil, fmt.Errorf("subagent: %w", err)
		}
	}
	return &Jobs{store: jobs}, nil
}

// modelParamDescription builds the "model" parameter description with the
// aliases the agent can actually use, as a JSON string literal. The list is
// generated from the model registry rather than written here, because a
// hand-kept copy drifts silently as models are added or retired — and an agent
// that reads a stale name has no way to tell.
//
// Naming the aliases is what makes the delegation land: agents write these
// names from memory ("ask Sol to review this"), and the field used to describe
// no model at all. Custom "provider/model-id" specs stay valid and are
// mentioned, so a model without an alias is still reachable — unless an
// allowlist is active, in which case only the allowed aliases are named: an
// agent that never reads an unavailable name never tries to use it.
func modelParamDescription(allowedModels []string) string {
	aliases := subagentAliases(allowedModels)
	desc := "Model to use: " + strings.Join(aliases, ", ") + "."
	if len(allowedModels) == 0 {
		// Custom specs are only worth mentioning when they can actually be
		// used: under an allowlist they are rejected, and advertising them
		// would invite a call that always fails.
		desc += " Use unique model words or \"provider/model-id\"."
	} else {
		desc += " No other model is available."
	}
	desc += " When omitted on a new subagent, uses the configured default or steps down a tier from flagship models (otherwise inherits the current model); 'resume' keeps the resumed subagent's own model."
	encoded, err := json.Marshal(desc)
	if err != nil {
		// Marshalling a plain string cannot fail; fall back to the static
		// description rather than emitting a schema that won't parse.
		return `"Model to use. When omitted on a new subagent, uses the configured default or steps down a tier from flagship models (otherwise inherits the current model); 'resume' keeps the resumed subagent's own model."`
	}
	return string(encoded)
}

func newSubagent(cfg Config, jobs *jobStore) core.Tool {
	tool := core.Tool{
		Name:        "subagent",
		Label:       "Subagent",
		Description: "Spawn a child agent with its own context for focused subtasks or background work.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"task": {"type": "string", "description": "Task for the subagent"},
				"tools": {"type": "array", "items": {"type": "string"}, "description": "Allowed tool names (omit for all)"},
				"model": {"type": "string", "description": ` + modelParamDescription(currentAllowedModels(cfg)) + `},
				"thinking": {"type": "string", "description": "off|low|medium|high|xhigh (default: parent level, or resumed job's level)"},
				"max_duration": {"type": "string", "description": "Go duration wall-clock cap (e.g. \"20m\", \"1h\"; default 10m)"},
				"resume": {"type": "string", "description": "Previous job ID to resume (reloads transcript and sends task; keeps model/thinking unless overridden). If its status shows cache cold and a large context (>60k tokens), prefer a new subagent with a short handoff unless it needs the full history"},
				"async": {"type": "boolean", "description": "Run in background and return job ID (use subagent_wait/status/cancel)"}
			},
			"required": ["task"]
		}`),
		Execute: func(ctx context.Context, params map[string]any, onUpdate func(core.Result)) (core.Result, error) {
			jobs.cleanup(jobTTL)
			if err := ctx.Err(); err != nil {
				return core.ErrorResult(err.Error()), nil
			}

			task, _ := params["task"].(string)
			if strings.TrimSpace(task) == "" {
				return core.ErrorResult("task is required"), nil
			}
			originToolCallID := core.ToolCallIDFromContext(ctx)

			childReg, errResult := buildChildRegistry(cfg.ParentTools, params, readOnlyFilesFromContext(ctx))
			if errResult != nil {
				return *errResult, nil
			}

			maxRunDuration, errResult := resolveMaxDuration(params)
			if errResult != nil {
				return *errResult, nil
			}
			// Resume is resolved FIRST: without an explicit model/thinking, a
			// resumed subagent continues with the ones it already ran under
			// (from its transcript), not the parent's.
			resumed, errResult := resolveResume(cfg, params)
			if errResult != nil {
				return *errResult, nil
			}
			seedMsgs := resumed.Messages
			resumedFrom, _ := params["resume"].(string)
			resumedFrom = strings.TrimSpace(resumedFrom)
			allowedModels := currentAllowedModels(cfg)
			isResume := resumedFrom != ""
			modelSpec, _ := params["model"].(string)
			modelSpec = strings.TrimSpace(modelSpec)
			var (
				model        core.Model
				daybreak     bool
				daybreakNote string
				provider     core.Provider
			)
			if modelSpec != "" {
				var explicitDaybreak bool
				model, explicitDaybreak, errResult = resolveModel(core.Model{}, false, params, allowedModels)
				if errResult != nil {
					return *errResult, nil
				}
				daybreak, daybreakNote = childDaybreak(cfg, model, explicitDaybreak)
			} else if isResume {
				fallback, fallbackDaybreak := defaultModel(cfg, resumed, true, allowedModels)
				var explicitDaybreak bool
				model, explicitDaybreak, errResult = resolveModel(fallback, fallbackDaybreak, params, allowedModels)
				if errResult != nil {
					return *errResult, nil
				}
				daybreak, daybreakNote = childDaybreak(cfg, model, explicitDaybreak)
			} else {
				model, daybreak, daybreakNote, provider, errResult = resolveImplicitNewModel(cfg, allowedModels)
				if errResult != nil {
					return *errResult, nil
				}
			}
			thinkingLevel, errResult := resolveThinking(model, defaultThinking(cfg, resumed, model), params)
			if errResult != nil {
				return *errResult, nil
			}
			if provider == nil {
				if cfg.ProviderFactory == nil {
					return core.ErrorResult("subagent provider factory is not configured"), nil
				}
				var err error
				provider, err = cfg.ProviderFactory(model)
				if err != nil {
					return core.ErrorResult(err.Error()), nil
				}
			}

			promptBuilder := cfg.PromptBuilder
			if promptBuilder == nil {
				promptBuilder = agentcontext.BuildSystemPrompt
			}
			agentsMD, skillsIndex, memoryIndex := cfg.AgentsMD, cfg.SkillsIndex, cfg.MemoryIndex
			if cfg.Sources != nil {
				agentsMD, skillsIndex, memoryIndex = cfg.Sources.Snapshot()
			}
			systemPrompt := resumed.SystemPrompt
			if systemPrompt == "" {
				systemPrompt = buildSystemPrompt(promptBuilder, agentsMD, childReg.Specs(), cfg.WorkspaceRoot, skillsIndex, memoryIndex)
			}
			// Captured from the launching (or resuming) run's tool call: the
			// child's context derives from AppCtx, so whatever it charges must
			// travel explicitly.
			owner := runOwner{budget: agent.RunBudgetFrom(ctx), goalActivation: bus.GoalActivationFrom(ctx)}

			if getBool(params, "async") {
				if err := ctx.Err(); err != nil {
					return core.ErrorResult(err.Error()), nil
				}
				maxConcurrent := cfg.MaxConcurrentAsync
				if maxConcurrent <= 0 {
					maxConcurrent = defaultMaxConcurrentAsync
				}
				if running := jobs.runningCount(); running >= maxConcurrent {
					return core.ErrorResult(fmt.Sprintf("too many concurrent async subagents (%d running, max %d); wait or cancel one with subagent_cancel", running, maxConcurrent)), nil
				}
				jobCtx, jobCancel := context.WithCancel(cfg.AppCtx)
				job := jobs.createWithOrigin(task, model.ID, jobCancel, originToolCallID, thinkingLevel)
				jobs.setSystemPrompt(job.id, systemPrompt)
				jobs.setDaybreak(job.id, daybreak)
				// Isolate the child's shell state: seed a copy from the parent
				// (read from the spawning ctx). Always tag the child context with
				// its job ID so every child tool execution, including async bash,
				// carries its owner. runJob drops the snapshot when it finishes.
				jobCtx = core.WithAgentID(jobCtx, job.id)
				if core.APIBackupExcluded(ctx) {
					jobCtx = core.WithoutAPIBackup(jobCtx)
				}
				if cfg.BashState != nil {
					cfg.BashState.Seed(job.id, core.AgentIDFromContext(ctx))
				}
				if cfg.OnAsyncJobChange != nil {
					cfg.OnAsyncJobChange(jobs.runningCount())
				}
				notifyChildStart(cfg, jobs, job, task, model, true)
				if len(seedMsgs) == 0 {
					go generateTitle(cfg, jobs, job.id, task)
				}
				go runJob(jobCtx, cfg, jobs, job, provider, model, thinkingLevel, maxRunDuration, systemPrompt, childReg, task, seedMsgs, nil, true, resumedFrom, owner)
				started := "Job ID: " + job.id + "\nSubagent started in background. Use subagent_wait to block, subagent_status or subagent_cancel to check or stop. You'll also be notified on completion."
				return taggedWithJob(withDaybreakNote(core.TextResult(started), daybreakNote), job.id), nil
			}

			// Sync: the child still runs in its own goroutine (unified with
			// async via runJob), so it can survive being promoted to
			// background. The parent blocks in awaitSyncResult until the
			// child finishes or is promoted. jobCtx derives from cfg.AppCtx
			// (like async) rather than from ctx, so a promoted child is not
			// tied to the parent tool call's context; a linker goroutine
			// propagates the parent's cancellation into the child only while
			// it has not been promoted.
			jobCtx, jobCancel := context.WithCancel(cfg.AppCtx)
			job := jobs.createSyncWithOrigin(task, model.ID, jobCancel, originToolCallID, thinkingLevel)
			jobs.setSystemPrompt(job.id, systemPrompt)
			jobs.setDaybreak(job.id, daybreak)
			// Isolate the child's shell state (subshell semantics): seed a
			// copy from the parent. Always tag the child ctx with the job's own
			// ID (stable across a promotion) so all child tool executions retain
			// their owner. runJob drops the
			// snapshot when it finishes.
			jobCtx = core.WithAgentID(jobCtx, job.id)
			// A run that must not be paid with the API key (woken after a
			// restart) keeps that rule in what it launches.
			if core.APIBackupExcluded(ctx) {
				jobCtx = core.WithoutAPIBackup(jobCtx)
			}
			if cfg.BashState != nil {
				cfg.BashState.Seed(job.id, core.AgentIDFromContext(ctx))
			}
			go linker(ctx, jobCancel, job)
			notifyChildStart(cfg, jobs, job, task, model, false)
			if len(seedMsgs) == 0 {
				go generateTitle(cfg, jobs, job.id, task)
			}
			go runJob(jobCtx, cfg, jobs, job, provider, model, thinkingLevel, maxRunDuration, systemPrompt, childReg, task, seedMsgs, onUpdate, true, resumedFrom, owner)
			res, err := awaitSyncResult(cfg, jobs, job, task, model)
			return withDaybreakNote(res, daybreakNote), err
		},
	}
	tool.SpecFunc = func() core.ToolSpec {
		spec := core.ToolSpec{
			Name:        tool.Name,
			Description: tool.Description,
			Parameters:  append(json.RawMessage(nil), tool.Parameters...),
		}
		var schema map[string]any
		if json.Unmarshal(spec.Parameters, &schema) == nil {
			if properties, ok := schema["properties"].(map[string]any); ok {
				if model, ok := properties["model"].(map[string]any); ok {
					var description string
					if json.Unmarshal([]byte(modelParamDescription(currentAllowedModels(cfg))), &description) == nil {
						model["description"] = description
					}
				}
			}
			if parameters, err := json.Marshal(schema); err == nil {
				spec.Parameters = parameters
			}
		}
		return spec
	}
	return tool
}

func currentAllowedModels(cfg Config) []string {
	if cfg.LoadAllowedModels != nil {
		return cfg.LoadAllowedModels()
	}
	return cfg.AllowedModels
}

func currentDefaultSubagentModel(cfg Config) string {
	if cfg.LoadDefaultSubagentModel != nil {
		return strings.TrimSpace(cfg.LoadDefaultSubagentModel())
	}
	return strings.TrimSpace(cfg.DefaultSubagentModel)
}

func generateTitle(cfg Config, jobs *jobStore, jobID, task string) {
	if !cfg.TitleEnabled || cfg.TitleModel.ID == "" || cfg.ProviderFactory == nil {
		return
	}
	title, err := autotitle.Generate(cfg.AppCtx, cfg.ProviderFactory, cfg.TitleModel,
		[]core.AgentMessage{core.WrapMessage(core.NewUserMessage(task))})
	if err != nil {
		return
	}
	jobs.setTitle(jobID, title)
	if cfg.OnChildTitle != nil {
		cfg.OnChildTitle(jobID, title)
	}
}

func newSubagentStatus(jobs *jobStore, cfg Config) core.Tool {
	return core.Tool{
		Name:        "subagent_status",
		Label:       "Subagent Status",
		Description: "Check an async subagent's status or recover a finished job's result.",
		Effect:      core.EffectReadOnly,
		Parameters: json.RawMessage(`{"type":"object","properties":{"job_id":{"type":"string","description":"Subagent job ID"}},"required":["job_id"]}`),
		Execute: func(ctx context.Context, params map[string]any, onUpdate func(core.Result)) (core.Result, error) {
			jobs.cleanup(jobTTL)
			jobID, _ := params["job_id"].(string)
			// Tagged with the job so a trimmed status still points at the job it
			// described: the placeholder reads the tag to keep the ID reachable,
			// and without it the model is told to re-run a tool whose argument it
			// can no longer see.
			if snap, ok := jobs.snapshot(jobID); ok {
				return taggedWithJob(core.TextResult(formatStatus(snap)), jobID), nil
			}
			// Live memory is not the whole truth: jobs expire after jobTTL and
			// a synchronous child is dropped as soon as it delivers, so a job
			// ID the model legitimately holds — from a trimmed report, from a
			// conversation resumed hours later — is routinely absent here while
			// its transcript is still on disk.
			if text, ok := persistedStatus(cfg, jobID); ok {
				return taggedWithJob(core.TextResult(text), jobID), nil
			}
			return core.ErrorResult("unknown job ID: " + jobID), nil
		},
	}
}

// persistedStatus renders a finished job's outcome from its stored transcript.
// Reports ok=false when there is no loader, the ID is not this session's, or
// the sidecar is unreadable — the caller then answers "unknown job ID", which
// is the truthful answer for a session that never ran it.
func persistedStatus(cfg Config, jobID string) (string, bool) {
	if cfg.OutcomeLoader == nil || strings.TrimSpace(jobID) == "" {
		return "", false
	}
	outcome, err := cfg.OutcomeLoader(strings.TrimSpace(jobID))
	if err != nil || outcome.Status == "" {
		return "", false
	}

	var sb strings.Builder
	switch outcome.Status {
	case statusCompleted:
		sb.WriteString("Status: completed (recovered from the stored transcript)")
		if outcome.Task != "" {
			sb.WriteString("\nTask: ")
			sb.WriteString(outcome.Task)
		}
		sb.WriteString("\n\nResult:\n")
		sb.WriteString(outcome.Result)
	case statusFailed:
		sb.WriteString("Status: failed (recovered from the stored transcript)\nError: ")
		sb.WriteString(outcome.Error)
	case statusCancelled:
		sb.WriteString("Status: cancelled (recovered from the stored transcript)")
	default:
		// A transcript still marked running was left behind by a crash or a
		// restart: nothing is executing it, and saying "running" would have
		// the parent wait for a result that will never arrive.
		sb.WriteString("Status: interrupted — this job is not active; its transcript was left unfinished and can be resumed with the subagent tool's resume parameter.")
		if outcome.Task != "" {
			sb.WriteString("\nTask: ")
			sb.WriteString(outcome.Task)
		}
	}
	return sb.String(), true
}

// subagentWaitMaxTimeout caps an explicit timeout so a huge value can't
// overflow time.Duration into a negative "wait forever" sentinel.
const subagentWaitMaxTimeout = 24 * time.Hour

func newSubagentWait(jobs *jobStore) core.Tool {
	return core.Tool{
		Name:        "subagent_wait",
		Label:       "Subagent Wait",
		Description: "Block until an async subagent finishes and return its result (use instead of polling subagent_status).",
		Effect:      core.EffectReadOnly,
		Parameters: json.RawMessage(`{"type":"object","properties":{"job_id":{"type":"string","description":"Subagent job ID"},"timeout":{"type":"integer","description":"Max wait seconds (default 600; returns status on timeout)"}},"required":["job_id"]}`),
		Execute: func(ctx context.Context, params map[string]any, onUpdate func(core.Result)) (core.Result, error) {
			jobs.cleanup(jobTTL)
			jobID, _ := params["job_id"].(string)
			timeout := subagentWaitTimeout(params)
			snap, delivered, err := jobs.wait(ctx, jobID, timeout)
			if err != nil {
				if errors.Is(context.Cause(ctx), core.ErrWaitInterruptedBySteer) {
					return core.TextResult("Wait interrupted by a new message; the subagent is still running."), nil
				}
				if errors.Is(err, ErrUnknownJob) {
					return core.ErrorResult("unknown job ID: " + jobID), nil
				}
				return core.ErrorResult("subagent_wait cancelled"), nil
			}
			if snap.Status == statusRunning || snap.Status == statusCancelling {
				return taggedWithJob(core.TextResult(formatStatus(snap)+"\n\n(still running after timeout; call subagent_wait again to keep waiting, or subagent_cancel to stop it)"), jobID), nil
			}
			if !delivered {
				// The async completion notification already delivered this
				// subagent's full result to the conversation; don't repeat it.
				// "Above" may since have been elided by a trim, so the job tag has
				// to travel with this too: it is what lets the placeholder send the
				// model to subagent_status rather than to a result that is gone.
				return taggedWithJob(core.TextResult(fmt.Sprintf("Subagent %s already finished (status: %s); its result was delivered above.", snap.ID, snap.Status)), jobID), nil
			}
			return taggedWithJob(core.TextResult(formatStatus(snap)), jobID), nil
		},
	}
}

func subagentWaitTimeout(params map[string]any) time.Duration {
	secs := 600
	switch v := params["timeout"].(type) {
	case float64:
		secs = int(v)
	case int:
		secs = v
	}
	if secs <= 0 {
		return 0
	}
	if time.Duration(secs) > subagentWaitMaxTimeout/time.Second {
		return subagentWaitMaxTimeout
	}
	return time.Duration(secs) * time.Second
}

func newSubagentCancel(jobs *jobStore) core.Tool {
	return core.Tool{
		Name:        "subagent_cancel",
		Label:       "Subagent Cancel",
		Description: "Cancel a running async subagent job.",
		Parameters: json.RawMessage(`{"type":"object","properties":{"job_id":{"type":"string","description":"Subagent job ID"}},"required":["job_id"]}`),
		Execute: func(ctx context.Context, params map[string]any, onUpdate func(core.Result)) (core.Result, error) {
			jobs.cleanup(jobTTL)
			jobID, _ := params["job_id"].(string)
			j, snap, requested := jobs.requestCancel(jobID)
			if j == nil {
				return core.ErrorResult("unknown job ID: " + jobID), nil
			}
			if !requested {
				return core.TextResult("Job already " + snap.Status), nil
			}

			j.cancel()

			select {
			case <-j.done:
				final, ok := jobs.snapshot(jobID)
				if !ok {
					return core.TextResult("Job cancelled"), nil
				}
				switch final.Status {
				case statusCancelled:
					return core.TextResult("Job cancelled"), nil
				case statusCompleted:
					return core.TextResult("Job already completed"), nil
				case statusFailed:
					return core.TextResult("Job failed before cancellation completed"), nil
				default:
					return core.TextResult("Cancellation requested"), nil
				}
			case <-time.After(5 * time.Second):
				return core.TextResult("Cancellation requested"), nil
			case <-ctx.Done():
				return core.ErrorResult(ctx.Err().Error()), nil
			}
		},
	}
}

// newSubagentSteer lets a parent redirect a child that is already running,
// instead of the all-or-nothing choice between waiting for a job it can see
// going the wrong way and cancelling it to start over. The message is queued
// and the child picks it up between steps, exactly like a steer typed from the
// UI — so a correction reaches the child without discarding the work it has
// already done.
//
// It is deliberately non-blocking: it reports that the message was queued, not
// that the child has read it. Whether it acted on it is visible in the child's
// own transcript (and through subagent_status / subagent_wait).
func newSubagentSteer(jobs *jobStore) core.Tool {
	return core.Tool{
		Name:  "subagent_steer",
		Label: "Subagent Steer",
		Description: "Queue a message for a RUNNING subagent (correction, extra instructions, or answer) between steps without discarding its work.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"job_id": {"type": "string", "description": "Subagent job ID"},
				"message": {"type": "string", "description": "Explicit instructions (subagent cannot see this conversation)"},
				"redirect": {"type": "boolean", "description": "Default false (read after current step); true only if current work is wrong (withdraws pending tool calls; reads first)"}
			},
			"required": ["job_id", "message"]
		}`),
		Execute: func(ctx context.Context, params map[string]any, onUpdate func(core.Result)) (core.Result, error) {
			jobs.cleanup(jobTTL)
			jobID, _ := params["job_id"].(string)
			message, _ := params["message"].(string)
			if strings.TrimSpace(message) == "" {
				return core.ErrorResult("message is required"), nil
			}
			redirect := params["redirect"] == true
			accepted, status := jobs.steerJob(jobID, message, redirect)
			if accepted {
				if redirect {
					return core.TextResult("Message queued for " + jobID + "; its pending steps are withdrawn and it reads this first."), nil
				}
				return core.TextResult("Message queued for " + jobID + "; it will be read after its current step."), nil
			}
			switch status {
			case "":
				return core.ErrorResult("unknown job ID: " + jobID), nil
			case statusRunning:
				// Running, yet it refused: it is between its last step and its
				// terminal state, or its queue is full.
				return core.ErrorResult("the subagent did not accept the message (it is finishing, or its queue is full)"), nil
			default:
				// A finished job is the common mistake, and its status is a more
				// useful answer than a bare failure: the parent can then read the
				// result instead of steering into the void.
				return core.ErrorResult("job is " + status + ", not running: nothing to steer"), nil
			}
		},
	}
}

// linker propagates parentCtx's cancellation into jobCancel, but only while
// the job has not been promoted (or already finished). Once promoted, the
// child is deliberately decoupled from the parent's context so it survives
// the parent tool call returning.
//
// The re-check after parentCtx.Done() is essential: when the parent tool call
// returns right after a promotion, its ctx is cancelled AND j.promoted is
// closed at nearly the same time. A plain select would pick a ready case
// pseudo-randomly and could call jobCancel() on an already-promoted (or
// already-finished) child, killing it. So on parentCtx.Done() we cancel only
// if the job is still neither promoted nor done.
func linker(parentCtx context.Context, jobCancel context.CancelFunc, j *job) {
	select {
	case <-j.promoted:
		return
	case <-j.done:
		return
	case <-parentCtx.Done():
		if j.isPromoted() {
			return
		}
		select {
		case <-j.done:
			return
		default:
			jobCancel()
		}
	}
}

// taggedWithJob records on the tool result which subagent the call spawned.
// The tool call ID is the provider's, so once the live job is gone this
// annotation is the only thing tying a card in the parent's transcript to a
// persisted subagent transcript — which is what lets a reopened conversation
// still open the subagent it launched.
func taggedWithJob(r core.Result, jobID string) core.Result {
	if r.Custom == nil {
		r.Custom = make(map[string]any, 1)
	}
	r.Custom["subagent_job_id"] = jobID
	return r
}

// awaitSyncResult is syncResult plus the job tag every subagent result carries.
func awaitSyncResult(cfg Config, jobs *jobStore, j *job, task string, model core.Model) (core.Result, error) {
	result, err := syncResult(cfg, jobs, j, task, model)
	return taggedWithJob(result, j.id), err
}

// syncResult blocks until j finishes or is promoted to background,
// deciding which happened by consulting j.isPromoted() — never by which
// channel of the select fired, since Go's select picks pseudo-randomly among
// ready cases and both may be ready in a promote-vs-finish race. This
// guarantees the result is delivered exactly once, via a single lane:
// promoted → async (OnAsyncComplete, from runJob's defer); not promoted →
// this function's return value.
func syncResult(cfg Config, jobs *jobStore, j *job, task string, model core.Model) (core.Result, error) {
	select {
	case <-j.done:
	case <-j.promoted:
	}

	if j.isPromoted() {
		if cfg.OnChildStart != nil {
			var startedAt time.Time
			var accentIndex int
			var thinking string
			var originToolCallID string
			if snap, ok := jobs.snapshot(j.id); ok {
				startedAt = snap.StartedAt
				accentIndex = snap.AccentIndex
				thinking = snap.Thinking
				originToolCallID = snap.OriginToolCallID
			}
			cfg.OnChildStart(j.id, task, model.ID, thinking, originToolCallID, true, startedAt, accentIndex)
		}
		if cfg.OnAsyncJobChange != nil {
			cfg.OnAsyncJobChange(jobs.runningCount())
		}
		return core.TextResult("Job ID: " + j.id + "\nSubagent promoted to background (notified on completion; use subagent_wait or subagent_status)."), nil
	}

	snap, ok := jobs.snapshot(j.id)
	jobs.delete(j.id)
	if !ok {
		return core.ErrorResult("subagent job disappeared"), nil
	}
	switch snap.Status {
	case statusCompleted:
		return core.TextResult(snap.Result), nil
	case statusFailed:
		return core.ErrorResult(snap.Error), nil
	case statusCancelled:
		return core.ErrorResult("cancelled"), nil
	default:
		return core.ErrorResult("subagent finished in unexpected state: " + snap.Status), nil
	}
}

// runJob runs a child agent to completion, tracking its progress/result on
// jobs and notifying cfg's callbacks. Used for both async jobs (onUpdate ==
// nil) and sync jobs (onUpdate delivers streamed output back to the parent's
// blocking tool call) — the job's isSync() flag (checked per-event, since a
// sync job may be promoted to async mid-run) decides how each streamed event
// is forwarded, so there is a single subscription with no resubscription and
// therefore no risk of losing or duplicating events across a promotion.
func runJob(jobCtx context.Context, cfg Config, jobs *jobStore, j *job, provider core.Provider, model core.Model, thinkingLevel string, maxRunDuration time.Duration, systemPrompt string, childReg *core.Registry, task string, seedMsgs []core.AgentMessage, onUpdate func(core.Result), startNotified bool, resumedFrom string, owner runOwner) {
	defer j.cancel()
	defer close(j.done)
	var finalMsgs []core.AgentMessage
	// The run's own spend, read from the agent's synchronous ledger once the
	// run returns (never from event subscribers, which may lag behind).
	var runCost float64
	if cfg.BashState != nil {
		defer cfg.BashState.Drop(j.id)
	}
	defer func() {
		// Only notify the async lanes if the job is (now) async — either it
		// started async, or it was promoted while running. A sync job that
		// finished without being promoted delivers its result via the
		// parent's return value in awaitSyncResult instead, and must not
		// also fire these callbacks (single delivery lane).
		if !j.isSync() {
			// The terminal transition selected the waiter-vs-completion owner
			// under j.mu; consume that async claim before close(j.done).
			// UI/count callbacks still fire below when a waiter owns the result.
			if j.claimAsyncCompletion() && cfg.OnAsyncComplete != nil {
				snap, ok := jobs.snapshot(j.id)
				if ok {
					// A failed job carries its message in Error, not Result, so
					// deliver whichever is populated — otherwise a failure
					// (e.g. a timeout, with its actionable text + partial) would
					// surface as an empty notification.
					payload := snap.Result
					if snap.Status == statusFailed {
						payload = snap.Error
					}
					tail, wasTruncated := tailLinesWithFlag(payload, asyncResultTailLines)
					cfg.OnAsyncComplete(snap.ID, snap.Task, snap.Status, tail, wasTruncated)
				}
			}
			if cfg.OnAsyncJobChange != nil {
				cfg.OnAsyncJobChange(jobs.runningCount())
			}
		}
		if cfg.OnChildEnd != nil {
			snap, ok := jobs.snapshot(j.id)
			status := statusFailed
			result := ""
			resultErr := ""
			finishedAt := time.Time{}
			async := !j.isSync()
			if ok {
				status = snap.Status
				result = snap.Result
				resultErr = snap.Error
				finishedAt = snap.FinishedAt
				async = !snap.Sync
			}
			cfg.OnChildEnd(j.id, task, async, status, result, resultErr, finishedAt, childUsage(finalMsgs), childCost(model, finalMsgs), runCost, owner.goalActivation)
		}
	}()

	child, finishFingerprints, err := newChildAgent(cfg, provider, model, thinkingLevel, maxRunDuration, systemPrompt, childReg, j.id, resumedFrom, owner.budget)
	if err != nil {
		jobs.setFailed(j.id, err.Error())
		return
	}
	if finishFingerprints != nil {
		// Registered after the terminal defer above, so the final audit
		// snapshot lands before OnChildEnd, async notifications and close(done).
		defer finishFingerprints()
	}
	if cfg.ChildKeepAlive != nil {
		if keepAlive := cfg.ChildKeepAlive(j.id); keepAlive != nil {
			watchChildKeepAlive(jobs, j.id, keepAlive)
			child.SetKeepAlive(keepAlive)
			defer child.SetKeepAlive(nil)
		}
	}
	j.mu.Lock()
	daybreak := j.daybreak
	j.mu.Unlock()
	child.SetDaybreak(daybreak)
	jobs.setChildAgent(j.id, child)
	if cfg.SaveChildWait != nil {
		child.SetProviderWaitSave(func(ctx context.Context) error {
			msgs := child.Messages()
			jobs.setMessages(j.id, msgs)
			return cfg.SaveChildWait(ctx, j.id, msgs)
		})
	}
	unsub := child.Subscribe(func(e core.AgentEvent) {
		if j.isSync() {
			forwardSyncEvent(e, onUpdate)
		} else {
			forwardAsyncEvent(jobs, j.id, e)
		}
		// The delegated task is announced from the point it reaches the
		// child's history (SendWithCustomAnnounced). Record it on the job
		// BEFORE the event leaves for the clients, so a transcript fetched
		// the instant that event arrives already contains it: the live event
		// and the REST snapshot may overlap — clients dedup by msg_id — but
		// they can never both miss the message.
		if e.Type == core.AgentEventUserMessage {
			jobs.setMessages(j.id, child.Messages())
		}
		// Same ordering for a call that ends ahead of its batch.
		if e.Type == core.AgentEventToolExecEnd {
			jobs.endTool(j.id, bus.EndedLiveToolCall(e))
		}
		forwardChildEvent(cfg, j.id, e)
		if e.Type == core.AgentEventMessageEnd {
			msgs := child.Messages()
			jobs.setMessages(j.id, msgs)
			// Record and emit running usage/cost so live UIs can show
			// accumulated tokens/cost before the terminal OnChildEnd. Same
			// aggregation as OnChildEnd, keeping the live value consistent
			// with the final total.
			usage, cost := childUsage(msgs), childCost(model, msgs)
			ctxPct := childContextPercent(msgs, child.Model(), child.CompactionEpoch())
			jobs.setUsage(j.id, usage, cost, ctxPct)
			recordChildCache(jobs, j.id, msgs, child.CompactionEpoch())
			if cfg.OnChildUsage != nil {
				cfg.OnChildUsage(j.id, usage, cost, ctxPct)
			}
		}
	})
	defer unsub()

	if !startNotified {
		notifyChildStart(cfg, jobs, j, task, model, !j.isSync())
	}

	msgs, err := runChild(jobCtx, child, task, seedMsgs)
	runCost = child.RunCost()
	finalMsgs = msgs
	jobs.setMessages(j.id, msgs)
	jobs.setUsage(j.id, childUsage(msgs), childCost(model, msgs), childContextPercent(msgs, child.Model(), child.CompactionEpoch()))
	recordChildCache(jobs, j.id, msgs, child.CompactionEpoch())
	if err != nil {
		// Classify from authoritative signals, not the returned error's chain
		// (a provider may wrap a context error while the context is still live).
		// jobCtx.Err() is the authoritative "was THIS job cancelled" signal —
		// subagent_cancel and an AppCtx shutdown both cancel jobCtx. Check it
		// first so a genuine cancel wins even if a deadline also tripped in the
		// same unwind.
		if jobCtx.Err() == context.Canceled {
			jobs.setCancelled(j.id)
			return
		}
		if errors.Is(err, agent.ErrBudgetExceeded) {
			// Like the turn limit: a guardrail of the run that launched it, with
			// the transcript intact for a resume under a new run's budget.
			jobs.setFailed(j.id, budgetLimitMessage(partialOutput(msgs), j.id, cfg.TranscriptLoader != nil))
			return
		}
		if errors.Is(err, agent.ErrMaxTurnsExceeded) {
			// Same recovery as a timeout: the child hit a guardrail rather than
			// failing, and its transcript is intact. Without this the parent got
			// a bare "max turns exceeded" and always restarted from zero.
			jobs.setFailed(j.id, turnLimitMessage(partialOutput(msgs), j.id, cfg.TranscriptLoader != nil))
			return
		}
		if child.TimedOut() {
			// The child exhausted its own MaxRunDuration budget (not an
			// inherited parent deadline — child.TimedOut() already excludes
			// that). Surface an actionable message instead of the cryptic
			// "stream: context deadline exceeded", and keep whatever it produced
			// before the deadline so the work isn't lost.
			_, effective := resolveChildGuardrails(cfg, maxRunDuration)
			jobs.setFailed(j.id, timeoutMessage(effective, partialOutput(msgs), j.id, cfg.TranscriptLoader != nil))
			return
		}
		// A transcript containing a replayable message is the only local signal
		// that resume will not immediately fail. In the usual case it includes
		// the original delegated task even when the provider failed before
		// producing output.
		jobs.setFailed(j.id, failureMessage(err.Error(), partialOutput(msgs), j.id, !errors.Is(err, core.ErrProviderWaitNotSaved) && canResumeFailure(cfg, j.id, msgs)))
		return
	}
	jobs.setCompleted(j.id, core.ExtractFinalAssistantText(msgs))
}

// notifyChildStart publishes the durable job identity before the spawning tool
// can return. This makes an async launch an immediately-live Dock entry rather
// than a transient terminal-looking tool result if the parent reaches its tool
// end before the child goroutine gets scheduled.
func notifyChildStart(cfg Config, jobs *jobStore, j *job, task string, model core.Model, async bool) {
	if cfg.OnChildStart == nil {
		return
	}
	var startedAt time.Time
	var accentIndex int
	var thinking string
	var originToolCallID string
	if snap, ok := jobs.snapshot(j.id); ok {
		startedAt = snap.StartedAt
		accentIndex = snap.AccentIndex
		thinking = snap.Thinking
		originToolCallID = snap.OriginToolCallID
	}
	cfg.OnChildStart(j.id, task, model.ID, thinking, originToolCallID, async, startedAt, accentIndex)
}

// timeoutMessage builds the actionable text shown when a subagent exhausts its
// wall-clock budget: any real partial output the child produced, followed by the
// effective duration that tripped and a suggested larger max_duration. The
// actionable guidance goes LAST so it survives tail-truncation on the async
// notification path (which keeps the final lines).
func timeoutMessage(effective time.Duration, partial, jobID string, canResume bool) string {
	// The child's transcript survives the deadline, so the cheapest recovery is
	// to continue it rather than redo it. Say so explicitly: measured over real
	// sessions, only 1 of 304 failed subagents was ever resumed, because this
	// message only ever suggested re-running from scratch.
	var guidance string
	if canResume && jobID != "" {
		guidance = fmt.Sprintf("subagent timed out after %s (its max run duration). Its work so far is saved: resume it with resume=%q and a larger max_duration (e.g. %q) to continue where it stopped, instead of starting over. Re-run from scratch only if the partial work is unusable.", effective, jobID, formatDurationArg(suggestLongerDuration(effective)))
	} else {
		guidance = fmt.Sprintf("subagent timed out after %s (its max run duration). Re-run with a larger max_duration (e.g. %q) for long tasks, or split the task into smaller steps.", effective, formatDurationArg(suggestLongerDuration(effective)))
	}
	if partial != "" {
		return "Partial output before the timeout:\n" + partial + "\n\n" + guidance
	}
	return guidance
}

// turnLimitMessage is the counterpart of timeoutMessage for a child that
// exhausted its turn budget. The budget exists to stop a runaway child, so the
// guidance must not simply invite raising it: resuming continues the same work
// with a fresh budget, and a child that made no progress should be split up
// rather than given more rope.
func turnLimitMessage(partial, jobID string, canResume bool) string {
	guidance := "subagent stopped after using up its turn budget."
	if canResume && jobID != "" {
		guidance += fmt.Sprintf(" Its work so far is saved: resume it with resume=%q to continue with a fresh budget.", jobID)
	}
	guidance += " If it was not converging, split the task into smaller steps instead of retrying it whole."
	if partial != "" {
		return "Partial output before the turn limit:\n" + partial + "\n\n" + guidance
	}
	return guidance
}

// budgetLimitMessage is turnLimitMessage for a child stopped by the budget of
// the run that launched it: the run's spend, its children's included, reached
// its limit. A resume runs under the budget of the run that asks for it.
func budgetLimitMessage(partial, jobID string, canResume bool) string {
	guidance := "subagent stopped: the run that launched it used up its budget."
	if canResume && jobID != "" {
		guidance += fmt.Sprintf(" Its work so far is saved: resume it with resume=%q in a later run to continue.", jobID)
	}
	if partial != "" {
		return "Partial output before the budget ran out:\n" + partial + "\n\n" + guidance
	}
	return guidance
}

// failureMessage preserves the underlying failure while making the saved child
// transcript actionable. Guidance is last so it survives tail-truncation on
// async notifications.
func failureMessage(cause, partial, jobID string, canResume bool) string {
	message := "subagent failed: " + cause
	if partial != "" {
		message += "\n\nPartial output before the failure:\n" + partial
	}
	if canResume && jobID != "" {
		message += fmt.Sprintf("\n\nIts work so far is saved: resume it with resume=%q to continue where it stopped, instead of starting over. Re-run from scratch only if the partial work is unusable.", jobID)
	}
	return message
}

func canResumeFailure(cfg Config, jobID string, msgs []core.AgentMessage) bool {
	return cfg.TranscriptLoader != nil && jobID != "" && len(sanitizeResumeTranscript(msgs)) > 0
}

// partialOutput returns the child's real partial assistant text, excluding the
// synthetic "(run timed out)" marker the agent inserts when the deadline trips
// before any reply — that marker is a status note, not model output. Despite
// its origin, this applies equally to every failed child run.
func partialOutput(msgs []core.AgentMessage) string {
	partial := core.ExtractFinalAssistantText(msgs)
	if partial == agent.MarkerRunTimedOut {
		return ""
	}
	return partial
}

// formatDurationArg renders a whole-minute duration the way the max_duration
// arg expects (a Go duration string): "20m", "1h", "1h30m" rather than Go's
// default "20m0s" / "1h0m0s". Assumes d is a whole number of minutes (what
// suggestLongerDuration produces).
func formatDurationArg(d time.Duration) string {
	mins := int(d / time.Minute)
	h, m := mins/60, mins%60
	switch {
	case h > 0 && m > 0:
		return fmt.Sprintf("%dh%dm", h, m)
	case h > 0:
		return fmt.Sprintf("%dh", h)
	default:
		return fmt.Sprintf("%dm", m)
	}
}

// suggestLongerDuration proposes a bigger max_duration to retry a timed-out
// subagent with: double the exhausted budget, rounded UP to a whole minute so
// the suggestion is never smaller than the real double, with a 1m floor. Guards
// against overflow for absurdly large budgets by capping instead of wrapping.
func suggestLongerDuration(d time.Duration) time.Duration {
	if d <= 0 {
		return time.Minute
	}
	// Double the budget, but never wrap: cap at MaxInt64 for astronomical inputs.
	doubled := time.Duration(math.MaxInt64)
	if d <= math.MaxInt64/2 {
		doubled = d * 2
	}
	return roundUpToMinute(doubled)
}

// roundUpToMinute rounds d up to the next whole minute, with a 1m floor, without
// overflowing: if rounding up would wrap past MaxInt64, it rounds DOWN to the
// current whole minute instead (still positive and a valid Go duration).
func roundUpToMinute(d time.Duration) time.Duration {
	if d < time.Minute {
		return time.Minute
	}
	r := d % time.Minute
	if r == 0 {
		return d
	}
	if d > math.MaxInt64-(time.Minute-r) {
		return d - r // rounding up would overflow; round down to a whole minute
	}
	return d + (time.Minute - r)
}

// forwardChildEvent translates a child's core.AgentEvent into typed bus
// event(s) (via bus.TranslateAgentEvent, the same translation used for the
// main session) and forwards each to cfg.OnChildEvent, namespaced by jobID.
// taskStore is always nil here: subagent children have no task list of their
// own to diff against.
func forwardChildEvent(cfg Config, jobID string, e core.AgentEvent) {
	if cfg.OnChildEvent == nil {
		return
	}
	for _, inner := range bus.TranslateAgentEvent(jobID, 0, e) {
		cfg.OnChildEvent(jobID, inner)
	}
}

// childUsage sums Usage across a child's assistant messages.
func childUsage(msgs []core.AgentMessage) *core.Usage {
	var total core.Usage
	found := false
	for _, m := range msgs {
		if m.Role == "assistant" && m.Usage != nil {
			found = true
			total.Input += m.Usage.Input
			total.Output += m.Usage.Output
			total.CacheRead += m.Usage.CacheRead
			total.CacheWrite += m.Usage.CacheWrite
			total.CacheWrite1h += m.Usage.CacheWrite1h
			total.TotalTokens += m.Usage.TotalTokens
		}
	}
	if !found {
		return nil
	}
	return &total
}

// childContextPercent measures how full the CHILD's own context window is,
// 0-100, or -1 when its model carries no window to measure against. Same
// arithmetic as the parent's GetContextUsage handler (pkg/bus/handlers.go),
// against the child's transcript, the child's model and the child's compaction
// epoch — a child is a separate agent, so the parent's reading describes
// nothing about it.
func childContextPercent(msgs []core.AgentMessage, model core.Model, epoch int) int {
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Role != "assistant" || m.RequestedModel == "" {
			continue
		}
		spec := m.RequestedModel
		if m.Provider != "" {
			spec = m.Provider + "/" + spec
		}
		served, ok := core.ResolveModel(spec)
		if !ok {
			return -1
		}
		model = served
		break
	}
	if model.MaxInput <= 0 {
		return -1
	}
	est := core.EstimateContextTokens(msgs, "", nil, epoch)
	pct := (est.Tokens * 100) / model.MaxInput
	if pct > 100 {
		pct = 100
	}
	return pct
}

func recordChildCache(jobs *jobStore, id string, msgs []core.AgentMessage, epoch int) {
	tokens, expires := childCache(msgs, epoch)
	jobs.setCache(id, tokens, expires)
}

// watchChildKeepAlive lets the job's cache expiry follow the child's own
// keep-alive pings, which refresh the cache without adding a message.
func watchChildKeepAlive(jobs *jobStore, id string, cfg *agent.KeepAliveConfig) {
	inner := cfg.OnEvent
	cfg.OnEvent = func(e agent.KeepAliveEvent) {
		if e.Kind == agent.KeepAlivePing {
			jobs.touchCache(id, e.Model.Provider, e.Model.ID, e.At)
		}
		if inner != nil {
			inner(e)
		}
	}
}

// childCache is the child's context size in tokens and when its prompt cache
// goes cold: its last request plus the provider's window. A child runs on the
// provider's default (5-minute) retention. The expiry is zero when no request
// is dated or the provider has no known window, so nothing is claimed.
func childCache(msgs []core.AgentMessage, epoch int) (int, time.Time) {
	tokens := core.EstimateContextTokens(msgs, "", nil, epoch).Tokens
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Role == "assistant" && m.Timestamp > 0 && m.Provider != "" {
			return tokens, core.CacheExpiry(m.Provider, m.Model, false, time.Unix(m.Timestamp, 0))
		}
	}
	return tokens, time.Time{}
}

// childCost computes the USD cost of a child's usage using the CHILD's model
// pricing (which may differ from the parent's).
func childCost(model core.Model, msgs []core.AgentMessage) float64 {
	var cost float64
	for _, m := range msgs {
		if m.Role == "assistant" && m.Usage != nil {
			if amount, ok := m.Custom["request_cost_usd"].(float64); ok {
				cost += amount
			} else {
				served := model
				if m.RequestedModel != "" {
					if resolved, ok := core.ResolveModel(m.Provider + "/" + m.RequestedModel); ok {
						served = resolved
					}
				}
				if served.Pricing != nil {
					cost += served.Pricing.Cost(*m.Usage)
				}
			}
		}
	}
	return cost
}

// resolveChildGuardrails applies defaults for the child's own turn/duration
// limits, independent of the parent's guardrails. There is no $ limit here:
// children never get a MaxBudget of their own and spend from the launching
// run's budget instead (see newChildAgent). A positive perCallDuration overrides
// the configured/default wall-clock budget (from the tool's max_duration arg).
func resolveChildGuardrails(cfg Config, perCallDuration time.Duration) (maxTurns int, maxRunDuration time.Duration) {
	maxTurns = cfg.ChildMaxTurns
	if maxTurns <= 0 {
		maxTurns = defaultChildMaxTurns
	}
	switch {
	case perCallDuration > 0:
		maxRunDuration = perCallDuration
	case cfg.ChildMaxRunDuration > 0:
		maxRunDuration = cfg.ChildMaxRunDuration
	default:
		maxRunDuration = defaultChildMaxRunDuration
	}
	return maxTurns, maxRunDuration
}

func newChildAgent(cfg Config, provider core.Provider, model core.Model, thinkingLevel string, maxRunDuration time.Duration, systemPrompt string, childReg *core.Registry, jobID, resumedFrom string, parentBudget *agent.RunBudget) (*agent.Agent, func(), error) {
	maxTurns, runDuration := resolveChildGuardrails(cfg, maxRunDuration)
	// thinkingLevel is already the model's effort (resolveThinking mapped the
	// selector position once); mapping it again would raise Sol/Astra a notch.
	effectiveThinking := thinkingLevel
	var onFingerprint func(core.RequestFingerprintFunc)
	var finish func()
	if sink := cfg.OnChildRequestFingerprint; sink != nil {
		tracker := &childRequestFingerprints{emit: func(count uint64, first core.RequestFingerprint, last *core.RequestFingerprint) {
			sink(jobID, resumedFrom, count, first, last)
		}}
		onFingerprint = tracker.observe
		finish = tracker.finish
	}
	child, err := agent.New(agent.AgentConfig{
		OnRequestFingerprint: onFingerprint,
		Provider:             provider,
		Model:                model,
		SystemPrompt:         systemPrompt,
		ThinkingLevel:        effectiveThinking,
		PromptCacheKey:       core.SubagentPromptCacheKey(cfg.PromptCacheKey),
		Logger:               childLogger(cfg.Logger, jobID),
		StreamRepairBackoff:  cfg.StreamRepairBackoff,
		Tools:                childReg,
		MaxTurns:             maxTurns,
		MaxRunDuration:       runDuration,
		PauseQuotaBudget:     true,
		SessionRole:          core.SessionRoleSubagent,
		HasProjectOwner:      cfg.HasProjectOwner,
		// Explicitly passed, never inherited: the child's context derives from
		// cfg.AppCtx (see the jobCtx derivations in the subagent tool), not from
		// the parent's tool call, so the capability must travel through the
		// child's own config or the child silently falls back to inline.
		AttachmentScope: cfg.AttachmentScope,
		// No MaxBudget of its own: the child charges, and is stopped by, the
		// budget of the run that launched or resumed it. A child whose model
		// has no pricing charges nothing but still stops when the rest of the
		// run exhausts it.
		ParentBudget: parentBudget,
		PermissionCheck: func(ctx context.Context, name string, args map[string]any) *core.ToolCallDecision {
			if fn := currentPermissionCheck(cfg); fn != nil {
				return fn(ctx, name, args)
			}
			return nil
		},
		// With a turn budget as high as defaultChildMaxTurns, a child on a long
		// task can realistically hit the context window before exhausting turns,
		// so compaction runs with the same defaults as the main session — and
		// with the threshold inherited from it, read at spawn time so a child
		// launched after the parent moved its limit uses the current value.
		//
		// Trimming, on the other hand, is off for children in v1: a child
		// persists only its projected messages in a sidecar, with no tree and
		// no entries, so it has nowhere to record a watermark. It would elide,
		// and a resumed child would hand the model a different conversation
		// with no record of why. The parent still trims the reports its
		// children send back to it.
		Compaction: childCompactionSettings(resolveChildCompactAt(cfg), cfg.ContextMode),
		// Children summarize with the same model as the main session: the
		// setting is global, and a child's compaction is a summary too.
		CompactSummarizer: cfg.CompactSummarizer,
		Extensions:        cfg.Extensions,
	})
	if err != nil {
		return nil, nil, err
	}
	return child, finish, nil
}

// childLogger names the child in its agent's logs, under the parent session.
func childLogger(parent *slog.Logger, jobID string) *slog.Logger {
	if parent == nil {
		parent = slog.Default()
	}
	return parent.With("subagent", jobID)
}

// childCompactionSettings are the session defaults with context trimming
// disabled (see newChildAgent), in the parent's context mode. A pruning child
// keeps only its projection, like a compacted one keeps only its summary.
func childCompactionSettings(compactAt int, contextMode string) *core.CompactionSettings {
	settings := core.CompactionWithDefault(compactAt)
	settings.TrimDisabled = true
	settings.Prune = contextMode == core.ContextModePrune
	return settings
}

// resolveChildCompactAt reads the threshold a child should inherit. It is
// carried as the settings' DEFAULT rather than as the child's own CompactAt so
// the child behaves like a session that never chose one: the value is inherited,
// not a choice the child made, and nothing in the child can be read back as a
// per-session setting the user configured.
func resolveChildCompactAt(cfg Config) int {
	if cfg.InheritedCompactAt == nil {
		return 0
	}
	return cfg.InheritedCompactAt()
}

func buildChildRegistry(parent *core.Registry, params map[string]any, readOnlyFiles ...[]string) (*core.Registry, *core.Result) {
	if parent == nil {
		res := core.ErrorResult("subagent parent tools are not configured")
		return nil, &res
	}

	allowed := make(map[string]core.Tool)
	for _, t := range parent.All() {
		if excludedTools[t.Name] {
			continue
		}
		allowed[t.Name] = t
	}

	var files []string
	if len(readOnlyFiles) > 0 {
		files = append([]string(nil), readOnlyFiles[0]...)
	}
	readTool := allowed["read"]
	if len(files) > 0 && readTool.Name != "" {
		allowed["read"] = snapshotReadTool(readTool, files)
	}
	// A child of the project owner reads the book but never writes it: the
	// book is the owner's own record, and a child only ever sees the slice of
	// context its task carried.
	if bookTool, ok := allowed[book.ToolName]; ok {
		if readOnly, downgraded := book.ReadOnlyVariant(bookTool); downgraded {
			allowed[book.ToolName] = readOnly
		}
	}

	// Nor does a child speak for the owner: it does not get to send tasks to
	// other owners (the tool refuses it too, whatever the schema says).
	if tasksTool, ok := allowed["tasks"]; ok {
		if plain, downgraded := tasks.ChildVariant(tasksTool); downgraded {
			allowed["tasks"] = plain
		}
	}

	// Defer low-frequency built-ins on the child copy only, after any variant
	// downgrade so Deferrable is preserved. The parent registry is untouched.
	for name := range deferredTools {
		if t, ok := allowed[name]; ok {
			t.Deferrable = true
			allowed[name] = t
		}
	}

	reg := core.NewRegistry()
	selected, ok := params["tools"]
	if !ok {
		for _, t := range allowed {
			core.RegisterOrLog(reg, t)
		}
		return reg, nil
	}

	arr, ok := selected.([]any)
	if !ok {
		res := core.ErrorResult("tools must be an array of strings")
		return nil, &res
	}
	if len(arr) == 0 {
		res := core.ErrorResult("tools array cannot be empty")
		return nil, &res
	}

	seen := make(map[string]bool)
	for _, item := range arr {
		name, ok := item.(string)
		if !ok {
			res := core.ErrorResult("tools must be an array of strings")
			return nil, &res
		}
		// Normalize: the model may use Claude Code casing ("Read", "Bash")
		// but the registry uses lowercase ("read", "bash").
		name = strings.ToLower(name)
		if seen[name] {
			continue
		}
		t, ok := allowed[name]
		if !ok {
			// Silently skip excluded tools (subagent, subagent_status, etc.)
			// — the model naturally includes them since it sees them in its
			// own toolset, but children can't use them.
			if excludedTools[name] {
				continue
			}
			// tool_search is not inherited: the child's own loop provides it
			// for the MCP tools it receives.
			if name == core.ToolSearchName {
				continue
			}
			res := core.ErrorResult("unknown tool: " + name)
			return nil, &res
		}
		seen[name] = true
		core.RegisterOrLog(reg, t)
	}
	return reg, nil
}

// snapshotReadTool grants a child read access to exactly the existing files
// named by a parent snapshot. Every other request remains subject to the
// inherited read tool and its parent policy.
func snapshotReadTool(inherited core.Tool, files []string) core.Tool {
	privateReads := make(map[string]core.Tool)
	for _, path := range files {
		canonical, ok := canonicalExistingPath(path)
		if !ok {
			continue
		}
		dir := filepath.Dir(canonical)
		privateReads[canonical] = tool.NewRead(tool.ToolConfig{
			WorkspaceRoot: dir,
			PathPolicy:    tool.NewPathPolicy(dir, nil, false),
		})
	}
	if len(privateReads) == 0 {
		return inherited
	}

	wrapped := inherited
	wrapped.Execute = func(ctx context.Context, params map[string]any, onUpdate func(core.Result)) (core.Result, error) {
		path, _ := params["path"].(string)
		if canonical, ok := canonicalExistingPath(path); ok {
			if read, granted := privateReads[canonical]; granted {
				copy := make(map[string]any, len(params))
				for key, value := range params {
					copy[key] = value
				}
				copy["path"] = canonical
				return read.Execute(ctx, copy, onUpdate)
			}
		}
		return inherited.Execute(ctx, params, onUpdate)
	}
	return wrapped
}

// canonicalExistingPath resolves every symlink in a path and accepts only an
// existing regular file. The snapshot is created before this capability is
// handed off, so rejecting a path that disappears or cannot be resolved never
// turns an ancestor directory into a broader grant.
func canonicalExistingPath(path string) (string, bool) {
	if strings.TrimSpace(path) == "" {
		return "", false
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	canonical, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", false
	}
	info, err := os.Stat(canonical)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return filepath.Clean(canonical), true
}

// resolveModel picks the child's model. allowedModels is the opt-in allowlist
// of model IDs; empty means unrestricted.
//
// The allowlist governs the model the CALL asks for, not the implicit default:
// inheriting the parent's (or a resumed child's) model is not a delegation
// choice the agent makes, and refusing it would leave the tool unusable on a
// session whose own model the owner never allowlisted.
//
// The returned bool reports whether the spec itself asks for Daybreak
// ("daybreak" or the retired alias, which mean GPT-6 Sol with the program).
func resolveModel(defaultModel core.Model, defaultDaybreak bool, params map[string]any, allowedModels []string) (core.Model, bool, *core.Result) {
	modelSpec, _ := params["model"].(string)
	if strings.TrimSpace(modelSpec) == "" {
		if core.IsAgentProvider(defaultModel.Provider) {
			res := core.ErrorResult(modelErrorMessage("", fmt.Sprintf("model %q runs as a session of its own, not as a subagent", defaultModel.ID), allowedModels))
			return core.Model{}, false, &res
		}
		return defaultModel, defaultDaybreak, nil
	}
	model, daybreak, ok := core.ResolveModelDaybreak(modelSpec)
	if core.IsAgentProvider(model.Provider) {
		res := core.ErrorResult(modelErrorMessage(modelSpec, fmt.Sprintf("model %q runs as a session of its own, not as a subagent", modelSpec), allowedModels))
		return core.Model{}, false, &res
	}
	if ok {
		if !core.IsModelAllowedFor(model, daybreak, allowedModels) {
			res := core.ErrorResult(modelErrorMessage(modelSpec, fmt.Sprintf("model %q is not available for subagents", modelSpec), allowedModels))
			return core.Model{}, false, &res
		}
		return model, daybreak, nil
	}
	// Report ambiguous or unknown words before handling an explicit, unregistered
	// provider/model-id. Only the latter is usable without catalog metadata.
	if err := core.ValidateModelSpec(modelSpec); err != nil {
		res := core.ErrorResult(modelErrorMessage(modelSpec, err.Error(), allowedModels))
		return core.Model{}, false, &res
	}
	if len(allowedModels) > 0 || model.Provider == "" {
		res := core.ErrorResult(modelErrorMessage(modelSpec, fmt.Sprintf("model %q is not available for subagents", modelSpec), allowedModels))
		return core.Model{}, false, &res
	}
	return model, false, nil
}

// childDaybreak decides whether a child launches with the Daybreak program:
// when its spec asks for it or its parent has it on at launch. Daybreak is an
// OpenAI program, so another provider's child runs standard without comment.
// An OpenAI model the known catalog rules out runs standard as asked, and the
// returned note says so to the agent that launched it.
func childDaybreak(cfg Config, model core.Model, explicit bool) (bool, string) {
	return childDaybreakFrom(cfg, cfg.DaybreakCatalog, model, explicit)
}

func childDaybreakFrom(cfg Config, catalog func() core.DaybreakAvailability, model core.Model, explicit bool) (bool, string) {
	want := explicit || (cfg.CurrentDaybreak != nil && cfg.CurrentDaybreak())
	if !want || model.Provider != "openai" {
		return false, ""
	}
	var availability core.DaybreakAvailability
	if catalog != nil {
		availability = catalog()
	}
	if availability.Rejects(model) {
		name := model.Name
		if name == "" {
			name = model.ID
		}
		return false, "Daybreak not applied: " + name + " doesn't support it"
	}
	return true, ""
}

// withDaybreakNote appends the one-line Daybreak note to a launch result.
func withDaybreakNote(res core.Result, note string) core.Result {
	if note == "" {
		return res
	}
	res.Content = append(res.Content, core.TextContent("\n"+note))
	return res
}

// subagentAliases is the aliases a subagent may be launched with: an ACP
// agent's model runs as a session of its own, so it is never offered.
func subagentAliases(allowedModels []string) []string {
	var aliases []string
	for _, a := range core.AllowedModelAliases(allowedModels) {
		if m, ok := core.ResolveModel(a); ok && core.IsAgentProvider(m.Provider) {
			continue
		}
		aliases = append(aliases, a)
	}
	// A configured endpoint may have no short aliases at all. Give the
	// caller its exact route rather than an empty "Available models" list.
	if len(allowedModels) > 0 {
		for _, e := range core.ListModels() {
			if e.Alias == "" && !core.IsAgentProvider(e.Model.Provider) && core.IsModelAllowed(e.Model, allowedModels) {
				aliases = append(aliases, e.Spec())
			}
		}
	}
	return aliases
}

// modelErrorMessage turns a rejected model spec into one that teaches the
// right name. The agent that wrote the wrong name is the one that reads this,
// and it can retry immediately — so naming the likely alias, and the valid
// ones, is what turns a dead end into a corrected call. Under an allowlist
// both the suggestion and the list are drawn from the allowed models only:
// teaching a name that would be refused next turn is worse than teaching none.
func modelErrorMessage(spec, reason string, allowedModels []string) string {
	aliases := subagentAliases(allowedModels)
	msg := reason
	if suggestion := core.SuggestAliasFrom(spec, aliases); suggestion != "" {
		msg += fmt.Sprintf(" — did you mean %q?", suggestion)
	}
	msg += "\nAvailable models: " + strings.Join(aliases, ", ") + "."
	if len(allowedModels) == 0 {
		msg += " Use unique model words or \"provider/model-id\"."
	}
	return msg
}

func resolveThinking(model core.Model, defaultThinking string, params map[string]any) (string, *core.Result) {
	thinking, _ := params["thinking"].(string)
	if strings.TrimSpace(thinking) == "" {
		thinking = defaultThinking
	}
	effective, err := core.EffectiveThinkingLevel(model, thinking)
	if err == nil {
		return effective, nil
	}
	res := core.ErrorResult("invalid thinking level: " + thinking)
	return "", &res
}

// resolveMaxDuration parses the optional "max_duration" arg (a Go duration
// string). Returns 0 when absent (meaning "use the configured/default budget").
func resolveMaxDuration(params map[string]any) (time.Duration, *core.Result) {
	spec, _ := params["max_duration"].(string)
	if strings.TrimSpace(spec) == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(strings.TrimSpace(spec))
	if err != nil {
		res := core.ErrorResult("invalid max_duration (use a Go duration like \"20m\" or \"1h\"): " + err.Error())
		return 0, &res
	}
	if d <= 0 {
		res := core.ErrorResult("max_duration must be positive")
		return 0, &res
	}
	return d, nil
}

type modelCandidate struct {
	model        core.Model
	daybreak     bool
	daybreakNote string
}

// implicitNewModelCandidates returns the ordered fallback chain for a NEW
// subagent whose call omitted "model":
//  1. configured subagent_default_model (if it resolves in the catalog and
//     passes allowedModels)
//  2. flagship step-down from the model catalog (core.SubagentStepDown, if it
//     passes allowedModels)
//  3. the parent model itself
func implicitNewModelCandidates(cfg Config, allowedModels []string) []modelCandidate {
	parent := currentModel(cfg)
	var (
		availability  core.DaybreakAvailability
		catalogLoaded bool
	)
	getCatalog := func() core.DaybreakAvailability {
		if !catalogLoaded && cfg.DaybreakCatalog != nil {
			availability = cfg.DaybreakCatalog()
			catalogLoaded = true
		}
		return availability
	}
	var out []modelCandidate
	add := func(m core.Model, daybreak bool, note string) {
		for _, existing := range out {
			if existing.model.Provider == m.Provider && existing.model.ID == m.ID && existing.daybreak == daybreak {
				return
			}
		}
		out = append(out, modelCandidate{model: m, daybreak: daybreak, daybreakNote: note})
	}
	if spec := currentDefaultSubagentModel(cfg); spec != "" {
		if m, explicitDaybreak, ok := core.ResolveModelDaybreak(spec); ok && !core.IsAgentProvider(m.Provider) {
			effectiveDaybreak, note := childDaybreakFrom(cfg, getCatalog, m, explicitDaybreak)
			if effectiveDaybreak && cfg.DaybreakCatalog != nil && !getCatalog().Sendable(m) {
				effectiveDaybreak = false
			}
			if core.IsModelAllowedFor(m, effectiveDaybreak, allowedModels) &&
				(cfg.ProviderCredentialAvailable == nil || m.Provider == parent.Provider || cfg.ProviderCredentialAvailable(m.Provider)) {
				add(m, effectiveDaybreak, note)
			}
		}
	}
	if stepped, ok := core.SubagentStepDown(parent); ok && core.IsModelAllowedFor(stepped, false, allowedModels) {
		db, note := childDaybreakFrom(cfg, getCatalog, stepped, false)
		add(stepped, db, note)
	}
	db, note := childDaybreakFrom(cfg, getCatalog, parent, false)
	add(parent, db, note)
	return out
}

// resolveImplicitNewModel picks the first usable candidate for a new subagent
// that omitted "model". When ProviderFactory is configured, a candidate whose
// provider is unavailable/unauthenticated falls through cleanly to the next
// candidate instead of failing the launch.
func resolveImplicitNewModel(cfg Config, allowedModels []string) (core.Model, bool, string, core.Provider, *core.Result) {
	candidates := implicitNewModelCandidates(cfg, allowedModels)
	if cfg.ProviderFactory == nil {
		c := candidates[0]
		m, _, errRes := resolveModel(c.model, c.daybreak, nil, allowedModels)
		return m, c.daybreak, c.daybreakNote, nil, errRes
	}
	for i, c := range candidates {
		last := i == len(candidates)-1
		if core.IsAgentProvider(c.model.Provider) {
			if !last {
				continue
			}
			m, _, errRes := resolveModel(c.model, c.daybreak, nil, allowedModels)
			return m, c.daybreak, c.daybreakNote, nil, errRes
		}
		p, err := cfg.ProviderFactory(c.model)
		if err == nil {
			return c.model, c.daybreak, c.daybreakNote, p, nil
		}
		if last {
			res := core.ErrorResult(err.Error())
			return core.Model{}, false, "", nil, &res
		}
	}
	res := core.ErrorResult("no subagent model available")
	return core.Model{}, false, "", nil, &res
}

// defaultModel is the model a subagent gets when the call carries no explicit
// "model". A resumed subagent continues with the model recorded in its
// transcript (falling back to the parent model if absent/unresolvable, never
// stepping down). A new subagent prefers subagent_default_model, then a
// flagship step-down, then the parent's current model.
//
// A resumed child that ran with Daybreak, or was recorded under the retired
// Daybreak alias, continues with it, which the returned bool reports.
func defaultModel(cfg Config, resumed ResumedTranscript, isResume bool, allowedModels []string) (core.Model, bool) {
	parent := currentModel(cfg)
	if isResume {
		spec := strings.TrimSpace(resumed.Model)
		if spec == "" {
			return parent, false
		}
		model, daybreak, ok := core.ResolveModelDaybreak(spec)
		if ok || model.Provider != "" {
			return model, daybreak || resumed.Daybreak
		}
		return parent, false
	}
	c := implicitNewModelCandidates(cfg, allowedModels)[0]
	return c.model, c.daybreak
}

// defaultThinking mirrors defaultModel for the thinking level: the resumed
// transcript's level wins over the parent's, unless it is absent or no longer
// valid for the model the child will actually run under (an unusable stored
// level must not break the resume). Both sources hold an effort of the model
// that produced it, so it goes back to a selector position before the caller
// maps it onto the child's model.
func defaultThinking(cfg Config, resumed ResumedTranscript, model core.Model) string {
	parent := fallbackThinkingPosition(model, core.ThinkingPosition(currentModel(cfg), currentThinkingLevel(cfg)))
	level := strings.TrimSpace(resumed.Thinking)
	if level == "" {
		return parent
	}
	source := model
	if stored, ok := core.ResolveModel(strings.TrimSpace(resumed.Model)); ok {
		source = stored
	}
	level = core.ThinkingPosition(source, level)
	if _, err := core.EffectiveThinkingLevel(model, level); err != nil {
		return parent
	}
	return level
}

// fallbackThinkingPosition returns level if model accepts it, or steps
// downward to the nearest supported lower position (falling back to the lowest
// supported position if none below is valid) so inheriting a parent's thinking
// level onto another model never silently raises effort.
func fallbackThinkingPosition(model core.Model, level string) string {
	ordered := []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}
	norm := strings.ToLower(strings.TrimSpace(level))
	idx := -1
	for i, l := range ordered {
		if l == norm {
			idx = i
			break
		}
	}
	if levels := core.CustomThinking(model); levels != nil {
		if len(levels) == 0 {
			return "off"
		}
		if idx >= 0 {
			for i := idx; i >= 0; i-- {
				for _, supported := range levels {
					if supported == ordered[i] {
						return supported
					}
				}
			}
		}
		return levels[0]
	}
	if _, err := core.EffectiveThinkingLevel(model, level); err == nil {
		return level
	}
	if idx > 0 {
		for i := idx - 1; i >= 0; i-- {
			if _, err := core.EffectiveThinkingLevel(model, ordered[i]); err == nil {
				return ordered[i]
			}
		}
	}
	for _, cand := range ordered {
		if _, err := core.EffectiveThinkingLevel(model, cand); err == nil {
			return cand
		}
	}
	return "low"
}

// resolveResume loads a prior subagent's transcript when the "resume" arg is
// set, returning the messages to seed the child with plus the model/thinking it
// ran under. Returns a zero value (no seed) when resume is absent. Errors are
// surfaced as tool results so the model gets a clear message (unknown job ID,
// resume unsupported, etc.).
func resolveResume(cfg Config, params map[string]any) (ResumedTranscript, *core.Result) {
	jobID, _ := params["resume"].(string)
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return ResumedTranscript{}, nil
	}
	if cfg.TranscriptLoader == nil {
		res := core.ErrorResult("resume is not supported in this environment")
		return ResumedTranscript{}, &res
	}
	t, err := cfg.TranscriptLoader(jobID)
	if err != nil {
		res := core.ErrorResult("cannot resume subagent " + jobID + ": " + err.Error())
		return ResumedTranscript{}, &res
	}
	if len(t.Messages) == 0 {
		res := core.ErrorResult("cannot resume subagent " + jobID + ": transcript is empty")
		return ResumedTranscript{}, &res
	}
	clean := sanitizeResumeTranscript(t.Messages)
	if len(clean) == 0 {
		res := core.ErrorResult("cannot resume subagent " + jobID + ": transcript has no replayable messages")
		return ResumedTranscript{}, &res
	}
	t.Messages = clean
	return t, nil
}

// sanitizeResumeTranscript makes a persisted transcript safe to replay before a
// new user message is appended (LoadMessages + Send). It:
//   - keeps thinking blocks of completed turns untouched: provider
//     compatibility of thinking is decided by the normal agent loop and
//     converter, exactly as for the parent session;
//   - strips thinking blocks (signed, redacted or not) from the end of the
//     last assistant message — a turn cut off by max_tokens while thinking
//     leaves a shape Anthropic rejects ("final block cannot be thinking");
//   - drops assistant messages with no content at all, including one left
//     empty by that stripping;
//   - trims a trailing assistant turn whose tool_call(s) never received their
//     tool_result — a transcript cut off mid-turn (the exact failure mode of a
//     timed-out subagent) would otherwise send an orphaned tool_call followed by
//     a user message, which providers reject.
//
// Returns a new outer slice; content slices are rebuilt only for the messages
// it modifies, and no shared slice is mutated in place, so the input transcript
// is left untouched.
func sanitizeResumeTranscript(msgs []core.AgentMessage) []core.AgentMessage {
	lastAssistant := -1
	for i, m := range msgs {
		if m.Role == "assistant" {
			lastAssistant = i
		}
	}
	out := make([]core.AgentMessage, 0, len(msgs))
	for i, m := range msgs {
		if i == lastAssistant {
			end := len(m.Content)
			for end > 0 && m.Content[end-1].Type == "thinking" {
				end--
			}
			if end < len(m.Content) {
				m.Content = append([]core.Content(nil), m.Content[:end]...)
			}
		}
		if m.Role != "assistant" {
			out = append(out, m)
			continue
		}
		// Drop a truly empty assistant message — an empty assistant turn is an
		// invalid payload.
		if len(m.Content) == 0 {
			continue
		}
		out = append(out, m)
	}

	// Trim trailing turns until every tool_call has a matching tool_result. We
	// collect the result IDs first, then drop any trailing assistant message
	// that contains an unmatched tool_call (along with anything after it).
	resultIDs := make(map[string]bool)
	for _, m := range out {
		if m.Role == "tool_result" && m.ToolCallID != "" {
			resultIDs[m.ToolCallID] = true
		}
	}
	cut := len(out)
	for i := len(out) - 1; i >= 0; i-- {
		m := out[i]
		orphan := false
		if m.Role == "assistant" {
			for _, c := range m.Content {
				if c.Type == "tool_call" && !resultIDs[c.ToolCallID] {
					orphan = true
					break
				}
			}
		}
		if orphan {
			cut = i // drop this assistant turn and everything after it
			continue
		}
		// Stop at the first turn from the end that is fully satisfied. A
		// compaction_summary is such a boundary: compaction replaces the turns
		// it summarised, so tool_calls before it can no longer be matched and
		// walking further back would discard the whole history.
		if m.Role == "assistant" || m.Role == "compaction_summary" {
			break
		}
	}
	out = out[:cut]

	// A replayable conversation must begin with a user message (a leading
	// tool_result or assistant is an invalid payload, and providers reject a
	// history that doesn't start with user). Drop any leading non-user messages
	// — e.g. a transcript that was itself persisted mid-conversation. A
	// compaction_summary also opens a valid replay: the agent loop converts it
	// into a user turn before the request is built, so a child that compacted
	// mid-run resumes from its summary the way the parent already does.
	start := 0
	for start < len(out) && out[start].Role != "user" && out[start].Role != "compaction_summary" {
		start++
	}
	return out[start:]
}

// runChild starts a child agent's loop, either fresh (Run) or continuing a
// resumed transcript (LoadMessages + Send). Resume replays the persisted
// history and sends task as the next user message.
func runChild(ctx context.Context, child *agent.Agent, task string, seedMsgs []core.AgentMessage) ([]core.AgentMessage, error) {
	// The parent task is a real user-role message in the child transcript, but
	// its source is distinct from a user steering the child through the UI.
	// Persist the provenance so every resumed task can be rendered accurately.
	custom := map[string]any{"source": "subagent_parent"}
	// The child is told its limits ahead of the task, so it plans the task to
	// fit them; the loop reminds it as they run low.
	if notice, ok := child.RunBudgetNotice(); ok {
		seedMsgs = append(seedMsgs[:len(seedMsgs):len(seedMsgs)], notice)
	}
	if len(seedMsgs) > 0 {
		if err := child.LoadMessages(seedMsgs); err != nil {
			return nil, err
		}
	}
	// Announce it. The task is the child's opening turn and its live UI
	// representation, so a client watching from before the first message_end
	// must learn about it from the run itself — not from a future reconnect
	// snapshot. A fresh child has empty state, so Send auto-initializes it
	// exactly as Run would; one path covers create and resume alike.
	return child.SendWithCustomAnnounced(ctx, task, custom)
}

func buildSystemPrompt(promptBuilder func(agentcontext.SystemPromptOptions) string, agentsMD string, specs []core.ToolSpec, cwd, skillsIndex, memoryIndex string) string {
	const preamble = "You are a focused subagent. Complete the delegated task thoroughly and report your findings concisely. Route clarifications to the parent: if missing information affects correctness, scope or authorization, stop and report the blocker instead of guessing.\n\n"
	return preamble + promptBuilder(agentcontext.SystemPromptOptions{
		AgentsMD:    agentsMD,
		Tools:       specs,
		CWD:         cwd,
		SkillsIndex: skillsIndex,
		MemoryIndex: memoryIndex,
	})
}

func forwardSyncEvent(e core.AgentEvent, onUpdate func(core.Result)) {
	if onUpdate == nil {
		return
	}
	switch e.Type {
	case core.AgentEventToolExecStart:
		onUpdate(core.TextResult("\n[subagent] Running " + e.ToolName + ": " + tool.SummarizeArgs(e.Args) + "\n"))
	case core.AgentEventToolExecEnd:
		prefix := "✓"
		if e.IsError {
			prefix = "✗"
		}
		onUpdate(core.TextResult("\n[subagent] " + prefix + " " + e.ToolName + "\n"))
	case core.AgentEventMessageUpdate:
		if e.AssistantEvent == nil {
			return
		}
		if e.AssistantEvent.Type == core.ProviderEventTextDelta && e.AssistantEvent.Delta != "" {
			onUpdate(core.TextResult(e.AssistantEvent.Delta))
		}
	}
}

func forwardAsyncEvent(jobs *jobStore, jobID string, e core.AgentEvent) {
	switch e.Type {
	case core.AgentEventToolExecStart:
		jobs.addProgress(jobID, e.ToolName+": "+tool.SummarizeArgs(e.Args))
	case core.AgentEventToolExecEnd:
		status := "✓"
		if e.IsError {
			status = "✗"
		}
		jobs.addProgress(jobID, status+" "+e.ToolName)
	}
}

func formatStatus(snap jobSnapshot) string {
	return formatStatusAt(snap, time.Now())
}

func formatStatusAt(snap jobSnapshot, now time.Time) string {
	var sb strings.Builder
	sb.WriteString("Status: ")
	sb.WriteString(snap.Status)

	switch snap.Status {
	case statusRunning, statusCancelling:
		sb.WriteString("\nTask: ")
		sb.WriteString(snap.Task)
		sb.WriteString("\nModel: ")
		sb.WriteString(snap.Model)
		if line, ok := formatUsageLine(snap); ok {
			sb.WriteString("\n")
			sb.WriteString(line)
		}
		writeContextLine(&sb, snap, now)
		if len(snap.Progress) > 0 {
			sb.WriteString("\nRecent activity:")
			for _, line := range snap.Progress {
				sb.WriteString("\n- ")
				sb.WriteString(line)
			}
		}
	case statusCompleted:
		if line, ok := formatUsageLine(snap); ok {
			sb.WriteString("\n")
			sb.WriteString(line)
		}
		writeContextLine(&sb, snap, now)
		sb.WriteString("\n\nResult:\n")
		sb.WriteString(snap.Result)
	case statusFailed:
		sb.WriteString("\nError: ")
		sb.WriteString(snap.Error)
		writeContextLine(&sb, snap, now)
	}

	return sb.String()
}

// writeContextLine adds "Context: ~Nk ctx · cache warm|cold" when known, so
// the parent can weigh resuming the child against a fresh one with a handoff.
func writeContextLine(sb *strings.Builder, snap jobSnapshot, now time.Time) {
	if note := core.ContextNote("", snap.ContextTokens, core.CacheWarmth(snap.CacheExpiresAt, now)); note != "" {
		sb.WriteString("\nContext: ")
		sb.WriteString(note)
	}
}

// formatUsageLine renders "Tokens: <in>/<out>  Cost: $X.XXXX" for a job
// snapshot that has usage recorded. Returns ok=false when there is nothing
// to show (no usage captured yet).
func formatUsageLine(snap jobSnapshot) (string, bool) {
	if snap.Usage == nil {
		return "", false
	}
	return fmt.Sprintf("Tokens: %d/%d  Cost: $%.4f", snap.Usage.Input, snap.Usage.Output, snap.CostUSD), true
}

func currentModel(cfg Config) core.Model {
	if cfg.CurrentModel != nil {
		return cfg.CurrentModel()
	}
	return cfg.DefaultModel
}

func currentThinkingLevel(cfg Config) string {
	if cfg.CurrentThinkingLevel != nil {
		return cfg.CurrentThinkingLevel()
	}
	return "medium"
}

func currentPermissionCheck(cfg Config) func(context.Context, string, map[string]any) *core.ToolCallDecision {
	if cfg.CurrentPermissionCheck != nil {
		return cfg.CurrentPermissionCheck()
	}
	return nil
}

// tailLinesWithFlag returns the last n lines and whether truncation occurred.
func tailLinesWithFlag(s string, n int) (string, bool) {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s, false
	}
	return strings.Join(lines[len(lines)-n:], "\n"), true
}

func getBool(params map[string]any, key string) bool {
	v, ok := params[key]
	if !ok {
		return false
	}
	b, ok := v.(bool)
	return ok && b
}
