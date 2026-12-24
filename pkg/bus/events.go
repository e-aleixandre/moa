// Package bus provides a typed event bus for decoupling the agent and serve layers.
//
// Events are fire-and-forget (async fan-out to subscribers).
// Commands are synchronous request→response (one handler per type).
// Queries are synchronous read-only requests (one handler per type).
//
// Top-level event/command/query payloads must be non-nil value structs.
// Nested fields may contain pointers, slices, and maps — subscribers must
// treat all payloads as read-only (no mutation after publish).
package bus

import (
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/secretaction"
)

// ---------------------------------------------------------------------------
// Agent lifecycle
// ---------------------------------------------------------------------------

// AgentStarted is published when the agent loop begins.
type AgentStarted struct {
	SessionID string
	RunGen    uint64
}

type ProviderExecutionChanged struct {
	SessionID string
	RunGen    uint64
	State     core.ProviderExecution
}

// AgentEnded is published when the agent loop finishes normally.
type AgentEnded struct {
	SessionID string
	RunGen    uint64
	Messages  []core.AgentMessage
}

// AgentError is published when the agent loop exits with an error.
type AgentError struct {
	SessionID string
	RunGen    uint64
	Err       error
}

// HandoffReady carries an ephemeral handoff brief to the frontend that owns
// session creation. It is never persisted in the source session.
type HandoffReady struct {
	SessionID string
	Prompt    string
	ModelSpec string
	Thinking  string
}

// ---------------------------------------------------------------------------
// Turn lifecycle
// ---------------------------------------------------------------------------

// TurnStarted is published at the start of each agent turn (LLM call).
type TurnStarted struct {
	SessionID string
	RunGen    uint64
}

// TurnEnded is published at the end of each agent turn.
type TurnEnded struct {
	SessionID string
	RunGen    uint64
}

// ---------------------------------------------------------------------------
// Message streaming
// ---------------------------------------------------------------------------

// MessageStarted is published when a new assistant message begins streaming.
type MessageStarted struct {
	SessionID string
	RunGen    uint64
	Message   core.AgentMessage
}

// TextDelta is published for each text chunk streamed from the model.
type TextDelta struct {
	SessionID string
	RunGen    uint64
	Delta     string
}

// ThinkingDelta is published for each thinking/reasoning chunk from the model.
type ThinkingDelta struct {
	SessionID string
	RunGen    uint64
	Delta     string
}

// MessageEnded is published when an assistant message finishes streaming.
type MessageEnded struct {
	SessionID string
	RunGen    uint64
	Message   core.AgentMessage
	FullText  string
}

// ---------------------------------------------------------------------------
// Tool call streaming (LLM generating tool arguments)
// ---------------------------------------------------------------------------

// ToolCallStreaming is published when the LLM starts generating a tool call.
// The tool block should appear in the UI immediately.
type ToolCallStreaming struct {
	SessionID  string
	RunGen     uint64
	ToolCallID string
	ToolName   string
}

// ToolCallDelta is published with incrementally-parsed tool call arguments.
// High-frequency event — treated as lossy (same as TextDelta/ThinkingDelta).
type ToolCallDelta struct {
	SessionID  string
	RunGen     uint64
	ToolCallID string
	Args       map[string]any // partially-parsed, monotonically non-regressing
}

// ---------------------------------------------------------------------------
// Tool execution
// ---------------------------------------------------------------------------

// ToolExecStarted is published when a tool call begins execution.
type ToolExecStarted struct {
	SessionID  string
	RunGen     uint64
	ToolCallID string
	ToolName   string
	Args       map[string]any
}

// ToolExecUpdate is published for streaming tool output.
type ToolExecUpdate struct {
	SessionID  string
	RunGen     uint64
	ToolCallID string
	Delta      string
}

// ToolExecEnded is published when a tool call finishes.
type ToolExecEnded struct {
	Reaction   *core.Reaction
	SessionID  string
	RunGen     uint64
	ToolCallID string
	ToolName   string
	Result     string
	// Images are the stored-image references the tool returned to the model.
	// Display only: never the bytes, which stay in the attachment store.
	Images   []core.Content
	IsError  bool
	Rejected bool
	// AskResponder is who answered an ask_user, when the result records it.
	AskResponder *askuser.Responder
	// OpenQuestionID is set on the acknowledgement of an asynchronous ask_user:
	// the question is posted, not answered.
	OpenQuestionID string
	// PatchFiles is an apply_patch's per-file diff record (display only; the
	// model never sees it). Opaque here: the tool defines its shape.
	PatchFiles any
	// CallRequest is the request_call outcome record (id, outcome, reason), so
	// the live row can show its block without a reload.
	CallRequest any
}

// ---------------------------------------------------------------------------
// Compaction
// ---------------------------------------------------------------------------

// CompactionStarted is published when context compaction begins.
type CompactionStarted struct {
	SessionID string
	RunGen    uint64
}

// CompactionEnded is published when context compaction finishes.
type CompactionEnded struct {
	SessionID string
	RunGen    uint64
	Payload   *core.CompactionPayload
	// Marker is the display projection which TreeSyncer persists as the
	// compaction entry. Its MsgID is therefore also the durable entry ID.
	Marker            *core.AgentMessage
	Err               error
	CostIncludedInRun bool // true when this payload's usage is already included in RunEnded.Cost
	// Background marks the completion of a background compaction (JobID).
	// Its boundary was committed before this event, its usage was settled by
	// CompactionUsage, and it never clears the foreground compacting flag.
	Background bool
	JobID      uint64
}

// BackgroundCompactionChanged is published at each transition of the
// session's background compaction. Session-level: it survives run ends and is
// never filtered by run generation.
type BackgroundCompactionChanged struct {
	SessionID string
	State     core.BackgroundCompactionState
}

// CompactionUsage is the known usage of one background summary call, at the
// rates of the model that wrote it. Published once per call, whether or not
// its result was adopted.
type CompactionUsage struct {
	SessionID string
	JobID     uint64
	Usage     core.Usage
	Pricing   *core.Pricing
	// GoalActivation is the goal activation the job was started under, 0 when
	// none was active.
	GoalActivation uint64
}

// KeepAliveUsage is what one cache keep-alive ping of the session's agent,
// or of one of its subagents (JobID), cost. It is added to the session cost.
type KeepAliveUsage struct {
	SessionID string
	JobID     string
	Usage     core.Usage
	CostUSD   float64
}

// KeepAliveUpdated carries a session's keep-alive totals after a ping or a
// wake changed them, for the Usage breakdown.
type KeepAliveUpdated struct {
	SessionID string
	Pings     int
	CostUSD   float64
	SavedUSD  float64
}

// ContextTrimmed is published when old tool results were elided from the
// model's context instead of compacting.
type ContextTrimmed struct {
	SessionID string
	RunGen    uint64
	Payload   *core.TrimPayload
	// Prune is set instead of Payload when the edit was a prune by the
	// session's model (see core.AgentEvent.Prune).
	Prune *core.PrunePayload
	// Marker is the display projection TreeSyncer persists as the trim entry,
	// so its MsgID is also the durable entry ID — the same arrangement
	// compaction uses, which is what lets a live client and a reload agree on
	// one identity for the line.
	Marker *core.AgentMessage
	// Originals is the conversation as it stood BEFORE the trim. It exists so
	// the syncer can persist the untrimmed messages of the current run before
	// appending the marker: a run has several turns before RunEnded, so the
	// only copy of a result elided mid-run may be this one. Deliberately not
	// projected onto the WebSocket — a frame carrying the whole conversation on
	// every trim is not an API.
	Originals []core.AgentMessage
}

// ContextFreshStarted is published when the user started fresh: the model's
// context now begins at Payload.FirstKeptMsgID. The transcript is untouched.
type ContextFreshStarted struct {
	SessionID string
	Payload   *core.FreshPayload
	// Marker is the display projection TreeSyncer persists as the fresh
	// entry; its MsgID is the durable entry ID.
	Marker *core.AgentMessage
	// Originals is the conversation before the cut, so the syncer can persist
	// any message not in the tree yet before recording the cut (see
	// ContextTrimmed.Originals).
	Originals []core.AgentMessage
}

// ---------------------------------------------------------------------------
// Steering
// ---------------------------------------------------------------------------

// Steered is published when a steering message is injected into the agent.
// Content carries the injected message's blocks when the steer had attachments
// (Text always holds its plain text, which is what text-only consumers render);
// without it a queued message with an image would appear live as bare text and
// only grow its thumbnail after a reload.
type Steered struct {
	SessionID string
	RunGen    uint64
	ID        string
	MsgID     string
	Timestamp int64
	Text      string
	Content   []core.Content
	Custom    map[string]any
}

// SteerQueued is published when a message is queued behind a running turn and
// the clients of the session must show it before the agent reads it (Steered
// follows, under the same ID, when it does). Text is what the queue line says.
type SteerQueued struct {
	SessionID string
	ID        string
	Text      string
	// Redirect marks a message queued to be read before the next tool starts.
	Redirect bool
	// Recallable marks a message the owner may bring back to the composer
	// (a subagent's queue); a voice call's records are not.
	Recallable bool
	// Incoming marks an event, task notice or report (core.SteerItem
	// IsIncoming); Custom is its metadata, from which clients get a label.
	Incoming bool
	Custom   map[string]any
}

// SteersCanceled is published when all queued (not yet delivered) steers are
// dropped, so every client of the shared session queue clears its chips.
type SteersCanceled struct {
	SessionID     string
	AttachmentIDs []string
	SteerIDs      []string
	// StopID and RecallID echo the client's correlation ID for the Stop or
	// queue recall that discarded these steers, so only the client that asked
	// puts their text back in its composer. Empty for every other cause.
	StopID   string
	RecallID string
	// Incoming are the incoming items (see core.SteerItem.IsIncoming) a Stop
	// or a failed run withdrew with the rest of the queue. They are not the
	// user's to restore, so whoever produced them delivers them another way.
	// A recall leaves them queued and never lists any.
	Incoming []core.SteerItem
}

// SteersRedirected is published when queued messages were marked Redirect, so
// every client of the shared queue shows that they will cut in.
type SteersRedirected struct {
	SessionID string
	SteerIDs  []string
}

// CommandQueued is published when a slash command is enqueued as a barrier in
// the unified queue rail (issued while the session was busy). Frontends render
// an optimistic queued chip for it, distinct from a queued message chip, keyed
// by ID. Raw is the normalized command line for display (e.g. "/compact").
type CommandQueued struct {
	SessionID string
	ID        string
	Raw       string
}

// CommandDequeued is published when a queued command barrier leaves the queue,
// AFTER its execution: either because it was executed (Executed=true) or because
// its execution failed permanently (Executed=false, Err set) — a transient
// failure (lost run slot) neither dequeues nor emits an event, it is retried.
// It can also be published when the barrier was pulled back / canceled. Frontends
// clear the matching queued chip by ID. The command's own execution still emits
// its usual events (CommandExecuted, CompactionStarted/Ended, ConfigChanged, …).
type CommandDequeued struct {
	SessionID string
	ID        string
	Raw       string
	Executed  bool
	// Err is non-empty when the barrier left the queue because its execution
	// failed permanently (e.g. a bad queued /goal objective); Executed is then
	// false. Frontends can surface it. A transient failure (lost run slot) does
	// NOT dequeue and emits no event — the pump retries at the next idle point.
	Err string
}

// ---------------------------------------------------------------------------
// Session state
// ---------------------------------------------------------------------------

// StateChanged is published when the session state transitions (idle/running/etc).
type StateChanged struct {
	SessionID string
	State     string
	Error     string
	// ErrorDetail is set when Error is a classified credential failure.
	ErrorDetail *core.ProviderErrorDetail
}

// RunStarted is published when a new agent run begins (after state transition).
// Frontends use RunGen to filter events belonging to the current run.
type RunStarted struct {
	SessionID string
	RunGen    uint64
	// Origin says what caused this run, for consumers that have to tell one
	// semantic turn from its own continuations. It is in-memory only (never
	// persisted, never sent to clients) and additive: a consumer that ignores
	// it behaves exactly as it did before.
	Origin RunOrigin
	// At is when the run was admitted. A consumer that handles the event late
	// (a slow subscriber) must measure the run from this, not from when it got
	// around to the event.
	At time.Time
}

// RunOrigin is the provenance of a run, decided centrally at admission.
//
// The distinction it draws is "did somebody ask for this turn, or is this the
// machinery delivering the result of work that turn already started". A bash
// job or an async subagent that finishes long after its run ended injects its
// own notification, which starts a fresh run with a fresh generation; without
// provenance that second run is indistinguishable from a new instruction.
//
// The zero value means unknown: neither explicitly asked for nor tied to a
// known job. Consumers must treat it as a new turn — losing a real turn is
// worse than reporting one twice.
type RunOrigin struct {
	// Explicit is a turn a person or the project's owner asked for. A run that
	// mixes queued internal notifications with explicit input is explicit: the
	// instruction is what the run is about.
	Explicit bool
	// ContinuationOf carries the IDs of the background jobs whose completion
	// injected this run's input. Only meaningful when Explicit is false.
	ContinuationOf []string
	// ContinueCurrent marks machinery that continues whatever turn is already
	// under way without naming a job: the goal loop's next iteration,
	// auto-verify, a handoff, the compaction a long turn needs. These are
	// steps inside the current work, not new things that happened, so they
	// must not become a second entry on the owner's status board.
	ContinueCurrent bool
	// Source is the prompt source ("report", "event", …) stamped on an explicit
	// run whose every input came from that one source; empty when it was typed,
	// mixed or unknown. It lets push tell an owner digesting a report from a
	// turn somebody asked for.
	Source string
}

// RunEnded is published when a full agent run completes (may span multiple turns).
type RunEnded struct {
	SessionID string
	RunGen    uint64
	FinalText string
	Err       error // non-nil for real errors (not cancellation)
	Cancelled bool
	// CancelCause, for a cancelled run, is who cancelled it: ErrStopByUser,
	// ErrStopClosed, ErrStopRestart, or another cause of the run's context. The
	// first cancellation wins, so a later one cannot relabel it.
	CancelCause error
	HadEdits    bool      // true if edit/write/multiedit/apply_patch completed successfully
	Cost        float64   // USD cost of this run (0 if the model has no pricing)
	At          time.Time // when the run ended, for the same reason as RunStarted.At

	// costAdded is set by the run itself, which adds Cost to the session
	// total (costTotal) before publishing, so every save after RunEnded holds
	// it. A RunEnded built anywhere else leaves the adding to the reactor.
	costAdded bool
	costTotal float64
}

// HandoffSettled is the terminal outcome of an internal handoff run. Unlike
// RunEnded it is specific to /handoff, so existing run-success consumers keep
// their established cancellation semantics.
type HandoffSettled struct {
	SessionID string
	Cancelled bool
	Err       error
}

// ContextUpdated is published when the context window usage percentage changes.
type ContextUpdated struct {
	SessionID string
	Percent   int
}

// UserMessageAppended is published when a user prompt is accepted and enters
// the conversation as a new run (SendPrompt / SendPromptWithContent), so every
// connected client renders it live instead of waiting for a reload. Mid-run
// messages are NOT reported here: they travel the queue rail and are announced
// by Steered on delivery. Most internal prompts (goal loop, auto-verify,
// subagent / bash notifications) are excluded because they have their own live
// representation. Explicitly announced custom sources carry trusted Custom
// rendering metadata.
//
// Text carries a plain-text prompt; Content carries the full block list of a
// structured send (attachments plus text). Exactly one of them is populated.
// MsgID is the stable identifier of the message that lands in history, so
// clients dedup it against an optimistic echo or a reconnect snapshot.
type UserMessageAppended struct {
	SessionID string
	RunGen    uint64
	MsgID     string
	Timestamp int64
	Text      string
	Content   []core.Content
	Custom    map[string]any
}

// MCPChanged is published when a session's MCP servers change: a server
// connects, exits, is restarted, or is enabled/disabled. It carries the rolled
// up counts for the status-line indicator so clients can recolor without a
// round-trip; an open panel re-fetches the full per-server detail on receipt.
// Counts mirror serve.MCPSummary but stay primitive so the bus keeps no
// dependency on the serve layer.
type MCPChanged struct {
	SessionID string
	Total     int
	Ready     int
	Disabled  int
	Unhealthy int
	Pending   int
	// AuthRequired counts servers waiting for the user to sign in.
	AuthRequired int
}

// CacheUsageUpdated carries the session's prompt-cache summary after a turn
// closes. Unlike RunTokensUpdated it is conversation-wide, not per-run: the
// streak it reports is what turns a silent cost leak into something the panel
// button can show.
type CacheUsageUpdated struct {
	SessionID string
	Summary   core.CacheUsageSummary
}

// RunTokensUpdated carries the current run's estimated logical input and
// output traffic, excluding resent context and provider cache usage.
type RunTokensUpdated struct {
	SessionID string
	RunGen    uint64
	Up        int
	Down      int
}

// SessionCostUpdated is published when the accumulated session cost changes:
// after each run (RunEnded) and after each subagent finishes (SubagentEnded),
// or when the running total is reset (clear / clean-context plan execution /
// session load). TotalUSD is the cumulative spend for the session; RunUSD is
// the delta that triggered this update (0 on a reset).
type SessionCostUpdated struct {
	SessionID string
	TotalUSD  float64
	RunUSD    float64

	// persistLater marks a cost that needs no save of its own: the next save
	// that happens anyway writes it. A run that added its cost before its
	// RunEnded is saved right after the turn; a keep-alive ping costs a
	// fraction of a cent, while saving it rewrote the whole transcript on
	// every ping (hundreds of MB for a large session), so it waits for the
	// next turn, the close or the shutdown flush. A crash loses at most those
	// pings from the saved total; keepalive.jsonl still records each one.
	persistLater bool
}

// ReadCursorMoved is published when the user's read cursor of a session moves,
// so every client showing it learns where the user has read up to, whichever
// device did the reading.
type ReadCursorMoved struct {
	SessionID string
	MsgID     string
}

// RateLimitUpdated is published after each assistant message with the provider's
// reported rate-limit state (plan-window utilization + whether the request drew
// on extra usage). Enables instant, per-session overage awareness without
// waiting for the account-global usage poll.
//
// Provider identifies which provider served THIS request (e.g. "openai",
// "anthropic"), stamped by the provider at the point of emission — not read
// back from the session's current model, which can have changed already if
// the model was switched mid-run.
type RateLimitUpdated struct {
	SessionID string
	RunGen    uint64
	Provider  string
	RateLimit core.RateLimit
}

// TreeSynced is published by the TreeSyncer AFTER it has applied a tree mutation
// (message append, compaction entry, or clear/re-sync) in response to RunEnded /
// CompactionEnded / CommandExecuted. The tree-based persistence reactor
// subscribes to THIS instead of RunEnded so it never snapshots the tree before
// the latest turn has been appended (fixes a lost-last-turn race).
type TreeSynced struct {
	SessionID string
}

// ---------------------------------------------------------------------------
// Configuration
// ---------------------------------------------------------------------------

// ConfigChanged is published when session configuration changes (model, thinking, etc).
type ConfigChanged struct {
	SessionID string
	Model     string
	// Provider is the new model's provider (e.g. "anthropic"), set alongside
	// Model on a model switch. Empty when this event doesn't carry a model
	// change (e.g. a thinking-level or permission-mode-only update).
	Provider       string
	Thinking       string
	PermissionMode string
	PathScope      string
	// Fast and its two companions ride along on a model switch: whether the
	// session still buys premium speed, whether the new model can serve it,
	// and what it costs there. A switch to a model without fast mode turns
	// it off, so the client must be told rather than left showing it on.
	Fast          *bool
	FastSupported *bool
	FastNote      *string
	// Daybreak is whether the session asks for the Daybreak program and
	// DaybreakSupported whether the current model would carry it. Pointers for
	// the same reason as Fast: an explicit false is a change.
	Daybreak          *bool
	DaybreakSupported *bool
	// CompactAt is the new soft compaction threshold in tokens, set only on a
	// threshold change. A pointer because 0 is itself a meaningful value ("use
	// the model window"), so nil is the only way to say "unchanged" here.
	CompactAt *int
	// ContextWindow is the new model's input window in tokens, set only on a
	// model switch. It travels with the switch because it is the denominator
	// every context reading is measured against — a client that kept the old
	// one would report percentages against a window the session no longer has.
	ContextWindow int
}

// ---------------------------------------------------------------------------
// Goal mode
// ---------------------------------------------------------------------------

// GoalChanged is published when goal mode activates or deactivates.
type GoalChanged struct {
	SessionID string
	Active    bool
	Objective string
	WorkDir   string
	Iteration int
	Stalled   int
}

// GoalIterationEnded is published after the verifier judges an iteration.
type GoalIterationEnded struct {
	SessionID string
	Iteration int
	Satisfied bool
	Feedback  string
	// Err is set when the iteration ended because the verifier was unavailable
	// (a transient infrastructure failure that survived retries), as opposed to
	// a genuine "not satisfied" verdict. The loop pauses in that case.
	Err error
}

// GoalVerifyStarted is published when the verifier begins judging an iteration.
// The verifier can take minutes (it reads the plan and inspects the repo), so
// the UI shows a "verifying…" indicator instead of an apparent idle gap.
type GoalVerifyStarted struct {
	SessionID string
	Iteration int
}

// GoalVerifyEnded is published when the verifier finishes an iteration (with a
// verdict, an error, or because it was cancelled). Verifying carries the
// aggregate state AFTER this verify finished: if another verification is still
// running (verifications overlapped), it stays true so the UI keeps its
// indicator on instead of clearing it prematurely.
type GoalVerifyEnded struct {
	SessionID string
	Iteration int
	Verifying bool
}

// GoalEnded is published when the loop stops (objective met or a backstop hit).
type GoalEnded struct {
	SessionID string
	Reason    string
}

// ---------------------------------------------------------------------------
// Subagent
// ---------------------------------------------------------------------------

// SubagentCountChanged is published when the active subagent count changes.
type SubagentCountChanged struct {
	SessionID string
	Count     int
}

// SubagentCompleted is published when a subagent job finishes.
type SubagentCompleted struct {
	SessionID string
	JobID     string
	Task      string
	Status    string
	Text      string
}

// SubagentStarted announces the start of a subagent (sync or async).
type SubagentStarted struct {
	SessionID string
	JobID     string
	// OriginToolCallID identifies the parent model tool call that created this job.
	OriginToolCallID string
	Task             string
	Title            string
	Model            string
	Thinking         string
	Async            bool
	// StartedAt is when the child agent began running, so live UIs can compute
	// elapsed time (now - StartedAt) and reconcile it after a reconnect. Zero
	// when the emitter did not record a start time.
	StartedAt time.Time
	// AccentIndex is the subagent's stable per-session creation ordinal
	// (0, 1, 2, ... assigned once, in creation order, never reused), used by
	// clients to derive a deterministic accent color that survives WS
	// reconnects instead of one derived from map iteration order.
	AccentIndex int
	// Daybreak is whether the child runs with the Daybreak program.
	Daybreak bool
}

// SubagentTitleChanged updates the one-shot generated identity of a child.
type SubagentTitleChanged struct {
	SessionID string
	JobID     string
	Title     string
}

// SubagentUsage carries a subagent's running aggregated usage/cost, published
// each time the child closes a message (its message_end). It lets live UIs show
// accumulated tokens/cost while the child is still running, before the terminal
// SubagentEnded. Cost is computed with the CHILD model's pricing, the same way
// SubagentEnded computes its final total, so the live value stays consistent
// with the final one. It is safe to drop under backpressure (lossy): each
// message_end re-sends the full accumulated total, and SubagentEnded is
// authoritative.
type SubagentUsage struct {
	SessionID string
	JobID     string
	Usage     *core.Usage
	CostUSD   float64
	// ContextPercent is how full the CHILD's own context window is (0-100), or
	// -1 when its model has no known window. It travels with usage because a
	// client zoomed into the child measures it against the child's window, not
	// the parent's: different transcript, often a different model.
	ContextPercent int
}

// SubagentEvent transports a single already-typed bus event from a subagent
// child, namespaced by JobID. Inner is a bus.TextDelta / bus.ToolExecStarted /
// etc, produced by TranslateAgentEvent — never a raw core.AgentEvent.
type SubagentEvent struct {
	SessionID string
	JobID     string
	Inner     any
}

// SubagentEnded announces a subagent's completion (completed/failed/cancelled)
// along with its aggregated usage and precomputed cost (using the CHILD
// model's pricing, since it may differ from the parent's).
type SubagentEnded struct {
	SessionID string
	JobID     string
	// Task and Async identify the terminal outcome independently from how its
	// text was delivered to the parent model (notification or subagent_wait).
	Task   string
	Async  bool
	Status string
	// Result is populated only for a completed child. Error is populated only
	// for a failed child; cancelled children deliberately have neither.
	Result string
	Error  string
	// FinishedAt anchors a durable UI outcome at the actual child completion.
	FinishedAt time.Time
	Usage      *core.Usage
	// CostUSD is the cost of the history the child ends with. A resumed child
	// replays its saved transcript, so it includes spend from earlier runs.
	CostUSD float64
	// RunCostUSD is what this run alone spent, summed from the messages it
	// produced (nil when the publisher does not know: CostUSD is then taken as
	// the run's spend).
	RunCostUSD *float64
	// GoalActivation is the goal activation of the run that launched (or
	// resumed) the child, 0 when none: its new spend is charged to that
	// activation, never to one started after it.
	GoalActivation uint64
}

// NewCostUSD is the spend this run added: what a ledger should accumulate.
func (e SubagentEnded) NewCostUSD() float64 {
	if e.RunCostUSD != nil {
		return max(0, *e.RunCostUSD)
	}
	return max(0, e.CostUSD)
}

// ---------------------------------------------------------------------------
// Background bash jobs
// ---------------------------------------------------------------------------

// BashJobStarted announces a session-scoped background bash command.
type BashJobStarted struct {
	SessionID    string
	JobID        string
	OwnerAgentID string
	Command      string
	CWD          string
}

// BashJobOutput carries streamed background command output. It is lossy; the
// final BashJobEnded Output is authoritative.
type BashJobOutput struct {
	SessionID    string
	JobID        string
	OwnerAgentID string
	Delta        string
}

// BashJobEnded finalizes a background bash command with full bounded output.
type BashJobEnded struct {
	SessionID    string
	JobID        string
	OwnerAgentID string
	Status       string
	Output       string
}

// BashCompleted is published when an async background bash job finishes and its
// result is reinjected into the agent's conversation. Distinct from
// BashJobEnded (which drives the tray): BashCompleted carries the formatted
// notification text the agent (and chat UI) sees.
type BashCompleted struct {
	SessionID    string
	JobID        string
	OwnerAgentID string
	Command      string
	Status       string
	Text         string
}

// BashJobSettled is published after an async bash completion has either been
// reinjected or consumed by bash_wait. It is internal lifecycle bookkeeping so
// quiescence cannot observe a finished job before its follow-up is scheduled.
type BashJobSettled struct {
	SessionID string
	JobID     string
}

// ---------------------------------------------------------------------------
// Permission
// ---------------------------------------------------------------------------

// PermissionRequested is published when a tool needs user approval.
type PermissionRequested struct {
	SessionID    string
	RunGen       uint64
	ID           string
	ToolName     string
	Args         map[string]any
	AllowPattern string // glob pattern for "always allow"
}

// PermissionResolved is published when a pending permission is resolved.
type PermissionResolved struct {
	SessionID string
	ID        string
}

// ---------------------------------------------------------------------------
// Ask user
// ---------------------------------------------------------------------------

// AskUserRequested is published when the agent needs user input.
type AskUserRequested struct {
	SessionID string
	RunGen    uint64
	ID        string
	Questions []AskQuestion
	// RequiresTap: only a tap or typed answer may resolve this request.
	RequiresTap bool
	// Async: a durable question that does not block the session. Additive.
	Async bool
	// CallAt and CallState: when an unanswered asynchronous question calls
	// the user, and where that escalation is. Additive.
	CallAt    time.Time
	CallState string
	// AskOwner is who handles the question first. Update repeats a question
	// already announced because that changed; JustPassed means it became the
	// user's with it. Additive.
	AskOwner
	Update     bool
	JustPassed bool
}

// AskOwner says where a question of a session a project owner started is.
// Zero for any other question.
type AskOwner struct {
	// WithOwner is the name of the owner that has it: the user is not asked.
	WithOwner string `json:"with_owner,omitempty"`
	// OwnerDue is when it passes to the user if the owner does nothing, Unix
	// milliseconds; 0 once the owner is asking the user itself (Raised).
	OwnerDue int64 `json:"owner_due,omitempty"`
	Raised   bool  `json:"raised,omitempty"`
	// Passed is why the owner did not handle it, now that it is the user's.
	Passed string `json:"passed,omitempty"`
}

// AskUserResolved is published when a pending ask-user prompt is answered.
type AskUserResolved struct {
	SessionID string
	ID        string
}

// SecretRequested is published when a tool waits for the user to hand it a
// value for one exact action (run_with_secret, browser_fill_secret). It
// carries what the card shows and never a value: the answer travels from the
// HTTP handler to the waiting tool through secretaction.Broker, off the bus.
type SecretRequested struct {
	SessionID string
	Request   secretaction.Request
}

// SecretResolved is published when a pending secret request goes away:
// answered, denied or cancelled.
type SecretResolved struct {
	SessionID string
	ID        string
}

// AskQuestion is a user-facing question with optional predefined answers.
type AskQuestion struct {
	Text    string   `json:"question"`
	Context string   `json:"context,omitempty"`
	Options []string `json:"options,omitempty"`
	// Multiple: several options may be chosen; the answer joins them with "; ".
	Multiple bool `json:"multiple,omitempty"`
	// Case: the decision's facts, consequences and material. Additive.
	Case *askuser.Case `json:"case,omitempty"`
}

// Describe renders the question for a machine responder (an owner, a report).
// A plain question stays its bare text; a multiple-choice one also lists the
// options and says how to answer, since those callers answer with one string.
func (q AskQuestion) Describe() string {
	if !q.Multiple {
		return q.Text
	}
	return q.Text + " [choose one or more of: " + strings.Join(q.Options, " / ") + `; answer with the chosen options joined by "; "]`
}

// ---------------------------------------------------------------------------
// Slash command
// ---------------------------------------------------------------------------

// CommandExecuted is published when a slash command is executed.
type CommandExecuted struct {
	SessionID string
	Command   string
	Messages  []core.AgentMessage // non-nil for /compact
}

// ---------------------------------------------------------------------------
// Auto-verify
// ---------------------------------------------------------------------------

// AutoVerifyStarted is published when verification begins: automatically after
// an edit run, or manually via /verify. Dir names the directory being verified
// when it is not the session's own, so a multi-repo run says which checkout it
// is checking instead of leaving the user guessing.
type AutoVerifyStarted struct {
	SessionID string
	Dir       string // empty when verifying the session's own directory
	Manual    bool   // true for /verify, false for auto-verify after an edit
}

// AutoVerifyEnded is published when auto-verify completes.
type AutoVerifyEnded struct {
	SessionID string
	AllPass   bool
	Summary   string // formatted failure text, empty if all pass
	Err       error  // config/execution error
}

// isLossyEvent reports whether an event may be dropped under backpressure.
// Only high-frequency streaming deltas are lossy; every other event is
// structural and MUST be delivered — dropping one (e.g. a StateChanged) can
// leave a UI wedged in "running".
func isLossyEvent(event any) bool {
	if se, ok := event.(SubagentEvent); ok {
		return isLossyEvent(se.Inner)
	}
	switch event.(type) {
	case TextDelta, ThinkingDelta, ToolExecUpdate, ToolCallDelta, BashJobOutput, SubagentUsage:
		return true
	default:
		return false
	}
}
