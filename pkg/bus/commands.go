package bus

import (
	"errors"
	"time"

	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/handoff"
)

// ErrSteerQueueFull is returned by the SteerAgent command when the agent's
// steer queue is at capacity, so callers surface a rejection instead of
// confirming a message that would never be delivered.
var ErrSteerQueueFull = errors.New("steer queue full")

// ErrSessionBusy is returned by a bus command that requires the session to be
// idle (e.g. RunManualVerify) when a run is in flight or a permission is
// pending.
var ErrSessionBusy = errors.New("session is busy")

// The causes a run is cancelled with (RunEnded.CancelCause). ErrStopByUser is an
// abort someone asked for; ErrStopClosed, the session being unloaded or deleted;
// ErrStopRestart, the process stopping.
var (
	ErrStopByUser  = errors.New("stopped by the user")
	ErrStopClosed  = errors.New("session closed")
	ErrStopRestart = core.ErrMoaRestarting
)

// ErrNothingToCut is returned by StartFreshSession when the conversation is
// already no longer than what a fresh start keeps.
var ErrNothingToCut = errors.New("nothing to cut")

// ErrVerifyRunning is returned by RunManualVerify when a manual verify is
// already in progress for the session.
var ErrVerifyRunning = errors.New("verify already running")

// ErrNotIdle is returned by SendPrompt{IdleOnly:true} when the session cannot
// take a prompt as a fresh run: a run is in flight, the queue rail is not
// empty, or background work could still start one. The prompt is rejected, not
// queued.
var ErrNotIdle = errors.New("session is not idle")

// ErrMessageAlreadyAccepted is returned for a prompt or steer sent Once whose
// MsgID the session has: in the history (any branch), queued, or on its way
// there. Nothing was sent.
var ErrMessageAlreadyAccepted = errors.New("message already accepted")

// ErrNothingToContinue is returned by ContinueRun when the conversation already
// ends in the model's reply, so there is no work to resume.
var ErrNothingToContinue = errors.New("nothing to continue")

// ErrSessionNotSaved is returned when a compaction could not be saved and the
// session's state has not been saved again since. Nothing starts on its own
// until then; a new attempt by the user saves it first and fails with this
// error (wrapping the cause) while saving still fails.
var ErrSessionNotSaved = errors.New("session could not be saved")

// ErrSessionQuestion is returned by SteerAgent or SendPrompt with
// RefuseQuestion set when the session is blocked on a permission prompt or an
// ask_user question, so the caller does not queue behind the owner's answer.
var ErrSessionQuestion = errors.New("session is waiting for an answer")

// ---------------------------------------------------------------------------
// Agent interaction
// ---------------------------------------------------------------------------

// SendPrompt starts an agent run with a text prompt.
// If Custom is non-nil, SendWithCustom is used instead of Send.
type SendPrompt struct {
	// OnHumanAdmission runs after accepting a new turn, never for a steer.
	OnHumanAdmission func() `json:"-"`
	SessionID        string
	Text             string
	Custom           map[string]any
	// Redirect applies when the strict-order gate turns this prompt into a
	// queued steer: it then withdraws the run's unstarted calls (see
	// SteerAgent.Redirect). A prompt that starts a run ignores it.
	Redirect bool
	// MsgID, when set, is used as the user message's stable identifier instead
	// of an auto-minted one, so a caller that later announces this prompt can
	// reference it by a shared MsgID for reconnect dedup. Ignored when Custom is
	// set, except for an inbox event (source "event"), which records where its
	// message landed and so also keeps it when converted into a queued steer.
	// It is honored only if free: the handler claims the identity atomically
	// and re-mints a taken one, reporting the effective ID in AcceptedMsgID.
	MsgID string
	// Once makes MsgID the identity of the message itself, on every rail: a
	// repeat fails with ErrMessageAlreadyAccepted instead of being re-minted.
	// Ignored for a Custom prompt that is not announced: it has no ID to repeat.
	Once bool
	// AcceptedMsgID, when non-nil, receives the message ID the prompt was
	// actually accepted under, so a caller that supplied MsgID learns whether it
	// was re-minted and can reconcile its optimistic echo. Only written for the
	// direct-send path (a queued prompt becomes a steer and is identified by its
	// chip ID instead).
	AcceptedMsgID *string
	// HumanMentions are the session IDs the human explicitly selected for this
	// message. Only the /send handler sets it; it travels as the benign
	// human_session_mentions receipt and, unlike Custom, leaves the prompt an
	// ordinary announced user message.
	HumanMentions []string
	// SteerID, when set, is the identity to use if the prompt cannot start a run
	// (the queue rail is not empty) and is converted into a queued steer. It
	// never lands in AcceptedMsgID: the two rails have distinct identities.
	SteerID string
	// AcceptedSteerID, when non-nil, receives the chip ID the prompt was queued
	// under when it was converted into a steer. Exactly one of AcceptedMsgID /
	// AcceptedSteerID is written per accepted prompt, so a caller learns the
	// effective action ("send" vs "steer") from which one came back non-empty.
	AcceptedSteerID *string
	// IdleOnly starts a run or fails instead of joining a working run. The
	// decision is taken under the same lock that converts prompts into steers
	// and starts runs, so "idle" cannot go stale between the check and the run.
	IdleOnly bool
	// AllowBackgroundWork lets an idle-only prompt start a foreground run while
	// asynchronous work continues. Only owner reports opt in; other producers
	// retain the quiescence requirement.
	AllowBackgroundWork bool
	// InterruptVerification admits an idle-only prompt while auto-verify or a
	// goal verification is running. It is for a human's explicit prompt, which
	// must behave as a typed message does: the run it starts cancels the
	// verification through the usual hooks. Owner reports leave it unset and
	// keep verifiers protected.
	InterruptVerification bool
	// InterruptWait lets an idle-only prompt join a run only while its foreground
	// tool is an interruptible wait. It wakes that wait like a user steer, without
	// injecting the prompt into a run that is actively reasoning or executing.
	InterruptWait bool
	// RefuseQuestion rejects the prompt with ErrSessionQuestion while the
	// session is in StatePermission. Checked under abortMu, before admission.
	RefuseQuestion bool
}

// ContinueRun resumes a conversation whose last message is waiting for the
// model without adding one: the run that was to read it ended before it did
// (a restart). Source is the provenance the run carries, as a prompt's
// Custom["source"] would. It fails with ErrNothingToContinue when the
// conversation does not end in something the model owes a reply to.
type ContinueRun struct {
	SessionID string
	Source    string
}

// SendPromptWithContent starts an agent run with structured content (e.g. images).
type SendPromptWithContent struct {
	// OnHumanAdmission runs after accepting a new turn, never for a steer.
	OnHumanAdmission func() `json:"-"`
	SessionID        string
	Content          []core.Content
	// Redirect mirrors SendPrompt.Redirect.
	Redirect bool
	// MsgID, when set, is used as the user message's stable identifier instead
	// of an auto-minted one, so the live announcement of this prompt
	// (UserMessageAppended) shares an identity with the caller's optimistic
	// echo and with reconnect snapshots. Mirrors SendPrompt.MsgID, including the
	// atomic claim and re-mint.
	MsgID string
	// Once mirrors SendPrompt.Once.
	Once bool
	// AcceptedMsgID mirrors SendPrompt.AcceptedMsgID.
	AcceptedMsgID *string
	// HumanMentions mirrors SendPrompt.HumanMentions.
	HumanMentions []string
	// SteerID mirrors SendPrompt.SteerID.
	SteerID string
	// AcceptedSteerID mirrors SendPrompt.AcceptedSteerID.
	AcceptedSteerID *string
	// Custom is the provenance of a non-typed producer (a voice call's record
	// with its transcript attachment). It is kept on the user message, or on
	// the steer when the prompt is queued, exactly like SendPrompt.Custom.
	Custom map[string]any
}

// SteerAgent injects a steering message into a running agent.
type SteerAgent struct {
	SessionID string
	ID        string
	Text      string
	// Custom is retained on the eventual user message when this steer is
	// delivered from the queue rail.
	Custom map[string]any
	// MsgID, when set, is the ID the delivered user message lands under (see
	// core.SteerItem.MsgID). Empty mints one at delivery.
	MsgID string
	// Once mirrors SendPrompt.Once.
	Once bool
	// Content, when non-nil, carries the full payload of the steer (text plus
	// image/content blocks) so a mid-run message can include attachments. When
	// nil the steer is plain text carried in Text.
	Content []core.Content
	// Internal marks a system-generated steer (subagent/bash completion) so it
	// is delivered to the agent but excluded from the user-visible queue
	// snapshot. Its delivery event is separately suppressed via SteerFilter.
	Internal bool
	// Redirect withdraws the run's tool calls not yet started so the message
	// is read before them (see core.SteerItem.Redirect). Without it the
	// message waits for the current tool batch.
	Redirect bool
	// RefuseQuestion rejects the steer with ErrSessionQuestion while the
	// session is in StatePermission. Checked under abortMu, before enqueuing.
	RefuseQuestion bool
}

// QueueCommand enqueues a slash command as a BARRIER in the agent's unified
// queue rail. The command is not executed now: it stops the queue drain and is
// run at the next idle point (RunEnded) by the queue pump, in strict send order
// relative to surrounding steer messages. Raw is the normalized command line
// (leading slash optional, e.g. "/compact", "model sonnet"). Only commands with
// PolicyQueue should be enqueued this way; the caller classifies first.
type QueueCommand struct {
	SessionID string
	ID        string
	Raw       string
}

// CancelSteer drops steer messages still queued (not yet delivered) for the
// running agent. Pairs with a frontend pulling queued steers back for editing.
type CancelSteer struct {
	SessionID       string
	DiscardedSteers *[]core.SteerItem
	RecallID        string // echoed on SteersCanceled
}

// WithdrawSteer drops one queued message, by ID, that has lost its purpose.
// Nothing happens if the run already took it.
type WithdrawSteer struct {
	SessionID string
	SteerID   string
}

// RedirectQueue marks every queued instruction of the session Redirect, so the
// run reads the queue before its next tool starts (see Agent.RedirectQueued).
// Redirected reports the IDs it marked; empty when nothing was left to mark.
type RedirectQueue struct {
	SessionID  string
	Redirected *[]string
}

// AppendToConversation adds a message to the conversation without running the agent.
type AppendToConversation struct {
	SessionID string
	Message   core.AgentMessage
}

// AppendRecord adds a display-only session_event record, also while a run is
// in flight (a voice call's minutes when the session is busy).
type AppendRecord struct {
	SessionID string
	Message   core.AgentMessage
}

// AbortRun cancels a running agent.
type AbortRun struct{ SessionID string }

// CancelBackgroundCompaction discards an idle session's pending background
// compaction (Stop with no run). Cancelled reports whether one was discarded.
type CancelBackgroundCompaction struct {
	SessionID string
	Cancelled *bool
}

// AbortAndRecall cancels a running agent and returns the queued items it
// atomically removed. Interactive clients use those IDs to restore only
// messages that were truly not delivered.
type AbortAndRecall struct {
	SessionID       string
	RunGen          uint64
	DiscardedSteers *[]core.SteerItem
	StopID          string // echoed on SteersCanceled
}

// PromoteSubagent flips a running synchronous subagent job to async,
// unblocking its parent's blocking tool call while the child keeps running
// in the background.
type PromoteSubagent struct {
	SessionID string
	JobID     string
}

// CancelBashJob cancels a session-scoped background bash job. Background bash
// is explicit-only: a synchronous bash call cannot be safely promoted after
// launch because its tool result and shell-state semantics are already bound
// to the foreground turn; cancel and relaunch it with async:true instead.
type CancelBashJob struct {
	SessionID string
	JobID     string
}

// ---------------------------------------------------------------------------
// Configuration
// ---------------------------------------------------------------------------

// SwitchModel changes the active model. Thinking, when set, changes the
// thinking level in the same step, validated against the new model; empty keeps
// the current level (clamped to what the new model accepts).
type SwitchModel struct {
	Application *string
	SessionID   string
	ModelSpec   string
	Thinking    string
}

// SetThinking changes the thinking level.
type SetThinking struct {
	Application *string
	SessionID   string
	Level       string
}

// SetPermissionMode changes the permission mode (yolo/ask/auto).
type SetPermissionMode struct {
	SessionID string
	Mode      string
}

// SetCompactAt changes the soft compaction threshold in tokens, so the session
// compacts once context passes it instead of waiting for the full model window.
// 0 restores the default (window-based) behavior.
type SetCompactAt struct {
	SessionID string
	Tokens    int
}

// SetDefaultCompactAt applies the GLOBAL compaction threshold to a loaded
// session. The setting is global and immediate, so it reaches conversations
// that were already open — including one mid-run — without touching a session's
// own explicit choice, which still wins.
type SetDefaultCompactAt struct {
	SessionID string
	Tokens    int
}

// ---------------------------------------------------------------------------
// Path policy
// ---------------------------------------------------------------------------

// SetPathScope changes workspace/unrestricted scope.
type SetPathScope struct {
	SessionID string
	Scope     string
}

// AddAllowedPath adds a directory to allowed paths.
type AddAllowedPath struct {
	SessionID string
	Path      string
}

// RemoveAllowedPath removes a directory from allowed paths.
type RemoveAllowedPath struct {
	SessionID string
	Path      string
}

// ---------------------------------------------------------------------------
// Session lifecycle
// ---------------------------------------------------------------------------

// ClearSession resets the conversation (agent.Reset).
type ClearSession struct{ SessionID string }

// CompactSession triggers manual compaction. Focus, when non-empty, is a
// one-shot instruction from `/compact <focus>` forwarded to the summarizer to
// tell it what to keep in the foreground; it is not persisted on the session.
type CompactSession struct {
	SessionID string
	Focus     string
}

// PrepareCompactSession runs a short internal preparation turn then compacts
// without releasing the session slot between the two phases.
type PrepareCompactSession struct{ SessionID string }

// StartFreshSession cuts the model's context at the point a compaction would
// keep from, without summarizing what came before. Only allowed while idle.
// Returns ErrNothingToCut when the conversation is already short enough.
type StartFreshSession struct{ SessionID string }

// HandoffSession generates an ephemeral brief from this conversation. Its
// frontend creates and starts the destination session when HandoffReady arrives.
type HandoffSession struct {
	SessionID string
	Options   handoff.Options
}

// RunManualVerify runs the project's verification checks (the /verify command)
// as a bus command that occupies the session state (idle→running→idle), so a
// queued /verify barrier keeps its position and can't race a concurrent run. It
// emits AutoVerifyStarted/Ended and returns an error describing a failure
// (ErrManualVerifyGoalActive when goal mode is active, ErrSessionBusy when a run
// is in flight, ErrVerifyRunning when one is already running, or a check
// failure). The serve /verify command is routed through it in a later
// commit so both frontends share this state-occupying implementation.
//
// Dir carries the optional directory of `/verify <dir>`; empty means the
// session's own. It has to travel with the command because a /verify typed
// mid-run is queued as raw text and replayed here — dropping the directory
// would silently verify the wrong repository.
type RunManualVerify struct {
	SessionID string
	Dir       string
}

// UndoLastChange pops the last checkpoint and restores files.
type UndoLastChange struct{ SessionID string }

// BranchTo moves the session tree leaf to the given entry ID, starting a new branch.
// The agent state is rehydrated from the new branch context.
// Returns error if the agent is running or the target is invalid.
//
// With Before set, EntryID must be a user message and the branch lands just
// before it (the previous answer stays), so the message can be edited and sent
// again. A message sent while moa was working lands on the last complete answer
// before it; the first message of a session leaves an empty branch.
type BranchTo struct {
	EntryID string
	Before  bool
}

// ---------------------------------------------------------------------------
// Goal mode
// ---------------------------------------------------------------------------

// EnterGoal starts an autonomous maker→verifier loop toward Objective. The
// handler lowers the compaction threshold (CompactAt), injects the goal
// directive into the system prompt, and kicks the first iteration.
type EnterGoal struct {
	SessionID     string
	Objective     string
	CompactAt     int           // soft compaction threshold in tokens; 0 = leave unchanged
	VerifierSpec  string        // model spec for the verifier; "" = goal.DefaultVerifierSpec
	MaxIterations int           // 0 = unlimited
	MaxStalled    int           // 0 = default
	Timeout       time.Duration // 0 = no wall-clock deadline
	VerifyTimeout time.Duration // 0 = default verifier run timeout
	VerifyOneShot bool          // use the legacy tool-less one-shot verifier
	TotalBudget   float64       // cumulative USD ceiling; 0 = derive from per-run MaxBudget
	StatePath     string        // "" = default (.moa/goal/STATE.md)
	WorkDir       string        // "" = session CWD; relative paths resolve against the session CWD
}

// ExitGoal stops goal mode (removes the directive and restores compaction).
type ExitGoal struct{ SessionID string }

// ---------------------------------------------------------------------------
// Tasks
// ---------------------------------------------------------------------------

// MarkTaskDone marks a task as done.
type MarkTaskDone struct {
	SessionID string
	TaskID    int
}

// ResetTasks clears the session's checklist (not its requests or the backlog).
type ResetTasks struct{ SessionID string }

// ---------------------------------------------------------------------------
// Approvals
// ---------------------------------------------------------------------------

// ResolvePermission resolves a pending tool permission request.
type ResolvePermission struct {
	SessionID    string
	PermissionID string
	Approved     bool
	Feedback     string
	AllowPattern string
}

// ResolvePermissionExact resolves a reviewed one-off permission only when the
// current pending request still exactly matches Snapshot. It has no allow,
// rule, or feedback field, so callers cannot create a permanent rule or inject
// text into the pending tool's result.
type ResolvePermissionExact struct {
	SessionID string
	Snapshot  PermissionDecisionSnapshot
	Approved  bool
}

// AddPermissionRule adds a natural-language rule to auto-mode while a
// permission request is pending. The request stays open — the user can
// still approve/deny. This is NOT "always allow this request".
type AddPermissionRule struct {
	SessionID    string
	PermissionID string
	Rule         string
}

// ResolveAskUser resolves a pending ask_user prompt.
type ResolveAskUser struct {
	SessionID string
	AskID     string
	Answers   []string
	// Responder says who answered (the user, an owner, an automation). It is
	// recorded with the tool result; zero means the caller did not say.
	Responder askuser.Responder
}

// ReloadPromptSources re-reads AGENTS.md, the skills index and the memory index
// and rebuilds the base system prompt.
//
// It exists as a bus command so a busy session can queue it as a barrier: the
// agent captures the system prompt when a run starts, so it can only be swapped
// at an idle point.
type ReloadPromptSources struct {
	SessionID string
}
