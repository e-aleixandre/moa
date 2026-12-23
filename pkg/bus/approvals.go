package bus

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/permission"
)

var (
	// ErrPermissionDecisionSnapshotMismatch means the pending request changed,
	// was replaced, or was resolved after a caller reviewed its snapshot.
	// It intentionally has no request details: those may be sensitive tool args.
	ErrPermissionDecisionSnapshotMismatch    = errors.New("permission decision snapshot no longer matches")
	ErrPermissionDecisionSnapshotUnavailable = errors.New("permission decision snapshot unavailable")
)

// ErrPermissionNotPending refuses a decision about a permission nobody waits on
// any more. Nothing was applied, not even its rule.
var ErrPermissionNotPending = errors.New("this permission is no longer waiting: it was already answered or its run ended")

// ApprovalManager manages pending permission and ask_user requests.
// Lives in SessionContext. Handlers delegate to it for resolve/lifecycle.
//
// Lock discipline: validate/extract under mu, then send responses and
// publish events OUTSIDE the lock to prevent deadlock/reentrancy.
//
// Response channels: both permission.Gate.askUser and askuser.Bridge
// create response channels with buffer size 1. The select{default:}
// pattern is therefore safe — the send always succeeds because the buffer
// guarantees space for exactly one response (the contract).
type ApprovalManager struct {
	mu    sync.Mutex
	perms map[string]*PendingPermission
	asks  map[string]*PendingAsk

	permBridgeCancel context.CancelFunc // nil when no perm bridge running
	askBridgeCancel  context.CancelFunc // nil when no ask bridge running

	idCounter atomic.Uint64
	bus       EventBus
	state     *StateMachine
	sid       string

	// runGen reports the current run generation, used to stamp pending
	// requests so ClearPending(gen) only clears orphans of the ended run and
	// not a newer run's live approval. Nil in standalone tests → gen 0.
	runGen *atomic.Uint64

	// asyncResolver accepts the answer to an asynchronous ask. The question
	// lives in a durable store, not here: this map only projects it.
	asyncResolver func(id string, answers []string, responder askuser.Responder) error
}

// currentGen returns the run generation a newly registered request belongs to.
func (am *ApprovalManager) currentGen() uint64 {
	if am.runGen == nil {
		return 0
	}
	return am.runGen.Load()
}

// PendingPermission tracks a single pending permission request.
type PendingPermission struct {
	ID           string
	ToolName     string
	Args         map[string]any
	AllowPattern string
	RunGen       uint64
	// RequestedAt is when the user was asked. It is the only honest answer to
	// "how long has this been waiting": the session's last-update time is when
	// something was last sent TO it, which an old session asking a new question
	// would report as hours of blockage.
	RequestedAt time.Time
	// seq is the order it was asked in: the oldest is shown and answered first.
	seq      uint64
	ctx      context.Context
	response chan<- permission.Response
	resolved bool
}

// waiting reports whether an answer would still reach the call that asked.
func (p *PendingPermission) waiting() bool {
	return !p.resolved && (p.ctx == nil || p.ctx.Err() == nil)
}

// PermissionDecisionSnapshot is the non-sensitive, exact identity of one
// pending permission request. It deliberately excludes raw Args and the raw
// allow pattern: callers can bind them by digest without exposing or persisting
// tool arguments outside the approval manager.
type PermissionDecisionSnapshot struct {
	PermissionID       string
	ToolName           string
	AllowPatternDigest string
	ArgsDigest         string
	RunGen             uint64
}

// PendingAsk tracks a single pending ask_user request.
type PendingAsk struct {
	ID        string
	Questions []AskQuestion
	// RequiresTap makes the request unanswerable by the voice relay.
	RequiresTap bool `json:"requires_tap"`
	RunGen      uint64
	// RequestedAt is when the question was asked (see PendingPermission).
	RequestedAt time.Time
	// Async marks a projection of a durable question (asynchronous ask_user).
	// It has no reply channel, blocks no run, and outlives the run that posted
	// it: only its answer, withdrawal or dismissal removes it.
	Async     bool
	CallAt    time.Time
	CallState string
	response  chan<- askuser.Reply
	resolved  bool
}

// NewApprovalManager creates an ApprovalManager.
func NewApprovalManager(bus EventBus, state *StateMachine, sid string) *ApprovalManager {
	return &ApprovalManager{
		perms: make(map[string]*PendingPermission),
		asks:  make(map[string]*PendingAsk),
		bus:   bus,
		state: state,
		sid:   sid,
	}
}

// ---------------------------------------------------------------------------
// Permission bridge
// ---------------------------------------------------------------------------

// StartPermissionBridge starts reading gate.Requests() and publishing
// PermissionRequested events. Call when a Gate is created.
func (am *ApprovalManager) StartPermissionBridge(sessionCtx context.Context, gate *permission.Gate) {
	ctx, cancel := context.WithCancel(sessionCtx)
	am.mu.Lock()
	am.permBridgeCancel = cancel
	am.mu.Unlock()

	go func() {
		for {
			select {
			case req, ok := <-gate.Requests():
				if !ok {
					return
				}
				// Random, like an asynchronous question's: an answer names this
				// request and never one of another session or of a later process.
				id := "perm_" + rand.Text()
				allowPattern := permission.GenerateAllowPattern(req.ToolName, req.Args)

				// Deep-copy args to avoid sharing mutable map across boundaries.
				argsCopy := copyArgs(req.Args)

				am.mu.Lock()
				am.perms[id] = &PendingPermission{
					ID:           id,
					ToolName:     req.ToolName,
					Args:         argsCopy,
					AllowPattern: allowPattern,
					RunGen:       am.currentGen(),
					RequestedAt:  time.Now(),
					seq:          am.idCounter.Add(1),
					ctx:          req.Ctx,
					response:     req.Response,
				}
				am.mu.Unlock()

				_ = am.state.Transition(StatePermission)
				am.bus.Publish(PermissionRequested{
					SessionID:    am.sid,
					RunGen:       am.currentGen(),
					ID:           id,
					ToolName:     req.ToolName,
					Args:         argsCopy,
					AllowPattern: allowPattern,
				})
				if !am.PermissionPending(id) {
					// It ended before it was announced, and so was its end.
					am.leavePermission()
					am.bus.Publish(PermissionResolved{SessionID: am.sid, ID: id})
				}
				if req.Ctx != nil {
					context.AfterFunc(req.Ctx, func() { am.withdrawPermission(id) })
				}
			case <-ctx.Done():
				return
			}
		}
	}()
}

// StopPermissionBridge stops the bridge and auto-denies all pending permissions.
// Used by SetPermissionMode(yolo) and runtime Close.
func (am *ApprovalManager) StopPermissionBridge() {
	am.mu.Lock()
	if am.permBridgeCancel != nil {
		am.permBridgeCancel()
		am.permBridgeCancel = nil
	}
	// Collect pending responses to send outside lock.
	var pendingResponses []chan<- permission.Response
	var pendingIDs []string
	for id, p := range am.perms {
		if !p.resolved {
			p.resolved = true
			pendingResponses = append(pendingResponses, p.response)
			pendingIDs = append(pendingIDs, id)
		}
		delete(am.perms, id)
	}
	am.mu.Unlock()

	// Auto-deny all pending outside lock. Channels are buffered(1).
	for _, resp := range pendingResponses {
		select {
		case resp <- permission.Response{Approved: false}:
		default:
		}
	}
	for _, id := range pendingIDs {
		am.bus.Publish(PermissionResolved{SessionID: am.sid, ID: id})
	}

	am.leavePermission()
}

// leavePermission hands control back to the run once nothing here blocks it: with
// several requests waiting, answering one leaves the session waiting on the rest.
func (am *ApprovalManager) leavePermission() {
	if am.state != nil {
		am.state.LeavePermission(am.hasBlockingPending)
	}
}

// withdrawPermission drops a request whose call was cancelled or timed out. Left
// in place it would stay first in line, and answering it would do nothing.
func (am *ApprovalManager) withdrawPermission(id string) {
	am.mu.Lock()
	_, ok := am.perms[id]
	delete(am.perms, id)
	am.mu.Unlock()
	if !ok {
		return
	}
	am.leavePermission()
	am.bus.Publish(PermissionResolved{SessionID: am.sid, ID: id})
}

// ResolvePermission answers one pending request. Only the first answer counts:
// any other, from another device or too late, gets ErrPermissionNotPending.
func (am *ApprovalManager) ResolvePermission(id string, approved bool, feedback, allow string) error {
	am.mu.Lock()
	p, ok := am.perms[id]
	if !ok || !p.waiting() {
		am.mu.Unlock()
		return ErrPermissionNotPending
	}
	p.resolved = true
	resp := p.response
	delete(am.perms, id)
	am.mu.Unlock()

	// Send response outside lock. Channel is buffered(1) — guaranteed to succeed.
	select {
	case resp <- permission.Response{
		Approved: approved,
		Feedback: feedback,
		Allow:    strings.TrimSpace(allow),
	}:
	default:
	}

	// State transition + publish outside lock.
	am.leavePermission()
	am.bus.Publish(PermissionResolved{SessionID: am.sid, ID: id})
	return nil
}

// PendingPermissionDecisionSnapshot returns the exact identity of the sole
// current permission request. A Pulse decision cannot choose among multiple
// requests, because a human review of "the pending permission" would then be
// ambiguous.
func (am *ApprovalManager) PendingPermissionDecisionSnapshot() (PermissionDecisionSnapshot, error) {
	am.mu.Lock()
	defer am.mu.Unlock()

	var pending *PendingPermission
	for _, p := range am.perms {
		if !p.waiting() {
			continue
		}
		if pending != nil {
			return PermissionDecisionSnapshot{}, ErrPermissionDecisionSnapshotUnavailable
		}
		pending = p
	}
	if pending == nil {
		return PermissionDecisionSnapshot{}, ErrPermissionDecisionSnapshotUnavailable
	}
	return permissionDecisionSnapshot(pending)
}

// ResolvePermissionExact resolves only the request represented by snapshot.
// Identity validation and removal happen while the approval map is locked, so
// a legacy UI resolution or a new run cannot turn a reviewed Pulse decision
// into a decision for another request. This one-off primitive intentionally
// sends no feedback, allow pattern, or other agent-visible text.
func (am *ApprovalManager) ResolvePermissionExact(snapshot PermissionDecisionSnapshot, approved bool) error {
	am.mu.Lock()
	p, ok := am.perms[snapshot.PermissionID]
	if !ok || !p.waiting() {
		am.mu.Unlock()
		return ErrPermissionDecisionSnapshotMismatch
	}
	current, err := permissionDecisionSnapshot(p)
	if err != nil || current != snapshot {
		am.mu.Unlock()
		return ErrPermissionDecisionSnapshotMismatch
	}
	p.resolved = true
	resp := p.response
	delete(am.perms, p.ID)
	am.mu.Unlock()

	select {
	case resp <- permission.Response{Approved: approved}:
	default:
	}

	am.leavePermission()
	am.bus.Publish(PermissionResolved{SessionID: am.sid, ID: p.ID})
	return nil
}

func permissionDecisionSnapshot(p *PendingPermission) (PermissionDecisionSnapshot, error) {
	if p == nil {
		return PermissionDecisionSnapshot{}, ErrPermissionDecisionSnapshotUnavailable
	}
	argsDigest, err := canonicalPermissionDigest(p.Args)
	if err != nil {
		return PermissionDecisionSnapshot{}, ErrPermissionDecisionSnapshotUnavailable
	}
	allowDigest, err := canonicalPermissionDigest(p.AllowPattern)
	if err != nil {
		return PermissionDecisionSnapshot{}, ErrPermissionDecisionSnapshotUnavailable
	}
	return PermissionDecisionSnapshot{
		PermissionID:       p.ID,
		ToolName:           p.ToolName,
		AllowPatternDigest: allowDigest,
		ArgsDigest:         argsDigest,
		RunGen:             p.RunGen,
	}, nil
}

// canonicalPermissionDigest uses encoding/json's deterministic map-key order
// to bind a full request without retaining raw argument values in callers or
// durable Pulse records.
func canonicalPermissionDigest(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return base64.RawURLEncoding.EncodeToString(digest[:]), nil
}

// ValidatePending checks that a permission request is currently pending and not resolved.
func (am *ApprovalManager) ValidatePending(id string) error {
	am.mu.Lock()
	defer am.mu.Unlock()
	if p, ok := am.perms[id]; !ok || !p.waiting() {
		return ErrPermissionNotPending
	}
	return nil
}

// PermissionPending reports whether this exact permission request is still
// waiting for a decision.
func (am *ApprovalManager) PermissionPending(id string) bool {
	return am.ValidatePending(id) == nil
}

// AskPending reports whether this exact ask_user request is still unanswered.
func (am *ApprovalManager) AskPending(id string) bool {
	am.mu.Lock()
	defer am.mu.Unlock()
	a, ok := am.asks[id]
	return ok && !a.resolved
}

// ---------------------------------------------------------------------------
// Ask user bridge
// ---------------------------------------------------------------------------

// StartAskBridge starts reading askBridge.Prompts(). Call once at session creation.
func (am *ApprovalManager) StartAskBridge(sessionCtx context.Context, bridge *askuser.Bridge) {
	ctx, cancel := context.WithCancel(sessionCtx)
	am.mu.Lock()
	am.askBridgeCancel = cancel
	am.mu.Unlock()

	go func() {
		for {
			select {
			case p, ok := <-bridge.Prompts():
				if !ok {
					return
				}
				id := fmt.Sprintf("ask_%d", am.idCounter.Add(1))
				questions := make([]AskQuestion, len(p.Questions))
				for i, q := range p.Questions {
					questions[i] = AskQuestion{Text: q.Text, Context: q.Context, Options: q.Options, Multiple: q.Multiple}
				}

				am.mu.Lock()
				am.asks[id] = &PendingAsk{
					ID:          id,
					Questions:   questions,
					RequiresTap: p.RequiresTap,
					RunGen:      am.currentGen(),
					RequestedAt: time.Now(),
					response:    p.Response,
				}
				am.mu.Unlock()

				// A pending ask_user blocks the run on the user exactly like a
				// permission prompt does, so surface the same StatePermission —
				// otherwise the session sits in StateRunning (a "working" blue in
				// the UI) while it's really waiting on an answer.
				if am.state != nil {
					_ = am.state.Transition(StatePermission)
				}
				am.bus.Publish(AskUserRequested{
					SessionID:   am.sid,
					RunGen:      am.currentGen(),
					ID:          id,
					Questions:   questions,
					RequiresTap: p.RequiresTap,
				})
			case <-ctx.Done():
				return
			}
		}
	}()
}

// SetAsyncAskResolver installs what accepts an answer to an asynchronous ask.
func (am *ApprovalManager) SetAsyncAskResolver(fn func(id string, answers []string, responder askuser.Responder) error) {
	am.mu.Lock()
	am.asyncResolver = fn
	am.mu.Unlock()
}

// AddAsync projects an open asynchronous question: visible to the UI, push,
// voice and the owner like any pending ask, without holding the session in
// StatePermission. It does not publish; the caller announces it.
func (am *ApprovalManager) AddAsync(info PendingAskInfo) {
	am.mu.Lock()
	defer am.mu.Unlock()
	am.asks[info.ID] = &PendingAsk{
		ID:          info.ID,
		Questions:   info.Questions,
		RequiresTap: info.RequiresTap,
		RequestedAt: info.RequestedAt,
		Async:       true,
		CallAt:      info.CallAt,
		CallState:   info.CallState,
	}
}

// DropAsync removes an asynchronous question's projection and reports whether
// it was there. The caller publishes AskUserResolved when it was.
func (am *ApprovalManager) DropAsync(id string) bool {
	am.mu.Lock()
	defer am.mu.Unlock()
	if a, ok := am.asks[id]; ok && a.Async {
		delete(am.asks, id)
		return true
	}
	return false
}

// AsyncAsks lists the open asynchronous questions, oldest first.
func (am *ApprovalManager) AsyncAsks() []PendingAskInfo {
	return am.openAsks(true)
}

// OpenAsks lists every open question, asynchronous or blocking, oldest first.
// PendingInfo shows only the oldest one; a reader that must see them all
// (a voice call answering by ID) lists them here.
func (am *ApprovalManager) OpenAsks() []PendingAskInfo {
	return am.openAsks(false)
}

func (am *ApprovalManager) openAsks(asyncOnly bool) []PendingAskInfo {
	am.mu.Lock()
	defer am.mu.Unlock()
	var out []PendingAskInfo
	for _, a := range am.asks {
		if !a.resolved && (a.Async || !asyncOnly) {
			out = append(out, askInfo(a))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].RequestedAt.Equal(out[j].RequestedAt) {
			return out[i].RequestedAt.Before(out[j].RequestedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// HasOpenAsync reports whether an asynchronous question is open.
func (am *ApprovalManager) HasOpenAsync() bool {
	am.mu.Lock()
	defer am.mu.Unlock()
	for _, a := range am.asks {
		if a.Async && !a.resolved {
			return true
		}
	}
	return false
}

func askInfo(a *PendingAsk) PendingAskInfo {
	return PendingAskInfo{ID: a.ID, Questions: a.Questions, RequiresTap: a.RequiresTap, RequestedAt: a.RequestedAt, Async: a.Async,
		CallAt: a.CallAt, CallState: a.CallState}
}

// ResolveAskUser resolves a pending ask_user request. responder says who
// answered; it is recorded with the tool result (zero means unknown).
func (am *ApprovalManager) ResolveAskUser(id string, answers []string, responder askuser.Responder) error {
	am.mu.Lock()
	p, ok := am.asks[id]
	if !ok {
		am.mu.Unlock()
		return fmt.Errorf("unknown ask request %q", id)
	}
	if p.resolved {
		am.mu.Unlock()
		return nil
	}
	// A confirmation is the user's alone: owner, automation, voice and any
	// kind this code does not know are refused before anything is consumed.
	// The user includes a remote MCP client they connected (Kind user, Via
	// mcp:<client>): it acts as them, with its name on the answer.
	// Checked under the same lock that consumes the request, so contenders
	// have a single winner and a rejected one leaves the request pending.
	if p.RequiresTap && responder.Kind != askuser.ResponderUser {
		am.mu.Unlock()
		return askuser.ErrRequiresTap
	}
	if p.Async {
		resolver := am.asyncResolver
		am.mu.Unlock()
		if resolver == nil {
			return fmt.Errorf("ask request %q cannot be answered here", id)
		}
		// The durable acceptance (and the projection drop) belong to the owner
		// of the store, outside this lock.
		return resolver(id, answers, responder)
	}
	if len(answers) != len(p.Questions) {
		am.mu.Unlock()
		return fmt.Errorf("expected %d answers, got %d", len(p.Questions), len(answers))
	}
	p.resolved = true
	resp := p.response
	delete(am.asks, id)
	am.mu.Unlock()

	// Send response outside lock. Channel is buffered(1).
	select {
	case resp <- askuser.Reply{Answers: answers, Responder: responder}:
	default:
	}

	// Mirror permission resolution: the ask blocked the run in StatePermission,
	// so hand control back to StateRunning now that it's answered.
	am.leavePermission()
	am.bus.Publish(AskUserResolved{SessionID: am.sid, ID: id})
	return nil
}

// ClearPending auto-denies pending permissions and removes pending asks
// orphaned by the ended run, publishing Resolved events so no stale modal
// survives. Called when a run ends: a normal resolve already removed its entry
// before the run finished, so this only fires for approvals orphaned by an
// abort — which would otherwise reappear on every reconnect via PendingInfo.
//
// gen is the generation of the ended run. Permissions from that run or an
// earlier one are cleared, while asks must belong to the exact generation: a
// delayed RunEnded must not clear an ask from any other run.
func (am *ApprovalManager) ClearPending(gen uint64) {
	am.mu.Lock()
	var permResponses []chan<- permission.Response
	var permIDs []string
	for id, p := range am.perms {
		if p.RunGen > gen {
			continue // belongs to a newer run — leave it live
		}
		if !p.resolved {
			p.resolved = true
			permResponses = append(permResponses, p.response)
			permIDs = append(permIDs, id)
		}
		delete(am.perms, id)
	}
	var askIDs []string
	for id, a := range am.asks {
		if a.Async {
			continue // a durable question outlives the run that posted it
		}
		if a.RunGen != gen {
			continue // belongs to another run — leave it live
		}
		if !a.resolved {
			a.resolved = true
			askIDs = append(askIDs, id)
		}
		delete(am.asks, id)
	}
	am.mu.Unlock()

	// Unblock permission goroutines, then clear the UI. Channels are buffered(1),
	// so the sends never block.
	for _, resp := range permResponses {
		select {
		case resp <- permission.Response{Approved: false}:
		default:
		}
	}
	// Do not inject an ask answer: after RunEnded, that run can no longer be
	// waiting for its own ask. A live ask is resolved only by the user or by
	// cancellation of its context.
	for _, id := range permIDs {
		am.bus.Publish(PermissionResolved{SessionID: am.sid, ID: id})
	}
	for _, id := range askIDs {
		am.bus.Publish(AskUserResolved{SessionID: am.sid, ID: id})
	}
}

// ---------------------------------------------------------------------------
// Queries
// ---------------------------------------------------------------------------

// PendingApprovalInfo is returned by GetPendingApproval for WS init data.
type PendingApprovalInfo struct {
	// Permission is the oldest one waiting, the one a client shows; Permissions
	// are all of them, oldest first.
	Permission  *PendingPermissionInfo  `json:"permission,omitempty"`
	Permissions []PendingPermissionInfo `json:"permissions,omitempty"`
	Ask         *PendingAskInfo         `json:"ask,omitempty"`
}

// PendingPermissionInfo describes a pending permission request.
type PendingPermissionInfo struct {
	ID           string         `json:"id"`
	ToolName     string         `json:"tool_name"`
	Args         map[string]any `json:"args"`
	AllowPattern string         `json:"allow_pattern"`
	// RequestedAt is when it started waiting. Additive: a client that does not
	// know the field is unaffected.
	RequestedAt time.Time `json:"requested_at,omitzero"`
}

// PendingAskInfo describes a pending ask_user request.
type PendingAskInfo struct {
	ID          string        `json:"id"`
	Questions   []AskQuestion `json:"questions"`
	RequiresTap bool          `json:"requires_tap,omitempty"`
	RequestedAt time.Time     `json:"requested_at,omitzero"`
	// Async marks a durable question that does not block the session.
	// Additive: a client that does not know the field is unaffected.
	Async bool `json:"async,omitempty"`
	// CallAt is when an unanswered asynchronous question calls the user, and
	// CallState where that escalation is (pending, calling, missed...).
	// Additive; both as of the projection.
	CallAt    time.Time `json:"call_at,omitzero"`
	CallState string    `json:"call_state,omitempty"`
}

// hasBlockingPending excludes durable async questions, which survive Stop.
func (am *ApprovalManager) hasBlockingPending() bool {
	am.mu.Lock()
	defer am.mu.Unlock()
	for _, p := range am.perms {
		if p.waiting() {
			return true
		}
	}
	for _, a := range am.asks {
		if !a.resolved && !a.Async {
			return true
		}
	}
	return false
}

// PendingInfo returns the current pending approval state.
func (am *ApprovalManager) PendingInfo() PendingApprovalInfo {
	am.mu.Lock()
	defer am.mu.Unlock()
	var info PendingApprovalInfo
	waiting := make([]*PendingPermission, 0, len(am.perms))
	for _, p := range am.perms {
		if p.waiting() {
			waiting = append(waiting, p)
		}
	}
	slices.SortFunc(waiting, func(a, b *PendingPermission) int { return cmp.Compare(a.seq, b.seq) })
	for _, p := range waiting {
		info.Permissions = append(info.Permissions, PendingPermissionInfo{
			ID:           p.ID,
			ToolName:     p.ToolName,
			Args:         p.Args,
			AllowPattern: p.AllowPattern,
			RequestedAt:  p.RequestedAt,
		})
	}
	if len(info.Permissions) > 0 {
		first := info.Permissions[0]
		info.Permission = &first
	}
	// Deterministic with several: the oldest, so a snapshot does not flicker.
	var oldest *PendingAsk
	for _, a := range am.asks {
		if a.resolved {
			continue
		}
		if oldest == nil || a.RequestedAt.Before(oldest.RequestedAt) ||
			(a.RequestedAt.Equal(oldest.RequestedAt) && a.ID < oldest.ID) {
			oldest = a
		}
	}
	if oldest != nil {
		ai := askInfo(oldest)
		info.Ask = &ai
	}
	return info
}

// ---------------------------------------------------------------------------
// Lifecycle
// ---------------------------------------------------------------------------

// copyArgs creates a shallow copy of an args map. Sufficient for tool args
// which are string/number/bool values (no nested mutable containers).
func copyArgs(args map[string]any) map[string]any {
	if args == nil {
		return nil
	}
	cp := make(map[string]any, len(args))
	for k, v := range args {
		cp[k] = v
	}
	return cp
}

// Stop stops all bridges. Called by runtime.Close().
func (am *ApprovalManager) Stop() {
	am.StopPermissionBridge()
	am.mu.Lock()
	if am.askBridgeCancel != nil {
		am.askBridgeCancel()
		am.askBridgeCancel = nil
	}
	am.mu.Unlock()
}
