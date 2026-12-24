package serve

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"io"

	"github.com/e-aleixandre/moa/pkg/askuser"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/e-aleixandre/moa/pkg/agent"
	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/tool"
)

// wsReactor bridges typed bus events to a per-WebSocket Event channel.
// Safe to use from multiple goroutines. Cleanup is idempotent.
//
// Ordering: the reactor uses one SubscribeAll handler so events are translated
// and sent in the same order they were published on the session bus. This is
// important for streaming UI state: text_delta, tool_call_start, message_end,
// tool_end, state_change, and run_end must not overtake one another.
type wsReactor struct {
	ch     chan Event
	done   chan struct{} // closed on cleanup; guards sends to ch
	once   sync.Once
	unsubs []func()
}

const wsReactorBuffer = 512 // per-WS event channel capacity

// A WebSocket init must be small enough for a mobile browser to parse and
// render without being killed by memory pressure. Older history remains safely
// persisted; the client receives a recent display tail on reconnect.
const (
	initHistoryMaxMessages = 150
	initHistoryMaxBytes    = 1 << 20
	historyContentMaxBytes = 64 << 10
)

// initFullTailMaxMessages bounds the tail of a FULL init — a first open, or a
// reconnect whose client holds no usable anchor. On a weak mobile link this is
// the payload the user waits on before seeing anything (150 messages measured
// ~78 KB compressed, half a minute at 2.5 KB/s); older rows are paged in on
// scroll. A delta keeps initHistoryMaxMessages: shrinking it would only turn
// more reconnects after a long absence into full snapshots.
const initFullTailMaxMessages = 50

// Terminal subagent cards are collapsed summaries, not conversation body, so
// they get their own — much tighter — budget than historyContentMaxBytes: the
// card shows a preview and the full text is one tap away through
// GET /api/sessions/{id}/subagents/{jobID}. A session accumulates outcomes for
// its whole life, so an unbounded per-outcome budget turned the init payload
// into megabytes of text nobody reads on arrival.
const (
	subagentOutcomeExcerptMaxBytes = 2 << 10
	// subagentTaskMaxBytes bounds the model-authored task echoed on every card.
	subagentTaskMaxBytes = 1 << 10
	// initSubagentOutcomeLimit keeps the newest outcomes by completion time.
	// This is a LOSSY cap, not a display preference: an outcome dropped here may
	// have no other representation in the payload. A card whose result was
	// consumed by subagent_wait never produced a parent notification message, so
	// nothing in the message history stands in for it — the client simply will
	// not show that job until it is opened by ID. The cap is accepted as the
	// fail-closed side of a bounded payload: sessions in production carried 200+
	// outcomes of up to 108 KiB each.
	initSubagentOutcomeLimit = 50
)

// Live children share one transcript budget in the init payload. Granting each
// running subagent a full initHistoryMaxBytes meant ten of them could add ten
// megabytes on their own.
//
// The two constants CONFLICT above 16 concurrent children (16 × 32 KiB = 512
// KiB), and the floor deliberately wins: a child whose transcript is cut to
// nothing is a useless row in the Live Dock, and this section is not the one
// that made the payload explode. So the maximum is a TARGET, not a guarantee —
// the guarantee is per child. The real ceiling is therefore
// max(initSubagentHistoryMaxBytes, liveChildren × initSubagentHistoryMinBytes),
// which the aggregate init budget test exercises with 10 and 20 children.
// Beyond that many live children the Live Dock has bigger problems than bytes.
const (
	initSubagentHistoryMaxBytes = 512 << 10
	initSubagentHistoryMinBytes = 32 << 10
)

// outcomeResendGrace widens the delta cutoff backwards. The anchor is a message
// timestamp in whole seconds, and a card can go terminal in the same second the
// client's last cached message was created, so an exact comparison could drop a
// card the client never saw. Re-sending a few seconds of already-known outcomes
// is cheap; losing one until the next full snapshot is not.
const outcomeResendGrace = 5 * time.Second

// initPayloadMaxBytes is the aggregate budget asserted by
// TestBuildInitData_TotalPayloadStaysWithinBudget. It is not enforced at
// runtime — a hard cut would silently drop state — but every section added to
// InitData must bound itself so the encoded snapshot stays under it.
const initPayloadMaxBytes = 2 << 20

// newWsReactor subscribes to all bus events and session context cancellation.
// cwd is the session working directory, used to resolve relative file paths
// when enriching edit tool_start events with real line numbers.
// Returns the reactor and a read-only channel for the WS writer loop.
func newWsReactor(b bus.EventBus, sessionCtx context.Context, cwd string, startLines *editStartLines) *wsReactor {
	r := &wsReactor{
		ch:   make(chan Event, wsReactorBuffer),
		done: make(chan struct{}),
	}

	// Helper: try-send with done-channel guard (prevents send-on-closed panic).
	// On overflow, structural events disconnect the slow consumer; lossy events
	// (streaming deltas, including those wrapped in subagent_event) are dropped
	// instead, so a slow client can't be disconnected just by a burst of deltas.
	send := func(e Event) bool {
		select {
		case <-r.done:
			return false // already cleaned up
		default:
		}
		select {
		case r.ch <- e:
			return true
		case <-r.done:
			return false
		default:
			// buffer full — slow consumer
			if isLossyWsEvent(e) {
				return false // drop this delta, keep the connection
			}
			r.cleanup()
			return false
		}
	}

	// streamed hashes the text deltas this socket queued since message_start.
	// Only this ordered handler touches it. A message_end whose text matches
	// is marked textStreamed: the client already holds every byte of it.
	streamed := fnv.New64a()
	streamedLen := 0
	r.unsubs = append(r.unsubs, b.SubscribeAllSeq(func(seq uint64, event any) {
		wsEvent, ok := wsEventFromBus(event)
		if !ok {
			return
		}
		wsEvent.Seq = seq
		switch e := event.(type) {
		case bus.MessageStarted:
			streamed.Reset()
			streamedLen = 0
		case bus.MessageEnded:
			wsEvent.textStreamed = streamedLen == len(e.FullText) && streamed.Sum64() == fnv64a(e.FullText)
			streamed.Reset()
			streamedLen = 0
		}
		if send(startLines.enrich(b, wsEvent, cwd)) {
			if e, ok := event.(bus.TextDelta); ok {
				_, _ = io.WriteString(streamed, e.Delta)
				streamedLen += len(e.Delta)
			}
		}
	}))

	// Watch session context cancellation. Also select on r.done so this goroutine
	// exits when the reactor is cleaned up early (slow-consumer drop, or a WS
	// reconnect replacing it) instead of leaking until the whole session ends —
	// each mobile reconnect (30s keepalive anticipates flaps) would otherwise
	// strand a goroutine plus its 512-slot channel.
	go func() {
		select {
		case <-sessionCtx.Done():
			r.cleanup()
		case <-r.done:
		}
	}()

	return r
}

// enrichEditToolStart adds the real 1-based starting line number to edit
// tool_start events, so the frontend diff preview numbers lines like the
// final diff. The event fires before the edit executes, so the file still
// holds the pre-edit content. Degrades silently (StartLine stays 0) when the
// file can't be read or oldText isn't found.
func enrichEditToolStart(e Event, cwd string) Event {
	if e.Type != "tool_start" {
		return e
	}
	d, ok := e.Data.(ToolStartData)
	if !ok || d.ToolName != "edit" {
		return e
	}
	path, _ := d.Args["path"].(string)
	oldText, _ := d.Args["oldText"].(string)
	if path == "" || oldText == "" {
		return e
	}
	if !filepath.IsAbs(path) && cwd != "" {
		path = filepath.Join(cwd, path)
	}
	d.StartLine = editStartLineForFile(path, oldText)
	e.Data = d
	return e
}

// editStartLineForFile is a variable so tests can count file reads.
var editStartLineForFile = tool.EditStartLineForFile

// editStartLines shares an edit tool_start's enrichment between the sockets
// watching one session: each reactor runs it, but the file is read once per
// event. Keyed by bus as well, because a resumed runtime brings a new bus.
type editStartLines struct {
	mu      sync.Mutex
	entries []*editStartLine // oldest first, at most editStartLinesKept
}

type editStartLine struct {
	bus   bus.EventBus
	seq   uint64
	once  sync.Once
	event Event
}

// editStartLinesKept only has to outlast the gap between the fastest and the
// slowest socket reaching the same event; a miss just reads the file again.
const editStartLinesKept = 8

func (m *editStartLines) enrich(b bus.EventBus, e Event, cwd string) Event {
	if d, ok := e.Data.(ToolStartData); m == nil || e.Type != "tool_start" || !ok || d.ToolName != "edit" {
		return enrichEditToolStart(e, cwd)
	}
	m.mu.Lock()
	var entry *editStartLine
	for _, c := range m.entries {
		if c.bus == b && c.seq == e.Seq {
			entry = c
			break
		}
	}
	if entry == nil {
		entry = &editStartLine{bus: b, seq: e.Seq}
		if len(m.entries) == editStartLinesKept {
			m.entries = m.entries[1:]
		}
		m.entries = append(m.entries, entry)
	}
	m.mu.Unlock()
	entry.once.Do(func() { entry.event = enrichEditToolStart(e, cwd) })
	return entry.event
}

func wsEventFromBus(event any) (Event, bool) {
	switch e := event.(type) {
	case bus.ProviderExecutionChanged:
		return Event{Type: "provider_execution", Data: e.State}, true
	case bus.StateChanged:
		return Event{Type: "state_change", Data: StateChangeData{
			State: e.State, Error: e.Error, ErrorDetail: e.ErrorDetail,
		}}, true
	case bus.TurnStarted:
		return Event{Type: "turn_start"}, true
	case bus.TurnEnded:
		return Event{Type: "turn_end"}, true
	case bus.MessageStarted:
		return Event{Type: "message_start"}, true
	case bus.TextDelta:
		return Event{Type: "text_delta", Data: DeltaData{Delta: e.Delta}}, true
	case bus.ThinkingDelta:
		return Event{Type: "thinking_delta", Data: DeltaData{Delta: e.Delta}}, true
	case bus.MessageEnded:
		var inputTok, outputTok int
		if e.Message.Usage != nil {
			// Input the model processed in this provider call includes cached
			// context replayed on every step.
			inputTok = e.Message.Usage.Input + e.Message.Usage.CacheRead + e.Message.Usage.CacheWrite
			outputTok = e.Message.Usage.Output
		}
		return Event{Type: "message_end", Data: MessageEndData{
			ProviderSource: e.Message.ProviderSource,
			Text:           truncateHistoryString(e.FullText), MsgID: e.Message.MsgID, Timestamp: e.Message.Timestamp,
			InputTokens: inputTok, OutputTokens: outputTok,
		}}, true
	case bus.ToolCallStreaming:
		return Event{Type: "tool_call_start", Data: ToolCallStreamingData{
			ToolCallID: e.ToolCallID, ToolName: e.ToolName,
		}}, true
	case bus.ToolCallDelta:
		return Event{Type: "tool_call_delta", Data: ToolCallDeltaData{
			ToolCallID: e.ToolCallID, Args: e.Args,
		}}, true
	case bus.ToolExecStarted:
		return Event{Type: "tool_start", Data: ToolStartData{
			ToolCallID: e.ToolCallID, ToolName: e.ToolName, Args: e.Args,
		}}, true
	case bus.ToolExecUpdate:
		return Event{Type: "tool_update", Data: ToolUpdateData{
			ToolCallID: e.ToolCallID, Delta: e.Delta,
		}}, true
	case bus.ToolExecEnded:
		return Event{Type: "tool_end", Data: ToolEndData{
			ToolCallID: e.ToolCallID, ToolName: e.ToolName,
			IsError: e.IsError, Rejected: e.Rejected, Result: e.Result, Images: e.Images,
			AskResponder: e.AskResponder, OpenQuestionID: e.OpenQuestionID, PatchFiles: e.PatchFiles, CallRequest: e.CallRequest, Reaction: e.Reaction,
		}}, true
	case bus.RunEnded:
		// The same classifier as the tracker decides whether this terminal event
		// is an attention occurrence. Failed and cancelled runs still travel to
		// the client, but must not be treated as a second occurrence.
		attention := attentionEvent(e)
		return Event{Type: "run_end", Data: RunEndData{
			Text: e.FinalText, RunGen: e.RunGen,
			Cancelled: e.Cancelled, HasError: !attention && e.Err != nil,
		}}, true
	case bus.ContextUpdated:
		return Event{Type: "context_update", Data: ContextUpdateData{ContextPercent: e.Percent}}, true
	case bus.MCPChanged:
		return Event{Type: "mcp_change", Data: MCPChangeData{
			Total: e.Total, Ready: e.Ready, Disabled: e.Disabled,
			Unhealthy: e.Unhealthy, Pending: e.Pending, AuthRequired: e.AuthRequired,
		}}, true
	case bus.RunTokensUpdated:
		return Event{Type: "run_tokens", Data: RunTokensData{Up: e.Up, Down: e.Down}}, true
	case bus.KeepAliveUpdated:
		return Event{Type: "keepalive", Data: KeepAliveData{Pings: e.Pings, CostUSD: e.CostUSD, SavedUSD: e.SavedUSD}}, true
	case bus.SessionCostUpdated:
		return Event{Type: "session_cost", Data: SessionCostData{CostUSD: e.TotalUSD}}, true
	case bus.ReadCursorMoved:
		return Event{Type: "read_cursor", Data: ReadCursorData{MsgID: e.MsgID}}, true
	case bus.CacheUsageUpdated:
		return Event{Type: "cache_usage", Data: cacheUsageData(e.Summary)}, true
	case bus.RateLimitUpdated:
		rl := e.RateLimit
		return Event{Type: "ratelimit", Data: RateLimitData{
			Status:              rl.Status,
			RepresentativeClaim: rl.RepresentativeClaim,
			OnOverage:           rl.OnOverage(),
			FiveHourPct:         pctOf(rl.FiveHourUtil),
			FiveHourResetAt:     rl.FiveHourResetAt,
			SevenDayResetAt:     rl.SevenDayResetAt,
			SevenDayPct:         pctOf(rl.SevenDayUtil),
			OveragePct:          pctOf(rl.OverageUtil),
			Provider:            e.Provider,
		}}, true
	case bus.ConfigChanged:
		return Event{Type: "config_change", Data: ConfigChangeData{
			Model: e.Model, Provider: e.Provider, Thinking: e.Thinking,
			PermissionMode: e.PermissionMode, PathScope: e.PathScope,
			CompactAt: e.CompactAt, ContextWindow: e.ContextWindow,
			Fast: e.Fast, FastSupported: e.FastSupported, FastNote: e.FastNote,
			Daybreak: e.Daybreak, DaybreakSupported: e.DaybreakSupported,
		}}, true
	case bus.GoalChanged:
		return Event{Type: "goal_change", Data: GoalChangeData{
			Active: e.Active, Objective: e.Objective, WorkDir: e.WorkDir,
			Iteration: e.Iteration, Stalled: e.Stalled,
		}}, true
	case bus.GoalIterationEnded:
		return Event{Type: "goal_iteration", Data: GoalIterationData{
			Iteration: e.Iteration, Satisfied: e.Satisfied, Feedback: e.Feedback,
		}}, true
	case bus.GoalVerifyStarted:
		return Event{Type: "goal_verify", Data: map[string]any{
			"active": true, "iteration": e.Iteration,
		}}, true
	case bus.GoalVerifyEnded:
		return Event{Type: "goal_verify", Data: map[string]any{
			"active": e.Verifying, "iteration": e.Iteration,
		}}, true
	case bus.GoalEnded:
		return Event{Type: "goal_end", Data: GoalEndData{Reason: e.Reason}}, true
	case bus.CommandExecuted:
		messages, truncated := limitInitHistory(e.Messages)
		return Event{Type: "command", Data: CommandData{
			Command: e.Command, Messages: messages, HistoryTruncated: truncated,
		}}, true
	case queuedReaction:
		return Event{Type: "reaction_queued", Data: e}, true
	case bus.Steered:
		if reaction := core.ReactionFromCustom(e.Custom); reaction != nil {
			return Event{Type: "reaction", Data: deliveredReaction{Reaction: *reaction, MsgID: e.MsgID}}, true
		}
		data := SteerData{ID: e.ID, MsgID: e.MsgID, Timestamp: e.Timestamp, Text: truncateHistoryString(e.Text), Custom: projectWSMessageCustom(e.Custom)}
		if len(e.Content) > 0 {
			// Same history projection as UserMessageAppended, so an attached
			// image travels bounded (inline payloads stripped to references)
			// instead of blowing up the frame.
			sanitized, _ := sanitizeHistoryMessage(core.WrapMessage(core.NewUserMessageWithContent(e.Content)))
			data.Content = sanitized.Content
		}
		return Event{Type: "steer", Data: data}, true
	case bus.UserMessageAppended:
		if reaction := core.ReactionFromCustom(e.Custom); reaction != nil {
			return Event{Type: "reaction", Data: deliveredReaction{Reaction: *reaction, MsgID: e.MsgID}}, true
		}
		data := UserMessageData{MsgID: e.MsgID, Timestamp: e.Timestamp, Text: truncateHistoryString(e.Text), Custom: projectWSMessageCustom(e.Custom)}
		if len(e.Content) > 0 {
			// Reuse the history projection so inline attachment payloads and
			// oversized text are bounded exactly as on reconnect.
			sanitized, _ := sanitizeHistoryMessage(core.WrapMessage(core.NewUserMessageWithContent(e.Content)))
			data.Content = sanitized.Content
		}
		return Event{Type: "user_message", Data: data}, true
	case bus.SteerQueued:
		if e.Incoming {
			label := incomingLabel(e.Custom)
			return Event{Type: "steer_queued", Data: SteerQueuedData{ID: e.ID, Text: label, NonRecallable: true, System: true, Label: label}}, true
		}
		return Event{Type: "steer_queued", Data: SteerQueuedData{ID: e.ID, Text: truncateHistoryString(e.Text), NonRecallable: !e.Recallable, Redirect: e.Redirect}}, true
	case bus.CommandQueued:
		return Event{Type: "command_queued", Data: CommandQueuedData{ID: e.ID, Raw: e.Raw}}, true
	case bus.CommandDequeued:
		return Event{Type: "command_dequeued", Data: CommandDequeuedData{ID: e.ID, Raw: e.Raw, Executed: e.Executed, Err: e.Err}}, true
	case bus.SteersCanceled:
		data := map[string]any{"discarded_steer_ids": e.SteerIDs}
		if e.StopID != "" {
			data["stop_id"] = e.StopID
		}
		if e.RecallID != "" {
			data["recall_id"] = e.RecallID
		}
		return Event{Type: "steers_canceled", Data: data}, true
	case bus.SteersRedirected:
		return Event{Type: "steers_redirected", Data: map[string]any{"steer_ids": e.SteerIDs}}, true
	case bus.AutoVerifyStarted:
		return Event{Type: "auto_verify_start", Data: map[string]any{
			"dir": e.Dir, "manual": e.Manual,
		}}, true
	case bus.AutoVerifyEnded:
		data := map[string]any{"all_pass": e.AllPass, "summary": e.Summary}
		if e.Err != nil {
			data["error"] = e.Err.Error()
		}
		return Event{Type: "auto_verify_end", Data: data}, true
	case bus.PermissionRequested:
		return Event{Type: "permission_request", Data: PermissionData{
			ID: e.ID, RunGen: e.RunGen, ToolName: e.ToolName, Args: e.Args,
			AllowPattern: e.AllowPattern,
		}}, true
	case bus.PermissionResolved:
		return Event{Type: "permission_resolved", Data: PromptResolvedData{ID: e.ID}}, true
	case bus.AskUserRequested:
		data := map[string]any{
			"id": e.ID, "run_gen": e.RunGen, "questions": e.Questions,
			"requires_tap": e.RequiresTap,
		}
		if e.Async {
			data["async"] = true
		}
		if !e.CallAt.IsZero() {
			data["call_at"] = e.CallAt.UTC()
		}
		if e.CallState != "" {
			data["call_state"] = e.CallState
		}
		if e.WithOwner != "" {
			data["with_owner"], data["owner_due"], data["raised"] = e.WithOwner, e.OwnerDue, e.Raised
		}
		if e.Passed != "" {
			data["passed"] = e.Passed
		}
		return Event{Type: "ask_user", Data: data}, true
	case bus.AskUserResolved:
		return Event{Type: "ask_resolved", Data: PromptResolvedData{ID: e.ID}}, true
	case bus.SecretRequested:
		return Event{Type: "secret_request", Data: e.Request}, true
	case bus.SecretResolved:
		return Event{Type: "secret_resolved", Data: PromptResolvedData{ID: e.ID}}, true
	case bus.SubagentCountChanged:
		return Event{Type: "subagent_count", Data: SubagentCountData{Count: e.Count}}, true
	case bus.SubagentCompleted:
		return Event{Type: "subagent_complete", Data: SubagentCompleteData{
			JobID: e.JobID, Task: e.Task, Status: e.Status, Text: e.Text,
		}}, true
	case bus.SubagentStarted:
		data := SubagentStartData{
			JobID: e.JobID, OriginToolCallID: e.OriginToolCallID, Task: e.Task, Title: e.Title, Model: e.Model, Thinking: e.Thinking, Async: e.Async, AccentIndex: e.AccentIndex,
			Daybreak: e.Daybreak,
		}
		if !e.StartedAt.IsZero() {
			data.StartedAtMs = e.StartedAt.UnixMilli()
		}
		return Event{Type: "subagent_start", Data: data}, true
	case bus.SubagentTitleChanged:
		return Event{Type: "subagent_title", Data: map[string]string{"job_id": e.JobID, "title": e.Title}}, true
	case bus.SubagentUsage:
		var inputTok, outputTok int
		if e.Usage != nil {
			inputTok = e.Usage.Input
			outputTok = e.Usage.Output
		}
		return Event{Type: "subagent_usage", Data: SubagentUsageData{
			JobID: e.JobID, InputTokens: inputTok, OutputTokens: outputTok, CostUSD: e.CostUSD,
			ContextPercent: e.ContextPercent,
		}}, true
	case bus.SubagentEnded:
		var inputTok, outputTok int
		if e.Usage != nil {
			inputTok = e.Usage.Input
			outputTok = e.Usage.Output
		}
		data := SubagentEndData{
			JobID: e.JobID, Task: truncateSubagentTask(e.Task), Async: e.Async, Status: e.Status,
			Result: truncateSubagentOutcome(e.Result), Error: truncateSubagentOutcome(e.Error),
			InputTokens: inputTok, OutputTokens: outputTok, CostUSD: e.CostUSD,
		}
		data.Excerpt = data.Result != e.Result || data.Error != e.Error
		if !e.FinishedAt.IsZero() {
			data.FinishedAtMs = e.FinishedAt.UnixMilli()
		}
		return Event{Type: "subagent_end", Data: data}, true
	case bus.SubagentEvent:
		inner, ok := wsEventFromBus(e.Inner)
		if !ok {
			return Event{}, false
		}
		return Event{Type: "subagent_event", Data: SubagentEventData{
			JobID: e.JobID, Event: &inner,
		}}, true
	case bus.BashJobStarted:
		return Event{Type: "bash_job_start", Data: BashJobStartData{JobID: e.JobID, OwnerAgentID: e.OwnerAgentID, Command: e.Command, CWD: e.CWD}}, true
	case bus.BashJobOutput:
		return Event{Type: "bash_job_output", Data: BashJobOutputData{JobID: e.JobID, OwnerAgentID: e.OwnerAgentID, Delta: e.Delta}}, true
	case bus.BashJobEnded:
		return Event{Type: "bash_job_end", Data: BashJobEndData{JobID: e.JobID, OwnerAgentID: e.OwnerAgentID, Status: e.Status, Output: e.Output}}, true
	case bus.BashCompleted:
		return Event{Type: "bash_complete", Data: BashCompleteData{
			JobID: e.JobID, OwnerAgentID: e.OwnerAgentID, Command: e.Command, Status: e.Status, Text: e.Text,
		}}, true
	case bus.CompactionStarted:
		return Event{Type: "compaction_start"}, true
	case bus.BackgroundCompactionChanged:
		return Event{Type: "background_compaction_state", Data: e.State}, true
	case bus.CompactionEnded:
		data := CompactionEndData{Background: e.Background}
		if e.Background && e.Err != nil {
			data.Error = e.Err.Error()
		}
		if e.Marker != nil {
			marker, _ := sanitizeHistoryMessage(*e.Marker)
			data.Marker = &marker
		}
		return Event{Type: "compaction_end", Data: data}, true
	case bus.ContextTrimmed:
		// Only the marker crosses. The event's Originals field is the
		// untrimmed conversation the syncer needs on the server side, and has
		// no business on the wire. The marker carries the MsgID the reloaded
		// transcript uses for the same line, so a live client and a reload
		// agree on one identity for it.
		data := ContextTrimmedData{}
		if e.Marker != nil {
			marker, _ := sanitizeHistoryMessage(*e.Marker)
			data.Marker = &marker
		}
		return Event{Type: "context_trim", Data: data}, true
	default:
		return Event{}, false
	}
}

// projectWSMessageCustom is a second transport boundary for callers that
// publish bus events directly. It mirrors bus.projectLiveCustom's allowlist,
// plus the keys only reconnect history carries: bus events project live user
// and steer messages, this one also projects tool results.
func projectWSMessageCustom(custom map[string]any) map[string]any {
	if r := core.ReactionFromCustom(custom); r != nil {
		return r.Custom()
	}
	// The acknowledgement of an asynchronous ask_user: the client must tell a
	// posted question from an answered one.
	if custom["question_state"] == "open" {
		if id, ok := custom["question_id"].(string); ok && id != "" {
			return map[string]any{"question_id": id, "question_state": "open"}
		}
	}
	// Who answered an ask_user labels its card; it is the record, so the
	// client never has to guess it from the answer's text.
	if r, ok := askuser.ResponderFromCustom(custom[askuser.CustomKey]); ok && custom["source"] != "question_answer" {
		return map[string]any{askuser.CustomKey: r}
	}
	// An apply_patch's per-file diffs are what its card shows; the tool bounds
	// them (patchDisplayMaxBytes) so they cross this boundary as recorded.
	if files, ok := custom[core.CustomKeyPatchFiles]; ok {
		return map[string]any{core.CustomKeyPatchFiles: files}
	}
	// The trim marker is a session_event like the compaction one, but carries
	// only counters: the elided content itself never crosses.
	if marker, _ := custom["type"].(string); marker == "trim_marker" {
		projected := map[string]any{"type": marker}
		if custom["kind"] == "cold_return" {
			projected["kind"] = "cold_return"
		}
		for _, key := range []string{"results", "tokens_removed"} {
			if n, ok := custom[key].(int); ok {
				projected[key] = n
			}
		}
		return projected
	}
	if marker, _ := custom["type"].(string); marker == "fresh_marker" {
		projected := map[string]any{"type": marker}
		if id, ok := custom["first_kept_msg_id"].(string); ok {
			projected["first_kept_msg_id"] = id
		}
		for _, key := range []string{"tokens_before", "tokens_after"} {
			if n, ok := custom[key].(int); ok {
				projected[key] = n
			}
		}
		return projected
	}
	if marker, _ := custom["type"].(string); marker == "compaction_marker" {
		projected := map[string]any{"type": marker}
		if summary, ok := custom["summary"].(string); ok {
			projected["summary"] = truncateHistoryString(summary)
		}
		if tokens, ok := custom["tokens_before"].(int); ok {
			projected["tokens_before"] = tokens
		}
		for _, key := range []string{"read_files", "modified_files"} {
			if files, ok := custom[key].([]string); ok {
				projected[key] = append([]string(nil), files...)
			}
		}
		return projected
	}
	// A subagent launch result carries the job it spawned. The tool call ID is
	// the provider's, so this annotation is the only link from the launch row
	// to the child; without it a reconnected client cannot tell the launch and
	// the completion apart and draws both, the second one pointing at a
	// conversation it cannot open.
	jobID, _ := custom["subagent_job_id"].(string)
	source, _ := custom["source"].(string)
	if source == "" {
		// A skill invoked before skills started a run: custom.skill alone.
		if command, ok := core.SkillInvocation(custom); ok {
			return map[string]any{"source": "skill", "skill": custom["skill"], "skill_command": command}
		}
		if jobID == "" {
			return nil
		}
		return map[string]any{"subagent_job_id": jobID}
	}
	projected := map[string]any{"source": source}
	if jobID != "" {
		projected["subagent_job_id"] = jobID
	}
	// The skill name labels a slash-launched fork's row; without it the launch
	// renders as an unnamed subagent.
	if source == "skill_fork" {
		if name, ok := custom["skill"].(string); ok && name != "" {
			projected["skill"] = name
		}
	}
	// A user-invoked inline skill: the row names the skill and what the user
	// typed after it; the SKILL.md itself is the message body.
	if source == "skill" {
		if name, ok := custom["skill"].(string); ok && name != "" {
			projected["skill"] = name
		}
		if args, ok := custom["skill_args"].(string); ok && args != "" {
			projected["skill_args"] = args
		}
		if command, ok := core.SkillInvocation(custom); ok {
			projected["skill_command"] = command
		}
	}
	if source == "secret_batch" {
		switch aliases := custom["secret_aliases"].(type) {
		case []string:
			projected["secret_aliases"] = append([]string(nil), aliases...)
		case []any:
			values := make([]string, 0, len(aliases))
			for _, alias := range aliases {
				if value, ok := alias.(string); ok {
					values = append(values, value)
				}
			}
			projected["secret_aliases"] = values
		}
	}
	// The late answer to an asynchronous question: who answered and what is
	// metadata, so the client never parses the provider-facing XML.
	if source == "question_answer" {
		for _, key := range []string{"question_id", "event_id", "asked_at", "answered_at"} {
			if value, ok := custom[key].(string); ok {
				projected[key] = value
			}
		}
		projectQuestionAnswer(custom, projected)
	}
	if source == "event" {
		for _, key := range []string{"id", "source_name", "title"} {
			if value, ok := custom[key].(string); ok {
				projected[key] = value
			}
		}
		if autorun, ok := custom["autorun"].(bool); ok {
			projected["autorun"] = autorun
		}
		if steer, ok := custom["steer"].(bool); ok {
			projected["steer"] = steer
		}
		projectOwnerMessage(custom, projected)
		projectQuestionMessage(custom, projected)
	}
	// A scheduled prompt names when it was meant to run and when it did, so
	// the transcript can tell it from a message the user typed.
	if source == "schedule" {
		for _, key := range []string{"scheduled_for", "delivered_at"} {
			if value, ok := custom[key].(string); ok {
				projected[key] = value
			}
		}
	}
	// A heartbeat carries its beat id (the server confirms delivery by it) and
	// how many facts woke the owner.
	if source == "heartbeat" {
		if beat, ok := custom["beat"].(string); ok && beat != "" {
			projected["beat"] = beat
		}
		switch facts := custom["facts"].(type) {
		case int:
			projected["facts"] = facts
		case float64:
			projected["facts"] = int(facts)
		}
	}
	// A message a remote MCP client sent names the client.
	if source == core.SourceRemoteMCP {
		if value, ok := custom["client_name"].(string); ok {
			projected["client_name"] = value
		}
	}
	// A message an owner sent into one of its sessions names the owner, so
	// the transcript can say who wrote it after any reconnect.
	if source == "owner" {
		for _, key := range []string{"owner_id", "owner_name"} {
			if value, ok := custom[key].(string); ok {
				projected[key] = value
			}
		}
	}
	// A question a voice delegate asked this session during a call. Both keys
	// are what the transcript block is built from: the call groups every
	// exchange of one call into a single block, and the question is the text
	// the delegate actually spoke — the message body is the prompt wrapper
	// around it, which nobody should have to read five days later.
	if source == "voice_call" {
		if callID, ok := custom["call_id"].(string); ok && callID != "" {
			projected["call_id"] = callID
		}
		if question, ok := custom["question"].(string); ok && question != "" {
			projected["question"] = truncateHistoryString(question)
		}
		// Which record of the call this is (brief, question, relay, minutes),
		// its admission identity, and for a relay the voice model's summary,
		// labeled as such: none of them is a message the user typed.
		for _, key := range []string{"kind", "delivery_id", "provider"} {
			if value, ok := custom[key].(string); ok && value != "" {
				projected[key] = value
			}
		}
		if custom["kind"] == "minutes" {
			if items := voiceMinutesFromCustom(custom); items != nil {
				projected["minutes"] = items
			}
		}
		if summary, ok := custom["model_summary"].(string); ok && summary != "" {
			projected["model_summary"] = truncateHistoryString(summary)
		}
	}
	// A batch of reports carries which sessions it is about: the block opens
	// each of them. Stored as []map[string]string when delivered live, and as
	// []any once read back from the transcript on disk.
	if source == "report" {
		switch count := custom["count"].(type) {
		case int:
			projected["count"] = count
		case float64:
			projected["count"] = int(count)
		}
		switch list := custom["sessions"].(type) {
		case []map[string]string:
			out := make([]map[string]string, 0, len(list))
			for _, item := range list {
				out = append(out, map[string]string{"id": item["id"], "title": item["title"], "status": item["status"], "origin": item["origin"]})
			}
			projected["sessions"] = out
		case []any:
			out := make([]map[string]string, 0, len(list))
			for _, raw := range list {
				item, _ := raw.(map[string]any)
				id, _ := item["id"].(string)
				title, _ := item["title"].(string)
				status, _ := item["status"].(string)
				origin, _ := item["origin"].(string)
				if id != "" {
					out = append(out, map[string]string{"id": id, "title": title, "status": status, "origin": origin})
				}
			}
			projected["sessions"] = out
		}
	}
	return projected
}

// projectQuestionAnswer copies the recorded answers and responder of a
// question_answer message; they are []string live and []any after a reload.
func projectQuestionAnswer(custom, projected map[string]any) {
	for _, key := range []string{"answers", "questions", "asked_as"} {
		switch list := custom[key].(type) {
		case []string:
			projected[key] = append([]string(nil), list...)
		case []any:
			out := make([]string, 0, len(list))
			for _, a := range list {
				s, _ := a.(string)
				out = append(out, s)
			}
			projected[key] = out
		}
	}
	if r, ok := askuser.ResponderFromCustom(custom[askuser.CustomKey]); ok {
		projected[askuser.CustomKey] = r
	}
}

// wsLossyEventTypes are streaming deltas that may be dropped under backpressure
// without corrupting UI state (the authoritative message_end/tool_end follows).
var wsLossyEventTypes = map[string]bool{
	"text_delta":      true,
	"thinking_delta":  true,
	"tool_update":     true,
	"tool_call_delta": true,
	"bash_job_output": true,
	"subagent_usage":  true,
}

// countImageContent returns how many image blocks a steer's content carries, so
// a reconnecting client can badge the chip (the base64 payload itself is not
// re-transported in the snapshot).
func countImageContent(content []core.Content) int {
	n := 0
	for _, c := range content {
		if c.Type == "image" {
			n++
		}
	}
	return n
}

// isLossyWsEvent reports whether e can be safely dropped on channel overflow.
// A subagent_event is lossy iff the event it wraps is lossy.
func isLossyWsEvent(e Event) bool {
	if e.Type == "subagent_event" {
		if d, ok := e.Data.(SubagentEventData); ok && d.Event != nil {
			return isLossyWsEvent(*d.Event)
		}
		return false
	}
	return wsLossyEventTypes[e.Type]
}

// wsDeltaWindow is how long the session socket gathers streaming deltas into
// one frame after sending one. Each frame costs a JSON envelope, a frame
// header and a deflate pass with no shared context, often bigger than the
// delta itself; 20 ms is below what a reader can see.
const wsDeltaWindow = 20 * time.Millisecond

// coalescibleWsEvent reports the delta types mergeWsDelta can fold.
func coalescibleWsEvent(t string) bool {
	switch t {
	case "text_delta", "thinking_delta", "tool_update", "tool_call_delta":
		return true
	}
	return false
}

// mergeWsDelta folds next into held when the client would end up with the
// same state either way: text, thinking and tool output deltas are appended
// by every client, and a tool_call_delta carries the call's whole partial
// args, so the newer one replaces the older. The merged event takes next's
// sequence, the last one it covers.
func mergeWsDelta(held *Event, next Event) bool {
	if held.Type != next.Type {
		return false
	}
	switch held.Type {
	case "text_delta", "thinking_delta":
		h, ok1 := held.Data.(DeltaData)
		n, ok2 := next.Data.(DeltaData)
		if !ok1 || !ok2 {
			return false
		}
		held.Data = DeltaData{Delta: h.Delta + n.Delta}
	case "tool_update":
		h, ok1 := held.Data.(ToolUpdateData)
		n, ok2 := next.Data.(ToolUpdateData)
		if !ok1 || !ok2 || h.ToolCallID != n.ToolCallID {
			return false
		}
		held.Data = ToolUpdateData{ToolCallID: h.ToolCallID, Delta: h.Delta + n.Delta}
	case "tool_call_delta":
		h, ok1 := held.Data.(ToolCallDeltaData)
		n, ok2 := next.Data.(ToolCallDeltaData)
		if !ok1 || !ok2 || h.ToolCallID != n.ToolCallID {
			return false
		}
		held.Data = n
	default:
		return false
	}
	held.Seq = next.Seq
	return true
}

// streamV2Event trims, for a client that announced stream=2, the text it
// already has: a message_end's text when every delta of it reached this
// socket (the client keeps what it streamed), and run_end's final text, which
// no client reads. Older clients keep receiving both.
func streamV2Event(e Event) Event {
	switch e.Type {
	case "message_end":
		if d, ok := e.Data.(MessageEndData); ok && e.textStreamed {
			d.Text = ""
			e.Data = d
		}
	case "run_end":
		if d, ok := e.Data.(RunEndData); ok {
			d.Text = ""
			e.Data = d
		}
	}
	return e
}

func fnv64a(s string) uint64 {
	h := fnv.New64a()
	_, _ = io.WriteString(h, s)
	return h.Sum64()
}

// Events returns the read-only channel for the WS writer loop.
func (r *wsReactor) Events() <-chan Event {
	return r.ch
}

// Done returns a channel that's closed when the reactor shuts down.
// Use in select alongside Events() to detect shutdown.
func (r *wsReactor) Done() <-chan struct{} {
	return r.done
}

// cleanup unsubscribes from all events. Idempotent.
// We close done (stops sends) then unsubscribe (stops new events).
// We do NOT close ch — the reader exits via <-r.done in the select.
// Closing ch would race with concurrent sends and cause panics.
func (r *wsReactor) cleanup() {
	r.once.Do(func() {
		close(r.done)
		for _, unsub := range r.unsubs {
			unsub()
		}
	})
}

// buildInitData constructs the WS init payload from bus queries. The streaming
// aggregate and live tool calls are captured atomically with the sequence cut.
// sinceMsg, when non-empty, requests a validated delta resume from that entry.
func buildInitData(sess *ManagedSession, streaming bus.StreamingAggregate, liveTools []bus.LiveToolCall, sinceMsg string) InitData {
	b := sess.runtime.Bus

	// Use display messages (full history from tree) instead of agent messages.
	// A validated delta is used only when its entire suffix fits the same mobile
	// bounds as a normal init. Truncating a suffix would silently leave a hole in
	// the cached transcript, so it deliberately fails closed to a full snapshot.
	var msgs []core.AgentMessage
	var historyTruncated bool
	historyBefore := ""
	deltaBase := ""
	// outcomesSince dates the transcript the client already holds on a validated
	// delta, so only terminal subagent cards finished after it are re-sent. Zero
	// means "send them all" (full snapshot, or an anchor without a timestamp).
	var outcomesSince time.Time
	if sinceMsg != "" {
		if delta, err := bus.QueryTyped[bus.GetDisplayMessagesSince, bus.DisplayMessagesSince](b, bus.GetDisplayMessagesSince{EntryID: sinceMsg}); err == nil && delta.Valid {
			// A delta extends an already-present transcript, so it may legitimately
			// begin with results for calls in the client's prefix.
			if bounded, truncated := limitHistoryDelta(delta.Messages); !truncated {
				msgs, deltaBase = bounded, sinceMsg
				if !delta.EntryAt.IsZero() {
					outcomesSince = delta.EntryAt.Add(-outcomeResendGrace)
				}
			}
		}
	}
	if deltaBase == "" {
		full, _ := bus.QueryTyped[bus.GetDisplayMessages, []core.AgentMessage](b, bus.GetDisplayMessages{})
		msgs, historyTruncated = limitInitTail(full)
		if historyTruncated && len(msgs) > 0 {
			historyBefore = msgs[0].MsgID
		}
	}
	state, _ := bus.QueryTyped[bus.GetSessionState, string](b, bus.GetSessionState{})
	stateErr, _ := bus.QueryTyped[bus.GetSessionError, string](b, bus.GetSessionError{})
	stateErrDetail, _ := bus.QueryTyped[bus.GetSessionErrorDetail, *core.ProviderErrorDetail](b, bus.GetSessionErrorDetail{})
	ctxPct, _ := bus.QueryTyped[bus.GetContextUsage, int](b, bus.GetContextUsage{})
	compactAt, _ := bus.QueryTyped[bus.GetCompactAt, int](b, bus.GetCompactAt{})
	compactAtMin, _ := bus.QueryTyped[bus.GetCompactAtFloor, int](b, bus.GetCompactAtFloor{})
	initModel, _ := bus.QueryTyped[bus.GetModel, core.Model](b, bus.GetModel{})
	initFast, initDaybreak := false, false
	if agent := sess.runtime.Context().Agent; agent != nil {
		initFast = agent.Fast()
		initDaybreak = agent.Daybreak()
	}
	permMode, _ := bus.QueryTyped[bus.GetPermissionMode, string](b, bus.GetPermissionMode{})
	pending, _ := bus.QueryTyped[bus.GetPendingApproval, bus.PendingApprovalInfo](b, bus.GetPendingApproval{})
	pathInfo, _ := bus.QueryTyped[bus.GetPathPolicy, bus.PathPolicyInfo](b, bus.GetPathPolicy{})
	// Read bash jobs before subagents. GetSubagents retains terminal owners of
	// its current bash snapshot, so this ordering keeps every bash included in
	// this init payload routable to a real owner.
	bashJobs, _ := bus.QueryTyped[bus.GetBashJobs, []bus.BashJobSnapshot](b, bus.GetBashJobs{})
	subagents, _ := bus.QueryTyped[bus.GetSubagents, []bus.SubagentSnapshot](b, bus.GetSubagents{})
	for i := range subagents {
		subagents[i].ProviderExecution = streaming.SubagentProviderExecutions[subagents[i].JobID]
	}
	goalInfo, _ := bus.QueryTyped[bus.GetGoal, bus.GoalInfo](b, bus.GetGoal{})
	cost, _ := bus.QueryTyped[bus.GetSessionCost, float64](b, bus.GetSessionCost{})
	cacheUsage, _ := bus.QueryTyped[bus.GetCacheUsage, core.CacheUsageSummary](b, bus.GetCacheUsage{})
	runTokens, _ := bus.QueryTyped[bus.GetRunTokens, bus.RunTokens](b, bus.GetRunTokens{})
	compacting, _ := bus.QueryTyped[bus.GetCompacting, bool](b, bus.GetCompacting{})
	bgCompaction, _ := bus.QueryTyped[bus.GetBackgroundCompaction, core.BackgroundCompactionState](b, bus.GetBackgroundCompaction{})
	autoVerifying, _ := bus.QueryTyped[bus.GetAutoVerifying, bool](b, bus.GetAutoVerifying{})
	pendingSteers, _ := bus.QueryTyped[bus.GetPendingSteers, []core.SteerItem](b, bus.GetPendingSteers{})

	data := InitData{
		ProviderExecution:    streaming.ProviderExecution,
		ServerInstance:       sess.serverInstance,
		AttentionNamespace:   sess.attentionNamespace,
		Messages:             msgs,
		HistoryTruncated:     historyTruncated,
		HistoryBefore:        historyBefore,
		DeltaBase:            deltaBase,
		State:                state,
		Error:                stateErr,
		ErrorDetail:          stateErrDetail,
		ContextPercent:       ctxPct,
		ContextWindow:        sess.contextWindow(initModel),
		CompactAt:            compactAt,
		CompactAtMin:         compactAtMin,
		PermissionMode:       permMode,
		Fast:                 initFast,
		FastSupported:        core.SupportsFast(initModel.ID),
		FastNote:             core.FastNote(initModel.ID),
		Daybreak:             initDaybreak,
		DaybreakSupported:    sess.daybreakAvailability().Sendable(initModel),
		PathScope:            pathInfo.Scope,
		CostUSD:              cost,
		CacheUsage:           cacheUsageData(cacheUsage),
		RunTokensUp:          runTokens.Up,
		RunTokensDown:        runTokens.Down,
		Compacting:           compacting,
		BackgroundCompaction: bgCompaction,
		AutoVerifying:        autoVerifying,
		StreamingText:        truncateHistoryString(streaming.Text),
		StreamingThinking:    truncateHistoryString(streaming.Thinking),
		LiveTools:            liveToolInitData(liveTools),
	}

	// Read the run anchor from the runtime's synchronous state. The cache-clock
	// subscriber is asynchronous, so using its copy here could omit an anchor
	// for a RunStarted already included by this snapshot's sequence cut.
	runStartedAt := sess.runtime.Context().RunStartedAt()
	if !runStartedAt.IsZero() && (state == string(StateRunning) || state == string(StatePermission)) {
		data.RunStartedAtMs = runStartedAt.UnixMilli()
	}

	data.Reactions = transcriptReactions(msgs)
	// A tool may have completed before its batch appends results to history.
	for _, call := range liveTools {
		if call.Reaction != nil {
			data.Reactions = append(data.Reactions, *call.Reaction)
		}
	}
	if len(pendingSteers) > 0 {
		data.PendingSteers = make([]PendingSteerData, 0, len(pendingSteers))
		for _, s := range pendingSteers {
			if reaction := core.ReactionFromCustom(s.Custom); reaction != nil {
				data.PendingReactions = append(data.PendingReactions, queuedReaction{*reaction, s.ID})
				continue
			}
			entry := PendingSteerData{
				ID:              s.ID,
				Text:            s.Text,
				Command:         s.IsBarrier(),
				Images:          countImageContent(s.Content),
				NonRecallable:   isAdmissionReceipt(s.Custom),
				SessionMentions: steerSessionMentions(s),
				Redirect:        s.Redirect,
				Automatic:       !s.IsBarrier() && !agent.IsInstruction(s),
			}
			if s.IsIncoming() {
				// The agent's prompt (with its "arrived from outside moa"
				// preamble) never reaches the queue marker.
				entry.Label = incomingLabel(s.Custom)
				entry.Text, entry.System, entry.NonRecallable = entry.Label, true, true
			}
			if label, ok := voiceQueuedText(s.Custom); ok {
				// The call's records read as what they are, never as the
				// prompt wrapped around them, and are not the owner's text.
				if label == "" {
					continue
				}
				entry.Text, entry.NonRecallable = truncateHistoryString(label), true
			}
			data.PendingSteers = append(data.PendingSteers, entry)
		}
	}

	data.Subagents = liveSubagentInitData(subagents)
	// Terminal outcomes are persisted separately from parent model delivery:
	// an async result consumed by subagent_wait never creates a notification
	// prompt, but its completed/failed card must survive reload just the same.
	if sess.persister != nil {
		store := sess.persister.subagentStore(sess.ID)
		transcripts, err := store.ListSummaries()
		if err == nil && len(transcripts) > 0 {
			// A card is rendered against the launch row that spawned it. One
			// whose launch sits outside this payload has nothing to attach to,
			// so the client appends it after the last message instead — and in
			// a long session every card in the cap can miss at once, which
			// reads as a run of unrelated subagents at the end of the
			// transcript. The launch row is durable history, so skipping a card
			// here does not lose it: paging back to its turn renders it in
			// place.
			launched := launchedSubagentJobIDs(msgs)
			// ListSummaries is newest-finished first, so the cap is applied by
			// walking it in that order and stopping; the chronological order the
			// client expects is restored by sortSubagentOutcomes below.
			data.SubagentOutcomes = make([]SubagentEndData, 0, min(len(transcripts), initSubagentOutcomeLimit))
			for _, transcript := range transcripts {
				if len(data.SubagentOutcomes) >= initSubagentOutcomeLimit {
					break
				}
				if transcript.Status != "completed" && transcript.Status != "failed" && transcript.Status != "cancelled" {
					continue
				}
				if !launched[transcript.JobID] {
					continue
				}
				// On a validated delta the client already holds every card that
				// finished before its cached tail, so re-sending them is pure
				// waste on exactly the connection that can least afford it.
				if !outcomesSince.IsZero() && !transcript.FinishedAt.IsZero() && !transcript.FinishedAt.After(outcomesSince) {
					continue
				}
				result, resultErr := persistedSubagentOutcome(transcript)
				// Legacy completed transcripts did not persist Result. Retain
				// their historical final-assistant fallback while streaming past
				// all messages instead of rebuilding the entire child transcript.
				if transcript.Status == "completed" && transcript.Result == "" {
					legacyResult, err := store.LegacyResult(transcript.JobID)
					if err != nil {
						continue
					}
					result = legacyResult
				}
				outcome := SubagentEndData{
					JobID: transcript.JobID, Task: truncateSubagentTask(transcript.Task), Title: truncateSubagentTask(transcript.Title), Async: transcript.Async,
					Status: transcript.Status, Result: truncateSubagentOutcome(result), Error: truncateSubagentOutcome(resultErr),
					CostUSD: transcript.CostUSD,
				}
				outcome.Excerpt = outcome.Result != result || outcome.Error != resultErr
				if !transcript.FinishedAt.IsZero() {
					outcome.FinishedAtMs = transcript.FinishedAt.UnixMilli()
				}
				if transcript.Usage != nil {
					outcome.InputTokens = transcript.Usage.Input
					outcome.OutputTokens = transcript.Usage.Output
				}
				data.SubagentOutcomes = append(data.SubagentOutcomes, outcome)
			}
		}
	}
	if len(data.SubagentOutcomes) > 1 {
		sortSubagentOutcomes(data.SubagentOutcomes)
	}
	if len(bashJobs) > 0 {
		data.BashJobs = make([]BashJobInitData, len(bashJobs))
		for i, job := range bashJobs {
			data.BashJobs[i] = BashJobInitData{JobID: job.JobID, OwnerAgentID: job.OwnerAgentID, Command: job.Command, CWD: job.CWD, Status: job.Status, Output: job.Output}
		}
	}

	data.PendingPermission, data.PendingAsk = pendingAttentionData(pending)
	if broker := sess.runtime.Context().SecretBroker; broker != nil {
		data.PendingSecretRequests = broker.Pending()
	}
	if goalInfo.Active {
		data.GoalActive = true
		data.GoalObjective = goalInfo.Objective
		data.GoalWorkDir = goalInfo.WorkDir
		data.GoalIteration = goalInfo.Iteration
		data.GoalStalled = goalInfo.Stalled
		data.GoalVerifying = goalInfo.Verifying
	}

	return data
}

func pendingAttentionData(pending bus.PendingApprovalInfo) (*PermissionData, *AskData) {
	var permissionData *PermissionData
	if pending.Permission != nil {
		permissionData = &PermissionData{
			ID:           pending.Permission.ID,
			ToolName:     pending.Permission.ToolName,
			Args:         pending.Permission.Args,
			AllowPattern: pending.Permission.AllowPattern,
		}
	}
	var askData *AskData
	if pending.Ask != nil {
		askData = &AskData{
			ID:          pending.Ask.ID,
			Questions:   pending.Ask.Questions,
			RequiresTap: pending.Ask.RequiresTap,
			Async:       pending.Ask.Async,
			AskOwner:    pending.Ask.AskOwner,
		}
	}
	return permissionData, askData
}

func launchedSubagentJobIDs(msgs []core.AgentMessage) map[string]bool {
	launched := make(map[string]bool)
	for _, msg := range msgs {
		if jobID, ok := msg.Custom["subagent_job_id"].(string); ok && jobID != "" {
			launched[jobID] = true
		}
	}
	return launched
}

func sortSubagentOutcomes(outcomes []SubagentEndData) {
	sort.SliceStable(outcomes, func(i, j int) bool {
		left, right := outcomes[i].FinishedAtMs, outcomes[j].FinishedAtMs
		if left == 0 {
			return false
		}
		if right == 0 {
			return true
		}
		return left < right
	})
}

// persistedSubagentOutcome reads the explicit terminal fields written by the
// structured lifecycle. Pre-change transcripts have neither: completed jobs
// can safely recover their result from the child's final assistant response;
// failed jobs deliberately remain empty because a partial assistant reply is
// not necessarily the failure error. The frontend retains any legacy parent
// notification text when this fallback is empty.
func persistedSubagentOutcome(transcript session.SubagentTranscript) (result, resultErr string) {
	result, resultErr = transcript.Result, transcript.Error
	if transcript.Status == "completed" && result == "" {
		result = core.ExtractFinalAssistantText(transcript.Messages)
	}
	return result, resultErr
}

// liveSubagentInitData projects the running children into the snapshot. Their
// transcripts share ONE aggregate budget rather than each receiving a full
// history's worth: ten running subagents used to be able to add ten megabytes
// on their own. The share is recomputed from what is left after each child, so
// a quiet child hands its unused bytes to the next one and the section total
// stays bounded no matter how many run. A child the user actually opens loads
// its complete transcript from the subagent endpoint.
func liveSubagentInitData(subagents []bus.SubagentSnapshot) []SubagentInitData {
	if len(subagents) == 0 {
		return nil
	}
	remainingBytes := initSubagentHistoryMaxBytes
	out := make([]SubagentInitData, len(subagents))
	for i, sa := range subagents {
		// The fair share of what is left, never more than a full ration: a quiet
		// child hands its unused bytes to the ones after it, but no single child
		// may absorb the entire remainder (which is what let the last child ship
		// hundreds of KB). The floor is the per-child guarantee and wins over
		// the aggregate target — see the constants' comment.
		share := max(min(remainingBytes/(len(subagents)-i), initSubagentHistoryMaxBytes/len(subagents)), initSubagentHistoryMinBytes)
		messages, _, usedBytes := limitHistoryTailSized(sa.Messages, share, initHistoryMaxMessages)
		remainingBytes = max(0, remainingBytes-usedBytes)
		sad := SubagentInitData{
			ProviderExecution: sa.ProviderExecution,
			JobID:             sa.JobID,
			OriginToolCallID:  sa.OriginToolCallID,
			Task:              truncateSubagentTask(sa.Task),
			Title:             truncateSubagentTask(sa.Title),
			Model:             sa.Model,
			Thinking:          sa.Thinking,
			Status:            sa.Status,
			Async:             sa.Async,
			Messages:          messages,
			LiveTools:         liveToolInitData(sa.LiveTools),
			ContextPercent:    sa.ContextPercent,
			AccentIndex:       sa.AccentIndex,
			Daybreak:          sa.Daybreak,
		}
		for _, steer := range sa.PendingSteers {
			sad.PendingSteers = append(sad.PendingSteers, PendingSteerData{ID: steer.ID, Text: steer.Text, Redirect: steer.Redirect, Automatic: !agent.IsInstruction(steer)})
		}
		if !sa.StartedAt.IsZero() {
			sad.StartedAtMs = sa.StartedAt.UnixMilli()
		}
		if sa.Usage != nil {
			sad.InputTokens = sa.Usage.Input
			sad.OutputTokens = sa.Usage.Output
		}
		sad.CostUSD = sa.CostUSD
		out[i] = sad
	}
	return out
}

// liveToolInitData projects the bus registry of in-flight tool calls into the
// snapshot payload, bounding what travels: only the args map is unbounded in
// principle (a write carries a whole file), so it is dropped wholesale when its
// encoding exceeds the same per-content budget the history projection uses.
// Dropping args still leaves the tool NAME, which is what the live row needs to
// stop saying "Calling"; shipping a megabyte of file body to a phone to render
// one line would not.
func liveToolInitData(calls []bus.LiveToolCall) []LiveToolInitData {
	if len(calls) == 0 {
		return nil
	}
	out := make([]LiveToolInitData, 0, len(calls))
	for _, c := range calls {
		if c.ToolCallID == "" {
			continue
		}
		d := LiveToolInitData{
			ToolCallID:     c.ToolCallID,
			ToolName:       c.ToolName,
			Args:           boundedLiveToolArgs(c.Args),
			Status:         c.Phase,
			Result:         truncateHistoryString(c.Result),
			AskResponder:   c.AskResponder,
			OpenQuestionID: c.OpenQuestionID,
			Images:         c.Images,
			PatchFiles:     c.PatchFiles,
			CallRequest:    c.CallRequest,
		}
		if !c.StartedAt.IsZero() {
			d.StartedAtMs = c.StartedAt.UnixMilli()
		}
		out = append(out, d)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// boundedLiveToolArgs returns the args map only when it is small enough to be
// worth sending; oversized (or unserializable) args are replaced by a marker so
// the client renders the row without a stale/huge object. Mirrors
// boundedHistoryMap, which does the same for historic tool-call arguments.
func boundedLiveToolArgs(args map[string]any) map[string]any {
	if len(args) == 0 {
		return nil
	}
	encoded, err := json.Marshal(args)
	if err != nil || len(encoded) > historyContentMaxBytes {
		return map[string]any{"_truncated": true}
	}
	return args
}

// encodedHistorySize is the JSON weight a projected message range adds to the
// payload. Used to charge a live subagent's transcript against the shared
// section budget, so the remaining children are sized by what is actually left.
func encodedHistorySize(messages []core.AgentMessage) int {
	if len(messages) == 0 {
		return 0
	}
	encoded, err := json.Marshal(messages)
	if err != nil {
		return 0
	}
	return len(encoded)
}

// limitInitHistory returns a bounded, recent display tail. It also removes
// large inline attachment payloads and bounds individual text blocks: sending
// a whole historic image or pasted file to a phone is neither useful nor safe.
func limitInitHistory(messages []core.AgentMessage) ([]core.AgentMessage, bool) {
	return limitInitHistoryWithin(messages, initHistoryMaxBytes)
}

// limitInitHistoryWithin is limitInitHistory with an explicit byte budget, used
// by the live-subagent section to share one budget across every child instead
// of granting each of them a full history's worth.
func limitInitHistoryWithin(messages []core.AgentMessage, maxBytes int) ([]core.AgentMessage, bool) {
	return limitHistoryTail(messages, maxBytes, initHistoryMaxMessages)
}

// limitInitTail is the display tail of a full session init.
func limitInitTail(messages []core.AgentMessage) ([]core.AgentMessage, bool) {
	return limitHistoryTail(messages, initHistoryMaxBytes, initFullTailMaxMessages)
}

func limitHistoryTail(messages []core.AgentMessage, maxBytes, maxMessages int) ([]core.AgentMessage, bool) {
	bounded, truncated, _ := limitHistoryTailSized(messages, maxBytes, maxMessages)
	return bounded, truncated
}

// limitHistoryTailSized sanitizes the newest display tail in a single backward
// pass, returning the bounded messages, whether older messages were omitted,
// and the exact JSON-encoded byte length of the returned slice.
func limitHistoryTailSized(messages []core.AgentMessage, maxBytes, maxMessages int) ([]core.AgentMessage, bool, int) {
	if len(messages) == 0 {
		return nil, false, 0
	}
	start, keptRev, chargedBytes, actualBytes := boundedHistoryTailCollect(messages, maxBytes, maxMessages)
	// Prefer including the call that owns a leading result run, but never at
	// the cost of dropping the newest transcript messages. Grow the range only
	// when the extra prefix still fits the mobile bound in full.
	if aligned := historyPageStart(messages, len(messages), start); aligned < start && len(messages)-aligned <= maxMessages {
		extraCount := start - aligned
		extraRev := make([]core.AgentMessage, 0, extraCount)
		extraCharged := 0
		extraActual := 0
		fits := true
		for i := start - 1; i >= aligned; i-- {
			msg, charged, actual := sanitizeBoundedHistoryMessage(messages[i], maxBytes)
			if chargedBytes+extraCharged+charged > maxBytes {
				fits = false
				break
			}
			extraCharged += charged
			extraActual += actual
			extraRev = append(extraRev, msg)
		}
		if fits {
			keptRev = append(keptRev, extraRev...)
			actualBytes += extraActual
			start = aligned
		}
	}
	slices.Reverse(keptRev)
	return keptRev, start > 0, encodedSliceSize(len(keptRev), actualBytes)
}

// limitHistoryDelta bounds a durable suffix without trying to make it a
// standalone page: leading tool results can complete calls the client already
// has. A truncated delta is rejected by buildInitData rather than sent.
func limitHistoryDelta(messages []core.AgentMessage) ([]core.AgentMessage, bool) {
	if len(messages) == 0 {
		return nil, false
	}
	start, keptRev, _, _ := boundedHistoryTailCollect(messages, initHistoryMaxBytes, initHistoryMaxMessages)
	slices.Reverse(keptRev)
	return keptRev, start > 0
}

// boundedHistoryTailCollect walks backward from the tail, sanitizing each kept
// message once and returning them in reverse order along with their first
// index, charged byte total, and sum of actual JSON-encoded message lengths.
func boundedHistoryTailCollect(messages []core.AgentMessage, maxBytes, maxMessages int) (int, []core.AgentMessage, int, int) {
	chargedBytes := 0
	actualBytes := 0
	firstIndex := len(messages)
	keptRev := make([]core.AgentMessage, 0, min(len(messages), maxMessages))
	for i := len(messages) - 1; i >= 0; i-- {
		if len(messages)-i > maxMessages {
			break
		}
		msg, charged, actual := sanitizeBoundedHistoryMessage(messages[i], maxBytes)
		if i < len(messages)-1 && chargedBytes+charged > maxBytes {
			break
		}
		firstIndex = i
		chargedBytes += charged
		actualBytes += actual
		keptRev = append(keptRev, msg)
	}
	return firstIndex, keptRev, chargedBytes, actualBytes
}

func sanitizeHistoryRange(messages []core.AgentMessage, maxBytes int) []core.AgentMessage {
	bounded := make([]core.AgentMessage, 0, len(messages))
	for _, original := range messages {
		msg, _, _ := sanitizeBoundedHistoryMessage(original, maxBytes)
		bounded = append(bounded, msg)
	}
	return bounded
}

func sanitizeBoundedHistoryMessage(original core.AgentMessage, maxBytes int) (core.AgentMessage, int, int) {
	msg, size := sanitizeHistoryMessage(original)
	charged := min(size, maxBytes)
	if size > maxBytes {
		msg = fitMessageWithin(msg, maxBytes)
		return msg, charged, encodedMessageSize(msg)
	}
	return msg, charged, size
}

func encodedSliceSize(count, elemBytes int) int {
	if count == 0 {
		return 0
	}
	// JSON array: '[' + elements separated by ',' + ']'
	return 2 + (count - 1) + elemBytes
}

// fitMessageWithin degrades one oversized message to maxBytes instead of
// dropping it. Dropping is not an option for the newest message — a reconnect
// must never omit the tail of a transcript — and a message can exceed the
// budget while every individual block is under historyContentMaxBytes, simply
// by carrying many of them.
//
// Blocks are kept in order while they fit; the first block that does not is
// truncated to whatever room is left, and the remainder is replaced by one
// marker block so the client renders "there was more here" rather than a
// silently short message. A message with no room at all still travels as the
// marker, keeping its role and MsgID so the row stays addressable.
func fitMessageWithin(sanitized core.AgentMessage, maxBytes int) core.AgentMessage {
	// Charge the envelope (role, ids, timestamps) before any content, so the
	// budget bounds the encoded message and not just its text.
	envelope := sanitized
	envelope.Content = nil
	room := maxBytes - encodedMessageSize(envelope)

	kept := make([]core.Content, 0, len(sanitized.Content))
	truncatedAny := false
	// Reserve the marker block up front. It is appended after the loop, so its
	// own encoded weight has to come out of the budget before anything else is
	// admitted, or the result overshoots by exactly one block.
	marker := core.TextContent(truncationNotice)
	room -= encodedContentSize(marker)
	for _, block := range sanitized.Content {
		size := encodedContentSize(block)
		if size <= room {
			kept = append(kept, block)
			room -= size
			continue
		}
		// Only text is worth partially keeping; a half image or tool-call
		// argument map is not renderable.
		if block.Type == "text" {
			// truncateUTF8 appends "\n\n" + truncationNotice to whatever budget
			// it is given, so subtract that as well as the block envelope.
			overhead := encodedContentSize(core.TextContent("")) + len(truncationNotice) + 2
			if budget := room - overhead; budget > 0 {
				kept = append(kept, core.TextContent(truncateUTF8(block.Text, budget)))
			}
		}
		truncatedAny = true
		break
	}
	if truncatedAny {
		kept = append(kept, marker)
	}
	degraded := sanitized
	degraded.Content = kept
	// The arithmetic above is an estimate (JSON escaping can make an encoded
	// block larger than its raw text). Verify the real encoded size and, if the
	// estimate fell short, fall back to the marker alone — a bounded payload is
	// the invariant, and the client can still open the full transcript.
	if encodedMessageSize(degraded) > maxBytes {
		degraded.Content = []core.Content{marker}
	}
	return degraded
}

func encodedMessageSize(msg core.AgentMessage) int {
	encoded, err := json.Marshal(msg)
	if err != nil {
		return 0
	}
	return len(encoded)
}

func encodedContentSize(block core.Content) int {
	encoded, err := json.Marshal(block)
	if err != nil {
		return 0
	}
	return len(encoded)
}

// historyPageStart aligns a region's lower boundary to the assistant that
// immediately precedes a contiguous tool-result run. A malformed transcript
// with an intervening message deliberately degrades to an unmatched row.
func historyPageStart(messages []core.AgentMessage, end, start int) int {
	for start > 0 && messages[start].Role == "tool_result" {
		start--
	}
	if start == 0 {
		for start < end && messages[start].Role == "tool_result" {
			start++
		}
	}
	return start
}

// boundedHistoryRange returns a bounded prefix of messages[:end]. Keep the
// rest of this branch in view: even the before cursor can split a result run
// when the newer page (notably a full init) could not fit its assistant.
func boundedHistoryRange(messages []core.AgentMessage, end int) []core.AgentMessage {
	selected := make([]core.AgentMessage, 0, min(end, initHistoryMaxMessages))
	bytes := 0
	for _, original := range messages[:min(end, initHistoryMaxMessages)] {
		msg, size := sanitizeHistoryMessage(original)
		// A message that can never fit must not strand later rows or a jump
		// target. Replace only its body before charging the page budget.
		if size > initHistoryMaxBytes {
			msg.Content = []core.Content{core.TextContent("[historic message too large to load on this device]")}
			size = encodedMessageSize(msg)
		}
		if bytes+size > initHistoryMaxBytes {
			if len(selected) == 0 {
				// Always advance the cursor, even for one oversized message.
				msg = fitMessageWithin(msg, initHistoryMaxBytes-2)
				selected = append(selected, msg)
			}
			break
		}
		selected = append(selected, msg)
		bytes += size
	}
	cut := len(selected)
	if cut == 0 || cut == len(messages) || messages[cut].Role != "tool_result" {
		return selected
	}
	// Only the assistant immediately owning this run can lose results. Never
	// associate a reused call ID from a different turn, or copy result bodies.
	at := cut - 1
	for at > 0 && selected[at].Role == "tool_result" {
		at--
	}
	call := &selected[at]
	if call.Role != "assistant" {
		return selected
	}
	ids := make(map[string]bool)
	for _, c := range call.Content {
		if c.Type == "tool_call" && c.ToolCallID != "" {
			ids[c.ToolCallID] = true
		}
	}
	statuses := make(map[string]string)
	for _, result := range messages[cut:] {
		if result.Role != "tool_result" {
			break
		}
		if !ids[result.ToolCallID] {
			continue
		}
		status := conversationToolStatus(result)
		if status == "ok" {
			status = "done"
		}
		statuses[result.ToolCallID] = status
	}
	if len(statuses) == 0 {
		return selected
	}

	// The 1 MiB budget applies to the messages, as before. Annotate only
	// after the cut: dropping an assistant here would skip it permanently
	// on backward pages. At most one status per ID already in the assistant.
	if call.Custom == nil {
		call.Custom = make(map[string]any)
	}
	call.Custom["omitted_tool_results"] = statuses
	return selected
}

func sanitizeHistoryMessage(msg core.AgentMessage) (core.AgentMessage, int) {
	copyMsg := msg
	copyMsg.Content = append([]core.Content(nil), msg.Content...)
	// Reconnect history crosses the same public WS boundary as live message
	// events. Do not expose internal custom fields merely because this is an
	// init snapshot.
	copyMsg.Custom = projectWSMessageCustom(copyMsg.Custom)
	// Loading a previously omitted rejection must not turn it into a
	// generic error. Only project the boolean, never the private fields.
	if msg.Role == "tool_result" && msg.Custom["rejected"] == true {
		if copyMsg.Custom == nil {
			copyMsg.Custom = make(map[string]any)
		}
		copyMsg.Custom["rejected"] = true
	}
	// Preserve the history cursor without exposing model input as chat prose
	// (including to clients predating reaction support).
	if msg.Role == "user" && copyMsg.Custom["source"] == core.SourceReaction {
		copyMsg.Role = "session_event"
		copyMsg.Content = nil
	}
	for i := range copyMsg.Content {
		content := &copyMsg.Content[i]
		content.ModelData = ""
		content.ModelMimeType = ""
		// Provider round-trip signatures are opaque metadata the browser never
		// reads (0 references in the frontend) and can be large. Clear them on
		// THIS COPY only: the transcript kept in memory, persisted to disk and
		// replayed to the provider must keep them or Anthropic rejects the
		// thinking blocks they authenticate.
		content.TextSignature = ""
		content.ThinkingSignature = ""
		switch content.Type {
		case "image", "document":
			if len(content.Data) > historyContentMaxBytes {
				content.Data = ""
				if content.Filename == "" {
					content.Filename = "attachment omitted from reconnect history"
				}
			}
		case "text":
			content.Text = truncateHistoryString(content.Text)
		case "thinking":
			content.Thinking = truncateHistoryString(content.Thinking)
		}
		content.Arguments = boundedHistoryMap(content.Arguments)
	}
	encoded, err := json.Marshal(copyMsg)
	if err != nil {
		return core.WrapMessage(core.Message{Role: msg.Role, Content: []core.Content{core.TextContent("[historic message unavailable on this device]")}}), 96
	}
	return copyMsg, len(encoded)
}

func boundedHistoryMap(values map[string]any) map[string]any {
	if len(values) == 0 {
		return values
	}
	encoded, err := json.Marshal(values)
	if err != nil || len(encoded) > historyContentMaxBytes {
		return map[string]any{"_truncated": true}
	}
	return values
}

func truncateHistoryString(value string) string {
	return truncateUTF8(value, historyContentMaxBytes)
}

// truncateSubagentOutcome bounds one terminal card's result/error text to the
// excerpt the collapsed card actually renders. The caller compares the result
// with its input to set SubagentEndData.Excerpt, which is what makes the UI
// label it "Result excerpt" and offer the full transcript.
//
// The SAME projection is used by the live subagent_end event and by the init
// snapshot on purpose: with different budgets a 10 KiB result showed whole when
// the child finished and shrank on the next reload, which reads as data loss.
func truncateSubagentOutcome(value string) string {
	return truncateUTF8(value, subagentOutcomeExcerptMaxBytes)
}

// truncateSubagentTask bounds the task description echoed on a subagent card.
// It is model-authored and therefore unbounded in principle: fifty cards, each
// carrying a full delegation brief, is a payload section of its own.
func truncateSubagentTask(value string) string {
	return truncateUTF8(value, subagentTaskMaxBytes)
}

// truncationNotice is the single marker every bounded projection appends, so a
// caller reserving room for it and the function writing it cannot disagree.
const truncationNotice = "[historic content truncated on this device]"

func truncateUTF8(value string, maxBytes int) string {
	if len(value) <= maxBytes {
		return value
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end] + "\n\n" + truncationNotice
}
