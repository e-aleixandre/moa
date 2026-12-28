package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/e-aleixandre/moa/pkg/attachment"
	"github.com/e-aleixandre/moa/pkg/compaction"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/extension"
	"github.com/e-aleixandre/moa/pkg/prune"
	"github.com/e-aleixandre/moa/pkg/sessioncheckpoint"
	"github.com/e-aleixandre/moa/pkg/tool"
	"slices"
)

// BudgetExceededError is returned when a run's accumulated cost exceeds MaxBudget.
type BudgetExceededError struct {
	Spent float64
	Limit float64
}

func (e *BudgetExceededError) Error() string {
	return fmt.Sprintf("budget exceeded: $%.4f spent, limit $%.4f", e.Spent, e.Limit)
}

// Is reports whether target is a *BudgetExceededError, enabling errors.Is checks
// against the ErrBudgetExceeded sentinel.
func (e *BudgetExceededError) Is(target error) bool {
	_, ok := target.(*BudgetExceededError)
	return ok
}

// ErrBudgetExceeded is a sentinel for errors.Is checks.
var ErrBudgetExceeded = &BudgetExceededError{}

// ErrMaxTurnsExceeded is a sentinel for a run that hit its MaxTurns cap.
// The concrete error wraps it (with the turn count) via fmt.Errorf("%w").
var ErrMaxTurnsExceeded = errors.New("max turns exceeded")

// ErrDoomLoop is a sentinel for a run stopped because it repeated identical
// tool calls (a doom loop). The concrete error wraps it via fmt.Errorf("%w").
var ErrDoomLoop = errors.New("doom loop detected")

// ErrSteerAdmissionClosed means the current run has stopped accepting queued
// messages. Callers may retry the message as a new run once the run settles.
var ErrSteerAdmissionClosed = errors.New("steer admission closed")

// ErrSteerQueueFull means the steer queue has reached its bounded capacity.
var ErrSteerQueueFull = errors.New("steer queue full")

const steerBufferSize = 32 // capacity of the steer queue

// steerQueue is an inspectable, order-preserving queue of steer items.
// Safe for concurrent use.
type steerQueue struct {
	mu    sync.Mutex
	items []core.SteerItem
	// inflightNativeDocBytes tracks native document/image bytes that have been
	// DRAINED from items (so they no longer appear in a queue snapshot) but are
	// not yet visible in the conversation history — the async delivery window
	// between drainUntilBarrier and the run goroutine's append. It is a transit
	// ledger, not a monotonic counter: every drained batch is settled (−) once
	// its destination materializes (appended to history, or re-queued via
	// pushFront), so it returns to 0 when nothing is in flight. This is what
	// lets the serve quota check see drained-but-uncommitted native content and
	// not underestimate the per-session budget under concurrency. Guarded by mu.
	inflightNativeDocBytes int64
	// inflightMsgIDs are the message IDs of those same drained items, so
	// "is this message on its way to history?" has one answer. Guarded by mu.
	inflightMsgIDs map[string]struct{}
}

// steerWaitInterrupts holds the cancellers for the wait tools currently
// observing background work. A user steer wakes those tools without cancelling
// their bash/subagent jobs or the parent run itself.
type steerWaitInterrupts struct {
	mu      sync.Mutex
	nextID  uint64
	cancels map[uint64]steerWaitCancel
}

type steerWaitCancel struct {
	cancel         context.CancelCauseFunc
	reportEligible bool
}

func (w *steerWaitInterrupts) register(cancel context.CancelCauseFunc, reportEligible bool) func() {
	w.mu.Lock()
	if w.cancels == nil {
		w.cancels = make(map[uint64]steerWaitCancel)
	}
	w.nextID++
	id := w.nextID
	w.cancels[id] = steerWaitCancel{cancel: cancel, reportEligible: reportEligible}
	w.mu.Unlock()

	return func() {
		w.mu.Lock()
		delete(w.cancels, id)
		w.mu.Unlock()
	}
}

func (w *steerWaitInterrupts) interrupt() {
	w.mu.Lock()
	cancels := make([]context.CancelCauseFunc, 0, len(w.cancels))
	for _, entry := range w.cancels {
		cancels = append(cancels, entry.cancel)
	}
	w.mu.Unlock()
	for _, cancel := range cancels {
		cancel(core.ErrWaitInterruptedBySteer)
	}
}

// push appends an item, returning false (dropping it) if the queue is already
// at steerBufferSize. The bool lets
// callers surface a "queue full" rejection instead of silently confirming.
func (q *steerQueue) push(it core.SteerItem) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) >= steerBufferSize {
		return false
	}
	q.items = append(q.items, it)
	return true
}

// pushAfterNotifications preserves FIFO when a report wakes an owner waiting
// behind completion notifications. A user steer, barrier, or other internal
// work must still run before any new report can join the current turn.
func (q *steerQueue) pushAfterNotifications(it core.SteerItem) (bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, queued := range q.items {
		if !queued.Internal || queued.IsBarrier() {
			return false, nil
		}
		source, _ := queued.Custom["source"].(string)
		if source != "subagent" && source != "bash_job" {
			return false, nil
		}
	}
	if len(q.items) >= steerBufferSize {
		return false, ErrSteerQueueFull
	}
	q.items = append(q.items, it)
	return true, nil
}

// pushFront re-inserts items at the head of the queue, preserving their order.
// Used to hand back items that were drained but then lost the race to start a
// run (the pump's reserve-then-drain): the concurrent run that won the slot drains them on
// its next step, so this is a transient, self-healing state. It does NOT drop to
// steerBufferSize: these items were already accepted (a caller was told the
// steer is queued), so truncating would silently lose an accepted user message.
// The overflow is bounded — at most the drained batch plus what one concurrent
// run accepted (<=steerBufferSize) — and clears on the next drain. push() still
// enforces the hard bound for fresh steers, which is where flooding is possible.
func (q *steerQueue) pushFront(items []core.SteerItem) {
	if len(items) == 0 {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	// These items were drained (counted as inflight); they are back in the queue
	// now, so settle their transit bytes here — atomically with the reinsertion,
	// or a reader could see them in neither the queue nor the ledger.
	q.arriveLocked(items)
	q.items = append(append([]core.SteerItem{}, items...), q.items...)
}

// drain removes and returns all queued items, in order.
func (q *steerQueue) drain() []core.SteerItem {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return nil
	}
	items := q.items
	q.items = nil
	// Items left the queue but their delivery to history is async; account for
	// their native bytes as inflight until the caller settles the batch.
	q.departLocked(items)
	return items
}

// drainUntilBarrier removes and returns the queued items up to (but NOT
// including) the first barrier (a queued command). If the head is a barrier it
// returns nil and leaves the queue untouched, so the run ends naturally and the
// bus can execute the command at the idle point. This is what preserves strict
// send order: steers queued before a command are injected into the current run;
// the command and anything after it wait for the run to finish.
func (q *steerQueue) drainUntilBarrier() []core.SteerItem {
	q.mu.Lock()
	defer q.mu.Unlock()
	cut := 0
	for cut < len(q.items) && !q.items[cut].IsBarrier() {
		cut++
	}
	if cut == 0 {
		return nil
	}
	items := q.items[:cut]
	q.items = append([]core.SteerItem{}, q.items[cut:]...)
	// Drained items are en route to history asynchronously; count their native
	// bytes as inflight until the caller settles the batch (see settle).
	q.departLocked(items)
	return items
}

// peekHead returns a copy of the item at the head of the queue without removing
// it. The bool is false when the queue is empty.
func (q *steerQueue) peekHead() (core.SteerItem, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return core.SteerItem{}, false
	}
	return q.items[0], true
}

// popBarrier removes the head item only if it is still the barrier with the
// given ID. It returns false when the head changed (a race with a concurrent
// drain or a fresh enqueue), so the caller re-checks instead of executing a
// command that is no longer at the front.
func (q *steerQueue) popBarrier(id string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 || !q.items[0].IsBarrier() || q.items[0].ID != id {
		return false
	}
	q.items = append([]core.SteerItem{}, q.items[1:]...)
	return true
}

// snapshot returns a copy of the queued items without removing them.
func (q *steerQueue) snapshot() []core.SteerItem {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return nil
	}
	items := make([]core.SteerItem, len(q.items))
	copy(items, q.items)
	return items
}

// clear drops and returns all queued items.
func (q *steerQueue) clear() []core.SteerItem {
	q.mu.Lock()
	defer q.mu.Unlock()
	items := q.items
	q.items = nil
	return items
}

// clearAuthored removes and returns every item except incoming ones (see
// core.SteerItem.IsIncoming), which keep their place and order.
func (q *steerQueue) clearAuthored() []core.SteerItem {
	q.mu.Lock()
	defer q.mu.Unlock()
	var removed, kept []core.SteerItem
	for _, it := range q.items {
		if it.IsIncoming() {
			kept = append(kept, it)
		} else {
			removed = append(removed, it)
		}
	}
	q.items = kept
	return removed
}

// remove drops the item with this ID and reports whether it was there.
func (q *steerQueue) remove(id string) (core.SteerItem, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i, it := range q.items {
		if it.ID == id {
			q.items = append(q.items[:i:i], q.items[i+1:]...)
			return it, true
		}
	}
	return core.SteerItem{}, false
}

// len returns the number of queued items (steers and barriers).
func (q *steerQueue) len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items)
}

// withdrawsPendingTools reports whether a queued item is an instruction that
// withdraws tool calls not yet started: a message marked Redirect from the
// user, or from a parent or owner to this agent. Unmarked messages wait for the
// batch. The source is an allowlist (absent, empty or "owner"); automatic items
// (events, schedules, reports, unknown or malformed sources) never withdraw and
// are delivered after the batch, even when marked.
func withdrawsPendingTools(it core.SteerItem) bool {
	return it.Redirect && IsInstruction(it)
}

// IsInstruction reports whether a queued item comes from someone who may
// redirect the run: the user, or a parent or owner of this agent.
func IsInstruction(it core.SteerItem) bool {
	if it.Internal || it.IsBarrier() {
		return false
	}
	value, present := it.Custom["source"]
	if !present {
		return true
	}
	source, ok := value.(string)
	return ok && (source == "" || source == "owner" || source == core.SourceRemoteMCP)
}

// markRedirect sets Redirect on every queued instruction (see IsInstruction)
// and returns their IDs, in queue order. Items already marked are reported too:
// the caller asked for the whole queue to redirect and that is now its state.
// Automatic items and barriers are left as they are. Marking in place is safe:
// every function that hands out queue items detaches or copies them first.
func (q *steerQueue) markRedirect() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	var ids []string
	for i := range q.items {
		if !IsInstruction(q.items[i]) {
			continue
		}
		q.items[i].Redirect = true
		ids = append(ids, q.items[i].ID)
	}
	return ids
}

// claimWithdrawingPrefix takes, atomically, the whole FIFO prefix before the
// first barrier when it holds an item that withdraws tools, and returns nil
// otherwise. The claimed items leave the live queue (so they can no longer be
// recalled) and count as in-flight bytes until the caller settles them once
// they are in history.
func (q *steerQueue) claimWithdrawingPrefix() []core.SteerItem {
	q.mu.Lock()
	defer q.mu.Unlock()
	cut, withdraws := 0, false
	for cut < len(q.items) && !q.items[cut].IsBarrier() {
		withdraws = withdraws || withdrawsPendingTools(q.items[cut])
		cut++
	}
	if !withdraws {
		return nil
	}
	items := q.items[:cut]
	q.items = append([]core.SteerItem{}, q.items[cut:]...)
	q.departLocked(items)
	return items
}

func (q *steerQueue) hasWaitInterruptingSteer() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, item := range q.items {
		if !item.IsBarrier() && (!item.Internal || item.Custom["source"] == "report") {
			return true
		}
	}
	return false
}

// addInflight / subInflight adjust the inflight native-byte ledger under q.mu.
// subInflight floors at 0 so a benign over-settle can't drive the ledger
// negative and corrupt a concurrent reservation.
func (q *steerQueue) addInflight(n int64) {
	if n == 0 {
		return
	}
	q.mu.Lock()
	q.inflightNativeDocBytes += n
	q.mu.Unlock()
}

func (q *steerQueue) subInflight(n int64) {
	if n == 0 {
		return
	}
	q.mu.Lock()
	q.inflightNativeDocBytes -= n
	if q.inflightNativeDocBytes < 0 {
		q.inflightNativeDocBytes = 0
	}
	q.mu.Unlock()
}

// settle removes a drained batch's native bytes from the inflight ledger, once
// the batch's destination has materialized (its messages appended to history).
// Called exactly once per drained batch by each delivery site. Recounting the
// batch is safe: item Content is cloned on entry (ownItem) and never mutated.
func (q *steerQueue) settle(items []core.SteerItem) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.arriveLocked(items)
}

// departLocked and arriveLocked open and close a drained batch in the ledger.
func (q *steerQueue) departLocked(items []core.SteerItem) {
	q.inflightNativeDocBytes += batchNativeDocBytes(items)
	for _, it := range items {
		if it.MsgID == "" {
			continue
		}
		if q.inflightMsgIDs == nil {
			q.inflightMsgIDs = make(map[string]struct{})
		}
		q.inflightMsgIDs[it.MsgID] = struct{}{}
	}
}

func (q *steerQueue) arriveLocked(items []core.SteerItem) {
	q.inflightNativeDocBytes = max(0, q.inflightNativeDocBytes-batchNativeDocBytes(items))
	for _, it := range items {
		delete(q.inflightMsgIDs, it.MsgID)
	}
}

// holds reports whether a message with this ID is queued or on its way from
// the queue to history.
func (q *steerQueue) holds(msgID string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, ok := q.inflightMsgIDs[msgID]; ok {
		return true
	}
	return slices.ContainsFunc(q.items, func(it core.SteerItem) bool { return it.MsgID == msgID })
}

// undeliveredNativeDocBytes returns the native document/image bytes that are
// accepted into the session but not yet visible in history: the still-queued
// items plus the inflight (drained-but-not-committed) ledger. The serve quota
// check adds this to the history total so concurrent sends can't collectively
// exceed the per-session native-content budget through the delivery window.
func (q *steerQueue) undeliveredNativeDocBytes() int64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	total := q.inflightNativeDocBytes
	for _, it := range q.items {
		total += core.NativeDocBytes(it.Content)
	}
	return total
}

// batchNativeDocBytes sums the native document/image bytes of a batch of items.
func batchNativeDocBytes(items []core.SteerItem) int64 {
	var total int64
	for _, it := range items {
		total += core.NativeDocBytes(it.Content)
	}
	return total
}

// steerMessage builds the conversation message for a queued steer, using its
// full content blocks (text + images) when present and falling back to plain
// text otherwise. Callers wrap and assign a MsgID. The item's Content is
// expected to already be owned by the agent (copied at the enqueue/Send
// boundary), so this does not copy again.
func steerMessage(item core.SteerItem) core.Message {
	if len(item.Content) > 0 {
		return core.NewUserMessageWithContent(item.Content)
	}
	return core.NewUserMessage(item.Text)
}

// ownItem returns a copy of the item that shares no mutable backing state with
// the caller: its Content slice is deep-cloned (see core.CloneContent, which
// also clones each block's mutable Arguments map). Used at every boundary where
// an item enters the agent (Steer/SendItems), so a caller mutating its content
// after handing it over can't race the provider reading a.state.Messages.
func ownItem(it core.SteerItem) core.SteerItem {
	if len(it.Content) > 0 {
		it.Content = core.CloneContent(it.Content)
	}
	if it.Custom != nil {
		it.Custom = core.CloneArgs(it.Custom)
	}
	return it
}

// Agent runs the core loop: prompt → LLM → tool calls → execute → repeat.
// It's a library — no I/O, no UI, no filesystem opinions.
type Agent struct {
	// shape is the request-shape link between runs (guarded by mu); only
	// maintained while core.CacheDebug is on.
	shape                   requestShape
	config                  AgentConfig
	state                   AgentState
	tools                   *core.Registry
	hooks                   Hooks
	emitter                 *Emitter
	cancel                  context.CancelFunc
	mu                      sync.Mutex
	configRevision          uint64
	providerWake            chan struct{}
	providerExecution       core.ProviderExecution
	providerWaitSave        func(context.Context) error
	beforeProviderAdmission func() // deterministic wake/admission barrier; nil in production

	// durablePrompts makes every message the user side admits (a prompt, a
	// steer, a report) a durable admission: saveAdmissions puts it on disk
	// before the request that carries it (SetDurablePrompts).
	durablePrompts bool

	steers     steerQueue          // inspectable queue, drained by agentLoop between steps
	waitSteers steerWaitInterrupts // wakes an active wait when a user steer arrives
	// Nested locking always starts with steerMu, then takes mu or the queue
	// mutex. No path takes one of those locks and then steerMu.
	steerMu     sync.Mutex // serializes stop, queued-message admission, and delivery
	aborting    bool       // rejects queued messages until a newly-started run owns them
	runTerminal bool       // rejects queued messages after the final drain, before run cleanup

	lastRunCost float64 // USD cost of the most recent execute(), guarded by mu
	// nativeCompactHold is the context usage an automatic native compaction
	// left behind when it did not bring the backend under the threshold (or
	// failed): no new attempt until usage grows well past it. 0 = no hold.
	// Guarded by mu; see autoCompactNative.
	nativeCompactHold int
	// lastRunTimedOut records whether the most recent execute() ended because
	// this run's own MaxRunDuration deadline tripped (ctx.Err() ==
	// context.DeadlineExceeded), as opposed to a user abort or a provider error
	// that merely wrapped a context error. Derived from the run context — the
	// authoritative intent signal, same as interruptedMarkerText — so callers
	// need not (unreliably) inspect the returned error's chain. Guarded by mu.
	lastRunTimedOut bool

	// commitCompaction makes a compaction durable before it is adopted (see
	// SetCompactionCommit). Guarded by mu; nil = adopt without a commit.
	commitCompaction func(context.Context, core.CompactionCommit) error
	// trimsEmitted counts the context trims this agent has emitted, for the
	// commit's ordering (core.CompactionCommit.Trims).
	trimsEmitted atomic.Uint64

	// compactionCutMu is the cut gate: an accepted background compaction
	// holds it from acceptance until its save settled, and every conversation
	// mutator takes it (before mu) for its short mutation. Never held across
	// a summary call, and getters never take it.
	compactionCutMu sync.Mutex
	// Background compaction (see background_compaction.go), guarded by mu.
	bgJob      *backgroundCompactionJob
	bgNextID   uint64
	bgRev      uint64
	bgLifetime context.Context
	bgRootIdle func() bool
	bgDebits   []backgroundDebit
	// bgOwner is the invocation now executing, the only one a summary's cost
	// can still be debited to. Cleared, with its debits, when it finishes.
	bgOwner *loopConfig
	bgWG    sync.WaitGroup
	// pruneFailed is the prune that could not be applied in the current
	// context epoch (prune.go), guarded by mu.
	pruneFailed *pruneFailure

	// keepAlive keeps the prompt cache warm between requests (keepalive.go);
	// nil = off.
	keepAlive atomic.Pointer[keepAlive]
}

// AgentConfig configures an Agent.
type AgentConfig struct {
	Provider      core.Provider
	Model         core.Model
	SystemPrompt  string
	ThinkingLevel string
	CacheTTL      string // Prompt-cache TTL: "" (5m default) or "1h". Interactive agent only.
	// Fast serves this session's requests at a premium speed and price, when
	// the model supports it. Per session, not global: it is worth paying for
	// on the conversation you are waiting on, not on every one at once.
	Fast bool
	// Daybreak asks for the Daybreak access program on this session's
	// OpenAI requests. Read per request, like Fast.
	Daybreak bool
	// PromptCacheKey identifies this agent's conversation for cache routing on
	// the Responses providers (OpenAI, xAI). Empty omits the field entirely.
	PromptCacheKey string
	// OnRequestFingerprint receives a lazy fingerprint thunk for every final
	// provider request the agent's own turns send (never its compaction
	// summarizer calls). nil = no fingerprinting.
	OnRequestFingerprint func(core.RequestFingerprintFunc) `json:"-"`
	MaxTokens            int                               // Max output tokens per LLM call. 0 = shared model-aware default.
	Tools                *core.Registry
	// CompactStrategy is what the agent gets before an automatic compaction:
	// core.CompactPlain, CompactNotify or CompactPrepare. Empty behaves as
	// plain, so an embedder that never sets it keeps today's behaviour.
	CompactStrategy string
	Extensions      []extension.Extension
	WorkspaceRoot   string

	// SessionRole (core.SessionRole*) and HasProjectOwner describe the
	// session to Stop hooks, so one shared hooks.json can tell a principal
	// session from an owner or a subagent.
	SessionRole     string
	HasProjectOwner bool

	// Guardrails
	MaxTurns            int           // Default: 50. 0 = unlimited.
	MaxToolCallsPerTurn int           // Default: 20. 0 = unlimited.
	MaxRunDuration      time.Duration // Default: 30m. 0 = unlimited.
	PauseQuotaBudget    bool          // child-only: preserve remaining active time during confirmed quota
	MaxBudget           float64       // Max USD per run. 0 = unlimited. Requires Model.Pricing when > 0.
	// ParentBudget is the budget of the run that launched this agent (see
	// RunBudgetFrom). Its runs charge their spend to it and stop when it is
	// exhausted, instead of keeping a budget of their own. nil = none.
	ParentBudget *RunBudget

	// Permission check called before each tool execution. May block waiting
	// for user approval. Return nil to approve, blocking decision to reject.
	// nil = no permission checks (all tools auto-approved).
	PermissionCheck func(ctx context.Context, name string, args map[string]any) *core.ToolCallDecision

	// Custom message conversion (nil = default: filter non-LLM messages)
	ConvertToLLM func([]core.AgentMessage) []core.Message

	// MaterializeContent, if set, is called with the LLM-ready messages just before
	// the provider request is built, to expand attachment descriptors into
	// provider-ready inline bytes on a COPY. It must not mutate its input. A
	// non-nil error aborts the turn (the referenced attachment could not be
	// resolved). pkg/agent stays decoupled from the blob store: the closure is
	// injected by the caller via the store's MaterializerFor.
	MaterializeContent func(context.Context, []core.Message) ([]core.Message, error)

	// AttachmentScope is the agent's attachment capability: the store plus the
	// session that OWNS anything it externalizes. It is a single indivisible
	// value on purpose — the agent derives BOTH halves from it (it publishes it
	// on the run context so tools can produce references, and it takes the
	// materializer from the same value so those references can be resolved), so
	// no constructor can wire one half and forget the other.
	//
	// nil = this agent works inline: it produces no references, and it hides any
	// capability inherited from a caller's context (see executeWithOptions).
	// Agents whose conversation is discarded (plan/code reviewers, goal
	// verifier) must stay nil: externalizing there would only leave orphan
	// references in the parent's index.
	AttachmentScope *attachment.Scope

	// Compaction settings. nil = use DefaultCompactionSettings.
	// Set Enabled:false to disable.
	Compaction *core.CompactionSettings

	// CompactSummarizer optionally supplies a different model — and its
	// provider — to write compaction summaries, instead of the session's own.
	// Summarizing is extraction over a flattened transcript under its own
	// system prompt: it shares no cached prefix with the conversation either
	// way, so the session's (often pricier) model is rarely the right tool.
	//
	// nil, or a nil model, means "summarize with the session's model", which is
	// how compaction behaved before this existed. It never fails the
	// compaction: a summarizer that cannot be reached falls back to the
	// session's model and reports why, because a session that stops compacting
	// grows until it hits the window, which is worse than a costlier summary.
	CompactSummarizer func(sessionModel core.Model) (core.Provider, core.Model, string)

	// PromptAfterCompaction, when set, is asked for a fresh system prompt each
	// time an automatic compaction lands, and its answer replaces the prompt for
	// the requests that follow. A compaction already loses the cached prefix,
	// so re-reading the prompt's sources there costs nothing. ok=false keeps the
	// current prompt. Not called for subagents or the prepare-compact turn.
	PromptAfterCompaction func() (prompt string, ok bool)

	// SessionCheckpoint is the ephemeral handoff slot. When set, automatic
	// compaction appends its contents to the summary and clears it, matching
	// the manual CompactWithCheckpoint path.
	SessionCheckpoint *sessioncheckpoint.Slot

	// ForYouSnapshot renders the session's For you state (its open questions
	// and recent News) as the text of a snapshot; empty reports that there is
	// nothing in it. At each ordinary request boundary the loop appends it to
	// the conversation, durably, when it is not what the context already
	// carries (see appendForYouSnapshot). Nil for none; subagents and
	// preparation runs never get one.
	ForYouSnapshot func() (text string, empty bool)

	// OnWork, when set, is told under the input lock as input is accepted or
	// work proceeds (see WorkEntry). An error refuses the input, or ends the
	// run before that work proceeds. Nil for subagents.
	OnWork func(WorkEntry) error

	// DrainTimeout is the maximum time Send/Run will wait for subscribers to
	// finish processing events before returning. Default: 2s.
	// Set to 0 to disable auto-drain.
	DrainTimeout time.Duration

	// StreamRepairBackoff optionally overrides the waits before stream repair
	// attempts. Nil uses the production defaults.
	StreamRepairBackoff []time.Duration

	Logger *slog.Logger
}

// New creates an Agent from config. Returns error if configuration is invalid.
// Call Run() to execute a prompt.
func New(cfg AgentConfig) (*Agent, error) {
	if cfg.Provider == nil {
		return nil, fmt.Errorf("agent: Provider is required")
	}
	if cfg.MaxBudget < 0 || math.IsNaN(cfg.MaxBudget) || math.IsInf(cfg.MaxBudget, 0) {
		return nil, fmt.Errorf("agent: MaxBudget must be >= 0 and finite, got %f", cfg.MaxBudget)
	}
	if cfg.MaxBudget > 0 && cfg.Model.Pricing == nil {
		return nil, fmt.Errorf("agent: MaxBudget requires Model.Pricing to be set")
	}

	// Apply defaults. MaxTurns, MaxToolCallsPerTurn, MaxRunDuration default
	// to 0 (unlimited), like MaxBudget. Set explicit values via config.json
	// or CLI flags if you want guardrails.
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Tools == nil {
		cfg.Tools = core.NewRegistry()
	}
	if cfg.DrainTimeout == 0 {
		cfg.DrainTimeout = 2 * time.Second
	}
	if cfg.Compaction == nil {
		defaults := core.DefaultCompactionSettings
		cfg.Compaction = &defaults
	}
	// In prune mode every request carries the prune tool (see pruneTool).
	if cfg.Compaction.Prune {
		if _, ok := cfg.Tools.Get(prune.ToolName); !ok {
			if err := cfg.Tools.Register(pruneTool()); err != nil {
				return nil, fmt.Errorf("agent: %w", err)
			}
		}
	}
	if cfg.StreamRepairBackoff == nil {
		cfg.StreamRepairBackoff = append([]time.Duration(nil), streamRepairBackoff...)
	} else {
		cfg.StreamRepairBackoff = append([]time.Duration(nil), cfg.StreamRepairBackoff...)
	}

	// Set up extension host
	ext := extension.NewHost(cfg.Tools, cfg.Logger)
	for _, e := range cfg.Extensions {
		if err := ext.Load(e); err != nil {
			cfg.Logger.Error("failed to load extension", "error", err)
		}
	}

	return &Agent{
		config:  cfg,
		tools:   cfg.Tools,
		hooks:   ext,
		emitter: NewEmitter(cfg.Logger),
	}, nil
}

// Run initializes state with a new prompt and runs the agent loop.
// Any previous conversation state is replaced. For multi-turn, use Send.
// Returns all messages produced during the run.
// Before returning, Run waits for all accepted in-flight events to be processed
// by subscribers (up to DrainTimeout). Dropped events are not waited on.
func (a *Agent) Run(ctx context.Context, prompt string) ([]core.AgentMessage, error) {
	return a.execute(ctx, func() {
		a.invalidateBackgroundCompactionLocked()
		a.state = AgentState{
			Messages: []core.AgentMessage{
				core.WrapMessage(core.NewUserMessage(prompt)),
			},
			Model: a.config.Model,
		}
	})
}

// RunWithCustom initializes state with a prompt carrying custom metadata and
// runs the agent loop. The metadata is retained in the transcript but does not
// affect the LLM payload.
func (a *Agent) RunWithCustom(ctx context.Context, prompt string, custom map[string]any) ([]core.AgentMessage, error) {
	return a.execute(ctx, func() {
		msg := core.WrapMessage(core.NewUserMessage(prompt))
		msg.Custom = custom
		a.invalidateBackgroundCompactionLocked()
		a.state = AgentState{
			Messages: []core.AgentMessage{msg},
			Model:    a.config.Model,
		}
	})
}

// IsRunning returns true if the agent is currently executing a Send/Run.
func (a *Agent) IsRunning() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cancel != nil
}

// Send appends a user message and runs the agent loop, continuing the conversation.
// If no previous state exists (e.g., first call without Run), state is auto-initialized.
// State mutation is atomic with the "not running" check — concurrent Send calls
// cannot corrupt state.
// Before returning, Send waits for all accepted in-flight events to be processed
// by subscribers (up to DrainTimeout). Dropped events are not waited on.
func (a *Agent) Send(ctx context.Context, prompt string) ([]core.AgentMessage, error) {
	return a.execute(ctx, func() {
		if a.state.Model.ID == "" {
			a.state.Model = a.config.Model
		}
		a.state.Messages = append(a.state.Messages,
			core.WrapMessage(core.NewUserMessage(prompt)))
	})
}

// SendWithMsgID is Send with a caller-supplied MsgID for the user message,
// letting the caller correlate a later event (e.g. a Steered announcement for a
// batch of queued steers folded into this one prompt) with the message that
// lands in state — so reconnect snapshots dedup it by that shared MsgID.
//
// It also announces the prompt (AgentEventUserMessage) from the append point,
// so subscribers only learn about it once it is genuinely in history — see
// announceUserMessage.
func (a *Agent) SendWithMsgID(ctx context.Context, prompt, msgID string) ([]core.AgentMessage, error) {
	return a.SendWithMsgIDCustom(ctx, prompt, msgID, nil)
}

// SendWithMsgIDCustom is SendWithMsgID for a human message that carries benign
// metadata (the session mentions receipt). Unlike SendWithCustom it keeps the
// message a plain announced prompt: the Custom only rides along to the
// transcript.
func (a *Agent) SendWithMsgIDCustom(ctx context.Context, prompt, msgID string, custom map[string]any) ([]core.AgentMessage, error) {
	var appended *core.AgentMessage
	msgs, err := a.executeAnnounced(ctx, func() {
		if a.state.Model.ID == "" {
			a.state.Model = a.config.Model
		}
		msg := core.WrapMessage(core.NewUserMessage(prompt))
		msg.Custom = core.CloneArgs(custom)
		if msgID != "" {
			msg.MsgID = msgID
		} else {
			msg.EnsureMsgID()
		}
		a.state.Messages = append(a.state.Messages, msg)
		appended = &msg
	}, func() {
		a.announceUserMessage(*appended, prompt)
	})
	return msgs, err
}

// announceUserMessage emits AgentEventUserMessage for a prompt that just landed
// in history. Emitted from the announce hook of executeWithOptions, i.e. after
// prepare appended the message but before the run's own events, so a client
// never sees run activity ahead of the message that started it, and a reconnect
// snapshot taken after this point already contains the message (the event and
// the snapshot can overlap, never both miss it — clients dedup by MsgID).
// text carries the plain-text prompt for a text-only send; for a structured
// send it stays empty and the blocks travel in Message.
func (a *Agent) announceUserMessage(msg core.AgentMessage, text string) {
	a.emitter.Emit(core.AgentEvent{
		Type:    core.AgentEventUserMessage,
		Message: msg,
		MsgID:   msg.MsgID,
		Text:    text,
	})
}

// SendWithCustom appends a user message with custom metadata and runs the agent loop.
// The custom map is attached to the AgentMessage (persisted in session, available
// to frontends for rendering decisions) but does not affect LLM behavior.
func (a *Agent) SendWithCustom(ctx context.Context, prompt string, custom map[string]any) ([]core.AgentMessage, error) {
	return a.execute(ctx, func() {
		if a.state.Model.ID == "" {
			a.state.Model = a.config.Model
		}
		msg := core.WrapMessage(core.NewUserMessage(prompt))
		msg.Custom = custom
		a.state.Messages = append(a.state.Messages, msg)
	})
}

// SendWithCustomAnnounced appends a custom user message and announces it after
// it reaches history. It is for custom sources with an explicit live UI
// representation; other internal sources remain unannounced.
func (a *Agent) SendWithCustomAnnounced(ctx context.Context, prompt string, custom map[string]any) ([]core.AgentMessage, error) {
	var appended core.AgentMessage
	return a.executeAnnounced(ctx, func() {
		if a.state.Model.ID == "" {
			a.state.Model = a.config.Model
		}
		msg := core.WrapMessage(core.NewUserMessage(prompt))
		msg.Custom = custom
		msg.EnsureMsgID()
		a.state.Messages = append(a.state.Messages, msg)
		appended = msg
	}, func() {
		a.announceUserMessage(appended, prompt)
	})
}

// OwesContinuation reports whether a conversation ends where the loop would
// have gone on: in input for the model (a user message or a tool result), or in
// a reply the provider itself said is not the end of the turn (pause_turn, or
// the Responses end_turn:false "continue"). Any other reply is a real end.
func OwesContinuation(msgs []core.AgentMessage) bool {
	for i := len(msgs) - 1; i >= 0; i-- {
		// A For you snapshot is state moa observed for a request, not input
		// anyone is waiting on: it never owes a run by itself.
		if !msgs[i].IsLLMMessage() || core.IsForYouSnapshot(msgs[i]) {
			continue
		}
		switch msgs[i].Role {
		case "user", "tool_result":
			return true
		}
		return msgs[i].StopReason == "pause_turn" || msgs[i].StopReason == "continue"
	}
	return false
}

// Continue runs the agent over the conversation as it stands, appending
// nothing: the work a message already in history owes the model when the run
// that was to read it never finished (a restart).
func (a *Agent) Continue(ctx context.Context) ([]core.AgentMessage, error) {
	return a.execute(ctx, func() {
		if a.state.Model.ID == "" {
			a.state.Model = a.config.Model
		}
	})
}

// SendPrepareCompact runs the internal pre-compaction turn. It is the only
// entry point that grants the checkpoint permission bypass, and it always
// constructs that tool from slot rather than accepting a caller-provided tool.
func (a *Agent) SendPrepareCompact(ctx context.Context, prompt string, slot *sessioncheckpoint.Slot, extraPrompt string) ([]core.AgentMessage, error) {
	if slot == nil {
		return nil, errors.New("prepare compact requires checkpoint slot")
	}
	overlay, err := a.tools.WithInternalTools(tool.NewSessionCheckpoint(slot))
	if err != nil {
		return nil, err
	}
	return a.executeWithOptions(ctx, func() {
		if a.state.Model.ID == "" {
			a.state.Model = a.config.Model
		}
		msg := core.WrapMessage(core.NewUserMessage(prompt))
		msg.Custom = map[string]any{"source": "prepare_compact", "internal": true}
		a.state.Messages = append(a.state.Messages, msg)
	}, nil, overlay, extraPrompt, true)
}

// SendWithContent appends a user message with mixed content blocks (text + images)
// and runs the agent loop, continuing the conversation.
// The content is deep-cloned (core.CloneContent) to take ownership from the caller,
// so a later mutation of the caller's slice or of a block's Arguments map can't
// change the stored message or race a concurrent reader.
// Before returning, SendWithContent waits for all accepted in-flight events to be
// processed by subscribers (up to DrainTimeout). Dropped events are not waited on.
func (a *Agent) SendWithContent(ctx context.Context, content []core.Content) ([]core.AgentMessage, error) {
	return a.SendWithContentMsgID(ctx, content, "")
}

// SendWithContentMsgID is SendWithContent with a caller-supplied MsgID for the
// user message, letting the caller announce this prompt live under an ID shared
// with the message that lands in state — so clients dedup it against their
// optimistic echo and against reconnect snapshots. Mirrors SendWithMsgID.
func (a *Agent) SendWithContentMsgID(ctx context.Context, content []core.Content, msgID string) ([]core.AgentMessage, error) {
	return a.sendWithContentMsgID(ctx, content, msgID, false, nil)
}

// SendWithContentAnnounced is SendWithContentMsgID that also announces the
// prompt (AgentEventUserMessage) from the append point. Only the user-initiated
// ingress paths announce: internal producers render themselves.
func (a *Agent) SendWithContentAnnounced(ctx context.Context, content []core.Content, msgID string) ([]core.AgentMessage, error) {
	return a.sendWithContentMsgID(ctx, content, msgID, true, nil)
}

// SendWithContentCustomAnnounced is SendWithContentAnnounced for a producer
// whose provenance must stay on the message (custom), as SendWithCustom does
// for text-only prompts.
func (a *Agent) SendWithContentCustomAnnounced(ctx context.Context, content []core.Content, msgID string, custom map[string]any) ([]core.AgentMessage, error) {
	return a.sendWithContentMsgID(ctx, content, msgID, true, custom)
}

func (a *Agent) sendWithContentMsgID(ctx context.Context, content []core.Content, msgID string, announce bool, custom map[string]any) ([]core.AgentMessage, error) {
	cc := core.CloneContent(content)
	// The SendPromptWithContent handler reserved these native bytes in the
	// inflight ledger before this run's goroutine started (see
	// ReserveNativeDocBytes). Resolve that reservation exactly once: settle it
	// the instant the message is appended to history (freeing the quota while
	// the run proceeds), or release it if the send never happened.
	n := core.NativeDocBytes(cc)
	appended := false
	var appendedMsg core.AgentMessage
	msgs, err := a.executeAnnounced(ctx, func() {
		if a.state.Model.ID == "" {
			a.state.Model = a.config.Model
		}
		msg := core.WrapMessage(core.NewUserMessageWithContent(cc))
		msg.Custom = core.CloneArgs(custom)
		if msgID != "" {
			msg.MsgID = msgID
		} else {
			msg.EnsureMsgID()
		}
		a.state.Messages = append(a.state.Messages, msg)
		a.steers.subInflight(n) // under a.mu, atomic with the append
		appended = true
		appendedMsg = msg
	}, func() {
		if announce {
			a.announceUserMessage(appendedMsg, "")
		}
	})
	if !appended {
		a.steers.subInflight(n) // send never started; release the reservation
	}
	return msgs, err
}

// SendItems appends one user message per queued item (each with its own MsgID,
// carrying image/content blocks when present) and runs the agent loop. It is
// used to start a fresh run for the steers that were queued after a barrier
// command, preserving per-item granularity (no folding into one message).
//
// msgIDs, when non-empty, supplies the stable MsgID for each item in order
// (len(msgIDs) must equal len(items)); an empty entry (or a nil/short slice) is
// auto-minted. Callers pre-mint so they can announce each delivered chip with a
// known MsgID without waiting for the run — clients dedup by MsgID on reconnect.
// The returned MsgIDs are the effective ones in item order. Barrier items are
// commands, never messages, and are skipped defensively.
//
// announce, when non-nil, receives the messages just appended and is invoked
// once they are genuinely in history and before the run's own events — the same
// guarantee SendWithMsgID gives a direct prompt, so an announcement can never
// race a concurrent history snapshot (a reconnect between the two would lose
// the steer until a reload). The appended messages let transports reuse the
// durable server timestamps rather than minting another clock value.
func (a *Agent) SendItems(ctx context.Context, items []core.SteerItem, msgIDs []string, announce func([]core.AgentMessage)) ([]core.AgentMessage, []string, error) {
	// Take ownership of each item's Content so a caller mutating its slices
	// after the call can't race the provider reading a.state.Messages.
	type owned struct {
		item  core.SteerItem
		msgID string
	}
	list := make([]owned, 0, len(items))
	for i, it := range items {
		if it.IsBarrier() {
			continue
		}
		mid := ""
		if i < len(msgIDs) {
			mid = msgIDs[i]
		}
		list = append(list, owned{item: ownItem(it), msgID: mid})
	}
	outIDs := make([]string, len(list))
	appendedMessages := make([]core.AgentMessage, 0, len(list))
	appended := false
	msgs, err := a.executeAnnounced(ctx, func() {
		if a.state.Model.ID == "" {
			a.state.Model = a.config.Model
		}
		for i, o := range list {
			um := core.WrapMessage(steerMessage(o.item))
			um.Custom = o.item.Custom
			if o.msgID != "" {
				um.MsgID = o.msgID
			} else {
				um.EnsureMsgID()
			}
			outIDs[i] = um.MsgID
			a.state.Messages = append(a.state.Messages, um)
			appendedMessages = append(appendedMessages, um)
		}
		// Settle the inflight ledger AFTER the append (never before: the bytes
		// must stay counted until they are visible in history). Under a.mu here,
		// atomic with the appends that made them visible.
		a.steers.settle(items)
		appended = true
	}, func() {
		if announce != nil {
			announce(appendedMessages)
		}
	})
	// If execute() bailed before prepare ran (e.g. a run was already in flight),
	// the items were drained (inflight-counted) but never appended; settle them
	// so the ledger doesn't leak the batch forever.
	if !appended {
		a.steers.settle(items)
	}
	return msgs, outIDs, err
}

// PeekQueueHead returns a copy of the item at the head of the unified queue
// without removing it, and false when the queue is empty. Used by the bus queue
// pump to decide whether the next item is a barrier command or a steer.
func (a *Agent) PeekQueueHead() (core.SteerItem, bool) {
	return a.steers.peekHead()
}

// PopQueueBarrier removes the head item only if it is still the barrier command
// with the given ID, returning false when the head changed. Lets the pump
// execute a queued command exactly once, safely against concurrent enqueues.
func (a *Agent) PopQueueBarrier(id string) bool {
	return a.steers.popBarrier(id)
}

// DrainUntilBarrier removes and returns the queued steers up to (but not
// including) the first barrier command. Used by the pump to start a new run
// with the steers that follow an executed command.
func (a *Agent) DrainUntilBarrier() []core.SteerItem {
	return a.steers.drainUntilBarrier()
}

// Reset clears conversation state. Returns error if the agent is currently running.
//
// Reset deliberately does NOT drop the queued steers/barriers: when a queued
// /clear barrier is executed at idle, everything still in the queue is, by FIFO,
// behind the /clear and therefore belongs to the fresh conversation (reset
// in-place). Callers that want to discard the queue call CancelSteer explicitly.
func (a *Agent) Reset() error {
	var evt core.AgentEvent
	var changed bool
	defer func() { a.emitBG(evt, changed) }()
	a.lockCut()
	defer a.unlockCut()
	if a.cancel != nil {
		return fmt.Errorf("cannot reset while agent is running")
	}
	evt, changed = a.invalidateBackgroundCompactionLocked()
	a.state = AgentState{}
	return nil
}

// QueueLen returns the number of items currently in the unified queue rail
// (steers and barriers, including internal steers). Used by the producer-side
// strict-order gate: a user run must not start while the queue is non-empty.
func (a *Agent) QueueLen() int {
	return a.steers.len()
}

// HoldsMsgID reports whether the message with this ID is queued or on its way
// from the queue to history. Read it before the history: a message leaves here
// only once it is there.
func (a *Agent) HoldsMsgID(msgID string) bool {
	return a.steers.holds(msgID)
}

// NativeDocBytesUndelivered returns the decoded native document/image bytes that
// have been accepted into the session (queued steers, plus any drained batch
// still in flight to history) but are not yet visible in the conversation
// history. The serve layer adds this to the history total when enforcing the
// per-session native-content budget, so concurrent sends can't collectively
// exceed it through the async steer-delivery window.
func (a *Agent) NativeDocBytesUndelivered() int64 {
	return a.steers.undeliveredNativeDocBytes()
}

// ReserveNativeDocBytes adds n decoded native-content bytes to the inflight
// ledger BEFORE a direct content send's message reaches history. A direct
// SendWithContent appends to history asynchronously (in the run goroutine), so
// without this reservation a concurrent send could read the quota after the
// caller released its serialization lock but before the message is countable in
// history, and admit content past the per-session cap. The paired settle happens
// inside SendWithContent right after the append; if the send is never started
// (e.g. the run slot was lost), the caller must release the reservation with
// ReleaseNativeDocBytes.
func (a *Agent) ReserveNativeDocBytes(n int64) {
	a.steers.addInflight(n)
}

// ReleaseNativeDocBytes undoes a ReserveNativeDocBytes when the reserved send
// never started (so SendWithContent's settle won't run).
func (a *Agent) ReleaseNativeDocBytes(n int64) {
	a.steers.subInflight(n)
}

// LoadMessages replaces the conversation history with the given messages.
// Used to restore a previous session. Returns error if the agent is running.
func (a *Agent) LoadMessages(msgs []core.AgentMessage) error {
	var evt core.AgentEvent
	var changed bool
	defer func() { a.emitBG(evt, changed) }()
	a.lockCut()
	defer a.unlockCut()
	if a.cancel != nil {
		return fmt.Errorf("cannot load messages while agent is running")
	}
	evt, changed = a.invalidateBackgroundCompactionLocked()
	ensureMsgIDs(msgs)
	a.state = AgentState{
		Messages: msgs,
		Model:    a.config.Model,
	}
	return nil
}

// LoadState replaces the full conversation state including compaction epoch.
// Used to restore a previous session with compaction history.
func (a *Agent) LoadState(msgs []core.AgentMessage, compactionEpoch int) error {
	var evt core.AgentEvent
	var changed bool
	defer func() { a.emitBG(evt, changed) }()
	a.lockCut()
	defer a.unlockCut()
	if a.cancel != nil {
		return fmt.Errorf("cannot load state while agent is running")
	}
	evt, changed = a.invalidateBackgroundCompactionLocked()
	ensureMsgIDs(msgs)
	a.state = AgentState{
		Messages:        msgs,
		Model:           a.config.Model,
		CompactionEpoch: compactionEpoch,
	}
	return nil
}

// SetTrimWatermark restores where context trimming has already reached on this
// branch. Called right after LoadState by whoever owns the session tree, which
// is the only place that knows it. A trim never moves this backwards, so a
// restored session cannot re-elide a region under rules that changed since.
func (a *Agent) SetTrimWatermark(msgID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel != nil {
		return fmt.Errorf("cannot set trim watermark while agent is running")
	}
	a.state.TrimWatermarkMsgID = msgID
	return nil
}

// AppendMessage appends a non-LLM message to the current conversation state.
// Used to persist timeline events before the next user turn.
func (a *Agent) AppendMessage(msg core.AgentMessage) error {
	a.lockCut()
	defer a.unlockCut()
	if a.cancel != nil {
		return fmt.Errorf("cannot append message while agent is running")
	}
	msg.EnsureMsgID()
	a.state.Messages = append(a.state.Messages, msg)
	if a.state.Model.ID == "" {
		a.state.Model = a.config.Model
	}
	return nil
}

// AppendRecord appends a display-only record (role session_event) and
// announces it. Unlike AppendMessage it is allowed while a run is in flight:
// the provider never receives session_event messages, so a record placed
// between a tool call and its result changes nothing the model sees, the
// same way the loop's own provider-wait notes do.
func (a *Agent) AppendRecord(msg core.AgentMessage) error {
	if msg.Role != "session_event" {
		return fmt.Errorf("only session_event records can be appended while running")
	}
	a.lockCut()
	msg.EnsureMsgID()
	a.state.Messages = append(a.state.Messages, msg)
	a.unlockCut()
	a.announceUserMessage(msg, "")
	return nil
}

// CompactionEpoch returns the current compaction epoch.
func (a *Agent) CompactionEpoch() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state.CompactionEpoch
}

// Reconfigure swaps the provider, model, thinking level and the session's own
// compaction threshold together. Allowed while running: the four are written
// under one lock and the loop reads them together at its next request boundary,
// so a request never mixes the new model with the old model's thinking level or
// threshold, and the request already in flight keeps what it was sent with.
// A nil provider keeps the current one. compactAt follows SetCompactAt.
func (a *Agent) Reconfigure(provider core.Provider, model core.Model, thinkingLevel string, compactAt int) error {
	_, err := a.ReconfigureWithApplication(provider, model, thinkingLevel, compactAt)
	return err
}

func (a *Agent) ReconfigureWithApplication(provider core.Provider, model core.Model, thinkingLevel string, compactAt int) (string, error) {
	var evt core.AgentEvent
	var changed bool
	defer func() { a.emitBG(evt, changed) }()
	a.lockCut()
	defer a.unlockCut()
	if compactAt < 0 {
		return "", fmt.Errorf("compaction threshold cannot be negative")
	}
	// Preserve New()'s invariant: a live MaxBudget requires pricing, else the
	// cost guardrail silently stops accumulating and never trips.
	if a.config.MaxBudget > 0 && model.Pricing == nil {
		return "", fmt.Errorf("cannot switch to a model without pricing while MaxBudget is set")
	}
	evt, changed = a.invalidateOnModelChangeLocked(model)
	if provider != nil {
		a.config.Provider = provider
	}
	a.config.Model = model
	a.config.ThinkingLevel = thinkingLevel
	a.wakeProviderLocked()
	current := 0
	if a.config.Compaction != nil {
		current = a.config.Compaction.CompactAt
	}
	if compactAt != current {
		// Copy-on-write, as in SetCompactAt.
		settings := core.DefaultCompactionSettings
		if a.config.Compaction != nil {
			settings = *a.config.Compaction
		}
		settings.CompactAt = compactAt
		a.config.Compaction = &settings
	}
	a.syncStateModelLocked()
	return a.configApplicationLocked(), nil
}

// SetModel changes the model and optionally the provider (nil keeps the
// current one). Allowed while running; see Reconfigure.
func (a *Agent) SetModel(provider core.Provider, model core.Model) error {
	var evt core.AgentEvent
	var changed bool
	defer func() { a.emitBG(evt, changed) }()
	a.lockCut()
	defer a.unlockCut()
	if a.config.MaxBudget > 0 && model.Pricing == nil {
		return fmt.Errorf("cannot switch to a model without pricing while MaxBudget is set")
	}
	evt, changed = a.invalidateOnModelChangeLocked(model)
	if provider != nil {
		a.config.Provider = provider
	}
	a.config.Model = model
	a.syncStateModelLocked()
	a.wakeProviderLocked()
	return nil
}

// syncStateModelLocked brings the conversation in line with the configured
// model when no run owns it: thinking signatures are model-specific, so
// switching models strips them from history. While a run is in flight the loop
// owns the history and does this itself at its next request boundary
// (loopConfig.applySettings); the run-slot release repeats it for a change the
// run ended before using. Caller holds a.mu.
func (a *Agent) syncStateModelLocked() {
	if a.cancel != nil {
		return
	}
	a.state.Messages = syncHistoryModel(&a.state, a.config.Model)
}

// syncHistoryModel returns the history to use with model and records model as
// the one the history now belongs to. Caller holds the state lock.
func syncHistoryModel(state *AgentState, model core.Model) []core.AgentMessage {
	msgs := state.Messages
	if state.Model.ID != "" && !sameModel(state.Model, model) {
		msgs = stripThinkingFromHistory(msgs)
	}
	state.Model = model
	return msgs
}

// SetThinkingLevel changes only the thinking level. Allowed while running: the
// next provider request reads it, the one in flight keeps its own.
func (a *Agent) SetThinkingLevel(level string) error {
	_, err := a.SetThinkingWithApplication(level)
	return err
}

func (a *Agent) SetThinkingWithApplication(level string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	oldLevel := a.config.ThinkingLevel
	a.config.ThinkingLevel = level
	a.wakeProviderChangeLocked(adaptiveEffort(oldLevel) && adaptiveEffort(level))
	return a.configApplicationLocked(), nil
}

// SetDefaultCompactAt updates the GLOBAL fallback threshold, leaving the
// session's own choice untouched. Unlike SetCompactAt it is allowed while the
// agent is running: the setting is meant to reach every conversation the moment
// it changes, and a long run is exactly the case that needs it. The loop reads
// a.config.Compaction through a pointer it captured at run start, so this
// replaces the struct (copy-on-write) rather than mutating the shared value.
func (a *Agent) SetDefaultCompactAt(tokens int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	settings := core.DefaultCompactionSettings
	if a.config.Compaction != nil {
		settings = *a.config.Compaction
	}
	if settings.DefaultCompactAt == tokens {
		return
	}
	settings.DefaultCompactAt = tokens
	a.config.Compaction = &settings
}

// SetCompactAt sets the soft compaction threshold in tokens. When >0, the agent
// compacts once context exceeds this many tokens (clamped to the model window),
// instead of waiting for the full window. 0 restores the default (window-based)
// behavior. Returns error if the agent is currently running.
func (a *Agent) SetCompactAt(tokens int) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel != nil {
		return fmt.Errorf("cannot reconfigure while agent is running")
	}
	// Copy-on-write: the loop shares this pointer, and it may be shared across
	// agents, so replace it rather than mutating in place.
	settings := core.DefaultCompactionSettings
	if a.config.Compaction != nil {
		settings = *a.config.Compaction
	}
	settings.CompactAt = tokens
	a.config.Compaction = &settings
	return nil
}

// CompactAt returns the current soft compaction threshold in tokens (0 = the
// default window-based behavior).
func (a *Agent) CompactAt() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.config.Compaction == nil {
		return 0
	}
	return a.config.Compaction.CompactAt
}

// EffectiveCompactAt returns the threshold actually in force for this agent, in
// tokens: its own CompactAt when set, otherwise the inherited/global default,
// 0 when neither applies (compact at the model window). Distinct from CompactAt,
// which reports only what THIS session chose — a subagent, or a session running
// under a global default, has no choice of its own but still compacts early.
func (a *Agent) EffectiveCompactAt() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.config.Compaction == nil {
		return 0
	}
	return core.ResolveCompactAt(a.config.Compaction.CompactAt, a.config.Compaction.DefaultCompactAt)
}

// CompactAtFloor returns the lowest threshold SetCompactAt will actually honor,
// in tokens. Reads the agent's own compaction settings rather than the package
// defaults, since a session may have been built with different reserve/keep
// values.
func (a *Agent) CompactAtFloor() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	settings := core.DefaultCompactionSettings
	if a.config.Compaction != nil {
		settings = *a.config.Compaction
	}
	return settings.MinCompactAt()
}

// SetPermissionCheck swaps the permission check function at runtime.
// nil disables permission checks. Returns error if the agent is running.
func (a *Agent) SetPermissionCheck(fn func(ctx context.Context, name string, args map[string]any) *core.ToolCallDecision) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel != nil {
		return fmt.Errorf("cannot change permissions while agent is running")
	}
	a.config.PermissionCheck = fn
	return nil
}

// Model returns the current model.
func (a *Agent) Model() core.Model {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.config.Model
}

// MaxBudget returns the current per-run budget ceiling in USD (0 = unlimited).
func (a *Agent) MaxBudget() float64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.config.MaxBudget
}

// SetMaxBudget changes the per-run budget ceiling. Goal mode uses this to cap
// each iteration at the remaining total budget. Validated like New(): a positive
// budget requires model pricing. Returns an error if the agent is running.
func (a *Agent) SetMaxBudget(v float64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel != nil {
		return fmt.Errorf("cannot change budget while agent is running")
	}
	if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return fmt.Errorf("MaxBudget must be >= 0 and finite, got %f", v)
	}
	if v > 0 && a.config.Model.Pricing == nil {
		return fmt.Errorf("MaxBudget requires model pricing")
	}
	a.config.MaxBudget = v
	return nil
}

// ThinkingLevel returns the current thinking level.
func (a *Agent) ThinkingLevel() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.config.ThinkingLevel
}

// Fast reports whether this session buys premium speed.
func (a *Agent) Fast() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.config.Fast
}

// SetFast turns premium speed on or off for this session. Unlike a model or
// thinking change it is allowed while the agent is running: the setting is
// read when the next request is built, and a turn already in flight keeps the
// speed it was sent at. Turning it off mid-run is also how the provider's
// fallback reports that the account cannot pay for it.
func (a *Agent) SetFast(on bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.config.Fast = on
}

// disableFast turns off premium speed and reports whether it changed. The
// provider fallback uses this instead of SetFast so one rejected request emits
// one state-change event, even if callbacks are retried by an implementation.
func (a *Agent) disableFast() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.config.Fast {
		return false
	}
	a.config.Fast = false
	return true
}

// SystemPrompt returns the current system prompt.
func (a *Agent) SystemPrompt() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.config.SystemPrompt
}

// SetSystemPrompt replaces the system prompt. Returns error if the agent is running.
func (a *Agent) SetSystemPrompt(prompt string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel != nil {
		return fmt.Errorf("cannot change system prompt while agent is running")
	}
	a.config.SystemPrompt = prompt
	return nil
}

// SetPromptAfterCompaction installs the hook described on
// AgentConfig.PromptAfterCompaction. It applies from the next run.
func (a *Agent) SetPromptAfterCompaction(fn func() (string, bool)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.config.PromptAfterCompaction = fn
}

// SetCompactionCommit installs the owner's durable commit for compactions. It
// is called with the conversation being replaced and the result, outside the
// agent's lock, before the agent adopts the compacted conversation; an error
// leaves the previous conversation in place and fails the compaction. The
// compactions of a /prepare-compact preparation run are discarded with their
// conversation and are never committed. Applies from the next run.
func (a *Agent) SetCompactionCommit(fn func(context.Context, core.CompactionCommit) error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.commitCompaction = fn
	// The owner counts the trims it records from here on; trims emitted
	// before it was listening are not its to wait for.
	a.trimsEmitted.Store(0)
}

// promptAfterCompactionHook wraps the configured hook so that its answer also
// becomes the agent's stored prompt: the loop only holds a per-run copy, and a
// later run must start from the refreshed one. Nil when there is no hook.
func (a *Agent) promptAfterCompactionHook() func() (string, bool) {
	hook := a.config.PromptAfterCompaction
	if hook == nil {
		return nil
	}
	return func() (string, bool) {
		prompt, ok := hook()
		if !ok {
			return "", false
		}
		a.mu.Lock()
		a.config.SystemPrompt = prompt
		a.mu.Unlock()
		return prompt, true
	}
}

// PermissionCheck returns the current permission callback.
func (a *Agent) PermissionCheck() func(ctx context.Context, name string, args map[string]any) *core.ToolCallDecision {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.config.PermissionCheck
}

// FireToolCall runs registered extension OnToolCall hooks (such as owner
// book/action gates and declarative PreToolUse hooks) for callers invoking
// tools outside the native agent loop.
func (a *Agent) FireToolCall(ctx context.Context, name string, args map[string]any) *core.ToolCallDecision {
	if a == nil || a.hooks == nil {
		return nil
	}
	return a.hooks.FireToolCall(ctx, name, args)
}

// FireToolResult runs registered extension OnToolResult hooks (such as
// declarative PostToolUse hooks) for callers invoking tools outside the native
// agent loop.
func (a *Agent) FireToolResult(ctx context.Context, name string, args map[string]any, result core.Result, isError bool) core.Result {
	if a == nil || a.hooks == nil {
		return result
	}
	return a.hooks.FireToolResult(ctx, name, args, result, isError)
}

// stripThinkingFromHistory returns msgs without thinking content blocks on
// assistant messages. Thinking signatures are model-specific — sending stale
// signatures to a different model causes errors.
// Copy-on-write: returns msgs itself when nothing changes, otherwise a new
// slice with new content slices. Neither the slice's backing array nor any
// content slice is mutated: async subscribers (agent_end's Messages, session
// saves) may still be reading them.
func stripThinkingFromHistory(msgs []core.AgentMessage) []core.AgentMessage {
	var out []core.AgentMessage
	for i := range msgs {
		if msgs[i].Role != "assistant" || !hasThinking(msgs[i].Content) {
			continue
		}
		if out == nil {
			out = make([]core.AgentMessage, len(msgs))
			copy(out, msgs)
		}
		out[i].Content = withoutThinking(msgs[i].Content)
	}
	if out == nil {
		return msgs
	}
	return out
}

func withoutThinking(content []core.Content) []core.Content {
	filtered := make([]core.Content, 0, len(content))
	for _, c := range content {
		if c.Type != "thinking" {
			filtered = append(filtered, c)
		}
	}
	return filtered
}

func hasThinking(content []core.Content) bool {
	for _, c := range content {
		if c.Type == "thinking" {
			return true
		}
	}
	return false
}

// Messages returns a shallow copy of the current conversation messages.
// The returned slice is independent (append-safe), but individual messages
// share content slices with the internal state. Safe for reading (e.g., JSON
// marshaling for session persistence) but callers should not mutate content.
func (a *Agent) Messages() []core.AgentMessage {
	a.mu.Lock()
	defer a.mu.Unlock()
	msgs := make([]core.AgentMessage, len(a.state.Messages))
	copy(msgs, a.state.Messages)
	return msgs
}

// Subscribe registers a listener for agent events.
// Returns an unsubscribe function. Listeners are async — slow listeners don't block the loop.
// Send/Run auto-drain before returning, so all accepted events are processed.
func (a *Agent) Subscribe(fn func(core.AgentEvent)) func() {
	return a.emitter.Subscribe(fn)
}

// Drain waits until all in-flight events have been processed by subscribers,
// or timeout expires. Rarely needed — Send/Run auto-drain before returning.
// Kept for backward compatibility and special cases (e.g., mid-run flushes).
func (a *Agent) Drain(timeout time.Duration) {
	a.emitter.Drain(timeout)
}

// Compact forces context compaction regardless of the auto-compaction threshold.
// Returns the compaction payload on success, nil if there was nothing to compact,
// or an error if the agent is running or compaction fails.
func (a *Agent) Compact(ctx context.Context, focus string) (*core.CompactionPayload, error) {
	return a.CompactWithCheckpoint(ctx, "", focus)
}

// NativeContextUsage is the context usage a backend that keeps its own
// context reported (core.NativeContext); ok is false for any other provider
// and before the first report.
func (a *Agent) NativeContextUsage() (used, window int, ok bool) {
	a.mu.Lock()
	provider, key := a.config.Provider, a.config.PromptCacheKey
	a.mu.Unlock()
	nc, native := core.AsNativeContext(provider)
	if !native {
		return 0, 0, false
	}
	return nc.ContextUsage(key)
}

// startFreshNative has a backend that keeps its own context start a new
// conversation. moa's messages stay as they are: the backend only ever
// receives what follows them. Caller holds the cut lock, the agent idle.
func (a *Agent) startFreshNative(nc core.NativeContext) (*core.FreshPayload, error) {
	msgs := a.state.Messages
	if len(msgs) == 0 {
		return nil, nil
	}
	plain := make([]core.Message, len(msgs))
	for i := range msgs {
		msgs[i].EnsureMsgID()
		plain[i] = msgs[i].Message
	}
	before, _, _ := nc.ContextUsage(a.config.PromptCacheKey)
	cut, err := nc.StartFreshContext(a.config.PromptCacheKey, plain)
	if err != nil || !cut {
		return nil, err
	}
	// The tree keeps a compaction's summary as its boundary, not as an entry:
	// keep from the first real message so a reload finds it.
	first := 0
	for first < len(msgs)-1 && msgs[first].Role == "compaction_summary" {
		first++
	}
	return &core.FreshPayload{FirstKeptMsgID: msgs[first].MsgID, TokensBefore: before}, nil
}

// compactNative has a backend that keeps its own context compact it, and
// records that as a compaction that keeps every message: moa's copy is not
// what the backend reads.
func (a *Agent) compactNative(ctx context.Context, nc core.NativeContext, msgs []core.AgentMessage, commit func(context.Context, core.CompactionCommit) error) (*core.CompactionPayload, error) {
	if len(msgs) == 0 {
		return nil, nil
	}
	key := a.config.PromptCacheKey
	before, _, _ := nc.ContextUsage(key)
	if err := nc.CompactContext(ctx, key); err != nil {
		return nil, err
	}
	after, _, _ := nc.ContextUsage(key)
	compacted, payload := nativeCompaction(a.Model().Provider, msgs, before, after)
	if commit != nil {
		originals := append([]core.AgentMessage(nil), msgs...)
		if err := commit(ctx, core.CompactionCommit{Originals: originals, Payload: payload, Trims: a.trimsEmitted.Load()}); err != nil {
			return nil, &core.CompactionNotSavedError{Payload: payload, Err: err}
		}
	}
	a.mu.Lock()
	a.state.Messages = keepAppendedRecords(compacted, msgs, a.state.Messages)
	a.state.CompactionEpoch++
	a.mu.Unlock()
	return payload, nil
}

// nativeCompaction is the record of a compaction a backend that keeps its
// own context did itself: a note as the summary, followed by every message,
// since moa's copy is not what the backend reads. A summary left at the front
// by an earlier compaction is that compaction's boundary, not a tree entry, so
// the cut starts after it: naming it would leave the new boundary unsaveable.
func nativeCompaction(provider string, msgs []core.AgentMessage, before, after int) ([]core.AgentMessage, *core.CompactionPayload) {
	first := 0
	for first < len(msgs)-1 && msgs[first].Role == "compaction_summary" {
		first++
	}
	note := core.AgentProviderLabel(provider) + " compacted its own context (/compact)."
	summary := core.AgentMessage{Message: core.Message{
		Role:      "compaction_summary",
		Content:   []core.Content{core.TextContent(note)},
		Timestamp: time.Now().Unix(),
	}}
	summary.EnsureMsgID()
	compacted := append([]core.AgentMessage{summary}, msgs[first:]...)
	return compacted, &core.CompactionPayload{
		Summary:        note,
		TokensBefore:   before,
		TokensAfter:    after,
		SummaryMsgID:   summary.MsgID,
		FirstKeptMsgID: msgs[first].MsgID,
		BoundaryID:     summary.MsgID,
	}
}

// freshCutLocked is the index StartFresh would keep from, or 0 when there is
// nothing to cut. Caller holds a.mu.
func (a *Agent) freshCutLocked() int {
	model := a.config.Model
	if model.MaxInput <= 0 {
		return 0
	}
	settings := a.config.Compaction
	if settings == nil {
		defaults := core.DefaultCompactionSettings
		settings = &defaults
	}
	msgs := a.state.Messages
	// FindCutPoint does not read contextTokens; the estimate is only needed
	// for the payload, so it is not computed here.
	cut := compaction.FindCutPoint(msgs, 0, settings.EffectiveWindow(model.MaxInput), *settings)
	if cut <= 0 || cut >= len(msgs) {
		return 0
	}
	return cut
}

// StartFresh drops the older part of the conversation from the model's
// context without summarizing it. It keeps exactly what a compaction would
// keep verbatim (compaction.FindCutPoint with the session's KeepRecent), so
// the cut lands on a user or assistant message and never orphans a
// tool_result. Returns nil when there is nothing to cut.
//
// It never calls a model: the point is to avoid paying a cache write for old
// context when the prompt cache has already expired.
func (a *Agent) StartFresh() (*core.FreshPayload, error) {
	var evt core.AgentEvent
	var changed bool
	defer func() { a.emitBG(evt, changed) }()
	a.lockCut()
	defer a.unlockCut()
	if a.cancel != nil {
		return nil, fmt.Errorf("cannot start fresh while agent is running")
	}
	if nc, ok := core.AsNativeContext(a.config.Provider); ok {
		return a.startFreshNative(nc)
	}
	if a.config.Model.MaxInput <= 0 {
		return nil, fmt.Errorf("model has no context window configured")
	}
	msgs := a.state.Messages
	cut := a.freshCutLocked()
	if cut <= 0 {
		return nil, nil
	}
	before := core.EstimateContextTokens(msgs, a.config.SystemPrompt, a.tools.Specs(), a.state.CompactionEpoch)
	kept := append([]core.AgentMessage(nil), msgs[cut:]...)
	// The kept messages must be addressable in the session tree, which is
	// where the cut is persisted.
	for i := range kept {
		kept[i].EnsureMsgID()
	}
	evt, changed = a.invalidateBackgroundCompactionLocked()
	a.state.Messages = kept
	// Same invalidation as a compaction or a trim: the anchored usage describes
	// a request that no longer exists.
	a.state.CompactionEpoch++
	after := core.EstimateContextTokens(kept, a.config.SystemPrompt, a.tools.Specs(), a.state.CompactionEpoch)
	return &core.FreshPayload{
		FirstKeptMsgID: kept[0].MsgID,
		TokensBefore:   before.Tokens,
		TokensAfter:    after.Tokens,
	}, nil
}

func (a *Agent) SnapshotConversation() ([]core.AgentMessage, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]core.AgentMessage(nil), a.state.Messages...), a.state.CompactionEpoch
}

func (a *Agent) RestoreConversation(messages []core.AgentMessage, epoch int) error {
	var evt core.AgentEvent
	var changed bool
	defer func() { a.emitBG(evt, changed) }()
	a.lockCut()
	defer a.unlockCut()
	if a.cancel != nil {
		return fmt.Errorf("cannot restore conversation while agent is running")
	}
	evt, changed = a.invalidateBackgroundCompactionLocked()
	a.state.Messages = append([]core.AgentMessage(nil), messages...)
	a.state.CompactionEpoch = epoch
	return nil
}

// CompactWithCheckpoint is Compact with a mechanically appended ephemeral
// checkpoint. The checkpoint bypasses the summarizer so it cannot be omitted.
// focus is an optional caller instruction (from `/compact <focus>`) forwarded
// to the summarizer; empty for automatic compaction.
func (a *Agent) CompactWithCheckpoint(ctx context.Context, checkpoint, focus string) (*core.CompactionPayload, error) {
	return a.compactWithCheckpoint(ctx, checkpoint, focus, nil)
}

// CompactWithCheckpointGeneration is CompactWithCheckpoint for a checkpoint
// read from the agent's session slot at generation gen: the boundary's own
// snapshot acknowledges it, and the slot is cleared only if it still holds
// that generation once the compaction is adopted.
func (a *Agent) CompactWithCheckpointGeneration(ctx context.Context, checkpoint, focus string, gen uint64) (*core.CompactionPayload, error) {
	return a.compactWithCheckpoint(ctx, checkpoint, focus, &gen)
}

func (a *Agent) compactWithCheckpoint(ctx context.Context, checkpoint, focus string, checkpointGen *uint64) (*core.CompactionPayload, error) {
	if strings.TrimSpace(checkpoint) == "" {
		checkpointGen = nil
	}
	a.lockCut()
	if a.cancel != nil {
		a.unlockCut()
		return nil, fmt.Errorf("cannot compact while agent is running")
	}
	// A manual compaction supersedes a pending background one.
	bgEvt, bgChanged := a.invalidateBackgroundCompactionLocked()

	// The kept messages must keep the identities they have in the session
	// tree, so none may get its MsgID only after the cut.
	ensureMsgIDs(a.state.Messages)
	msgs := a.state.Messages
	model := a.config.Model
	provider := a.config.Provider
	thinking := a.config.ThinkingLevel
	settings := a.config.Compaction
	epoch := a.state.CompactionEpoch
	summarizer := a.config.CompactSummarizer
	commit := a.commitCompaction

	// Claim the running slot for the whole operation. The compaction LLM call
	// below takes seconds and runs with the mutex released; without holding the
	// slot, a concurrent Send()/Run() would pass its own `a.cancel == nil` check,
	// start a run, and have its appended messages stomped when we write back the
	// stale snapshot. Setting a.cancel makes execute() return "already running"
	// and serializes against other Compact() calls.
	ctx, a.cancel = context.WithCancel(ctx)
	cancel := a.cancel
	a.unlockCut()
	a.emitBG(bgEvt, bgChanged)
	defer func() {
		cancel()
		a.mu.Lock()
		a.cancel = nil
		a.syncStateModelLocked()
		a.mu.Unlock()
	}()
	a.steerMu.Lock()
	a.aborting = false
	a.steerMu.Unlock()

	if nc, ok := core.AsNativeContext(provider); ok {
		return a.compactNative(ctx, nc, msgs, commit)
	}
	if settings == nil {
		defaults := core.DefaultCompactionSettings
		settings = &defaults
	}
	if model.MaxInput <= 0 {
		return nil, fmt.Errorf("model has no context window configured")
	}

	toolSpecs := a.tools.Specs()
	estimate := core.EstimateContextTokens(msgs, a.config.SystemPrompt, toolSpecs, epoch)

	// Compaction runs against a different prefix — its own system prompt, no
	// tools, the transcript flattened into one user message — so it cannot hit
	// the conversation's cache, and nothing can hit its own: that prefix is
	// never repeated. Writing it would pay the cache-write premium for an entry
	// with no possible reader. The cache key still travels: the request belongs
	// to this conversation and must route with it.
	streamOpts := core.StreamOptions{ThinkingLevel: thinking, PromptCacheKey: a.config.PromptCacheKey, CacheRetention: core.CacheOff}

	// A configured summarizer writes the summary instead of the session's
	// model. The window stays the session's: it decides when and how much to
	// compact, and swapping it would change what the summary is asked to cover.
	sessionOpts := streamOpts
	sumProvider, sumModel, fallbackNotice := provider, model, ""
	if summarizer != nil {
		sumProvider, sumModel, fallbackNotice = summarizer(model)
		if sumProvider == nil || sumModel.ID == "" {
			sumProvider, sumModel = provider, model
		}
		// The summarizer's thinking level is not the session's to lend: a model
		// may not support it at all. Compaction forces it off downstream anyway.
		if sumModel.ID != model.ID {
			streamOpts.ThinkingLevel = ""
		}
	}

	result, compacted, sumModel, fallbackNotice, err := compactWithSessionFallback(
		ctx, sumProvider, sumModel, streamOpts, fallbackNotice, provider, model, sessionOpts,
		msgs, estimate.Tokens, settings.EffectiveWindow(model.MaxInput), *settings, focus, nil,
	)
	// A stopped compaction reports the cancellation itself, whatever the
	// provider made of its closed stream, and never applies a late summary.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, nil
	}
	compaction.AppendCheckpoint(result, compacted, checkpoint)
	for i := range compacted {
		compacted[i].EnsureMsgID()
	}
	payload := compactionPayload(result, compacted, fallbackNotice, sumModel)
	if commit != nil {
		originals := append([]core.AgentMessage(nil), msgs...)
		if err := commit(ctx, core.CompactionCommit{Originals: originals, Payload: payload, Trims: a.trimsEmitted.Load(), CheckpointGeneration: checkpointGen}); err != nil {
			return nil, &core.CompactionNotSavedError{Payload: payload, Err: err}
		}
	}

	a.mu.Lock()
	a.state.Messages = keepAppendedRecords(compacted, msgs, a.state.Messages)
	a.state.CompactionEpoch++
	slot := a.config.SessionCheckpoint
	a.mu.Unlock()
	if checkpointGen != nil && slot != nil {
		slot.ClearIfGeneration(*checkpointGen)
	}

	return payload, nil
}

// compactionPayload describes a compaction whose result is compacted. The
// boundary takes the summary's ID, so every projection of this compaction
// (the durable entry, the live marker, the summary the agent holds and the
// one a reload rebuilds from the boundary) names the same row: a prune fold
// anchored at the summary replays after a restart.
func compactionPayload(result *compaction.Result, compacted []core.AgentMessage, notice string, model core.Model) *core.CompactionPayload {
	firstKept := ""
	if len(compacted) > 1 {
		firstKept = compacted[1].MsgID
	}
	return &core.CompactionPayload{
		Summary:          result.Summary,
		TokensBefore:     result.TokensBefore,
		TokensAfter:      result.TokensAfter,
		ReadFiles:        result.ReadFiles,
		ModifiedFiles:    result.ModifiedFiles,
		SummaryMsgID:     compacted[0].MsgID,
		FirstKeptMsgID:   firstKept,
		Usage:            result.Usage,
		SummarizerNotice: notice,
		Pricing:          model.Pricing,
		Summarizer: &core.CompactionSummarizer{
			Provider:        model.Provider,
			Model:           model.ID,
			Usage:           result.Usage,
			StopReason:      result.Call.StopReason,
			OutputCap:       result.Call.OutputCap,
			MaxOutputTokens: result.Call.MaxOutputTokens,
		},
		BoundaryID: compacted[0].MsgID,
	}
}

// Steer queues a message for inter-step delivery. The agent sees it
// at the next gap between tool executions. Safe to call while running.
// Returns false if admission is closed or the queue is full, so callers can
// surface or reclassify a message that the current run will not consume.
func (a *Agent) Steer(it core.SteerItem) bool {
	return a.TrySteer(it) == nil
}

// TrySteer is Steer with a typed rejection reason for orchestration layers
// that need to distinguish a terminal run from a full queue.
func (a *Agent) TrySteer(it core.SteerItem) error {
	a.steerMu.Lock()
	defer a.steerMu.Unlock()
	if a.aborting || a.runTerminal {
		return ErrSteerAdmissionClosed
	}
	if a.steers.len() >= steerBufferSize {
		return ErrSteerQueueFull
	}
	if err := a.enterWorkLocked(WorkEntry{Admitted: it.Custom}); err != nil {
		return err
	}
	if !a.steers.push(ownItem(it)) {
		return ErrSteerQueueFull
	}
	if !it.Internal && !it.IsBarrier() {
		a.waitSteers.interrupt()
	}
	return nil
}

// TrySteerIfWaiting admits a message only while the foreground is waiting,
// behind completion notifications but never behind user work or barriers.
// steerMu serializes admission with the post-tool delivery boundary, so a
// wait ending during admission cannot redirect the report into a later turn.
func (a *Agent) TrySteerIfWaiting(it core.SteerItem) (bool, error) {
	a.steerMu.Lock()
	defer a.steerMu.Unlock()
	if a.aborting || a.runTerminal {
		return false, ErrSteerAdmissionClosed
	}
	a.waitSteers.mu.Lock()
	if len(a.waitSteers.cancels) == 0 {
		a.waitSteers.mu.Unlock()
		return false, nil
	}
	for _, entry := range a.waitSteers.cancels {
		if !entry.reportEligible {
			a.waitSteers.mu.Unlock()
			return false, nil
		}
	}
	cancels := make([]context.CancelCauseFunc, 0, len(a.waitSteers.cancels))
	for _, entry := range a.waitSteers.cancels {
		cancels = append(cancels, entry.cancel)
	}
	a.waitSteers.mu.Unlock()
	if err := a.enterWorkLocked(WorkEntry{Admitted: it.Custom}); err != nil {
		return false, err
	}
	accepted, err := a.steers.pushAfterNotifications(ownItem(it))
	if !accepted || err != nil {
		return accepted, err
	}
	for _, cancel := range cancels {
		cancel(core.ErrWaitInterruptedBySteer)
	}
	return true, nil
}

func (a *Agent) registerSteerWait(cancel context.CancelCauseFunc, reportEligible bool) func() {
	unregister := a.waitSteers.register(cancel, reportEligible)
	// Cover a steer that arrived between the model choosing a wait tool and the
	// tool registering itself as interruptible.
	if a.steers.hasWaitInterruptingSteer() {
		cancel(core.ErrWaitInterruptedBySteer)
	}
	return unregister
}

// RedirectQueued marks every queued instruction Redirect, so the next tool call
// to reach its logical start withdraws the unstarted calls of its batch and the
// queue is read right after it. It returns the IDs it marked; none when the
// queue held no instruction (it was delivered or recalled first).
//
// It takes steerMu, the lock a tool's logical start holds to claim: a call
// either starts before the mark and runs, or finds the queue marked and is
// withdrawn. It never cancels a call already running.
func (a *Agent) RedirectQueued() []string {
	a.steerMu.Lock()
	defer a.steerMu.Unlock()
	return a.steers.markRedirect()
}

// CancelSteer drops and returns all steer messages still queued for inter-step delivery.
// Used when the user pulls queued steers back into the input to edit them, so
// the agent doesn't also deliver the originals (double-delivery). Safe to call
// while running; already-delivered steers cannot be recalled.
//
// It takes steerMu, the lock a tool batch holds to claim its withdrawing
// prefix, so a recall either wins before the claim or finds those items gone.
func (a *Agent) CancelSteer() []core.SteerItem {
	a.steerMu.Lock()
	defer a.steerMu.Unlock()
	return a.steers.clear()
}

// RecallSteers is the queue recall: it drops and returns what was written for
// the agent (the user's, a parent's or an owner's messages and queued
// commands) and leaves incoming items — events, task notices, reports — queued
// for the run to read. Same locking as CancelSteer.
func (a *Agent) RecallSteers() []core.SteerItem {
	a.steerMu.Lock()
	defer a.steerMu.Unlock()
	return a.steers.clearAuthored()
}

// WithdrawSteer drops one queued item that has lost its purpose, and reports
// whether it was still queued. Same locking as CancelSteer.
func (a *Agent) WithdrawSteer(id string) (core.SteerItem, bool) {
	a.steerMu.Lock()
	defer a.steerMu.Unlock()
	return a.steers.remove(id)
}

// DrainSteers removes and returns all steer messages still queued for
// inter-step delivery. Used to hand queued messages to a new run when the
// operation that accepted them (e.g. a manual compaction) finishes without
// running the agent loop, which would otherwise leave them undelivered.
func (a *Agent) DrainSteers() []core.SteerItem {
	return a.steers.drain()
}

// PushSteersFront re-inserts items at the head of the steer queue, preserving
// their order. Used to hand drained items back when a delivery attempt loses a
// race for the run slot, so FIFO order (oldest first) survives.
func (a *Agent) PushSteersFront(items []core.SteerItem) {
	a.steers.pushFront(items)
}

// PendingSteers returns a snapshot of the user-visible steer messages still
// queued for inter-step delivery, without removing them. Used to report
// authoritative queue state (e.g. reconnect snapshots) without disturbing
// delivery order. Internal steers (system-generated, with suppressed delivery
// events) are excluded so they never surface as phantom "queued" chips.
func (a *Agent) PendingSteers() []core.SteerItem {
	all := a.steers.snapshot()
	out := all[:0:0]
	for _, it := range all {
		if !it.Internal {
			out = append(out, it)
		}
	}
	return out
}

// Abort cancels the current run.
func (a *Agent) Abort() {
	a.steerMu.Lock()
	a.aborting = true
	a.mu.Lock()
	if a.cancel != nil {
		a.cancel()
	}
	// Stop intent is immediate: a summary not yet accepted is discarded now.
	evt, changed := a.invalidateBackgroundCompactionLocked()
	a.mu.Unlock()
	a.steerMu.Unlock()
	a.emitBG(evt, changed)
	// A stop is not a pause: nothing is kept warm until the next request.
	a.keepAliveSuspend()
}

// MarkerRunTimedOut is the synthetic assistant-message text inserted when a run
// ends on its MaxRunDuration deadline before the model replied. Exported so
// callers that surface partial output can recognise and exclude it (it is a
// status marker, not real assistant text).
const MarkerRunTimedOut = "(run timed out)"

// MarkerMoaRestarted is the marker of a run cut by the moa process stopping.
const MarkerMoaRestarted = "(interrupted: moa restarted)"

// interruptedMarkerText returns the text for the synthetic assistant message
// inserted when a run ends before the model replied. It reflects the actual
// cause so a provider failure is never mislabeled as a user interruption.
//
// The run context is the authoritative signal for user intent: Agent.Abort
// cancels it (context.Canceled) and a MaxRunDuration timeout trips its deadline
// (context.DeadlineExceeded). A provider failure (e.g. a 429 usage limit) leaves
// the context live (ctx.Err() == nil). We therefore decide user-vs-provider from
// ctx.Err() ALONE — never from err's chain, which could wrap a context error
// while the context is still active — and in priority order:
//
//	deadline (timeout) → cancel (user abort) → quota → other error.
//
// A genuine abort wins even if a provider error also arrived in the same
// unwind: the user's explicit stop is the intent to record. A cancellation
// whose cause is moa stopping is not the user's, and says so.
func interruptedMarkerText(ctx context.Context, err error) string {
	switch ctx.Err() {
	case context.DeadlineExceeded:
		return MarkerRunTimedOut
	case context.Canceled:
		if errors.Is(context.Cause(ctx), core.ErrMoaRestarting) {
			return MarkerMoaRestarted
		}
		return "(interrupted by user)"
	}
	if qe, ok := core.AsQuotaExceeded(err); ok {
		return "(stopped: " + qe.Error() + ")"
	}
	if err != nil {
		return "(stopped: " + err.Error() + ")"
	}
	return "(interrupted by user)"
}

// ensureMsgIDs assigns a stable MsgID to any message lacking one. It mutates the
// given slice's elements in place; callers passing externally-owned slices (e.g.
// LoadMessages/LoadState) intentionally leave the caller's copy consistent too.
// Callers must hold a.mu (or otherwise own the slice). Kept as a package helper
// so every state-mutating entry point can enforce the "no anonymous message in
// state" invariant that the tree syncer relies on for deduplication.
// keepAppendedRecords is replacement followed by the records AppendRecord
// added to cur after captured was read. A compaction or trim computes its
// replacement from captured with the lock released, and AppendRecord is the
// only writer allowed meanwhile: adopting the replacement alone would drop a
// record before it is ever saved. Caller holds the state lock.
func keepAppendedRecords(replacement, captured, cur []core.AgentMessage) []core.AgentMessage {
	n := len(captured)
	if len(cur) <= n || (n > 0 && cur[n-1].MsgID != captured[n-1].MsgID) {
		return replacement
	}
	out := replacement[:len(replacement):len(replacement)]
	for _, m := range cur[n:] {
		if m.Role == "session_event" {
			out = append(out, m)
		}
	}
	return out
}

func ensureMsgIDs(msgs []core.AgentMessage) {
	for i := range msgs {
		msgs[i].EnsureMsgID()
	}
}

// execute runs the agent loop. prepare is called under a.mu to mutate state
// atomically with the "not running" check. This prevents races where concurrent
// callers could mutate state before getting the "already running" error.
func (a *Agent) execute(ctx context.Context, prepare func()) ([]core.AgentMessage, error) {
	return a.executeWithOptions(ctx, prepare, nil, a.tools, "", false)
}

// executeAnnounced is execute with an announce hook: a callback invoked right
// after prepare committed its state mutation and released a.mu, but before the
// run's own events are emitted. Entry points that append a user message use it
// to publish that message only once it is genuinely in history — an announcement
// made before the append could be missed by a client that snapshots the history
// in between (the snapshot would predate the append while its sequence cut
// already covers the event), losing the message until a reload.
func (a *Agent) executeAnnounced(ctx context.Context, prepare, announce func()) ([]core.AgentMessage, error) {
	return a.executeWithOptions(ctx, prepare, announce, a.tools, "", false)
}

// materializeContent resolves the hook that expands attachment references
// before a provider request. An AttachmentScope always supplies one: holding
// the producer without the resolver is precisely the failure this design
// forbids, so a configured MaterializeContent may complement other uses but
// can never REPLACE (and thus disable) the scope's own materializer.
func (a *Agent) materializeContent() func(context.Context, []core.Message, string) ([]core.Message, error) {
	scope, extra := a.config.AttachmentScope, a.config.MaterializeContent
	if scope == nil && extra == nil {
		return nil
	}
	return func(ctx context.Context, msgs []core.Message, provider string) ([]core.Message, error) {
		if extra != nil {
			var err error
			msgs, err = extra(ctx, msgs)
			if err != nil {
				return nil, err
			}
		}
		if scope == nil {
			return msgs, nil
		}
		return scope.MaterializeForProvider(msgs, provider)
	}
}

func (a *Agent) executeWithOptions(ctx context.Context, prepare, announce func(), tools *core.Registry, extraPrompt string, allowCheckpoint bool) (_ []core.AgentMessage, err error) {
	// Admission waits only for an accepted background cut being saved, then
	// appends normally: a send is never refused because a summary is landing.
	a.compactionCutMu.Lock()
	a.mu.Lock()
	if a.cancel != nil {
		a.mu.Unlock()
		a.compactionCutMu.Unlock()
		return nil, fmt.Errorf("agent is already running")
	}

	bgRev := a.bgRev
	// Mutate state atomically with the running check
	prepare()
	// A preparation turn is a manual compaction: it supersedes a pending
	// background one.
	if allowCheckpoint {
		a.invalidateBackgroundCompactionLocked()
	}
	var bgEvt core.AgentEvent
	bgChanged := a.bgRev != bgRev
	if bgChanged {
		bgEvt = a.bgChangedLocked()
	}
	background := !allowCheckpoint && a.bgLifetime != nil

	// Invariant: every message in state carries a stable MsgID before it can be
	// synced to the tree. The Run/Send* entry points build user messages without
	// one (core.NewUserMessage leaves MsgID empty), so they would first sync under
	// a positional "legacy:<index>" identity and later be re-appended when
	// compaction assigns them a real MsgID — duplicating them after the compaction
	// marker. Normalizing here, under a.mu, closes that gap for every ingress path.
	ensureMsgIDs(a.state.Messages)

	// Apply run duration limit. Keep the parent context to distinguish OUR own
	// deadline from an inherited one: with context.WithTimeout the effective
	// deadline is the earlier of parent and child, so ctx.Err() alone can't tell
	// whether it was this run's MaxRunDuration or a caller-imposed deadline that
	// fired. parentCtx lets TimedOut() attribute the timeout correctly.
	parentCtx := ctx
	var quotaBudget *activeBudget
	if a.config.MaxRunDuration > 0 && a.config.PauseQuotaBudget {
		ctx, quotaBudget = newActiveBudget(ctx, a.config.MaxRunDuration)
		a.cancel = quotaBudget.cancel
	} else if a.config.MaxRunDuration > 0 {
		ctx, a.cancel = context.WithTimeout(ctx, a.config.MaxRunDuration)
	} else {
		ctx, a.cancel = context.WithCancel(ctx)
	}
	cancel := a.cancel
	a.providerWake = make(chan struct{})
	a.providerExecution = core.ProviderExecution{Generation: a.providerExecution.Generation + 1, Phase: "awaiting_provider"}
	a.emitter.setOrigin(ctx)
	// Model settings can change while the run is in flight, so they are read
	// here under the lock; the loop re-reads them at each request boundary.
	initial := a.requestSettingsLocked()
	commit := a.commitCompaction
	a.mu.Unlock()
	a.compactionCutMu.Unlock()
	a.emitBG(bgEvt, bgChanged)
	var cfg *loopConfig
	// Registered first, so it runs after the running slot is released below.
	defer func() {
		if cfg != nil {
			a.mu.Lock()
			a.finishBackgroundOwnerLocked(cfg)
			a.mu.Unlock()
		}
		if err != nil {
			// Stop or an abnormal end discards a summary not yet accepted.
			a.mu.Lock()
			evt, ok := a.invalidateBackgroundCompactionLocked()
			a.mu.Unlock()
			a.emitBG(evt, ok)
			return
		}
		// A summary that finished while this run was active is adopted now,
		// at idle, without a new turn.
		a.TryApplyBackgroundCompaction()
	}()
	defer func() {
		a.providerPhase("")
		if quotaBudget != nil {
			quotaBudget.close()
		}
		cancel()
		// Keep admission closed until clearing the running slot is visible. The
		// steerMu -> mu order matches Abort and the delivery paths below.
		a.steerMu.Lock()
		a.mu.Lock()
		a.emitter.clearOrigin()
		a.cancel = nil
		// A model change the run ended before using has not reached the
		// history yet.
		a.syncStateModelLocked()
		a.mu.Unlock()
		a.runTerminal = false
		a.steerMu.Unlock()
		if ka := a.keepAlive.Load(); ka != nil {
			ka.runEnded()
		}
	}()

	// Publish this agent's attachment capability on the run context, so shared
	// tools (a `read` built by the parent and reused by a reviewer, an MCP
	// wrapper) resolve it per invocation instead of capturing it once.
	//
	// UNCONDITIONAL, nil INCLUDED — do not "simplify" this into
	// `if scope != nil`. Ephemeral agents run on a context inherited from their
	// caller. Skipping the write when the scope is nil would
	// leave the parent's capability visible, and the reviewer would externalize
	// into the parent's index with no conversation left to resolve it. Writing
	// nil is what SHADOWS the inherited value.
	ctx = attachment.WithScope(ctx, a.config.AttachmentScope)
	// One pool per run, published to the run's tools so a child it launches
	// charges this run's limit (see RunBudget).
	budget := runBudgetFor(a.config.ParentBudget, a.config.MaxBudget)
	ctx = withRunBudget(ctx, budget)

	a.steerMu.Lock()
	// A pre-cancelled context is used to finish bookkeeping for an accepted
	// prompt whose pre-run gate was stopped. Keep admission closed during that
	// cleanup so a concurrent send is retried as a fresh run instead of entering
	// a queue this cancelled execution is about to discard.
	if ctx.Err() == nil {
		a.aborting = false
	}
	a.runTerminal = false
	// Work enters before the run's first event: whatever records it is done
	// before anything this run does can be observed.
	var entryErr error
	if ctx.Err() == nil {
		entryErr = a.enterWorkLocked(WorkEntry{Work: true})
	}
	a.steerMu.Unlock()

	// The user message appended by prepare (if any) is now visible to every
	// reader of the agent's state, so announcing it here can no longer race a
	// concurrent history snapshot; and it precedes the run's own events, so
	// clients never render run activity ahead of the message that started it.
	if announce != nil {
		announce()
	}
	if entryErr != nil {
		return nil, entryErr
	}

	// Build stream options
	streamOpts := core.StreamOptions{
		ThinkingLevel:        initial.thinking,
		CacheRetention:       a.config.CacheTTL,
		PromptCacheKey:       a.config.PromptCacheKey,
		OnRequestFingerprint: a.config.OnRequestFingerprint,
		OnFastUnavailable: func() {
			if a.disableFast() {
				a.emitter.Emit(core.AgentEvent{Type: core.AgentEventFastUnavailable})
			}
		},
	}
	if a.config.MaxTokens > 0 {
		mt := a.config.MaxTokens
		streamOpts.MaxTokens = &mt
	}

	permissionCheck := a.config.PermissionCheck
	if allowCheckpoint {
		baseCheck := permissionCheck
		permissionCheck = func(ctx context.Context, name string, args map[string]any) *core.ToolCallDecision {
			if name == "checkpoint" {
				return nil
			}
			if baseCheck != nil {
				return baseCheck(ctx, name, args)
			}
			return nil
		}
	}
	var clock runClock
	if quotaBudget != nil {
		clock = quotaBudget
	} else if a.config.MaxRunDuration > 0 {
		clock = wallClock{started: time.Now(), total: a.config.MaxRunDuration}
	}
	cfg = &loopConfig{
		budget:              budget,
		quotaBudget:         quotaBudget,
		clock:               clock,
		signals:             &budgetSignals{},
		background:          background,
		agent:               a,
		provider:            initial.provider,
		requestRevision:     initial.revision,
		tools:               tools,
		hooks:               a.hooks,
		sessionRole:         a.config.SessionRole,
		hasProjectOwner:     a.config.HasProjectOwner,
		emitter:             a.emitter,
		state:               &a.state,
		stateMu:             &a.mu,
		model:               initial.model,
		compactSummarizer:   a.config.CompactSummarizer,
		systemPrompt:        a.config.SystemPrompt + extraPrompt,
		streamOpts:          streamOpts,
		streamRepairBackoff: a.config.StreamRepairBackoff,
		fast:                a.Fast,
		daybreak:            a.Daybreak,
		maxTurns:            a.config.MaxTurns,
		maxToolCallsPerTurn: a.config.MaxToolCallsPerTurn,
		convertToLLM:        a.config.ConvertToLLM,
		materializeContent:  a.materializeContent(),
		permissionCheck:     permissionCheck,
		ephemeralCompaction: allowCheckpoint,
		// A preparation run's conversation is restored away, so its
		// compactions are never made durable.
		commitCompaction: func() func(context.Context, core.CompactionCommit) error {
			if allowCheckpoint {
				return nil
			}
			return commit
		}(),
		trims: &a.trimsEmitted,
		// A function, not a snapshot: model, thinking and the compaction
		// settings can all change while the run is in flight (the settings are
		// replaced copy-on-write), and each request must see them as of its own
		// boundary.
		settings: func() requestSettings {
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.requestSettingsLocked()
		},
		// A preparation run's transcript is restored away: it observes nothing.
		forYouSnapshot: func() func() (string, bool) {
			if allowCheckpoint {
				return nil
			}
			return a.config.ForYouSnapshot
		}(),
		// A prepare-compact run writes the checkpoint and is then discarded by
		// restoreConversation, so an auto-compaction inside it must not consume
		// the slot: doing so would clear the checkpoint the real compaction is
		// about to read.
		readCheckpoint: func() func() (string, *uint64, func()) {
			if allowCheckpoint {
				return nil
			}
			return a.checkpointReader()
		}(),
		// Without memory there is nowhere to persist to. A subagent is still
		// warned, with a notice that asks it to restate its progress in the
		// conversation the summary is made from, so a long child does not redo
		// work after compacting.
		compactStrategy: func() string {
			if _, ok := a.tools.Get("memory"); !ok {
				if a.config.SessionRole == core.SessionRoleSubagent {
					return core.CompactNotify
				}
				return core.CompactPlain
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.config.CompactStrategy
		},
		// Nil during a manual prepare-compact run: that turn is already the
		// preparation, and letting its own auto-compaction prepare again would
		// nest one inside the other.
		checkpointSlot: func() *sessioncheckpoint.Slot {
			if allowCheckpoint {
				return nil
			}
			return a.config.SessionCheckpoint
		}(),
		// Not for the prepare-compact turn: its conversation is restored
		// afterwards and the real compaction refreshes the prompt.
		promptAfterCompaction: func() func() (string, bool) {
			if allowCheckpoint {
				return nil
			}
			return a.promptAfterCompactionHook()
		}(),
		drainSteers:       a.steers.drainUntilBarrier,
		settleSteers:      a.steers.settle,
		registerSteerWait: a.registerSteerWait,
		claimSteers:       a.steers.claimWithdrawingPrefix,
		steerMu:           &a.steerMu,
	}

	a.mu.Lock()
	a.bgOwner = cfg
	a.mu.Unlock()
	for {
		err = agentLoop(ctx, cfg)
		if err != nil {
			a.steerMu.Lock()
			a.runTerminal = true
			a.steerMu.Unlock()
			break
		}
		a.steerMu.Lock()
		if ctx.Err() != nil {
			a.runTerminal = true
			a.steerMu.Unlock()
			err = ctx.Err()
			break
		}
		steered := a.steers.drainUntilBarrier()
		if len(steered) == 0 {
			// Closing admission under the same lock as the final empty drain
			// prevents a producer from being accepted after the consumer exits.
			a.runTerminal = true
			a.steerMu.Unlock()
			break
		}
		// Lock each append: external readers (Messages/CompactionEpoch) may run
		// concurrently until the deferred cancel-cleanup clears a.cancel.
		for _, item := range steered {
			a.mu.Lock()
			um := core.WrapMessage(steerMessage(item))
			um.Custom = item.Custom
			um.MsgID = item.MsgID
			um.EnsureMsgID()
			mid := um.MsgID
			a.state.Messages = append(a.state.Messages, um)
			a.mu.Unlock()
			// Same as the mid-run drain in loop.go: carry the injected blocks so
			// a steer with attachments renders live with its images, cloned so
			// an async subscriber can't mutate the history entry appended above.
			announced := um
			announced.Content = core.CloneContent(um.Content)
			cfg.emitter.Emit(core.AgentEvent{Type: core.AgentEventSteer, SteerID: item.ID, MsgID: mid, Text: item.Text, Message: announced})
		}
		// Settle the drained steers' inflight bytes now that they are in history.
		a.steers.settle(steered)
		if werr := a.enterWorkLocked(WorkEntry{Work: true}); werr != nil {
			a.runTerminal = true
			a.steerMu.Unlock()
			err = werr
			break
		}
		a.steerMu.Unlock()
	}

	// Classify the termination cause NOW, the instant the loop returned — before
	// any cleanup (marker insertion, Emitter.Drain) that could itself outlast our
	// deadline and taint ctx.Err(). Our own MaxRunDuration budget was exhausted
	// only if: the run ended with an error, we set a duration, our context tripped
	// its deadline, and the parent context did NOT itself end (a parent
	// deadline/cancel propagates into ctx too, but that's the caller's limit, not
	// ours). Same ctx.Err() signal interruptedMarkerText uses just below.
	timedOut := err != nil &&
		a.config.MaxRunDuration > 0 &&
		ctx.Err() == context.DeadlineExceeded &&
		parentCtx.Err() == nil

	// On a run error (including a user abort, which cancels the context),
	// discard any steers still queued for this now-dead run. Left in the queue
	// they would be injected as a stale user turn on the next Send — possibly
	// into a different conversation after Reset. On a user abort the frontend
	// preserves the user's intent separately, by moving its own locally-tracked
	// queued chips back into the input; the agent's buffer is cleared here
	// regardless.
	if err != nil {
		a.steerMu.Lock()
		discarded := a.steers.clear()
		a.steerMu.Unlock()
		// An empty unwind discarded nothing. Announcing it anyway reaches
		// clients as a bare steers_canceled that clears every chip, ahead of
		// the Stop's own correlated discard that needs those chips' text.
		if len(discarded) > 0 {
			steerIDs := make([]string, 0, len(discarded))
			for _, item := range discarded {
				if !item.Internal {
					steerIDs = append(steerIDs, item.ID)
				}
			}
			var incoming []core.SteerItem
			for _, item := range discarded {
				if item.IsIncoming() {
					incoming = append(incoming, item)
				}
			}
			emitLifecycle(cfg, core.AgentEvent{
				Type:          core.AgentEventSteersCanceled,
				AttachmentIDs: steerAttachmentIDs(discarded),
				SteerIDs:      steerIDs,
				Incoming:      incoming,
			})
		}
	}

	// If the run ended before the model replied (last message is still the
	// user's), insert a synthetic assistant message to maintain role
	// alternation. Without it, the next Send appends another user message,
	// creating consecutive user turns that providers merge into one — the model
	// sees "2+2=" instead of separate turns.
	//
	// The marker text must reflect WHY the run ended: only a genuine user abort
	// gets "(interrupted by user)". A provider failure (e.g. a ChatGPT usage
	// limit / 429) must NOT be mislabeled as a user interruption — that both
	// confuses the user ("I didn't stop it") and lies to the model on replay.
	// AppendRecord may write while a stopped run finishes, so the check and
	// the insert are one section under the mutex.
	if err != nil {
		a.mu.Lock()
		if lastLLMRole(a.state.Messages) == "user" {
			interrupted := core.WrapMessage(core.Message{
				Role:    "assistant",
				Content: []core.Content{core.TextContent(interruptedMarkerText(ctx, err))},
			})
			interrupted.EnsureMsgID()
			a.state.Messages = append(a.state.Messages, interrupted)
		}
		a.mu.Unlock()
	}

	// Ensure all async events from this run have been processed by subscribers
	// before returning. The timeout is a safety net for stuck handlers.
	if a.config.DrainTimeout > 0 {
		a.emitter.Drain(a.config.DrainTimeout)
	}

	// Return a copy — the internal slice is reused across turns (Send appends).
	// Without this, callers could mutate returned messages and corrupt state.
	msgs := a.Messages()

	// Record the run's true accumulated cost — including empty/failed-turn usage
	// the loop billed internally that never surfaces as an assistant message —
	// so callers can charge the real spend rather than re-deriving it from msgs.
	a.mu.Lock()
	// A summary debit that arrived after the last boundary is still this
	// invocation's spend; after this point nothing is owed to it.
	cfg.runCost += a.finishBackgroundOwnerLocked(cfg)
	a.lastRunCost = cfg.runCost
	// Record the cause captured right after the loop (see `timedOut` above),
	// not ctx.Err() here — by now cleanup/drain may have crossed our deadline.
	a.lastRunTimedOut = timedOut
	a.mu.Unlock()
	// Spend settled after the last checkpoint still belongs to the pool, which
	// outlives the run: its async children keep checking it.
	if cfg.budget != nil {
		cfg.budget.charge(cfg.chargeBudget())
	}

	return msgs, err
}

func steerAttachmentIDs(items []core.SteerItem) []string {
	var ids []string
	for _, item := range items {
		for _, content := range item.Content {
			if content.AttachmentID != "" {
				ids = append(ids, content.AttachmentID)
			}
		}
	}
	return ids
}

// TimedOut reports whether the most recent Run/Send ended because the run's own
// MaxRunDuration deadline tripped. False for a user abort, a provider error, or
// a normal completion. Derived from the run context, not the returned error.
func (a *Agent) TimedOut() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastRunTimedOut
}

// RunCost returns the USD cost accumulated by the most recent Run/Send. It is a
// faithful measure of real spend whenever the model has pricing — including
// usage from empty or failed turns that never became an assistant message —
// regardless of whether a MaxBudget cap was active.
func (a *Agent) RunCost() float64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastRunCost
}

// requestSettingsLocked reads the settings a provider request is built from.
// Caller holds a.mu.
func (a *Agent) requestSettingsLocked() requestSettings {
	return requestSettings{
		provider:   a.config.Provider,
		model:      a.config.Model,
		thinking:   a.config.ThinkingLevel,
		compaction: a.config.Compaction,
		revision:   a.configRevision,
	}
}

// checkpointReader adapts the session checkpoint slot for the agent loop.
// Returns nil when no slot is configured. The returned consume callback clears
// the slot only if it still holds the generation that was read, so a checkpoint
// written while compaction was in flight survives.
func (a *Agent) checkpointReader() func() (string, *uint64, func()) {
	slot := a.config.SessionCheckpoint
	if slot == nil {
		return nil
	}
	return func() (string, *uint64, func()) {
		text, gen := slot.Read()
		if strings.TrimSpace(text) == "" {
			return "", nil, func() {}
		}
		return text, &gen, func() { slot.ClearIfGeneration(gen) }
	}
}

// SetCompactStrategy changes what the agent gets before an automatic
// compaction. Safe during a run: the loop reads it per iteration, so a change
// reaches a conversation already in flight.
func (a *Agent) SetCompactStrategy(strategy string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.config.CompactStrategy = strategy
}

// Daybreak reports whether this session asks for the Daybreak program.
func (a *Agent) Daybreak() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.config.Daybreak
}

// SetDaybreak turns the Daybreak program on or off. Like SetFast it is allowed
// while running: the next request reads it, the one in flight keeps its own.
func (a *Agent) SetDaybreak(on bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.config.Daybreak = on
}
