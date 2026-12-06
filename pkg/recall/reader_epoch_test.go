package recall

import (
	"testing"
)

func TestReader_SkipsCorruptAndBumpsEpochOnWriterAndRebuild(t *testing.T) {
	dir := t.TempDir()
	s := New(Config{CodebasesDir: dir, SessionsDir: dir})
	defer s.Close()

	const key = "proj-epoch"
	// Create a valid shard via writer().
	w, err := s.writer(key)
	if err != nil {
		t.Fatalf("writer: %v", err)
	}
	if w == nil {
		t.Fatal("expected non-nil writer")
	}
	s.mu.Lock()
	ep1 := s.readerEpoch[key]
	s.mu.Unlock()
	if ep1 == 0 {
		t.Fatal("expected writer() to increment readerEpoch")
	}

	// Open a reader and verify it is cached.
	r1, err := s.reader(key)
	if err != nil || r1 == nil {
		t.Fatalf("reader: db=%v err=%v", r1, err)
	}

	// Flagging corrupt must prevent reader() from returning/caching a handle.
	s.markCorrupt(key)
	rCorrupt, err := s.reader(key)
	if err != nil || rCorrupt != nil {
		t.Fatalf("expected nil reader while corrupt is flagged, got db=%v err=%v", rCorrupt, err)
	}

	// rebuildCorrupt removes the shard, clears corrupt, and bumps readerEpoch.
	s.syncMu.Lock()
	s.rebuildCorrupt()
	s.syncMu.Unlock()

	s.mu.Lock()
	ep2 := s.readerEpoch[key]
	stillCorrupt := s.corrupt[key]
	cached := s.readers[key]
	s.mu.Unlock()
	if ep2 <= ep1 {
		t.Fatalf("expected rebuildCorrupt to increment readerEpoch (%d -> %d)", ep1, ep2)
	}
	if stillCorrupt {
		t.Fatal("expected rebuildCorrupt to clear corrupt flag")
	}
	if cached != nil {
		t.Fatal("expected rebuildCorrupt to evict cached reader")
	}
}
