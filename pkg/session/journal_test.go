package session

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// journalFixture is a saved session with two messages and the tree it was
// saved from.
func journalFixture(t *testing.T) (*FileStore, *Session, *Tree) {
	t.Helper()
	store, err := NewFileStore(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	tree := NewTree()
	tree.Append(Entry{Type: EntryMessage, Message: core.WrapMessage(core.NewUserMessage("first"))})
	tree.Append(Entry{Type: EntryMessage, Message: core.WrapMessage(core.Message{Role: "assistant", Content: []core.Content{core.TextContent("reply")}})})
	sess := store.Create()
	sess.Entries, sess.LeafID = tree.Snapshot()
	if err := store.Save(sess); err != nil {
		t.Fatal(err)
	}
	return store, sess, tree
}

func appendMsg(tree *Tree, role, text string) {
	tree.Append(Entry{Type: EntryMessage, Message: core.WrapMessage(core.Message{Role: role, Content: []core.Content{core.TextContent(text)}})})
}

func texts(s *Session) string {
	var out []string
	for _, e := range s.Entries {
		for _, c := range e.Message.Content {
			out = append(out, c.Text)
		}
	}
	return strings.Join(out, "|")
}

// journalTail appends the tree's entries from base on to the journal.
func journalTail(t *testing.T, store *FileStore, id string, tree *Tree, baseCount int, baseLeaf string) {
	t.Helper()
	entries, leaf := tree.Snapshot()
	if err := store.AppendJournal(id, baseCount, baseLeaf, entries[baseCount:], leaf); err != nil {
		t.Fatal(err)
	}
}

func TestJournalMergedByBothLoaders(t *testing.T) {
	store, sess, tree := journalFixture(t)
	appendMsg(tree, "user", "second")
	journalTail(t, store, sess.ID, tree, 2, sess.LeafID)
	appendMsg(tree, "user", "third")
	_, leaf2 := tree.Snapshot()
	_ = leaf2
	journalTail(t, store, sess.ID, tree, 3, tree.Entries()[2].ID)

	path := filepath.Join(store.Dir(), sess.ID+".json")
	before, _ := os.ReadFile(path)
	beforeInfo, _ := os.Stat(path)
	for name, load := range map[string]func(string) (*Session, error){"Load": store.Load, "LoadReadOnly": store.LoadReadOnly} {
		got, err := load(sess.ID)
		if err != nil {
			t.Fatal(err)
		}
		if texts(got) != "first|reply|second|third" || got.LeafID != tree.LeafID() {
			t.Errorf("%s = %q leaf %s, want the file and both records", name, texts(got), got.LeafID)
		}
	}
	after, _ := os.ReadFile(path)
	afterInfo, _ := os.Stat(path)
	if !bytes.Equal(before, after) || !afterInfo.ModTime().Equal(beforeInfo.ModTime()) {
		t.Error("loading wrote the session file")
	}
}

func TestJournalTornTailIsIgnoredAndTrimmedOnAppend(t *testing.T) {
	store, sess, tree := journalFixture(t)
	appendMsg(tree, "user", "second")
	journalTail(t, store, sess.ID, tree, 2, sess.LeafID)
	wal := filepath.Join(store.Dir(), sess.ID+".wal.jsonl")
	f, err := os.OpenFile(wal, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"v":1,"file_size":12,"entries":[{"id":"` + strings.Repeat("x", 4096)); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	got, err := store.Load(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if texts(got) != "first|reply|second" {
		t.Fatalf("load with a torn tail = %q", texts(got))
	}
	appendMsg(tree, "user", "third")
	journalTail(t, store, sess.ID, tree, 3, tree.Entries()[2].ID)
	got, err = store.Load(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if texts(got) != "first|reply|second|third" {
		t.Fatalf("append after a torn tail = %q", texts(got))
	}
	if data, _ := os.ReadFile(wal); len(data) == 0 || data[len(data)-1] != '\n' {
		t.Fatal("the torn write is still in the journal after the next append")
	}
}

func TestJournalAppendRefusesAnotherBase(t *testing.T) {
	store, sess, tree := journalFixture(t)
	appendMsg(tree, "user", "second")
	journalTail(t, store, sess.ID, tree, 2, sess.LeafID)
	wal := filepath.Join(store.Dir(), sess.ID+".wal.jsonl")
	before, _ := os.ReadFile(wal)
	appendMsg(tree, "user", "third")
	entries, leaf := tree.Snapshot()
	err := store.AppendJournal(sess.ID, 2, sess.LeafID, entries[2:], leaf)
	if !errors.Is(err, ErrJournalBase) {
		t.Fatalf("append over a base the journal passed: %v, want ErrJournalBase", err)
	}
	if after, _ := os.ReadFile(wal); !bytes.Equal(before, after) {
		t.Fatal("a refused append changed the journal")
	}
}

// A full save retires the journal. A crash between publishing the file and
// removing the journal leaves one that names the previous file: it is never
// applied again, even where its base would fit (a conversation cleared to
// nothing and saved).
func TestJournalRetiredByPublishAndStaleOneIgnored(t *testing.T) {
	store, sess, tree := journalFixture(t)
	appendMsg(tree, "user", "second")
	journalTail(t, store, sess.ID, tree, 2, sess.LeafID)
	wal := filepath.Join(store.Dir(), sess.ID+".wal.jsonl")
	kept, _ := os.ReadFile(wal)

	full, err := store.Load(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if err := store.Save(full); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wal); !os.IsNotExist(err) {
		t.Fatalf("the journal outlived the full save: %v", err)
	}
	if err := os.WriteFile(wal, kept, 0o600); err != nil { // the crash
		t.Fatal(err)
	}
	got, err := store.Load(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if texts(got) != "first|reply|second" {
		t.Fatalf("stale journal applied again: %q", texts(got))
	}

	// Cleared to nothing: a record whose base is the empty conversation.
	empty := store.Create()
	if err := store.Save(empty); err != nil {
		t.Fatal(err)
	}
	fresh := NewTree()
	appendMsg(fresh, "user", "before clear")
	entries, leaf := fresh.Snapshot()
	if err := store.AppendJournal(empty.ID, 0, "", entries, leaf); err != nil {
		t.Fatal(err)
	}
	ewal := filepath.Join(store.Dir(), empty.ID+".wal.jsonl")
	stale, _ := os.ReadFile(ewal)
	time.Sleep(2 * time.Millisecond)
	empty.Title = "cleared"
	if err := store.Save(empty); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ewal, stale, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = store.Load(empty.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Entries) != 0 {
		t.Fatalf("a stale record was applied to a cleared session: %q", texts(got))
	}
}

// A journal holding entries the published file does not (the conversation
// was cleared while it was open) is kept aside, never discarded.
func TestPublishKeepsAnUnappliedJournalAside(t *testing.T) {
	store, sess, tree := journalFixture(t)
	appendMsg(tree, "user", "second")
	journalTail(t, store, sess.ID, tree, 2, sess.LeafID)
	sess.Entries, sess.LeafID = nil, ""
	if err := store.Save(sess); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(store.Dir(), sess.ID+".wal.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("journal still in place: %v", err)
	}
	aside, _ := filepath.Glob(filepath.Join(store.Dir(), sess.ID+".wal.jsonl.unapplied-*"))
	if len(aside) != 1 {
		t.Fatalf("journal set aside %d times, want 1", len(aside))
	}
	if data, _ := os.ReadFile(aside[0]); !strings.Contains(string(data), "second") {
		t.Fatal("the set-aside journal lost its entries")
	}
	if err := store.Delete(sess.ID); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(store.Dir(), sess.ID+".wal.jsonl*")); len(left) != 0 {
		t.Fatalf("delete left %v", left)
	}
}

func TestJournalDamagedRecordStopsReplayAndIsKept(t *testing.T) {
	store, sess, tree := journalFixture(t)
	appendMsg(tree, "user", "second")
	journalTail(t, store, sess.ID, tree, 2, sess.LeafID)
	appendMsg(tree, "user", "third")
	journalTail(t, store, sess.ID, tree, 3, tree.Entries()[2].ID)
	wal := filepath.Join(store.Dir(), sess.ID+".wal.jsonl")
	data, _ := os.ReadFile(wal)
	lines := strings.SplitAfter(string(data), "\n")
	damaged := lines[0] + "{not json}\n" + lines[1]
	if err := os.WriteFile(wal, []byte(damaged), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if texts(got) != "first|reply|second" {
		t.Fatalf("replay past a damaged record: %q", texts(got))
	}
	if err := store.Save(got); err != nil {
		t.Fatal(err)
	}
	if aside, _ := filepath.Glob(filepath.Join(store.Dir(), sess.ID+".wal.jsonl.unapplied-*")); len(aside) != 1 {
		t.Fatalf("a journal with a damaged record was not kept aside: %v", aside)
	}
}

func TestJournalThatDoesNotValidateLoadsTheFileAlone(t *testing.T) {
	store, sess, tree := journalFixture(t)
	appendMsg(tree, "user", "second")
	entries, _ := tree.Snapshot()
	if err := store.AppendJournal(sess.ID, 2, sess.LeafID, entries[2:], "no-such-entry"); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if texts(got) != "first|reply" || got.LeafID != sess.LeafID {
		t.Fatalf("an invalid merge was loaded: %q leaf %s", texts(got), got.LeafID)
	}
}

func TestTreeTailSince(t *testing.T) {
	tree := NewTree()
	appendMsg(tree, "user", "a")
	rev := tree.Rev()
	appendMsg(tree, "assistant", "b")
	tail, leaf, _, ok := tree.TailSince(1, rev)
	if !ok || len(tail) != 1 || leaf != tree.LeafID() {
		t.Fatalf("tail after an append: %v %d", ok, len(tail))
	}
	if err := tree.Branch(tree.Entries()[0].ID); err != nil {
		t.Fatal(err)
	}
	if tail, leaf, _, ok := tree.TailSince(2, rev); !ok || len(tail) != 0 || leaf != tree.Entries()[0].ID {
		t.Fatalf("a leaf move is a tail: %v %d %s", ok, len(tail), leaf)
	}
	tree.Clear()
	if _, _, _, ok := tree.TailSince(0, rev); ok {
		t.Fatal("a cleared tree is not a tail of its earlier revision")
	}
}

// A record that does not continue the state reached so far is not applied,
// nor is anything after it.
func TestJournalRecordOffTheChainIsIgnored(t *testing.T) {
	store, sess, tree := journalFixture(t)
	appendMsg(tree, "user", "second")
	journalTail(t, store, sess.ID, tree, 2, sess.LeafID)
	wal := filepath.Join(store.Dir(), sess.ID+".wal.jsonl")
	data, _ := os.ReadFile(wal)
	// The same record again: its base (2 entries) is no longer where the
	// conversation ends.
	if err := os.WriteFile(wal, append(data, data...), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if texts(got) != "first|reply|second" {
		t.Fatalf("a record off the chain was applied: %q", texts(got))
	}
}

// Folding writes a journal into its session file and retires it, keeping the
// session's updated time. A crash between the publish and the retirement
// leaves a journal naming the previous file: folding again applies nothing
// twice and retires it.
func TestFoldJournals(t *testing.T) {
	store, sess, tree := journalFixture(t)
	appendMsg(tree, "user", "second")
	journalTail(t, store, sess.ID, tree, 2, sess.LeafID)
	wal := filepath.Join(store.Dir(), sess.ID+".wal.jsonl")
	kept, _ := os.ReadFile(wal)
	base := filepath.Dir(store.Dir())
	before, _ := store.LoadReadOnly(sess.ID)

	if n, err := FoldJournals(base); err != nil || n != 1 {
		t.Fatalf("fold = %d, %v; want 1 session", n, err)
	}
	if _, err := os.Stat(wal); !os.IsNotExist(err) {
		t.Fatalf("the journal outlived the fold: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(store.Dir(), sess.ID+".json"))
	if !strings.Contains(string(data), "second") {
		t.Fatal("the session file lacks the folded entry")
	}
	got, _ := store.LoadReadOnly(sess.ID)
	if !got.Updated.Equal(before.Updated) {
		t.Fatalf("folding moved updated from %v to %v", before.Updated, got.Updated)
	}

	if err := os.WriteFile(wal, kept, 0o600); err != nil { // the crash before retiring
		t.Fatal(err)
	}
	if n, err := FoldJournals(base); err != nil || n != 1 {
		t.Fatalf("second fold = %d, %v", n, err)
	}
	got, _ = store.LoadReadOnly(sess.ID)
	if texts(got) != "first|reply|second" {
		t.Fatalf("after folding twice: %q", texts(got))
	}
	if left, _ := filepath.Glob(filepath.Join(store.Dir(), sess.ID+".wal.jsonl*")); len(left) != 0 {
		t.Fatalf("left after folding twice: %v", left)
	}
	if n, err := FoldJournals(base); err != nil || n != 0 {
		t.Fatalf("a fold with nothing to do = %d, %v", n, err)
	}
}

// A journal without its session file is left in place and reported.
func TestFoldJournalsLeavesAnOrphan(t *testing.T) {
	store, sess, tree := journalFixture(t)
	appendMsg(tree, "user", "second")
	journalTail(t, store, sess.ID, tree, 2, sess.LeafID)
	if err := os.Remove(filepath.Join(store.Dir(), sess.ID+".json")); err != nil {
		t.Fatal(err)
	}
	if _, err := FoldJournals(filepath.Dir(store.Dir())); err == nil {
		t.Fatal("an orphan journal was not reported")
	}
	if _, err := os.Stat(filepath.Join(store.Dir(), sess.ID+".wal.jsonl")); err != nil {
		t.Fatalf("the orphan journal was removed: %v", err)
	}
}

// A stale journal met by an append is kept aside, not overwritten unread.
func TestAppendKeepsAStaleJournalAside(t *testing.T) {
	store, sess, tree := journalFixture(t)
	appendMsg(tree, "user", "second")
	journalTail(t, store, sess.ID, tree, 2, sess.LeafID)
	wal := filepath.Join(store.Dir(), sess.ID+".wal.jsonl")
	stale, _ := os.ReadFile(wal)
	time.Sleep(2 * time.Millisecond)
	if err := store.Save(sess); err != nil { // a file without "second": the journal is set aside
		t.Fatal(err)
	}
	for _, a := range globAside(t, store, sess.ID) {
		_ = os.Remove(a)
	}
	if err := os.WriteFile(wal, stale, 0o600); err != nil { // its retirement failed
		t.Fatal(err)
	}
	fresh := NewTree()
	appendMsg(fresh, "user", "other")
	entries, leaf := fresh.Snapshot()
	if err := store.AppendJournal(sess.ID, 2, sess.LeafID, entries, leaf); err != nil {
		t.Fatal(err)
	}
	aside := globAside(t, store, sess.ID)
	if len(aside) != 1 {
		t.Fatalf("the stale journal was not kept aside: %v", aside)
	}
	if data, _ := os.ReadFile(aside[0]); !strings.Contains(string(data), "second") {
		t.Fatal("the kept journal lost its entries")
	}
}

func globAside(t *testing.T, store *FileStore, id string) []string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(store.Dir(), id+".wal.jsonl.unapplied-*"))
	return m
}
