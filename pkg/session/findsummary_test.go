package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestFindSessionSummaryReadOnly(t *testing.T) {
	baseDir := t.TempDir()
	store, err := NewFileStore(baseDir, "/tmp/proj-alpha")
	if err != nil {
		t.Fatal(err)
	}
	sess := store.Create()
	sess.Title = "Large saved session"
	sess.SetRuntimeMetadata("anthropic/claude-opus-4-6", "/tmp/proj-alpha", "ask", "high")
	sess.Metadata[MetaKind] = KindOwner
	sess.Entries = []Entry{
		{
			ID:        "e1",
			Type:      EntryMessage,
			Timestamp: time.Now().UTC(),
			Message:   core.WrapMessage(core.NewUserMessage(strings.Repeat("x", 256*1024))),
		},
	}
	sess.LeafID = "e1"
	if err := store.Save(sess); err != nil {
		t.Fatal(err)
	}

	sum, gotStore, err := FindSessionSummaryReadOnly(baseDir, sess.ID)
	if err != nil {
		t.Fatalf("FindSessionSummaryReadOnly: %v", err)
	}
	if gotStore.Dir() != store.Dir() {
		t.Fatalf("store dir = %q, want %q", gotStore.Dir(), store.Dir())
	}
	if sum.ID != sess.ID || sum.Title != sess.Title {
		t.Fatalf("summary mismatch: got %+v", sum)
	}
	if got, _ := sum.Metadata[MetaCWD].(string); got != "/tmp/proj-alpha" {
		t.Fatalf("cwd = %q, want /tmp/proj-alpha", got)
	}

	if _, _, err := FindSessionSummaryReadOnly(baseDir, "000000000000000000000000"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing session err = %v, want ErrNotFound", err)
	}

	missingBase := filepath.Join(t.TempDir(), "does-not-exist")
	if _, _, err := FindSessionSummaryReadOnly(missingBase, sess.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing baseDir summary err = %v, want ErrNotFound", err)
	}
	if _, err := FindSessionStoreReadOnly(missingBase, sess.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing baseDir store err = %v, want ErrNotFound", err)
	}

	if os.Geteuid() != 0 {
		if err := os.Chmod(baseDir, 0o300); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(baseDir, 0o700) //nolint:errcheck
		if _, _, err := FindSessionSummaryReadOnly(baseDir, sess.ID); err == nil || errors.Is(err, ErrNotFound) {
			t.Fatalf("unlistable baseDir summary err = %v, want non-ErrNotFound error", err)
		}
		if _, err := FindSessionStoreReadOnly(baseDir, sess.ID); err == nil || errors.Is(err, ErrNotFound) {
			t.Fatalf("unlistable baseDir store err = %v, want non-ErrNotFound error", err)
		}
	}
}

func BenchmarkFindSession_FullVsSummaryHeader(b *testing.B) {
	baseDir := b.TempDir()
	store, err := NewFileStore(baseDir, "/tmp/proj-bench")
	if err != nil {
		b.Fatal(err)
	}
	sess := store.Create()
	sess.Title = "Heavy transcript"
	sess.SetRuntimeMetadata("anthropic/claude-opus-4-6", "/tmp/proj-bench", "ask", "high")
	// ~10 MB transcript
	chunk := strings.Repeat("a", 100*1024)
	sess.Entries = make([]Entry, 100)
	prev := ""
	for i := range sess.Entries {
		id := newID()
		sess.Entries[i] = Entry{
			ID:        id,
			ParentID:  prev,
			Type:      EntryMessage,
			Timestamp: time.Now().UTC(),
			Message:   core.WrapMessage(core.NewUserMessage(chunk)),
		}
		prev = id
	}
	sess.LeafID = prev
	if err := store.Save(sess); err != nil {
		b.Fatal(err)
	}

	b.Run("FindSessionReadOnly", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, _, err := FindSessionReadOnly(baseDir, sess.ID); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("FindSessionSummaryReadOnly", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, _, err := FindSessionSummaryReadOnly(baseDir, sess.ID); err != nil {
				b.Fatal(err)
			}
		}
	})
}
