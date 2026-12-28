// handlers_run.go contains bus handlers for the corresponding session concerns.

package bus

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/e-aleixandre/moa/pkg/agent"
	"github.com/e-aleixandre/moa/pkg/core"
)

type handlerSharedState struct {
	autoVerifyCount  atomic.Int32
	autoVerifyCancel atomic.Pointer[context.CancelFunc]
}

func newHandlerSharedState() *handlerSharedState { return &handlerSharedState{} }

func (s *handlerSharedState) cancelAutoVerify() {
	if fn := s.autoVerifyCancel.Swap(nil); fn != nil {
		(*fn)()
	}
}

func registerRuntimeSubscriptions(sctx *SessionContext) {
	b := sctx.Bus

	// Background jobs can continue after the foreground agent reaches idle.
	// Keep their lifecycle in the runtime so headless callers can wait for the
	// same complete result chain that interactive frontends observe.
	b.Subscribe(func(e SubagentStarted) { sctx.trackBackgroundEvent(e) })
	b.Subscribe(func(e SubagentEnded) { sctx.trackBackgroundEvent(e) })
	b.Subscribe(func(e BashJobStarted) { sctx.trackBackgroundEvent(e) })
	b.Subscribe(func(e BashJobSettled) { sctx.trackBackgroundEvent(e) })

	// A message ID is claimed only while its send is in flight. The
	// announcement is published from the append point, so by the time it
	// arrives the message is in history and history alone keeps the ID taken:
	// drop the claim, otherwise the claim map would grow for the whole life of
	// the session (see reserveMsgID).
	b.Subscribe(func(e UserMessageAppended) { sctx.releaseMsgID(e.MsgID) })

}

func registerRunControlHandlers(sctx *SessionContext) {
	b := sctx.Bus

	abortRun := func(expectedGen uint64, discardedOut *[]core.SteerItem, stopID string) error {
		sctx.abortMu.Lock()
		defer sctx.abortMu.Unlock()
		if expectedGen != 0 && sctx.RunGenAtomic.Load() != expectedGen {
			return ErrSessionBusy
		}
		// Claim the queue before anything cancels the run. Once cancelled, the
		// run's own unwind clears whatever is still queued and reports no steer
		// IDs, so a later claim would find it empty: the client could not
		// restore its text and a task notice would be left as sent. Every
		// producer enqueues under abortMu, so nothing is added after this claim;
		// a steer the run drains concurrently crosses into history and is not
		// returned, so clients must not restore and send it a second time.
		discarded := sctx.Agent.CancelSteer()
		// Cancel the bus context before the agent's own. The run settles as
		// cancelled only if its bus context is already done when it decides;
		// cancelling the agent first lets it unwind and settle as an error.
		sctx.cancelRun(ErrStopByUser)
		sctx.Agent.Abort()
		// Normally the admitted run settles its own state. An orphan has no
		// terminal callback left to do so. abortMu excludes new admissions;
		// runInFlight also covers a run not yet inside Agent.Send or still
		// publishing its terminal result, where IsRunning alone is not enough.
		if sctx.State != nil && !sctx.runInFlight() && !sctx.Agent.IsRunning() &&
			!sctx.Compacting() && !sctx.manualVerifyRunning && !sctx.quiescenceBlocked() &&
			(sctx.Approvals == nil || !sctx.Approvals.hasBlockingPending()) &&
			(sctx.SecretBroker == nil || len(sctx.SecretBroker.Pending()) == 0) {
			if state := sctx.State.Current(); state == StateRunning || state == StatePermission {
				_ = sctx.State.Transition(StateIdle)
			}
		}
		if discardedOut != nil {
			*discardedOut = discarded
		}
		sctx.Bus.Publish(SteersCanceled{
			SessionID:     sctx.SessionID,
			AttachmentIDs: steerAttachmentIDs(discarded),
			SteerIDs:      visibleSteerIDs(discarded),
			StopID:        stopID,
			Incoming:      incomingSteers(discarded),
		})
		return nil
	}
	b.OnCommand(func(AbortRun) error {
		return abortRun(0, nil, "")
	})
	b.OnCommand(func(cmd CancelBackgroundCompaction) error {
		bg, ok := sctx.Agent.(interface{ CancelBackgroundCompaction() bool })
		cancelled := ok && bg.CancelBackgroundCompaction()
		if cmd.Cancelled != nil {
			*cmd.Cancelled = cancelled
		}
		return nil
	})
	b.OnCommand(func(cmd AbortAndRecall) error {
		return abortRun(cmd.RunGen, cmd.DiscardedSteers, cmd.StopID)
	})

	b.OnCommand(func(cmd SteerAgent) error {
		sctx.abortMu.Lock()
		defer sctx.abortMu.Unlock()
		if cmd.RefuseQuestion && sctx.State != nil && sctx.State.Current() == StatePermission {
			return ErrSessionQuestion
		}
		if sctx.alreadyAccepted(cmd.Once, cmd.MsgID) {
			return ErrMessageAlreadyAccepted
		}
		// Centralize the ID invariant: every queued steer has a stable ID even
		// if a caller (CLI, internal) forgot to mint one.
		if cmd.ID == "" {
			cmd.ID = core.NewSteerID()
		}
		item := core.SteerItem{ID: cmd.ID, Text: cmd.Text, Custom: cmd.Custom, MsgID: cmd.MsgID, Content: cmd.Content, Internal: cmd.Internal, Redirect: cmd.Redirect}
		if err := trySteer(sctx.Agent, item); err != nil {
			return err
		}
		announceIncoming(sctx, item)
		// Kick the pump after enqueuing. While a run is in flight this is a
		// no-op (the running agent drains the steer at its next turn boundary);
		// but if the session is idle — e.g. the serve layer observed a
		// non-empty queue and steered, then the pump drained it to idle in
		// between — this delivers the otherwise-orphaned steer as a new run.
		requestPump(sctx)
		return nil
	})

	b.OnCommand(func(cmd QueueCommand) error {
		sctx.abortMu.Lock()
		defer sctx.abortMu.Unlock()
		if cmd.ID == "" {
			cmd.ID = core.NewSteerID()
		}
		// A barrier carries the raw command line in both Command (the executable
		// form) and Text (display). It is never injected as a message.
		if err := trySteer(sctx.Agent, core.SteerItem{ID: cmd.ID, Text: cmd.Raw, Command: cmd.Raw}); err != nil {
			return err
		}
		sctx.Bus.Publish(CommandQueued{SessionID: sctx.SessionID, ID: cmd.ID, Raw: cmd.Raw})
		// Kick the pump after enqueuing (same orphan-race close as SteerAgent):
		// if the session was busy when the caller classified it but the run's
		// RunEnded drained an empty queue before this barrier landed, the pump
		// would never revisit it. A no-op while a run is in flight; at idle it
		// executes the barrier at once.
		requestPump(sctx)
		return nil
	})
}

func registerCancelSteerHandler(sctx *SessionContext) {
	b := sctx.Bus
	b.OnCommand(func(cmd RedirectQueue) error {
		redirector, ok := sctx.Agent.(interface{ RedirectQueued() []string })
		if !ok {
			return nil
		}
		ids := redirector.RedirectQueued()
		if cmd.Redirected != nil {
			*cmd.Redirected = ids
		}
		if len(ids) > 0 {
			sctx.Bus.Publish(SteersRedirected{SessionID: sctx.SessionID, SteerIDs: ids})
		}
		return nil
	})
	b.OnCommand(func(cmd WithdrawSteer) error {
		agent, ok := sctx.Agent.(interface {
			WithdrawSteer(id string) (core.SteerItem, bool)
		})
		if !ok {
			return nil
		}
		if item, ok := agent.WithdrawSteer(cmd.SteerID); ok {
			dropped := []core.SteerItem{item}
			sctx.Bus.Publish(SteersCanceled{SessionID: sctx.SessionID, AttachmentIDs: steerAttachmentIDs(dropped), SteerIDs: visibleSteerIDs(dropped)})
		}
		return nil
	})
	b.OnCommand(func(cmd CancelSteer) error {
		// A recall hands back what was written; incoming items (events, task
		// notices, reports) stay queued for the run, untouched.
		discarded := sctx.Agent.RecallSteers()
		if cmd.DiscardedSteers != nil {
			*cmd.DiscardedSteers = discarded
		}
		// Broadcast the invalidation so every client of this session clears its
		// queued chips (the queue is shared/authoritative).
		sctx.Bus.Publish(SteersCanceled{
			SessionID:     sctx.SessionID,
			AttachmentIDs: steerAttachmentIDs(discarded),
			SteerIDs:      visibleSteerIDs(discarded),
			RecallID:      cmd.RecallID,
		})
		return nil
	})
}

// announceIncoming tells the session's clients that an incoming item (see
// core.SteerItem.IsIncoming) joined the queue: unlike the owner's own steers,
// no client queued it, so without this it would only show after a reconnect.
// Called under abortMu, so it cannot trail the SteersCanceled of a Stop that
// withdraws it.
func announceIncoming(sctx *SessionContext, item core.SteerItem) {
	if !item.IsIncoming() {
		return
	}
	sctx.Bus.Publish(SteerQueued{SessionID: sctx.SessionID, ID: item.ID, Text: item.Text, Incoming: true, Custom: item.Custom})
}

func incomingSteers(items []core.SteerItem) []core.SteerItem {
	var out []core.SteerItem
	for _, item := range items {
		if item.IsIncoming() {
			out = append(out, item)
		}
	}
	return out
}

func visibleSteerIDs(items []core.SteerItem) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		if !item.Internal {
			ids = append(ids, item.ID)
		}
	}
	return ids
}

func registerRunPromptHandlers(sctx *SessionContext, shared *handlerSharedState) {
	b := sctx.Bus
	autoVerifyCount := &shared.autoVerifyCount
	cancelAutoVerify := shared.cancelAutoVerify
	b.OnCommand(func(cmd SendPrompt) error {
		sctx.abortMu.Lock()
		defer sctx.abortMu.Unlock()
		if cmd.RefuseQuestion && sctx.State != nil && sctx.State.Current() == StatePermission {
			return ErrSessionQuestion
		}
		once := cmd.Once && (cmd.Custom == nil || announcedPromptSource(cmd.Custom))
		if sctx.alreadyAccepted(once, cmd.MsgID) {
			return ErrMessageAlreadyAccepted
		}
		// A typed prompt is a human attempt: after a failed compaction save it
		// is what may resume the session, once its state is saved again.
		if cmd.Custom == nil {
			if err := reconcileStorage(sctx); err != nil {
				return err
			}
		}
		// IdleOnly is decided here, under the same lock that converts prompts
		// into steers and that the pump takes before starting a queued run: a
		// caller checking idleness from outside could only observe a snapshot
		// that a concurrent send invalidates before its own Execute lands.
		if cmd.IdleOnly {
			if sctx.State != nil {
				if state := sctx.State.Current(); state == StateRunning && cmd.InterruptWait {
					id := cmd.SteerID
					if id == "" {
						id = core.NewSteerID()
					}
					accepted, err := sctx.Agent.TrySteerIfWaiting(core.SteerItem{ID: id, Text: cmd.Text, Custom: cmd.Custom, MsgID: customMsgID(cmd), Internal: true})
					if err != nil {
						return err
					}
					if !accepted {
						return ErrNotIdle
					}
					if cmd.AcceptedSteerID != nil {
						*cmd.AcceptedSteerID = id
					}
					requestPump(sctx)
					return nil
				} else if state == StateRunning || state == StatePermission {
					return ErrNotIdle
				}
			}
			if sctx.Agent.QueueLen() > 0 {
				return ErrNotIdle
			}
			if (cmd.AllowBackgroundWork && !cmd.InterruptVerification && (sctx.AutoVerifying() || sctx.GoalVerifying())) ||
				(!cmd.AllowBackgroundWork && sctx.hasBackgroundWork()) {
				return ErrNotIdle
			}
		}
		// Strict-order gate (INV-2): a genuine user prompt must not start a run
		// while the queue rail holds pending items — it would jump ahead of a
		// queued barrier/steer. Convert it into a steer at the tail of the queue
		// instead, preserving send order; the pump delivers it in turn. Internal
		// producers (the goal loop, auto-verify) are exempt: they are the
		// machinery the queue is waiting on, not new user turns, and steering
		// them would strip their Custom source.
		if !isInternalPromptSource(cmd.Custom) && (sctx.Agent.QueueLen() > 0 || (cmd.AcceptedSteerID != nil && activePromptRun(sctx))) {
			id := cmd.SteerID
			if id == "" {
				id = core.NewSteerID()
			}
			custom := cmd.Custom
			if custom == nil {
				custom = core.HumanSessionMentionsCustom(cmd.HumanMentions)
			}
			item := core.SteerItem{ID: id, Text: cmd.Text, Custom: custom, MsgID: customMsgID(cmd), Redirect: cmd.Redirect}
			if once {
				item.MsgID = cmd.MsgID
			}
			if err := trySteer(sctx.Agent, item); err != nil {
				return err
			}
			announceIncoming(sctx, item)
			// Report the identity on the STEER rail: a chip ID must never be
			// reported as a message ID, or the caller reconciles the wrong rail
			// (the chip would be dropped and a phantom message kept).
			if cmd.AcceptedSteerID != nil {
				*cmd.AcceptedSteerID = id
			}
			if cmd.AcceptedMsgID != nil {
				*cmd.AcceptedMsgID = ""
			}
			// Always kick the pump after enqueuing: this closes the orphan-steer
			// race where the pump drained the queue empty between our QueueLen
			// read and this Steer. A coalesced pump pass guarantees our steer is
			// delivered (immediately if idle, or on the current run's RunEnded).
			requestPump(sctx)
			return nil
		}
		// Reset auto-verify counter on user-initiated prompts.
		if cmd.Custom == nil || cmd.Custom["source"] != "auto_verify" {
			autoVerifyCount.Store(0)
			cancelAutoVerify()
		}
		// A genuine user prompt (not the goal loop's own relaunch) aborts any
		// in-flight goal verification so stale build/tests don't run against the
		// new run's edits. The goal's first kick counts as goal machinery here:
		// only its reporting identity differs from a relaunch.
		if !isGoalPromptSource(cmd.Custom) {
			if sctx.cancelGoalVerify != nil {
				sctx.cancelGoalVerify()
			}
		}
		// Pre-mint the user message's ID so the prompt is announced live
		// (UserMessageAppended, emitted by the agent when the message actually
		// lands in history) under the same identity clients dedup by. Prompts
		// carrying Custom metadata are usually internal producers (goal/auto-
		// verify/schedule) or notifications (subagent/bash) with their own
		// rendering. Secret batches are the exception: their trusted metadata
		// drives the live secret card.
		//
		// The claim happens HERE, at the point the run is accepted, not in the
		// caller: only an atomic check-and-claim keeps two concurrent sends with
		// the same client-supplied ID from both landing under it (see
		// reserveMsgID). The effective ID goes back through AcceptedMsgID.
		msgID := cmd.MsgID
		// An event prompt carrying its own ID claims it too: it is announced, and
		// the announcement is what releases the claim once it is in history.
		claimed := cmd.Custom == nil || customMsgID(cmd) != "" || (once && cmd.MsgID != "")
		if claimed {
			msgID = sctx.reserveMsgID(msgID)
			if cmd.AcceptedMsgID != nil {
				*cmd.AcceptedMsgID = msgID
			}
		}
		if err := startPromptRun(sctx, cmd.Text, originFromCustom(cmd.Custom), cmd.Custom, cmd.OnHumanAdmission, func(ctx context.Context) ([]core.AgentMessage, error) {
			// Landed or not (a Stop can precede it), the claim has done its job.
			defer sctx.releaseMsgID(msgID)
			if cmd.Custom != nil {
				if announcedPromptSource(cmd.Custom) {
					// Announced: these are turns the user did not type, and the
					// open transcript has to show them the moment they land.
					if claimed {
						return sctx.Agent.SendWithMsgIDCustom(ctx, cmd.Text, msgID, cmd.Custom)
					}
					return sctx.Agent.SendWithCustomAnnounced(ctx, cmd.Text, cmd.Custom)
				}
				return sctx.Agent.SendWithCustom(ctx, cmd.Text, cmd.Custom)
			}
			if receipt := core.HumanSessionMentionsCustom(cmd.HumanMentions); receipt != nil {
				return sctx.Agent.SendWithMsgIDCustom(ctx, cmd.Text, msgID, receipt)
			}
			if msgID != "" {
				return sctx.Agent.SendWithMsgID(ctx, cmd.Text, msgID)
			}
			return sctx.Agent.Send(ctx, cmd.Text)
		}); err != nil {
			// The prompt never ran, so its ID was never shown as delivered:
			// give it back rather than burning it for the session.
			if claimed {
				sctx.releaseMsgID(msgID)
			}
			return err
		}
		return nil
	})

	b.OnCommand(func(cmd ContinueRun) error {
		sctx.abortMu.Lock()
		defer sctx.abortMu.Unlock()
		if err := reconcileStorage(sctx); err != nil {
			return err
		}
		if sctx.Agent.QueueLen() > 0 {
			return ErrNotIdle
		}
		// Only a conversation the loop itself would have gone on from is
		// continued: after the model's own final reply there is nothing owed.
		if !agent.OwesContinuation(sctx.Agent.Messages()) {
			return ErrNothingToContinue
		}
		return startRunWithOrigin(sctx, "continue", RunOrigin{Explicit: true, Source: cmd.Source}, sctx.Agent.Continue)
	})

	b.OnCommand(func(cmd SendPromptWithContent) error {
		sctx.abortMu.Lock()
		defer sctx.abortMu.Unlock()
		if sctx.alreadyAccepted(cmd.Once, cmd.MsgID) {
			return ErrMessageAlreadyAccepted
		}
		if err := reconcileStorage(sctx); err != nil {
			return err
		}
		// Strict-order gate (INV-2): queue behind pending items instead of
		// jumping ahead. Content sends are always user-initiated, so no source
		// exemption applies.
		if sctx.Agent.QueueLen() > 0 || (cmd.AcceptedSteerID != nil && activePromptRun(sctx)) {
			id := cmd.SteerID
			if id == "" {
				id = core.NewSteerID()
			}
			// Carry the plain text alongside the content blocks: the Steered
			// event (and every client rendering it) shows Text, so a queued
			// send with attachments would otherwise surface as an empty chip.
			item := core.SteerItem{ID: id, Text: contentText(cmd.Content), Content: cmd.Content, Custom: promptCustom(cmd.Custom, cmd.HumanMentions), Redirect: cmd.Redirect}
			if cmd.Once {
				item.MsgID = cmd.MsgID
			}
			if err := trySteer(sctx.Agent, item); err != nil {
				return err
			}
			if cmd.AcceptedSteerID != nil {
				*cmd.AcceptedSteerID = id
			}
			if cmd.AcceptedMsgID != nil {
				*cmd.AcceptedMsgID = ""
			}
			requestPump(sctx) // close the orphan-steer race (see SendPrompt)
			return nil
		}
		// User-initiated content send resets auto-verify counter.
		autoVerifyCount.Store(0)
		cancelAutoVerify()
		// Also abort any in-flight goal verification (stale build/tests).
		if sctx.cancelGoalVerify != nil {
			sctx.cancelGoalVerify()
		}
		label := "content"
		if len(cmd.Content) > 0 && cmd.Content[0].Text != "" {
			label = cmd.Content[0].Text
		}
		// Reserve this send's native bytes in the inflight ledger BEFORE the run
		// goroutine starts: SendWithContent appends to history asynchronously, so
		// without the reservation a concurrent send (steering, since we just
		// reserved the run slot) could read the quota before these bytes are
		// countable in history and admit content past the per-session cap.
		// SendWithContent settles it once the message lands (or releases it if
		// the send never runs); if startRun itself fails, release it here.
		nativeBytes := core.NativeDocBytes(cmd.Content)
		sctx.Agent.ReserveNativeDocBytes(nativeBytes)
		// Claim the message identity atomically with accepting the run — see
		// the SendPrompt handler.
		msgID := sctx.reserveMsgID(cmd.MsgID)
		if cmd.AcceptedMsgID != nil {
			*cmd.AcceptedMsgID = msgID
		}
		if err := startPromptRun(sctx, label, originFromCustom(cmd.Custom), cmd.Custom, cmd.OnHumanAdmission, func(ctx context.Context) ([]core.AgentMessage, error) {
			defer sctx.releaseMsgID(msgID)
			if custom := promptCustom(cmd.Custom, cmd.HumanMentions); custom != nil {
				return sctx.Agent.SendWithContentCustomAnnounced(ctx, cmd.Content, msgID, custom)
			}
			return sctx.Agent.SendWithContentAnnounced(ctx, cmd.Content, msgID)
		}); err != nil {
			sctx.Agent.ReleaseNativeDocBytes(nativeBytes)
			sctx.releaseMsgID(msgID)
			return err
		}
		return nil
	})

}

func registerAppendHandler(sctx *SessionContext) {
	b := sctx.Bus
	b.OnCommand(func(cmd AppendToConversation) error {
		return sctx.Agent.AppendMessage(cmd.Message)
	})
	b.OnCommand(func(cmd AppendRecord) error {
		return sctx.Agent.AppendRecord(cmd.Message)
	})

}

func registerRunReactors(sctx *SessionContext) {
	b := sctx.Bus
	// -------------------------------------------------------------------
	// ContextUpdated reactor — publishes context usage after state changes
	// -------------------------------------------------------------------

	publishContextUpdate := func() {
		if pct, ok := nativeContextPercent(sctx.Agent); ok {
			sctx.Bus.Publish(ContextUpdated{SessionID: sctx.SessionID, Percent: pct})
			return
		}
		model := sctx.Agent.Model()
		if model.MaxInput <= 0 {
			return
		}
		msgs := sctx.Agent.Messages()
		est := core.EstimateContextTokens(msgs, "", nil, sctx.Agent.CompactionEpoch())
		pct := (est.Tokens * 100) / model.MaxInput
		if pct > 100 {
			pct = 100
		}
		sctx.Bus.Publish(ContextUpdated{SessionID: sctx.SessionID, Percent: pct})
	}
	b.Subscribe(func(e RunEnded) { publishContextUpdate() })
	b.Subscribe(func(e CommandExecuted) { publishContextUpdate() })
	b.Subscribe(func(e ConfigChanged) { publishContextUpdate() })

	// -------------------------------------------------------------------
	// CacheUsageUpdated reactor — the cache summary can only change when a
	// turn closes, so RunEnded is its whole trigger. The TreeSyncer runs on
	// SubscribeAll, which is delivered before typed subscribers, so the turn
	// that just ended is already in the display projection this reads.
	// -------------------------------------------------------------------
	b.Subscribe(func(e RunEnded) {
		sctx.Bus.Publish(CacheUsageUpdated{
			SessionID: sctx.SessionID,
			Summary:   sctx.cacheUsage(),
		})
	})

	// Queue pump: at every idle point, drain the unified queue rail — execute
	// queued barrier commands and start runs for trailing steers. RunEnded is
	// the normal idle signal; the manual compact/verify paths call requestPump
	// directly (they hold the session busy without a run). requestPump coalesces
	// the signals (and a barrier that itself ends a run) into one non-overlapping
	// pass. On a user abort the agent clears its own steer buffer as the
	// cancelled run ends, so an aborted run's RunEnded simply finds an empty
	// queue here — nothing to guard against.
	b.Subscribe(func(e RunEnded) { requestPump(sctx) })

	// When goal mode ends, drain any barriers/steers that were enqueued while
	// the pump was abstaining (it yields the idle slot to the goal driver). The
	// goal's final RunEnded is not a reliable trigger: its async subscribers may
	// see Goal.Active()==true when the pump reactor runs, so it could abstain
	// and then no further idle signal would arrive. GoalEnded fires after the
	// driver clears goal state, closing that gap.
	b.Subscribe(func(e GoalEnded) { requestPump(sctx) })

	// -------------------------------------------------------------------
	// SessionCostUpdated reactor — accumulates the session's USD spend from
	// the main run (RunEnded.Cost) and each subagent (SubagentEnded.CostUSD),
	// so every reader reports the same figure from one source of truth.
	// -------------------------------------------------------------------
	b.Subscribe(func(e RunEnded) {
		if e.Cost == 0 {
			return
		}
		total := e.costTotal
		if !e.costAdded {
			total = sctx.addSessionCost(e.Cost)
		}
		sctx.Bus.Publish(SessionCostUpdated{SessionID: sctx.SessionID, TotalUSD: total, RunUSD: e.Cost, persistLater: e.costAdded})
	})
	b.Subscribe(func(e SubagentEnded) {
		delta := e.NewCostUSD()
		if delta == 0 {
			return
		}
		total := sctx.addSessionCost(delta)
		sctx.Bus.Publish(SessionCostUpdated{SessionID: sctx.SessionID, TotalUSD: total, RunUSD: delta})
		// RunEnded.Cost charges the goal with the parent's own spend only; a
		// child's goes to the activation of the run that launched it.
		if sctx.Goal != nil && e.GoalActivation != 0 {
			sctx.Goal.AddSpentForActivation(e.GoalActivation, delta)
		}
	})
	// A background summary is charged once, here, at the rates that wrote it:
	// never through RunEnded (its run may have ended long before) nor through
	// its completion event. The goal activation it was started under is
	// charged too, never a replacement one.
	b.Subscribe(func(e CompactionUsage) {
		if e.Pricing == nil {
			return
		}
		cost := e.Pricing.Cost(e.Usage)
		if cost <= 0 {
			return
		}
		total := sctx.addSessionCost(cost)
		sctx.Bus.Publish(SessionCostUpdated{SessionID: sctx.SessionID, TotalUSD: total, RunUSD: cost})
		if sctx.Goal != nil && e.GoalActivation != 0 {
			sctx.Goal.AddSpentForActivation(e.GoalActivation, cost)
		}
	})
	// A keep-alive ping is spent outside any run, so it is charged here.
	b.Subscribe(func(e KeepAliveUsage) {
		if e.CostUSD <= 0 {
			return
		}
		total := sctx.addSessionCost(e.CostUSD)
		sctx.Bus.Publish(SessionCostUpdated{SessionID: sctx.SessionID, TotalUSD: total, RunUSD: e.CostUSD, persistLater: true})
	})
	b.Subscribe(func(e CompactionEnded) {
		// Automatic compactions are bridged from the running agent and their
		// usage is already folded into RunEnded.Cost.
		if e.CostIncludedInRun || sctx.Agent == nil || e.Payload == nil || e.Payload.Usage == nil {
			return
		}
		// The summarizing model's rates, carried by the payload.
		pricing := e.Payload.Pricing
		if pricing == nil {
			return
		}
		cost := pricing.Cost(*e.Payload.Usage)
		if cost <= 0 {
			return
		}
		total := sctx.addSessionCost(cost)
		sctx.Bus.Publish(SessionCostUpdated{SessionID: sctx.SessionID, TotalUSD: total, RunUSD: cost})
	})

	// Clear approvals orphaned by an aborted run so no stale modal lingers.
	// Pass the ended run's generation so a newer run's live approval (from an
	// immediately re-sent prompt) is spared.
	b.Subscribe(func(e RunEnded) {
		if sctx.Approvals != nil {
			sctx.Approvals.ClearPending(e.RunGen)
		}
	})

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

// goalIterationMarkerText formats an iteration verdict for the persistent goal
// marker, matching the wording the frontends use for the live event so the

// startRunWithOrigin starts a run carrying its provenance. The origin is
// recorded between claiming the slot and launching — both under abortMu — so a
// failed reservation cannot leave it behind for an unrelated run to pick up.
func startRunWithOrigin(sctx *SessionContext, label string, origin RunOrigin, runFn func(ctx context.Context) ([]core.AgentMessage, error)) error {
	if err := reserveRunSlot(sctx); err != nil {
		return err
	}
	admitWake(sctx)
	sctx.setPendingRunOrigin(origin)
	launchRun(sctx, label, runFn)
	return nil
}

// A send or event that saw an idle session may have lost admission to
// another device. Recheck under abortMu and use the existing steer path.
func activePromptRun(sctx *SessionContext) bool {
	if sctx.State == nil {
		return false
	}
	state := sctx.State.Current()
	return state == StateRunning || state == StatePermission
}

// startPromptRun is startRunWithOrigin for a prompt accepted to start a run:
// the agent is told the prompt was admitted (agent.WorkEntry) with the slot
// already claimed, so nothing of this session works in between, and before
// the run is launched, so a refusal leaves nothing behind.
func startPromptRun(sctx *SessionContext, label string, origin RunOrigin, custom map[string]any, onAdmission func(), runFn func(ctx context.Context) ([]core.AgentMessage, error)) error {
	if err := reserveRunSlot(sctx); err != nil {
		return err
	}
	if admit, ok := sctx.Agent.(interface{ AdmitInput(map[string]any) error }); ok && custom != nil {
		if err := admit.AdmitInput(custom); err != nil {
			if sctx.State != nil {
				_ = sctx.State.Transition(StateIdle)
			}
			return err
		}
	}
	if onAdmission != nil {
		onAdmission()
	} else if !isHumanPrompt(custom) {
		admitWake(sctx)
	}
	sctx.setPendingRunOrigin(origin)
	// A prompt moa sent on its own after a restart: no request of the run it
	// starts may be paid with the backup API key.
	if excluded, _ := custom[core.CustomNoAPIBackup].(bool); excluded {
		run := runFn
		runFn = func(ctx context.Context) ([]core.AgentMessage, error) {
			return run(core.WithoutAPIBackup(ctx))
		}
	}
	launchRun(sctx, label, runFn)
	return nil
}

// admitWake runs the session's non-human cold-return hook after the run slot
// has been reserved and before launchRun.
func admitWake(sctx *SessionContext) {
	if sctx.OnWakeAdmission != nil {
		sctx.OnWakeAdmission()
	}
}

// isHumanPrompt reports whether a prompt's Custom metadata represents an
// explicit human action (typed/voice message, remote MCP message, reaction,
// secret submission, or slash-command prompt). Those follow the human
// cold-return rules; everything else is a non-human wake.
func isHumanPrompt(custom map[string]any) bool {
	source, _ := custom["source"].(string)
	switch source {
	case "", core.SourceRemoteMCP, core.SourceReaction, "skill", goalStartSource, "secret_batch":
		return true
	default:
		return false
	}
}

// originFromCustom reads a prompt's provenance off the Custom metadata every
// internal producer already stamps. Nothing new is invented here: the sources
// are the ones the send path itself switches on.
func originFromCustom(custom map[string]any) RunOrigin {
	if custom == nil {
		return RunOrigin{Explicit: true} // a plain typed prompt
	}
	source, _ := custom["source"].(string)
	switch source {
	case "bash_job":
		id, _ := custom["bash_job_id"].(string)
		return continuationOrigin(id)
	case "subagent":
		id, _ := custom["subagent_job_id"].(string)
		return continuationOrigin(id)
	case goalSource, "auto_verify":
		// The machinery continuing the turn that is already under way. Not a
		// new thing that happened to the project: a goal iterating towards its
		// objective is one piece of work, however many runs it takes.
		return RunOrigin{ContinueCurrent: true}
	case goalStartSource:
		// The user asking for a goal. The iterations that follow continue this
		// turn; the request itself opens it.
		return RunOrigin{Explicit: true}
	default:
		// owner, report, heartbeat, event, secret_batch, schedule: somebody
		// (or something acting for them) asked for this turn.
		return RunOrigin{Explicit: true, Source: source}
	}
}

// OriginOfInput is the provenance of one input message, read off the Custom
// metadata it carries (nil for a plain typed message). Consumers that watch
// inputs land in a run, as push does, classify them with the same rules that
// admit a run.
func OriginOfInput(custom map[string]any) RunOrigin { return originFromCustom(custom) }

// continuationOrigin describes a run started by a background job's own
// notification. A notification that lost its job ID is unknown provenance, not
// a continuation: it must start a new turn rather than silently fold into one.
func continuationOrigin(jobID string) RunOrigin {
	if jobID == "" {
		return RunOrigin{}
	}
	return RunOrigin{ContinuationOf: []string{jobID}}
}

// reserveRunSlot transitions the session idle/error → running, claiming the run
// slot without launching anything. Split out of startRun so the queue pump can
// reserve the slot BEFORE it drains steers from the queue (reserve-then-drain):
// that closes the window where a concurrent SendPrompt could see an empty queue
// plus idle state and start a run that jumps ahead of the queued steers.
// Returns an error if the session is not in a startable state.
func reserveRunSlot(sctx *SessionContext) error {
	if sctx.runAdmissionClosed.Load() {
		return ErrSessionBusy
	}
	// Human attempts reconcile first (reconcileStorage); anything still
	// arriving here while unreconciled is automatic and must wait for them.
	if sctx.unreconciled.Load() {
		return ErrSessionNotSaved
	}
	if sctx.State != nil {
		if err := sctx.State.Transition(StateRunning); err != nil {
			return fmt.Errorf("cannot send: %w", err)
		}
	}
	// Now marked busy, no idle background cut can be accepted any more. One
	// accepted before may still be saving: wait for it alone, then refuse if
	// its save failed, before anything is launched or reported as accepted.
	if bg, ok := sctx.Agent.(backgroundCompactor); ok {
		bg.WaitCompactionCut()
		if sctx.unreconciled.Load() {
			if sctx.State != nil {
				_ = sctx.State.Transition(StateIdle)
			}
			return ErrSessionNotSaved
		}
	}
	// Close can win after the first admission check but before the transition
	// takes State's lock. Undo that provisional transition rather than launching
	// a run into a runtime that has already been accepted for teardown.
	if sctx.runAdmissionClosed.Load() {
		if sctx.State != nil {
			_ = sctx.State.Transition(StateIdle)
		}
		return ErrSessionBusy
	}
	return nil
}

func resetRunTokens(sctx *SessionContext, runGen uint64) {
	sctx.runTokenMu.Lock()
	if runGen <= sctx.runTokensGen {
		sctx.runTokenMu.Unlock()
		return
	}
	sctx.runTokenMu.Unlock()

	baseline := len(sctx.Agent.Messages())
	sctx.runTokenMu.Lock()
	defer sctx.runTokenMu.Unlock()
	if runGen <= sctx.runTokensGen {
		return
	}
	sctx.runTokenBaseline = baseline
	sctx.runTokensUp = 0
	sctx.runTokensDown = 0
	sctx.runTokensGen = runGen
}

// launchRun starts the agent goroutine for a slot already reserved by
// reserveRunSlot. It creates the per-run context, publishes RunStarted, and runs
// runFn in a goroutine, settling the state and publishing RunEnded when it ends.
func launchRun(sctx *SessionContext, label string, runFn func(ctx context.Context) ([]core.AgentMessage, error)) {
	launchRunWithSettled(sctx, label, runFn, nil)
}

// beforeFirstRun runs the frontend's gate. A panic there is an error like any
// other: the accepted prompt still has to land and release what it reserved.
func beforeFirstRun(sctx *SessionContext, ctx context.Context) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("run panic: %v", r)
		}
	}()
	return sctx.BeforeFirstRun(ctx)
}

// launchRunWithSettled behaves like launchRun and invokes settled after the
// state has settled but before publishing RunEnded.
func launchRunWithSettled(sctx *SessionContext, label string, runFn func(ctx context.Context) ([]core.AgentMessage, error), settled func(cancelled bool, err error)) {
	// Create per-run context with generation token.
	sctx.runMu.Lock()
	runCtx, gen := sctx.newRunContext()
	sctx.runMu.Unlock()
	// Establish the baseline before the agent goroutine can append the run's
	// first user message. The RunStarted reactor observes this same generation
	// and is a no-op, while direct RunStarted publishers still reset it there.
	resetRunTokens(sctx, gen)

	// Notify subscribers of the run generation (single source of truth for
	// runGen) and the provenance decided at admission.
	sctx.Bus.Publish(RunStarted{SessionID: sctx.SessionID, RunGen: gen, Origin: sctx.takePendingRunOrigin(), At: time.Now()})

	go func() {
		defer func() {
			if r := recover(); r != nil {
				// Convert panics into a settled run rather than stranding StateRunning.
				err := fmt.Errorf("run panic: %v", r)
				if sctx.Checkpoints != nil {
					sctx.Checkpoints.Discard()
				}
				sctx.setCompacting(false)
				sctx.clearRunCancel(gen)
				if sctx.State != nil {
					_ = sctx.State.TransitionWithError(StateError, err.Error())
				}
				if settled != nil {
					settled(false, err)
				}
				sctx.Bus.Publish(RunEnded{SessionID: sctx.SessionID, RunGen: gen, Err: err, At: time.Now()})
				// Terminal barrier last, as in the normal path: a settle
				// waiter must not be released before RunEnded is on the bus.
				sctx.settleRun(gen)
			}
		}()
		// Open checkpoint.
		if sctx.Checkpoints != nil {
			cpLabel := label
			if len(cpLabel) > 60 {
				cpLabel = cpLabel[:60] + "…"
			}
			sctx.Checkpoints.Begin(cpLabel)
		}

		var msgs []core.AgentMessage
		var err error
		if sctx.BeforeFirstRun != nil && !sctx.beforeFirstRunDone {
			err = beforeFirstRun(sctx, runCtx)
			if err == nil {
				sctx.beforeFirstRunDone = true
			}
		}
		if err != nil {
			// The prompt was already accepted before the frontend-owned gate ran.
			// Let its normal ingress path append/announce the message and release
			// reservations, but force a cancelled context so it cannot call the
			// provider. This keeps reconnect history and attachment accounting
			// consistent when Stop cancels first-run initialization.
			cleanupCtx, cancel := context.WithCancel(runCtx)
			cancel()
			_, _ = runFn(cleanupCtx)
		} else {
			msgs, err = runFn(runCtx)
		}

		// Close checkpoint: Discard on cancel, Commit otherwise.
		cancelled := runCtx.Err() != nil
		if sctx.Checkpoints != nil {
			if cancelled {
				sctx.Checkpoints.Discard()
			} else {
				sctx.Checkpoints.Commit()
			}
		}

		// Snapshot before returning to idle: an immediately-started later run
		// resets the generation accumulator, but must never erase this result.
		stats := sctx.snapshotRunStats(gen)

		// Atomically close the AbortRun window before deciding the terminal
		// result. A Stop that won before this point cancels the handoff; one
		// after it cannot retroactively change a settled run.
		settledCancel, cause := sctx.settleRunCancel(gen, runCtx)
		cancelled = cancelled || settledCancel
		if cancelled && cause == nil {
			cause = context.Cause(runCtx)
		}

		// State transition.
		if sctx.State != nil {
			if err != nil && !cancelled {
				_ = sctx.State.TransitionWithErrorDetail(StateError, cleanRunError(err), core.CredentialErrorDetail(err))
			} else {
				_ = sctx.State.Transition(StateIdle)
			}
		}
		// The UI anchor goes when the run stops occupying the session. The
		// terminal barrier is separate and released after RunEnded below.
		sctx.clearRunStartedAt(gen)

		// Controllers used by integrations may return messages without emitting
		// lifecycle events. Keep text/edit compatibility fallbacks only; cost
		// remains lifecycle-attributed so compaction cannot mischarge history.
		if stats.finalText == "" {
			stats.finalText = extractFinalAssistantText(msgs)
		}
		if !stats.hadEdits {
			stats.hadEdits = hasSuccessfulEdits(msgs)
		}

		// Publish run result.
		var runErr error
		if err != nil && !cancelled {
			runErr = err
		}
		if settled != nil {
			settled(cancelled, runErr)
		}
		// The run's cost joins the session total before RunEnded is on the
		// bus, so the save that follows the turn holds it and the cost needs
		// no rewrite of its own (see RegisterPersistenceReactor).
		var costTotal float64
		if stats.costUSD != 0 {
			costTotal = sctx.addSessionCost(stats.costUSD)
		}
		sctx.Bus.Publish(RunEnded{
			SessionID: sctx.SessionID,
			RunGen:    gen,
			FinalText: stats.finalText,
			Err:       runErr,
			Cancelled: cancelled,
			HadEdits:  stats.hadEdits,
			// Who cancelled it, read from the run's own context: a later
			// cancellation of anything around it cannot relabel it.
			CancelCause: cause,
			Cost:        stats.costUSD,
			At:          time.Now(),
			costAdded:   stats.costUSD != 0,
			costTotal:   costTotal,
		})
		// The run's start anchor is released only now, after its terminal event
		// is on the bus. Between the state going idle and this point the run is
		// still in flight: a shutdown that flushed there would snapshot a
		// session whose outcome no subscriber has seen yet.
		sctx.settleRun(gen)
	}()
}

// cleanRunError renders a run error for user-facing display. It unwraps the
// internal "stream: provider: …" plumbing prefixes and, for a usage/quota
// limit, uses the typed error's clean message ("… quota exceeded: … (resets in
// X)") so the user sees an actionable reason instead of raw HTTP noise or —

// promptCustom is the Custom a prompt's message carries: a non-typed
// producer's provenance, or the human session-mentions receipt of a typed send
// (the two never coexist).
func promptCustom(custom map[string]any, mentions []string) map[string]any {
	if custom != nil {
		return custom
	}
	return core.HumanSessionMentionsCustom(mentions)
}

// customMsgID is the caller-chosen ID a custom prompt lands under. Only inbox
// events use it: the event records the transcript message it became, so the
// ID must hold on every rail, including a prompt converted into a queued
// steer. Any other custom prompt keeps minting its own, as before.
func customMsgID(cmd SendPrompt) string {
	if cmd.Custom != nil && cmd.Custom["source"] == "event" {
		return cmd.MsgID
	}
	return ""
}

// announcedPromptSource reports a custom prompt source the transcript shows the
// moment it lands: a turn the user did not type but has to see.
func announcedPromptSource(custom map[string]any) bool {
	switch custom["source"] {
	case core.SourceReaction, "secret_batch", "event", "report", "owner", core.SourceRemoteMCP, "heartbeat", "voice_call", "schedule", "skill", "question_answer":
		return true
	}
	return false
}
