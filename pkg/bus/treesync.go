package bus

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

// TreeSyncer keeps a session.Tree in sync with agent message mutations.
// It subscribes to bus events and appends entries to the tree incrementally.
//
// Sync strategy:
//   - RunEnded: diff agent messages vs tree, append new entries
//   - CompactionEnded: append CompactionEntry, adjust sync point
//   - CommandExecuted("clear"): reset tree
//   - CommandExecuted (other): re-sync to catch AppendToConversation etc.
type TreeSyncer struct {
	tree *session.Tree
	sctx *SessionContext

	mu     sync.Mutex
	synced map[string]struct{}
}

// RegisterTreeSyncer creates a TreeSyncer and subscribes to bus events.
// The tree must already be set on sctx.Tree.
func RegisterTreeSyncer(b EventBus, sctx *SessionContext) *TreeSyncer {
	ts := &TreeSyncer{
		tree: sctx.Tree,
		sctx: sctx,
	}

	ts.synced = make(map[string]struct{})
	for _, msg := range sctx.Tree.AllMessages() {
		if msg.MsgID != "" {
			ts.synced[msg.MsgID] = struct{}{}
		}
	}

	// Expose the syncer so GetDisplayMessages can include the in-flight turn.
	sctx.treeSyncer = ts

	// Tree mutations must share one ordered subscription. Typed subscriptions
	// have independent goroutines, so a RunEnded and CompactionEnded published
	// back-to-back could otherwise observe mutable agent state in either order.
	b.SubscribeAll(func(event any) {
		switch e := event.(type) {
		case RunEnded:
			ts.syncMessages()
			b.Publish(TreeSynced{SessionID: sctx.SessionID})
		case CompactionEnded:
			if e.Err != nil || e.Payload == nil {
				return
			}
			// Preparation compactions describe the conversation restored away at
			// the end of /prepare-compact. Its retained target may never become
			// durable; even if it exists, that cut must not replace the restored
			// conversation.
			if e.Payload.Ephemeral {
				return
			}
			ts.handleCompaction(e)
			b.Publish(TreeSynced{SessionID: sctx.SessionID})
		case ContextTrimmed:
			defer sctx.trimsRecorded.advance()
			switch {
			case e.Prune != nil:
				ts.handlePrune(e)
			case e.Payload != nil:
				ts.handleTrim(e)
			default:
				return
			}
			b.Publish(TreeSynced{SessionID: sctx.SessionID})
		case ContextFreshStarted:
			if e.Payload == nil {
				return
			}
			ts.handleFresh(e)
			b.Publish(TreeSynced{SessionID: sctx.SessionID})
		case CommandExecuted:
			switch e.Command {
			case "clear":
				// ClearSession resets the agent and tree synchronously through
				// ResetAndClear below. Keeping this event case as a no-op preserves
				// the TreeSynced notification without leaving a window where a
				// reconnect can validate a token against the pre-clear tree.
			case "compact", "prepare-compact", "prepare-compact-noop":
				// CompactionEnded records the compacted tree state.
			default:
				// Catch AppendToConversation and other direct mutations.
				ts.syncMessages()
			}
			b.Publish(TreeSynced{SessionID: sctx.SessionID})
		}
	})

	return ts
}

// ResetAndClear resets the agent and clears its display tree as one history
// mutation. DisplayMessages and DisplayMessagesSince hold this same mutex while
// reading both stores, so a resume token can observe either the complete old
// history or the complete cleared history, never the reset agent with the old
// tree still accepting a stale token.
func (ts *TreeSyncer) ResetAndClear() error {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	if err := ts.sctx.Agent.Reset(); err != nil {
		return err
	}
	ts.tree.Clear()
	ts.synced = make(map[string]struct{})
	return nil
}

// BranchAndLoad moves the tree to entryID and loads that branch into the
// agent as one history mutation under the syncer's lock. A compaction save
// holds the same lock, so a branch can never move the tree under it.
func (ts *TreeSyncer) BranchAndLoad(entryID string, before bool) ([]core.AgentMessage, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return branchAndLoad(ts.tree, ts.sctx.Agent, entryID, before)
}

func branchAndLoad(tree *session.Tree, ag AgentController, entryID string, before bool) ([]core.AgentMessage, error) {
	if before {
		if _, err := tree.BranchBefore(entryID); err != nil {
			return nil, err
		}
	} else if err := tree.Branch(entryID); err != nil {
		return nil, err
	}
	// Rehydrate agent state from the new branch context
	msgs, epoch := tree.BuildContext()
	if err := ag.LoadState(msgs, epoch); err != nil {
		return nil, fmt.Errorf("branch: load state: %w", err)
	}
	// Branching before a trim restores the full outputs, so the watermark
	// has to come from the NEW branch: keeping the old one would leave the
	// agent believing it had already elided messages that are whole again.
	if err := restoreTrimWatermark(ag, tree); err != nil {
		return nil, err
	}
	return msgs, nil
}

// DisplayMessages returns the full display history: the messages already synced
// to the tree PLUS any agent messages appended since the last sync (the
// in-flight turn). The tree only gains a turn's messages after RunEnded, so
// mid-run it lags by exactly the current turn. Without the tail, a WS reconnect
// during a run rebuilds from a snapshot missing the just-sent user message and
// the streaming reply, making them vanish until the run ends.
func (ts *TreeSyncer) DisplayMessages() []core.AgentMessage {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	return ts.appendInFlightTail(ts.tree.AllMessages())
}

// CacheUsage is core.SummarizeCacheUsage over DisplayMessages, computed by
// walking the tree and the in-flight tail without building the projection.
func (ts *TreeSyncer) CacheUsage() core.CacheUsageSummary {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	var acc core.CacheUsageAccumulator
	ts.tree.VisitDisplayMessages(acc.Add)
	ts.visitInFlightTail(acc.Add)
	return acc.Summary()
}

// VisitTranscript walks the original transcript (see session.Tree.
// VisitTranscript) and then the in-flight turn, the same tail DisplayMessages
// appends, without copying either.
func (ts *TreeSyncer) VisitTranscript(fn func(*core.AgentMessage)) {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	ts.tree.VisitTranscript(fn)
	ts.visitInFlightTail(fn)
}

// SnapshotPath returns a private copy of the active tree branch plus the
// unsynced, visible agent-message tail. Unlike syncMessages, this is a pure
// projection: taking a snapshot while a run is in flight must not make that
// turn durable or advance the sync baseline.
func (ts *TreeSyncer) SnapshotPath() []session.Entry {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	path := ts.tree.Path()
	entries := make([]session.Entry, 0, len(path))
	for _, entry := range path {
		entries = append(entries, session.DeepCopyEntry(entry))
	}
	for i, msg := range ts.sctx.Agent.Messages() {
		if ts.isSyncedLocked(msg, i) || isHiddenInternalPrompt(msg) {
			continue
		}
		entry := session.Entry{
			ID:      msg.MsgID,
			Type:    session.EntryMessage,
			Message: session.DeepCopyMessage(msg),
		}
		if msg.Timestamp != 0 {
			entry.Timestamp = time.Unix(msg.Timestamp, 0)
		}
		entries = append(entries, entry)
	}
	return entries
}

// DisplayMessagesSince returns the durable tree suffix after entryID plus the
// current in-flight tail, and the timestamp of the anchor entry itself. It
// validates the token against the tree, rather than the lossy event stream, so
// it remains correct across reconnects and restarts.
//
// The anchor time is read from ts.tree under the SAME lock as the messages, on
// purpose: callers must not re-read sctx.Tree afterwards to date the anchor.
// That pointer is replaced on clear/resume, so an unlocked read races the
// replacement AND could date the anchor from a different tree than the one the
// messages came from.
func (ts *TreeSyncer) DisplayMessagesSince(entryID string) ([]core.AgentMessage, bool, time.Time) {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	msgs, valid := ts.tree.DisplayMessagesSince(entryID)
	if !valid {
		return nil, false, time.Time{}
	}
	return ts.appendInFlightTail(msgs), true, anchorTimestamp(ts.tree, entryID)
}

// anchorTimestamp dates a validated resume token from the tree that produced
// it. It reports the anchor MESSAGE's creation time, not the entry's append
// time: entries reach the tree when a run ends, so the append time can be well
// after the client actually received the message, and anything that happened in
// that window would be wrongly treated as already known. Returns zero for a
// missing entry, a non-message entry or an undated message, which makes callers
// fail closed to sending everything rather than silently omitting state.
func anchorTimestamp(tree *session.Tree, entryID string) time.Time {
	if tree == nil || entryID == "" {
		return time.Time{}
	}
	entry, ok := tree.Entry(entryID)
	if !ok || entry.Type != session.EntryMessage || entry.Message.Timestamp == 0 {
		return time.Time{}
	}
	return time.Unix(entry.Message.Timestamp, 0)
}

// appendInFlightTail appends the agent messages not yet synced to the tree
// (the in-flight turn), skipping hidden internal prompts. Caller holds ts.mu.
func (ts *TreeSyncer) appendInFlightTail(msgs []core.AgentMessage) []core.AgentMessage {
	ts.visitInFlightTail(func(msg *core.AgentMessage) { msgs = append(msgs, *msg) })
	return msgs
}

// visitInFlightTail is appendInFlightTail's selection, without the copy.
func (ts *TreeSyncer) visitInFlightTail(fn func(*core.AgentMessage)) {
	agentMsgs := ts.sctx.Agent.Messages()
	for i := range agentMsgs {
		msg := &agentMsgs[i]
		if ts.isSyncedLocked(*msg, i) || isHiddenInternalPrompt(*msg) {
			continue
		}
		fn(msg)
	}
}

// HasMsgID reports whether this ID is taken anywhere in the session tree
// (including boundary IDs used by sync, on any branch) or in the in-flight
// turn not synced to the tree yet. Unlike DisplayMessages, which projects the
// current branch, this is the uniqueness domain for message identities: a
// message the current branch does not show is still reachable by branching back
// to it, so its ID is taken.
func (ts *TreeSyncer) HasMsgID(msgID string) bool {
	if msgID == "" {
		return false
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()

	if ts.tree.HasMsgID(msgID) {
		return true
	}
	for _, msg := range ts.sctx.Agent.Messages() {
		if msg.MsgID == msgID {
			return true
		}
	}
	return false
}

// syncMessages appends any new agent messages to the tree since the last sync.
func (ts *TreeSyncer) syncMessages() {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	msgs := ts.sctx.Agent.Messages()
	for i, msg := range msgs {
		id := messageSyncID(msg, i)
		if ts.isSyncedLocked(msg, i) {
			continue
		}
		if isHiddenInternalPrompt(msg) {
			ts.synced[id] = struct{}{}
			continue
		}
		ts.tree.Append(session.Entry{
			Type:    session.EntryMessage,
			Message: msg,
		})
		ts.synced[id] = struct{}{}
	}
}

// isHiddenInternalPrompt reports whether a message is moa talking to itself.
// These ride as user-role messages because providers accept no other role
// mid-conversation, but showing them in the transcript would attribute to the
// user words they never wrote.
//
// The compaction notice is deliberately NOT one of them. It is addressed to the
// model, but it is also the reason the model suddenly stops the task to write
// things down: dropping it left those actions in the transcript with their
// cause missing, and a session reopened hours later could not explain them.
// The frontend renders it as a system line, not as words the user typed.
//
// A prune note is the model's working copy of a pruned span, rebuilt from the
// prune entry on every load. Persisting it as a message would put text nobody
// said into the transcript and repeat it on every reopen. The list lives in
// core so the prune's choice of fold endpoints (core.RebuiltOnReload) cannot
// drift from what is recorded here.
func isHiddenInternalPrompt(msg core.AgentMessage) bool {
	return core.IsHiddenInternalPrompt(msg)
}

// isSyncedLocked reports whether msg is already in the tree. Besides the IDs
// this syncer appended or found at start, a message whose ID is already a tree
// entry counts: the compaction summary a rebuild projects carries its
// boundary's entry ID, and a branch can load a boundary the syncer never saw.
// Caller holds ts.mu.
func (ts *TreeSyncer) isSyncedLocked(msg core.AgentMessage, index int) bool {
	return isSyncedIn(ts.tree, ts.synced, msg, index)
}

func isSyncedIn(tree *session.Tree, synced map[string]struct{}, msg core.AgentMessage, index int) bool {
	if _, ok := synced[messageSyncID(msg, index)]; ok {
		return true
	}
	if msg.MsgID == "" {
		return false
	}
	_, ok := tree.Entry(msg.MsgID)
	return ok
}

func messageSyncID(msg core.AgentMessage, index int) string {
	if msg.MsgID != "" {
		return msg.MsgID
	}
	return fmt.Sprintf("legacy:%d", index)
}

// handleCompaction records a compaction in the tree.
// Pre-compaction messages are already in the tree from prior syncs.
// After compaction, agent state is: [compaction_summary, kept_msg_1, kept_msg_2, ...]
// We need to find which tree entry corresponds to kept_msg_1 (first non-summary).
//
// A compaction made durable by commitCompaction is already in the tree under
// its marker's ID; its completion event must not record it a second time.
func (ts *TreeSyncer) handleCompaction(e CompactionEnded) {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	// The summary is represented by the compaction entry, not an ordinary
	// message entry, but must not appear as an in-flight display tail.
	if e.Payload.SummaryMsgID != "" {
		ts.synced[e.Payload.SummaryMsgID] = struct{}{}
	}
	// A background boundary was committed before its completion event. If a
	// clear or branch has since removed it, it must not be resurrected.
	if e.Background {
		return
	}
	if e.Marker != nil {
		if existing, ok := ts.tree.Entry(e.Marker.MsgID); ok && existing.Type == session.EntryCompaction {
			return
		}
	}
	ts.tree.Append(compactionEntry(e.Payload, e.Marker))
}

// compactionEntry is the durable boundary of a compaction: the payload's cut
// and summary, displayed as marker (whose MsgID becomes the entry ID). It is
// the one place a payload becomes CompactionData, for both the commit and the
// event-driven path: an optional boundary field is added here (and to the
// payload, CompactionData and DeepCopyEntry), without touching the commit,
// its staging or recovery, which carry the whole entry.
func compactionEntry(p *core.CompactionPayload, marker *core.AgentMessage) session.Entry {
	m := core.AgentMessage{}
	if marker != nil {
		m = session.DeepCopyMessage(*marker)
	}
	return session.Entry{
		Type:    session.EntryCompaction,
		Message: m,
		Compaction: session.CompactionData{
			Summary:          p.Summary,
			FirstKeptEntryID: p.FirstKeptMsgID,
			TokensBefore:     p.TokensBefore,
			ReadFiles:        p.ReadFiles,
			ModifiedFiles:    p.ModifiedFiles,
			Summarizer:       p.Summarizer.Clone(),
			PruneFallback:    clonePruneTelemetry(p.PruneFallback),
		},
	}
}

// commitCompaction makes a compaction durable before the agent adopts it. It
// stages, on a private copy of the tree, the originals the tree does not hold
// yet (a run syncs only at its end, so the kept messages may exist nowhere
// else) followed by the boundary, checks that the cut names a message on the
// active path, and hands that one snapshot to persist. Only once persist
// succeeds are the staged tree and its sync baseline adopted, in one step, so
// no reader, save or fork ever sees the originals without the boundary or the
// boundary without its cut. On any error nothing changes here.
//
// The caller holds the session's persistMu, which orders this save with every
// other one.
func (ts *TreeSyncer) commitCompaction(c core.CompactionCommit, persist func([]session.Entry, string) error) error {
	p := c.Payload
	if p == nil || p.BoundaryID == "" {
		return fmt.Errorf("compaction commit without a boundary identity")
	}
	// Loading still tolerates an empty or dangling cut in old files (the
	// recovery projection); a new boundary always names its first kept entry.
	if p.FirstKeptMsgID == "" {
		return fmt.Errorf("compaction commit without a cut")
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()

	// A producer with a cut transaction validates its source here, ordered
	// with every other save, and nothing is staged if it is obsolete.
	var adopt func()
	if c.Accept != nil {
		var release func()
		var err error
		if adopt, release, err = c.Accept(); err != nil {
			return err
		}
		defer release()
	}

	staged, rev := ts.tree.Stage()
	synced := make(map[string]struct{}, len(ts.synced)+len(c.Originals)+1)
	for id := range ts.synced {
		synced[id] = struct{}{}
	}
	appendOriginals(staged, synced, c.Originals)
	// The payload names the retained message by MsgID. In a migrated legacy
	// entry the tree ID can differ from it, and the boundary must carry the
	// ID of the entry that actually holds the message. Only the active path
	// is searched; an ID match wins, otherwise the alias must be unique.
	// The cut can also be an earlier compaction (see keptMessageID), as long
	// as the compactions it crosses lead to a message on the path.
	path := staged.Path()
	cut := keptMessageID(path, p.FirstKeptMsgID)
	keptEntryID, aliases := "", 0
	for _, e := range path {
		if e.ID == cut && e.Type == session.EntryCompaction {
			if _, resume := session.FollowCut(path, cut); messageOnPath(path, resume) {
				keptEntryID, aliases = e.ID, 1
			}
			break
		}
		if e.Type != session.EntryMessage {
			continue
		}
		if e.ID == cut {
			keptEntryID, aliases = e.ID, 1
			break
		}
		if e.Message.MsgID == cut {
			keptEntryID = e.ID
			aliases++
		}
	}
	if keptEntryID == "" || aliases != 1 {
		return fmt.Errorf("compaction cut %s is not a message on the active branch", p.FirstKeptMsgID)
	}
	boundary := compactionEntry(p, NewCompactionMarker(p))
	boundary.Compaction.FirstKeptEntryID = keptEntryID
	if id := staged.Append(boundary); id != p.BoundaryID {
		return fmt.Errorf("compaction boundary identity %s is already taken", p.BoundaryID)
	}
	if p.SummaryMsgID != "" {
		synced[p.SummaryMsgID] = struct{}{}
	}
	entries, leaf := staged.Snapshot()
	if err := persist(entries, leaf); err != nil {
		return err
	}
	if !ts.tree.Adopt(staged, rev) {
		return fmt.Errorf("session tree changed during the compaction commit")
	}
	ts.synced = synced
	// The agent adopts under ts.mu, so no tree reader sees one side moved.
	if adopt != nil {
		adopt()
	}
	return nil
}

// keptMessageID is the tree message a context cut at id resumes from. A
// cut keeps the agent's context from id on, and when that context starts
// with a fold note (a backend that keeps its own context cuts at its first
// message), id names no tree message: the note is rebuilt from its prune
// entry. Cutting at the first message of the folded span instead rebuilds
// the same context, because the prune folds that span back into the note.
// That message is itself a note when a later prune folded an earlier one,
// and a compaction when the span started at its summary: the summary is
// rebuilt from the boundary, and a cut naming it resumes there (see
// session.FollowCut). Any other id is returned as is.
func keptMessageID(path []session.Entry, id string) string {
	from := map[string]string{}
	for i := range path {
		if path[i].Type != session.EntryPrune {
			continue
		}
		for id, trace := range path[i].Prune.Spec.ToolWork {
			if trace != "" {
				from[core.ToolWorkNoteID(id)] = id
			}
		}
		for _, f := range path[i].Prune.Spec.Folds {
			from[f.NoteMsgID] = f.FromMsgID
		}
	}
	// Each step follows one fold back; the bound only guards a malformed file.
	for range len(from) {
		next, ok := from[id]
		if !ok {
			break
		}
		id = next
	}
	return id
}

// messageOnPath reports whether id is a message entry on path.
func messageOnPath(path []session.Entry, id string) bool {
	for i := range path {
		if path[i].ID == id {
			return path[i].Type == session.EntryMessage
		}
	}
	return false
}

// handleTrim records a context trim in the tree.
//
// Unlike handleCompaction, it cannot assume the messages it concerns are
// already in the tree. Ordinary messages only sync at RunEnded, and a run has
// many assistant→tools turns before that, so a result elided mid-run exists
// nowhere but the agent's state — which the trim just replaced with
// placeholders. Reading the agent here (what syncMessages does) would therefore
// persist the placeholder and lose the original for good.
//
// The event carries the pre-trim view for exactly this reason: the originals go
// in FIRST, then the marker. That order is what keeps the transcript showing
// what actually happened while the model's context holds the elision.
//
// Crash guarantee, deliberately the weaker of the two available: the trim is
// persisted asynchronously, unlike a compaction, so a crash between the trimmed
// request and this append loses the marker. Reconstruction is therefore exact
// only for a clean restart with the marker persisted; after a crash the session
// reopens with the full context and the next threshold check simply trims
// again, costing one cache rewrite. The alternative — persisting synchronously
// before the first trimmed request — would put a disk write on the critical
// path of every trim to buy consistency for a case that already resolves
// itself. Not both promises: this one.
func (ts *TreeSyncer) handleTrim(e ContextTrimmed) {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	ts.appendOriginalsLocked(e.Originals)

	marker := core.AgentMessage{}
	if e.Marker != nil {
		marker = session.DeepCopyMessage(*e.Marker)
	}
	ts.tree.Append(session.Entry{
		Type:    session.EntryTrim,
		Message: marker,
		Trim: session.TrimData{
			WatermarkEntryID:  e.Payload.WatermarkMsgID,
			ProjectionVersion: e.Payload.Version,
			TokensBefore:      e.Payload.TokensBefore,
			TokensRemoved:     e.Payload.TokensBefore - e.Payload.TokensAfter,
			Results:           e.Payload.Results,
		},
	})
}

// handlePrune records a prune by the session's model in the tree. Same order
// and the same crash guarantee as handleTrim: the originals first, then the
// entry, persisted asynchronously. A crash before the save loses only the
// entry, and the session reopens with its full, valid context.
func (ts *TreeSyncer) handlePrune(e ContextTrimmed) {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	ts.recordPruneLocked(e)
}

func (ts *TreeSyncer) recordPruneLocked(e ContextTrimmed) {
	ts.appendOriginalsLocked(e.Originals)

	marker := core.AgentMessage{}
	if e.Marker != nil {
		marker = session.DeepCopyMessage(*e.Marker)
	}
	ts.tree.Append(session.Entry{
		Type:    session.EntryPrune,
		Message: marker,
		Prune: session.PruneData{
			Spec:      e.Prune.Spec.Clone(),
			Telemetry: e.Prune.Clone(), // the embedded PruneTelemetry
		},
	})
}

func clonePruneTelemetry(t *core.PruneTelemetry) *core.PruneTelemetry {
	if t == nil {
		return nil
	}
	c := t.Clone()
	return &c
}

// handleFresh records a fresh start in the tree. The session is idle, so the
// messages are normally all synced already; the originals are appended first
// anyway, as in handleTrim, so a cut that lands between a run's end and its
// sync cannot lose the messages it dropped from the agent's state.
func (ts *TreeSyncer) handleFresh(e ContextFreshStarted) {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	ts.appendOriginalsLocked(e.Originals)

	marker := core.AgentMessage{}
	if e.Marker != nil {
		marker = session.DeepCopyMessage(*e.Marker)
	}
	var at time.Time
	if marker.Timestamp != 0 {
		at = time.Unix(marker.Timestamp, 0)
	}
	ts.tree.Append(session.Entry{
		Type:      session.EntryFresh,
		Timestamp: at,
		Message:   marker,
		Fresh: session.FreshData{
			FirstKeptEntryID: keptMessageID(ts.tree.Path(), e.Payload.FirstKeptMsgID),
			TokensBefore:     e.Payload.TokensBefore,
			TokensAfter:      e.Payload.TokensAfter,
		},
	})
}

// appendOriginalsLocked appends the messages of a pre-edit view that are not
// in the tree yet. Caller holds ts.mu.
func (ts *TreeSyncer) appendOriginalsLocked(originals []core.AgentMessage) {
	appendOriginals(ts.tree, ts.synced, originals)
}

func appendOriginals(tree *session.Tree, synced map[string]struct{}, originals []core.AgentMessage) {
	for i, msg := range originals {
		id := messageSyncID(msg, i)
		if isSyncedIn(tree, synced, msg, i) {
			continue
		}
		if isHiddenInternalPrompt(msg) {
			synced[id] = struct{}{}
			continue
		}
		tree.Append(session.Entry{
			Type:    session.EntryMessage,
			Message: msg,
		})
		synced[id] = struct{}{}
	}
}

// seqCounter is a monotonic count that can be waited on.
type seqCounter struct {
	mu      sync.Mutex
	n       uint64
	changed chan struct{} // closed and replaced on every advance
}

func (c *seqCounter) advance() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	if c.changed != nil {
		close(c.changed)
		c.changed = nil
	}
}

// waitFor blocks until the count reaches n or ctx is done.
func (c *seqCounter) waitFor(ctx context.Context, n uint64) error {
	for {
		c.mu.Lock()
		if c.n >= n {
			c.mu.Unlock()
			return nil
		}
		if c.changed == nil {
			c.changed = make(chan struct{})
		}
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
