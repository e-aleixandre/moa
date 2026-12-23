package serve

import (
	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/secretaction"
)

// Event is a JSON-serializable event sent to WebSocket clients.
type Event struct {
	Type string `json:"type"`
	Data any    `json:"data,omitempty"`
	Seq  uint64 `json:"seq,omitempty"`

	// textStreamed marks a message_end whose full text this socket already
	// delivered as text_delta events (see newWsReactor).
	textStreamed bool
}

// --- Typed event data structs ---
// Each struct corresponds to an event type's Data payload. Using typed structs
// instead of map[string]any catches key typos and type mismatches at compile time.

// InitData is sent on WebSocket connect with the full session state.
type InitData struct {
	PendingReports    *PendingReports        `json:"pending_reports,omitempty"`
	Reactions         []core.Reaction        `json:"reactions,omitempty"`
	PendingReactions  []queuedReaction       `json:"pending_reactions,omitempty"`
	ProviderExecution core.ProviderExecution `json:"provider_execution"`
	// ServerInstance identifies the process that owns this runtime incarnation.
	// AttentionNamespace, not this value, scopes the bus-sequence read cursor.
	ServerInstance string `json:"server_instance"`
	// AttentionNamespace identifies the ordered runtime incarnation that owns
	// bus-sequence read cursors. It changes on a close/resume even within one
	// server process, whose bus sequence then starts again at zero.
	AttentionNamespace string              `json:"attention_namespace,omitempty"`
	Messages           []core.AgentMessage `json:"messages"`
	State              string              `json:"state"`
	// Error and ErrorDetail restore the session's last error on reconnect,
	// which the live state_change event that carried it does not.
	Error             string                    `json:"error,omitempty"`
	ErrorDetail       *core.ProviderErrorDetail `json:"error_detail,omitempty"`
	ContextPercent    int                       `json:"context_percent"`
	ContextWindow     int                       `json:"context_window,omitempty"`
	CompactAt         int                       `json:"compact_at,omitempty"`
	CompactAtMin      int                       `json:"compact_at_min,omitempty"`
	PermissionMode    string                    `json:"permission_mode"`
	Fast              bool                      `json:"fast"`
	FastSupported     bool                      `json:"fast_supported"`
	FastNote          string                    `json:"fast_note,omitempty"`
	Daybreak          bool                      `json:"daybreak,omitempty"`
	DaybreakSupported bool                      `json:"daybreak_supported,omitempty"`
	PathScope         string                    `json:"path_scope,omitempty"`
	PendingPermission *PermissionData           `json:"pending_permission,omitempty"`
	PendingAsk        *AskData                  `json:"pending_ask,omitempty"`
	Tasks             any                       `json:"tasks,omitempty"`
	GoalActive        bool                      `json:"goal_active,omitempty"`
	GoalObjective     string                    `json:"goal_objective,omitempty"`
	GoalWorkDir       string                    `json:"goal_work_dir,omitempty"`
	GoalIteration     int                       `json:"goal_iteration,omitempty"`
	GoalStalled       int                       `json:"goal_stalled,omitempty"`
	GoalVerifying     bool                      `json:"goal_verifying,omitempty"`
	Compacting        bool                      `json:"compacting,omitempty"`
	// PendingPermissions are all the permissions waiting, oldest first:
	// PendingPermission is the first of them. Additive.
	PendingPermissions []PermissionData `json:"pending_permissions,omitempty"`
	// BackgroundCompaction is the session's background compaction state; its
	// live updates are background_compaction_state events with the same shape.
	BackgroundCompaction core.BackgroundCompactionState `json:"background_compaction"`
	AutoVerifying        bool                           `json:"auto_verifying,omitempty"`
	StreamingText        string                         `json:"streaming_text,omitempty"`
	StreamingThinking    string                         `json:"streaming_thinking,omitempty"`
	LiveTools            []LiveToolInitData             `json:"live_tools,omitempty"`
	RunTokensUp          int                            `json:"run_tokens_up"`
	RunTokensDown        int                            `json:"run_tokens_down"`
	RunStartedAtMs       int64                          `json:"run_started_at_ms,omitempty"`
	PendingSteers        []PendingSteerData             `json:"pending_steers,omitempty"`
	CostUSD              float64                        `json:"cost_usd,omitempty"`
	// CacheUsage survives reload and reconnect: it is computed server-side over
	// the WHOLE display history, which the bounded Messages above may not be.
	CacheUsage CacheUsageData     `json:"cache_usage"`
	Subagents  []SubagentInitData `json:"subagents,omitempty"`
	// SubagentOutcomes restores terminal child cards after reconnect/restart.
	// It is separate from live Subagents because terminal jobs do not belong in
	// the Live Dock.
	SubagentOutcomes []SubagentEndData `json:"subagent_outcomes,omitempty"`
	BashJobs         []BashJobInitData `json:"bash_jobs,omitempty"`
	LastSeq          uint64            `json:"last_seq,omitempty"`
	HistoryTruncated bool              `json:"history_truncated,omitempty"`
	HistoryBefore    string            `json:"history_before,omitempty"`
	// DeltaBase is the validated tree entry requested by since_msg. When set,
	// Messages is a complete suffix after this entry and clients append it.
	DeltaBase string `json:"delta_base,omitempty"`
	// PendingSecretRequests restores open run_with_secret/browser_fill_secret
	// cards, oldest first. Like the live secret_request event, they carry no
	// values.
	PendingSecretRequests []secretaction.Request `json:"pending_secret_requests,omitempty"`
	// ReadThroughMsgID is the last message the user has read (see
	// read_cursor.go). Empty means nothing read yet; absent means the server
	// could not tell, and the client shows no unread divider.
	ReadThroughMsgID *string `json:"read_through_msg_id,omitempty"`
}

// PromptResolvedData identifies the prompt cleared by a resolution event.
type PromptResolvedData struct {
	ID string `json:"id"`
}

// PendingSteerData is one queued (not yet delivered) item in the unified queue
// rail, with its authoritative ID so a reconnecting client reconciles its
// optimistic chip by ID instead of by text. Command marks a queued slash-command
// barrier (Text holds its raw command line, e.g. "/compact") so the client
// renders a command chip; Images is the number of image blocks a queued message
// carries (0 for a plain-text steer or a command) so the chip can show an
// attachment badge. NonRecallable marks a task notice: it is not the owner's
// text, so a recall must never hand it back to the composer.
type PendingSteerData struct {
	ID            string `json:"id"`
	Text          string `json:"text"`
	Command       bool   `json:"command,omitempty"`
	Images        int    `json:"images,omitempty"`
	NonRecallable bool   `json:"non_recallable,omitempty"`
	// SessionMentions are the sessions this steer's own receipt carries, so a
	// recalled draft keeps the selection. Omitted without a valid receipt; it is
	// never derived from the text.
	SessionMentions []string `json:"session_mentions,omitempty"`
	// Redirect marks a message that will be read before the run's next tool
	// starts, withdrawing the calls not yet started.
	Redirect bool `json:"redirect,omitempty"`
	// Automatic marks an item no redirect can act on (an event, schedule or
	// report notice): the server never marks it, so clients must not count it
	// when they offer "Redirect now" or show "redirecting".
	Automatic bool `json:"automatic,omitempty"`
	// System marks an incoming item (an Events webhook, a task notice — a
	// scheduled run, another owner's message — or a report): not the user's
	// text, so it is listed apart, a recall leaves it queued and a Stop never
	// hands it to the composer. Text then holds its short Label instead of
	// the prompt the agent reads, and NonRecallable is set for older clients.
	System bool   `json:"system,omitempty"`
	Label  string `json:"label,omitempty"`
}

// LiveToolInitData is one tool call that is still generating its arguments or
// still executing when the snapshot is taken. Such a call may not be in the
// message history yet — it is written there only when its assistant message
// closes, its result only when the tool ends — so without this a client that
// switches away and back mid-call rebuilds a row it cannot name and falls back
// to a generic "Calling", or (for a long bash) loses the row entirely. When the
// message did close, the call IS in history but still lacks its result, phase
// and start anchor; withLiveTools patches that row instead of duplicating it.
//
// Shape mirrors ToolStartData on purpose: the client reconstructs the row with
// the same reducer path a live tool_call_start/tool_start would have taken, and
// dedups by ToolCallID so a live event arriving after the snapshot updates the
// restored row instead of duplicating it.
type LiveToolInitData struct {
	ToolCallID string         `json:"tool_call_id"`
	ToolName   string         `json:"tool_name"`
	Args       map[string]any `json:"args,omitempty"`
	// Status is "generating" (arguments still streaming), "running", or the
	// terminal "done"/"error"/"rejected" of a call whose result is not in
	// history yet because a sibling in its batch is still running.
	Status string `json:"status"`
	// StartedAtMs is when the call first appeared, epoch milliseconds (same
	// encoding as RunStartedAtMs), so the row's elapsed timer resumes instead
	// of restarting at zero.
	StartedAtMs int64 `json:"started_at_ms,omitempty"`
	// Result is the text result of a terminal call, bounded like history.
	Result string `json:"result,omitempty"`
	// AskResponder is who answered an ended ask_user (absent when not recorded).
	AskResponder *askuser.Responder `json:"ask_responder,omitempty"`
	// OpenQuestionID is set on an asynchronous ask_user's acknowledgement.
	OpenQuestionID string `json:"open_question_id,omitempty"`
	// Images are the stored-image references of a terminal call (see ToolEndData).
	Images []core.Content `json:"images,omitempty"`
	// PatchFiles is an apply_patch's per-file diff record (see ToolEndData).
	PatchFiles any `json:"patch_files,omitempty"`
	// CallRequest is a request_call's outcome record (absent for other tools).
	CallRequest any `json:"call_request,omitempty"`
}

// SubagentInitData describes one live subagent job for reconnecting clients
// (WS init snapshot), so a client that connects mid-run sees the agent tray
// and its accumulated transcript instead of starting empty.
type SubagentInitData struct {
	ProviderExecution core.ProviderExecution `json:"provider_execution"`
	JobID             string                 `json:"job_id"`
	OriginToolCallID  string                 `json:"origin_tool_call_id,omitempty"`
	Task              string                 `json:"task"`
	Title             string                 `json:"title,omitempty"`
	Model             string                 `json:"model"`
	Thinking          string                 `json:"thinking"`
	Status            string                 `json:"status"`
	Async             bool                   `json:"async"`
	Messages          []core.AgentMessage    `json:"messages"`
	// LiveTools are the child's calls that ended while a sibling in their
	// batch still runs, with their results: Messages has neither yet.
	LiveTools []LiveToolInitData `json:"live_tools,omitempty"`
	// StartedAtMs is the child's start time as epoch milliseconds (same
	// encoding as InitData.RunStartedAtMs), so a reconnecting client resumes
	// its live elapsed timer instead of restarting it. Omitted when unknown.
	StartedAtMs int64 `json:"started_at_ms,omitempty"`
	// InputTokens/OutputTokens/CostUSD are the child's accumulated usage/cost
	// so far, so live cost doesn't reset to zero after a reconnect. Omitted
	// (zero) until the child has closed at least one message.
	InputTokens  int     `json:"input_tokens,omitempty"`
	OutputTokens int     `json:"output_tokens,omitempty"`
	CostUSD      float64 `json:"cost_usd,omitempty"`
	// ContextPercent restores the child's own context reading after a
	// reconnect (0-100, -1 unknown) — see SubagentUsageData.ContextPercent.
	ContextPercent int `json:"context_percent"`
	// AccentIndex is the subagent's stable per-session creation ordinal, used
	// by the client to derive a deterministic accent color that survives
	// reconnects (instead of one derived from array/map position).
	AccentIndex int `json:"accent_index"`
	// Daybreak is whether the child runs with the Daybreak program.
	Daybreak bool `json:"daybreak,omitempty"`
	// PendingSteers is the child's queue, shown at the end of the subagent
	// view as the session's own pending_steers is at the end of its thread.
	PendingSteers []PendingSteerData `json:"pending_steers,omitempty"`
}

// BashJobInitData restores a live/recent background command after reconnect.
type BashJobInitData struct {
	JobID        string `json:"job_id"`
	OwnerAgentID string `json:"owner_agent_id,omitempty"`
	Command      string `json:"command"`
	CWD          string `json:"cwd"`
	Status       string `json:"status"`
	Output       string `json:"output"`
}

// PermissionData is a pending permission request.
type PermissionData struct {
	ID           string         `json:"id"`
	RunGen       uint64         `json:"run_gen,omitempty"`
	ToolName     string         `json:"tool_name"`
	Args         map[string]any `json:"args"`
	AllowPattern string         `json:"allow_pattern,omitempty"`
}

// AskData is a pending ask_user request.
type AskData struct {
	ID          string            `json:"id"`
	RunGen      uint64            `json:"run_gen,omitempty"`
	Questions   []bus.AskQuestion `json:"questions"`
	RequiresTap bool              `json:"requires_tap,omitempty"`
	// Async marks a durable question that outlives the run (additive).
	Async bool `json:"async,omitempty"`
}

// StateChangeData is sent when the session state changes.
type StateChangeData struct {
	PendingReports *PendingReports `json:"pending_reports,omitempty"`
	State          string          `json:"state"`
	Error          string          `json:"error,omitempty"`
	// ErrorDetail structures Error when it is a credential failure.
	ErrorDetail *core.ProviderErrorDetail `json:"error_detail,omitempty"`
}

// DeltaData carries a streaming text delta.
type DeltaData struct {
	Delta string `json:"delta"`
}

// MessageEndData carries the full assistant text on message completion and the
// provider-reported usage for that message.
type MessageEndData struct {
	ProviderSource *core.ProviderSource `json:"provider_source,omitempty"`
	Text           string               `json:"text"`
	MsgID          string               `json:"msg_id,omitempty"`
	Timestamp      int64                `json:"timestamp,omitempty"`
	InputTokens    int                  `json:"input_tokens,omitempty"`
	OutputTokens   int                  `json:"output_tokens,omitempty"`
}

// ToolStartData is sent when a tool execution begins.
// ToolCallStreamingData is sent when the LLM starts generating a tool call.
type ToolCallStreamingData struct {
	ToolCallID string `json:"tool_call_id"`
	ToolName   string `json:"tool_name"`
}

// ToolCallDeltaData carries incrementally-parsed tool call arguments.
type ToolCallDeltaData struct {
	ToolCallID string         `json:"tool_call_id"`
	Args       map[string]any `json:"args"`
}

type ToolStartData struct {
	ToolCallID string         `json:"tool_call_id"`
	ToolName   string         `json:"tool_name"`
	Args       map[string]any `json:"args"`
	// StartLine is the real 1-based file line where an edit's oldText starts,
	// so the frontend diff preview shows real line numbers before the tool
	// result arrives. 0 when unknown (frontend numbers from 1). Edit tool only.
	StartLine int `json:"start_line,omitempty"`
}

// ToolUpdateData carries streaming tool output.
type ToolUpdateData struct {
	ToolCallID string `json:"tool_call_id"`
	Delta      string `json:"delta"`
}

// ToolEndData is sent when a tool execution completes.
type ToolEndData struct {
	Reaction   *core.Reaction `json:"reaction,omitempty"`
	ToolCallID string         `json:"tool_call_id"`
	ToolName   string         `json:"tool_name"`
	IsError    bool           `json:"is_error"`
	Rejected   bool           `json:"rejected"`
	Result     string         `json:"result"`
	// AskResponder is who answered an ask_user (absent when not recorded).
	AskResponder *askuser.Responder `json:"ask_responder,omitempty"`
	// OpenQuestionID is set on an asynchronous ask_user's acknowledgement.
	OpenQuestionID string `json:"open_question_id,omitempty"`
	// PatchFiles is an apply_patch's per-file diff record: path, op, +/- counts
	// and the unified diff of what was written (bounded by the tool). Display
	// only; the model's result text is just the M/A/D list.
	PatchFiles any `json:"patch_files,omitempty"`
	// CallRequest is a request_call's outcome record (absent for other tools).
	CallRequest any `json:"call_request,omitempty"`
	// Images are stored-image references (never bytes) the client fetches from
	// the session's attachment endpoint, same keys as history content blocks.
	Images []core.Content `json:"images,omitempty"`
}

// TasksUpdateData carries the full task list after a change.
type TasksUpdateData struct {
	Tasks any `json:"tasks"`
}

// RunEndData carries the final assistant text when a run completes.
type RunEndData struct {
	Text      string `json:"text"`
	RunGen    uint64 `json:"run_gen"`
	Cancelled bool   `json:"cancelled,omitempty"`
	HasError  bool   `json:"has_error,omitempty"`
}

// ContextUpdateData carries the current context usage percentage.
type ContextUpdateData struct {
	ContextPercent int `json:"context_percent"`
}

// MCPChangeData carries the rolled-up MCP summary counts for the status-line
// indicator, matching the MCPSummary fields. An open panel re-fetches full
// per-server detail from GET /api/sessions/{id}/mcp when this arrives.
type MCPChangeData struct {
	Total        int `json:"total"`
	Ready        int `json:"ready"`
	Disabled     int `json:"disabled"`
	Unhealthy    int `json:"unhealthy"`
	Pending      int `json:"pending"`
	AuthRequired int `json:"auth_required"`
}

// RunTokensData carries the current run's estimated logical input/output traffic.
type RunTokensData struct {
	Up   int `json:"up"`
	Down int `json:"down"`
}

// CacheUsageData carries the session's prompt-cache summary. Available is the
// field that matters at the boundary: false means the session has reported no
// input or cache tokens yet, and the client must say so instead of printing a
// 0% that reads like a diagnosis. Streak is the trailing run of turns that
// wrote cache and read none, and Alert is its verdict.
type CacheUsageData struct {
	Available bool    `json:"available"`
	Ratio     float64 `json:"ratio"`
	Read      int     `json:"read"`
	Written   int     `json:"written"`
	Streak    int     `json:"streak"`
	Alert     bool    `json:"alert"`
	// Misses is how many turns read much less cache than the previous one had
	// left; MissCostUSD what re-caching them cost over a read. LastMiss is the
	// latest, absent when the session has had none.
	Misses      int            `json:"misses"`
	MissCostUSD float64        `json:"miss_cost_usd"`
	LastMiss    *CacheMissData `json:"last_miss,omitempty"`
}

// CacheMissData is one cache miss on the wire. Cause is one of the
// core.CacheMiss* values; "unknown" means the transcript explains nothing.
type CacheMissData struct {
	Cause      string  `json:"cause"`
	GapSeconds int64   `json:"gap_seconds"`
	Tokens     int     `json:"tokens"`
	CostUSD    float64 `json:"cost_usd"`
	AtMs       int64   `json:"at_ms"`
	Provider   string  `json:"provider"`
	Model      string  `json:"model"`
}

// cacheUsageData projects the core summary onto the wire shape.
func cacheUsageData(s core.CacheUsageSummary) CacheUsageData {
	var last *CacheMissData
	if m := s.LastMiss; m != nil {
		last = &CacheMissData{
			Cause: m.Cause, GapSeconds: m.GapSeconds, Tokens: m.Tokens, CostUSD: m.CostUSD,
			AtMs: m.At * 1000, Provider: m.Provider, Model: m.Model,
		}
	}
	return CacheUsageData{
		Misses:      s.Misses,
		MissCostUSD: s.MissCostUSD,
		LastMiss:    last,
		Available:   s.Available,
		Ratio:       s.Ratio,
		Read:        s.Read,
		Written:     s.Written,
		Streak:      s.Streak,
		Alert:       s.Alert,
	}
}

// SessionCostData carries the accumulated session spend (main run + subagents).
// KeepAliveData is a session's keep-alive totals (see KeepAliveInfo).
type KeepAliveData struct {
	Pings    int     `json:"pings"`
	CostUSD  float64 `json:"cost_usd"`
	SavedUSD float64 `json:"saved_usd"`
}

type SessionCostData struct {
	CostUSD float64 `json:"cost_usd"`
}

// ReadCursorData moves the read cursor on every client of a session.
type ReadCursorData struct {
	MsgID string `json:"msg_id"`
}

// RateLimitData carries the provider's per-request rate-limit state: plan-window
// utilization (as percentages, to match /api/usage) and whether this request
// was served from extra usage.
type RateLimitData struct {
	Status              string `json:"status,omitempty"`
	RepresentativeClaim string `json:"representative_claim,omitempty"`
	OnOverage           bool   `json:"on_overage"`
	FiveHourPct         int    `json:"five_hour_pct"`
	FiveHourResetAt     int64  `json:"five_hour_reset_at,omitempty"`
	SevenDayResetAt     int64  `json:"seven_day_reset_at,omitempty"`
	SevenDayPct         int    `json:"seven_day_pct"`
	OveragePct          int    `json:"overage_pct"`
	// Provider identifies which provider served THIS request (e.g. "openai",
	// "anthropic"). The session's selected provider can already differ by the
	// time this event is delivered — a model switch mid-run — so clients must
	// attribute the reading to Provider, not to their current session state.
	// Omitted (and empty) only for events predating this field.
	Provider string `json:"provider,omitempty"`
}

// pctOf converts a [0,1] utilization fraction to a rounded percentage, or -1
// when the fraction is unknown (negative sentinel from the parser).
func pctOf(frac float64) int {
	if frac < 0 {
		return -1
	}
	return int(frac*100 + 0.5)
}

// SteerData is sent when the user steers a running agent. Content carries the
// injected message's blocks when the steer had attachments, so clients render
// the thumbnails live instead of only after a reload; a text-only steer travels
// in Text alone.
type SteerData struct {
	ID        string         `json:"id,omitempty"`
	MsgID     string         `json:"msg_id,omitempty"`
	Timestamp int64          `json:"timestamp,omitempty"`
	Text      string         `json:"text"`
	Content   []core.Content `json:"content,omitempty"`
	Custom    map[string]any `json:"custom,omitempty"`
}

// UserMessageData is sent when a user prompt starts a new run, so every
// connected client (not just the one that issued it) renders the message live.
// Content carries the message's blocks for a structured send (attachments +
// text); Text carries a plain-text prompt. Clients dedup by MsgID against their
// own optimistic echo and against the reconnect snapshot.
type UserMessageData struct {
	MsgID     string         `json:"msg_id,omitempty"`
	Timestamp int64          `json:"timestamp,omitempty"`
	Text      string         `json:"text,omitempty"`
	Content   []core.Content `json:"content,omitempty"`
	Custom    map[string]any `json:"custom,omitempty"`
}

// SteerQueuedData is sent when a message is queued behind a running turn that
// the session's clients did not queue themselves (a voice call's relay or
// question), or, wrapped in subagent_event, in a subagent's queue (whoever
// sent it). The client shows it in the queue under ID; the steer event that
// delivers it carries the same ID.
type SteerQueuedData struct {
	ID            string `json:"id"`
	Text          string `json:"text"`
	NonRecallable bool   `json:"non_recallable,omitempty"`
	Redirect      bool   `json:"redirect,omitempty"`
	// System and Label: see PendingSteerData.
	System bool   `json:"system,omitempty"`
	Label  string `json:"label,omitempty"`
}

// CommandQueuedData is sent when a slash command is enqueued as a barrier in the
// unified queue rail (issued while the session was busy). The client renders a
// queued command chip keyed by ID, distinct from a queued message chip.
type CommandQueuedData struct {
	ID  string `json:"id"`
	Raw string `json:"raw"`
}

// CommandDequeuedData is sent when a queued command barrier leaves the queue
// (after execution, cancellation, or a permanent failure). The client removes
// the matching chip by ID. Err is set when it left because execution failed.
type CommandDequeuedData struct {
	ID       string `json:"id"`
	Raw      string `json:"raw"`
	Executed bool   `json:"executed"`
	Err      string `json:"err,omitempty"`
}

// GoalChangeData is sent when goal mode activates or deactivates.
type GoalChangeData struct {
	Active    bool   `json:"active"`
	Objective string `json:"objective,omitempty"`
	WorkDir   string `json:"work_dir,omitempty"`
	Iteration int    `json:"iteration"`
	Stalled   int    `json:"stalled"`
}

// GoalIterationData is sent after the verifier judges a goal iteration.
type GoalIterationData struct {
	Iteration int    `json:"iteration"`
	Satisfied bool   `json:"satisfied"`
	Feedback  string `json:"feedback,omitempty"`
}

// GoalEndData is sent when a goal loop ends.
type GoalEndData struct {
	Reason string `json:"reason"`
}

// CommandData is sent when a slash command is executed.
type CommandData struct {
	Command          string              `json:"command"`
	Messages         []core.AgentMessage `json:"messages,omitempty"` // compact sends updated messages
	HistoryTruncated bool                `json:"history_truncated,omitempty"`
}

// CompactionEndData carries the durable display marker that TreeSyncer records
// as the compaction entry.
type CompactionEndData struct {
	Marker *core.AgentMessage `json:"marker,omitempty"`
	// Background marks a background compaction's completion: it draws the
	// card but does not end a foreground compaction.
	Background bool `json:"background,omitempty"`
	// Error is set only for a background compaction whose summary could not
	// be made durable; the conversation kept its previous context.
	Error string `json:"error,omitempty"`
}

// ContextTrimmedData carries the durable display marker TreeSyncer records as
// the trim entry. Same shape as a compaction's: the line a client draws live
// has to be the one it finds again on reload, under the same MsgID.
type ContextTrimmedData struct {
	Marker *core.AgentMessage `json:"marker,omitempty"`
}

// ConfigChangeData is sent when model/thinking/permissions/path scope change.
type ConfigChangeData struct {
	Model          string `json:"model,omitempty"`
	Provider       string `json:"provider,omitempty"`
	Thinking       string `json:"thinking,omitempty"`
	PermissionMode string `json:"permission_mode,omitempty"`
	PathScope      string `json:"path_scope,omitempty"`
	// CompactAt carries a compaction-threshold change only. Pointer because 0
	// ("compact at the model window") is a real setting, not "unchanged".
	CompactAt *int `json:"compact_at,omitempty"`
	// ContextWindow carries a model switch's new input window, the denominator
	// for every context percentage the client shows.
	ContextWindow int `json:"context_window,omitempty"`
	// Fast fields are pointers because config_change is a patch. Nil means this
	// event did not change the field, while false and an empty note are both
	// meaningful model-switch values.
	Fast          *bool   `json:"fast,omitempty"`
	FastSupported *bool   `json:"fast_supported,omitempty"`
	FastNote      *string `json:"fast_note,omitempty"`
	// Daybreak fields follow the Fast pattern: nil = unchanged.
	Daybreak          *bool `json:"daybreak,omitempty"`
	DaybreakSupported *bool `json:"daybreak_supported,omitempty"`
}

// SubagentCountData is sent when async subagent jobs start/finish.
type SubagentCountData struct {
	Count int `json:"count"`
}

// SubagentCompleteData is sent when an async subagent finishes.
type SubagentCompleteData struct {
	JobID  string `json:"job_id"`
	Task   string `json:"task"`
	Status string `json:"status"`
	Text   string `json:"text"`
}

// SubagentStartData is sent when a subagent (sync or async) begins.
type SubagentStartData struct {
	JobID            string `json:"job_id"`
	OriginToolCallID string `json:"origin_tool_call_id,omitempty"`
	Task             string `json:"task"`
	Title            string `json:"title,omitempty"`
	Model            string `json:"model"`
	Thinking         string `json:"thinking"`
	Async            bool   `json:"async"`
	// StartedAtMs is the child's start time as epoch milliseconds (same
	// encoding as InitData.RunStartedAtMs), so the client can compute live
	// elapsed time (now - StartedAtMs). Omitted when unknown.
	StartedAtMs int64 `json:"started_at_ms,omitempty"`
	// AccentIndex is the subagent's stable per-session creation ordinal (see
	// SubagentInitData.AccentIndex). Never omitted: 0 is a valid ordinal
	// (the session's first subagent).
	AccentIndex int  `json:"accent_index"`
	Daybreak    bool `json:"daybreak,omitempty"`
}

// SubagentUsageData carries a subagent's accumulated usage/cost while it is
// still running, emitted each time the child closes a message. It lets the
// client show live tokens/cost before the terminal subagent_end. The cost is
// computed the same way subagent_end computes its total, so the live value
// stays consistent with the final one.
type SubagentUsageData struct {
	JobID        string  `json:"job_id"`
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
	// ContextPercent is how full the CHILD's own window is (0-100), or -1 when
	// its model has no known window. Sent unconditionally (no omitempty): 0 is
	// a real reading, and a client that fell back to the parent's percentage
	// would be showing a number about a different agent.
	ContextPercent int `json:"context_percent"`
}

// SubagentEndData is sent when a subagent finishes, carrying its usage/cost.
type SubagentEndData struct {
	JobID string `json:"job_id"`
	Task  string `json:"task,omitempty"`
	// Title is the child's generated identity label, carried so a terminal
	// card restored from an init snapshot (where no live subagent entry
	// exists any more) keeps the label its live row had. Omitted when the
	// child never got one.
	Title  string `json:"title,omitempty"`
	Async  bool   `json:"async"`
	Status string `json:"status"`
	// Result is present for completed children. Error is present for failures;
	// cancellation intentionally has neither, so it cannot masquerade as a
	// successful empty result.
	Result string `json:"result,omitempty"`
	Error  string `json:"error,omitempty"`
	// Excerpt says Result/Error was bounded for this WebSocket/init payload;
	// the Conversation action still opens the complete persisted transcript.
	Excerpt      bool    `json:"excerpt,omitempty"`
	FinishedAtMs int64   `json:"finished_at_ms,omitempty"`
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
}

// SubagentEventData wraps a single translated bus event from a subagent
// child, namespaced by JobID. Event is produced by re-applying
// wsEventFromBus to the inner (already-typed) bus event — same shape as a
// top-level WS event.
type SubagentEventData struct {
	JobID string `json:"job_id"`
	Event *Event `json:"event"`
}

type BashJobStartData struct {
	JobID        string `json:"job_id"`
	OwnerAgentID string `json:"owner_agent_id,omitempty"`
	Command      string `json:"command"`
	CWD          string `json:"cwd"`
}

type BashJobOutputData struct {
	JobID        string `json:"job_id"`
	OwnerAgentID string `json:"owner_agent_id,omitempty"`
	Delta        string `json:"delta"`
}

type BashJobEndData struct {
	JobID        string `json:"job_id"`
	OwnerAgentID string `json:"owner_agent_id,omitempty"`
	Status       string `json:"status"`
	Output       string `json:"output"`
}

// BashCompleteData is sent when an async background bash job finishes and its
// formatted result is reinjected into the conversation.
type BashCompleteData struct {
	JobID        string `json:"job_id"`
	OwnerAgentID string `json:"owner_agent_id,omitempty"`
	Command      string `json:"command"`
	Status       string `json:"status"`
	Text         string `json:"text"`
}
