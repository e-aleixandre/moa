//go:build linux

package serve

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/session"
)

// sendTurns runs n priced turns and waits for their saves.
func sendTurns(t *testing.T, mgr *Manager, sess *ManagedSession, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, _, _, err := mgr.Send(sess.ID, "turn", nil, "", ""); err != nil {
			t.Fatal(err)
		}
		settleSaves(t, sess)
	}
}

func savedMessageCount(t *testing.T, dir, id string) (entries int, title string) {
	t.Helper()
	saved := loadSaved(t, dir, id)
	return len(saved.Entries), saved.Title
}

// The persister keeps only the saved header: the entries are the live tree's,
// and keeping its own deep copy of them doubled a large session's memory
// (144 MB of a 519 MB heap for the Winerim owner).
func TestPersisterKeepsNoCopyOfTheEntries(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr := newTestManager(t, ctx, newMockProvider(pricedResponse("an answer")))
	sess, err := mgr.CreateSession(CreateOpts{Title: "copy", Model: "haiku"})
	if err != nil {
		t.Fatal(err)
	}
	sendTurns(t, mgr, sess, 2)
	sess.persister.mu.Lock()
	kept := len(sess.persister.persisted.Entries) + len(sess.persister.persisted.Messages)
	sess.persister.mu.Unlock()
	if kept != 0 {
		t.Errorf("persister retains %d saved entries after a save, want 0 (the tree holds them)", kept)
	}
}

// A save that changes only the header (a rename, an automation key, a
// detach) rewrites the file with every entry it already held.
func TestHeaderOnlySavesKeepEveryEntry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr := newTestManager(t, ctx, newMockProvider(pricedResponse("an answer")))
	sess, err := mgr.CreateSession(CreateOpts{Title: "keep", Model: "haiku"})
	if err != nil {
		t.Fatal(err)
	}
	id := sess.ID
	dir := sess.persister.store.Dir()
	sendTurns(t, mgr, sess, 3)
	want, _ := savedMessageCount(t, dir, id)
	if want < 6 {
		t.Fatalf("saved %d entries after three turns", want)
	}

	if _, err := mgr.SetTitle(id, "renamed"); err != nil {
		t.Fatal(err)
	}
	if got, title := savedMessageCount(t, dir, id); got != want || title != "renamed" {
		t.Errorf("after a rename: %d entries titled %q, want %d titled renamed", got, title, want)
	}
	if err := sess.persister.recordIdempotencyKey("key-1"); err != nil {
		t.Fatal(err)
	}
	saved := loadSaved(t, dir, id)
	if len(saved.Entries) != want || saved.Metadata[session.MetaIdempotencyKey] != "key-1" {
		t.Errorf("after recording a key: %d entries, key %v", len(saved.Entries), saved.Metadata[session.MetaIdempotencyKey])
	}
	if err := sess.persister.recordOwnerDetached(true); err != nil {
		t.Fatal(err)
	}
	saved = loadSaved(t, dir, id)
	if len(saved.Entries) != want || !saved.OwnerDetached() || saved.Title != "renamed" {
		t.Errorf("after detaching: %d entries, detached %v, title %q", len(saved.Entries), saved.OwnerDetached(), saved.Title)
	}
	// The live session still saves its next turn whole.
	sendTurns(t, mgr, sess, 1)
	if got, _ := savedMessageCount(t, dir, id); got != want+2 {
		t.Errorf("after one more turn: %d entries, want %d", got, want+2)
	}
}

// A header-only save that cannot read back the entries it must keep writes
// nothing (never a header without its conversation), and the next save
// writes the change.
func TestHeaderOnlySaveThatCannotReadTheFileWritesNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr := newTestManager(t, ctx, newMockProvider(pricedResponse("an answer")))
	sess, err := mgr.CreateSession(CreateOpts{Title: "unreadable", Model: "haiku"})
	if err != nil {
		t.Fatal(err)
	}
	id := sess.ID
	dir := sess.persister.store.Dir()
	sendTurns(t, mgr, sess, 2)
	want, _ := savedMessageCount(t, dir, id)
	path := filepath.Join(dir, id+".json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(path); err == nil {
		_ = f.Close()
		_ = os.Chmod(path, 0o600)
		t.Skip("running as a user that can read a mode-000 file")
	}
	if _, err := mgr.SetTitle(id, "renamed"); err != nil {
		_ = os.Chmod(path, 0o600)
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("a rename that could not read the file replaced it (%d → %d bytes)", len(before), len(after))
	}
	if err := mgr.CloseSession(id); err != nil {
		t.Fatal(err)
	}
	if got, title := savedMessageCount(t, dir, id); got != want || title != "renamed" {
		t.Errorf("after close: %d entries titled %q, want %d titled renamed", got, title, want)
	}
}

// A file this persister did not write (replaced behind its back) is not
// used as the entries of a header-only save.
func TestHeaderOnlySaveRefusesAFileItDidNotWrite(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr := newTestManager(t, ctx, newMockProvider(pricedResponse("an answer")))
	sess, err := mgr.CreateSession(CreateOpts{Title: "foreign", Model: "haiku"})
	if err != nil {
		t.Fatal(err)
	}
	id := sess.ID
	dir := sess.persister.store.Dir()
	sendTurns(t, mgr, sess, 2)
	want, _ := savedMessageCount(t, dir, id)
	foreign := loadSaved(t, dir, id)
	foreign.Entries = foreign.Entries[:2]
	foreign.LeafID = foreign.Entries[1].ID
	store, err := session.NewFileStore(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(foreign); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.SetTitle(id, "renamed"); err != nil {
		t.Fatal(err)
	}
	if got, title := savedMessageCount(t, dir, id); got != 2 || strings.Contains(title, "renamed") {
		t.Errorf("the rename wrote over a file it did not save: %d entries titled %q", got, title)
	}
	if err := mgr.CloseSession(id); err != nil {
		t.Fatal(err)
	}
	if got, title := savedMessageCount(t, dir, id); got != want || title != "renamed" {
		t.Errorf("after close: %d entries titled %q, want the live %d titled renamed", got, title, want)
	}
}
