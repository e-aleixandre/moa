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
	assignment := s.say("user", "review the wren rollout", map[string]any{
		"source": "event", "source_name": "tasks", "kind": "assigned",
	})
	call := s.toolTurn("", "grep wren")
	notice := s.say("user", "wren job finished", map[string]any{"source": "bash_job"})
	s.compact("wren summary")
	s.save()
	f.sync()
	res := f.messages(MessageQuery{Text: "wren", Limit: 3})
	if got, want := hitIDs(res), strings.Join([]string{notice, call, assignment}, ","); got != want || !res.HasMore {
		t.Fatalf("hits = %s more=%v, want %s more=true", got, res.HasMore, want)
	}
	n := len(ids)
	res = f.messages(MessageQuery{Text: "wren", Limit: 3, Readable: true})
	if got, want := hitIDs(res), strings.Join([]string{assignment, ids[n-1], ids[n-2]}, ","); got != want || !res.HasMore {
		t.Fatalf("readable: hits = %s more=%v, want %s more=true", got, res.HasMore, want)
	}
}

// toolTurn appends an assistant message running command, after prose if any.
func (s *fsess) toolTurn(prose, command string) string {
	var content []core.Content
	if prose != "" {
		content = append(content, core.TextContent(prose))
	}
	content = append(content, core.ToolCallContent(fmt.Sprintf("tc%03d", s.n+1), "bash", map[string]any{"command": command}))
	return s.msg(core.AgentMessage{Message: core.Message{Role: "assistant", Content: content}})
}

func TestSearchMessages_ReadableOwnerMessages(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("marsh")
	work := f.newSession(repo, "Migration", nil)
	owner := f.newSession(repo, "Owner chat", map[string]any{session.MetaKind: session.KindOwner})
	prompt := work.say("user", "check the bittern migration", map[string]any{"source": "owner", "owner_name": "Marsh"})
	direct := owner.say("user", "bittern migration is ready", map[string]any{
		"source": "event", "source_name": "tasks", "kind": "owner_message", "owner_name": "Infra",
	})
	work.say("user", "bittern migration is ready", map[string]any{"source": "subagent"})
	f.sync()

	res := f.messages(MessageQuery{Text: "bittern", Readable: true})
	got := map[string]string{}
	for _, h := range res.Hits {
		got[h.SessionID] = h.MessageID
	}
	if len(res.Hits) != 2 || res.HasMore || got[work.s.ID] != prompt || got[owner.s.ID] != direct {
		t.Fatalf("bittern: %d hits (%v), want only the owner prompt and direct message", len(res.Hits), got)
	}
}

func TestSearchMessages_ReadableAnswers(t *testing.T) {
	f := newFixture(t)
	s := f.newSession(f.repo("estuary"), "Launch", nil)
	// Blocking answers are tool results; asynchronous answers arrive as prompts.
	answer := s.msg(core.AgentMessage{
		Message: core.NewToolResultMessage("q1", "ask_user", []core.Content{core.TextContent("approve lapwing")}, false),
		Custom:  map[string]any{"ask_responder": map[string]any{"kind": "automation"}},
	})
	late := s.say("user", "schedule lapwing", map[string]any{
		"source": "question_answer", "ask_responder": map[string]any{"kind": "automation"},
	})
	owner := s.say("user", "postpone lapwing", map[string]any{
		"source": "question_answer", "ask_responder": map[string]any{"kind": "owner", "name": "Infra"},
	})
	s.msg(core.AgentMessage{Message: core.NewToolResultMessage("t1", "bash", []core.Content{core.TextContent("lapwing output")}, false)})
	f.sync()

	res := f.messages(MessageQuery{Text: "lapwing", Readable: true})
	if got, want := hitIDs(res), strings.Join([]string{owner, late, answer}, ","); got != want || res.HasMore {
		t.Fatalf("answers = %s, want %s", got, want)
	}
	for _, h := range res.Hits {
		if h.Role != "ask_user" {
			t.Errorf("answer returned as %q", h.Role)
		}
	}
}

func TestSearchMessages_ReadableNewestAcrossProjects(t *testing.T) {
	f := newFixture(t)
	old := f.newSession(f.repo("archive"), "Archive", nil)
	recent := f.newSession(f.repo("current"), "Current", nil)
	old.batch, recent.batch = true, true
	// A rare word in one project can be ubiquitous in another. Shard-local
	// scores would let the ten old matches crowd out every recent one.
	for range 50 {
		old.say("user", "unrelated work", nil)
	}
	for range 10 {
		old.say("user", "reservas", nil)
	}
	old.save()
	var ids []string
	for i := range 20 {
		ids = append(ids, recent.say("assistant", "reservas "+strings.Repeat("details ", i+1), nil))
	}
	recent.save()
	f.sync()

	res := f.messages(MessageQuery{Text: "reservas", Limit: 10, Readable: true})
	if len(res.Hits) != 10 || !res.HasMore {
		t.Fatalf("got %d hits, more=%v, want 10 and more", len(res.Hits), res.HasMore)
	}
	for i, h := range res.Hits {
		if h.SessionID != recent.s.ID || h.MessageID != ids[len(ids)-1-i] {
			t.Fatalf("hits = %s, want the ten newest messages from Current in reverse chronological order", hitIDs(res))
		}
	}
}

func TestSearchMessages_ReadableExcludesToolCalls(t *testing.T) {
	f := newFixture(t)
	s := f.newSession(f.repo("kappa"), "Kappa", nil)
	only := s.toolTurn("", "grep puffin notes.txt")
	mixed := s.toolTurn("the curlew report is ready", "grep puffin curlew.txt")
	f.sync()

	if res := f.messages(MessageQuery{Text: "puffin", Readable: true}); len(res.Hits) != 0 || res.HasMore {
		t.Fatalf("tool calls matched: %s more=%v", hitIDs(res), res.HasMore)
	}
	// Words split between prose and a call are not a readable match either.
	if res := f.messages(MessageQuery{Text: "report puffin", Readable: true}); len(res.Hits) != 0 {
		t.Fatalf("match completed by a tool call: %s", hitIDs(res))
	}
	res := f.messages(MessageQuery{Text: "curlew", Readable: true})
	if got := hitIDs(res); got != mixed {
		t.Fatalf("hits = %s, want %s", got, mixed)
	}
	if snippet := res.Hits[0].Snippet; !strings.Contains(snippet, "curlew report") || strings.Contains(snippet, "puffin") {
		t.Fatalf("snippet is not the prose alone: %q", snippet)
	}

	for query, want := range map[string]string{"puffin": mixed + "," + only, "report puffin": mixed} {
		if got := hitIDs(f.messages(MessageQuery{Text: query})); got != want {
			t.Fatalf("legacy %q: hits = %s, want %s", query, got, want)
		}
	}
}

func TestSearchMessages_ReadableFiltersBeforeTheLimit(t *testing.T) {
	f := newFixture(t)
	s := f.newSession(f.repo("lambda"), "Lambda", nil)
	s.batch = true
	// Enough newer calls to hide the prose if filtered after the limit.
	prose := s.say("assistant", "dunlin "+strings.Repeat("filler words ", 40), nil)
	var last string
	for range messageSlack + 20 {
		last = s.toolTurn("", "grep dunlin")
	}
	s.save()
	f.sync()

	res := f.messages(MessageQuery{Text: "dunlin", Limit: 1, Readable: true})
	if got := hitIDs(res); got != prose || res.HasMore {
		t.Fatalf("hits = %s more=%v, want %s more=false", got, res.HasMore, prose)
	}
	res = f.messages(MessageQuery{Text: "dunlin", Limit: 1})
	if got := hitIDs(res); got != last || !res.HasMore {
		t.Fatalf("legacy: hits = %s more=%v, want %s more=true", got, res.HasMore, last)
	}
}

func TestSearchMessages_ReadableCarriesMetadata(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("mu")
	s := f.newSession(repo, "Mu work", map[string]any{session.MetaKind: session.KindOwner})
	id := s.say("user", "the avocet plan", nil)
	f.sync()

	res := f.messages(MessageQuery{Text: "avocet", Readable: true})
	if len(res.Hits) != 1 {
		t.Fatalf("hits = %s, want %s", hitIDs(res), id)
	}
	h := res.Hits[0]
	if h.MessageID != id || h.SessionID != s.s.ID || h.SessionTitle != "Mu work" || h.Role != "user" ||
		h.Kind != session.KindOwner || h.CWD != repo || h.Timestamp == 0 || !strings.Contains(h.Snippet, "avocet") {
		t.Fatalf("unexpected hit: %+v", h)
	}
	legacy := f.messages(MessageQuery{Text: "avocet"})
	if len(legacy.Hits) != 1 || legacy.Hits[0].CWD != "" {
		t.Fatalf("legacy hits: %+v", legacy.Hits)
	}
}
