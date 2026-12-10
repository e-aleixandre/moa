package recall

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

func (f *fixture) messages(q MessageQuery) MessageResult {
	f.t.Helper()
	res, err := f.svc.SearchMessages(context.Background(), q)
	if err != nil {
		f.t.Fatalf("SearchMessages(%q): %v", q.Text, err)
	}
	return res
}

func hitIDs(res MessageResult) string {
	var ids []string
	for _, h := range res.Hits {
		ids = append(ids, h.MessageID)
	}
	return strings.Join(ids, ",")
}

func TestSearchMessages_MergesSessionsAndProjectsNewestFirst(t *testing.T) {
	f := newFixture(t)
	a := f.newSession(f.repo("alpha"), "Alpha work", nil)
	b := f.newSession(f.repo("beta"), "Beta work", nil)
	a1 := a.say("user", "the heron migration plan", nil)
	b1 := b.say("assistant", "heron notes for beta", nil)
	a2 := a.say("assistant", "heron step two", nil)
	f.sync()

	res := f.messages(MessageQuery{Text: "heron"})
	if got, want := hitIDs(res), strings.Join([]string{a2, b1, a1}, ","); got != want {
		t.Fatalf("hits = %s, want %s (newest first across projects)", got, want)
	}
	if res.HasMore {
		t.Fatal("HasMore with everything returned")
	}
	if h := res.Hits[1]; h.SessionID != b.s.ID || h.SessionTitle != "Beta work" || h.Role != "assistant" || h.Timestamp == 0 || !strings.Contains(h.Snippet, "heron") {
		t.Fatalf("unexpected hit: %+v", h)
	}

	_, cwd, _, _ := b.s.RuntimeMeta()
	only := f.messages(MessageQuery{Text: "heron", Keys: []string{core.CodebaseKey(cwd)}})
	if got := hitIDs(only); got != b1 {
		t.Fatalf("project filter: %s, want %s", got, b1)
	}
}

func TestSearchMessages_OwnerConversationIsVisibleAndCarriesItsKind(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("gamma")
	own := f.newSession(repo, "Owner chat", map[string]any{session.MetaKind: session.KindOwner})
	det := f.newSession(repo, "Detached", map[string]any{session.MetaOwnerDetached: true})
	own.say("user", "the ibis directive", nil)
	det.say("user", "the ibis detached note", nil)
	f.sync()
	res := f.messages(MessageQuery{Text: "ibis"})
	if len(res.Hits) != 2 {
		t.Fatalf("hits = %d, want 2 (the user sees every session)", len(res.Hits))
	}
	kinds := map[string]string{}
	for _, h := range res.Hits {
		kinds[h.SessionID] = h.Kind
	}
	if kinds[own.s.ID] != session.KindOwner || kinds[det.s.ID] == session.KindOwner {
		t.Fatalf("kinds = %v", kinds)
	}
}

func TestSearchMessages_OnlyConversationMessages(t *testing.T) {
	f := newFixture(t)
	s := f.newSession(f.repo("delta"), "Delta", nil)
	user := s.say("user", "kestrel question", nil)
	s.compact("kestrel summary of the work")
	s.subagent("job1", "Scout", "find the kestrel", "kestrel found")
	f.sync()
	res := f.messages(MessageQuery{Text: "kestrel"})
	if got := hitIDs(res); got != user {
		t.Fatalf("hits = %s, want only the user message %s", got, user)
	}
	// The tool still finds the compaction summary and the subagent.
	out := f.search(peer(s), "kestrel")
	if !strings.Contains(out, "compaction") || !strings.Contains(out, "subagent") {
		t.Fatalf("fixture is not exercising the excluded docs:\n%s", out)
	}
}

func TestSearchMessages_DeletedSessionIsDroppedBeforeReindex(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("epsilon")
	keep := f.newSession(repo, "Keep", nil)
	gone := f.newSession(repo, "Gone", nil)
	k := keep.say("user", "osprey stays", nil)
	gone.say("user", "osprey leaves", nil)
	f.sync()
	if err := os.Remove(filepath.Join(gone.store.Dir(), gone.s.ID+".json")); err != nil {
		t.Fatal(err)
	}
	if got := hitIDs(f.messages(MessageQuery{Text: "osprey"})); got != k {
		t.Fatalf("hits = %s, want %s", got, k)
	}
}

func TestSearchMessages_LimitHasMoreAndQueryRules(t *testing.T) {
	f := newFixture(t)
	s := f.newSession(f.repo("zeta2"), "Zeta", nil)
	s.batch = true
	var ids []string
	for i := range 5 {
		ids = append(ids, s.say("user", fmt.Sprintf("tern entry %d", i), nil))
	}
	s.save()
	f.sync()
	res := f.messages(MessageQuery{Text: "tern", Limit: 3})
	if got, want := hitIDs(res), strings.Join([]string{ids[4], ids[3], ids[2]}, ","); got != want || !res.HasMore {
		t.Fatalf("hits = %s more=%v, want %s more=true", got, res.HasMore, want)
	}
	if res = f.messages(MessageQuery{Text: "tern", Limit: 5}); len(res.Hits) != 5 || res.HasMore {
		t.Fatalf("exact fit: %d hits, more=%v", len(res.Hits), res.HasMore)
	}
	if _, err := f.svc.SearchMessages(context.Background(), MessageQuery{Text: "  "}); err == nil {
		t.Fatal("empty query accepted")
	}
	if _, err := f.svc.SearchMessages(context.Background(), MessageQuery{Text: "-"}); err == nil {
		t.Fatal("query without words accepted")
	}
	if _, err := f.svc.SearchMessages(context.Background(), MessageQuery{Text: strings.Repeat("a", maxQueryBytes+1)}); err == nil {
		t.Fatal("overlong query accepted")
	}
}

func TestSearchMessages_BrokenShardIsSkipped(t *testing.T) {
	f := newFixture(t)
	good := f.newSession(f.repo("eta2"), "Good", nil)
	bad := f.newSession(f.repo("theta"), "Bad", nil)
	g := good.say("user", "plover here", nil)
	bad.batch = true
	for range 60 {
		bad.say("user", strings.Repeat("plover filler words ", 40), nil)
	}
	bad.save()
	f.sync()
	_, cwd, _, _ := bad.s.RuntimeMeta()
	f.svc.Close()
	corruptShard(t, f.svc.shardPath(core.CodebaseKey(cwd)))
	f.svc = New(Config{SessionsDir: f.sessionsDir, CodebasesDir: f.codebasesDir})
	t.Cleanup(f.svc.Close)
	if got := hitIDs(f.messages(MessageQuery{Text: "plover"})); got != g {
		t.Fatalf("hits = %s, want %s", got, g)
	}
}

// A word in thousands of messages takes the time-index plan; it must answer
// the same as the plan for rare words.
func TestSearchMessages_CommonWordTakesTheSameAnswer(t *testing.T) {
	f := newFixture(t)
	s := f.newSession(f.repo("iota"), "Iota", nil)
	s.batch = true
	var ids []string
	for i := range commonMatches + 100 {
		ids = append(ids, s.say("user", fmt.Sprintf("wren number %d", i), nil))
	}
	s.compact("wren summary")
	s.save()
	f.sync()
	n := len(ids)
	res := f.messages(MessageQuery{Text: "wren", Limit: 3})
	if got, want := hitIDs(res), strings.Join([]string{ids[n-1], ids[n-2], ids[n-3]}, ","); got != want || !res.HasMore {
		t.Fatalf("hits = %s more=%v, want %s more=true", got, res.HasMore, want)
	}
}
