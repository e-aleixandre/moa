package bus

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/checkpoint"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/goal"
	"github.com/e-aleixandre/moa/pkg/permission"
	"github.com/e-aleixandre/moa/pkg/secretaction"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/sessioncheckpoint"
	"github.com/e-aleixandre/moa/pkg/tasks"
	"github.com/e-aleixandre/moa/pkg/tool"
)

// ---------------------------------------------------------------------------
// Narrow interfaces — pkg/bus depends on behaviour, not on *agent.Agent.
// *agent.Agent satisfies both implicitly.
// ---------------------------------------------------------------------------

// AgentSubscriber allows subscribing to agent events.
type AgentSubscriber interface {
	Subscribe(fn func(core.AgentEvent)) func()
}

// AgentController is the command surface of an agent session.
type AgentController interface {
	// Commands
	Abort()
	Steer(it core.SteerItem) bool
	TrySteerIfWaiting(it core.SteerItem) (bool, error)
	CancelSteer() []core.SteerItem
	RecallSteers() []core.SteerItem
	DrainSteers() []core.SteerItem
	DrainUntilBarrier() []core.SteerItem
	PushSteersFront(items []core.SteerItem)
	PeekQueueHead() (core.SteerItem, bool)
	PopQueueBarrier(id string) bool
	SendItems(ctx context.Context, items []core.SteerItem, msgIDs []string, announce func([]core.AgentMessage)) ([]core.AgentMessage, []string, error)
	// Reconfigure replaces provider (nil keeps it), model, thinking level and
	// compaction threshold as one change. Allowed while running: the next
	// provider request uses it, the one in flight keeps its own.
	Reconfigure(provider core.Provider, model core.Model, thinkingLevel string, compactAt int) error
	// SetThinkingLevel is allowed while running, like Reconfigure.
	SetThinkingLevel(level string) error
	SetSystemPrompt(prompt string) error
	SetCompactAt(tokens int) error
	SetDefaultCompactAt(tokens int)
	// SetCompactStrategy changes what the agent gets before an automatic
	// compaction (plain / notify / prepare).
	SetCompactStrategy(strategy string)
	// Fast reports whether this session buys premium speed, and SetFast
	// changes it. Allowed while running: the next request reads it.
	Fast() bool
	SetFast(on bool)
	// Daybreak reports whether this session asks for the Daybreak program, and
	// SetDaybreak changes it. Allowed while running: the next request reads it.
	Daybreak() bool
	SetDaybreak(on bool)
	EffectiveCompactAt() int
	SetMaxBudget(v float64) error
	Reset() error
	Compact(ctx context.Context, focus string) (*core.CompactionPayload, error)
	StartFresh() (*core.FreshPayload, error)
	Send(ctx context.Context, prompt string) ([]core.AgentMessage, error)
	SendWithMsgID(ctx context.Context, prompt, msgID string) ([]core.AgentMessage, error)
	// SendWithMsgIDCustom is SendWithMsgID for a human message carrying benign
	// metadata (the session mentions receipt).
	SendWithMsgIDCustom(ctx context.Context, prompt, msgID string, custom map[string]any) ([]core.AgentMessage, error)
	SendWithCustom(ctx context.Context, prompt string, custom map[string]any) ([]core.AgentMessage, error)
	SendWithCustomAnnounced(ctx context.Context, prompt string, custom map[string]any) ([]core.AgentMessage, error)
	// Continue runs over the conversation as it is, appending no message.
	Continue(ctx context.Context) ([]core.AgentMessage, error)
	SendWithContent(ctx context.Context, content []core.Content) ([]core.AgentMessage, error)
	SendWithContentMsgID(ctx context.Context, content []core.Content, msgID string) ([]core.AgentMessage, error)
	// SendWithContentAnnounced is SendWithContentMsgID that also announces the
	// appended user message (core.AgentEventUserMessage) from the append point,
	// so the announcement can never race a concurrent history snapshot.
	SendWithContentAnnounced(ctx context.Context, content []core.Content, msgID string) ([]core.AgentMessage, error)
	// SendWithContentCustomAnnounced also keeps a producer's provenance
	// (custom) on the appended message.
	SendWithContentCustomAnnounced(ctx context.Context, content []core.Content, msgID string, custom map[string]any) ([]core.AgentMessage, error)
	AppendMessage(msg core.AgentMessage) error
	// AppendRecord appends a session_event record, also while running.
	AppendRecord(msg core.AgentMessage) error
	SetPermissionCheck(fn func(ctx context.Context, name string, args map[string]any) *core.ToolCallDecision) error
	LoadState(msgs []core.AgentMessage, compactionEpoch int) error

	// Queries
	Messages() []core.AgentMessage
	Model() core.Model
	SystemPrompt() string
	ThinkingLevel() string
	CompactAt() int
	CompactAtFloor() int
	MaxBudget() float64
	CompactionEpoch() int
	IsRunning() bool
	PendingSteers() []core.SteerItem
	QueueLen() int
	NativeDocBytesUndelivered() int64
	ReserveNativeDocBytes(n int64)
	ReleaseNativeDocBytes(n int64)
}

// ---------------------------------------------------------------------------
// SessionContext — per-session dependency aggregate
// ---------------------------------------------------------------------------

// SessionContext holds all session-scoped dependencies needed by handlers and
// the agent event bridge. Created once per session.
//
// Bus is per-session (not shared between sessions). The SessionID in events
// and commands is metadata for logging/serialization, not routing.
type SessionContext struct {
	SessionID  string
	SessionCtx context.Context // session lifetime context; cancelled on destroy
	Bus        EventBus
	Agent      AgentController
	State      *StateMachine    // may be nil for backward compat
	Approvals  *ApprovalManager // manages pending permissions/asks; may be nil
	Tree       *session.Tree    // session entry tree; may be nil during migration

	Goal              *goal.Goal              // may be nil
	TaskStore         *tasks.Scope            // may be nil
	Checkpoints       *checkpoint.Store       // may be nil
	SessionCheckpoint *sessioncheckpoint.Slot // ephemeral pre-compaction state
	PathPolicy        *tool.PathPolicy        // may be nil
	AskBridge         *askuser.Bridge         // may be nil
	PersistNow        func() error            // synchronous checkpoint-safe save

	// AnswerWorkOwed reports that an accepted answer to a question has not been
	// read by the model yet, so a run is still owed. Set by the serve layer,
	// which owns the answers' store; nil elsewhere.
	AnswerWorkOwed func() bool

	// SecretBroker holds the pending run_with_secret/browser_fill_secret
	// requests; nil when the frontend cannot answer them. Answers reach it
	// directly (never as a bus command), see secretaction.
	SecretBroker *secretaction.Broker

	ProviderFactory  func(core.Model) (core.Provider, error)
	BaseSystemPrompt string

	// DaybreakCatalog snapshots what the account's model catalog says about
	// Daybreak. nil behaves as a catalog that was never loaded.
	DaybreakCatalog func() core.DaybreakAvailability

	// ReloadPrompt re-reads the on-disk prompt inputs and rebuilds the base
	// system prompt. Set by the serve layer, which owns the tool registry and
	// the prompt builder; nil in tests and in the CLI. Returns the names of the
	// inputs that changed, empty when nothing did.
	ReloadPrompt func() []string
	// RegeneratePrompt rebuilds the base system prompt from everything current
	// (disk, date, last commit) after a manual compaction and Start fresh,
	// where the cache is lost anyway. Same owner and contract as ReloadPrompt;
	// when nil, ReloadPrompt is used.
	RegeneratePrompt func() []string
	// OnWakeAdmission runs after the run slot is reserved and before launchRun
	// for any turn not started by a human message (events, schedules, owner
	// messages, reports, job notifications, question answers, restart notices).
	OnWakeAdmission func()
	// BeforeFirstRun is a frontend-owned initialization gate. It runs inside the
	// first admitted run, before Agent.Send, so Stop can cancel the wait. A
	// canceled gate is retried by the next run.
	BeforeFirstRun     func(context.Context) error
	beforeFirstRunDone bool

	// goalPrevCompactAt is the CompactAt threshold captured when goal mode
	// started, restored when it ends. Written by EnterGoal before any goal run,
	// read by stopGoal afterward.
	goalPrevCompactAt int

	// goalPrevMaxBudget is the per-run MaxBudget captured when goal mode started.
	// The driver lowers the per-run budget to the remaining total each iteration
	// so the loop's cumulative cost can't exceed the configured budget; stopGoal
	// restores this value.
	goalPrevMaxBudget float64

	// cancelGoalVerify aborts an in-flight goal verification (evidence build +
	// verifier call). Set by RegisterHandlers; called on a new user run or when
	// the goal stops so stale checks don't run against fresh edits. May be nil.
	cancelGoalVerify func()

	// GateConfig is used to reconstruct a Gate when switching from yolo
	// to ask/auto. Preserves allow/deny patterns, rules, headless, etc.
	GateConfig permission.Config

	CWD        string // workspace directory for tools/verify
	AutoVerify bool   // run verify automatically after edit runs

	// SteerFilter returns false to suppress a steer event (e.g. subagent
	// completion text in serve). If nil, all steers are published.
	SteerFilter func(text string) bool

	// Observe, when set, sees every agent event synchronously on the emitting
	// goroutine, before it is published. It must be cheap and must not block.
	Observe func(core.AgentEvent)

	// Gate is swapped atomically by SetPermissionMode command.
	// The Gate object itself is immutable between swaps — only the pointer changes.
	gate atomic.Pointer[permission.Gate]

	// compacting is the authoritative "a compaction is in progress" flag, so a
	// reconnect snapshot can restore (or clear) the compacting spinner. It is
	// set true before publishing CompactionStarted and cleared before
	// publishing CompactionEnded (and defensively on run end/error), so the
	// snapshot boundary cut (subscribe → LastSeq → query) always observes a
	// value consistent with the events streamed after the cut.
	compacting atomic.Bool
	// bgCompaction is the latest background compaction state (by revision).
	bgCompaction atomic.Pointer[core.BackgroundCompactionState]
	// bgLifetime bounds background compactions; cancelled by Close.
	bgLifetime       context.Context
	bgLifetimeCancel context.CancelFunc

	// streamMu guards the authoritative in-flight state below: the streaming
	// aggregate AND the live tool-call registry. The agent appends an assistant
	// message to state only after the provider turn completes, so mid-stream the
	// partial text/thinking lives only in the deltas already sent. A reconnect
	// during generation would otherwise miss everything streamed before the cut
	// and render the reply "from the middle".
	// bridgeEvent maintains both serially (in the subscriber goroutine), holding
	// streamMu across the mutation and the derived publish so
	// SnapshotInFlightWithCut can pair them with the sequence cut for the
	// reconnect snapshot.
	streamMu                   sync.Mutex
	streamText                 []byte
	streamThinking             []byte
	streamMsgID                string
	providerExecution          core.ProviderExecution
	subagentProviderExecutions map[string]core.ProviderExecution

	// liveTools is the registry of the turn's tool calls whose results are not
	// in history yet: the model is still streaming their arguments, they are
	// executing, or they ended while a sibling in their batch still runs. Such a call may not be represented in the history a
	// reconnect snapshot is rebuilt from — it is written there only when its
	// assistant message closes, and its result only when the tool ends — so
	// without this the client re-renders a live row it can't name ("Calling")
	// or loses it entirely. It also carries the phase and the start anchor,
	// which history never holds, so a restored row resumes its timer. Kept in creation order (the order the rows render in); the
	// cardinality is a turn's concurrent tool calls, so linear scans are the
	// cheapest correct thing here.
	liveTools []LiveToolCall

	// treeSyncer is set by RegisterTreeSyncer; nil in tests that don't register
	// one. GetDisplayMessages uses it to append the in-flight turn (agent
	// messages not yet synced to the tree) so a mid-run reconnect snapshot is
	// complete.
	treeSyncer *TreeSyncer

	// historyMu protects the legacy no-TreeSyncer history path. TreeSyncer has
	// its own mutex because it also protects its sync baseline.
	historyMu sync.RWMutex

	// persistMu serializes every save of this session (the reactor, Flush and
	// the compaction commit) together with the snapshot it writes, so a save
	// can never write a state older than one already durable. Lock order:
	// persistMu, then TreeSyncer.mu.
	persistMu sync.Mutex
	// unreconciled is set when a compaction could not be saved. Until a human
	// attempt has re-saved the session's authoritative state, nothing may
	// start a run on its own (queue pump, notifications, goal, auto-verify).
	unreconciled atomic.Bool
	// trimsRecorded counts the trims TreeSyncer has recorded. A compaction
	// commit waits until it covers every trim the agent emitted before it: a
	// trim's originals must be in the tree before the commit stages the
	// trimmed conversation.
	trimsRecorded seqCounter

	// RunGenAtomic is the current run generation, readable without locks.
	// Stamped on agent-lifecycle events by the bridge. Written by startRun
	// (under runMu), read atomically by the bridge.
	RunGenAtomic atomic.Uint64
	// runStartedAnchor is written synchronously with reserving a run, before
	// RunStarted is published. The immutable pair lets a finishing generation
	// clear only its own anchor without racing a newly reserved run.
	runStartedAnchor atomic.Pointer[runStartAnchor]

	// sessionCost accumulates the session's USD spend (main run cost from
	// RunEnded plus each subagent's cost from SubagentEnded). Seeded from the
	// saved session metadata, persisted with it, and reset to 0 on clear.
	// Guarded by costMu.
	costMu      sync.Mutex
	sessionCost float64

	// runTokens tracks the current run's logical traffic. runTokenBaseline is
	// the first message belonging to that run in Agent.Messages; the totals
	// exclude resent context and provider cache usage. Guarded by runTokenMu.
	runTokenMu       sync.Mutex
	runTokenBaseline int
	runTokensUp      int
	runTokensDown    int
	runTokensGen     uint64

	// Run context management — used by SendPrompt handler.
	// Protected by runMu.
	// abortMu serializes AbortRun against commands that can enqueue a steer or
	// claim a new run. Without it, a late enqueue can be cleared by abort cleanup
	// without ever being returned to the client that needs to recall it.
	abortMu    sync.Mutex
	runMu      sync.Mutex
	runCtx     context.Context         // active run context; nil when idle
	runCancel  context.CancelCauseFunc // cancels the current run context; nil when idle
	runGen     uint64                  // incremented each run; used to avoid clearing a newer run's cancel
	runStatsMu sync.Mutex
	runStats   runStats
	// Manual verification occupies the state without an agent run. Guarded by
	// abortMu so Stop cannot mistake its admission or tail for an orphan.
	manualVerifyRunning bool

	// Background work that can outlive a foreground RunEnded. Headless callers
	// use it to wait for the complete autonomous chain, not merely the first
	// maker turn.
	quiescenceMu      sync.Mutex
	autoVerifyRunning int
	goalVerifyRunning int
	activeSubagents   map[string]struct{}
	activeBashJobs    map[string]struct{}

	// pendingRunOrigin is the provenance the next launched run will carry. It
	// is written between claiming the run slot and launching it, both under
	// abortMu, and taken (cleared) by the launch — so it can never be read by
	// a later, unrelated run.
	pendingRunOriginMu sync.Mutex
	pendingRunOrigin   RunOrigin

	// settleWake is closed-and-replaced every time a run reaches its terminal
	// barrier (RunEnded published AND the generation released). Waiters grab
	// the channel before they test the condition, so a settle that lands in
	// between still wakes them.
	settleMu   sync.Mutex
	settleWake chan struct{}

	// admittedGens holds every run generation that has been reserved and whose
	// terminal RunEnded has not been published yet.
	//
	// It is a set rather than a single anchor because generations can overlap:
	// a queued steer's run can be admitted while the previous one is still
	// finishing, and the UI start anchor deliberately tracks only the newest.
	// A shutdown that asked "is anything still in flight" off that anchor would
	// be told no while an older generation had yet to publish its outcome.
	admittedMu   sync.Mutex
	admittedGens map[uint64]struct{}

	// runAdmissionClosed is set by close admission while State's lock is held.
	// A run that was already checking the flag must check it again after its
	// idle → running transition, so it cannot launch into a runtime that close
	// has accepted for teardown.
	runAdmissionClosed atomic.Bool

	// Queue pump coalescing. The pump drains the agent's unified queue rail at
	// each idle point (RunEnded / CompactionEnded), executing barrier commands
	// and starting runs for trailing steers. Two idle signals arrive on two
	// subscriber goroutines, and a barrier the pump executes can itself emit an
	// idle signal, so pumps must never overlap: pumpActive serializes them and
	// pumpRerun coalesces a request that arrives while a pump is running into
	// one more loop, instead of spawning a concurrent pump.
	pumpMu     sync.Mutex
	pumpActive bool
	pumpRerun  bool

	// msgIDMu guards reserveMsgID: it makes "is this ID free?" atomic with
	// "this ID is now taken", closing the window between a caller's uniqueness
	// check and the append that makes the ID visible in history. See
	// reserveMsgID.
	msgIDMu       sync.Mutex
	reservedMsgID map[string]struct{}
}

// reserveMsgID returns the message ID a send must land under, claiming it for
// this session. A client-supplied ID is honored only when it is well-formed to
// the caller AND neither already in history nor already claimed; otherwise a
// fresh one is minted.
//
// Checking history alone is not enough: the append happens asynchronously in
// the run goroutine, so two concurrent sends carrying the same ID would both
// see it free and both persist under it — deduped live, doubled after a reload.
// Holding msgIDMu across check-and-claim is what makes the identity unique.
//
// The guarantee: an accepted ID is unique against everything in the session
// tree at acceptance time (all branches, not just the current one) plus the
// in-flight claims — sends already accepted whose message has not been appended
// yet. An ID whose message no longer exists anywhere in the tree may be reused
// harmlessly: there is no message left for a client to confuse it with, which
// is the only real threat (the SPA dedups by ID against messages it holds).
// That is why claims are transitory — taken here, dropped once the message is
// in the tree (releaseMsgID from the append announcement) or once the send is
// known never to have started. The map therefore holds only in-flight sends,
// and after a restart nothing needs rebuilding: the tree already is the truth.
// awaitingAnswer reports that the session waits on a question: one is open, or
// an answer was accepted and its run has not happened yet. Automatic loops
// (goal) yield until the answer's event wakes the session.
func (sctx *SessionContext) awaitingAnswer() bool {
	if sctx.Approvals != nil && sctx.Approvals.HasOpenAsync() {
		return true
	}
	return sctx.AnswerWorkOwed != nil && sctx.AnswerWorkOwed()
}

func (sctx *SessionContext) reserveMsgID(msgID string) string {
	sctx.msgIDMu.Lock()
	defer sctx.msgIDMu.Unlock()
	if sctx.reservedMsgID == nil {
		sctx.reservedMsgID = make(map[string]struct{})
	}
	if msgID != "" {
		_, claimed := sctx.reservedMsgID[msgID]
		if !claimed && !sctx.msgIDInHistory(msgID) {
			sctx.reservedMsgID[msgID] = struct{}{}
			return msgID
		}
	}
	// Minted IDs are random, so a collision here would mean a repeat of
	// core.NewMsgID; claim it anyway to keep the map the single authority.
	fresh := core.NewMsgID()
	sctx.reservedMsgID[fresh] = struct{}{}
	return fresh
}

// alreadyAccepted reports whether a message sent Once was already taken under
// this ID. Callers hold abortMu, as every Once admission does, so two sends of
// the same message cannot both read it as free.
func (sctx *SessionContext) alreadyAccepted(once bool, msgID string) bool {
	return once && msgID != "" && (sctx.msgIDReserved(msgID) || sctx.msgIDInHistory(msgID))
}

// steerOnce queues an item, claiming its MsgID when it is sent Once. The claim
// covers the queue and the gap until the message is in the history, where the
// Steered event drops it. An item withdrawn from the queue keeps its claim: a
// late retry must not bring back what the user took out.
func (sctx *SessionContext) steerOnce(once bool, item core.SteerItem) error {
	if !once || item.MsgID == "" {
		return trySteer(sctx.Agent, item)
	}
	sctx.reserveMsgID(item.MsgID)
	if err := trySteer(sctx.Agent, item); err != nil {
		sctx.releaseMsgID(item.MsgID)
		return err
	}
	return nil
}

// releaseMsgID drops a claim taken by reserveMsgID. Called both when the send
// never reached history (rejected before the run started) and when its message
// did land there: from then on the history itself, not the claim, is what makes
// the ID taken, so keeping the claim would only grow the map forever.
func (sctx *SessionContext) releaseMsgID(msgID string) {
	if msgID == "" {
		return
	}
	sctx.msgIDMu.Lock()
	delete(sctx.reservedMsgID, msgID)
	sctx.msgIDMu.Unlock()
}

// reservedMsgIDCount reports how many claims are currently held. Only in-flight
// sends should be counted: tests assert the map stays bounded instead of
// growing for the life of the session.
func (sctx *SessionContext) reservedMsgIDCount() int {
	sctx.msgIDMu.Lock()
	defer sctx.msgIDMu.Unlock()
	return len(sctx.reservedMsgID)
}

// msgIDReserved reports whether an ID was already claimed by an accepted send.
// Backs the MsgIDInUse query, so a caller probing uniqueness before it reaches
// the send path already sees claims whose message is not in history yet.
func (sctx *SessionContext) msgIDReserved(msgID string) bool {
	sctx.msgIDMu.Lock()
	defer sctx.msgIDMu.Unlock()
	_, ok := sctx.reservedMsgID[msgID]
	return ok
}

// msgIDInHistory reports whether a message with this ID exists anywhere in the
// session: any branch of the tree plus the in-flight turn not synced yet. The
// current branch's projection is not enough — a message the user branched away
// from still exists and is one /branch away from being on screen again.
func (sctx *SessionContext) msgIDInHistory(msgID string) bool {
	if msgID == "" {
		return false
	}
	if sctx.treeSyncer != nil {
		return sctx.treeSyncer.HasMsgID(msgID)
	}
	if sctx.Tree != nil {
		if sctx.Tree.HasMsgID(msgID) {
			return true
		}
	}
	for _, m := range sctx.Agent.Messages() {
		if m.MsgID == msgID {
			return true
		}
	}
	return false
}

type runStats struct {
	gen       uint64
	finalText string
	hadEdits  bool
	costUSD   float64
	// settled is set once RunEnded's figures were taken: later spend of this
	// run can no longer ride on RunEnded.
	settled bool
}

func (sctx *SessionContext) beginAutoVerify() {
	sctx.quiescenceMu.Lock()
	sctx.autoVerifyRunning++
	sctx.quiescenceMu.Unlock()
}

func (sctx *SessionContext) endAutoVerify() {
	sctx.quiescenceMu.Lock()
	if sctx.autoVerifyRunning > 0 {
		sctx.autoVerifyRunning--
	}
	sctx.quiescenceMu.Unlock()
}

func (sctx *SessionContext) beginGoalVerify() {
	sctx.quiescenceMu.Lock()
	sctx.goalVerifyRunning++
	sctx.quiescenceMu.Unlock()
}

func (sctx *SessionContext) endGoalVerify() {
	sctx.quiescenceMu.Lock()
	if sctx.goalVerifyRunning > 0 {
		sctx.goalVerifyRunning--
	}
	sctx.quiescenceMu.Unlock()
}

func (sctx *SessionContext) trackBackgroundEvent(event any) {
	sctx.quiescenceMu.Lock()
	defer sctx.quiescenceMu.Unlock()
	if sctx.activeSubagents == nil {
		sctx.activeSubagents = make(map[string]struct{})
		sctx.activeBashJobs = make(map[string]struct{})
	}
	switch e := event.(type) {
	case SubagentStarted:
		sctx.activeSubagents[e.JobID] = struct{}{}
	case SubagentEnded:
		delete(sctx.activeSubagents, e.JobID)
	case BashJobStarted:
		sctx.activeBashJobs[e.JobID] = struct{}{}
	case BashJobSettled:
		delete(sctx.activeBashJobs, e.JobID)
	}
}

// backgroundCompactionPending reports a background summary that can still
// save and adopt (running, held at hard or accepted). Read from the Agent, not
// from the event mirror, which lags the real state. Deliberately not part of
// hasBackgroundWork: a user prompt is not refused because of it.
func (sctx *SessionContext) backgroundCompactionPending() bool {
	bg, ok := sctx.Agent.(interface {
		BackgroundCompaction() core.BackgroundCompactionState
	})
	return ok && bg.BackgroundCompaction().Active
}

// quiescenceBlocked is the outstanding work an autonomous completion or a
// teardown must wait for.
func (sctx *SessionContext) quiescenceBlocked() bool {
	return sctx.hasBackgroundWork() || sctx.backgroundCompactionPending()
}

func (sctx *SessionContext) hasBackgroundWork() bool {
	sctx.quiescenceMu.Lock()
	defer sctx.quiescenceMu.Unlock()
	return sctx.autoVerifyRunning > 0 || sctx.goalVerifyRunning > 0 || len(sctx.activeSubagents) > 0 || len(sctx.activeBashJobs) > 0
}

// BackgroundWork is the count of outstanding autonomous work, taken under the
// same lock and from the same sources as hasBackgroundWork so the two can
// never disagree. A caller that gives up waiting for quiescence reports this
// number, which is the difference between "it finished" and "it finished the
// part it could".
func (sctx *SessionContext) BackgroundWork() int {
	sctx.quiescenceMu.Lock()
	defer sctx.quiescenceMu.Unlock()
	n := sctx.autoVerifyRunning + sctx.goalVerifyRunning + len(sctx.activeSubagents) + len(sctx.activeBashJobs)
	if sctx.backgroundCompactionPending() {
		n++
	}
	return n
}

// BackgroundJobs counts only the live async subagents and background bash jobs
// (not verifiers or compaction): the jobs a user would name when asked what a
// session still has running after its turn ended.
func (sctx *SessionContext) BackgroundJobs() int {
	sctx.quiescenceMu.Lock()
	defer sctx.quiescenceMu.Unlock()
	return len(sctx.activeSubagents) + len(sctx.activeBashJobs)
}

// setPendingRunOrigin records the provenance of the run that is about to be
// launched. Callers hold abortMu across this and the launch.
func (sctx *SessionContext) setPendingRunOrigin(origin RunOrigin) {
	sctx.pendingRunOriginMu.Lock()
	sctx.pendingRunOrigin = origin
	sctx.pendingRunOriginMu.Unlock()
}

// takePendingRunOrigin consumes the pending provenance, leaving the unknown
// zero value behind so a run launched without one cannot inherit it.
func (sctx *SessionContext) takePendingRunOrigin() RunOrigin {
	sctx.pendingRunOriginMu.Lock()
	defer sctx.pendingRunOriginMu.Unlock()
	origin := sctx.pendingRunOrigin
	sctx.pendingRunOrigin = RunOrigin{}
	return origin
}

// settleBarrier returns the channel that closes at the next terminal barrier.
// Take it BEFORE testing the settled condition: that ordering is what makes a
// settle landing in between a wake-up rather than a missed one.
func (sctx *SessionContext) settleBarrier() <-chan struct{} {
	sctx.settleMu.Lock()
	defer sctx.settleMu.Unlock()
	if sctx.settleWake == nil {
		sctx.settleWake = make(chan struct{})
	}
	return sctx.settleWake
}

// notifySettled releases everyone waiting on the current barrier. Called after
// RunEnded has been published AND the run's start anchor cleared, in both the
// normal and the panic path, so a waiter that wakes sees a fully terminal run.
func (sctx *SessionContext) notifySettled() {
	sctx.settleMu.Lock()
	wake := sctx.settleWake
	sctx.settleWake = make(chan struct{})
	sctx.settleMu.Unlock()
	if wake != nil {
		close(wake)
	}
}

// runInFlight reports whether any admitted run generation has not published
// its terminal RunEnded yet. Overlapping generations all count: the session is
// terminal only when every one of them has been released.
func (sctx *SessionContext) runInFlight() bool {
	sctx.admittedMu.Lock()
	defer sctx.admittedMu.Unlock()
	return len(sctx.admittedGens) > 0
}

// markRunAdmitted records a generation as in flight. Called synchronously with
// reserving it, before RunStarted is published, so there is no window in which
// a run exists and nothing knows about it.
func (sctx *SessionContext) markRunAdmitted(gen uint64) {
	sctx.admittedMu.Lock()
	defer sctx.admittedMu.Unlock()
	if sctx.admittedGens == nil {
		sctx.admittedGens = make(map[uint64]struct{})
	}
	sctx.admittedGens[gen] = struct{}{}
}

// releaseRunAdmitted retires a generation once its RunEnded is on the bus.
func (sctx *SessionContext) releaseRunAdmitted(gen uint64) {
	sctx.admittedMu.Lock()
	defer sctx.admittedMu.Unlock()
	delete(sctx.admittedGens, gen)
}

// GoalVerifying reports whether a goal verifier is currently running, so a
// reconnect snapshot can restore the "verifying…" indicator.
func (sctx *SessionContext) GoalVerifying() bool {
	sctx.quiescenceMu.Lock()
	defer sctx.quiescenceMu.Unlock()
	return sctx.goalVerifyRunning > 0
}

// AutoVerifying reports whether an auto-verify is currently running, so a
// reconnect snapshot can restore the authoritative indicator state.
func (sctx *SessionContext) AutoVerifying() bool {
	sctx.quiescenceMu.Lock()
	defer sctx.quiescenceMu.Unlock()
	return sctx.autoVerifyRunning > 0
}

// Compacting reports whether a compaction is currently in progress, so a
// reconnect snapshot can restore (or clear) the compacting spinner.
func (sctx *SessionContext) Compacting() bool {
	return sctx.compacting.Load()
}

// setCompacting sets the authoritative compacting flag. It must be called
// BEFORE publishing the corresponding CompactionStarted/CompactionEnded event
// so a concurrent snapshot cut observes a value consistent with the streamed
// events.
func (sctx *SessionContext) setCompacting(v bool) {
	sctx.compacting.Store(v)
}

// BackgroundCompaction returns the latest background compaction state.
func (sctx *SessionContext) BackgroundCompaction() core.BackgroundCompactionState {
	if s := sctx.bgCompaction.Load(); s != nil {
		return *s
	}
	return core.BackgroundCompactionState{}
}

// setBackgroundCompaction records s unless a newer revision is already
// recorded. Reports whether s was recorded.
func (sctx *SessionContext) setBackgroundCompaction(s core.BackgroundCompactionState) bool {
	for {
		cur := sctx.bgCompaction.Load()
		if cur != nil && cur.Revision >= s.Revision {
			return false
		}
		if sctx.bgCompaction.CompareAndSwap(cur, &s) {
			return true
		}
	}
}

// StreamingAggregate returns the in-flight partial assistant text/thinking and
// the current message ID, for a reconnect snapshot during generation. Empty
// strings mean nothing is streaming right now.
func (sctx *SessionContext) StreamingAggregate() (text, thinking, msgID string) {
	sctx.streamMu.Lock()
	defer sctx.streamMu.Unlock()
	return string(sctx.streamText), string(sctx.streamThinking), sctx.streamMsgID
}

// displayMessages returns the full display history: the tree's branch composed
// with the in-flight turn when a TreeSyncer is present. Falls back to the
// tree/agent when no syncer is registered. It is the one projection both
// GetDisplayMessages and GetCacheUsage read, so the cache ratio can never be
// measured over a different conversation than the one on screen.
func (sctx *SessionContext) displayMessages() []core.AgentMessage {
	if sctx.treeSyncer != nil {
		return sctx.treeSyncer.DisplayMessages()
	}
	sctx.historyMu.RLock()
	defer sctx.historyMu.RUnlock()
	if sctx.Tree != nil {
		if msgs := sctx.Tree.AllMessages(); len(msgs) > 0 {
			return msgs
		}
	}
	return sctx.Agent.Messages()
}

// cacheUsage is core.SummarizeCacheUsage over displayMessages. With a
// TreeSyncer it aggregates in place instead of materialising the transcript.
func (sctx *SessionContext) cacheUsage() core.CacheUsageSummary {
	if sctx.treeSyncer != nil {
		return sctx.treeSyncer.CacheUsage()
	}
	return core.SummarizeCacheUsage(sctx.displayMessages())
}

// VisitTranscript calls fn with every original message of the session's
// active branch, boundaries and the in-flight turn included, in order. It is
// the read path of the history tool: fn must not retain the pointer.
func (sctx *SessionContext) VisitTranscript(fn func(*core.AgentMessage)) {
	if sctx.treeSyncer != nil {
		sctx.treeSyncer.VisitTranscript(fn)
		return
	}
	sctx.historyMu.RLock()
	defer sctx.historyMu.RUnlock()
	if sctx.Tree != nil && sctx.Tree.Len() > 0 {
		sctx.Tree.VisitTranscript(fn)
		return
	}
	msgs := sctx.Agent.Messages()
	for i := range msgs {
		fn(&msgs[i])
	}
}

// SnapshotTranscriptPath returns the active transcript branch, including a
// visible in-flight turn when a TreeSyncer is present. It is a snapshot only:
// it never mutates the tree or the sync baseline.
func (sctx *SessionContext) SnapshotTranscriptPath() []session.Entry {
	if sctx == nil || sctx.Tree == nil {
		return nil
	}
	if sctx.treeSyncer != nil {
		return sctx.treeSyncer.SnapshotPath()
	}

	path := sctx.Tree.Path()
	entries := make([]session.Entry, len(path))
	for i, entry := range path {
		entries[i] = session.DeepCopyEntry(entry)
	}
	return entries
}

// SnapshotInFlightWithCut atomically captures the in-flight streaming aggregate
// AND the live tool-call registry together with the current bus sequence, all
// under streamMu. bridgeEvent holds streamMu across the mutation AND the derived
// Bus.Publish, so this pairing gives a total order for state that is not
// idempotent under replay: a streamed delta is either already folded into the
// returned text AND at/below the returned cut, or absent AND published above it
// — never both. Without this atomicity a delta could be seeded into the
// reconnect snapshot and ALSO replayed live (seq > cut), double-rendering the
// partial reply.
//
// The tool registry rides the same gate for the same reason: a client dedups a
// restored row by tool_call_id, but the pair (snapshot, replayed events) must
// still be consistent — a call must not be *absent* from the snapshot while its
// only announcing events (tool_call_start / tool_start) sit at/below the cut and
// are therefore never replayed, which would resurrect the nameless "Calling"
// row this registry exists to kill.
func (sctx *SessionContext) SnapshotInFlightWithCut() (StreamingAggregate, []LiveToolCall, uint64) {
	sctx.streamMu.Lock()
	defer sctx.streamMu.Unlock()
	aggregate := StreamingAggregate{
		ProviderExecution: sctx.providerExecution,
		Text:              string(sctx.streamText),
		Thinking:          string(sctx.streamThinking),
		MsgID:             sctx.streamMsgID,
	}
	if len(sctx.subagentProviderExecutions) > 0 {
		aggregate.SubagentProviderExecutions = make(map[string]core.ProviderExecution, len(sctx.subagentProviderExecutions))
		for jobID, state := range sctx.subagentProviderExecutions {
			aggregate.SubagentProviderExecutions[jobID] = state
		}
	}
	liveTools := sctx.liveToolsSnapshotLocked()
	cut := sctx.Bus.CaptureSeq()
	return aggregate, liveTools, cut
}

// A child's provider projection shares the root socket's publication cut;
// reading the child agent after that cut can skip or replay the wrong epoch.
func (sctx *SessionContext) PublishSubagentEvent(event SubagentEvent) {
	if state, ok := event.Inner.(ProviderExecutionChanged); ok {
		sctx.streamMu.Lock()
		defer sctx.streamMu.Unlock()
		if sctx.subagentProviderExecutions == nil {
			sctx.subagentProviderExecutions = make(map[string]core.ProviderExecution)
		}
		sctx.subagentProviderExecutions[event.JobID] = state.State
	}
	sctx.Bus.Publish(event)
}

func (sctx *SessionContext) PublishSubagentEnded(event SubagentEnded) {
	sctx.streamMu.Lock()
	defer sctx.streamMu.Unlock()
	delete(sctx.subagentProviderExecutions, event.JobID)
	sctx.Bus.Publish(event)
}

// LiveTools returns the tool calls currently generating arguments or executing.
func (sctx *SessionContext) LiveTools() []LiveToolCall {
	sctx.streamMu.Lock()
	defer sctx.streamMu.Unlock()
	return sctx.liveToolsSnapshotLocked()
}

// liveToolsSnapshotLocked copies the registry slice so the caller can serialize
// it after releasing streamMu without racing the bridge goroutine's next
// mutation. The entries' args maps need no copy here: they were already deep-
// copied on the way in (see liveToolDelta) and are never mutated in place.
// Caller must hold streamMu.
func (sctx *SessionContext) liveToolsSnapshotLocked() []LiveToolCall {
	if len(sctx.liveTools) == 0 {
		return nil
	}
	out := make([]LiveToolCall, len(sctx.liveTools))
	copy(out, sctx.liveTools)
	return out
}

// liveToolsMax bounds the registry. A turn's concurrent tool calls are already
// capped by maxToolCallsPerTurn, so this is a belt-and-braces limit against a
// pathological provider: the registry must never become an unbounded per-session
// leak just because some call never reported an end.
const liveToolsMax = 64

// upsertLiveToolLocked records (or advances) a tool call in the live registry.
// The same call is announced twice — once when the model starts streaming its
// arguments, once when execution begins — so this is idempotent by ToolCallID
// and only ever moves a row forward: name/args are refined as they become known,
// and StartedAt is preserved from the first sighting so a reconnected client
// resumes the elapsed timer instead of restarting it. Caller must hold streamMu.
func (sctx *SessionContext) upsertLiveToolLocked(call LiveToolCall) {
	for i := range sctx.liveTools {
		if sctx.liveTools[i].ToolCallID != call.ToolCallID {
			continue
		}
		if call.ToolName != "" {
			sctx.liveTools[i].ToolName = call.ToolName
		}
		if call.Args != nil {
			sctx.liveTools[i].Args = call.Args
		}
		if call.Phase == LiveToolPhaseRunning {
			sctx.liveTools[i].Phase = call.Phase
		}
		return
	}
	// Evict the oldest rather than refusing the newest: what a client most
	// needs to see is what is happening now.
	if len(sctx.liveTools) >= liveToolsMax {
		sctx.liveTools = append(sctx.liveTools[:0], sctx.liveTools[len(sctx.liveTools)-liveToolsMax+1:]...)
	}
	call.StartedAt = time.Now()
	sctx.liveTools = append(sctx.liveTools, call)
}

// resultText joins the text content of a tool result.
func resultText(r *core.Result) string {
	if r == nil {
		return ""
	}
	var text string
	for _, c := range r.Content {
		if c.Type == "text" {
			text += c.Text
		}
	}
	return text
}

// endLiveToolLocked records a finished tool call's terminal phase and result. The row
// stays until the turn ends, because its result reaches history only when the
// whole batch is collected. Caller must hold streamMu.
func (sctx *SessionContext) endLiveToolLocked(call LiveToolCall) {
	for i := range sctx.liveTools {
		if sctx.liveTools[i].ToolCallID == call.ToolCallID {
			sctx.liveTools[i].Phase = call.Phase
			sctx.liveTools[i].Result = call.Result
			sctx.liveTools[i].AskResponder = call.AskResponder
			sctx.liveTools[i].OpenQuestionID = call.OpenQuestionID
			sctx.liveTools[i].Images = call.Images
			sctx.liveTools[i].PatchFiles = call.PatchFiles
			sctx.liveTools[i].CallRequest = call.CallRequest
			sctx.liveTools[i].Reaction = call.Reaction
			return
		}
	}
}

// resetLiveToolsLocked clears the whole registry at a boundary where nothing can
// still be in flight (turn end, run end, run error). This is the safety net that
// makes cleanup unconditional: a call whose end event never arrives — cancelled
// context, aborted run, a capped response whose tool calls were never executed —
// would otherwise leave a phantom live row on every future reconnect. Caller
// must hold streamMu.
func (sctx *SessionContext) resetLiveToolsLocked() {
	sctx.liveTools = nil
}

// The mutators below assume the caller already holds streamMu (bridgeEvent holds
// it across the aggregate update and the derived publish); they never lock.

// resetStreamingLocked clears the streaming aggregate. Called when a message
// completes (its text is now a real message in state) and defensively on
// turn/run end. Caller must hold streamMu.
func (sctx *SessionContext) resetStreamingLocked() {
	sctx.streamText = nil
	sctx.streamThinking = nil
	sctx.streamMsgID = ""
}

// setStreamMsgIDLocked records the ID of the assistant message currently
// streaming, resetting the accumulated deltas for the new message. Caller must
// hold streamMu.
func (sctx *SessionContext) setStreamMsgIDLocked(id string) {
	sctx.streamText = nil
	sctx.streamThinking = nil
	sctx.streamMsgID = id
}

// appendStreamTextLocked accumulates a streamed text delta. Caller must hold
// streamMu.
func (sctx *SessionContext) appendStreamTextLocked(delta string) {
	sctx.streamText = append(sctx.streamText, delta...)
}

// appendStreamThinkingLocked accumulates a streamed thinking delta. Caller must
// hold streamMu.
func (sctx *SessionContext) appendStreamThinkingLocked(delta string) {
	sctx.streamThinking = append(sctx.streamThinking, delta...)
}

// GetGate returns the current permission gate (may be nil for yolo mode).
func (sctx *SessionContext) GetGate() *permission.Gate {
	return sctx.gate.Load()
}

// addSessionCost adds delta to the accumulated session cost and returns the new
// total. Publishing SessionCostUpdated is left to the caller so the event can
// carry the triggering run's delta.
func (sctx *SessionContext) addSessionCost(delta float64) float64 {
	sctx.costMu.Lock()
	defer sctx.costMu.Unlock()
	sctx.sessionCost += delta
	return sctx.sessionCost
}

// resetSessionCost clears the accumulated session cost and publishes a
// SessionCostUpdated with a zero total. Called when the conversation context is
// reset (clear / clean-context plan execution / session load).
func (sctx *SessionContext) resetSessionCost() {
	sctx.clearSessionCost()
	sctx.Bus.Publish(SessionCostUpdated{SessionID: sctx.SessionID, TotalUSD: 0, RunUSD: 0})
}

// clearSessionCost resets the total without publishing an event.
func (sctx *SessionContext) clearSessionCost() {
	sctx.costMu.Lock()
	sctx.sessionCost = 0
	sctx.costMu.Unlock()
}

// sessionCostTotal returns the current accumulated session cost.
func (sctx *SessionContext) sessionCostTotal() float64 {
	sctx.costMu.Lock()
	defer sctx.costMu.Unlock()
	return sctx.sessionCost
}

// SetGate atomically replaces the permission gate.
func (sctx *SessionContext) SetGate(g *permission.Gate) {
	sctx.gate.Store(g)
}

// newRunContext creates a per-run context derived from SessionCtx.
// Returns the context and a generation token. Caller must hold runMu.
func (sctx *SessionContext) newRunContext() (context.Context, uint64) {
	ctx, cancel := context.WithCancelCause(sctx.SessionCtx)
	sctx.runCtx = ctx
	sctx.runCancel = cancel
	sctx.runGen++
	ctx = context.WithValue(ctx, runGenKey{}, sctx.runGen)
	if sctx.Goal != nil {
		if act := sctx.Goal.Activation(); act != 0 {
			ctx = context.WithValue(ctx, goalActivationKey{}, act)
			sctx.capRunAtGoalRemaining()
		}
	}
	sctx.RunGenAtomic.Store(sctx.runGen)
	sctx.runStartedAnchor.Store(&runStartAnchor{gen: sctx.runGen, at: time.Now()})
	// Admit the generation in the same critical section that mints it. The
	// anchor above is the UI's, and a newer run overwrites it; this set is the
	// terminal barrier's, and every generation stays in it until its own
	// RunEnded is published.
	sctx.markRunAdmitted(sctx.runGen)
	sctx.runStatsMu.Lock()
	sctx.runStats = runStats{gen: sctx.runGen}
	sctx.runStatsMu.Unlock()
	return ctx, sctx.runGen
}

// capRunAtGoalRemaining limits a run that starts under an active goal to what
// the goal has left at that moment, whoever launched it: the driver's next
// iteration, or a user prompt while the goal is paused or verifying. Spend that
// lands later (a late summary, an earlier run's async child) does not narrow
// it; the goal stops at its next RunEnded instead.
func (sctx *SessionContext) capRunAtGoalRemaining() {
	total := sctx.Goal.Info().TotalBudget
	if total <= 0 {
		return
	}
	// 0 would mean unlimited: an exhausted goal stops the run at its first
	// checkpoint instead.
	remaining := max(total-sctx.Goal.Spent(), math.SmallestNonzeroFloat64)
	if err := sctx.Agent.SetMaxBudget(remaining); err != nil {
		slog.Warn("goal budget cap", "session", sctx.SessionID, "error", err)
	}
}

// RunStartedAt returns the authoritative start anchor for the current run.
// It is zero once that generation has settled.
func (sctx *SessionContext) RunStartedAt() time.Time {
	anchor := sctx.runStartedAnchor.Load()
	if anchor == nil {
		return time.Time{}
	}
	return anchor.at
}

func (sctx *SessionContext) clearRunStartedAt(gen uint64) {
	for {
		anchor := sctx.runStartedAnchor.Load()
		if anchor == nil || anchor.gen != gen {
			return
		}
		if sctx.runStartedAnchor.CompareAndSwap(anchor, nil) {
			return
		}
	}
}

type runStartAnchor struct {
	gen uint64
	at  time.Time
}

func (sctx *SessionContext) addRunEvent(gen uint64, e core.AgentEvent) {
	if e.Type != core.AgentEventEnd && e.Type != core.AgentEventMessageEnd && e.Type != core.AgentEventToolExecEnd && e.Type != core.AgentEventCompactionEnd {
		return
	}
	sctx.runStatsMu.Lock()
	defer sctx.runStatsMu.Unlock()
	if sctx.runStats.gen != gen {
		return
	}
	switch e.Type {
	case core.AgentEventEnd:
		// A cancelled stream can leave a partial assistant message without a
		// MessageEnd. AgentEventEnd carries the final state in emitter order,
		// so it is a safe fallback without relying on a mutable history offset.
		if sctx.runStats.finalText == "" {
			sctx.runStats.finalText = extractFinalAssistantText(e.Messages)
		}
	case core.AgentEventMessageEnd:
		if e.Message.Role == "assistant" {
			sctx.runStats.finalText = messageText(e.Message)
			// Charged at the rates of the model that served this request,
			// which the event carries: the session's model may have changed
			// since. No rates (an unpriced model) means no charge.
			if e.Pricing != nil && e.Message.Usage != nil {
				sctx.runStats.costUSD += e.Pricing.Cost(*e.Message.Usage)
			}
		}
	case core.AgentEventToolExecEnd:
		if !e.IsError && !e.Rejected && (e.ToolName == "edit" || e.ToolName == "write" || e.ToolName == "multiedit" || e.ToolName == "apply_patch") {
			sctx.runStats.hadEdits = true
		}
	case core.AgentEventCompactionEnd:
		if e.Compaction != nil && e.Compaction.Usage != nil && e.Compaction.Pricing != nil {
			sctx.runStats.costUSD += e.Compaction.Pricing.Cost(*e.Compaction.Usage)
		}
	}
}

// addInternalRunUsage records a provider call made by session machinery rather
// than the agent loop (currently /handoff) in the active run's accounting.
func (sctx *SessionContext) addInternalRunUsage(usage *core.Usage, pricing *core.Pricing) (gen uint64, up, down int) {
	if usage == nil {
		return
	}
	gen = sctx.RunGenAtomic.Load()
	sctx.runStatsMu.Lock()
	if sctx.runStats.gen == gen && pricing != nil {
		sctx.runStats.costUSD += pricing.Cost(*usage)
	}
	sctx.runStatsMu.Unlock()

	sctx.runTokenMu.Lock()
	if sctx.runTokensGen == gen {
		sctx.runTokensUp += usage.Input
		sctx.runTokensDown += usage.Output
		up, down = sctx.runTokensUp, sctx.runTokensDown
	}
	sctx.runTokenMu.Unlock()
	return gen, up, down
}

func (sctx *SessionContext) snapshotRunStats(gen uint64) runStats {
	sctx.runStatsMu.Lock()
	defer sctx.runStatsMu.Unlock()
	if sctx.runStats.gen != gen {
		return runStats{}
	}
	sctx.runStats.settled = true
	return sctx.runStats
}

// addRunBackgroundCost charges a background summary to the run that started
// it while that run's RunEnded is still to be published, so it is charged
// exactly once with the run. Reports false when the run has settled (or
// another run replaced it): the caller charges the session directly.
func (sctx *SessionContext) addRunBackgroundCost(gen uint64, usd float64) bool {
	sctx.runStatsMu.Lock()
	defer sctx.runStatsMu.Unlock()
	if gen == 0 || sctx.runStats.gen != gen || sctx.runStats.settled {
		return false
	}
	sctx.runStats.costUSD += usd
	return true
}

// cancelRun cancels the current run context if any, with who cancelled it.
// Safe to call multiple times: the first cause stays.
func (sctx *SessionContext) cancelRun(cause error) {
	sctx.runMu.Lock()
	defer sctx.runMu.Unlock()
	if sctx.runCancel != nil {
		sctx.runCancel(cause)
		sctx.runCancel = nil
	}
}

// ActiveRunContext returns the context of the currently active run, or nil if
// no run is active. Callers such as MCP tool bridges tie their execution
// context to it so Stop cancels in-flight tool calls immediately.
func (sctx *SessionContext) ActiveRunContext() context.Context {
	if sctx == nil {
		return nil
	}
	sctx.runMu.Lock()
	defer sctx.runMu.Unlock()
	return sctx.runCtx
}

// ActiveRunStillRunning reports whether a run is active and has not been cancelled.
func (sctx *SessionContext) ActiveRunStillRunning() bool {
	ctx := sctx.ActiveRunContext()
	return ctx != nil && ctx.Err() == nil
}

// clearRunCancel clears the run cancel func only if the generation matches.
// This prevents a finishing run from clearing a newer run's cancel.
func (sctx *SessionContext) clearRunCancel(gen uint64) {
	sctx.runMu.Lock()
	defer sctx.runMu.Unlock()
	if sctx.runGen == gen {
		sctx.runCtx = nil
		sctx.runCancel = nil
	}
	sctx.clearRunStartedAt(gen)
}

// settleRun closes a generation's terminal barrier: the generation is retired
// from the admitted set, then everyone waiting on a settled session is woken.
// Call it after RunEnded has been published, and only there.
func (sctx *SessionContext) settleRun(gen uint64) {
	sctx.releaseRunAdmitted(gen)
	sctx.notifySettled()
}

// settleRunCancel atomically closes the AbortRun window for gen and reports
// whether it was cancelled before that terminal decision, and why.
func (sctx *SessionContext) settleRunCancel(gen uint64, ctx context.Context) (bool, error) {
	sctx.runMu.Lock()
	defer sctx.runMu.Unlock()
	cancelled := ctx.Err() != nil
	if sctx.runGen == gen {
		sctx.runCtx = nil
		sctx.runCancel = nil
	}
	if !cancelled {
		return false, nil
	}
	return true, context.Cause(ctx)
}

// ---------------------------------------------------------------------------
// Bridge — translates core.AgentEvent → typed bus events
// ---------------------------------------------------------------------------

// Bridge subscribes to an agent's event emitter and publishes typed bus events.
// Returns an unsubscribe function. Call it when the session is destroyed.
func Bridge(sctx *SessionContext, subscriber AgentSubscriber) func() {
	return subscriber.Subscribe(func(e core.AgentEvent) {
		bridgeEvent(sctx, e)
	})
}

// bridgeEvent translates a single core.AgentEvent into typed bus event(s) and
// publishes them on sctx.Bus. Special-cases session-only queued-steer
// cancellations and the steer filter (which needs sctx.SteerFilter, not just
// data) — everything else defers to TranslateAgentEvent.
func bridgeEvent(sctx *SessionContext, e core.AgentEvent) {
	if sctx.Observe != nil {
		sctx.Observe(e)
	}
	// A report that woke an interruptible wait has no user-owned queue chip.
	// Announce its appended message like a direct machine prompt, not a steer.
	if e.Type == core.AgentEventSteer && e.Message.Custom["source"] == "report" {
		e.Type = core.AgentEventUserMessage
	}
	if e.Type == core.AgentEventSteer && sctx.SteerFilter != nil && !sctx.SteerFilter(e.Text) {
		return
	}
	// Maintain the authoritative in-flight state (streaming aggregate + live
	// tool-call registry) in lockstep with the events we publish, so a reconnect
	// snapshot during a run restores the whole partial reply and every tool row
	// that has no message-history representation yet.
	//
	// Both are non-idempotent under replay, so — unlike the idempotent
	// compacting flag — the mutation and the publish of the derived events must
	// be atomic with respect to the snapshot cut: streamMu is held across BOTH,
	// and SnapshotInFlightWithCut reads them and Bus.LastSeq under the same
	// lock. That gives a total order, so a streamed delta is never both folded
	// into the snapshot AND replayed live (seq>cut), and a live tool call is
	// never missing from the snapshot while the events that announce it are at
	// or below the cut (i.e. never replayed either).
	delta, mutatesStream := streamAggregateDelta(e)
	toolDelta, mutatesTools := liveToolDelta(e)
	mutatesProvider := e.Type == core.AgentEventProviderExecution
	if mutatesStream || mutatesTools || mutatesProvider {
		sctx.streamMu.Lock()
		defer sctx.streamMu.Unlock()
	}
	sid := sctx.SessionID
	gen := sctx.RunGenAtomic.Load()
	// An event keeps the generation of the run that produced it. It is still
	// published in emission order: this is the one ordered agent subscriber,
	// so a late event of an ended run precedes every event of the next run.
	if origin, ok := runGenOf(e.Origin); ok {
		gen = origin
	}
	// Background compaction is session-level: it bypasses run generation,
	// run statistics and the foreground compacting flag.
	switch e.Type {
	case core.AgentEventBackgroundCompaction:
		if e.BackgroundCompaction != nil && sctx.setBackgroundCompaction(*e.BackgroundCompaction) {
			sctx.Bus.Publish(BackgroundCompactionChanged{SessionID: sid, State: *e.BackgroundCompaction})
		}
		return
	case core.AgentEventCompactionUsage:
		if e.Usage != nil {
			var act uint64
			if e.Origin != nil {
				act, _ = e.Origin.Value(goalActivationKey{}).(uint64)
			}
			// Charged once: with its own run while that run is unsettled,
			// otherwise directly to the session (and the goal activation).
			if e.Pricing != nil {
				if gen, ok := runGenOf(e.Origin); ok && sctx.addRunBackgroundCost(gen, e.Pricing.Cost(*e.Usage)) {
					return
				}
			}
			sctx.Bus.Publish(CompactionUsage{SessionID: sid, JobID: e.BackgroundJobID, Usage: *e.Usage, Pricing: e.Pricing, GoalActivation: act})
		}
		return
	case core.AgentEventCompactionEnd:
		if e.BackgroundJobID != 0 {
			var marker *core.AgentMessage
			if e.Error == nil {
				marker = NewCompactionMarker(e.Compaction)
			}
			// RunGen names the run that adopted it at a boundary, 0 at idle.
			gen, _ := runGenOf(e.Origin)
			sctx.Bus.Publish(CompactionEnded{SessionID: sid, RunGen: gen, Payload: e.Compaction, Marker: marker, Err: e.Error,
				CostIncludedInRun: true, Background: true, JobID: e.BackgroundJobID})
			return
		}
	}
	// SteersCanceled applies to this session's queue. It must not go through
	// TranslateAgentEvent, which is also used to forward child-agent events.
	if e.Type == core.AgentEventSteersCanceled {
		sctx.Bus.Publish(SteersCanceled{SessionID: sid, AttachmentIDs: e.AttachmentIDs, SteerIDs: discardedIDsNotLive(sctx, e.SteerIDs), Incoming: e.Incoming})
		return
	}
	sctx.addRunEvent(gen, e)
	// Keep the authoritative compacting flag in lockstep with the events we are
	// about to publish. This runs serially in the bridge subscriber goroutine,
	// and the Store happens before Bus.Publish, so a concurrent snapshot cut
	// sees a value consistent with the streamed events. The run-end/error cases
	// are a safety net: a run that dies without a CompactionEnd must not leave
	// the spinner stuck.
	switch e.Type {
	case core.AgentEventCompactionStart:
		sctx.setCompacting(true)
	case core.AgentEventCompactionEnd, core.AgentEventEnd, core.AgentEventError:
		sctx.setCompacting(false)
	}

	translated := TranslateAgentEvent(sid, gen, e)
	if mutatesProvider && e.ProviderExecution != nil {
		sctx.providerExecution = *e.ProviderExecution
	}
	if mutatesStream {
		switch delta.kind {
		case streamKindStart:
			sctx.setStreamMsgIDLocked(delta.msgID)
		case streamKindText:
			sctx.appendStreamTextLocked(delta.text)
		case streamKindThinking:
			sctx.appendStreamThinkingLocked(delta.text)
		case streamKindReset:
			sctx.resetStreamingLocked()
		}
	}
	if mutatesTools {
		switch toolDelta.kind {
		case liveToolKindUpsert:
			sctx.upsertLiveToolLocked(toolDelta.call)
		case liveToolKindEnd:
			sctx.endLiveToolLocked(toolDelta.call)
		case liveToolKindReset:
			sctx.resetLiveToolsLocked()
		}
	}
	for _, ev := range translated {
		sctx.Bus.Publish(ev)
	}
}

// discardedIDsNotLive drops from a discard's concrete IDs those that are queued
// again right now. A late unwind of an ended run may name an ID a client has
// reused for a message of the current queue; announcing it would clear that
// live chip. The result is always a non-nil slice, so an empty one clears
// nothing instead of reading as a wildcard.
func discardedIDsNotLive(sctx *SessionContext, ids []string) []string {
	live := make(map[string]struct{})
	if sctx.Agent != nil {
		for _, it := range sctx.Agent.PendingSteers() {
			live[it.ID] = struct{}{}
		}
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, ok := live[id]; !ok {
			out = append(out, id)
		}
	}
	return out
}

type runGenKey struct{}

// goalActivationKey carries, on a run context, the goal activation the run
// was launched under, so spend settled after the run ended is charged to that
// activation and never to a replacement.
type goalActivationKey struct{}

// GoalActivationFrom returns the goal activation a run context was launched
// under, 0 when none. Work the run starts outside its own context (a
// subagent) captures it here to charge its spend to that activation.
func GoalActivationFrom(ctx context.Context) uint64 {
	act, _ := ctx.Value(goalActivationKey{}).(uint64)
	return act
}

// WithGoalActivation marks ctx as running under goal activation act.
func WithGoalActivation(ctx context.Context, act uint64) context.Context {
	return context.WithValue(ctx, goalActivationKey{}, act)
}

// runGenOf returns the bus generation of the run an event's origin context
// descends from.
func runGenOf(origin context.Context) (uint64, bool) {
	if origin == nil {
		return 0, false
	}
	gen, ok := origin.Value(runGenKey{}).(uint64)
	return gen, ok
}

type streamDeltaKind int

const (
	streamKindStart streamDeltaKind = iota
	streamKindText
	streamKindThinking
	streamKindReset
)

type streamDelta struct {
	kind  streamDeltaKind
	msgID string
	text  string
}

// streamAggregateDelta reports how an AgentEvent mutates the in-flight streaming
// aggregate, and whether it mutates it at all. Only these events take streamMu
// in bridgeEvent; everything else publishes without it.
func streamAggregateDelta(e core.AgentEvent) (streamDelta, bool) {
	switch e.Type {
	case core.AgentEventMessageStart:
		return streamDelta{kind: streamKindStart, msgID: e.Message.MsgID}, true
	case core.AgentEventMessageUpdate:
		if e.AssistantEvent != nil {
			switch e.AssistantEvent.Type {
			case core.ProviderEventTextDelta:
				return streamDelta{kind: streamKindText, text: e.AssistantEvent.Delta}, true
			case core.ProviderEventThinkingDelta:
				return streamDelta{kind: streamKindThinking, text: e.AssistantEvent.Delta}, true
			}
		}
		return streamDelta{}, false
	case core.AgentEventMessageEnd, core.AgentEventTurnEnd, core.AgentEventEnd, core.AgentEventError:
		return streamDelta{kind: streamKindReset}, true
	}
	return streamDelta{}, false
}

type liveToolDeltaKind int

const (
	liveToolKindUpsert liveToolDeltaKind = iota
	liveToolKindEnd
	liveToolKindReset
)

type liveToolMutation struct {
	kind liveToolDeltaKind
	call LiveToolCall
}

// liveToolDelta reports how an AgentEvent mutates the live tool-call registry,
// and whether it mutates it at all.
//
// Note what is deliberately NOT here: MessageEnd. The assistant message closes
// BEFORE its tool calls execute, so clearing the registry there would blank the
// rows for exactly the calls about to run. The turn (which ends after
// executeTools returns) and the run are the real boundaries at which nothing
// can still be in flight.
func liveToolDelta(e core.AgentEvent) (liveToolMutation, bool) {
	switch e.Type {
	case core.AgentEventMessageUpdate:
		if e.AssistantEvent == nil {
			return liveToolMutation{}, false
		}
		switch e.AssistantEvent.Type {
		case core.ProviderEventToolCallStart:
			return liveToolMutation{kind: liveToolKindUpsert, call: LiveToolCall{
				ToolCallID: e.AssistantEvent.ToolCallID,
				ToolName:   e.AssistantEvent.ToolName,
				Phase:      LiveToolPhaseGenerating,
			}}, true
		case core.ProviderEventToolCallDelta:
			// Partially parsed arguments: the live row's object ("Editing
			// pkg/serve/ws.go") comes from them, so a reconnect mid-generation
			// restores the same row the streaming client was showing.
			if e.AssistantEvent.PartialArgs == nil {
				return liveToolMutation{}, false
			}
			return liveToolMutation{kind: liveToolKindUpsert, call: LiveToolCall{
				ToolCallID: e.AssistantEvent.ToolCallID,
				Args:       core.CloneArgs(e.AssistantEvent.PartialArgs),
				Phase:      LiveToolPhaseGenerating,
			}}, true
		}
		return liveToolMutation{}, false

	case core.AgentEventToolExecStart:
		// The arguments map belongs to the agent's history and is mutated after
		// this event (the permission layer pops its feedback key from it), so
		// the registry keeps a deep copy instead of the live map: it is read by
		// the snapshot goroutine, and a nested map/slice left aliased would
		// still be mutable from under it.
		return liveToolMutation{kind: liveToolKindUpsert, call: LiveToolCall{
			ToolCallID: e.ToolCallID,
			ToolName:   e.ToolName,
			Args:       core.CloneArgs(e.Args),
			Phase:      LiveToolPhaseRunning,
		}}, true

	case core.AgentEventToolExecEnd:
		return liveToolMutation{kind: liveToolKindEnd, call: EndedLiveToolCall(e)}, true

	case core.AgentEventTurnEnd, core.AgentEventEnd, core.AgentEventError:
		return liveToolMutation{kind: liveToolKindReset}, true
	}
	return liveToolMutation{}, false
}

// EndedLiveToolCall is the terminal registry entry for a ToolExecEnd event. It
// covers every terminal path — success, error, permission rejection,
// blocked/validation rejection — because the loop emits ToolExecEnd for all of
// them (see endRejectedToolCall).
func EndedLiveToolCall(e core.AgentEvent) LiveToolCall {
	phase := LiveToolPhaseDone
	if e.Rejected {
		phase = LiveToolPhaseRejected
	} else if e.IsError {
		phase = LiveToolPhaseError
	}
	return LiveToolCall{ToolCallID: e.ToolCallID, ToolName: e.ToolName, Phase: phase, Result: resultText(e.Result), AskResponder: askResponderOf(e.Result), OpenQuestionID: openQuestionIDOf(e.Result), Images: resultImageRefs(e.Result), PatchFiles: patchFilesOf(e.Result), CallRequest: callRequestOf(e.Result), Reaction: toolReaction(e)}
}

// askResponderOf is who answered an ask_user, as its result records it.
func askResponderOf(result *core.Result) *askuser.Responder {
	if result == nil {
		return nil
	}
	if r, ok := askuser.ResponderFromCustom(result.Custom[askuser.CustomKey]); ok {
		return &r
	}
	return nil
}

// openQuestionIDOf is the question an asynchronous ask_user acknowledgement
// opened; empty for every other result.
func openQuestionIDOf(result *core.Result) string {
	if result == nil || result.Custom["question_state"] != "open" {
		return ""
	}
	id, _ := result.Custom["question_id"].(string)
	return id
}

// patchFilesOf is the per-file diff record an apply_patch result carries for
// display (see core.CustomKeyPatchFiles); nil for every other result.
func patchFilesOf(result *core.Result) any {
	if result == nil {
		return nil
	}
	return result.Custom[core.CustomKeyPatchFiles]
}

// callRequestOf is the request_call outcome record a result carries for
// display; nil for every other result.
func callRequestOf(result *core.Result) any {
	if result == nil {
		return nil
	}
	return result.Custom["call_request"]
}

// resultImageRefs lists the images a tool result carries as stored references,
// stripped to what a client needs to fetch and label them. An inline image
// (no AttachmentID) is skipped on purpose: its bytes would have to travel over
// the socket, and the fetch endpoint can only serve what is in the store.
func resultImageRefs(r *core.Result) []core.Content {
	if r == nil {
		return nil
	}
	var refs []core.Content
	for _, c := range r.Content {
		if c.Type != "image" || c.AttachmentID == "" {
			continue
		}
		refs = append(refs, core.Content{Type: "image", MimeType: c.MimeType, AttachmentID: c.AttachmentID, AttachmentSize: c.AttachmentSize})
	}
	return refs
}

// TranslateAgentEvent translates a single core.AgentEvent into 0..n typed bus
// events. It is a pure function (no publishing) so it can be reused both by
// the session Bridge and by the subagent event sink (namespaced per jobID).
//
// Note: this does NOT apply SessionContext.SteerFilter — callers that care
// about filtering steer events (the session Bridge) must do so themselves
// before/around calling this function.
func TranslateAgentEvent(sid string, gen uint64, e core.AgentEvent) []any {
	switch e.Type {
	case core.AgentEventProviderExecution:
		if e.ProviderExecution == nil {
			return nil
		}
		return []any{ProviderExecutionChanged{SessionID: sid, RunGen: gen, State: *e.ProviderExecution}}
	case core.AgentEventStart:
		return []any{AgentStarted{SessionID: sid, RunGen: gen}}

	case core.AgentEventEnd:
		return []any{AgentEnded{SessionID: sid, RunGen: gen, Messages: e.Messages}}

	case core.AgentEventError:
		return []any{AgentError{SessionID: sid, RunGen: gen, Err: e.Error}}

	case core.AgentEventTurnStart:
		return []any{TurnStarted{SessionID: sid, RunGen: gen}}

	case core.AgentEventTurnEnd:
		return []any{TurnEnded{SessionID: sid, RunGen: gen}}

	case core.AgentEventMessageStart:
		return []any{MessageStarted{SessionID: sid, RunGen: gen, Message: e.Message}}

	case core.AgentEventMessageUpdate:
		if e.AssistantEvent == nil {
			return nil
		}
		switch e.AssistantEvent.Type {
		case core.ProviderEventTextDelta:
			return []any{TextDelta{SessionID: sid, RunGen: gen, Delta: e.AssistantEvent.Delta}}
		case core.ProviderEventThinkingDelta:
			return []any{ThinkingDelta{SessionID: sid, RunGen: gen, Delta: e.AssistantEvent.Delta}}
		case core.ProviderEventToolCallStart:
			return []any{ToolCallStreaming{
				SessionID:  sid,
				RunGen:     gen,
				ToolCallID: e.AssistantEvent.ToolCallID,
				ToolName:   e.AssistantEvent.ToolName,
			}}
		case core.ProviderEventToolCallDelta:
			if e.AssistantEvent.PartialArgs != nil {
				return []any{ToolCallDelta{
					SessionID:  sid,
					RunGen:     gen,
					ToolCallID: e.AssistantEvent.ToolCallID,
					Args:       e.AssistantEvent.PartialArgs,
				}}
			}
			return nil
		case core.ProviderEventRateLimit:
			if e.AssistantEvent.RateLimit != nil {
				return []any{RateLimitUpdated{SessionID: sid, RunGen: gen, Provider: e.AssistantEvent.Provider, RateLimit: *e.AssistantEvent.RateLimit}}
			}
			return nil
		}
		return nil

	case core.AgentEventMessageEnd:
		var fullText string
		for _, c := range e.Message.Content {
			if c.Type == "text" {
				fullText += c.Text
			}
		}
		return []any{MessageEnded{SessionID: sid, RunGen: gen, Message: e.Message, FullText: fullText}}

	case core.AgentEventToolExecStart:
		return []any{ToolExecStarted{
			SessionID:  sid,
			RunGen:     gen,
			ToolCallID: e.ToolCallID,
			ToolName:   e.ToolName,
			Args:       e.Args,
		}}

	case core.AgentEventToolExecUpdate:
		var delta string
		if e.Result != nil {
			for _, c := range e.Result.Content {
				if c.Type == "text" {
					delta += c.Text
				}
			}
		}
		if delta == "" {
			return nil
		}
		return []any{ToolExecUpdate{
			SessionID:  sid,
			RunGen:     gen,
			ToolCallID: e.ToolCallID,
			Delta:      delta,
		}}

	case core.AgentEventToolExecEnd:
		ended := ToolExecEnded{
			SessionID:      sid,
			RunGen:         gen,
			ToolCallID:     e.ToolCallID,
			ToolName:       e.ToolName,
			Result:         resultText(e.Result),
			Images:         resultImageRefs(e.Result),
			IsError:        e.IsError,
			Rejected:       e.Rejected,
			AskResponder:   askResponderOf(e.Result),
			OpenQuestionID: openQuestionIDOf(e.Result),
			PatchFiles:     patchFilesOf(e.Result),
			CallRequest:    callRequestOf(e.Result),
			Reaction:       toolReaction(e),
		}
		return []any{ended}

	case core.AgentEventSteer:
		ev := Steered{SessionID: sid, RunGen: gen, ID: e.SteerID, MsgID: e.MsgID, Timestamp: e.Message.Timestamp, Text: e.Text}
		ev.Custom = projectLiveCustom(e.Message.Custom)
		// A steer always carries its plain text, but one with attachments was
		// injected as content blocks: publish them too so clients render the
		// thumbnails live instead of only after a reload. Text-only steers keep
		// travelling as Text alone, so their shape is unchanged.
		if hasNonTextContent(e.Message.Content) {
			ev.Content = e.Message.Content
		}
		return []any{ev}

	case core.AgentEventUserMessage:
		ev := UserMessageAppended{SessionID: sid, RunGen: gen, MsgID: e.MsgID, Timestamp: e.Message.Timestamp, Text: e.Text}
		ev.Custom = projectLiveCustom(e.Message.Custom)
		// A structured send carries its blocks; a plain-text prompt travels in
		// Text alone, so clients render exactly one shape per message.
		if e.Text == "" {
			ev.Content = e.Message.Content
		}
		return []any{ev}

	case core.AgentEventCompactionStart:
		return []any{CompactionStarted{SessionID: sid, RunGen: gen}}

	case core.AgentEventCompactionEnd:
		// A compaction that was not kept has no row: its payload only carries
		// the usage it cost.
		var marker *core.AgentMessage
		if e.Error == nil {
			marker = NewCompactionMarker(e.Compaction)
		}
		return []any{CompactionEnded{
			SessionID:         sid,
			RunGen:            gen,
			Payload:           e.Compaction,
			Marker:            marker,
			Err:               e.Error,
			CostIncludedInRun: true,
		}}

	case core.AgentEventContextTrimmed:
		marker := NewTrimMarker(e.Trim)
		if e.Prune != nil {
			marker = NewPruneMarker(e.Prune)
		}
		return []any{ContextTrimmed{
			SessionID: sid,
			RunGen:    gen,
			Payload:   e.Trim,
			Prune:     e.Prune,
			Marker:    marker,
			Originals: e.TrimOriginals,
		}}

	case core.AgentEventFastUnavailable:
		fast := false
		return []any{ConfigChanged{SessionID: sid, Fast: &fast}}
	}
	return nil
}

// projectLiveCustom limits live transport metadata to the fields frontends
// render. Conversation Custom may grow internal fields; publishing it whole
// would silently turn each one into a WebSocket API field.
func projectLiveCustom(custom map[string]any) map[string]any {
	if r := core.ReactionFromCustom(custom); r != nil {
		return r.Custom()
	}
	source, _ := custom["source"].(string)
	if source == "" {
		return nil
	}
	projected := map[string]any{"source": source}
	// A slash-launched forked skill is anchored by this message; the job ID is
	// what ties it to the child, exactly as it does on a tool result.
	if jobID, ok := custom["subagent_job_id"].(string); ok && jobID != "" {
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
		if command, ok := custom["skill_command"].(string); ok && command != "" {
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
	// A scheduled prompt names when it was due and when it ran.
	if source == "schedule" {
		for _, key := range []string{"scheduled_for", "delivered_at"} {
			if value, ok := custom[key].(string); ok {
				projected[key] = value
			}
		}
	}
	// An event's identity is what its block is headed with live; without it
	// the block reads "event" until a reload brings the full record back.
	if source == "event" {
		for _, key := range []string{"id", "source_name", "title"} {
			if value, ok := custom[key].(string); ok {
				projected[key] = value
			}
		}
		for _, key := range []string{"autorun", "steer"} {
			if value, ok := custom[key].(bool); ok {
				projected[key] = value
			}
		}
		// A message from another owner names who wrote it and its thread.
		if custom["kind"] == "owner_message" {
			projected["kind"] = "owner_message"
			for _, key := range []string{"owner_id", "owner_name"} {
				if value, ok := custom[key].(string); ok {
					projected[key] = value
				}
			}
			switch value := custom["thread_id"].(type) {
			case int64, int, float64:
				projected["thread_id"] = value
			}
		}
	}
	// What the user asks about a question names it and carries their words.
	if source == "event" && custom["kind"] == "question_message" {
		for _, key := range []string{"kind", "question_id", "question", "message"} {
			if value, ok := custom[key].(string); ok {
				projected[key] = value
			}
		}
	}
	// An answer to a question names the question and when it was asked and
	// answered; the answers themselves are the message body.
	if source == "question_answer" {
		for _, key := range []string{"question_id", "event_id", "asked_at", "answered_at"} {
			if value, ok := custom[key].(string); ok {
				projected[key] = value
			}
		}
		for _, key := range []string{"answers", "questions", "asked_as"} {
			if list, ok := custom[key].([]string); ok {
				projected[key] = append([]string(nil), list...)
			}
		}
		if r, ok := askuser.ResponderFromCustom(custom[askuser.CustomKey]); ok {
			projected[askuser.CustomKey] = r
		}
	}
	// A heartbeat carries its beat id and how many facts woke the owner; the
	// facts themselves are in the message body, so nothing else crosses.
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
	// A message an owner sent into a session names the owner.
	if source == "owner" {
		for _, key := range []string{"owner_id", "owner_name"} {
			if value, ok := custom[key].(string); ok {
				projected[key] = value
			}
		}
	}
	// A voice delegate's question to this session: the call that groups it and
	// the question as it was asked. Without them a live transcript shows the
	// prompt wrapper as an ordinary message until a reload brings the record
	// back; serve's projection narrows the same keys further.
	if source == "voice_call" {
		for _, key := range []string{"call_id", "question", "kind", "delivery_id", "model_summary", "provider"} {
			if value, ok := custom[key].(string); ok {
				projected[key] = value
			}
		}
		// The structured minutes lists are copied through JSON so the event
		// owns its own data and the record can't be mutated through it.
		if minutes, ok := custom["minutes"]; ok && minutes != nil {
			if data, err := json.Marshal(minutes); err == nil {
				var copied any
				if json.Unmarshal(data, &copied) == nil {
					projected["minutes"] = copied
				}
			}
		}
	}
	// A batch of reports names the sessions it is about; serve's projection
	// narrows the list further, this only lets it through.
	if source == "report" {
		if count, ok := custom["count"].(int); ok {
			projected["count"] = count
		}
		if sessions, ok := custom["sessions"]; ok {
			projected["sessions"] = sessions
		}
	}
	return projected
}

// hasNonTextContent reports whether a message carries blocks that plain text
// can't express (images, documents). Used to decide when a steer must publish
// its full content: a text-only steer is fully described by its Text, so
// shipping its blocks would just fatten every WS frame for nothing.
func hasNonTextContent(content []core.Content) bool {
	for _, c := range content {
		if c.Type != "text" {
			return true
		}
	}
	return false
}

func toolReaction(e core.AgentEvent) *core.Reaction {
	if e.ToolName != "react" || e.IsError || e.Result == nil {
		return nil
	}
	return core.ReactionFromCustom(e.Result.Custom)
}
