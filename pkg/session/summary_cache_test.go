package session

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// saveTitled writes a session with the given title into a project store under
// base and returns its file path. The file's mtime is moved into the past so
// it is not "racy" unless a test wants it to be.
func saveTitled(t *testing.T, base, cwd, title string, age time.Duration) (*FileStore, *Session, string) {
	t.Helper()
	store, err := NewFileStore(base, cwd)
	if err != nil {
		t.Fatal(err)
	}
	sess := store.Create()
	sess.Title = title
	if err := store.Save(sess); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.dir, sess.ID+".json")
	old := time.Now().Add(-age)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	return store, sess, path
}

func titles(t *testing.T, c *SummaryCache, base string) map[string]string {
	t.Helper()
	sums, err := c.ListAll(base)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, s := range sums {
		m[s.ID] = s.Title
	}
	return m
}

func TestSummaryCache_ReusesUnchangedFile(t *testing.T) {
	base := t.TempDir()
	_, sess, path := saveTitled(t, base, "/proj/a", "hello", time.Minute)
	var c SummaryCache
	if got := titles(t, &c, base); got[sess.ID] != "hello" {
		t.Fatalf("first sweep = %v", got)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(path, 0600) }) //nolint:errcheck
	if got := titles(t, &c, base); got[sess.ID] != "hello" {
		t.Fatalf("unchanged file was re-read instead of served from cache: %v", got)
	}
}

func TestSummaryCache_RewriteDeleteAndNew(t *testing.T) {
	base := t.TempDir()
	store, sess, _ := saveTitled(t, base, "/proj/a", "old", time.Minute)
	_, gone, gonePath := saveTitled(t, base, "/proj/b", "gone", time.Minute)
	var c SummaryCache
	titles(t, &c, base)

	sess.Title = "a much longer new title"
	if err := store.Save(sess); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gonePath); err != nil {
		t.Fatal(err)
	}
	_, added, _ := saveTitled(t, base, "/proj/c", "added", time.Minute)

	got := titles(t, &c, base)
	if got[sess.ID] != "a much longer new title" {
		t.Errorf("rewritten file not refreshed: %v", got)
	}
	if _, ok := got[gone.ID]; ok {
		t.Errorf("deleted file still listed: %v", got)
	}
	if got[added.ID] != "added" {
		t.Errorf("new file missing: %v", got)
	}
}

func TestSummaryCache_RacyFileIsReread(t *testing.T) {
	base := t.TempDir()
	store, sess, path := saveTitled(t, base, "/proj/a", "aaaa", 0)
	var c SummaryCache
	titles(t, &c, base)

	// Same size, and the same mtime restored: only the racy rule can notice.
	before, _ := os.Stat(path)
	sess.Title = "bbbb"
	if err := store.Save(sess); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(path)
	if after.Size() != before.Size() {
		t.Skipf("size changed (%d vs %d)", before.Size(), after.Size())
	}
	if got := titles(t, &c, base); got[sess.ID] != "bbbb" {
		t.Fatalf("racy file served stale: %v", got)
	}
}

func TestSummaryCache_UnreadableNotCached(t *testing.T) {
	base := t.TempDir()
	_, sess, path := saveTitled(t, base, "/proj/a", "x", time.Minute)
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	var c SummaryCache
	if got := titles(t, &c, base); len(got) != 0 {
		t.Fatalf("unreadable file listed: %v", got)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if got := titles(t, &c, base); got[sess.ID] != "x" {
		t.Fatalf("file not retried after failure: %v", got)
	}
}

func TestSummaryCache_MatchesListAll(t *testing.T) {
	base := t.TempDir()
	saveTitled(t, base, "/proj/a", "one", time.Minute)
	saveTitled(t, base, "/proj/a", "two", 0)
	saveTitled(t, base, "/proj/b", "three", time.Hour)
	dir := filepath.Join(base, "empty")
	os.MkdirAll(filepath.Join(dir, "sub.json"), 0700)                                        //nolint:errcheck
	os.WriteFile(filepath.Join(dir, "bad.json"), []byte("{not json"), 0600)                  //nolint:errcheck
	os.WriteFile(filepath.Join(dir, "note.txt"), []byte("x"), 0600)                          //nolint:errcheck
	os.WriteFile(filepath.Join(base, "stray.json"), []byte(`{"id":"zz","title":"s"}`), 0600) //nolint:errcheck

	want, wantErr := ListAll(base)
	var c SummaryCache
	for i := 0; i < 2; i++ {
		got, err := c.ListAll(base)
		if (err == nil) != (wantErr == nil) || !reflect.DeepEqual(got, want) {
			t.Fatalf("sweep %d differs from ListAll:\n got %v (%v)\nwant %v (%v)", i, got, err, want, wantErr)
		}
	}
	if got, err := c.ListAll(filepath.Join(base, "missing")); got != nil || err != nil {
		t.Fatalf("missing base = %v, %v", got, err)
	}
}
