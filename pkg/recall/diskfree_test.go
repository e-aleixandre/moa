package recall

import (
	"os"
	"strings"
	"testing"
)

// Below minFreeDisk nothing new is indexed and no shard is created; once
// space is back, the next pass indexes what was left out.
func TestDiskAlmostFull_PausesIndexing(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("full")
	s := f.newSession(repo, "s", nil)
	s.say("user", "the godwit total is 8", nil)
	free := 0.03
	f.svc.freeSpace = func(string) (float64, error) { return free, nil }
	f.sync()
	c := peer(s)
	if _, err := os.Stat(f.svc.shardPath(c.CodebaseKey)); !os.IsNotExist(err) {
		t.Fatalf("a shard was written with the disk almost full: %v", err)
	}
	free = 0.2
	f.sync()
	if out := f.search(c, "godwit"); !strings.Contains(out, "godwit total is 8") {
		t.Fatalf("not indexed once space came back:\n%s", out)
	}
	// Already indexed text stays; new text waits.
	free = 0.01
	s.say("user", "the godwit total moved to 9", nil)
	f.sync()
	if out := f.search(c, "godwit"); strings.Contains(out, "moved to 9") || !strings.Contains(out, "total is 8") {
		t.Fatalf("with the disk almost full:\n%s", out)
	}
}

func TestFreeFraction_ReadsTheDisk(t *testing.T) {
	got, err := freeFraction(t.TempDir())
	if err != nil {
		t.Skipf("no free-space probe here: %v", err)
	}
	if got <= 0 || got > 1 {
		t.Fatalf("free fraction %v", got)
	}
}
