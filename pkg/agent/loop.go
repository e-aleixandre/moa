package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/e-aleixandre/moa/pkg/compaction"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/permission"
	"github.com/e-aleixandre/moa/pkg/provider/retry"
	"github.com/e-aleixandre/moa/pkg/sessioncheckpoint"
	"github.com/e-aleixandre/moa/pkg/tool"
	"github.com/e-aleixandre/moa/pkg/toolsearch"
)

// A doom loop is a run of consecutive turns whose tool calls AND results are
// identical. At doomLoopNudgeAt the model gets one warning; at doomLoopStopAt
// the run is stopped. Repeating a call whose result keeps changing (polling,
// a build that makes progress) is not a loop and never counts.
const (
	doomLoopNudgeAt = 3
	doomLoopStopAt  = 6
)

// doomLoopExemptTools are read-only status/wait tools that legitimately repeat
// while a model waits on background async work. Polling them (or blocking on a
// wait) must not trip the doom-loop detector, which would abort an otherwise
// healthy long-running task. Turns whose tool calls are *entirely* exempt are
// transparent to the detector: they neither increment nor reset the streak, so
// a genuine edit/status/edit loop is still caught across intervening polls.
var doomLoopExemptTools = map[string]bool{
	"bash_status":     true,
	"subagent_status": true,
	"bash_wait":       true,
	"subagent_wait":   true,
	// Mirrors of an ACP agent's own calls: moa does not steer that agent.
	"antigravity":          true,
	"antigravity_approval": true,
	core.ACPMirrorTool:     true,
	core.ACPApprovalTool:   true,
}

var steerInterruptibleWaitTools = map[string]bool{
	"bash_wait":     true,
	"subagent_wait": true,
}

// maxPauseTurnResubmits caps consecutive pause_turn continuations. Anthropic
// pauses a long-running turn (stop_reason "pause_turn") and expects the client
// to resubmit the conversation as-is to let the model continue. We do that
// automatically (per the API's documented guidance), but cap it so a provider
// that keeps pausing without finishing can't spin forever burning tokens.
const maxPauseTurnResubmits = 5

// maxEmptyContinuations caps consecutive OpenAI end_turn:false continuations
// that make no progress. The backend can complete a response with
// end_turn:false ("not done, resend as-is to continue"); we resubmit like
// pause_turn, but cap consecutive no-progress continuations so a stuck backend
// can't loop forever.
const maxEmptyContinuations = 5

// maxEmptyRetries caps how many times a single stall point re-samples the same
// request after an empty (no text, no tool call) completion with no continue
// signal. One retry absorbs a transient empty turn (common while polling) without
// adding any message to the history; a second consecutive empty surfaces the
// error. Reset whenever a stream succeeds, so it caps *consecutive* empties.
const maxEmptyRetries = 1

// maxTruncationRetries caps resubmits after a response exhausts its output
// limit before yielding visible text or a complete tool call.
const maxTruncationRetries = 1

// maxStopHookRetries caps how many times BeforeAgentEnd (Stop) hooks can
// block normal completion within a single agent run, preventing infinite loops.
const maxStopHookRetries = 2

// Hooks is the interface the agent loop needs from the extension system.
// Defined here (consumer-side) so the loop doesn't depend on extension internals.
type Hooks interface {
	FireBeforeAgentStart(ctx context.Context) []core.AgentMessage
	FireBeforeAgentEnd(ctx context.Context, info core.StopContext) *core.BeforeAgentEndDecision
	FireToolCall(ctx context.Context, name string, args map[string]any) *core.ToolCallDecision
	FireToolResult(ctx context.Context, name string, args map[string]any, result core.Result, isError bool) core.Result
	FireContext(ctx context.Context, msgs []core.AgentMessage) []core.AgentMessage
	FireObserver(event core.AgentEvent)
}

// appendState safely appends messages to the shared *state. The loop is the
// only writer of *state during a run, but external readers (Agent.Messages,
// Agent.CompactionEpoch) hold stateMu, so every write must take it too. The
// critical section stays tiny and never calls back into the agent — holding
// stateMu across a callback would risk deadlock.
func (cfg *loopConfig) appendState(msgs ...core.AgentMessage) {
	cfg.stateMu.Lock()
	for i := range msgs {
		msgs[i].EnsureMsgID()
	}
	cfg.state.Messages = append(cfg.state.Messages, msgs...)
	cfg.stateMu.Unlock()
}

// stateSnapshot returns the state as of now. The loop is not the only writer
// while it runs: AppendRecord may append a record at any moment, under
// stateMu, so every read of the history goes through here instead of reading
// *state directly. The capacity is clipped so a reader that appends to the
// snapshot copies it instead of writing into the slot the next record fills.
func (cfg *loopConfig) stateSnapshot() AgentState {
	cfg.stateMu.Lock()
	defer cfg.stateMu.Unlock()
	st := *cfg.state
	st.Messages = slices.Clip(st.Messages)
	return st
}

// history is the conversation part of stateSnapshot.
func (cfg *loopConfig) history() []core.AgentMessage {
	return cfg.stateSnapshot().Messages
}

// toolCallOrigin returns the MsgID of the assistant message that carries the
// tool call, "" when it is not in the state. The batch runs right after that
// message was appended, so the search ends at the first step.
func (cfg *loopConfig) toolCallOrigin(toolCallID string) string {
	cfg.stateMu.Lock()
	defer cfg.stateMu.Unlock()
	for i := len(cfg.state.Messages) - 1; i >= 0; i-- {
		m := cfg.state.Messages[i]
		if m.Role != "assistant" {
			continue
		}
		for _, c := range m.Content {
			if c.Type == "tool_call" && c.ToolCallID == toolCallID {
				return m.MsgID
			}
		}
		return ""
	}
	return ""
}

// appendForYouSnapshot adds the session's For you state at the end of the
// conversation when it is not what the context already carries: when it
// differs from the last snapshot there, or when that snapshot predates the
// current compaction epoch (a compaction, trim or fresh cut since: the state
// is re-seeded from its sources, never from a summary). Without an earlier
// snapshot an empty state adds nothing.
//
// Earlier snapshots are never edited, moved or removed: moving the block that
// changed rewrote the request prefix from where it sat, which costs the cached
// prefix and, on Anthropic, the signed thinking of every turn after it. The
// latest one governs; its text says so.
//
// Called only at an ordinary request boundary, with every step before it
// complete (an assistant's tool calls are all answered), never on the
// continuation of a request already sent. The snapshot is derived state, re-
// observed from its sources after a crash, so it is not a durable admission:
// the request does not wait for a save, and it reaches disk with its turn.
func (cfg *loopConfig) appendForYouSnapshot() {
	if cfg.forYouSnapshot == nil {
		return
	}
	text, empty := cfg.forYouSnapshot()
	cfg.stateMu.Lock()
	defer cfg.stateMu.Unlock()
	epoch := cfg.state.CompactionEpoch
	msgs := cfg.state.Messages
	last := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		if core.IsForYouSnapshot(msgs[i]) {
			last = i
			break
		}
	}
	if last < 0 {
		if empty {
			return
		}
	} else if c := msgs[last].Content; len(c) == 1 && c[0].Text == text && snapshotEpoch(msgs[last]) == epoch {
		return
	}
	msg := core.WrapMessage(core.NewUserMessage(text))
	msg.Custom = map[string]any{
		"source":                 core.SourceForYouSnapshot,
		core.CustomSnapshotEpoch: epoch,
	}
	msg.EnsureMsgID()
	cfg.state.Messages = append(cfg.state.Messages, msg)
}

// endsInBoundContinuation reports whether the conversation ends in a reply
// the provider said is not finished (pause_turn, Responses continue): the next
// request resends it as it stands.
func endsInBoundContinuation(msgs []core.AgentMessage) bool {
	for i := len(msgs) - 1; i >= 0; i-- {
		if !msgs[i].IsLLMMessage() {
			continue
		}
		return msgs[i].Role == "assistant" && (msgs[i].StopReason == "pause_turn" || msgs[i].StopReason == "continue")
	}
	return false
}

// snapshotEpoch is the compaction epoch a For you snapshot was added under,
// -1 when it does not say. A saved one comes back from JSON as a float64.
func snapshotEpoch(m core.AgentMessage) int {
	switch v := m.Custom[core.CustomSnapshotEpoch].(type) {
	case int:
		return v
	case float64:
		return int(v)
	}
	return -1
}

// recalledShape and rememberShape carry the request-shape link from one run to
// the next, so prev_is_prefix compares a run's first request with the last one
// of the previous run instead of starting blank.
func (cfg *loopConfig) recalledShape() requestShape {
	if cfg.agent == nil {
		return requestShape{}
	}
	cfg.agent.mu.Lock()
	defer cfg.agent.mu.Unlock()
	return cfg.agent.shape
}

func (cfg *loopConfig) rememberShape(s requestShape) {
	if cfg.agent == nil {
		return
	}
	cfg.agent.mu.Lock()
	cfg.agent.shape = s
	cfg.agent.mu.Unlock()
}

// ErrAdmissionNotSaved ends a run whose next request would carry a message
// that must be on disk first (core.CustomDurableAdmission) when the save fails.
var ErrAdmissionNotSaved = errors.New("an admitted message could not be saved; no request was made")

// admissionNotSaved is the run's error when an admission could not be saved.
// Its text is what the user reads, so it says what to do; the cause (a path,
// an errno) goes to the log. errors.Is still finds ErrAdmissionNotSaved and
// the cause.
type admissionNotSaved struct{ cause error }

func (e admissionNotSaved) Error() string {
	return "This message could not be saved, so it was not sent. Check that the disk has free space, then send it again."
}

func (e admissionNotSaved) Unwrap() []error { return []error{ErrAdmissionNotSaved, e.cause} }

func errAdmissionNotSaved(cause error) error {
	slog.Warn("admitted message not saved; no request made", "error", cause)
	return admissionNotSaved{cause: cause}
}

// saveAdmissions makes durable, before the request that would carry them, the
// messages admitted since the last assistant reply that ask for a receipt
// (and, with durable prompts, every user-side message but a For you snapshot). The
// save is the agent's acknowledged one, so success means the transcript on
// disk holds them; failure means the model must not read them yet.
func (cfg *loopConfig) saveAdmissions(ctx context.Context) error {
	var save func(context.Context) error
	var prompts bool
	if cfg.agent != nil {
		cfg.agent.mu.Lock()
		save = cfg.agent.providerWaitSave
		prompts = cfg.agent.durablePrompts && save != nil
		cfg.agent.mu.Unlock()
	}
	cfg.stateMu.Lock()
	var pending []string
	for i := len(cfg.state.Messages) - 1; i >= 0; i-- {
		m := cfg.state.Messages[i]
		if m.Role == "assistant" {
			break
		}
		durable, _ := m.Custom[core.CustomDurableAdmission].(bool)
		if !durable && prompts {
			durable = m.Role == "user" && !core.IsForYouSnapshot(m)
		}
		if durable && (m.MsgID == "" || !cfg.admissionSaved[m.MsgID]) {
			pending = append(pending, m.MsgID)
		}
	}
	cfg.stateMu.Unlock()
	if len(pending) == 0 {
		return nil
	}
	if save == nil {
		return errAdmissionNotSaved(core.ErrProviderWaitNotSaved)
	}
	if err := save(ctx); err != nil {
		return errAdmissionNotSaved(err)
	}
	if cfg.admissionSaved == nil {
		cfg.admissionSaved = map[string]bool{}
	}
	for _, id := range pending {
		if id != "" {
			cfg.admissionSaved[id] = true
		}
	}
	return nil
}

// loopConfig holds all dependencies for the agent loop.
type loopConfig struct {
	// admissionSaved: messages whose receipt the loop already made durable.
	admissionSaved  map[string]bool
	quotaBudget     *activeBudget
	requestRevision uint64
	// background moves automatic compaction off the request path (see
	// background_compaction.go). The loop's agent owns the job; false keeps
	// the foreground compaction (preparation runs, embedders without a
	// background lifetime).
	background bool
	agent      *Agent
	// bgJustApplied is set by the boundary that adopted a background
	// compaction, so the next boundary sends instead of compacting again.
	bgJustApplied bool
	provider      core.Provider
	tools         *core.Registry
	hooks         Hooks
	emitter       *Emitter
	state         *AgentState
	stateMu       *sync.Mutex // guards writes to *state (shared with Agent.mu)
	// pendingTrimPrediction is the context size a just-applied trim predicted,
	// held until the next response reports what the provider actually counted.
	// Per-run and not persisted: it exists to be logged once and dropped.
	pendingTrimPrediction int
	model                 core.Model
	// compactSummarizer optionally supplies the model that writes compaction
	// summaries, instead of the session's own (see Config.CompactSummarizer).
	// nil = summarize with the session's model.
	compactSummarizer func(core.Model) (core.Provider, core.Model, string)
	systemPrompt      string
	// promptAfterCompaction supplies a re-read system prompt once a compaction
	// has landed (nil = keep the run's prompt).
	promptAfterCompaction func() (string, bool)
	streamOpts            core.StreamOptions
	streamRepairBackoff   []time.Duration
	// fast is read per provider request because a provider can disable the
	// session setting while this run is still processing tool calls.
	fast func() bool
	// daybreak is read per provider request, like fast: the session can turn
	// it on or off while this run works.
	daybreak func() bool
	// requestProgram is the access program of the request last built, which
	// its response is stamped with.
	requestProgram string

	// Guardrails
	maxTurns            int
	maxToolCallsPerTurn int
	// budget is the pool this run charges and is limited by (its own, or the
	// launching run's); nil when the run has no limit.
	budget *RunBudget
	// budgetCharged is the part of runCost already charged to budget.
	budgetCharged float64
	runCost       float64 // accumulated USD cost this run
	// clock is the run's active-time limit (nil = none) and signals the
	// limit reminders it has given (nil = never remind; see budget_notice.go).
	clock   runClock
	signals *budgetSignals

	// Custom conversion (nil = default)
	convertToLLM func([]core.AgentMessage) []core.Message
	// Materialize attachment descriptors for a provider request (nil = no-op).
	materializeContent func(context.Context, []core.Message, string) ([]core.Message, error)

	// Permission check (nil = all approved)
	permissionCheck func(ctx context.Context, name string, args map[string]any) *core.ToolCallDecision

	// settings is read at each request boundary, not captured once: model,
	// thinking and the compaction threshold can change mid-run, and a long run
	// is exactly when that matters. Nil keeps provider/model/thinking fixed and
	// disables compaction.
	settings func() requestSettings
	// readCheckpoint returns the ephemeral session checkpoint to append to an
	// automatic compaction summary, the generation the commit acknowledges
	// (nil when there is nothing to append), and a callback to clear it once
	// consumed. Nil when no checkpoint slot is wired.
	readCheckpoint func() (string, *uint64, func())
	// forYouSnapshot: see AgentConfig.ForYouSnapshot.
	forYouSnapshot func() (text string, empty bool)
	// ephemeralCompaction is set for a /prepare-compact preparation run, whose
	// conversation is discarded: its automatic compactions are flagged so the
	// session does not record them.
	ephemeralCompaction bool
	// disableStopHooks suppresses BeforeAgentEnd (Stop) hooks on internal
	// sub-loops such as runAutoPrepare.
	disableStopHooks bool
	// sessionRole and hasProjectOwner are reported to Stop hooks.
	sessionRole     string
	hasProjectOwner bool
	// commitCompaction makes an automatic compaction durable before the loop
	// adopts it (Agent.SetCompactionCommit). Nil for a preparation run and when
	// the owner installed none.
	commitCompaction func(context.Context, core.CompactionCommit) error
	// trims counts the context trims this agent has emitted (shared across its
	// runs), so a commit can tell its owner which ones precede it.
	trims *atomic.Uint64
	// compactStrategy is what the agent gets before an automatic compaction:
	// core.CompactPlain, CompactNotify or CompactPrepare. Read per iteration so
	// a settings change reaches a run already in flight.
	compactStrategy func() string
	// checkpointSlot is the ephemeral checkpoint an automatic preparation turn
	// writes to. Nil when no slot is wired, which disables prepare.
	checkpointSlot *sessioncheckpoint.Slot

	// Steering messages injected between steps
	drainSteers func() []core.SteerItem
	// settleSteers settles a drained batch's inflight native-content bytes once
	// the batch's messages are appended to history (paired with drainSteers).
	settleSteers func([]core.SteerItem)
	// registerSteerWait wakes interruptible wait tools for user steers; a report
	// may also wake one when the batch has no other active tool calls.
	// It returns the cleanup that removes the tool's cancellation hook.
	registerSteerWait func(context.CancelCauseFunc, bool) func()
	// claimSteers takes the queued prefix a tool batch's next logical start
	// yields to (see withdrawsPendingTools), or nil when none withdraws. The
	// batch owns the claimed items and the loop delivers them after the
	// batch joins. Nil when this loop does not own the steer queue.
	claimSteers func() []core.SteerItem
	// steerMu makes cancellation and the post-tool delivery boundary atomic.
	steerMu *sync.Mutex
}

// requestSettings is what a provider request is built from that the session can
// change while a run is in flight. Read as one value so a request never mixes
// halves of a concurrent reconfiguration.
type requestSettings struct {
	revision uint64
	provider core.Provider
	model    core.Model
	thinking string
	// compaction is nil when compaction is disabled.
	compaction *core.CompactionSettings
}

// applySettings switches the loop to s for the requests that follow. Only the
// loop goroutine calls it, between requests, so a request in flight keeps the
// provider, model and thinking level it was sent with. The history belongs to
// the loop while it runs, so this is also where a model change strips thinking
// from it.
func (cfg *loopConfig) applySettings(s requestSettings) {
	cfg.provider, cfg.model = s.provider, s.model
	cfg.requestRevision = s.revision
	cfg.streamOpts.ThinkingLevel = s.thinking
	cfg.stateMu.Lock()
	cfg.state.Messages = syncHistoryModel(cfg.state, s.model)
	cfg.stateMu.Unlock()
}

func sameModel(a, b core.Model) bool {
	return a.ID == b.ID && a.Provider == b.Provider
}

// contextExceeds reports whether the conversation is past the compaction
// threshold of s's model — the same judgement the compaction check makes.
func contextExceeds(cfg *loopConfig, s requestSettings, toolSpecs []core.ToolSpec) bool {
	c := s.compaction
	if c == nil || !c.Enabled || s.model.MaxInput <= 0 {
		return false
	}
	estimate := core.EstimateContextTokens(cfg.history(), cfg.systemPrompt, toolSpecs, cfg.state.CompactionEpoch)
	return core.ShouldCompact(estimate.Tokens, c.EffectiveWindow(s.model.MaxInput), *c)
}

// hardCapacity is the most context s's model accepts: its window minus the
// reserve, 0 when s does not compact at all.
func hardCapacity(s requestSettings) int {
	c := s.compaction
	if c == nil || !c.Enabled || s.model.MaxInput <= 0 {
		return 0
	}
	return s.model.MaxInput - c.ReserveTokens
}

// requestOverHard judges the request about to leave against the model window
// minus the reserve: the provider-anchored estimate of the conversation, plus
// whatever the request carries beyond it (hooks, materialization, a repair's
// partial and hint), plus system prompt and tools.
func requestOverHard(cfg *loopConfig, c *core.CompactionSettings, reqMessages []core.Message, toolSpecs []core.ToolSpec) (over bool, tokens, hard int) {
	if c == nil || !c.Enabled || cfg.model.MaxInput <= 0 {
		return false, 0, 0
	}
	hard = cfg.model.MaxInput - c.ReserveTokens
	cfg.stateMu.Lock()
	state := cfg.state.Messages
	epoch := cfg.state.CompactionEpoch
	est := core.EstimateContextTokens(state, cfg.systemPrompt, toolSpecs, epoch)
	stateRaw := 0
	for _, m := range state {
		stateRaw += core.EstimateTokens(m.Message)
	}
	cfg.stateMu.Unlock()
	reqRaw := 0
	for _, m := range reqMessages {
		reqRaw += core.EstimateTokens(m)
	}
	tokens = est.Tokens
	if reqRaw > stateRaw {
		tokens += reqRaw - stateRaw
	}
	return tokens > hard, tokens, hard
}

// compactionWindow is the window the compaction check judges s against, 0 when
// s does not compact at all.
func compactionWindow(s requestSettings) int {
	c := s.compaction
	if c == nil || !c.Enabled || s.model.MaxInput <= 0 {
		return 0
	}
	return c.EffectiveWindow(s.model.MaxInput)
}

// withoutForeignThinking drops thinking from assistant messages another model
// produced, judged by the model the loop requested for them. Thinking
// signatures are model-specific; this model's own are kept. Messages without
// that provenance (written before it was recorded) are left as they are, as
// they always were. Copy-on-write: neither msgs nor its content is mutated.
//
// program is the access program of the request: reasoning recorded under
// another one is not known to be valid under it, so it is dropped the same way.
func withoutForeignThinking(msgs []core.Message, model core.Model, program string) []core.Message {
	var out []core.Message
	for i := range msgs {
		m := msgs[i]
		foreign := m.RequestedModel != "" &&
			(m.RequestedModel != model.ID || (m.Provider != "" && model.Provider != "" && m.Provider != model.Provider) ||
				m.AccessProgram != program)
		if m.Role != "assistant" || !foreign || !hasThinking(m.Content) {
			continue
		}
		if out == nil {
			out = make([]core.Message, len(msgs))
			copy(out, msgs)
		}
		out[i].Content = withoutThinking(m.Content)
	}
	if out == nil {
		return msgs
	}
	return out
}

// keepAlive is the agent's cache keep-alive, nil when it is off.
func (cfg *loopConfig) keepAlive() *keepAlive {
	if cfg.agent == nil {
		return nil
	}
	return cfg.agent.keepAlive.Load()
}

func (cfg *loopConfig) requestOptions() core.StreamOptions {
	opts := cfg.streamOpts
	if cfg.fast != nil {
		opts.Fast = cfg.fast()
	}
	opts.AccessProgram = cfg.accessProgram()
	return opts
}

// llmMessages converts the conversation into the messages of a provider
// request: the conversion, attachment materialization and the last check
// that no attachment is left unresolved. A prune turn and keep-alive pings go
// through buildLLMMessages too, so their requests repeat the conversation byte
// for byte.
func (cfg *loopConfig) llmMessages(ctx context.Context, messages []core.AgentMessage) ([]core.Message, error) {
	return buildLLMMessages(ctx, messages, cfg.model.Provider, cfg.convertToLLM, cfg.materializeContent)
}

func buildLLMMessages(
	ctx context.Context,
	messages []core.AgentMessage,
	provider string,
	convertToLLM func([]core.AgentMessage) []core.Message,
	materialize func(context.Context, []core.Message, string) ([]core.Message, error),
) ([]core.Message, error) {
	// Convert to LLM messages (filter custom messages)
	var llmMessages []core.Message
	if convertToLLM != nil {
		llmMessages = convertToLLM(messages)
	} else {
		llmMessages = defaultConvertToLLM(messages)
	}
	if materialize != nil {
		materialized, err := materialize(ctx, llmMessages, provider)
		if err != nil {
			return nil, fmt.Errorf("materialize content: %w", err)
		}
		llmMessages = materialized
	}

	if provider == "anthropic" {
		llmMessages = core.ModelImageMessages(llmMessages)
	}

	// Last barrier before the provider: an image/document block that still
	// carries only an AttachmentID has no bytes behind it. AttachmentID is
	// a moa-internal identifier no provider can resolve, so letting it
	// through means the model silently sees nothing at all. Fail loudly
	// instead. The very same block is legitimate in the in-memory history,
	// on disk, in UI snapshots and before materialization — it is only
	// illegal in a request bound for the provider, which is why the check
	// lives here and not in the state.
	if err := checkResolvedAttachments(llmMessages); err != nil {
		return nil, err
	}
	return llmMessages, nil
}

// prepareRequestMessages finishes the per-request message list over materialized
// baseMessages without mutating baseMessages or history.
func prepareRequestMessages(baseMessages []core.Message, repairPartial *core.Message, model core.Model, program string, provider core.Provider) []core.Message {
	reqMessages := baseMessages
	if repairPartial != nil {
		reqMessages = append(append([]core.Message{}, reqMessages...), *repairPartial, streamContinueHint())
	}
	// History can carry thinking another model signed: a switch since
	// these messages were prepared, or a restored session whose append-
	// only tree keeps it. Only the request drops it; history keeps it.
	reqMessages = withoutForeignThinking(reqMessages, model, program)
	if !handlesMirrorTools(provider) {
		reqMessages = withoutForeignMirrorTools(reqMessages)
	}
	return reqMessages
}

// newRequest is the provider request of an ordinary turn over msgs. program
// is the access program the request asks for.
func (cfg *loopConfig) newRequest(msgs []core.Message, toolSpecs []core.ToolSpec, program string) core.Request {
	req := core.Request{
		Model:    cfg.model,
		System:   cfg.systemPrompt,
		Messages: msgs,
		Options:  cfg.requestOptions(),
	}
	// After the settings: deferral depends on the provider and model this
	// request goes to.
	req.Tools, _ = requestTools(cfg.provider, cfg.model.ID, toolSpecs, cfg.tools)
	req.Options.AccessProgram = program
	return req
}

// accessProgram is the program the next request asks for. Daybreak is an
// OpenAI program; any other provider's request goes out standard.
func (cfg *loopConfig) accessProgram() string {
	if cfg.daybreak != nil && cfg.model.Provider == "openai" && cfg.daybreak() {
		return core.DaybreakAccessProgram
	}
	return ""
}

// emitLifecycle emits a lifecycle event to both the emitter (subscribers)
// and extension observers. Uses the same event value for both.
func emitLifecycle(cfg *loopConfig, evt core.AgentEvent) {
	cfg.emitter.Emit(evt)
	cfg.hooks.FireObserver(evt)
}

// agentLoop is the core loop.
//
//  1. Fire before_agent_start hooks
//  2. For each turn:
//     a. Fire context hooks
//     b. Convert messages to LLM format
//     c. Stream from provider
//     d. Consume events, build assistant message
//     e. Extract and execute tool calls
//     f. If no tool calls → done
//
// Lifecycle guarantee: agent_start is always followed by agent_end.
// If an error occurs, agent_error is emitted before agent_end.
// Turns are always bracketed: turn_start is always followed by turn_end.
func agentLoop(ctx context.Context, cfg *loopConfig) error {
	emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventStart})

	// Fire before_agent_start hooks (can inject messages)
	injected := cfg.hooks.FireBeforeAgentStart(ctx)
	cfg.appendState(injected...)

	turnCount := 0
	inTurn := false // track open turn for cleanup

	// Doom loop detection: track consecutive identical tool-call sets.
	var lastToolSig string
	repeatCount := 0
	nudged := false

	// pause_turn tracking: count consecutive pause_turn continuations, and note
	// when the previous iteration was a pause so we can skip compaction on the
	// resubmit (compacting between a pause and its resubmit would replace the
	// paused message and lose the continuation).
	pauseResubmits := 0
	// A run that Continue starts over a restored conversation ending in an
	// unfinished reply is that reply's resubmit, exactly as within one run.
	justPaused := endsInBoundContinuation(cfg.history())
	shape := cfg.recalledShape()
	defer func() { cfg.rememberShape(shape) }()
	// Local to this admitted work, never inherited by another Send or child.
	// A tool result can change ordinary settings without being a new entry
	// into API while this work's OAuth restriction still makes return early.
	var apiWorkOrigin *core.ProviderSource
	// Which compaction epoch has already had its preparation turn.
	preparedEpoch := -1

	// OpenAI end_turn:false continuations (StopReason "continue"): count
	// consecutive no-progress continuations, and re-sample once on a typed empty
	// response with no continue signal.
	emptyContinuations := 0
	emptyRetries := 0
	// reactionAck is set when the last tool batch was only successful react
	// calls and delivered no new input: the model may then close the turn
	// without saying anything.
	reactionAck := false
	truncationRetries := 0
	stopRetries := 0
	toolsUsedSet := map[string]bool{}
	var toolsUsed []string
	verified := make(map[string]bool)

	var loopErr error
	defer func() {
		// Close open turn if needed
		if inTurn {
			emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventTurnEnd})
		}
		// Emit error if any
		if loopErr != nil {
			emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventError, Error: loopErr})
		}
		// Always emit agent_end
		// A snapshot taken under the lock, emitted after releasing it:
		// AppendRecord may write while the run ends.
		cfg.stateMu.Lock()
		final := append([]core.AgentMessage(nil), cfg.state.Messages...)
		cfg.stateMu.Unlock()
		emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventEnd, Messages: final})
	}()

	for {
		// Check context
		if ctx.Err() != nil {
			loopErr = ctx.Err()
			return loopErr
		}

		// A background summary this invocation started is charged to its
		// budget once, at its next boundary.
		if cfg.background {
			cfg.runCost += cfg.agent.takeBackgroundDebits(cfg)
		}
		// Budget pre-check: catches overage added by compaction in the previous iteration
		// before we make another provider call.
		if spent, limit, over := cfg.overBudget(); over {
			loopErr = &BudgetExceededError{Spent: spent, Limit: limit}
			return loopErr
		}

		// The previous step is complete (tool results and steers are in): an
		// ordinary request observes For you here, before the receipt and the
		// capacity check count it. A continuation resends what it continues.
		if !justPaused {
			cfg.appendForYouSnapshot()
		}
		seededEpoch := cfg.state.CompactionEpoch

		// Receipt before inference: nothing below (compaction included) may
		// call the provider with an admitted answer the disk has not seen.
		if err := cfg.saveAdmissions(ctx); err != nil {
			loopErr = err
			return loopErr
		}

		// Cache tool specs once per iteration (avoids repeated sort+allocate).
		toolSpecs := cfg.tools.Specs()

		// === COMPACTION CHECK ===
		// Invariant: runs once per iteration, before provider call, after
		// prior turn is fully committed to cfg.state.Messages.
		// Skipped on a pause_turn resubmit: the continuation must resend the
		// paused conversation as-is, and compacting it away here would drop the
		// message the model is waiting to continue.
		// Read the settings fresh on every iteration: a model, thinking or
		// threshold change must reach a run already in flight. The compaction
		// below uses this snapshot; the request itself re-reads right before it
		// is sent. A continuation (pause_turn, Responses continue, truncation
		// resubmit) is not a new request: it finishes the paused one on the
		// provider, model and thinking level that started it, with that model's
		// own thinking intact. A change waits for the next ordinary request.
		var compactionSettings *core.CompactionSettings
		checkedWindow, checkedHard := 0, 0
		if cfg.settings != nil && !justPaused {
			settings := cfg.settings()
			cfg.applySettings(settings)
			compactionSettings = settings.compaction
			checkedWindow = compactionWindow(settings)
			checkedHard = hardCapacity(settings)
		}
		// A backend that keeps its own context is not measured by moa: the
		// usage it reports is held against compact_at instead, and it is the
		// backend that compacts.
		if !justPaused && !cfg.ephemeralCompaction && compactionSettings != nil {
			if nc, ok := core.AsNativeContext(cfg.provider); ok {
				if err := autoCompactNative(ctx, cfg, nc, compactionSettings); err != nil {
					loopErr = err
					return loopErr
				}
			}
		}
		// The model whose window the check below judges the context against.
		checkedFor := cfg.model
		if !justPaused && compactionSettings != nil && compactionSettings.Enabled && cfg.model.MaxInput > 0 {
			estimate := core.EstimateContextTokens(
				cfg.history(), cfg.systemPrompt, toolSpecs, cfg.state.CompactionEpoch,
			)
			window := compactionSettings.EffectiveWindow(cfg.model.MaxInput)

			// Warn before the threshold, not at it: an automatic compaction
			// arrives mid-task and replaces with a summary whatever the agent
			// worked out but never wrote down. Warning once, a few turns
			// earlier, is what gives it the chance to persist it.
			//
			// The notice states what to do, not just the number: told only how
			// many tokens remained, the model carried on as if nothing had
			// changed in every measured run.
			if strategyAllowsNotice(cfg) && !alreadyWarned(cfg.history(), cfg.state.CompactionEpoch) {
				if warn, remaining := core.ShouldWarnBeforeCompact(estimate.Tokens, window, *compactionSettings); warn {
					// appendState, not a bare append: it takes stateMu and
					// assigns the MsgID the tree needs to sync this message
					// under a stable identity.
					notice := compactionNotice(remaining, cfg.state.CompactionEpoch, cfg.sessionRole == core.SessionRoleSubagent)
					notice.EnsureMsgID()
					cfg.appendState(notice)
					// Announce it: without an event the notice only shows up on
					// the next reload, and a client watching live would see the
					// agent react to something that was not there.
					emitLifecycle(cfg, core.AgentEvent{
						Type:    core.AgentEventUserMessage,
						Message: notice,
						MsgID:   notice.MsgID,
					})
				}
			}

			foreground := !cfg.background
			if cfg.background {
				again, fallback, err := cfg.agent.backgroundBoundary(ctx, cfg, estimate, window, compactionSettings, toolSpecs, &preparedEpoch)
				if err != nil {
					loopErr = err
					return loopErr
				}
				if again {
					continue
				}
				foreground = fallback
			}
			if foreground && core.ShouldCompact(estimate.Tokens, window, *compactionSettings) {
				// Trim before summarizing. Eliding an old tool result costs
				// nothing but a re-run if the model wants it back, while a
				// summary is irreversible — so the cheap, reversible edit gets
				// the first attempt, and compaction only runs when it cannot
				// buy enough room.
				if trimmed := tryTrim(cfg, compactionSettings, estimate.Tokens, window); trimmed {
					continue
				}
				// In prune mode the session's model gets one prune turn per
				// epoch before the summary; a prune that could not be applied
				// is recorded by the compaction it falls back to.
				if compactionSettings.Prune && !cfg.pruneFailedAt(cfg.state.CompactionEpoch) {
					pruned, fallback := tryPrune(ctx, cfg, compactionSettings, estimate, window, toolSpecs)
					if pruned {
						continue
					}
					if ctx.Err() != nil {
						loopErr = ctx.Err()
						return loopErr
					}
					if cfg.agent != nil && fallback != nil {
						cfg.agent.mu.Lock()
						cfg.agent.markPruneFailedLocked(cfg.state.CompactionEpoch, *fallback)
						cfg.agent.mu.Unlock()
					}
				}

				emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventCompactionStart})

				// Give the agent a turn to write down what only exists in this
				// conversation, before the summary replaces it. Once per
				// compaction epoch: a run that compacts twice prepares twice,
				// but a single compaction never prepares in a loop.
				if strategyIsPrepare(cfg) && preparedEpoch != cfg.state.CompactionEpoch+1 {
					preparedEpoch = cfg.state.CompactionEpoch + 1
					if err := runAutoPrepare(ctx, cfg, cfg.checkpointSlot); err != nil {
						// Non-fatal: losing the preparation is bad, losing the
						// compaction with it would be worse — the context is
						// already over the threshold.
						slog.Warn("auto prepare-compact failed; compacting without it", "error", err)
					}
				}

				// Same one-shot prefix as the manual path: the summarizer's own
				// system prompt over a flattened transcript, which nothing else
				// shares. Inheriting the session's cache TTL here would bill a
				// cache write — at 2x under the 1h TTL — for an entry no later
				// request can read. Routing (PromptCacheKey) is preserved.
				compactOpts := cfg.requestOptions()
				compactOpts.CacheRetention = core.CacheOff
				compactOpts.OnRequestFingerprint = nil

				// A configured summarizer writes the summary instead of the
				// session's model; the window stays the session's, since it is
				// what decides when and how much to compact.
				sessionOpts := compactOpts
				sumProvider, sumModel, fallbackNotice := cfg.provider, cfg.model, ""
				if cfg.compactSummarizer != nil {
					sumProvider, sumModel, fallbackNotice = cfg.compactSummarizer(cfg.model)
					if sumProvider == nil || sumModel.ID == "" {
						sumProvider, sumModel = cfg.provider, cfg.model
					}
					// Thinking level is not transferable across models, and
					// compaction forces it off downstream regardless.
					if sumModel.ID != cfg.model.ID {
						compactOpts.ThinkingLevel = ""
						// The program was chosen for the session's model, not this one.
						compactOpts.AccessProgram = ""
					}
				}

				var originals []core.AgentMessage
				cfg.stateMu.Lock()
				if cfg.commitCompaction != nil {
					// The commit records these as the originals the kept
					// messages are cut from, so their identities must be final.
					ensureMsgIDs(cfg.state.Messages)
					originals = append([]core.AgentMessage(nil), cfg.state.Messages...)
				}
				captured := slices.Clip(cfg.state.Messages)
				cfg.stateMu.Unlock()
				result, compacted, sumModel, fallbackNotice, err := compactWithSessionFallback(
					ctx, sumProvider, sumModel, compactOpts, fallbackNotice, cfg.provider, cfg.model, sessionOpts,
					captured, estimate.Tokens, window, *compactionSettings, "",
					// The retry is one more request: it obeys the budget like any.
					func() bool { _, _, over := cfg.overBudget(); return !over },
				)
				if err != nil {
					// Non-fatal: log and continue with full context.
					emitLifecycle(cfg, core.AgentEvent{
						Type: core.AgentEventCompactionEnd, Error: err,
					})
				} else if result != nil {
					// Consume the ephemeral checkpoint here too. The manual
					// path already appended it; without this, an automatic
					// compaction dropped it on the floor.
					var consumeCheckpoint func()
					var checkpointGen *uint64
					if cfg.readCheckpoint != nil {
						text, gen, consume := cfg.readCheckpoint()
						compaction.AppendCheckpoint(result, compacted, text)
						consumeCheckpoint, checkpointGen = consume, gen
					}
					for i := range compacted {
						compacted[i].EnsureMsgID()
					}
					payload := compactionPayload(result, compacted, fallbackNotice, sumModel)
					payload.Ephemeral = cfg.ephemeralCompaction
					if compactionSettings.Prune {
						payload.PruneFallback = cfg.pruneFallback(cfg.state.CompactionEpoch)
					}
					// Account for compaction LLM call cost, at the rates of
					// the model that wrote the summary. It was paid whether
					// or not the compaction is kept.
					addRunCostAt(cfg, sumModel.Pricing, result.Usage)
					if cfg.commitCompaction != nil {
						if err := commitCompaction(cfg, ctx, originals, payload, checkpointGen); err != nil {
							// The summary is not adopted: the conversation stays
							// as it is durably recorded, and the run stops so the
							// owner sees the failure instead of the agent
							// carrying on over state that may not survive.
							emitLifecycle(cfg, core.AgentEvent{
								Type: core.AgentEventCompactionEnd, Error: err, Compaction: payload,
							})
							loopErr = err
							return loopErr
						}
					}
					cfg.stateMu.Lock()
					cfg.state.Messages = keepAppendedRecords(compacted, captured, cfg.state.Messages)
					cfg.state.CompactionEpoch++
					cfg.stateMu.Unlock()
					if cfg.promptAfterCompaction != nil {
						if prompt, ok := cfg.promptAfterCompaction(); ok {
							cfg.systemPrompt = prompt
						}
					}
					if consumeCheckpoint != nil {
						consumeCheckpoint()
					}
					emitLifecycle(cfg, core.AgentEvent{
						Type:       core.AgentEventCompactionEnd,
						Compaction: payload,
					})
				} else {
					// No cut point found — nothing to compact. Still close the lifecycle.
					emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventCompactionEnd})
				}
			}
		}
		// A compaction adopted above owes the new context its For you state,
		// re-seeded from the sources before this request reads it.
		if !justPaused && cfg.state.CompactionEpoch != seededEpoch {
			cfg.appendForYouSnapshot()
			if err := cfg.saveAdmissions(ctx); err != nil {
				loopErr = err
				return loopErr
			}
		}
		// A continuation is never compacted or rewritten. If it no longer fits
		// the window minus the reserve, stop instead of sending it oversized.
		if justPaused && cfg.background && cfg.settings != nil {
			if c := cfg.settings().compaction; c != nil && c.Enabled && cfg.model.MaxInput > 0 {
				estimate := core.EstimateContextTokens(cfg.history(), cfg.systemPrompt, toolSpecs, cfg.state.CompactionEpoch)
				if estimate.Tokens > cfg.model.MaxInput-c.ReserveTokens {
					loopErr = fmt.Errorf("%w: a continuation cannot be compacted", ErrContextCapacity)
					return loopErr
				}
			}
		}
		// Compaction itself is a provider call and may have consumed the
		// remaining budget. Check again before issuing the normal turn request.
		if spent, limit, over := cfg.overBudget(); over {
			loopErr = &BudgetExceededError{Spent: spent, Limit: limit}
			return loopErr
		}

		// Guardrail: max turns
		turnCount++
		if cfg.maxTurns > 0 && turnCount > cfg.maxTurns {
			loopErr = fmt.Errorf("%w (%d)", ErrMaxTurnsExceeded, cfg.maxTurns)
			return loopErr
		}
		// A continuation resends the paused request as-is; the reminder waits
		// for the next ordinary one.
		if !justPaused {
			cfg.appendBudgetNotice(turnCount)
		}

		// Fire context hooks (can modify message list for this turn)
		messages := cfg.hooks.FireContext(ctx, cfg.history())

		inTurn = true
		emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventTurnStart})
		baseMessages, err := cfg.llmMessages(ctx, messages)
		if err != nil {
			loopErr = err
			return loopErr
		}

		// Build request. baseMessages and reqMessages are released right before
		// streaming (and before any provider wait) so materialized base64
		// payloads do not stay live while waiting for the response; retries and
		// stream repairs re-materialize from messages on demand and verify the
		// base messages still match the turn's first send.
		haveBase := true
		materializedFor := cfg.model.Provider
		var baseHash [32]byte
		baseHashOK := false
		var lastProviderErr error
		var repairPartial *core.Message
		var assistantMsg *core.Message
		var streamErr error
		emptyRetry := false
		silentEmpty := false
		recheckContext := false
		requestCompaction := compactionSettings
		transportAttempt, quotaAttempt := 0, 0
		waitNoteID := ""
		backupPrepared := false
		var retrySource *core.ProviderSource
		var retryRevision uint64
		for attempt := 0; ; attempt++ {
			// Last read before the request leaves: hooks, materialization and
			// repair backoff all take time a change can land in.
			if cfg.settings != nil && !justPaused {
				next := cfg.settings()
				// A partial response belongs to the model that wrote it: the
				// new model must not continue it, nor record it as its own, and
				// dropping it would lose what the user already saw. End the run
				// through the stream-failure path, which keeps the partial
				// stamped with the model that wrote it; the new model serves
				// the next run.
				if repairPartial != nil && !sameModel(next.model, cfg.model) {
					assistantMsg = nil
					streamErr = fmt.Errorf("%w (not retried: the model was changed)", streamErr)
					break
				}
				// A model or threshold changed since the compaction check may
				// leave less room than this context. Go back through the check
				// rather than send an oversized request. Once per change: after
				// the check the model and window are the checked ones, even if
				// compaction failed.
				window := compactionWindow(next)
				hard := hardCapacity(next)
				shrunk := (window > 0 && (checkedWindow == 0 || window < checkedWindow)) ||
					(hard > 0 && (checkedHard == 0 || hard < checkedHard))
				if (!sameModel(next.model, checkedFor) || shrunk) && contextExceeds(cfg, next, toolSpecs) {
					recheckContext = true
					break
				}
				cfg.applySettings(next)
				requestCompaction = next.compaction
			}
			bound := justPaused || repairPartial != nil
			// Re-prepare when a previous attempt released baseMessages, or when
			// a provider switch crossed the Anthropic image-variant boundary.
			providerVariantChanged := (materializedFor == "anthropic") != (cfg.model.Provider == "anthropic")
			if !haveBase || providerVariantChanged {
				baseMessages, err = cfg.llmMessages(ctx, messages)
				if err != nil {
					assistantMsg = nil
					switch {
					case streamErr != nil:
						streamErr = fmt.Errorf("%w (not retried: %w)", streamErr, err)
					case lastProviderErr != nil:
						streamErr = fmt.Errorf("provider: %w (not retried: %w)", lastProviderErr, err)
					default:
						streamErr = err
					}
					break
				}
				haveBase = true
				materializedFor = cfg.model.Provider
				if providerVariantChanged || !baseHashOK {
					baseHash, baseHashOK = hashMessages(baseMessages)
				} else if gotHash, ok := hashMessages(baseMessages); !ok || gotHash != baseHash {
					assistantMsg = nil
					switch {
					case streamErr != nil:
						streamErr = fmt.Errorf("%w (not retried: %w)", streamErr, errRematerializedMessagesChanged)
					case lastProviderErr != nil:
						streamErr = fmt.Errorf("provider: %w (not retried: %w)", lastProviderErr, errRematerializedMessagesChanged)
					default:
						streamErr = errRematerializedMessagesChanged
					}
					break
				}
			} else if !baseHashOK {
				baseHash, baseHashOK = hashMessages(baseMessages)
			}
			cfg.requestProgram = cfg.accessProgram()
			reqMessages := prepareRequestMessages(baseMessages, repairPartial, cfg.model, cfg.requestProgram, cfg.provider)
			// Whatever got this request here (an unstable-source fallback, a
			// compaction that found no cut, a transport repair appending the
			// partial and a hint), it never leaves over the model window minus
			// the reserve.
			if cfg.background {
				if requestCompaction == nil && cfg.settings != nil {
					requestCompaction = cfg.settings().compaction
				}
				if over, est, hard := requestOverHard(cfg, requestCompaction, reqMessages, toolSpecs); over {
					capErr := fmt.Errorf("%w: the next request is %d tokens, over %d", ErrContextCapacity, est, hard)
					if repairPartial != nil {
						// Keep the streamed partial through the stream-failure
						// path, stamped with the model that wrote it.
						assistantMsg = nil
						streamErr = fmt.Errorf("%w (not retried: %w)", streamErr, capErr)
						break
					}
					loopErr = capErr
					return loopErr
				}
			}
			req := cfg.newRequest(reqMessages, toolSpecs, cfg.requestProgram)
			shape.log(req)
			if !bound && retrySource == nil && apiWorkOrigin != nil && apiWorkOrigin.Model == cfg.model.ID && apiWorkOrigin.OAuthNotBefore != nil && time.Now().Before(*apiWorkOrigin.OAuthNotBefore) {
				req.Options.ProviderBinding = apiWorkOrigin
			}
			if !bound && retrySource != nil && cfg.requestRevision != retryRevision {
				retrySource = nil
				transportAttempt = 0
			}
			if retrySource != nil && retrySource.Model == cfg.model.ID {
				req.Options.ProviderBinding = retrySource
			}
			if bound {
				if repairPartial != nil {
					req.Options.ProviderBinding = repairPartial.ProviderSource
				} else {
					for i := len(baseMessages) - 1; i >= 0; i-- {
						if baseMessages[i].Role == "assistant" {
							req.Options.ProviderBinding = baseMessages[i].ProviderSource
							break
						}
					}
				}
			}
			if cfg.agent != nil {
				if err := cfg.agent.admitProvider(ctx, cfg.requestRevision, cfg.model, bound); err != nil {
					if errors.Is(err, core.ErrProviderReconfigured) {
						attempt--
						continue
					}
					loopErr = err
					return loopErr
				}
				req.Options.ProviderRetryAttempt = transportAttempt
				req.Options.OnProviderDispatch = func(dispatchCtx context.Context, source core.ProviderSource) error {
					return cfg.agent.admitProviderSource(dispatchCtx, cfg.requestRevision, cfg.model, bound, &source)
				}
				req.Options.OnProviderPrepare = func(prepareCtx context.Context, source core.ProviderSource) error {
					return cfg.prepareBackup(prepareCtx, &backupPrepared)
				}
				cfg.agent.mu.Lock()
				hasWaitSave := cfg.agent.providerWaitSave != nil
				cfg.agent.mu.Unlock()
				if hasWaitSave {
					req.Options.OnProviderRetry = func(waitCtx context.Context, wait core.ProviderWait) error {
						return &core.ProviderRetryReady{Attempt: wait.Attempt, Wait: &wait}
					}
				}
			}

			// A run that was blocked (a permission, a question) goes on with
			// no new run and no delivered message: this request is its work.
			if cfg.agent != nil {
				if err := cfg.agent.enterWork(WorkEntry{Work: true, Resumed: true}); err != nil {
					loopErr = err
					return loopErr
				}
			}
			if ka := cfg.keepAlive(); ka != nil {
				st := cfg.stateSnapshot()
				ka.sending(req, messages, repairPartial, cfg.convertToLLM, cfg.materializeContent, cfg.provider, &st, cfg.requestRevision)
			}
			baseMessages = nil
			haveBase = false
			ch, err := cfg.provider.Stream(ctx, req)
			req.Messages = nil
			if err != nil {
				lastProviderErr = err
				if errors.Is(err, core.ErrProviderReconfigured) {
					retrySource = nil
					transportAttempt = 0
					attempt--
					continue
				}
				var retryReady *core.ProviderRetryReady
				if errors.As(err, &retryReady) {
					if retryReady.Wait != nil {
						if err := cfg.waitProvider(ctx, *retryReady.Wait, cfg.requestRevision, bound, &waitNoteID); err != nil {
							loopErr = err
							return loopErr
						}
					}
					transportAttempt = retryReady.Attempt
					retrySource = retryReady.Source
					retryRevision = cfg.requestRevision
					attempt--
					continue
				}
				if qe, ok := core.AsQuotaExceeded(err); ok && qe.Wait != nil && qe.Provider == "anthropic" && qe.Wait.Kind == "quota_confirmed" && (qe.Wait.Scope == "seven_day" || qe.Wait.Scope == "five_hour") {
					wait := *qe.Wait
					wait.Attempt = quotaAttempt + 1
					floor := wait.ObservedAt.Add(retry.Backoff(quotaAttempt))
					if floor.After(wait.NextAttemptAt) {
						wait.NextAttemptAt = floor
					}
					if err := cfg.waitProvider(ctx, wait, cfg.requestRevision, bound, &waitNoteID); err != nil {
						loopErr = err
						return loopErr
					}
					quotaAttempt++
					attempt--
					continue
				}
				loopErr = fmt.Errorf("provider: %w", err)
				return loopErr
			}
			var consumeErr error
			assistantMsg, consumeErr = consumeStream(ctx, ch, cfg.emitter, func() {
				if cfg.agent != nil {
					cfg.agent.providerPhase("working")
				}
			})
			if consumeErr == nil {
				if repairPartial != nil {
					assistantMsg = mergeAssistant(repairPartial, assistantMsg)
				}
				streamErr = nil
				break
			}

			hasPartial := assistantMsg != nil && len(assistantMsg.Content) > 0
			var emptyErr *core.EmptyResponseError
			if errors.As(consumeErr, &emptyErr) {
				addRunCost(cfg, emptyErr.Usage)
				if reactionAck && repairPartial == nil && ctx.Err() == nil && silentReactionClose(assistantMsg) {
					// Nothing to say after a bare acknowledgement: a clean
					// close, not a failure to retry.
					silentEmpty = true
					streamErr = nil
					assistantMsg = &core.Message{Role: "assistant", Timestamp: time.Now().Unix()}
					break
				}
				if !hasPartial && ctx.Err() == nil && emptyRetries < maxEmptyRetries {
					emptyRetries++
					emptyRetry = true
					break
				}
			}
			streamErr = fmt.Errorf("stream: %w", consumeErr)
			canRepair := ctx.Err() == nil && !errors.Is(consumeErr, core.ErrAPIBackupUncertain) &&
				!errors.Is(consumeErr, core.ErrNoAutoRetry) &&
				!hasStreamedToolCalls(assistantMsg) &&
				isRetryableStreamError(streamErr) &&
				attempt < maxStreamRepairs
			if canRepair {
				if hasPartial {
					repairPartial = mergeAssistant(repairPartial, assistantMsg)
					// Now part of repairPartial: if the backoff is cancelled
					// the stop path below merges it again otherwise.
					assistantMsg = nil
				}
				if waitErr := waitStreamRepair(ctx, attempt+1, cfg.streamRepairBackoff); waitErr != nil {
					streamErr = fmt.Errorf("stream: %w", waitErr)
					break
				}
				continue
			}
			break
		}
		if ka := cfg.keepAlive(); ka != nil && !recheckContext {
			var settled *core.Message
			if streamErr == nil && !emptyRetry && !silentEmpty {
				settled = assistantMsg
			}
			ka.settled(settled)
		}
		if emptyRetry {
			inTurn = false
			emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventTurnEnd})
			continue
		}
		if recheckContext {
			// Nothing was sent: this was not a turn.
			turnCount--
			inTurn = false
			emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventTurnEnd})
			continue
		}
		if streamErr != nil {
			hasPartial := assistantMsg != nil && len(assistantMsg.Content) > 0
			if repairPartial != nil {
				assistantMsg = mergeAssistant(repairPartial, assistantMsg)
				hasPartial = assistantMsg != nil && len(assistantMsg.Content) > 0
			}
			if hasPartial {
				assistantMsg.RequestedModel = cfg.model.ID
				assistantMsg.AccessProgram = cfg.requestProgram
				toolResultErr := "Tool result unavailable: the run was cancelled before a result was recorded."
				if ctx.Err() == nil {
					assistantMsg.Content = append(assistantMsg.Content, core.TextContent(interruptedMarkerText(ctx, streamErr)))
					toolResultErr = "Tool result unavailable: the provider stream failed before a result was recorded."
				}
				msgs := []core.AgentMessage{core.WrapMessage(*assistantMsg)}
				msgs = append(msgs, errorToolResultMessages(
					extractToolCalls(assistantMsg),
					toolResultErr,
				)...)
				cfg.appendState(msgs...)
				// A partial that reported usage was paid for like any turn.
				addRunCost(cfg, assistantMsg.Usage)
				// Announce the persisted partial like any committed response,
				// before the run ends: a client that saw it stream would
				// otherwise drop it at run end until a reload. cfg.model is
				// still the model that wrote it (a switch stops before applying).
				emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventMessageEnd, Message: msgs[0], Pricing: cfg.model.Pricing})
			}
			loopErr = streamErr
			return loopErr
		}
		if assistantMsg == nil {
			loopErr = fmt.Errorf("stream: empty assistant message")
			return loopErr
		}
		// Keep the requested identity on this response. A provider can return a
		// safety fallback without changing the session's selected model.
		assistantMsg.RequestedModel = cfg.model.ID
		assistantMsg.AccessProgram = cfg.requestProgram
		if assistantMsg.ProviderSource != nil && assistantMsg.ProviderSource.Kind == "api_backup" {
			apiWorkOrigin = assistantMsg.ProviderSource
		} else {
			apiWorkOrigin = nil
		}
		// A stream succeeded: reset the consecutive-empty counter so the retry
		// budget applies per stall point, not per run.
		emptyRetries = 0

		// An empty reply to a bare reaction is neither stored nor shown.
		if !silentEmpty && reactionAck && silentReactionClose(assistantMsg) {
			switch assistantMsg.StopReason {
			case "max_tokens", "pause_turn", "continue", "refusal", "sensitive":
			default:
				silentEmpty = true
			}
		}
		reactionAck = false

		// Stamp assistant message with current compaction epoch for usage tracking.
		wrapped := core.WrapMessage(*assistantMsg)
		if assistantMsg.Usage != nil && cfg.model.Pricing != nil {
			wrapped.Custom = map[string]any{"request_cost_usd": cfg.model.Pricing.Cost(*assistantMsg.Usage)}
		}
		if cfg.state.CompactionEpoch > 0 {
			if wrapped.Custom == nil {
				wrapped.Custom = make(map[string]any)
			}
			wrapped.Custom["compaction_epoch"] = cfg.state.CompactionEpoch
		}
		// Close the loop on the last trim: AcceptTrim decided on a chars/4
		// estimate, and this is the first request whose real input size the
		// provider reports back. Logging the pair is what turns the minimum
		// gain from a guess into something tunable — and the only way to see
		// an estimator bias that would have us accept a trim that did not
		// actually fit.
		if cfg.pendingTrimPrediction > 0 && wrapped.Usage != nil {
			if real := wrapped.Usage.Input + wrapped.Usage.CacheRead + wrapped.Usage.CacheWrite; real > 0 {
				cfg.logger().Info("context trim outcome",
					"predicted_after", cfg.pendingTrimPrediction,
					"provider_input", real,
					"ratio", float64(real)/float64(cfg.pendingTrimPrediction),
				)
			}
			cfg.pendingTrimPrediction = 0
		}
		if !silentEmpty {
			// appendState assigns missing IDs on its copy. Give the live
			// MessageEnd and the saved message the same identity up front.
			wrapped.EnsureMsgID()
			cfg.appendState(wrapped)
			emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventMessageEnd, Message: wrapped, Pricing: cfg.model.Pricing})
		}

		// === STOP-REASON HANDLING (Anthropic pause_turn / refusal; OpenAI continue) ===
		// Runs after the message is committed and MessageEnd emitted, so any
		// partial text/thinking is already persisted and visible in both
		// frontends before we act on the stop reason.
		justPaused = false
		switch assistantMsg.StopReason {
		case "max_tokens":
			// A capped response can contain partial tool arguments, so never
			// execute tools from it. When no user-visible output was produced,
			// resubmit the persisted response once; this lets providers continue
			// from their signed reasoning state without injecting fake user text.
			toolCalls := extractToolCalls(assistantMsg)
			addRunCost(cfg, assistantMsg.Usage)
			// Paired before any exit, the budget stop included, so the saved
			// history never holds a tool call without its result.
			if len(toolCalls) > 0 {
				injectErrorToolResults(cfg, toolCalls, "tool call not executed: model output was truncated")
			}
			if spent, limit, over := cfg.overBudget(); over {
				loopErr = &BudgetExceededError{Spent: spent, Limit: limit}
				inTurn = false
				emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventTurnEnd})
				return loopErr
			}
			if len(toolCalls) == 0 && !hasSubstantiveText(assistantMsg) && truncationRetries < maxTruncationRetries {
				truncationRetries++
				justPaused = true
				inTurn = false
				emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventTurnEnd})
				continue
			}
			loopErr = fmt.Errorf("model output truncated after reaching max tokens")
			inTurn = false
			emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventTurnEnd})
			return loopErr

		case "pause_turn":
			// The provider paused a long-running turn and expects us to resend
			// the conversation as-is to continue. The assistant message is
			// already in cfg.state.Messages, so the next iteration replays it
			// verbatim — a natural resubmit. We do NOT drain steering here: the
			// continuation must go back unchanged; queued steers wait for the
			// next tool cycle or become follow-ups.
			pauseResubmits++
			if pauseResubmits >= maxPauseTurnResubmits {
				loopErr = fmt.Errorf("model paused %d consecutive times (pause_turn) without finishing the turn", pauseResubmits)
				inTurn = false
				emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventTurnEnd})
				return loopErr
			}
			// Account for the paused response's cost; the pre-check at the top
			// of the next iteration enforces the budget before resubmitting.
			addRunCost(cfg, assistantMsg.Usage)
			justPaused = true
			inTurn = false
			emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventTurnEnd})
			continue // resubmit the paused conversation as-is

		case "continue":
			// OpenAI Responses completed with end_turn:false — the backend says
			// the turn is not over and wants the conversation resent as-is to
			// let the model keep going (codex turn.rs:2298→418). The assistant
			// message (its reasoning/text, if any) is already persisted, so the
			// next iteration replays it verbatim. Reset the streak on real
			// progress (substantive text this turn); otherwise count it so a
			// backend that keeps saying "not done" without output can't loop
			// forever. Like pause_turn: no steering drain, skip compaction on the
			// resubmit so the message the model wants to continue isn't dropped.
			if hasSubstantiveText(assistantMsg) {
				emptyContinuations = 0
			} else {
				emptyContinuations++
			}
			if emptyContinuations >= maxEmptyContinuations {
				loopErr = fmt.Errorf("model requested continuation %d consecutive times without progress", emptyContinuations)
				inTurn = false
				emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventTurnEnd})
				return loopErr
			}
			addRunCost(cfg, assistantMsg.Usage)
			justPaused = true
			inTurn = false
			emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventTurnEnd})
			continue // resubmit the conversation as-is to continue the turn

		case "refusal", "sensitive":
			// The model declined (policy refusal) or was cut by safety filters.
			// Surface a visible error with the provider's explanation instead of
			// ending the turn in silence. The refusal's partial text is already
			// persisted/shown via the MessageEnd above.
			reason := assistantMsg.ErrorMessage
			if reason == "" {
				reason = "the model refused to complete the request"
			}
			if assistantMsg.StopReason == "sensitive" {
				reason = "content flagged by safety filters: " + reason
			}
			// A call streamed before the cut is never executed; without a
			// result the persisted history is rejected by every later request.
			if calls := extractToolCalls(assistantMsg); len(calls) > 0 {
				injectErrorToolResults(cfg, calls, "tool call not executed: the model stopped ("+assistantMsg.StopReason+") before it could run")
			}
			addRunCost(cfg, assistantMsg.Usage)
			loopErr = fmt.Errorf("model stopped (%s): %s", assistantMsg.StopReason, reason)
			inTurn = false
			emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventTurnEnd})
			return loopErr
		}
		// Any other stop reason: a real turn boundary — reset the streaks.
		pauseResubmits = 0
		emptyContinuations = 0
		truncationRetries = 0

		// Account for the response before running its tools: a child launched
		// by them must see it in the shared pool, and a cancelled or stopped
		// turn must not drop usage that was already paid for.
		addRunCost(cfg, assistantMsg.Usage)
		cfg.overBudget()

		// Extract tool calls from assistant message
		toolCalls := extractToolCalls(assistantMsg)

		if len(toolCalls) == 0 {
			// Check the budget even on the final message so callers know when
			// a run blew through the limit. Without usage of its own the run
			// still checks: the pool may have grown with what others spent.
			if spent, limit, over := cfg.overBudget(); over {
				loopErr = &BudgetExceededError{Spent: spent, Limit: limit}
				inTurn = false
				emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventTurnEnd})
				return loopErr
			}
			// Lightweight Stop hooks: capped strictly at maxStopHookRetries
			// per run to prevent infinite retry loops. Suppressed on internal
			// preparation runs (runAutoPrepare / /prepare-compact).
			if !cfg.disableStopHooks && !cfg.ephemeralCompaction && stopRetries < maxStopHookRetries && ctx.Err() == nil {
				decision := cfg.hooks.FireBeforeAgentEnd(ctx, core.StopContext{
					RetryCount:          stopRetries,
					ToolsUsed:           append([]string(nil), toolsUsed...),
					VerifiedByExtension: maps.Clone(verified),
					LastAssistantText:   core.ExtractAssistantText(core.WrapMessage(*assistantMsg)),
					SessionRole:         cfg.sessionRole,
					HasProjectOwner:     cfg.hasProjectOwner,
				})
				if err := ctx.Err(); err != nil {
					inTurn = false
					emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventTurnEnd})
					return err
				}
				if decision != nil && decision.Block {
					stopRetries++
					reason := strings.TrimSpace(decision.Reason)
					if reason == "" {
						reason = "Stop hook blocked completion."
					}
					feedbackMsg := core.WrapMessage(core.NewUserMessage("[Stop hook feedback]\n" + reason))
					feedbackMsg.Custom = map[string]any{"source": "stop_hook", "internal": true}
					feedbackMsg.EnsureMsgID()
					cfg.appendState(feedbackMsg)
					emitLifecycle(cfg, core.AgentEvent{
						Type:    core.AgentEventUserMessage,
						Message: feedbackMsg,
					})
					inTurn = false
					emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventTurnEnd})
					continue
				}
			}
			inTurn = false
			emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventTurnEnd})
			break // No tools → done
		}

		for _, tc := range toolCalls {
			if !toolsUsedSet[tc.ToolName] {
				toolsUsedSet[tc.ToolName] = true
				toolsUsed = append(toolsUsed, tc.ToolName)
			}
		}

		// Execute tool calls concurrently.
		ka := cfg.keepAlive()
		if ka != nil {
			names := make([]string, 0, len(toolCalls))
			for _, tc := range toolCalls {
				names = append(names, tc.ToolName)
			}
			ka.tools(ctx, names)
		}
		claimed, allRejected, resultSig, onlyReactions := executeTools(ctx, cfg, toolCalls, verified)
		if ka != nil {
			ka.tools(ctx, nil)
		}

		// Doom loop detection: consecutive turns with identical tool calls and
		// identical results. Turns made only of exempt status/wait tools
		// (polling background async work) neither count nor reset the streak,
		// and a batch the human fully refused is not the model repeating itself.
		var doomErr error
		if nonExempt := filterDoomLoopCalls(toolCalls); len(nonExempt) > 0 && !allRejected {
			sig := toolCallSignature(nonExempt) + resultSig
			if sig == lastToolSig {
				repeatCount++
			} else {
				lastToolSig, repeatCount, nudged = sig, 1, false
			}
			if repeatCount >= doomLoopStopAt {
				var callNames []string
				for _, tc := range nonExempt {
					callNames = append(callNames, fmt.Sprintf("%s(%v)", tc.ToolName, tc.Arguments))
				}
				doomErr = fmt.Errorf("%w: identical tool calls with identical results repeated %d times in a row: %v", ErrDoomLoop, repeatCount, callNames)
			} else if repeatCount >= doomLoopNudgeAt && !nudged {
				nudged = true
				cfg.appendState(doomLoopNudge(repeatCount))
			}
		}
		if cfg.steerMu != nil {
			cfg.steerMu.Lock()
		}
		// The claimed prefix is committed before the cancellation check: its
		// items left the live queue, so neither recall nor the unwind can still
		// restore or discard them, and the tool results above are already in
		// history for it to follow.
		deliverSteers(cfg, claimed)
		if len(claimed) > 0 {
			apiWorkOrigin = nil
		}

		// A stopped run must not deliver its queued steers in the narrow gap after
		// a cancelled tool returns. The abort cleanup owns discarding them, while
		// the frontend restores them to the composer for an explicit resend.
		if err := ctx.Err(); err != nil {
			if cfg.steerMu != nil {
				cfg.steerMu.Unlock()
			}
			return err
		}

		// Inject steering messages between steps.
		delivered := len(claimed) > 0
		if cfg.drainSteers != nil {
			drained := cfg.drainSteers()
			deliverSteers(cfg, drained)
			if len(drained) > 0 {
				apiWorkOrigin = nil
				delivered = true
			}
		}
		// Delivered input is work entering, told under the same lock.
		var workErr error
		if delivered && cfg.agent != nil && cfg.steerMu != nil {
			workErr = cfg.agent.enterWorkLocked(WorkEntry{Work: true})
		}
		if cfg.steerMu != nil {
			cfg.steerMu.Unlock()
		}
		if workErr != nil {
			loopErr = workErr
			return loopErr
		}
		reactionAck = onlyReactions && !delivered

		// Budget check — after tool execution so conversation state has matching
		// tool_result messages for every tool_call (no dangling calls).
		if spent, limit, over := cfg.overBudget(); over {
			loopErr = &BudgetExceededError{Spent: spent, Limit: limit}
			return loopErr
		}

		if doomErr != nil {
			loopErr = doomErr
			return loopErr
		}

		inTurn = false
		emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventTurnEnd})
	}

	// agent_end emitted by defer
	return nil
}

// deliverSteers appends steer messages to the history, announces each one and
// settles their in-flight native bytes. Call it under steerMu.
func deliverSteers(cfg *loopConfig, steered []core.SteerItem) {
	if len(steered) == 0 {
		return
	}
	for _, item := range steered {
		um := core.WrapMessage(steerMessage(item))
		um.Custom = item.Custom
		um.MsgID = item.MsgID
		um.EnsureMsgID()
		cfg.appendState(um)
		// Carry the message's MsgID so serve can publish it on the Steered
		// event; clients dedup the user message by MsgID (the reconnect
		// snapshot may already contain it). Message carries the injected blocks
		// so a steer with attachments renders live with its images, exactly
		// like the prompt announced by AgentEventUserMessage.
		//
		// The blocks are cloned for the event: um is already in the agent's
		// history, and subscribers receive events asynchronously — one that
		// mutates a block (or its Arguments map) would otherwise corrupt the
		// history the next provider request replays.
		announced := um
		announced.Content = core.CloneContent(um.Content)
		emitLifecycle(cfg, core.AgentEvent{Type: core.AgentEventSteer, SteerID: item.ID, MsgID: um.MsgID, Text: item.Text, Message: announced})
	}
	// The items are now in history; settle their in-flight native-content
	// bytes (paired with the drain or claim that took them from the queue).
	if cfg.settleSteers != nil {
		cfg.settleSteers(steered)
	}
}

// consumeStream reads events from the provider channel, builds the assistant message,
// and emits AgentEvents for each streaming event.
//
// Semantics: message_end means the provider finished emitting this assistant
// message. It does not mean the turn has ended (tool execution may still follow).
func consumeStream(ctx context.Context, ch <-chan core.AssistantEvent, emitter *Emitter, onStart ...func()) (*core.Message, error) {
	var finalMsg *core.Message
	var startMsg *core.Message
	started := false

	// Accumulate partial content so failures cannot discard output already shown.
	var partialText strings.Builder
	var partialThinking strings.Builder
	var partialToolCalls []core.Content
	var toolCallIndexes map[string]int

	accumulate := func(event core.AssistantEvent) {
		switch event.Type {
		case core.ProviderEventStart:
			if event.Partial != nil {
				metadata := *event.Partial
				startMsg = &metadata
			}
		case core.ProviderEventTextDelta:
			partialText.WriteString(event.Delta)
		case core.ProviderEventThinkingDelta:
			partialThinking.WriteString(event.Delta)
		case core.ProviderEventToolCallStart, core.ProviderEventToolCallDelta:
			if event.ToolCallID == "" {
				return
			}
			if idx, ok := toolCallIndexes[event.ToolCallID]; ok {
				if event.ToolName != "" {
					partialToolCalls[idx].ToolName = event.ToolName
				}
				if event.PartialArgs != nil {
					partialToolCalls[idx].Arguments = event.PartialArgs
				}
				return
			}
			if toolCallIndexes == nil {
				toolCallIndexes = make(map[string]int)
			}
			toolCallIndexes[event.ToolCallID] = len(partialToolCalls)
			partialToolCalls = append(partialToolCalls, core.ToolCallContent(event.ToolCallID, event.ToolName, event.PartialArgs))
		}
	}

	partialMessage := func() *core.Message {
		if finalMsg != nil {
			return finalMsg
		}
		if partialText.Len() == 0 && partialThinking.Len() == 0 && len(partialToolCalls) == 0 {
			return nil
		}
		partial := &core.Message{Role: "assistant", Timestamp: time.Now().Unix()}
		if startMsg != nil {
			*partial = *startMsg
			partial.Content = nil
		}
		partial.EnsureMsgID()
		if partialThinking.Len() > 0 {
			partial.Content = append(partial.Content, core.Content{
				Type:     "thinking",
				Thinking: partialThinking.String(),
			})
		}
		if partialText.Len() > 0 {
			partial.Content = append(partial.Content, core.TextContent(partialText.String()))
		}
		partial.Content = append(partial.Content, core.CloneContent(partialToolCalls)...)
		return partial
	}

	for {
		select {
		case <-ctx.Done():
			// Drain any remaining buffered events from the channel.
			// Use a short timeout — the provider goroutine may not close
			// the channel promptly after context cancellation.
			drainTimer := time.NewTimer(100 * time.Millisecond)
			defer drainTimer.Stop()
		drain:
			for {
				select {
				case event, ok := <-ch:
					if !ok {
						break drain
					}
					accumulate(event)
					switch event.Type {
					case core.ProviderEventDone:
						if event.Message != nil {
							// Capture the complete message but keep draining; do not
							// early-return. finalMsg is preferred below over the
							// truncated partial.
							finalMsg = event.Message
						}
					}
				case <-drainTimer.C:
					break drain
				}
			}
			// A cancelled turn always returns ctx.Err() so the caller stops and
			// does NOT execute tool calls. Prefer the complete message if one
			// was received — either via the normal path before cancellation or
			// during the drain above; the top-level select is a race, so relying
			// on which branch consumed the final Done would be non-deterministic.
			return partialMessage(), ctx.Err()
		case event, ok := <-ch:
			if !ok {
				// Channel closed. A provider can deliver its Done and close
				// after the run was cancelled; select picks among ready cases
				// at random, so cancellation must win here too or the caller
				// would execute the tool calls of a stopped run.
				if err := ctx.Err(); err != nil {
					return partialMessage(), err
				}
				if finalMsg == nil {
					return partialMessage(), fmt.Errorf("stream ended without final message")
				}
				return finalMsg, nil
			}

			if !started && ctx.Err() == nil {
				progress := false
				switch event.Type {
				case core.ProviderEventStart:
					progress = true
				case core.ProviderEventTextDelta, core.ProviderEventThinkingDelta:
					progress = event.Delta != ""
				case core.ProviderEventToolCallStart, core.ProviderEventToolCallDelta:
					progress = event.ToolCallID != ""
				case core.ProviderEventDone:
					progress = event.Message != nil
				}
				if progress {
					started = true
					for _, notify := range onStart {
						if notify != nil {
							notify()
						}
					}
				}
			}

			// Emit as message_update
			emitter.Emit(core.AgentEvent{
				Type:           core.AgentEventMessageUpdate,
				AssistantEvent: &event,
			})

			switch event.Type {
			case core.ProviderEventStart:
				if event.Partial != nil {
					emitter.Emit(core.AgentEvent{
						Type:    core.AgentEventMessageStart,
						Message: core.WrapMessage(*event.Partial),
					})
				}
			case core.ProviderEventDone:
				finalMsg = event.Message
			case core.ProviderEventError:
				if event.Error != nil {
					return partialMessage(), event.Error
				}
				return partialMessage(), fmt.Errorf("provider stream error")
			}
			accumulate(event)
		}
	}
}

// ErrUnresolvedAttachment reports a provider-bound request that still carries
// an attachment reference with no bytes. It is a bug in the producing or
// materializing side, never something the user can fix by retrying.
var ErrUnresolvedAttachment = errors.New("unresolved attachment reference in provider request")

// checkResolvedAttachments enforces the invariant at the only place shared by
// every agent: no image/document block may reach the provider with an
// AttachmentID and no Data. Failing here turns a silently invisible image into
// a visible error.
func checkResolvedAttachments(msgs []core.Message) error {
	for _, msg := range msgs {
		for _, content := range msg.Content {
			if content.Type != "image" && content.Type != "document" {
				continue
			}
			if content.AttachmentID != "" && content.Data == "" {
				return fmt.Errorf("%w: %s block %q was not materialized (the model would see nothing)",
					ErrUnresolvedAttachment, content.Type, content.AttachmentID)
			}
		}
	}
	return nil
}

// defaultConvertToLLM filters AgentMessages to LLM-compatible Messages.
// Converts compaction_summary to a user message with a wrapper.
func defaultConvertToLLM(msgs []core.AgentMessage) []core.Message {
	var result []core.Message
	for _, m := range msgs {
		if m.Role == "compaction_summary" {
			text := ""
			for _, c := range m.Content {
				if c.Type == "text" {
					text += c.Text
				}
			}
			result = append(result, core.Message{
				Role: "user",
				Content: []core.Content{core.TextContent(
					"The conversation history before this point was compacted into the following summary:\n\n<summary>\n" + text + "\n</summary>",
				)},
				Timestamp: m.Timestamp,
			})
			continue
		}
		if m.IsLLMMessage() {
			result = append(result, m.Message)
		}
	}
	return result
}

// extractToolCalls extracts tool_call content blocks from an assistant message.
func extractToolCalls(msg *core.Message) []core.Content {
	var calls []core.Content
	for _, c := range msg.Content {
		if c.Type == "tool_call" {
			calls = append(calls, c)
		}
	}
	return calls
}

// A provider may stream reasoning or whitespace before reporting an empty
// response. Judge both that partial and a normal final by visible output.
func silentReactionClose(msg *core.Message) bool {
	return msg == nil || (!hasSubstantiveText(msg) && !hasStreamedToolCalls(msg))
}

// hasSubstantiveText reports whether an assistant message carries visible text
// output (non-blank). Used to tell a "continue" turn that made real progress
// from an empty/reasoning-only continuation, so a no-progress streak can be
// capped. Tool calls never reach this path (they end the turn as tool_use).
func hasSubstantiveText(msg *core.Message) bool {
	for _, c := range msg.Content {
		if c.Type == "text" && strings.TrimSpace(c.Text) != "" {
			return true
		}
	}
	return false
}

// toolExecSlot holds the state for one tool call during parallel execution.
type toolExecSlot struct {
	tc                 core.Content
	approved           bool
	startEmitted       bool
	rejectReason       string      // rejection reason (empty if approved)
	rejectKind         string      // "permission" or "other"
	permissionFeedback string      // optional approved feedback note from permission prompt
	result             core.Result // populated after execution
	isError            bool
	validationError    bool // rejected by ValidateToolCall
	humanRejected      bool // the human refused it, at the permission prompt or in the tool's own
	executed           bool // Execute was reached after admitToolStart
	verifyPassed       bool
	editedPaths        []string
}

const (
	rejectKindPermission = "permission"
	rejectKindOther      = "other"
)

// preflightToolCall runs guardrails, the permission check, extension hooks
// and validation for one call, marking the slot approved or recording why it
// was rejected.
func preflightToolCall(ctx context.Context, cfg *loopConfig, slot *toolExecSlot, index int) {
	tc := slot.tc
	maxCalls := cfg.maxToolCallsPerTurn
	if maxCalls > 0 && index >= maxCalls {
		slot.rejectReason = "Tool call skipped: max tool calls per turn exceeded"
		slot.rejectKind = rejectKindOther
		return
	}

	// Emit start right before permission evaluation so the UI can show
	// what is being requested before the prompt appears.
	cfg.emitter.Emit(core.AgentEvent{
		Type:       core.AgentEventToolExecStart,
		ToolCallID: tc.ToolCallID,
		ToolName:   tc.ToolName,
		Args:       core.CloneArgs(tc.Arguments),
	})
	slot.startEmitted = true
	// A deferred tool the conversation never loaded: its schema and how to
	// load it, before anyone is asked to approve a call made blind.
	if spec, unloaded := cfg.unloadedDeferredTool(tc.ToolName); unloaded {
		slot.rejectReason = toolsearch.NotLoadedText(spec)
		slot.rejectKind = rejectKindOther
		return
	}
	// Best effort: flush start to subscribers before we might block on
	// permission checks, so the UI sees the tool call first.
	if cfg.permissionCheck != nil {
		cfg.emitter.Drain(250 * time.Millisecond)
	}

	// Permission check (may block waiting for user approval).
	if cfg.permissionCheck != nil {
		if decision := cfg.permissionCheck(ctx, tc.ToolName, tc.Arguments); decision != nil && decision.Block {
			kind := decision.Kind
			if kind == "" {
				kind = core.ToolCallDecisionKindPermission
			}
			if kind == core.ToolCallDecisionKindPermission {
				slot.rejectReason = "Permission denied: " + decision.Reason
				slot.rejectKind = rejectKindPermission
			} else {
				slot.rejectReason = "Tool call blocked: " + decision.Reason
				slot.rejectKind = rejectKindOther
			}
			return
		}
	}
	slot.permissionFeedback = permission.PopApprovedFeedback(tc.Arguments)
	if decision := cfg.hooks.FireToolCall(ctx, tc.ToolName, tc.Arguments); decision != nil && decision.Block {
		slot.rejectReason = "Tool call blocked: " + decision.Reason
		slot.rejectKind = rejectKindOther
		return
	}
	if err := validateToolCall(cfg, tc); err != nil {
		slot.rejectReason = "Parameter validation error: " + err.Error()
		slot.rejectKind = rejectKindOther
		slot.validationError = true
		return
	}
	slot.approved = true
}

// executeTools runs tool calls concurrently using a three-phase approach:
//
//  1. Pre-flight (sequential): guardrails, permission checks, extension hooks,
//     and validation. Tool start is emitted per-call right before permission check.
//  2. Execute (concurrent): approved calls run in parallel goroutines.
//     Each writes to its own slot — no shared mutable state.
//  3. Collect (sequential, on this goroutine): as each call finishes, run its
//     FireToolResult hooks and emit tool_execution_end; once all are done,
//     append the tool_result messages.
//
// End events follow completion order, so a quick call batched with a long one
// (e.g. a subagent_wait) is reported finished when it finishes, not when the
// batch does. Result messages are still appended in the same order as tool
// calls, regardless of execution completion order.
//
// It returns the steer items the batch claimed when it withdrew unstarted
// calls. The caller owns them: they are no longer in the live queue and must
// reach history, even when the run was stopped meanwhile. It also reports
// whether every non-exempt call (and at least one) was refused by the human.
func executeTools(ctx context.Context, cfg *loopConfig, toolCalls []core.Content, verified map[string]bool) ([]core.SteerItem, bool, string, bool) {
	slots := make([]toolExecSlot, len(toolCalls))
	batch := &toolBatch{}

	// Phase 1: pre-flight (sequential). A rejected call never runs, so it is
	// reported ended right away; its result is appended in order with the rest.
	for i, tc := range toolCalls {
		// The call owns its args from here: the assistant message that carries
		// tc is already published, and permission, hooks and tools adjust them.
		slots[i].tc = tc.Clone()
		preflightToolCall(ctx, cfg, &slots[i], i)
		if !slots[i].approved {
			slots[i].humanRejected = slots[i].rejectKind == rejectKindPermission
			endRejectedToolCall(cfg, &slots[i])
		}
	}
	onlyWaits := true
	for i := range slots {
		if slots[i].approved && !steerInterruptibleWaitTools[slots[i].tc.ToolName] {
			onlyWaits = false
			break
		}
	}
	batch.reportEligible = onlyWaits

	// Phase 2: execute with conflict-aware scheduling.
	//
	// ReadOnly tools run in parallel with everything. WritePath tools
	// sharing the same lock key run sequentially (preserving original order),
	// but different keys run in parallel. Shell/Unknown tools act as barriers:
	// they wait for all prior non-read calls before executing.
	finished := make(chan int, len(slots))
	pending := 0

	pathDone := map[string]<-chan struct{}{} // per-path: signals when prior writer finishes
	var lastShell <-chan struct{}            // last shell completion (nil initially)

	for i := range slots {
		if !slots[i].approved {
			continue
		}
		t, _ := cfg.lookupTool(slots[i].tc.ToolName)
		effect := t.Effect

		// WritePath with failed LockKey → treat as shell.
		var lockKey string
		if effect == core.EffectWritePath {
			if t.LockKey != nil {
				lockKey = t.LockKey(slots[i].tc.Arguments)
			}
			if lockKey == "" {
				effect = core.EffectShell
			}
		}

		switch effect {
		case core.EffectReadOnly:
			// A read targeting a specific path (LockKey set) must not run
			// concurrently with a writer or shell touching that same path, or it
			// could observe a half-written file. It chains on the path like a
			// writer; path-less reads still run fully in parallel.
			var rKey string
			if t.LockKey != nil {
				rKey = t.LockKey(slots[i].tc.Arguments)
			}
			if rKey == "" {
				pending++
				go func(idx int) {
					defer func() { finished <- idx }()
					slots[idx].result, slots[idx].isError, slots[idx].executed = runToolInBatch(ctx, cfg, slots[idx].tc, batch)
				}(i)
				break
			}
			done := make(chan struct{})
			waitForPath := pathDone[rKey]
			waitForShell := lastShell
			pathDone[rKey] = done
			pending++
			go func(idx int, wPath, wShell <-chan struct{}) {
				defer func() { finished <- idx }()
				defer close(done)
				if wPath != nil {
					<-wPath
				}
				if wShell != nil {
					<-wShell
				}
				slots[idx].result, slots[idx].isError, slots[idx].executed = runToolInBatch(ctx, cfg, slots[idx].tc, batch)
			}(i, waitForPath, waitForShell)

		case core.EffectWritePath:
			done := make(chan struct{})
			waitForPath := pathDone[lockKey] // nil if first writer to this path
			waitForShell := lastShell        // wait for most recent shell barrier
			pathDone[lockKey] = done

			pending++
			go func(idx int, wPath, wShell <-chan struct{}) {
				defer func() { finished <- idx }()
				defer close(done)
				if wPath != nil {
					<-wPath
				}
				if wShell != nil {
					<-wShell
				}
				slots[idx].result, slots[idx].isError, slots[idx].executed = runToolInBatch(ctx, cfg, slots[idx].tc, batch)
			}(i, waitForPath, waitForShell)

		default: // EffectShell, EffectUnknown, EffectInteractive
			done := make(chan struct{})
			pending++
			// Wait for all pending path writers + previous shell.
			waits := make([]<-chan struct{}, 0, len(pathDone)+1)
			for _, ch := range pathDone {
				waits = append(waits, ch)
			}
			if lastShell != nil {
				waits = append(waits, lastShell)
			}
			go func(idx int, waits []<-chan struct{}) {
				defer func() { finished <- idx }()
				defer close(done)
				for _, w := range waits {
					<-w
				}
				slots[idx].result, slots[idx].isError, slots[idx].executed = runToolInBatch(ctx, cfg, slots[idx].tc, batch)
			}(i, waits)
			// Shell becomes the new barrier; reset path tracking.
			lastShell = done
			pathDone = map[string]<-chan struct{}{}
		}
	}

	// Phase 3: report each call as it finishes, then append results in
	// original order.
	for ; pending > 0; pending-- {
		i := <-finished
		resultWithFeedback := appendPermissionFeedback(slots[i].result, slots[i].permissionFeedback)
		// Capture execution facts before hooks can replace the result.
		if slots[i].executed && !slots[i].isError {
			slots[i].verifyPassed = slots[i].tc.ToolName == "verify"
			slots[i].editedPaths = editedPaths(slots[i].tc, slots[i].result)
		}
		slots[i].humanRejected = resultWithFeedback.Custom["rejected"] == true
		result := cfg.hooks.FireToolResult(ctx, slots[i].tc.ToolName, slots[i].tc.Arguments, resultWithFeedback, slots[i].isError)
		if slots[i].humanRejected {
			custom := make(map[string]any, len(result.Custom)+1)
			for k, v := range result.Custom {
				custom[k] = v
			}
			custom["rejected"] = true
			result.Custom = custom
		}
		slots[i].result, slots[i].isError = result, result.IsError
		cfg.emitter.Emit(core.AgentEvent{
			Type:       core.AgentEventToolExecEnd,
			ToolCallID: slots[i].tc.ToolCallID,
			ToolName:   slots[i].tc.ToolName,
			Result:     &result,
			IsError:    result.IsError,
			Rejected:   slots[i].humanRejected,
		})
	}
	onlyReactions := len(slots) > 0
	nonExempt, rejectedCount := 0, 0
	for i := range slots {
		// verify is a shell barrier: call order, not the order of finish
		// notifications, orders it relative to every file write.
		if slots[i].tc.ToolName == "verify" {
			for ext := range verified {
				verified[ext] = slots[i].verifyPassed && !slots[i].isError
			}
		}
		for _, path := range slots[i].editedPaths {
			verified[filepath.Ext(filepath.Clean(path))] = false
		}
		if slots[i].tc.ToolName != "react" || slots[i].isError || slots[i].result.Custom["source"] != core.SourceReaction {
			onlyReactions = false
		}
		cfg.appendState(toolResultMessage(slots[i].tc, slots[i].result, slots[i].isError, slots[i].humanRejected))
		if doomLoopExemptTools[slots[i].tc.ToolName] {
			continue
		}
		nonExempt++
		if slots[i].humanRejected {
			rejectedCount++
		}
	}
	return batch.steers, nonExempt > 0 && nonExempt == rejectedCount, resultSignature(slots, attachmentResolver(ctx, cfg)), onlyReactions
}

// editedPaths uses the files actually applied by a patch, including both
// sides of a rename. Extension policy belongs to the project hook.
func editedPaths(tc core.Content, result core.Result) []string {
	switch tc.ToolName {
	case "edit", "write", "multiedit":
		path, _ := tc.Arguments["path"].(string)
		return []string{path}
	case "apply_patch":
		files, _ := result.Custom[core.CustomKeyPatchFiles].([]tool.PatchFileDisplay)
		var paths []string
		for _, file := range files {
			paths = append(paths, file.Path)
			if file.MovePath != "" {
				paths = append(paths, file.MovePath)
			}
		}
		return paths
	}
	return nil
}

// attachmentResolver returns the loop's materializer as a content resolver,
// or nil when attachments are not externalized.
func attachmentResolver(ctx context.Context, cfg *loopConfig) func([]core.Content) []core.Content {
	if cfg.materializeContent == nil {
		return nil
	}
	return func(blocks []core.Content) []core.Content {
		out, err := cfg.materializeContent(ctx, []core.Message{{Role: "user", Content: blocks}}, "")
		if err != nil || len(out) != 1 {
			return blocks
		}
		return out[0].Content
	}
}

// resultSignature hashes the results of a batch's non-exempt calls, in call
// order, so the doom-loop detector can tell a stuck run from progress. An
// attachment ID names one occurrence of the bytes, not the bytes (re-reading
// an unchanged image mints a fresh ID), so externalized blocks are resolved
// and hashed by content; if that fails the ID is dropped and the size and MIME
// type stand in.
func resultSignature(slots []toolExecSlot, resolve func([]core.Content) []core.Content) string {
	h := sha256.New()
	for i := range slots {
		if doomLoopExemptTools[slots[i].tc.ToolName] {
			continue
		}
		blocks := slots[i].result.Content
		if resolve != nil && hasAttachment(blocks) {
			blocks = resolve(blocks)
		}
		for _, c := range blocks {
			c.AttachmentID = ""
			if b, err := json.Marshal(c); err == nil {
				h.Write(b)
			}
		}
		if slots[i].isError {
			h.Write([]byte{1})
		}
		h.Write([]byte{0})
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func hasAttachment(blocks []core.Content) bool {
	for _, c := range blocks {
		if c.AttachmentID != "" {
			return true
		}
	}
	return false
}

func appendPermissionFeedback(result core.Result, feedback string) core.Result {
	if feedback == "" {
		return result
	}
	feedback = "Permission feedback: " + feedback
	for i := range result.Content {
		if result.Content[i].Type == "text" {
			text := result.Content[i].Text
			if text == "" {
				result.Content[i].Text = feedback
			} else {
				result.Content[i].Text = text + "\n\n" + feedback
			}
			return result
		}
	}
	result.Content = append(result.Content, core.TextContent(feedback))
	return result
}

// toolBatch is what the calls of one executeTools share at their logical start.
type toolBatch struct {
	// reportEligible lets a report wake the batch's waits: set when every
	// approved call is an interruptible wait.
	reportEligible bool
	// steers is the prefix claimed, under steerMu, by the call that first
	// withdrew. Every call that reaches its start while it is non-empty is
	// withdrawn too, and executeTools returns it for delivery.
	steers []core.SteerItem
}

const (
	toolCancelledBeforeStart = "Tool result unavailable: the run was cancelled before a result was recorded."
	toolWithdrawnForSteer    = "Tool call not executed: a new user message arrived."
)

// lockSteers takes steerMu when the loop has one.
func (cfg *loopConfig) lockSteers() func() {
	if cfg.steerMu == nil {
		return func() {}
	}
	cfg.steerMu.Lock()
	return cfg.steerMu.Unlock
}

// admitToolStart decides a call's logical start, right before Execute. It
// runs under steerMu, the lock Abort, steer admission and RedirectQueued hold:
// a confirmed Stop or a redirecting steer either precedes it and the call is
// not executed, or follows it and finds the call started. It returns the reason
// the call is not executed, or "" when it may start.
func admitToolStart(runCtx context.Context, cfg *loopConfig, batch *toolBatch) string {
	defer cfg.lockSteers()()
	if runCtx.Err() != nil {
		return toolCancelledBeforeStart
	}
	if len(batch.steers) > 0 {
		return toolWithdrawnForSteer
	}
	if cfg.claimSteers != nil {
		if claimed := cfg.claimSteers(); len(claimed) > 0 {
			batch.steers = claimed
			return toolWithdrawnForSteer
		}
	}
	// The call's work starts now. A run blocked on a permission resumes here,
	// before its next provider request: that request is too late to tell the
	// session's work it proceeds.
	if cfg.agent != nil {
		if err := cfg.agent.enterWorkLocked(WorkEntry{Work: true, Resumed: true}); err != nil {
			return err.Error()
		}
	}
	return ""
}

// runTool calls a tool's Execute function and streams partial results.
// No lifecycle events — the caller controls event ordering.
// Panics in Execute are recovered and returned as error results.
func runTool(ctx context.Context, cfg *loopConfig, tc core.Content) (result core.Result, isError bool) {
	result, isError, _ = runToolInBatch(ctx, cfg, tc, &toolBatch{})
	return result, isError
}

func runToolInBatch(ctx context.Context, cfg *loopConfig, tc core.Content, batch *toolBatch) (result core.Result, isError, executed bool) {
	t, ok := cfg.lookupTool(tc.ToolName)
	if !ok {
		return core.ErrorResult(fmt.Sprintf("unknown tool: %s", tc.ToolName)), true, false
	}
	if t.Execute == nil {
		return core.ErrorResult(fmt.Sprintf("tool %s has no execute function", tc.ToolName)), true, false
	}

	defer func() {
		if r := recover(); r != nil {
			cfg.emitter.logger.Error("tool panic recovered", "tool", tc.ToolName, "error", r)
			result = core.ErrorResult(fmt.Sprintf("tool %s panicked: %v", tc.ToolName, r))
			isError = true
		}
	}()

	// The run's own context is this invocation's identity: a wait gets a
	// derived one that a steer may cancel without stopping the run.
	runCtx := ctx
	// A tool may keep onUpdate past its return or its run. Its updates are
	// published only while this invocation is open and its run not stopped,
	// checked under steerMu so a Stop cannot interleave with the publication.
	// The update is lossy, so Emit never blocks while steerMu is held. closed
	// is atomic for a loop without steerMu.
	var closed atomic.Bool
	onUpdate := func(partial core.Result) {
		defer cfg.lockSteers()()
		if closed.Load() || runCtx.Err() != nil {
			return
		}
		cfg.emitter.Emit(core.AgentEvent{
			Type:       core.AgentEventToolExecUpdate,
			ToolCallID: tc.ToolCallID,
			ToolName:   tc.ToolName,
			Result:     &partial,
			Origin:     runCtx,
		})
	}
	defer func() {
		defer cfg.lockSteers()()
		closed.Store(true)
	}()

	ctx = core.WithToolCallID(ctx, tc.ToolCallID)
	ctx = core.WithToolCallMessageID(ctx, cfg.toolCallOrigin(tc.ToolCallID))
	if steerInterruptibleWaitTools[tc.ToolName] && cfg.registerSteerWait != nil {
		var cancel context.CancelCauseFunc
		ctx, cancel = context.WithCancelCause(ctx)
		defer cfg.registerSteerWait(cancel, batch.reportEligible)()
	}
	// A Stop can land after the stream was accepted: during pre-flight, while
	// an earlier call holds the shell/path barrier, or during the preparation
	// above. Many tools ignore ctx, so a call not yet started must not start.
	if reason := admitToolStart(runCtx, cfg, batch); reason != "" {
		return core.ErrorResult(reason), true, false
	}
	executed = true
	result, err := t.Execute(ctx, tc.Arguments, onUpdate)
	if err != nil {
		return core.ErrorResult(err.Error()), true, executed
	}
	return result, result.IsError, executed
}

// endRejectedToolCall reports a rejected call (skipped, blocked, permission
// denied, or failed validation) as ended and keeps its error result in the
// slot, for executeTools to append in call order.
func endRejectedToolCall(cfg *loopConfig, slot *toolExecSlot) {
	if !slot.startEmitted {
		cfg.emitter.Emit(core.AgentEvent{
			Type:       core.AgentEventToolExecStart,
			ToolCallID: slot.tc.ToolCallID,
			ToolName:   slot.tc.ToolName,
			Args:       core.CloneArgs(slot.tc.Arguments),
		})
	}
	reason := slot.rejectReason
	if reason == "" {
		reason = "Tool call rejected"
	}
	result := core.ErrorResult(reason)
	slot.result, slot.isError = result, true
	cfg.emitter.Emit(core.AgentEvent{
		Type:       core.AgentEventToolExecEnd,
		ToolCallID: slot.tc.ToolCallID,
		ToolName:   slot.tc.ToolName,
		IsError:    true,
		Rejected:   slot.rejectKind == rejectKindPermission,
		Result:     &result,
	})
}

// injectErrorToolResults appends a tool_result message for each pending tool_call
// so the conversation stays valid when the run is aborted (e.g. doom loop).
// Without this, providers like Anthropic reject the session on resume because
// every tool_use must have a matching tool_result.
func injectErrorToolResults(cfg *loopConfig, toolCalls []core.Content, errMsg string) {
	cfg.appendState(errorToolResultMessages(toolCalls, errMsg)...)
}

func errorToolResultMessages(toolCalls []core.Content, errMsg string) []core.AgentMessage {
	msgs := make([]core.AgentMessage, 0, len(toolCalls))
	for _, tc := range toolCalls {
		content := []core.Content{core.TextContent(errMsg)}
		msg := core.WrapMessage(core.NewToolResultMessage(
			tc.ToolCallID, tc.ToolName, content, true,
		))
		msgs = append(msgs, msg)
	}
	return msgs
}

// addRunCost accumulates the USD cost of a usage record into the run total
// whenever the model has pricing, independent of whether a budget cap is
// active. This keeps Agent.RunCost() a faithful measure of real spend even for
// unlimited-budget runs; budget *enforcement* stays gated on maxBudget > 0 at
// each call site.
func addRunCost(cfg *loopConfig, usage *core.Usage) {
	addRunCostAt(cfg, cfg.model.Pricing, usage)
}

// addRunCostAt is addRunCost for a call not served by the session model (a
// compaction summarizer).
func addRunCostAt(cfg *loopConfig, pricing *core.Pricing, usage *core.Usage) {
	if usage != nil && pricing != nil {
		cfg.runCost += pricing.Cost(*usage)
	}
}

// commitCompaction hands a compaction to the owner's commit.
func commitCompaction(cfg *loopConfig, ctx context.Context, originals []core.AgentMessage, payload *core.CompactionPayload, checkpointGen *uint64) error {
	if err := cfg.commitCompaction(ctx, core.CompactionCommit{Originals: originals, Payload: payload, Trims: cfg.trims.Load(), CheckpointGeneration: checkpointGen}); err != nil {
		return &core.CompactionNotSavedError{Payload: payload, Err: err}
	}
	return nil
}

// filterDoomLoopCalls drops exempt status/wait tool calls from a turn's tool
// set for doom-loop accounting. Polling background async work (or blocking on a
// wait) is legitimate repetition and must not trip the detector.
func filterDoomLoopCalls(calls []core.Content) []core.Content {
	var out []core.Content
	for _, c := range calls {
		if doomLoopExemptTools[c.ToolName] {
			continue
		}
		out = append(out, c)
	}
	return out
}

// toolCallSignature produces a stable hash of a set of tool calls (name + args)
// for doom loop detection. Order-sensitive — same calls in same order = same sig.
func toolCallSignature(calls []core.Content) string {
	h := sha256.New()
	for _, c := range calls {
		h.Write([]byte(c.ToolName))
		h.Write([]byte{0})
		// Marshal args deterministically enough for repeat detection.
		if b, err := json.Marshal(c.Arguments); err == nil {
			h.Write(b)
		}
		h.Write([]byte{0})
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// toolResultMessage creates an AgentMessage wrapping a tool result.
func toolResultMessage(tc core.Content, result core.Result, isError bool, rejected bool) core.AgentMessage {
	msg := core.WrapMessage(core.NewToolResultMessage(
		tc.ToolCallID, tc.ToolName,
		result.Content, isError,
	))
	for key, value := range result.Custom {
		if msg.Custom == nil {
			msg.Custom = make(map[string]any)
		}
		msg.Custom[key] = value
	}
	if rejected {
		if msg.Custom == nil {
			msg.Custom = make(map[string]any)
		}
		msg.Custom["rejected"] = true
	}
	return msg
}

// strategyAllowsNotice reports whether this run should warn the agent before an
// automatic compaction.
func strategyAllowsNotice(cfg *loopConfig) bool {
	if cfg.compactStrategy == nil {
		return false
	}
	switch cfg.compactStrategy() {
	case core.CompactNotify, core.CompactPrepare:
		return true
	}
	return false
}

// doomLoopNudge warns the model once per streak, as an internal user-role
// message after the tool results: appending keeps the prompt cache intact,
// which rewriting an earlier result would not.
func doomLoopNudge(repeats int) core.AgentMessage {
	text := fmt.Sprintf(
		"<system-reminder>\nYou have made the same tool call %d times in a row and got the same result each time. Repeating it again will not help: change your approach, or explain what is blocking you. The run will be stopped if this continues.\n</system-reminder>",
		repeats,
	)
	msg := core.WrapMessage(core.NewUserMessage(text))
	msg.Custom = map[string]any{"source": "doom_loop_nudge", "internal": true}
	return msg
}

// compactionNotice is the message the agent sees as its context fills up.
//
// It rides as a user-role message with an internal marker: providers only
// accept user and assistant roles mid-conversation, and the marker is what
// lets the UI and the transcript tell it apart from something the user typed.
//
// The epoch it was emitted in is stamped on it because the notice has to be
// answered once per context edit, and a trim is an edit: after one, the old
// notice is still in history, and matching on its mere presence would let the
// eventual compaction arrive with no warning at all.
//
// The wording names both outcomes on purpose. Crossing the threshold now ends
// in a trim or a summary, and the message is asking the agent to spend a turn
// persisting work — a promise of a summary that does not come would be paying
// for that turn under a false premise.
//
// A subagent has neither memory nor a task list, and files written only to
// survive a summary would be stray output in the workspace. It is asked instead
// to restate its progress in the conversation, which is what the summary is
// made from: that is what keeps a long child from redoing work it already did.
func compactionNotice(remaining, epoch int, subagent bool) core.AgentMessage {
	action := "If you are holding findings, decisions or partial results that only exist in this conversation, persist them now — a file, memory, or the task list — before continuing. If there is nothing worth keeping, carry on without comment."
	if subagent {
		action = "Before continuing, state briefly what you have done, what is verified and what remains, so the summary keeps it and you do not repeat work. Do not write files just for this."
	}
	text := fmt.Sprintf(
		"<system-reminder>\nContext is close to the compaction threshold: about %s tokens remain before this conversation is automatically trimmed or summarized. Older tool output may be elided, and anything not written down can be replaced by a summary.\n\n%s\n</system-reminder>",
		humanizeTokens(remaining), action,
	)
	msg := core.WrapMessage(core.NewUserMessage(text))
	msg.Custom = map[string]any{"source": "compaction_notice", "internal": true, "epoch": epoch}
	return msg
}

// humanizeTokens renders a token count the way a person would say it, so the
// model reads a magnitude rather than parsing digits.
func humanizeTokens(n int) string {
	if n >= 1000 {
		return fmt.Sprintf("%dk", n/1000)
	}
	return fmt.Sprintf("%d", n)
}

// overBudget charges the run's new spend to its budget pool and reports
// whether the pool, which includes what the run's children spent, exceeds the
// limit. Charging here, at every checkpoint, keeps the pool current without
// touching each place that adds to runCost.
func (cfg *loopConfig) overBudget() (spent, limit float64, over bool) {
	if cfg.budget == nil {
		return cfg.runCost, 0, false
	}
	return cfg.budget.charge(cfg.chargeBudget())
}

// chargeBudget returns the spend not yet charged to the pool and marks it
// charged.
func (cfg *loopConfig) chargeBudget() float64 {
	delta := cfg.runCost - cfg.budgetCharged
	if delta <= 0 {
		return 0
	}
	cfg.budgetCharged = cfg.runCost
	return delta
}
