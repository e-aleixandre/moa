package attachment

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestIsLowerHex2(t *testing.T) {
	valid := []string{"00", "09", "0a", "af", "ff", "9f"}
	for _, s := range valid {
		if !isLowerHex2(s) {
			t.Errorf("isLowerHex2(%q) = false, want true", s)
		}
	}
	invalid := []string{"", "0", "000", "0A", "FF", "0g", "g0", "a/", ".."}
	for _, s := range invalid {
		if isLowerHex2(s) {
			t.Errorf("isLowerHex2(%q) = true, want false", s)
		}
	}
}

func BenchmarkRemoveOrphanBlobs_ShardWalk(b *testing.B) {
	dir := b.TempDir()
	store, err := New(dir)
	if err != nil {
		b.Fatalf("New: %v", err)
	}
	root := filepath.Join(dir, "blobs", "sha256")
	// 64 first-level x 16 second-level = 1,024 shard dirs (production has ~10k).
	for i := 0; i < 64; i++ {
		d1 := fmt.Sprintf("%02x", i)
		for j := 0; j < 16; j++ {
			d2 := fmt.Sprintf("%02x", j)
			if err := os.MkdirAll(filepath.Join(root, d1, d2), 0o700); err != nil {
				b.Fatalf("MkdirAll: %v", err)
			}
		}
	}
	refs := make(catalog)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := store.removeOrphanBlobs(refs); err != nil {
			b.Fatalf("removeOrphanBlobs: %v", err)
		}
	}
}
