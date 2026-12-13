package bus

import (
	"context"
	"time"

	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/core"
)

// ---------------------------------------------------------------------------
// Query types
//
// Each query type documents its expected return type in a comment.
// Use QueryTyped[Q, R](bus, query) for type-safe results at call sites.
// ---------------------------------------------------------------------------

// GetMessages returns the current conversation messages.
// Handler returns: []core.AgentMessage
type GetMessages struct{ SessionID string }

// GetModel returns the current model configuration.
// Handler returns: core.Model
type GetModel struct{ SessionID string }

// GetThinkingLevel returns the current thinking level string.
// Handler returns: string
type GetThinkingLevel struct{ SessionID string }

// GetSessionState returns the current session state (idle/running/permission/ask).
// Handler returns: string
type GetSessionState struct{ SessionID string }

// GetRunGeneration returns the generation of the current or most recently
// settled run. A stop command binds to this value so it cannot abort a newer
// run that starts while the request is in flight.
// Handler returns: uint64
type GetRunGeneration struct{ SessionID string }

// GetContextUsage returns the context window usage as a percentage (0-100).
// Handler returns: int
type GetContextUsage struct{ SessionID string }

// GetCompactAt returns the soft compaction threshold in tokens (0 = the default
// window-based behavior).
// Handler returns: int
type GetCompactAt struct{ SessionID string }

// GetCompactAtFloor returns the lowest compaction threshold the engine honors,
// in tokens. A UI offering the threshold needs it to bound its own control: below
// it the engine raises the value, so anything lower would be a promise it breaks.
// Handler returns: int
type GetCompactAtFloor struct{ SessionID string }

// GetEffectiveCompactAt returns the threshold actually in force: the session's
// own choice when it made one, otherwise the global default it currently holds.
// Distinct from GetCompactAt, which reports only what this session chose.
type GetEffectiveCompactAt struct{ SessionID string }

// GetSessionCost returns the accumulated session cost in USD (main run + subagents).
// Handler returns: float64
type GetSessionCost struct{ SessionID string }

// GetCacheUsage returns the session's prompt-cache summary over its WHOLE
// display history. It is a query rather than a client-side computation on the
// transcript because the init payload is bounded (initHistoryMaxMessages is
// 150): a long session reaches the client truncated, and a ratio measured on a
// truncated tail would be quietly wrong in exactly the sessions that need it
// most — the 130-turn one that burned a weekly plan.
// Handler returns: core.CacheUsageSummary
type GetCacheUsage struct{ SessionID string }

// GetRunTokens returns the current run's estimated logical input/output traffic.
// Handler returns: RunTokens
type GetRunTokens struct{ SessionID string }

// RunTokens is the result of GetRunTokens.
type RunTokens struct {
	Up   int
	Down int
}

// GetTasks returns the current task list.
// Handler returns: []tasks.Task
type GetTasks struct{ SessionID string }

// GetTaskRequests returns the session's requests to the owner (open and
// answered), in the same flat shape as GetTasks.
// Handler returns: []tasks.Task
type GetTaskRequests struct{ SessionID string }

// GetGoal returns the current goal-mode state.
// Handler returns: GoalInfo
type GetGoal struct{ SessionID string }

// GoalInfo is the result of GetGoal.
type GoalInfo struct {
	Active        bool
	Objective     string
	WorkDir       string
	Iteration     int
	Stalled       int
	MaxIterations int
	MaxStalled    int
	Verifying     bool // a verifier run is currently in flight
}

// GetCompactionEpoch returns the current compaction epoch counter.
// Handler returns: int
type GetCompactionEpoch struct{ SessionID string }

// GetCompacting reports whether a compaction is currently in progress, so a
// reconnect snapshot can restore (or clear) the compacting spinner.
// Handler returns: bool
type GetCompacting struct{ SessionID string }

// GetBackgroundCompaction returns the latest background compaction state.
// Handler returns: core.BackgroundCompactionState
type GetBackgroundCompaction struct{ SessionID string }

// GetAutoVerifying reports whether an auto-verify is currently in progress, so
// a reconnect snapshot can restore (or clear) the auto-verify indicator.
// Handler returns: bool
type GetAutoVerifying struct{ SessionID string }

// StreamingAggregate is the in-flight partial assistant text/thinking and its
// message ID, surfaced in the reconnect snapshot so a reconnect during
// generation restores the whole streamed-so-far reply instead of only post-cut
// deltas. Captured atomically with the sequence cut via
// SessionContext.SnapshotInFlightWithCut. Empty Text and Thinking mean nothing
// is streaming right now.
type StreamingAggregate struct {
	ProviderExecution          core.ProviderExecution
	SubagentProviderExecutions map[string]core.ProviderExecution
	Text                       string
	Thinking                   string
	MsgID                      string
}

// Live tool-call phases. The values match the status clients render for a live
// tool row, so a snapshot entry restores exactly the row the live events would
// have produced.
const (
	// LiveToolPhaseGenerating: the model is still streaming this call's
	// arguments; nothing is executing yet.
	LiveToolPhaseGenerating = "generating"
	// LiveToolPhaseRunning: the tool started executing and has not ended.
	LiveToolPhaseRunning = "running"
	// LiveToolPhaseDone, LiveToolPhaseError and LiveToolPhaseRejected: the
	// tool ended, but its result is not in history yet. A batch of parallel
	// calls appends its results only once the slowest one ends, so without
	// these a reconnect would restore a finished call as still running.
	LiveToolPhaseDone     = "done"
	LiveToolPhaseError    = "error"
	LiveToolPhaseRejected = "rejected"
)

// LiveToolCall is one tool call of the current turn whose result is not in
// history yet: it is streaming, executing, or ended ahead of its batch. It is
// the tool-call counterpart of StreamingAggregate: while a call streams its
// arguments or executes, it is in no message history (a call lands in history
// when its assistant message closes, its result when the tool ends), so a
// client that (re)opens the session mid-call would otherwise render a nameless
// "Calling" row — or nothing at all for a two-minute bash. Captured atomically
// with the sequence cut via SessionContext.SnapshotInFlightWithCut.
type LiveToolCall struct {
	Reaction   *core.Reaction
	ToolCallID string
	ToolName   string
	Args       map[string]any
	// Phase is one of the LiveToolPhase* values.
	Phase string
	// Result is the text result of a call in a terminal phase: until its batch
	// is collected it is in no history either.
	Result string
	// AskResponder is who answered an ask_user that ended, when recorded:
	// like Result, it is in no history until the batch is collected.
	AskResponder *askuser.Responder
	// OpenQuestionID: see ToolExecEnded.OpenQuestionID.
	OpenQuestionID string
	// Images are the stored-image references of a terminal call (see
	// ToolExecEnded.Images).
	Images []core.Content
	// PatchFiles is an ended apply_patch's per-file diff record (see
	// ToolExecEnded.PatchFiles).
	PatchFiles any
	// CallRequest is an ended request_call's outcome record (see
	// ToolExecEnded.CallRequest).
	CallRequest any
	// StartedAt anchors the client's elapsed timer to the moment the call first
	// appeared, so a reconnect resumes the count instead of restarting it.
	StartedAt time.Time
}

// GetPendingSteers returns the authoritative queue of steer messages not yet
// delivered, so a reconnect snapshot can restore the queued-message chips.
// Handler returns: []core.SteerItem
type GetPendingSteers struct{ SessionID string }

// GetQueueLen returns the number of items in the unified queue rail (steers and
// command barriers not yet delivered/executed). The serve layer uses it to
// decide whether a /send starts a run directly (idle and empty queue) or must
// be enqueued as a steer to preserve strict send order.
// Handler returns: int
type GetQueueLen struct{ SessionID string }

// GetUndeliveredNativeBytes returns the decoded native document/image bytes that
// are accepted into the session (queued steers plus any drained batch in flight
// to history) but not yet visible in history. The serve quota check adds it to
// the history total so concurrent sends can't collectively exceed the
// per-session native-content budget through the async delivery window.
// Handler returns: int64
type GetUndeliveredNativeBytes struct{ SessionID string }

// GetPermissionMode returns the current permission mode (yolo/ask/auto).
// Handler returns: string
type GetPermissionMode struct{ SessionID string }

// GetPathPolicy returns the current path policy state.
// Handler returns: PathPolicyInfo
type GetPathPolicy struct{ SessionID string }

// PathPolicyInfo is the result of GetPathPolicy.
type PathPolicyInfo struct {
	WorkspaceRoot string
	Scope         string
	AllowedPaths  []string
}

// GetPermissionInfo returns detailed permission info (mode, patterns, rules).
// Handler returns: PermissionInfo
type GetPermissionInfo struct{ SessionID string }

// PermissionInfo is the result of GetPermissionInfo.
type PermissionInfo struct {
	Mode          string
	AllowPatterns []string
	Rules         []string
}

// GetSessionErrorDetail returns the structured detail of the last error
// (*core.ProviderErrorDetail), nil when it is not a credential failure.
type GetSessionErrorDetail struct{ SessionID string }

// GetSessionError returns the last error message from the state machine.
// Handler returns: string
type GetSessionError struct{ SessionID string }

// GetPendingApproval returns pending permission/ask info for WS init data.
// Handler returns: PendingApprovalInfo
type GetPendingApproval struct{ SessionID string }

// GetPermissionDecisionSnapshot returns the safe exact identity of the one
// current pending permission. It fails when there are none or more than one.
type GetPermissionDecisionSnapshot struct{ SessionID string }

// GetDisplayMessages returns the full message history for display (from tree).
// Unlike GetMessages, this includes pre-compaction messages.
// Handler returns: []core.AgentMessage
type GetDisplayMessages struct{ SessionID string }

// GetDisplayMessagesSince returns only the display messages after a durable
// tree entry on the current branch. Valid is false unless EntryID remains on
// the current root-to-leaf path, so reconnect callers can fail closed to a
// full snapshot after a branch switch or history reset.
type GetDisplayMessagesSince struct {
	SessionID string
	EntryID   string
}

type DisplayMessagesSince struct {
	Messages []core.AgentMessage
	Valid    bool
	// EntryAt is when the durable entry named by EntryID was appended. It dates
	// the transcript the client already holds, so a reconnect can be served only
	// the side-channel state (terminal subagent cards) produced after it. Zero
	// when the entry carries no timestamp; callers must then fall back to
	// sending that state in full.
	EntryAt time.Time
}

// MsgIDInUse reports whether a message with this ID is already part of the
// session's history. Ingress paths that accept a client-supplied message ID use
// it to refuse an identity that is already taken: reusing a historical ID would
// make every client dedup the new message away and hide it until a reload.
// Handler returns: bool
type MsgIDInUse struct {
	SessionID string
	MsgID     string
}

// GetBranchPoints returns branch points for the branch picker UI.
// Handler returns: []BranchPoint
//
// Ctx, when set, stops the walk as soon as the caller goes away: on a very
// large session it is the longest query there is.
type GetBranchPoints struct {
	SessionID string
	Ctx       context.Context
}

func branchPointsCtx(q GetBranchPoints) context.Context {
	if q.Ctx == nil {
		return context.Background()
	}
	return q.Ctx
}

// GetBranchMessage returns the original user message stored at EntryID, the one
// a rewind puts back in the composer. Handler returns: core.Message. It fails
// for anything that is not a user message.
type GetBranchMessage struct{ EntryID string }

// GetBranchOriginal is GetBranchMessage with the message's Custom, so a rewind
// can hand back the session mentions receipt. Handler returns: core.AgentMessage.
type GetBranchOriginal struct{ EntryID string }

// GetSubagents returns a snapshot of currently live subagent jobs (running or
// cancelling), plus terminal children that still own a retained background
// bash job, including their accumulated transcript. Used to populate the
// agent tray and reconnect clients mid-run. Bus itself does not know about
// pkg/subagent — the handler is registered by the frontend (serve) that
// owns the *subagent.Jobs handle.
// Handler returns: []SubagentSnapshot
type GetSubagents struct{ SessionID string }

// SubagentSnapshot describes one reconnect-visible subagent job, including its
// transcript so far. Result element type for GetSubagents.
type SubagentSnapshot struct {
	ProviderExecution core.ProviderExecution
	JobID             string
	// OriginToolCallID identifies the parent model tool call that created this job.
	OriginToolCallID string
	Task             string
	Title            string
	Model            string
	Thinking         string
	Status           string
	Async            bool
	Messages         []core.AgentMessage
	// LiveTools are the child's calls that ended while their batch still runs:
	// Messages shows them without a result until the whole batch lands.
	LiveTools []LiveToolCall
	// StartedAt is when the child began running, so a reconnecting client can
	// keep computing live elapsed time. Zero when unknown.
	StartedAt time.Time
	// Usage/CostUSD carry the child's accumulated usage/cost so far, so live
	// cost doesn't reset to zero after a reconnect. Usage is nil until the
	// child has closed at least one message.
	Usage   *core.Usage
	CostUSD float64
	// ContextPercent is how full the CHILD's own context window is (0-100), or
	// -1 when unknown, so a reconnecting client restores the child's reading
	// rather than showing the parent's or nothing at all.
	ContextPercent int
	// AccentIndex is the subagent's stable per-session creation ordinal (see
	// bus.SubagentStarted.AccentIndex), used by clients to derive a
	// deterministic accent color that survives reconnects.
	AccentIndex int
	Daybreak    bool
	// PendingSteers is the running child's visible queue.
	PendingSteers []core.SteerItem
}

// GetBashJobs returns active/recent background bash jobs for reconnecting UIs.
type GetBashJobs struct{ SessionID string }

// BashJobSnapshot is the transport-safe snapshot of one background bash job.
type BashJobSnapshot struct {
	JobID        string
	OwnerAgentID string
	Command      string
	CWD          string
	Status       string
	Output       string
}

// BranchPoint describes a possible branch target in the conversation.
type BranchPoint struct {
	EntryID       string `json:"entry_id"`
	Label         string `json:"label"` // first line of message
	Role          string `json:"role"`  // user/assistant
	Timestamp     int64  `json:"timestamp"`
	BranchCount   int    `json:"branch_count"` // number of children
	IsCurrentPath bool   `json:"is_current_path"`
	// Source is the provenance of an injected user message (owner,
	// subagent_parent…); empty for what the user typed. Injected messages are
	// not the user's text to edit.
	Source string `json:"source,omitempty"`
	// ParentID is the nearest earlier point on this point's path that is
	// also in the list (tool results, hidden entries and rejected targets in
	// between are skipped); empty for the first point of a path. Unlike
	// BranchCount, it describes the visible tree.
	ParentID string `json:"parent_id,omitempty"`
	// MidTurn is set on a user message sent while moa was working (alone or
	// with other steers): rewinding it goes back to the last complete answer
	// before it, not to its parent.
	MidTurn bool `json:"mid_turn"`
}
