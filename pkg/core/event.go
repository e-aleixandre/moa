package core

import "context"

// AgentEvent is emitted by the agent loop for UI/extension consumption.
type AgentEvent struct {
	Type              string
	ProviderExecution *ProviderExecution

	// Populated per type:
	Message        AgentMessage       // message_start, message_end, user_message
	AssistantEvent *AssistantEvent    // message_update (streaming deltas)
	Text           string             // steer, user_message (plain-text prompt)
	SteerID        string             // steer
	MsgID          string             // steer, user_message (MsgID of the user message, for client dedup)
	AttachmentIDs  []string           // steers_canceled
	SteerIDs       []string           // steers_canceled: IDs of the discarded user steers
	Incoming       []SteerItem        // steers_canceled: discarded incoming items (SteerItem.IsIncoming)
	ToolCallID     string             // tool_execution_*
	ToolName       string             // tool_execution_*
	Args           map[string]any     // tool_execution_start
	Result         *Result            // tool_execution_end/update
	IsError        bool               // tool_execution_end
	Rejected       bool               // tool_execution_end (true for human permission denial, incl. tool-raised prompts)
	Messages       []AgentMessage     // agent_end (full conversation)
	Compaction     *CompactionPayload // compaction_end
	Trim           *TrimPayload       // context_trimmed
	// Prune is set instead of Trim when the context edit was a prune by the
	// session's model. It travels as a trim on purpose: both are projection
	// rules whose originals the tree must record before any later compaction
	// stages the edited conversation (the same trimsRecorded barrier).
	Prune *PrunePayload // context_trimmed
	// TrimOriginals carries the conversation as it stood BEFORE a trim, so the
	// session tree can persist the untrimmed originals of the current run
	// before the trim marker is appended. Internal plumbing, never payload: it
	// must not be serialized onto the wire, where it would turn every trim into
	// a frame carrying the whole conversation.
	TrimOriginals []AgentMessage // context_trimmed
	Error         error          // agent_error, compaction_end (non-fatal)
	// Pricing is the rate card of the model that served a message_end's
	// request. The session's model can change while a run is in flight, so its
	// current pricing is not necessarily this response's.
	Pricing *Pricing // message_end, compaction_usage
	// BackgroundJobID identifies the background compaction a compaction_end,
	// compaction_usage or background_compaction event belongs to. Zero for
	// foreground (manual or preparation) compactions.
	BackgroundJobID uint64
	// BackgroundCompaction is the session-level state (background_compaction).
	BackgroundCompaction *BackgroundCompactionState
	// Usage is what a background summary call cost (compaction_usage).
	Usage *Usage
	// Origin is the context of the agent invocation that produced the event,
	// stamped at emission; nil outside a run. A consumer that lags behind can
	// tell an event of a finished run from one of the run now in flight.
	// Internal plumbing, never serialized.
	Origin context.Context `json:"-"`
}

// Agent event type constants.
const (
	AgentEventProviderExecution = "provider_execution"
	AgentEventStart             = "agent_start"
	AgentEventEnd               = "agent_end"
	AgentEventError             = "agent_error"
	AgentEventTurnStart         = "turn_start"
	AgentEventTurnEnd           = "turn_end"
	AgentEventMessageStart      = "message_start"
	AgentEventMessageUpdate     = "message_update"
	AgentEventMessageEnd        = "message_end"
	AgentEventToolExecStart     = "tool_execution_start"
	AgentEventToolExecUpdate    = "tool_execution_update"
	AgentEventToolExecEnd       = "tool_execution_end"

	AgentEventSteer = "steer" // a steering message was injected mid-run
	// AgentEventUserMessage reports a user prompt that just entered the
	// conversation as the first message of a new run, emitted at the append
	// point (under the state lock) so the fact is already true in history when
	// subscribers see it. Mid-run injections keep using AgentEventSteer.
	AgentEventUserMessage = "user_message"
	// AgentEventSteersCanceled reports queued steers dropped after a failed run.
	AgentEventSteersCanceled = "steers_canceled"

	AgentEventCompactionStart = "compaction_start"
	AgentEventCompactionEnd   = "compaction_end"
	// AgentEventContextTrimmed reports that old tool results were replaced by
	// placeholders in the model's context INSTEAD of compacting. No summarizer
	// call, no information destroyed: the tree keeps the originals.
	AgentEventContextTrimmed = "context_trimmed"
	// AgentEventBackgroundCompaction reports a transition of the background
	// compaction state. Session-level: never part of a run's accounting.
	AgentEventBackgroundCompaction = "background_compaction"
	// AgentEventCompactionUsage reports the known usage of one background
	// summary call, once, whether or not its result is kept. Origin is the
	// invocation that started the job.
	AgentEventCompactionUsage = "compaction_usage"
	// AgentEventFastUnavailable reports that a provider fell back from a
	// rejected premium-speed request and disabled it for the session.
	AgentEventFastUnavailable = "fast_unavailable"
)
