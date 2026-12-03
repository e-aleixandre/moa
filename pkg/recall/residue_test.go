package recall

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// From the adversarial review of #199 (P3-1): once a session's transcript is
// deleted and the index has caught up, its words are gone from the files,
// not only from search results.
func TestDeletedSession_LeavesNoTextInTheShard(t *testing.T) {
	f := newFixture(t)
	r := f.repo("r")
	keep := f.newSession(r, "keep", nil)
	keep.say("user", "unrelated text", nil)
	s := f.newSession(r, "gone", nil)
	s.say("user", "uncaughtsecretvalue zqxjkvbwplm in prose", nil)
	f.sync()
	if err := os.Remove(filepath.Join(s.store.Dir(), s.s.ID+".json")); err != nil {
		t.Fatal(err)
	}
	f.sync()
	path := f.svc.shardPath(caller(keep, false).CodebaseKey)
	f.svc.Close() // the last connection checkpoints the WAL into the file
	for _, file := range shardFiles(path) {
		raw, err := os.ReadFile(file)
		if err == nil && strings.Contains(string(raw), "zqxjkvbwplm") {
			t.Fatalf("%s still holds the deleted session's text", filepath.Base(file))
		}
	}
}
