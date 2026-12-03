package recall

import (
	"context"
	"os"
	"strings"
	"testing"
)

// corruptShard overwrites pages past the header of a closed shard, so the
// meta table still reads but the documents and the FTS index do not.
func corruptShard(t *testing.T, path string) {
	t.Helper()
	db := openRaw(t, path)
	if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	fh, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fh.Close() }()
	info, _ := fh.Stat()
	junk := []byte(strings.Repeat("\xde\xad\xbe\xef", 4096/4))
	for off := int64(8192); off < info.Size()-4096; off += 8 * 4096 {
		if _, err := fh.WriteAt(junk, off); err != nil {
			t.Fatal(err)
		}
	}
}

// From the adversarial review of #199 (P2-3): a corrupt shard is deleted and
// rebuilt from the transcripts by the indexer itself, whether the indexer or
// a query is the first to hit the damage.
func TestCorruptShard_IsRebuiltWithoutHelp(t *testing.T) {
	for _, first := range []string{"indexer", "query"} {
		t.Run(first, func(t *testing.T) {
			f := newFixture(t)
			r := f.repo("r")
			s := f.newSession(r, "s", nil)
			for i := 0; i < 60; i++ {
				s.say("user", strings.Repeat("filler words about the heron migration ", 40), nil)
			}
			s.say("user", "the egret count is 17", nil)
			f.sync()
			c := caller(s, false)
			f.svc.Close()
			corruptShard(t, f.svc.shardPath(c.CodebaseKey))

			f.svc = New(Config{SessionsDir: f.sessionsDir, CodebasesDir: f.codebasesDir})
			t.Cleanup(f.svc.Close)
			ctx := context.Background()
			if first == "query" {
				_, _ = f.call(c, map[string]any{"action": "search", "query": "egret"})
				_, _ = f.call(c, map[string]any{"action": "search", "query": "heron"})
			} else {
				s.say("user", "a new line", nil)
			}
			healed := false
			for pass := 0; pass < 3 && !healed; pass++ {
				_ = f.svc.Sync(ctx)
				out, isErr := f.call(c, map[string]any{"action": "search", "query": "egret count"})
				healed = !isErr && strings.Contains(out, "egret count is 17")
				if !healed {
					t.Logf("pass %d: err=%v %.200s", pass, isErr, out)
				}
			}
			if !healed {
				t.Fatal("the corrupt shard was not rebuilt within three passes")
			}
		})
	}
}
