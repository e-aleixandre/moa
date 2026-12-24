package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// Tree is an append-only entry log that supports branching.
// It maintains an index for O(1) lookup and a leaf pointer for the current branch tip.
// All public methods are safe for concurrent use.
//
// Key methods:
//   - BuildContext() returns messages for the LLM (handles compaction)
//   - AllMessages() returns ALL messages along the current path (for display)
//   - Branch() moves the leaf to enable forking
//   - Snapshot() returns a deep-copied (entries, leafID) pair for persistence
type Tree struct {
	mu      sync.RWMutex
	entries []Entry        // append-only log (all entries from all branches)
	index   map[string]int // entry ID → index in entries slice
	leafID  string         // current branch tip
	// rev counts mutations, so a staged copy can tell whether the tree it was
	// taken from changed before it is adopted (see Stage).
	rev uint64
	// resetRev is the revision the last Clear or Adopt left: before it, the
	// entries were other ones. Every other change appends or moves the leaf.
	resetRev uint64
}

// NewTree creates an empty tree.
func NewTree() *Tree {
	return &Tree{
		index: make(map[string]int),
	}
}

// NewTreeFromEntries reconstructs a tree from persisted entries.
// Returns an error if the entries are invalid (see ValidateEntries).
func NewTreeFromEntries(entries []Entry, leafID string) (*Tree, error) {
	return NewTreeFromEntriesRepairing(entries, leafID, nil)
}

// ToolCallRepair gives a caller the first chance to close a tool call that has
// no result: it is told the call and the message that carried it, and returns
// the result to record, or false to leave the call to the generic repair.
type ToolCallRepair func(originMsgID string, call core.Content) (core.AgentMessage, bool)

// NewTreeFromEntriesRepairing is NewTreeFromEntries with repair consulted for
// each unresolved tool call before the generic "result unavailable" closes it.
func NewTreeFromEntriesRepairing(entries []Entry, leafID string, repair ToolCallRepair) (*Tree, error) {
	t := &Tree{
		entries: make([]Entry, len(entries)),
		index:   make(map[string]int, len(entries)),
		leafID:  leafID,
	}
	copy(t.entries, entries)
	for i, e := range t.entries {
		if e.Type == EntryMessage && e.Message.MsgID == "" {
			t.entries[i].Message.MsgID = e.ID
		}
		if _, exists := t.index[e.ID]; exists {
			return nil, fmt.Errorf("tree: duplicate entry ID: %s", e.ID)
		}
		t.index[e.ID] = i
	}
	// Validate parent references
	for _, e := range t.entries {
		if e.ParentID != "" {
			if _, ok := t.index[e.ParentID]; !ok {
				return nil, fmt.Errorf("tree: entry %s references missing parent %s", e.ID, e.ParentID)
			}
		}
	}
	if leafID != "" {
		if _, ok := t.index[leafID]; !ok {
			return nil, fmt.Errorf("tree: leaf %s not found in entries", leafID)
		}
		// Cycle detection: walk from leaf to root
		if err := t.detectCycle(leafID); err != nil {
			return nil, err
		}
	}
	// Older sessions may have been saved after a cancelled provider stream
	// recorded tool calls but before their results. Close only the unresolved
	// calls on the selected context; existing entries remain untouched.
	msgs, epoch := t.BuildContext()
	var origin map[string]string
	if repair != nil {
		origin = make(map[string]string)
		for _, m := range msgs {
			if m.Role != "assistant" {
				continue
			}
			for _, c := range m.Content {
				if c.Type == "tool_call" && c.ToolCallID != "" {
					origin[c.ToolCallID] = m.MsgID
				}
			}
		}
	}
	for _, tc := range unresolvedToolCalls(msgs, epoch) {
		if repair != nil {
			if res, ok := repair(origin[tc.ToolCallID], tc); ok {
				t.Append(Entry{Type: EntryMessage, Message: res})
				continue
			}
		}
		t.Append(Entry{
			Type: EntryMessage,
			Message: core.WrapMessage(core.NewToolResultMessage(
				tc.ToolCallID,
				tc.ToolName,
				[]core.Content{core.TextContent("Tool result unavailable: the previous run ended before a result was recorded.")},
				true,
			)),
		})
	}
	return t, nil
}

// detectCycle walks from the given entry to root, detecting cycles.
func (t *Tree) detectCycle(startID string) error {
	visited := make(map[string]bool)
	id := startID
	for id != "" {
		if visited[id] {
			return fmt.Errorf("tree: cycle detected at entry %s", id)
		}
		visited[id] = true
		idx, ok := t.index[id]
		if !ok {
			return fmt.Errorf("tree: missing entry %s in cycle check", id)
		}
		id = t.entries[idx].ParentID
	}
	return nil
}

// Append adds an entry as a child of the current leaf and advances the leaf.
// The entry's ID and Timestamp are set automatically. ParentID is set to the current leaf.
// The Message field is deep-copied to enforce immutability.
// Returns the assigned entry ID.
func (t *Tree) Append(e Entry) string {
	// Expensive work outside lock (independent of tree state)
	id := e.Message.MsgID
	if id == "" {
		id = generateEntryID()
		e.Message.MsgID = id
	}
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now()
	}
	e = DeepCopyEntry(e)

	// All state access under write lock
	t.mu.Lock()
	if _, exists := t.index[id]; exists {
		id = generateEntryID()
		e.Message.MsgID = id
	}
	e.ID = id
	e.ParentID = t.leafID
	t.entries = append(t.entries, e)
	t.index[e.ID] = len(t.entries) - 1
	t.leafID = e.ID
	t.rev++
	t.mu.Unlock()

	return e.ID
}

// Stage returns a private deep copy of the tree to build a change on, and the
// revision it was taken at. Nothing done to the copy is visible here until
// Adopt installs it whole.
func (t *Tree) Stage() (*Tree, uint64) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	c := &Tree{
		entries: make([]Entry, len(t.entries)),
		index:   make(map[string]int, len(t.index)),
		leafID:  t.leafID,
	}
	for i, e := range t.entries {
		c.entries[i] = DeepCopyEntry(e)
	}
	for id, i := range t.index {
		c.index[id] = i
	}
	return c, t.rev
}

// Adopt replaces this tree's contents with staged, a copy returned by Stage at
// revision rev, in one step: readers see the tree either before or after the
// whole change. It refuses (returns false) when the tree changed since the
// copy was taken, since installing it would discard that change. The pointer
// stays the same, so every holder of it sees the adopted state. staged must not
// be used afterwards.
func (t *Tree) Adopt(staged *Tree, rev uint64) bool {
	staged.mu.RLock()
	entries, index, leaf := staged.entries, staged.index, staged.leafID
	staged.mu.RUnlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.rev != rev {
		return false
	}
	t.entries, t.index, t.leafID = entries, index, leaf
	t.rev++
	t.resetRev = t.rev
	return true
}

// Branch moves the leaf pointer to the given entry ID.
// Next Append creates a child of that entry (starting a new branch).
// Returns an error if:
//   - the entry ID doesn't exist
//   - the target is a tool_result (would leave dangling tool_call)
//   - the resulting path (as BuildContext would see it) leaves any
//     assistant tool_call without a matching tool_result
func (t *Tree) Branch(entryID string) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if err := t.validBranchTargetLocked(entryID); err != nil {
		return err
	}
	t.leafID = entryID
	t.rev++
	return nil
}

// cleanLandingLocked reports whether a leaf at id leaves the conversation at a
// finished point: the root, or an entry that is a valid target once consecutive
// user messages above it are skipped. Steers delivered together are appended
// one after another, so a user parent alone says nothing about whether the
// turn above it was finished. Caller must hold at least a read lock.
func (t *Tree) cleanLandingLocked(id string) bool {
	if id == "" {
		return true
	}
	if t.validBranchTargetLocked(id) != nil {
		return false
	}
	for id != "" {
		e, ok := t.index[id]
		if !ok {
			return false
		}
		entry := t.entries[e]
		if entry.Type != EntryMessage || entry.Message.Role != "user" {
			return t.validBranchTargetLocked(id) == nil
		}
		id = entry.ParentID
	}
	return true
}

// BranchBefore moves the leaf to just before a user message, so the message can
// be edited and sent again as a sibling. It returns the new leaf, which is ""
// when nothing precedes the message (the branch becomes empty; the old one stays
// in the tree).
//
// A message sent while moa was working has a tool_result above it (directly,
// or through other steers delivered with it), and no branch may end there.
// Landing then falls back to the nearest earlier entry that is a valid target
// and not itself a user message: the last complete moa answer (or a boundary).
// A user message is skipped on the way up so the re-sent message never ends up
// right after another unanswered one.
func (t *Tree) BranchBefore(entryID string) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	idx, ok := t.index[entryID]
	if !ok {
		return "", fmt.Errorf("tree: unknown entry ID: %s", entryID)
	}
	e := t.entries[idx]
	if e.Type != EntryMessage || e.Message.Role != "user" {
		return "", fmt.Errorf("tree: entry %s is not a user message", entryID)
	}

	target := e.ParentID
	if !t.cleanLandingLocked(target) {
		for target != "" {
			pe := t.entries[t.index[target]]
			isUser := pe.Type == EntryMessage && pe.Message.Role == "user"
			if !isUser && t.validBranchTargetLocked(target) == nil {
				break
			}
			target = pe.ParentID
		}
	}
	t.leafID = target
	t.rev++
	return target, nil
}

// ValidBranchTarget reports whether branching to entryID would be accepted
// by Branch, without mutating the tree. Callers building branch-picker UIs
// should use this to filter candidates so they never offer a target that
// Branch would reject (e.g. an assistant turn with unresolved tool calls).
func (t *Tree) ValidBranchTarget(entryID string) error {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.validBranchTargetLocked(entryID)
}

// validBranchTargetLocked implements the Branch validity check.
// Caller must hold at least a read lock.
func (t *Tree) validBranchTargetLocked(entryID string) error {
	idx, ok := t.index[entryID]
	if !ok {
		return fmt.Errorf("tree: unknown entry ID: %s", entryID)
	}
	e := t.entries[idx]
	if e.Type == EntryMessage && e.Message.Role == "tool_result" {
		return fmt.Errorf("tree: cannot branch to tool_result entry (would leave dangling tool_call)")
	}
	path := t.pathToLocked(entryID)
	if err := validateToolCallBalance(entriesToContext(path, t.cutMissingLocked(path))); err != nil {
		return fmt.Errorf("tree: cannot branch to %s: %w", entryID, err)
	}
	return nil
}

// BranchTarget is a message entry Branch would accept, with the number of
// entries that name it as their parent.
type BranchTarget struct {
	Entry    Entry
	Children int
	// Parent is the ID of the nearest ancestor that is itself a visible
	// target (see branchVisible), skipping tool results, hidden roles,
	// boundaries and entries Branch would reject; "" when there is none. Its
	// raw child count can differ from the visible fan-out below it.
	Parent string
	// MidTurn is whether BranchBefore on this user message would not land on
	// its parent but fall back to an earlier complete answer: the message was
	// sent while moa was working, alone or with other steers. Always false
	// for other roles.
	MidTurn bool
}

// branchVisible reports whether a valid target is one a branch picker
// shows: what the user wrote and moa's answers.
func branchVisible(e *Entry) bool {
	return e.Message.Role == "user" || e.Message.Role == "assistant"
}

// branchTargetCtxEvery is how many visited entries pass between context
// checks in BranchTargets: often enough to stop within microseconds of a
// cancellation, rarely enough to stay off the profile.
const branchTargetCtxEvery = 1024

// BranchTargets returns, in log order, every message entry for which
// ValidBranchTarget reports nil, in one O(N) pass instead of one path copy per
// entry. It is the bulk form of that check and must agree with it exactly.
//
// The pass walks the tree from its roots keeping the tool-call balance of the
// context the current path would produce: a tool call is unresolved when its
// last call comes after its last result. That context starts at the entry the
// last boundary (compaction or non-empty fresh cut) keeps, which usually lies
// above the boundary on the path, so reaching a boundary rebuilds the balance
// from that entry; every other step adds or removes one entry's calls and is
// undone on the way back up. Trims only rewrite the text of results, never
// their call IDs, so they do not affect the balance; a prune folds only spans
// whose calls and results are all inside it (core.FoldBalanced), so neither
// does it.
//
// It returns ctx's error as soon as ctx is cancelled. The read lock is held
// for the whole pass.
func (t *Tree) BranchTargets(ctx context.Context) ([]BranchTarget, error) {
	t.mu.RLock()
	defer t.mu.RUnlock()

	n := len(t.entries)
	kids := make([][]int, n)
	var roots []int
	childCount := make(map[string]int, n)
	for i := range t.entries {
		parent := t.entries[i].ParentID
		if parent != "" {
			childCount[parent]++
		}
		if p, ok := t.index[parent]; ok && parent != "" {
			kids[p] = append(kids[p], i)
		} else {
			roots = append(roots, i)
		}
	}

	valid := make([]bool, n)
	parent := make([]int, n)
	midTurn := make([]bool, n)
	var st branchWalk
	visited := 0
	for _, root := range roots {
		st.reset()
		st.push(t, root)
		for len(st.frames) > 0 {
			f := &st.frames[len(st.frames)-1]
			if f.next == 0 {
				if visited++; visited%branchTargetCtxEvery == 0 {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
				}
				e := &t.entries[f.idx]
				// What cleanLandingLocked would answer for the parent, and
				// the nearest visible target above: a root's parent is either
				// none (a clean, empty landing) or an unknown ID (rejected).
				above := branchLanding{vis: -1, up: e.ParentID == "", clean: e.ParentID == ""}
				if len(st.frames) > 1 {
					above = st.frames[len(st.frames)-2].landing
				}
				accepted := (e.Type != EntryMessage || e.Message.Role != "tool_result") && len(st.pending) == 0
				valid[f.idx] = e.Type == EntryMessage && accepted
				isUser := e.Type == EntryMessage && e.Message.Role == "user"
				parent[f.idx] = above.vis
				midTurn[f.idx] = isUser && !above.clean
				f.landing = branchLanding{vis: above.vis, up: accepted, clean: accepted}
				if isUser {
					f.landing.up = above.up
					f.landing.clean = accepted && above.up
				}
				if valid[f.idx] && branchVisible(e) {
					f.landing.vis = f.idx
				}
			}
			if f.next < len(kids[f.idx]) {
				child := kids[f.idx][f.next]
				f.next++
				st.push(t, child)
				continue
			}
			st.pop()
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var out []BranchTarget
	for i := range t.entries {
		if valid[i] {
			target := BranchTarget{Entry: t.entries[i], Children: childCount[t.entries[i].ID], MidTurn: midTurn[i]}
			if parent[i] >= 0 {
				target.Parent = t.entries[parent[i]].ID
			}
			out = append(out, target)
		}
	}
	return out, nil
}

// branchWalk is the running state of BranchTargets: the context the path from
// a root to the entry on top of frames would produce, as far as its tool-call
// balance goes.
type branchWalk struct {
	frames []branchFrame
	// Boundary deciding where the context starts (see effectiveBoundary).
	hasBoundary bool
	boundaryID  string
	firstKept   string
	recovering  bool
	// collecting is whether the context already started: always true without a
	// boundary, and from the first path entry the boundary keeps otherwise.
	collecting bool
	pending    map[string]struct{}
	undo       []pendingUndo
}

type branchFrame struct {
	idx  int
	next int
	// State to restore on pop. savedPending is non-nil only when this entry
	// replaced the pending set (a boundary); undoMark is where this entry's
	// own edits to the set start in undo.
	hasBoundary  bool
	boundaryID   string
	firstKept    string
	recovering   bool
	collecting   bool
	savedPending map[string]struct{}
	replaced     bool
	undoMark     int
	// landing is set when the entry is first visited and read by its
	// children.
	landing branchLanding
}

// branchLanding is what BranchTargets knows about an entry for the entries
// below it. vis is the index of the nearest visible target at or above it
// (-1 for none). clean is cleanLandingLocked of the entry; up is the same
// answer with consecutive user messages skipped and not checked themselves,
// which is how cleanLandingLocked walks past the steers above a landing.
type branchLanding struct {
	vis   int
	up    bool
	clean bool
}

type pendingUndo struct {
	id      string
	present bool
}

func (w *branchWalk) reset() {
	w.frames = w.frames[:0]
	w.hasBoundary, w.boundaryID, w.firstKept, w.recovering = false, "", "", false
	w.collecting = true
	w.pending = map[string]struct{}{}
	w.undo = w.undo[:0]
}

// add applies one entry to pending when it is part of the context.
func (w *branchWalk) add(e *Entry) {
	if !w.collecting || e.Type != EntryMessage || !isLLMRole(e.Message.Role) {
		return
	}
	switch e.Message.Role {
	case "assistant":
		for _, c := range e.Message.Content {
			if c.Type == "tool_call" && c.ToolCallID != "" {
				w.set(c.ToolCallID, true)
			}
		}
	case "tool_result":
		w.set(e.Message.ToolCallID, false)
	}
}

func (w *branchWalk) set(id string, present bool) {
	_, was := w.pending[id]
	if was == present {
		return
	}
	w.undo = append(w.undo, pendingUndo{id: id, present: was})
	if present {
		w.pending[id] = struct{}{}
	} else {
		delete(w.pending, id)
	}
}

func (w *branchWalk) push(t *Tree, idx int) {
	e := &t.entries[idx]
	f := branchFrame{
		idx: idx, hasBoundary: w.hasBoundary, boundaryID: w.boundaryID, firstKept: w.firstKept,
		recovering: w.recovering, collecting: w.collecting, undoMark: len(w.undo),
	}
	w.frames = append(w.frames, f)

	boundary := e.Type == EntryCompaction || (e.Type == EntryFresh && !e.Fresh.IsEmpty())
	if boundary {
		f := &w.frames[len(w.frames)-1]
		f.savedPending, f.replaced = w.pending, true
		w.pending = map[string]struct{}{}
		w.hasBoundary, w.boundaryID = true, e.ID
		if e.Type == EntryCompaction {
			w.firstKept = e.Compaction.FirstKeptEntryID
			_, kept := t.index[w.firstKept]
			w.recovering = w.firstKept == "" || !kept
		} else {
			w.firstKept = e.Fresh.FirstKeptEntryID
			w.recovering = false
		}
		_, w.firstKept = followCut(w.firstKept, len(w.frames)-1, func(i int) *Entry { return &t.entries[w.frames[i].idx] })
		// Replay the whole path: the context starts at its first entry the
		// boundary keeps, which is normally above this one.
		w.collecting = false
		for i := range w.frames {
			pe := &t.entries[w.frames[i].idx]
			w.start(pe)
			w.add(pe)
		}
		return
	}
	if w.hasBoundary && !w.collecting {
		w.start(e)
	}
	w.add(e)
}

// start begins collecting at the entry the boundary keeps.
func (w *branchWalk) start(e *Entry) {
	if e.ID == w.firstKept || (w.recovering && e.ID == w.boundaryID) {
		w.collecting = true
	}
}

func (w *branchWalk) pop() {
	f := w.frames[len(w.frames)-1]
	w.frames = w.frames[:len(w.frames)-1]
	if f.replaced {
		// The edits since undoMark were made on the set this entry created.
		w.pending = f.savedPending
	} else {
		for i := len(w.undo) - 1; i >= f.undoMark; i-- {
			u := w.undo[i]
			if u.present {
				w.pending[u.id] = struct{}{}
			} else {
				delete(w.pending, u.id)
			}
		}
	}
	w.undo = w.undo[:f.undoMark]
	w.hasBoundary, w.boundaryID, w.firstKept, w.recovering, w.collecting = f.hasBoundary, f.boundaryID, f.firstKept, f.recovering, f.collecting
}

// HasMsgID reports whether an ID is reserved anywhere in the tree, by an entry
// or a legacy message identity. Uniqueness spans every branch: navigating away
// does not release an ID, and rebuilt summaries share their boundary's entry ID.
func (t *Tree) HasMsgID(msgID string) bool {
	if msgID == "" {
		return false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	// Every entry ID is reserved, not only message entries: a compaction, trim
	// or fresh boundary ID may be reused as a message ID (the rebuilt summary
	// does), and sync treats any existing entry ID as already stored, so a new
	// message minted with such an ID would be silently dropped. The index
	// answers this in O(1); scan for legacy messages whose MsgID differs from
	// their entry ID.
	if _, ok := t.index[msgID]; ok {
		return true
	}
	for _, e := range t.entries {
		if e.Type == EntryMessage && e.Message.MsgID == msgID {
			return true
		}
	}
	return false
}

// Clear resets the tree to empty state.
func (t *Tree) Clear() {
	t.mu.Lock()
	t.entries = nil
	t.index = make(map[string]int)
	t.leafID = ""
	t.rev++
	t.resetRev = t.rev
	t.mu.Unlock()
}

// LeafID returns the current branch tip entry ID.
func (t *Tree) LeafID() string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.leafID
}

// Entries returns a shallow copy of all entries.
// For persistence, prefer Snapshot() which deep-copies messages.
func (t *Tree) Entries() []Entry {
	t.mu.RLock()
	defer t.mu.RUnlock()
	cp := make([]Entry, len(t.entries))
	copy(cp, t.entries)
	return cp
}

// Snapshot returns a deep copy of all entries and the current leaf ID atomically.
// Entries are deep-copied (including messages) so the caller can serialize without races.
// Use this instead of separate Entries()+LeafID() calls for persistence.
func (t *Tree) Snapshot() ([]Entry, string) {
	t.mu.RLock()
	entries := make([]Entry, len(t.entries))
	for i, e := range t.entries {
		entries[i] = DeepCopyEntry(e)
	}
	leafID := t.leafID
	t.mu.RUnlock()
	return entries, leafID
}

// Rev returns the tree's mutation counter: it changes with every Append,
// Branch, BranchBefore, Clear and Adopt, and entries are never mutated in
// place, so two equal revisions of one tree hold the same entries and leaf.
func (t *Tree) Rev() uint64 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.rev
}

// SnapshotRev is Snapshot plus the revision the copy was taken at.
func (t *Tree) SnapshotRev() ([]Entry, string, uint64) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	entries := make([]Entry, len(t.entries))
	for i, e := range t.entries {
		entries[i] = DeepCopyEntry(e)
	}
	return entries, t.leafID, t.rev
}

// TailSince returns deep copies of the entries from index from on, the leaf
// and the revision, when since the revision since the tree only grew or moved
// its leaf (no Clear or Adopt) and holds at least from entries: what a
// journal must add to a saved copy of the tree at since. ok is false
// otherwise.
func (t *Tree) TailSince(from int, since uint64) (tail []Entry, leafID string, rev uint64, ok bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.resetRev > since || t.rev < since || from > len(t.entries) {
		return nil, "", 0, false
	}
	tail = make([]Entry, len(t.entries)-from)
	for i := range tail {
		tail[i] = DeepCopyEntry(t.entries[from+i])
	}
	return tail, t.leafID, t.rev, true
}

// Len returns the total number of entries across all branches.
func (t *Tree) Len() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return len(t.entries)
}

// Entry returns an entry by ID.
func (t *Tree) Entry(id string) (Entry, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	idx, ok := t.index[id]
	if !ok {
		return Entry{}, false
	}
	return t.entries[idx], true
}

// Path returns entries from root to the current leaf, in order.
// Returned entries are shallow copies; do not mutate.
func (t *Tree) Path() []Entry {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.leafID == "" {
		return nil
	}
	return t.pathToLocked(t.leafID)
}

// pathToLocked returns entries from root to the given entry ID, in order.
// Caller must hold at least a read lock.
func (t *Tree) pathToLocked(id string) []Entry {
	idxs := t.pathIndexesLocked(id)
	if len(idxs) == 0 {
		return nil
	}
	path := make([]Entry, len(idxs))
	for i, idx := range idxs {
		path[i] = t.entries[idx]
	}
	return path
}

// pathIndexesLocked returns the positions in t.entries of the root→id path.
// It sizes the result exactly (one walk to count, one to fill) instead of
// growing a stack by appends: on a long session the doubling copies of
// 488-byte entries dominated the cost of opening it. Callers that only read a
// projection of the path use the indexes and never copy an Entry.
// Caller must hold at least a read lock.
func (t *Tree) pathIndexesLocked(id string) []int {
	n := 0
	for cur := id; cur != ""; n++ {
		idx, ok := t.index[cur]
		if !ok {
			break
		}
		cur = t.entries[idx].ParentID
	}
	if n == 0 {
		return nil
	}
	idxs := make([]int, n)
	for cur, i := id, n-1; i >= 0; i-- {
		idx := t.index[cur]
		idxs[i] = idx
		cur = t.entries[idx].ParentID
	}
	return idxs
}

// Children returns direct children of the given entry.
// Returned entries are shallow copies; do not mutate.
func (t *Tree) Children(entryID string) []Entry {
	t.mu.RLock()
	defer t.mu.RUnlock()
	var children []Entry
	for _, e := range t.entries {
		if e.ParentID == entryID {
			children = append(children, e)
		}
	}
	return children
}

// BuildContext returns messages for the LLM provider and the compaction epoch.
//
// Algorithm:
//  1. Walk the current path (root → leaf)
//  2. Find the LAST compaction entry (most recent wins for multi-compaction)
//  3. If compaction found: emit compaction_summary + messages from firstKeptEntryID → leaf
//  4. If no compaction: emit all message entries
//  5. Only include LLM-relevant roles (user, assistant, tool_result, compaction_summary)
func (t *Tree) BuildContext() ([]core.AgentMessage, int) {
	// Snapshot path under lock, process outside
	t.mu.RLock()
	var path []Entry
	if t.leafID != "" {
		path = t.pathToLocked(t.leafID)
	}
	cutMissing := t.cutMissingLocked(path)
	t.mu.RUnlock()

	return entriesToContext(path, cutMissing)
}

// cutMissingLocked reports whether the boundary that decides path's context is
// a compaction whose cut is empty or names no entry anywhere in the tree. A
// target on another branch exists and does not count. The answer is taken with
// the path, under the same lock, so both describe one state of the tree.
// Caller must hold at least a read lock.
func (t *Tree) cutMissingLocked(path []Entry) bool {
	b := effectiveBoundary(path)
	if b == nil || b.Type != EntryCompaction {
		return false
	}
	if b.Compaction.FirstKeptEntryID == "" {
		return true
	}
	_, ok := t.index[b.Compaction.FirstKeptEntryID]
	return !ok
}

// effectiveBoundary returns the entry that decides where path's context
// starts: the last compaction or non-empty fresh cut, or nil.
func effectiveBoundary(path []Entry) *Entry {
	if i := effectiveBoundaryIndex(path); i >= 0 {
		return &path[i]
	}
	return nil
}

// effectiveBoundaryIndex is the position of effectiveBoundary on path, or -1.
func effectiveBoundaryIndex(path []Entry) int {
	for i := len(path) - 1; i >= 0; i-- {
		switch path[i].Type {
		case EntryCompaction:
			return i
		case EntryFresh:
			if !path[i].Fresh.IsEmpty() {
				return i
			}
		}
	}
	return -1
}

// TrimWatermark returns the MsgID up to which the current path has already
// been trimmed, or "" when no trim applies. The agent carries it so the next
// trim can only move forward: without it, a restored session would plan from
// scratch and re-elide a region already elided under possibly different rules.
func (t *Tree) TrimWatermark() string {
	t.mu.RLock()
	var path []Entry
	if t.leafID != "" {
		path = t.pathToLocked(t.leafID)
	}
	t.mu.RUnlock()

	watermark := ""
	for _, e := range path {
		if e.Type == EntryTrim && e.Trim.WatermarkEntryID != "" {
			watermark = e.Trim.WatermarkEntryID
		}
	}
	return watermark
}

// entriesToContext implements the BuildContext algorithm over an already
// resolved root→leaf path. Extracted so validBranchTargetLocked can compute
// the exact context a candidate branch target would produce (including
// compaction handling) without mutating the tree.
//
// Trims are replayed last, chronologically, over whatever the compaction logic
// emitted. Applying them to the retained suffix too is deliberate: a
// compaction keeps its suffix as it stood in memory, placeholders included, so
// a rebuild that restored those originals would hand the provider a context it
// has never seen — different bytes, cold cache, different behaviour.
//
// cutMissing says the last boundary is a compaction whose cut exists nowhere
// (see cutMissingLocked). Such a cut used to leave the summary alone, dropping
// every later turn the transcript still shows. The context instead resumes
// right after the boundary: the messages before it stay summarised, and the
// unknown first kept one is not guessed at.
func entriesToContext(path []Entry, cutMissing bool) ([]core.AgentMessage, int) {
	if len(path) == 0 {
		return nil, 0
	}

	// Find the last compaction entry and count context-editing entries. The
	// epoch counts trims as well as compactions: the agent bumps the same
	// counter for both (a trim invalidates the anchored usage exactly as a
	// compaction does), so a reload that counted only compactions would stamp
	// assistants with an epoch no restored message matches.
	//
	// A fresh cut is a boundary like a compaction, only without a summary:
	// whichever of the two came last decides where the context starts.
	//
	// A prune is replayed like a trim, in the same chronological sequence:
	// a prune can fold the message an earlier trim stopped at, and only the
	// order in which they happened reproduces the live context (see
	// core.ApplyContextEdits).
	var edits []core.ContextEdit
	epoch := 0
	for i := range path {
		switch path[i].Type {
		case EntryCompaction:
			epoch++
		case EntryFresh:
			if !path[i].Fresh.IsEmpty() {
				epoch++
			}
		case EntryTrim:
			edits = append(edits, core.ContextEdit{Trim: &core.TrimSpan{
				WatermarkMsgID: path[i].Trim.WatermarkEntryID,
				Version:        path[i].Trim.ProjectionVersion,
			}})
			epoch++
		case EntryPrune:
			if path[i].Prune.IsEmpty() {
				continue
			}
			edits = append(edits, core.ContextEdit{Prune: &path[i].Prune.Spec})
			epoch++
		}
	}

	at := effectiveBoundaryIndex(path)
	if at < 0 {
		// No compaction: emit all message entries
		return core.ApplyContextEdits(collectMessages(path), edits), epoch
	}
	lastBoundary := &path[at]
	recovering := cutMissing && lastBoundary.Type == EntryCompaction

	var msgs []core.AgentMessage
	firstKept := lastBoundary.Fresh.FirstKeptEntryID
	if lastBoundary.Type == EntryCompaction {
		// With compaction: summary + messages from firstKeptEntryID onward
		firstKept = lastBoundary.Compaction.FirstKeptEntryID
		msgs = append(msgs, compactionSummary(lastBoundary))
	}
	earlier, firstKept := FollowCut(path[:at], firstKept)
	for _, c := range earlier {
		msgs = append(msgs, compactionSummary(c))
	}

	// Find firstKeptEntryID in the path and emit from there
	collecting := false
	for _, e := range path {
		if e.ID == firstKept || (recovering && e.ID == lastBoundary.ID) {
			collecting = true
		}
		if collecting && e.Type == EntryMessage && isLLMRole(e.Message.Role) {
			m := e.Message
			// Its usage was measured on a prefix that cannot be rebuilt, so it
			// must not anchor the estimate. Clearing it on this copy leaves
			// the recorded usage and cost untouched. A live reply anchors
			// again; after a reload it is cleared too while the cut stays.
			if recovering && m.Role == "assistant" {
				m.Usage = nil
			}
			msgs = append(msgs, m)
		}
	}

	return withoutRepeatedSummaries(core.ApplyContextEdits(msgs, edits), path), epoch
}

// compactionSummary is the summary a compaction entry puts in the context. It
// takes the boundary's ID: the tree already holds it, so the syncer recognises
// the rebuilt summary instead of persisting it as a new message on every
// reopen, and a prune fold anchored at the summary replays over it.
func compactionSummary(e *Entry) core.AgentMessage {
	return core.AgentMessage{
		Message: core.Message{
			Role:    "compaction_summary",
			MsgID:   e.ID,
			Content: []core.Content{core.TextContent(e.Compaction.Summary)},
		},
	}
}

// FollowCut resolves the cut of a boundary placed right after path. A cut
// normally names the first kept message. It can also name an earlier
// compaction: the context then resumes where that compaction's own context
// started, its summary first, so a prune fold that began at the summary
// replays. That happens when the cut was taken at a fold note whose span
// started at the summary (see bus keptMessageID). FollowCut returns the
// compactions crossed, outermost first, and the cut they lead to, which is the
// input when it names no compaction on path. Each step only looks above the
// compaction it crossed, so a malformed cut cannot loop.
func FollowCut(path []Entry, cut string) ([]*Entry, string) {
	return followCut(cut, len(path), func(i int) *Entry { return &path[i] })
}

// followCut is FollowCut over the n entries of a path read through at.
func followCut(cut string, n int, at func(int) *Entry) ([]*Entry, string) {
	var crossed []*Entry
	for i := n - 1; i >= 0; i-- {
		if e := at(i); e.ID == cut {
			if e.Type != EntryCompaction {
				break
			}
			// Cross only when the compaction's own cut names an earlier entry
			// of the path; an empty or pruned one would lose the context.
			next := e.Compaction.FirstKeptEntryID
			found := false
			for j := 0; next != "" && j < i; j++ {
				if at(j).ID == next {
					found = true
					break
				}
			}
			if !found {
				break
			}
			crossed = append(crossed, e)
			cut = next
		}
	}
	return crossed, cut
}

// withoutRepeatedSummaries drops a compaction_summary message that repeats,
// byte for byte, both a summary already emitted and the summary of a compaction
// on the path. Before the boundary lent its ID to the rebuilt summary, every
// reopened session could persist that projection as an ordinary message, once
// per reopen. Those copies stay in the history; the model gets each summary
// once. The first occurrence is kept, so a fresh cut that retains a copy (and
// emits no summary of its own) keeps it, and a summary with any other text is
// never touched. It runs after the trims so they replay over exactly the
// messages they were planned on. msgs is owned by the caller and filtered in
// place.
func withoutRepeatedSummaries(msgs []core.AgentMessage, path []Entry) []core.AgentMessage {
	compacted := map[string]bool{}
	boundaries := map[string]bool{}
	for i := range path {
		if path[i].Type == EntryCompaction {
			compacted[path[i].Compaction.Summary] = true
			boundaries[path[i].ID] = true
		}
	}
	seen := map[string]bool{}
	dropped := false
	out := msgs[:0]
	for _, m := range msgs {
		if m.Role == "compaction_summary" && len(m.Content) == 1 && m.Content[0].Type == "text" && compacted[m.Content[0].Text] {
			// A summary projected from a boundary is never a copy, even when
			// two compactions wrote the same text (a cut through an earlier
			// compaction keeps both).
			if seen[m.Content[0].Text] && !boundaries[m.MsgID] {
				dropped = true
				continue
			}
			seen[m.Content[0].Text] = true
		}
		// A removed copy may have been part of a later usage anchor's prefix.
		// Without recording which projection supplied that anchor, invalidate it
		// conservatively here; the next live response supplies a fresh one.
		// Assigning on the message copy leaves historical usage/cache/cost intact.
		if dropped && m.Role == "assistant" {
			m.Usage = nil
		}
		out = append(out, m)
	}
	return out
}

// AllMessages returns ALL messages along the current path (for display).
// Includes pre-compaction messages. Compaction entries become synthetic status messages.
func (t *Tree) AllMessages() []core.AgentMessage {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.leafID == "" {
		return displayMessagesOf(nil)
	}
	return displayMessagesOf(t.pathPtrsLocked(t.leafID))
}

// pathPtrsLocked is the root→id path as pointers into t.entries: eight bytes a
// step instead of a copied Entry. The pointers are only valid while the read
// lock is held (an append may move the backing array), so the projection runs
// under it; entries are never mutated in place.
func (t *Tree) pathPtrsLocked(id string) []*Entry {
	idxs := t.pathIndexesLocked(id)
	ptrs := make([]*Entry, len(idxs))
	for i, idx := range idxs {
		ptrs[i] = &t.entries[idx]
	}
	return ptrs
}

// VisitDisplayMessages calls fn, in transcript order, with every message
// entry of the current path. Compaction, trim and fresh markers are not
// visited: they are session_event rows, never assistant turns. It lets an
// aggregate over the transcript (see core.CacheUsageAccumulator) run without
// materialising the projection. fn must not retain the pointer nor call back
// into the tree.
func (t *Tree) VisitDisplayMessages(fn func(*core.AgentMessage)) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.leafID == "" {
		return
	}
	for _, idx := range t.pathIndexesLocked(t.leafID) {
		if e := &t.entries[idx]; e.Type == EntryMessage {
			fn(&e.Message)
		}
	}
}

// VisitTranscript calls fn, in order, with every message of the current path
// as originally recorded — including what a compaction, trim or fresh start
// keeps away from the model — and with a session_event at each of those
// boundaries, where its entry sits. It reads under the tree's lock without
// materialising the projection: fn must not retain the pointer nor call back
// into the tree.
func (t *Tree) VisitTranscript(fn func(*core.AgentMessage)) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.leafID == "" {
		return
	}
	for _, idx := range t.pathIndexesLocked(t.leafID) {
		e := &t.entries[idx]
		text := ""
		switch e.Type {
		case EntryMessage:
			fn(&e.Message)
			continue
		case EntryCompaction:
			text = fmt.Sprintf("✂ Context compacted (%dK tokens summarized)", e.Compaction.TokensBefore/1000)
		case EntryTrim:
			text = TrimMarkerText(e.Trim.TokensRemoved)
		case EntryFresh:
			if e.Fresh.IsEmpty() {
				continue
			}
			text = FreshMarkerText
		case EntryPrune:
			if e.Prune.IsEmpty() {
				continue
			}
			text = PruneMarkerText(e.Prune.Telemetry)
		default:
			continue
		}
		marker := core.AgentMessage{Message: core.Message{
			Role:      "session_event",
			MsgID:     e.ID,
			Content:   []core.Content{core.TextContent(text)},
			Timestamp: e.Timestamp.Unix(),
		}}
		fn(&marker)
	}
}

// LastCompactionID returns the ID of the last compaction on the current path
// ("" if none): the ID VisitTranscript gives that compaction's marker.
func (t *Tree) LastCompactionID() string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.leafID == "" {
		return ""
	}
	idxs := t.pathIndexesLocked(t.leafID)
	for i := len(idxs) - 1; i >= 0; i-- {
		if e := &t.entries[idxs[i]]; e.Type == EntryCompaction {
			return e.ID
		}
	}
	return ""
}

// DisplayMessagesSince returns the display projection strictly after entryID
// when entryID is on the current root-to-leaf path. The boolean is false for
// an empty, unknown, or off-path token; callers must then use a full snapshot.
// A compaction remains a display marker, exactly as it does in AllMessages.
func (t *Tree) DisplayMessagesSince(entryID string) ([]core.AgentMessage, bool) {
	if entryID == "" {
		return nil, false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.leafID == "" {
		return nil, false
	}
	path := t.pathPtrsLocked(t.leafID)
	for i, entry := range path {
		if entry.ID == entryID {
			return displayMessagesOf(path[i+1:]), true
		}
	}
	return nil, false
}

// displayMessagesOf projects tree entries for display: messages pass through and
// compactions become synthetic status markers.
func displayMessagesOf(entries []*Entry) []core.AgentMessage {
	// A fresh marker is drawn at the cut, right before the first message the
	// model still sees, not where the entry was appended: the line has to say
	// "the model's context starts here". When the cut point is not in this
	// slice (a resume suffix), it falls back to the entry's own position.
	// The presence set is a map over every message ID; only fresh entries
	// consult it, so it is built only when the slice has one.
	var freshAt map[string][]Entry
	var present map[string]bool
	for _, e := range entries {
		if e.Type == EntryFresh && !e.Fresh.IsEmpty() {
			present = make(map[string]bool, len(entries))
			for _, m := range entries {
				if m.Type == EntryMessage {
					present[m.ID] = true
				}
			}
			break
		}
	}
	if present != nil {
		freshAt = map[string][]Entry{}
		for _, e := range entries {
			if e.Type == EntryFresh && !e.Fresh.IsEmpty() && present[e.Fresh.FirstKeptEntryID] {
				freshAt[e.Fresh.FirstKeptEntryID] = append(freshAt[e.Fresh.FirstKeptEntryID], *e)
			}
		}
	}
	msgs := make([]core.AgentMessage, 0, len(entries))
	for _, e := range entries {
		switch e.Type {
		case EntryMessage:
			for _, f := range freshAt[e.ID] {
				msgs = append(msgs, freshMarker(f))
			}
			msgs = append(msgs, e.Message)
		case EntryCompaction:
			text := fmt.Sprintf("✂ Context compacted (%dK tokens summarized)", e.Compaction.TokensBefore/1000)
			msgs = append(msgs, core.AgentMessage{
				Message: core.Message{
					Role:      "session_event",
					MsgID:     e.ID,
					Content:   []core.Content{core.TextContent(text)},
					Timestamp: e.Timestamp.Unix(),
				},
				Custom: map[string]any{"type": "compaction_marker", "summary": e.Compaction.Summary, "tokens_before": e.Compaction.TokensBefore, "read_files": append([]string(nil), e.Compaction.ReadFiles...), "modified_files": append([]string(nil), e.Compaction.ModifiedFiles...)},
			})
		case EntryTrim:
			// The transcript keeps the original outputs: the reader can still
			// inspect what happened, and the marker is what makes explicit
			// that the model no longer sees them.
			msgs = append(msgs, core.AgentMessage{
				Message: core.Message{
					Role:      "session_event",
					MsgID:     e.ID,
					Content:   []core.Content{core.TextContent(TrimMarkerText(e.Trim.TokensRemoved))},
					Timestamp: e.Timestamp.Unix(),
				},
				Custom: map[string]any{"type": "trim_marker", "results": e.Trim.Results, "tokens_removed": e.Trim.TokensRemoved},
			})
		case EntryFresh:
			if e.Fresh.IsEmpty() || present[e.Fresh.FirstKeptEntryID] {
				continue
			}
			msgs = append(msgs, freshMarker(*e))
		case EntryPrune:
			if e.Prune.IsEmpty() {
				continue
			}
			msgs = append(msgs, pruneMarker(*e))
		}
	}
	if len(msgs) == 0 {
		return nil
	}
	return msgs
}

// freshMarker is the display projection of a fresh entry. The messages above
// it stay readable; the model only sees from FirstKeptEntryID on. The client
// uses first_kept_msg_id to draw a live or resumed marker at the same place a
// full reload does.
func freshMarker(e Entry) core.AgentMessage {
	return core.AgentMessage{
		Message: core.Message{
			Role:      "session_event",
			MsgID:     e.ID,
			Content:   []core.Content{core.TextContent(FreshMarkerText)},
			Timestamp: e.Timestamp.Unix(),
		},
		Custom: map[string]any{"type": "fresh_marker", "first_kept_msg_id": e.Fresh.FirstKeptEntryID, "tokens_before": e.Fresh.TokensBefore, "tokens_after": e.Fresh.TokensAfter},
	}
}

// pruneMarker is the display projection of a prune entry. It reuses the trim
// marker's shape on purpose: for the reader both say the same thing — the
// messages above are still here, the model stopped seeing part of them — and
// every client already draws that row. The notes themselves stay out of the
// transcript; they are the model's working copy, not something it said.
func pruneMarker(e Entry) core.AgentMessage {
	m := PruneMarker(e.ID, e.Prune.Spec, e.Prune.Telemetry)
	m.Timestamp = e.Timestamp.Unix()
	return m
}

// PruneMarker builds the prune row under id. Shared by the live event and the
// durable entry.
func PruneMarker(id string, spec core.PruneSpec, tel core.PruneTelemetry) core.AgentMessage {
	kind := "prune"
	if tel.Manual {
		kind = "cold_return"
	}
	return core.AgentMessage{
		Message: core.Message{
			Role:    "session_event",
			MsgID:   id,
			Content: []core.Content{core.TextContent(PruneMarkerText(tel))},
		},
		Custom: map[string]any{"type": "trim_marker", "kind": kind, "folds": len(spec.Folds), "elides": len(spec.Elides), "tokens_removed": PruneTokensRemoved(tel)},
	}
}

// PruneTokensRemoved is what a prune freed, by its own estimate.
func PruneTokensRemoved(t core.PruneTelemetry) int {
	if t.TokensBefore <= t.TokensAfterEst {
		return 0
	}
	return t.TokensBefore - t.TokensAfterEst
}

// PruneMarkerText is the one line the transcript shows where the model pruned
// its context. Shared by the live event and the durable entry, like
// TrimMarkerText.
func PruneMarkerText(t core.PruneTelemetry) string {
	if t.Manual {
		return fmt.Sprintf("✂ Old tool work dropped · ~%dK tokens freed", PruneTokensRemoved(t)/1000)
	}
	return fmt.Sprintf("✂ ~%dK tokens freed from model context — pruned by the model", PruneTokensRemoved(t)/1000)
}

// FreshMarkerText is the line the transcript shows where the user started
// fresh. Shared by the live marker and the durable entry, like TrimMarkerText.
const FreshMarkerText = "Started fresh — earlier messages are no longer sent to the model"

// TrimMarkerText is the one line the transcript shows where a trim happened.
// Exported so the live event and the durable entry render identically: two
// copies of the wording would drift, and the line a client paints mid-run would
// stop matching the one it gets back after a reload.
func TrimMarkerText(tokensRemoved int) string {
	return fmt.Sprintf("✂ ~%dK tokens freed from model context — compaction avoided", tokensRemoved/1000)
}

// isLLMRole returns true if the role should be included in LLM context.
func isLLMRole(role string) bool {
	switch role {
	case "user", "assistant", "tool_result", "compaction_summary":
		return true
	default:
		return false
	}
}

// collectMessages extracts AgentMessages from message entries on the path.
func collectMessages(path []Entry) []core.AgentMessage {
	var msgs []core.AgentMessage
	for _, e := range path {
		if e.Type == EntryMessage && isLLMRole(e.Message.Role) {
			msgs = append(msgs, e.Message)
		}
	}
	return msgs
}

// validateToolCallBalance reports an error if any assistant tool_call in msgs
// lacks a matching tool_result later in the same slice. msgs is expected to
// be in the shape BuildContext produces (LLM-relevant roles only, in order).
// A dangling tool_call is a history a provider can legitimately reject, so
// this is used to reject branch targets that would produce one.
func validateToolCallBalance(msgs []core.AgentMessage, _ int) error {
	pending := unresolvedToolCalls(msgs, 0)
	if len(pending) == 0 {
		return nil
	}
	return fmt.Errorf("unresolved tool call %s (%s)", pending[0].ToolCallID, pending[0].ToolName)
}

func unresolvedToolCalls(msgs []core.AgentMessage, _ int) []core.Content {
	pending := make(map[string]core.Content)
	for _, m := range msgs {
		switch m.Role {
		case "assistant":
			for _, c := range m.Content {
				if c.Type == "tool_call" && c.ToolCallID != "" {
					pending[c.ToolCallID] = c
				}
			}
		case "tool_result":
			delete(pending, m.ToolCallID)
		}
	}
	ids := make([]string, 0, len(pending))
	for id := range pending {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	result := make([]core.Content, 0, len(ids))
	for _, id := range ids {
		result = append(result, pending[id])
	}
	return result
}

// generateEntryID creates a unique entry ID (16 hex chars from 8 random bytes).
func generateEntryID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
