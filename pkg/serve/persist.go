package serve

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

// servePersister implements bus.SessionPersister for serve sessions.
// Thread-safe. Writes are serialized by the bus persistence reactor's mutex,
// but markDeleted/titleState may be called from any goroutine.
type servePersister struct {
	keepToolWork atomic.Bool
	mu           sync.Mutex
	// persisted is the header of the last saved file, without its entries
	// or v1 messages: those are the live tree's, and a deep copy kept here
	// doubled a large session's memory. What the persister needs from the
	// saved conversation is derived on each write (the saved* fields), and
	// a save of the header alone reads the entries back from the file.
	persisted *session.Session
	// savedCount is the number of entries (or v1 messages) in the saved
	// file, savedFlat whether they are v1 messages.
	savedCount int
	savedFlat  bool
	// savedReceipts holds the ids of the admission receipts (task notices,
	// question answers) the saved file holds; see transcriptHasNotice.
	savedReceipts map[string]bool
	// savedVoice and savedWakeOwed are voiceSaved of the saved file.
	savedVoice    map[string]bool
	savedWakeOwed bool
	store         *session.FileStore
	// titleState returns the session's authoritative title, its source, and
	// whether the owning runtime is being torn down. Every write reads it under
	// sp.mu, so no caller can persist a title it observed earlier: the last
	// writer always saves the current state rather than its own stale copy.
	titleState func() (title, source string, closing bool)
	deleted    bool
	// preserved holds creation-time metadata the runtime knows nothing about
	// (origin, automation bookkeeping). collectMetadata rebuilds the map from
	// scratch on every snapshot, so without this the keys would vanish on the
	// first save after creation.
	preserved map[string]any
	// subagents is created on first use and kept: the store memoizes the
	// sidecar summaries it read, so a fresh instance per call would decode
	// every transcript header again on each WebSocket init.
	subagents *session.SubagentStore
	// onSaved runs after every successful save, outside the lock: task notices
	// count as delivered once they are on disk.
	onSaved func()
	// mcpTools returns the session's current MCP tool snapshot for
	// MetaMCPTools; ok is false when the session has no MCP servers. Nil
	// leaves whatever the session file held.
	mcpTools func() (snapshot any, ok bool)
	// savedTree and savedRev name the tree revision whose entries are the
	// ones on disk (and in persisted), so an unchanged session is not
	// rewritten. Nil when unknown: after any failed write, or a save of
	// entries that are not a revision of the live tree.
	savedTree *session.Tree
	savedRev  uint64
	// walCount, walLeaf and walRev are where the conversation on disk ends:
	// the saved file plus what an acknowledged save journaled after it
	// (session.FileStore.AppendJournal). Equal to the file's own when nothing
	// was journaled since it was published.
	walCount int
	walLeaf  string
	walRev   uint64
	// promptContext returns the session's frozen prompt, nil while it has
	// none. Nil (or a nil result) leaves whatever the session file held.
	promptContext func() *session.PromptContext
}

func newServePersister(persisted *session.Session, store *session.FileStore, titleState func() (string, string, bool)) *servePersister {
	sp := &servePersister{
		store:      store,
		titleState: titleState,
		preserved:  session.PreservedMetadata(persisted.Metadata),
	}
	sp.keepToolWork.Store(persisted.Metadata["keep_tool_work"] == true)
	sp.recordSavedLocked(persisted)
	return sp
}

// recordSavedLocked makes s the last saved file: its header is kept, and what
// the persister needs from its conversation is derived now. s is not
// retained. Called under sp.mu (or before the persister is shared).
func (sp *servePersister) recordSavedLocked(s *session.Session) {
	header := *s
	header.Entries, header.Messages = nil, nil
	sp.persisted = &header
	sp.savedCount = len(s.Entries) + len(s.Messages)
	sp.savedFlat = len(s.Messages) != 0
	sp.savedReceipts = admissionReceiptIDs(s)
	sp.savedVoice, sp.savedWakeOwed = voiceSaved(s)
	sp.walCount, sp.walLeaf = sp.savedCount, s.LeafID
}

// recordRewrittenLocked records a header-only save of the conversation on
// disk: when a journal had grown it past the saved file, the file now holds
// what the journal held, at the revision the journal had reached.
func (sp *servePersister) recordRewrittenLocked(s *session.Session) {
	if sp.walCount == sp.savedCount && sp.walLeaf == sp.persisted.LeafID {
		return
	}
	rev := sp.walRev
	sp.recordSavedLocked(s)
	sp.savedRev = rev
}

// savedSessionLocked is the last saved file whole: the header kept in
// persisted and the conversation read back from the file (with what the
// journal added, which Load merges). A header-only save
// writes it, so it holds exactly the entries already on disk. A file that is
// not the one this persister saved (another count or leaf) is refused: it
// must never become the conversation of a save. Called under sp.mu.
func (sp *servePersister) savedSessionLocked() (session.Session, error) {
	snapshot := *sp.persisted
	// Read even when the last save left no entries: a save that published
	// its file and then failed (the directory sync) left more on disk than
	// the persister recorded. Only a session never saved may have no file.
	disk, err := sp.store.LoadReadOnly(snapshot.ID)
	if errors.Is(err, session.ErrNotFound) && sp.savedCount == 0 {
		return snapshot, nil
	}
	if err != nil {
		return session.Session{}, err
	}
	if len(disk.Entries)+len(disk.Messages) != sp.walCount || disk.LeafID != sp.walLeaf {
		return session.Session{}, fmt.Errorf("session %s: the file on disk is not the last one saved", snapshot.ID)
	}
	snapshot.Entries, snapshot.Messages, snapshot.LeafID = disk.Entries, disk.Messages, disk.LeafID
	return snapshot, nil
}

// Snapshot implements bus.SessionPersister.
func (sp *servePersister) Snapshot(messages []core.AgentMessage, epoch int, metadata map[string]any) error {
	return sp.snapshot(messages, epoch, metadata, false)
}

func (sp *servePersister) SnapshotAcknowledged(messages []core.AgentMessage, epoch int, metadata map[string]any) error {
	return sp.snapshot(messages, epoch, metadata, true)
}

func (sp *servePersister) snapshot(messages []core.AgentMessage, epoch int, metadata map[string]any, acknowledged bool) error {
	metadata = sp.withMCPTools(metadata)
	prompt := sp.currentPromptContext()
	sp.mu.Lock()
	if sp.deleted || sp.persisted == nil || sp.store == nil {
		sp.mu.Unlock()
		if acknowledged {
			return core.ErrProviderWaitNotSaved
		}
		return nil
	}

	// A flat snapshot holds no tree entries: what is on disk stops matching
	// a revision of the tree.
	sp.savedTree = nil

	// A snapshot deliberately ignores `closing`: the final flush of a closing
	// runtime is exactly what must reach disk.
	snapshot := *sp.persisted
	snapshot.Title, snapshot.TitleSource, _ = sp.titleState()
	snapshot.Messages = make([]core.AgentMessage, len(messages))
	copy(snapshot.Messages, messages)
	snapshot.CompactionEpoch = epoch
	sp.settleVoiceOwed(voiceSaved(&snapshot))
	if prompt != nil {
		snapshot.PromptContext = prompt
	}
	snapshot.Metadata = sp.withColdChoice(session.ApplyPreservedMetadata(metadata, sp.preserved))

	store := sp.store
	// Save under the lock so it serializes with saveTitle: otherwise a
	// concurrent out-of-band write could land between the copy above and the
	// Save below, and this Save would clobber it. The persistence reactor is
	// single-threaded, so the only contenders for this lock are the rare
	// out-of-band writers, making the in-lock I/O cost negligible.
	err := store.Save(&snapshot)
	if err == nil {
		sp.recordSavedLocked(&snapshot)
	}
	sp.mu.Unlock()

	if err != nil {
		slog.Warn("session save failed", "error", err)
		return err
	}
	sp.saved()
	return nil
}

// SnapshotTree implements bus.TreePersister — saves tree entries instead of flat messages.
func (sp *servePersister) SnapshotTree(entries []session.Entry, leafID string, metadata map[string]any) error {
	return sp.snapshotTree(entries, leafID, metadata, false)
}

func (sp *servePersister) SnapshotTreeAcknowledged(entries []session.Entry, leafID string, metadata map[string]any) error {
	return sp.snapshotTree(entries, leafID, metadata, true)
}

func (sp *servePersister) snapshotTree(entries []session.Entry, leafID string, metadata map[string]any, acknowledged bool) error {
	metadata = sp.withMCPTools(metadata)
	prompt := sp.currentPromptContext()
	sp.mu.Lock()
	if sp.deleted || sp.persisted == nil || sp.store == nil {
		sp.mu.Unlock()
		if acknowledged {
			return core.ErrProviderWaitNotSaved
		}
		return nil
	}
	// These entries come from no revision of the live tree (the compaction
	// commit saves a staged copy), so what is on disk no longer matches one.
	sp.savedTree = nil

	entries = append([]session.Entry(nil), entries...)
	snapshot := sp.treeSnapshotLocked(entries, leafID, metadata, prompt, voiceOfEntries(entries))
	store := sp.store
	// Save under the lock — see the rationale in Snapshot.
	err := store.Save(&snapshot)
	if err == nil {
		sp.recordSavedLocked(&snapshot)
	}
	sp.mu.Unlock()

	if err != nil {
		slog.Warn("session save failed", "error", err)
		return err
	}
	sp.saved()
	return nil
}

// SnapshotTreeRevision implements bus.TreeRevisionPersister. It saves like
// SnapshotTree, but skips the write when the tree is still at the revision
// last saved and the header (everything but the entries and the updated
// time) is the one on disk: each write rewrites the whole transcript.
func (sp *servePersister) SnapshotTreeRevision(tree *session.Tree, metadata map[string]any, acknowledged bool) error {
	metadata = sp.withMCPTools(metadata)
	prompt := sp.currentPromptContext()
	rev := tree.Rev()
	sp.mu.Lock()
	if sp.deleted || sp.persisted == nil || sp.store == nil {
		sp.mu.Unlock()
		if acknowledged {
			return core.ErrProviderWaitNotSaved
		}
		return nil
	}
	if acknowledged {
		if done, err := sp.journalLocked(tree); done {
			sp.mu.Unlock()
			if err != nil {
				return err
			}
			sp.saved()
			return nil
		}
	}
	if sp.treeSavedLocked(tree, rev) {
		// The entries on disk are this revision's: compare the header alone,
		// derived from what the saved file holds.
		header := sp.treeSnapshotLocked(nil, sp.persisted.LeafID, metadata, prompt, voiceFacts{sp.savedVoice, sp.savedWakeOwed})
		if sameSavedHeader(&header, sp.persisted) {
			sp.mu.Unlock()
			sp.saved()
			return nil
		}
	}
	// The deep copy runs outside sp.mu, as SnapshotTree's callers do it.
	sp.mu.Unlock()
	entries, leafID, rev := tree.SnapshotRev()
	sp.mu.Lock()
	if sp.deleted || sp.persisted == nil || sp.store == nil {
		sp.mu.Unlock()
		if acknowledged {
			return core.ErrProviderWaitNotSaved
		}
		return nil
	}
	snapshot := sp.treeSnapshotLocked(entries, leafID, metadata, prompt, voiceOfEntries(entries))
	if sp.treeSavedLocked(tree, rev) && sameSavedHeader(&snapshot, sp.persisted) {
		// Another save wrote this revision and header meanwhile.
		sp.mu.Unlock()
		sp.saved()
		return nil
	}

	var err error
	if sp.treeSavedLocked(tree, rev) && onlyCostChanged(&snapshot, sp.persisted) {
		// Spend with no new message (keep-alive pings) is not activity.
		snapshot.Updated = sp.persisted.Updated
		err = sp.store.SaveKeepingUpdated(&snapshot)
	} else {
		err = sp.store.Save(&snapshot)
	}
	if err == nil {
		sp.recordSavedLocked(&snapshot)
		sp.savedTree, sp.savedRev, sp.walRev = tree, rev, rev
	} else {
		sp.savedTree = nil
	}
	sp.mu.Unlock()

	if err != nil {
		slog.Warn("session save failed", "error", err)
		return err
	}
	sp.saved()
	return nil
}

// journalLocked is an acknowledged save of a tree that only grew (or moved
// its leaf) since the saved file was published: what it gained is appended to
// the session's journal, a few kilobytes synced instead of the whole
// transcript rewritten. Acknowledged means the conversation is on disk; the
// header waits for the next full save, which also retires the journal.
// done is false when the journal cannot be used (another tree, a Clear or
// compaction since, a v1 session, a voice delivery in the tail, a journal
// that is not this persister's) and
// the caller saves the whole session instead. Called under sp.mu.
func (sp *servePersister) journalLocked(tree *session.Tree) (done bool, err error) {
	if sp.savedTree == nil || sp.savedTree != tree || sp.savedFlat {
		return false, nil
	}
	tail, leaf, rev, ok := tree.TailSince(sp.walCount, sp.savedRev)
	if !ok {
		return false, nil
	}
	if len(tail) == 0 && leaf == sp.walLeaf {
		return true, nil
	}
	if v := voiceOfEntries(tail); len(v.saved) > 0 {
		// A voice delivery settles header state (the owed relays and wake
		// marker, settleVoiceOwed) that must reach disk in the same write
		// as the delivery, or a crash leaves both and the boot wakes twice.
		return false, nil
	}
	if err := sp.store.AppendJournal(sp.persisted.ID, sp.walCount, sp.walLeaf, tail, leaf); err != nil {
		slog.Warn("session journal append failed; saving the whole session", "session", sp.persisted.ID, "error", err)
		return false, nil
	}
	sp.walCount += len(tail)
	sp.walLeaf, sp.walRev = leaf, rev
	if ids := admissionReceiptIDs(&session.Session{Entries: tail}); len(ids) > 0 {
		if sp.savedReceipts == nil {
			sp.savedReceipts = map[string]bool{}
		}
		for id := range ids {
			sp.savedReceipts[id] = true
		}
	}
	return true, nil
}

// treeSnapshotLocked is the session file a tree save writes, with voice what
// voiceSaved says of entries. It keeps entries as given. Called under sp.mu.
func (sp *servePersister) treeSnapshotLocked(entries []session.Entry, leafID string, metadata map[string]any, prompt *session.PromptContext, voice voiceFacts) session.Session {
	snapshot := *sp.persisted
	snapshot.Title, snapshot.TitleSource, _ = sp.titleState() // see Snapshot
	snapshot.Version = session.SessionVersion
	snapshot.Entries = entries
	snapshot.LeafID = leafID
	sp.settleVoiceOwed(voice.saved, voice.wakeOwed)
	if prompt != nil {
		snapshot.PromptContext = prompt
	}
	snapshot.Metadata = sp.withColdChoice(session.ApplyPreservedMetadata(metadata, sp.preserved))
	// Clear v1 fields
	snapshot.Messages = nil
	snapshot.CompactionEpoch = 0
	return snapshot
}

// treeSavedLocked reports whether the file on disk holds tree's entries at
// revision rev. Called under sp.mu.
func (sp *servePersister) treeSavedLocked(tree *session.Tree, rev uint64) bool {
	return sp.savedTree != nil && sp.savedTree == tree && sp.savedRev == rev
}

// trustLoadedTree records that tree holds the entries sp.persisted was read
// with, so closing or reopening a session nothing changed writes nothing. A
// tree that was repaired while loading has moved past revision 0 and is
// saved as before. Called before the persister is attached.
func (sp *servePersister) trustLoadedTree(tree *session.Tree) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if tree == nil || sp.persisted == nil || sp.savedFlat {
		return
	}
	if tree.Len() != sp.savedCount || tree.LeafID() != sp.persisted.LeafID {
		return
	}
	// Read last: the revision only grows, so 0 here means no mutation came
	// before the reads above either. A journal on disk (a crash before the
	// end of a turn) is retired by a full save, so the first save is one.
	if tree.Rev() == 0 && !sp.store.HasJournal(sp.persisted.ID) {
		sp.savedTree, sp.savedRev = tree, 0
	}
}

// sameSavedHeader reports whether a tree snapshot and the last saved session
// differ in nothing but their entries and updated time. Both are encoded as
// the file encodes them, so a value decoded from disk (a float64 for an int,
// []any for []string) compares equal to the one that wrote it.
func sameSavedHeader(next, saved *session.Session) bool {
	if len(next.Messages) != 0 || len(saved.Messages) != 0 {
		return false
	}
	a, b := *next, *saved
	a.Entries, b.Entries = nil, nil
	a.Updated, b.Updated = time.Time{}, time.Time{}
	ja, err := json.Marshal(&a)
	if err != nil {
		return false
	}
	jb, err := json.Marshal(&b)
	if err != nil {
		return false
	}
	return bytes.Equal(ja, jb)
}

// onlyCostChanged reports whether next differs from saved in the session's
// accumulated cost alone (besides the entries and updated time).
func onlyCostChanged(next, saved *session.Session) bool {
	a := *next
	a.Metadata = make(map[string]any, len(next.Metadata))
	for k, v := range next.Metadata {
		a.Metadata[k] = v
	}
	if v, ok := saved.Metadata[session.MetaSessionCostUSD]; ok {
		a.Metadata[session.MetaSessionCostUSD] = v
	} else {
		delete(a.Metadata, session.MetaSessionCostUSD)
	}
	return sameSavedHeader(&a, saved)
}

// currentPromptContext is the session's frozen prompt for the next snapshot.
// Called before sp.mu, like withMCPTools: it reads the session's sources.
func (sp *servePersister) currentPromptContext() *session.PromptContext {
	if sp.promptContext == nil {
		return nil
	}
	return sp.promptContext()
}

// withMCPTools sets the live MCP tool snapshot into a snapshot's metadata, so
// the saved one is never the stale copy loaded with the session. Called before
// sp.mu: it reads the session's controller.
func (sp *servePersister) withMCPTools(metadata map[string]any) map[string]any {
	if sp.mcpTools == nil {
		return metadata
	}
	snap, ok := sp.mcpTools()
	sp.mu.Lock()
	delete(sp.preserved, session.MetaMCPTools)
	sp.mu.Unlock()
	if !ok {
		return metadata
	}
	if metadata == nil {
		metadata = make(map[string]any, 1)
	}
	metadata[session.MetaMCPTools] = snap
	return metadata
}

func (sp *servePersister) saved() {
	if sp.onSaved != nil {
		sp.onSaved()
	}
}

// savedNotice reports whether the last saved transcript holds the admission
// receipt (task notice or question answer) with id.
func (sp *servePersister) savedNotice(id string) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.persisted != nil && sp.savedReceipts[id]
}

// admissionReceiptIDs is the ids of the admission receipts s holds, by the
// rule transcriptHasNotice applies.
func admissionReceiptIDs(s *session.Session) map[string]bool {
	var ids map[string]bool
	add := func(custom map[string]any) {
		if !isAdmissionReceipt(custom) {
			return
		}
		if id, ok := custom["id"].(string); ok {
			if ids == nil {
				ids = map[string]bool{}
			}
			ids[id] = true
		}
	}
	for i := range s.Entries {
		add(s.Entries[i].Message.Custom)
	}
	for i := range s.Messages {
		add(s.Messages[i].Custom)
	}
	return ids
}

// saveTitle persists the session's current title out-of-band (e.g. background
// auto-titling, a rename) that would otherwise not land on disk until the next
// snapshot. The last snapshot's messages are reused, so this is safe to call
// any time.
//
// It takes no arguments on purpose: a caller that computed a title and was then
// descheduled must not write that stale value over a newer one. The write
// happens under the lock so it serializes with markDeleted: once a session is
// deleted this becomes a no-op and can never resurrect its file.
func (sp *servePersister) saveTitle() {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.deleted || sp.persisted == nil || sp.store == nil {
		return
	}
	title, source, closing := sp.titleState()
	if closing {
		// This runtime is being torn down: its own final flush owns the file,
		// and a resumed runtime may already have replaced it on disk.
		return
	}
	sp.persisted.Title = title
	sp.persisted.TitleSource = source
	snapshot, err := sp.savedSessionLocked()
	if err == nil {
		err = sp.store.Save(&snapshot)
	}
	if err == nil {
		sp.recordRewrittenLocked(&snapshot)
	}
	if err != nil {
		sp.savedTree = nil // persisted now holds a title the disk may lack
		slog.Warn("session title save failed", "error", err)
	}
}

// recordIdempotencyKey writes the Automation API key into the session metadata
// and saves synchronously. It is called only after the run's first prompt was
// accepted, so a session that never got one is never resolvable by key. The key
// also joins the preserved set, so it survives the snapshot rebuilds that
// reconstruct Metadata from scratch (same treatment as origin).
func (sp *servePersister) recordIdempotencyKey(key string) error {
	if key == "" {
		return nil
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.deleted || sp.persisted == nil || sp.store == nil {
		return nil
	}
	sp.persisted.SetIdempotencyKey(key)
	if sp.preserved == nil {
		sp.preserved = make(map[string]any, 1)
	}
	sp.preserved[session.MetaIdempotencyKey] = key
	snapshot, err := sp.savedSessionLocked()
	if err == nil {
		err = sp.store.Save(&snapshot)
	}
	if err == nil {
		sp.recordRewrittenLocked(&snapshot)
	}
	if err != nil {
		sp.savedTree = nil // persisted now holds a key the disk may lack
		return err
	}
	return nil
}

// recordOwnerDetached sets or clears the detach marker and saves synchronously.
// It is changed at runtime, so it is written to the preserved set as well as
// the persisted metadata; clearing must delete it from both, because
// ApplyPreservedMetadata only ever adds keys and a stale preserved entry would
// re-detach the session on the next snapshot.
func (sp *servePersister) recordOwnerDetached(detached bool) error {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.deleted || sp.persisted == nil || sp.store == nil {
		return nil
	}
	previousPersisted, hadPersisted := sp.persisted.Metadata[session.MetaOwnerDetached]
	previousPreserved, hadPreserved := sp.preserved[session.MetaOwnerDetached]
	sp.persisted.SetOwnerDetached(detached)
	if detached {
		if sp.preserved == nil {
			sp.preserved = make(map[string]any, 1)
		}
		sp.preserved[session.MetaOwnerDetached] = true
	} else {
		delete(sp.preserved, session.MetaOwnerDetached)
	}
	snapshot, err := sp.savedSessionLocked()
	if err == nil {
		err = sp.store.Save(&snapshot)
	}
	if err == nil {
		sp.recordRewrittenLocked(&snapshot)
	}
	if err != nil {
		sp.savedTree = nil // a failed write may or may not have replaced the file
		if hadPersisted {
			sp.persisted.Metadata[session.MetaOwnerDetached] = previousPersisted
		} else {
			delete(sp.persisted.Metadata, session.MetaOwnerDetached)
		}
		if hadPreserved {
			if sp.preserved == nil {
				sp.preserved = make(map[string]any, 1)
			}
			sp.preserved[session.MetaOwnerDetached] = previousPreserved
		} else {
			delete(sp.preserved, session.MetaOwnerDetached)
		}
		return err
	}
	return nil
}

// oweVoiceRelay records a voice relay as owed until a save holds it as a
// message; the caller saves before the relay counts as delivered.
func (sp *servePersister) oweVoiceRelay(deliveryID string, fields map[string]any) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.preserved == nil {
		sp.preserved = make(map[string]any, 2)
	}
	rec := map[string]any{"delivery_id": deliveryID}
	for k, v := range fields {
		rec[k] = v
	}
	sp.preserved[session.MetaVoiceRelays] = append(voiceRelayRecords(sp.preserved[session.MetaVoiceRelays]), rec)
}

// forgetVoiceRelay withdraws a relay that was never admitted.
func (sp *servePersister) forgetVoiceRelay(deliveryID string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	var keep []any
	for _, r := range voiceRelayRecords(sp.preserved[session.MetaVoiceRelays]) {
		if r.(map[string]any)["delivery_id"] != deliveryID {
			keep = append(keep, r)
		}
	}
	sp.setVoiceRelays(keep)
}

// owedVoiceRelays is the relays still owed, in the order they were given.
func (sp *servePersister) owedVoiceRelays() []map[string]any {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	var out []map[string]any
	for _, r := range voiceRelayRecords(sp.preserved[session.MetaVoiceRelays]) {
		out = append(out, r.(map[string]any))
	}
	return out
}

func (sp *servePersister) setVoiceRelays(relays []any) {
	if len(relays) == 0 {
		delete(sp.preserved, session.MetaVoiceRelays)
		return
	}
	sp.preserved[session.MetaVoiceRelays] = relays
}

// voiceRelayRecords reads MetaVoiceRelays, as set at runtime or as decoded
// from a saved header: a list of objects, anything else dropped.
func voiceRelayRecords(v any) []any {
	list, _ := v.([]any)
	out := make([]any, 0, len(list))
	for _, r := range list {
		if m, ok := r.(map[string]any); ok {
			if id, _ := m["delivery_id"].(string); id != "" {
				out = append(out, m)
			}
		}
	}
	return out
}

// settleVoiceOwed derives, on every save, what the snapshot owes: the relays
// not yet saved as messages, and the voice marker. The marker is true exactly
// when a saved minutes record has wake=true and the snapshot lacks its wake,
// or a relay is still owed; nothing sets it independently of the content
// being saved, so it can never disagree with the saved messages (a marker
// set before its record entered the snapshot was once dropped by an
// interleaved save and lost the wake after a crash).
//
// The marker stays in the header, as an index, because startup reads only
// headers: scanning every message of every session file at boot was
// rejected. Called under sp.mu.
func (sp *servePersister) settleVoiceOwed(saved map[string]bool, wakeOwed bool) {
	var relays []any
	for _, r := range voiceRelayRecords(sp.preserved[session.MetaVoiceRelays]) {
		if !saved[r.(map[string]any)["delivery_id"].(string)] {
			relays = append(relays, r)
		}
	}
	sp.setVoiceRelays(relays)
	if wakeOwed || len(relays) > 0 {
		if sp.preserved == nil {
			sp.preserved = make(map[string]any, 1)
		}
		sp.preserved[session.MetaVoiceWake] = true
	} else {
		delete(sp.preserved, session.MetaVoiceWake)
	}
}

// voiceFacts is what voiceSaved says of a conversation.
type voiceFacts struct {
	saved    map[string]bool
	wakeOwed bool
}

func voiceOfEntries(entries []session.Entry) voiceFacts {
	saved, wakeOwed := voiceSaved(&session.Session{Entries: entries})
	return voiceFacts{saved, wakeOwed}
}

// voiceSaved is the voice delivery IDs the session's messages hold, and
// whether they hold a minutes record whose wake they do not. One linear pass
// per save, over messages the save serializes anyway; sessions without voice
// records allocate nothing.
func voiceSaved(s *session.Session) (saved map[string]bool, wakeOwed bool) {
	var wakes []string
	visit := func(m *core.AgentMessage) {
		id := voiceDeliveryID(m.Custom)
		if id == "" {
			return
		}
		if saved == nil {
			saved = map[string]bool{}
		}
		saved[id] = true
		if m.Custom["kind"] == "minutes" && m.Custom["wake"] == true {
			wakes = append(wakes, voiceWakeID(id))
		}
	}
	if len(s.Entries) == 0 {
		for i := range s.Messages {
			visit(&s.Messages[i])
		}
	} else {
		for i := range s.Entries {
			if s.Entries[i].Type == session.EntryMessage {
				visit(&s.Entries[i].Message)
			}
		}
	}
	for _, w := range wakes {
		if !saved[w] {
			wakeOwed = true
		}
	}
	return saved, wakeOwed
}

// markDeleted prevents future Snapshot calls from writing to disk.
func (sp *servePersister) markDeleted() {
	sp.mu.Lock()
	sp.deleted = true
	sp.mu.Unlock()
}

// subagentStore returns a side store for persisting subagent transcripts next
// to this session's file, or nil if persistence is unavailable/deleted.
// storeDir is the directory of the session's file, or "" once deleted.
func (sp *servePersister) storeDir() string {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.deleted || sp.store == nil {
		return ""
	}
	return sp.store.Dir()
}

func (sp *servePersister) subagentStore(sessionID string) *session.SubagentStore {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.deleted || sp.store == nil {
		return nil
	}
	if sp.subagents == nil {
		sp.subagents = session.NewSubagentStore(sp.store.Dir(), sessionID)
	}
	return sp.subagents
}

// Serialize acknowledged sidecar writes with deletion, like root snapshots.
func (sp *servePersister) saveSubagentTranscript(sessionID string, transcript session.SubagentTranscript) error {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.deleted || sp.store == nil {
		return core.ErrProviderWaitNotSaved
	}
	if sp.subagents == nil {
		sp.subagents = session.NewSubagentStore(sp.store.Dir(), sessionID)
	}
	return sp.subagents.Save(transcript)
}

// saveSubagentCacheAudit overwrites the job's cache audit with a snapshot. The
// deleted check and the disk write share sp.mu, so a late snapshot can never
// recreate a side directory that deletion removed.
func (sp *servePersister) saveSubagentCacheAudit(sessionID string, a session.SubagentCacheAudit) error {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.deleted || sp.store == nil {
		return nil
	}
	if sp.subagents == nil {
		sp.subagents = session.NewSubagentStore(sp.store.Dir(), sessionID)
	}
	return sp.subagents.SaveCacheAudit(a)
}

// sessionDir returns the directory holding this session's json file, or "".
func (sp *servePersister) sessionDir() string {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.deleted || sp.store == nil {
		return ""
	}
	return sp.store.Dir()
}

// JournalsAcknowledgedSaves implements bus.JournalPersister: an acknowledged
// save of a session that only grew appends to its journal (journalLocked).
func (sp *servePersister) JournalsAcknowledgedSaves() {}

func (sp *servePersister) withColdChoice(meta map[string]any) map[string]any {
	if sp.keepToolWork.Load() {
		if meta == nil {
			meta = map[string]any{}
		}
		meta["keep_tool_work"] = true
	} else {
		delete(meta, "keep_tool_work")
	}
	return meta
}
