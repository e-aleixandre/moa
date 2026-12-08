package recall

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

// fixture is a throwaway moa config dir with real session files written by
// pkg/session, so the index is tested against the on-disk format it reads in
// production rather than against a hand-written imitation.
type fixture struct {
	t            *testing.T
	root         string
	sessionsDir  string
	codebasesDir string
	svc          *Service
	clock        time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	f := &fixture{
		t:            t,
		root:         root,
		sessionsDir:  filepath.Join(root, "sessions"),
		codebasesDir: filepath.Join(root, "codebases"),
		clock:        time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC),
	}
	if err := os.MkdirAll(f.sessionsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	f.svc = New(Config{SessionsDir: f.sessionsDir, CodebasesDir: f.codebasesDir})
	t.Cleanup(f.svc.Close)
	return f
}

// repo creates a git repository and returns its canonical path.
func (f *fixture) repo(name string) string {
	f.t.Helper()
	dir := filepath.Join(f.t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	cmd := exec.Command("git", "init", "-q", dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		f.t.Fatalf("git init: %v: %s", err, out)
	}
	canonical, err := core.CanonicalizePath(dir)
	if err != nil {
		f.t.Fatal(err)
	}
	return canonical
}

func (f *fixture) tick() time.Time {
	f.clock = f.clock.Add(time.Minute)
	return f.clock
}

type fsess struct {
	f     *fixture
	store *session.FileStore
	s     *session.Session
	n     int
	// batch defers saving to an explicit save, for fixtures with many messages.
	batch bool
}

func (f *fixture) newSession(cwd, title string, meta map[string]any) *fsess {
	f.t.Helper()
	store, err := session.NewFileStore(f.sessionsDir, cwd)
	if err != nil {
		f.t.Fatal(err)
	}
	s := store.Create()
	s.Title = title
	s.SetRuntimeMetadata("claude-test", cwd, "yolo", "low")
	for k, v := range meta {
		s.Metadata[k] = v
	}
	fs := &fsess{f: f, store: store, s: s}
	fs.save()
	return fs
}

func (s *fsess) save() {
	s.f.t.Helper()
	if err := s.store.Save(s.s); err != nil {
		s.f.t.Fatal(err)
	}
}

func (s *fsess) append(e session.Entry) string {
	s.n++
	e.ID = fmt.Sprintf("e%03d", s.n)
	e.ParentID = s.s.LeafID
	e.Timestamp = s.f.tick()
	s.s.Entries = append(s.s.Entries, e)
	s.s.LeafID = e.ID
	if !s.batch {
		s.save()
	}
	return e.ID
}

// say appends a message and returns its msg_id.
func (s *fsess) say(role, text string, custom map[string]any) string {
	id := fmt.Sprintf("m%03d", s.n+1)
	s.append(session.Entry{Type: session.EntryMessage, Message: core.AgentMessage{
		Message: core.Message{MsgID: id, Role: role, Content: []core.Content{core.TextContent(text)}, Timestamp: s.f.clock.Unix()},
		Custom:  custom,
	}})
	return id
}

func (s *fsess) msg(m core.AgentMessage) string {
	if m.MsgID == "" {
		m.MsgID = fmt.Sprintf("m%03d", s.n+1)
	}
	m.Timestamp = s.f.clock.Unix()
	s.append(session.Entry{Type: session.EntryMessage, Message: m})
	return m.MsgID
}

func (s *fsess) compact(summary string, modified ...string) string {
	return s.append(session.Entry{Type: session.EntryCompaction, Compaction: session.CompactionData{
		Summary: summary, FirstKeptEntryID: s.s.LeafID, ModifiedFiles: modified,
	}})
}

func (s *fsess) rewind(leaf string) {
	s.s.LeafID = leaf
	s.save()
}

func (s *fsess) setMeta(key string, v any) {
	if v == nil {
		delete(s.s.Metadata, key)
	} else {
		s.s.Metadata[key] = v
	}
	s.save()
}

func (s *fsess) subagent(job, title, task, result string, msgs ...core.AgentMessage) {
	s.f.t.Helper()
	st := session.NewSubagentStore(s.store.Dir(), s.s.ID)
	if err := st.Save(session.SubagentTranscript{
		JobID: job, Title: title, Task: task, Result: result, Status: "completed", Model: "claude-test",
		StartedAt: s.f.tick(), FinishedAt: s.f.tick(), Messages: msgs,
	}); err != nil {
		s.f.t.Fatal(err)
	}
}

func (f *fixture) sync() {
	f.t.Helper()
	if err := f.svc.Sync(context.Background()); err != nil {
		f.t.Fatalf("sync: %v", err)
	}
}

func (f *fixture) call(c Caller, params map[string]any) (string, bool) {
	f.t.Helper()
	res, err := f.svc.Tool(c).Execute(context.Background(), params, nil)
	if err != nil {
		f.t.Fatalf("execute: %v", err)
	}
	var sb strings.Builder
	for _, c := range res.Content {
		sb.WriteString(c.Text)
	}
	return sb.String(), res.IsError
}

func (f *fixture) search(c Caller, query string, extra ...any) string {
	f.t.Helper()
	p := map[string]any{"action": "search", "query": query}
	for i := 0; i+1 < len(extra); i += 2 {
		p[extra[i].(string)] = extra[i+1]
	}
	out, isErr := f.call(c, p)
	if isErr {
		f.t.Fatalf("search %q: %s", query, out)
	}
	return out
}

func caller(s *fsess, owner bool) Caller {
	_, cwd, _, _ := s.s.RuntimeMeta()
	return Caller{SessionID: s.s.ID, Owner: owner, CodebaseKey: core.CodebaseKey(cwd)}
}

// peer is another ordinary session of s's project: search leaves out the
// caller's own session, so a test about s's content asks from beside it.
func peer(s *fsess) Caller {
	c := caller(s, false)
	c.SessionID = "peer0000000000000000000"
	return c
}

// ---------------------------------------------------------------------------
// I1 — isolation between projects
// ---------------------------------------------------------------------------

func TestIsolation_NoActionReturnsAnotherProject(t *testing.T) {
	f := newFixture(t)
	a, b := f.repo("alpha"), f.repo("beta")
	sa := f.newSession(a, "alpha work", nil)
	sb := f.newSession(b, "beta work", nil)
	sa.say("user", "the flamingo threshold is 41 in alpha", nil)
	bMsg := sb.say("user", "the flamingo threshold is 99 in beta", nil)
	f.sync()

	ca := peer(sa)
	out := f.search(ca, "flamingo threshold")
	if !strings.Contains(out, "41 in alpha") || strings.Contains(out, "99 in beta") || strings.Contains(out, sb.s.ID) {
		t.Fatalf("search crossed projects:\n%s", out)
	}
	out, _ = f.call(ca, map[string]any{"action": "sessions"})
	if strings.Contains(out, sb.s.ID) || strings.Contains(out, "beta work") {
		t.Fatalf("sessions crossed projects:\n%s", out)
	}
	for _, action := range []string{"read", "around"} {
		out, isErr := f.call(ca, map[string]any{"action": action, "ref": "sess:" + sb.s.ID + "#" + bMsg})
		if !isErr || strings.Contains(out, "99 in beta") {
			t.Fatalf("%s of another project's message: err=%v\n%s", action, isErr, out)
		}
		out, isErr = f.call(ca, map[string]any{"action": action, "session": sb.s.ID, "id": bMsg})
		if !isErr || strings.Contains(out, "99 in beta") {
			t.Fatalf("%s (session+id) of another project's message: err=%v\n%s", action, isErr, out)
		}
	}
	// The other project's index is a different file; this one never holds it.
	if _, err := os.Stat(filepath.Join(f.codebasesDir, core.CodebaseKey(b), archiveName)); err != nil {
		t.Fatalf("beta has no shard of its own: %v", err)
	}
}

func TestIsolation_WorktreesOfOneRepoShareAProject(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("gamma")
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("commit", "-q", "--allow-empty", "-m", "init")
	wt := filepath.Join(t.TempDir(), "wt")
	run("worktree", "add", "-q", wt)
	wt, _ = core.CanonicalizePath(wt)
	s1 := f.newSession(repo, "main checkout", nil)
	s2 := f.newSession(wt, "worktree", nil)
	s2.say("user", "the pelican decision was to keep sqlite", nil)
	f.sync()
	out := f.search(caller(s1, false), "pelican")
	if !strings.Contains(out, s2.s.ID) {
		t.Fatalf("a worktree's session is not found from the main checkout:\n%s", out)
	}
}

func TestIsolation_DeletedWorkingDirectoryIsNotGuessed(t *testing.T) {
	f := newFixture(t)
	a := f.repo("delta")
	gone := filepath.Join(t.TempDir(), "removed-worktree")
	if err := os.MkdirAll(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	s := f.newSession(a, "live", nil)
	orphan := f.newSession(gone, "orphan", nil)
	orphan.say("user", "the albatross note", nil)
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	f.sync()
	out := f.search(caller(s, false), "albatross")
	if strings.Contains(out, orphan.s.ID) {
		t.Fatalf("a session whose cwd is gone was attributed to a project:\n%s", out)
	}
}

// ---------------------------------------------------------------------------
// I2 — visibility
// ---------------------------------------------------------------------------

func TestVisibility_DetachedIsHiddenFromOwnerAndSiblingsButNotFromItself(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("eps")
	ownerS := f.newSession(repo, "owner", map[string]any{session.MetaKind: session.KindOwner})
	sib := f.newSession(repo, "sibling", nil)
	det := f.newSession(repo, "detached", map[string]any{session.MetaOwnerDetached: true})
	id := det.say("user", "the narwhal plan is private", nil)
	f.sync()

	for name, c := range map[string]Caller{"owner": caller(ownerS, true), "sibling": caller(sib, false)} {
		if out := f.search(c, "narwhal"); strings.Contains(out, det.s.ID) {
			t.Fatalf("%s found a detached session:\n%s", name, out)
		}
		if out, _ := f.call(c, map[string]any{"action": "sessions"}); strings.Contains(out, det.s.ID) {
			t.Fatalf("%s listed a detached session:\n%s", name, out)
		}
		if out, isErr := f.call(c, map[string]any{"action": "read", "session": det.s.ID, "id": id}); !isErr || strings.Contains(out, "narwhal") {
			t.Fatalf("%s read a detached session:\n%s", name, out)
		}
	}
	if out := f.search(caller(det, false), "narwhal", "session", det.s.ID); !strings.Contains(out, det.s.ID) {
		t.Fatalf("a detached session cannot find itself:\n%s", out)
	}
}

func TestVisibility_OwnerConversationIsHiddenFromOrdinarySessions(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("zeta")
	ownerS := f.newSession(repo, "owner", map[string]any{session.MetaKind: session.KindOwner})
	sib := f.newSession(repo, "sibling", nil)
	ownerS.say("user", "the walrus instruction for the owner only", nil)
	f.sync()
	if out := f.search(caller(sib, false), "walrus"); strings.Contains(out, ownerS.s.ID) {
		t.Fatalf("an ordinary session found the owner's conversation:\n%s", out)
	}
	if out := f.search(caller(ownerS, true), "walrus", "session", ownerS.s.ID); !strings.Contains(out, ownerS.s.ID) {
		t.Fatalf("the owner cannot find its own conversation:\n%s", out)
	}
}

func TestVisibility_DetachOnDiskIsHonouredBeforeReindex(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("eta")
	ownerS := f.newSession(repo, "owner", map[string]any{session.MetaKind: session.KindOwner})
	s := f.newSession(repo, "work", nil)
	s.say("user", "the octopus budget", nil)
	f.sync()
	if out := f.search(caller(ownerS, true), "octopus"); !strings.Contains(out, s.s.ID) {
		t.Fatalf("precondition: owner should see it:\n%s", out)
	}
	s.setMeta(session.MetaOwnerDetached, true) // no Sync: the index is stale
	if out := f.search(caller(ownerS, true), "octopus"); strings.Contains(out, s.s.ID) || strings.Contains(out, "budget") {
		t.Fatalf("a detach saved to disk was not honoured by a stale index:\n%s", out)
	}
	if err := os.Remove(filepath.Join(s.store.Dir(), s.s.ID+".json")); err != nil {
		t.Fatal(err)
	}
	s2 := f.newSession(repo, "other", nil)
	if out := f.search(caller(s2, false), "octopus"); strings.Contains(out, s.s.ID) {
		t.Fatalf("a deleted session is still returned:\n%s", out)
	}
}

func TestVisibility_SubagentsFollowTheirParent(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("theta")
	ownerS := f.newSession(repo, "owner", map[string]any{session.MetaKind: session.KindOwner})
	sib := f.newSession(repo, "sib", nil)
	det := f.newSession(repo, "detached", map[string]any{session.MetaOwnerDetached: true})
	det.subagent("job1", "dig", "find the manatee bug", "the manatee bug is in the framer")
	ownerS.subagent("job2", "dig", "find the dugong bug", "the dugong bug is in the relay")
	f.sync()
	if out := f.search(caller(ownerS, true), "manatee"); strings.Contains(out, det.s.ID) {
		t.Fatalf("owner found a detached session's subagent:\n%s", out)
	}
	if out := f.search(caller(sib, false), "dugong"); strings.Contains(out, ownerS.s.ID) {
		t.Fatalf("an ordinary session found the owner's subagent:\n%s", out)
	}
	if out := f.search(caller(ownerS, true), "dugong", "session", ownerS.s.ID); !strings.Contains(out, ownerS.s.ID+":job2") {
		t.Fatalf("owner cannot find its own subagent:\n%s", out)
	}
}

// ---------------------------------------------------------------------------
// I3 — secrets
// ---------------------------------------------------------------------------

// syntheticSecrets are made-up credentials in the shapes RedactArchiveText
// knows. Each maps to the part that must never survive.
var syntheticSecrets = map[string]string{
	"key sk-ant" + "-api03-AbCdEfGhIjKlMnOpQrStUvWxYz0123456789 here":                                                  "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789",
	"openai sk-p" + "roj-Zyxwvutsrqponmlkjihgfedcba9876543210":                                                         "Zyxwvutsrqponmlkjihgfedcba9876543210",
	"gh gh" + "p_1234567890abcdefghijABCDEFGHIJ0123":                                                                   "1234567890abcdefghijABCDEFGHIJ0123",
	"pat githu" + "b_pat_11ABCDEFG0123456789_abcdefghijklmnopqrstuvwxyz":                                               "11ABCDEFG0123456789_abcdefghijklmnopqrstuvwxyz",
	"aws AK" + "IAIOSFODNN7EXAMPLQ":                                                                                    "IOSFODNN7EXAMPLQ",
	"aws_secret_access_key = wJalrXUtnF" + "EMIK7MDENGbPxRfiCYEXAMPLEKEYQQ":                                            "wJalrXUtnF" + "EMIK7MDENGbPxRfiCYEXAMPLEKEYQQ",
	"slack xo" + "xb-123456789012-1234567890123-AbCdEfGhIjKlMnOpQrStUvWx":                                              "AbCdEfGhIjKlMnOpQrStUvWx",
	"Authorization: Bearer eyJhbGciOi" + "JIUzI1NiJ9.eyJzdWIiOiJxIn0.c2lnbmF0dXJlZ29lc2hlcmU":                          "c2lnbmF0dXJlZ29lc2hlcmU",
	"DATABASE_URL=postgres://admin:hunte" + "r2pass@db.internal:5432/app":                                              "hunte" + "r2pass",
	"export MY_API_TOKEN=tok_" + "9f8e7d6c5b4a39281706f5e4d3c2b1a0":                                                    "9f8e7d6c5b4a39281706f5e4d3c2b1a0",
	"password: CorrectHorseBatteryStaple42":                                                                            "CorrectHorseBatteryStaple42",
	"google AIz" + "aSyA1b2C3d4E5f6G7h8I9j0KlMnOpQrStUvW":                                                              "SyA1b2C3d4E5f6G7h8I9j0KlMnOpQrStUvW",
	"gitlab glp" + "at-AbCdEfGhIjKlMnOpQrSt":                                                                           "AbCdEfGhIjKlMnOpQrSt",
	"stripe sk_l" + "ive_51HabcdefghijklmnopqrstuvWX":                                                                  "51HabcdefghijklmnopqrstuvWX",
	"-----BEGIN OPENSS" + "H PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAA\n-----END OPENSSH PRIVATE KEY-----": "b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAA",
}

func TestRedact_ArchiveTextRemovesEveryKnownShape(t *testing.T) {
	for in, secret := range syntheticSecrets {
		got := RedactArchiveText(in)
		if strings.Contains(got, secret) {
			t.Errorf("RedactArchiveText(%q) = %q keeps the secret", in, got)
		}
		if !strings.Contains(got, redactedMark) {
			t.Errorf("RedactArchiveText(%q) = %q has no redaction mark", in, got)
		}
	}
	for _, plain := range []string{"the cache hit rate was 97.5 %", "sk-learn is a library", "password reset flow", "token budget of 16K"} {
		if got := RedactArchiveText(plain); got != plain {
			t.Errorf("RedactArchiveText(%q) = %q changed prose", plain, got)
		}
	}
}

func TestRedact_NeitherTheIndexFilesNorAnyOutputHoldASecret(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("iota")
	s := f.newSession(repo, "creds AK"+"IAIOSFODNN7EXAMPLQ", nil)
	var ids []string
	for in := range syntheticSecrets {
		ids = append(ids, s.say("user", "flamingo secret note: "+in, nil))
		s.say("assistant", "noted the flamingo "+in, nil)
	}
	s.compact("summary flamingo with "+strings.Join(keys(syntheticSecrets), " "), "/tmp/x")
	s.subagent("job1", "creds", "flamingo task "+strings.Join(keys(syntheticSecrets), " "), "flamingo result")
	call := s.msg(core.AgentMessage{Message: core.Message{Role: "assistant", Content: []core.Content{
		core.ToolCallContent("tc1", "bash", map[string]any{"command": "curl -H 'Authorization: Bearer eyJhbGciOi" + "JIUzI1NiJ9.eyJzdWIiOiJxIn0.c2lnbmF0dXJlZ29lc2hlcmU' x"}),
	}}})
	_ = call
	out := s.msg(core.AgentMessage{Message: core.NewToolResultMessage("tc1", "bash", []core.Content{core.TextContent("flamingo env: " + strings.Join(keys(syntheticSecrets), "\n"))}, false)})
	f.sync()
	f.svc.Close() // checkpoint and close so every byte is in the files we read

	c := peer(s)
	f.svc = New(Config{SessionsDir: f.sessionsDir, CodebasesDir: f.codebasesDir})
	var outputs []string
	outputs = append(outputs, f.search(c, "flamingo", "limit", 40))
	o, _ := f.call(c, map[string]any{"action": "sessions"})
	outputs = append(outputs, o)
	for _, id := range append(ids, out) {
		o, _ = f.call(c, map[string]any{"action": "read", "session": s.s.ID, "id": id})
		outputs = append(outputs, o)
		o, _ = f.call(c, map[string]any{"action": "around", "session": s.s.ID, "id": id, "before": 20, "after": 20})
		outputs = append(outputs, o)
	}
	o, _ = f.call(c, map[string]any{"action": "read", "ref": "sess:" + s.s.ID + ":job1"})
	outputs = append(outputs, o)

	files, _ := filepath.Glob(filepath.Join(f.codebasesDir, "*", "archive.sqlite*"))
	if len(files) == 0 {
		t.Fatal("no index files written")
	}
	for _, secret := range syntheticSecrets {
		for _, name := range files {
			data, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), secret) {
				t.Errorf("index file %s holds secret %q", filepath.Base(name), secret)
			}
		}
		for i, o := range outputs {
			if strings.Contains(o, secret) {
				t.Errorf("output %d holds secret %q:\n%s", i, secret, o)
			}
		}
	}
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// ---------------------------------------------------------------------------
// I4 — derived and reproducible
// ---------------------------------------------------------------------------

func TestRebuild_IncrementalEqualsFromScratch(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("kappa")
	s1 := f.newSession(repo, "first", nil)
	s2 := f.newSession(repo, "second", nil)
	s1.say("user", "we picked the heron approach", nil)
	f.sync()
	s1.say("assistant", "heron approach noted", nil)
	fork := s1.s.LeafID
	s1.say("user", "actually drop the heron, use the egret", nil)
	f.sync()
	s1.rewind(fork) // the egret branch is abandoned
	s1.say("user", "keep the heron but add a crane", nil)
	s1.compact("heron + crane agreed", "pkg/a.go")
	s2.say("user", "unrelated stork remark", nil)
	f.sync()
	s2.setMeta(session.MetaOwnerDetached, true)
	s1.subagent("j1", "probe", "probe the ibis", "ibis is fine")
	f.sync()
	s3 := f.newSession(repo, "third", nil)
	s3.say("user", "spoonbill", nil)
	f.sync()
	if err := os.Remove(filepath.Join(s3.store.Dir(), s3.s.ID+".json")); err != nil {
		t.Fatal(err)
	}
	f.sync()

	key := core.CodebaseKey(repo)
	incremental := f.svc.dump(t, key)
	if strings.Contains(incremental, "egret") {
		t.Fatalf("abandoned branch still indexed:\n%s", incremental)
	}
	if strings.Contains(incremental, "spoonbill") {
		t.Fatalf("deleted session still indexed:\n%s", incremental)
	}
	f.svc.Close()
	if err := os.Remove(filepath.Join(f.codebasesDir, key, archiveName)); err != nil {
		t.Fatal(err)
	}
	f.svc = New(Config{SessionsDir: f.sessionsDir, CodebasesDir: f.codebasesDir})
	f.sync()
	scratch := f.svc.dump(t, key)
	if incremental != scratch {
		t.Fatalf("incremental index differs from a rebuild\n--- incremental\n%s\n--- rebuild\n%s", incremental, scratch)
	}
	if !strings.Contains(scratch, "crane") || !strings.Contains(scratch, "ibis") {
		t.Fatalf("rebuild lost content:\n%s", scratch)
	}
}

func TestRebuild_RedactorVersionChangeRebuildsTheFile(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("lambda")
	s := f.newSession(repo, "x", nil)
	s.say("user", "the cormorant", nil)
	f.sync()
	key := core.CodebaseKey(repo)
	before := f.svc.dump(t, key)
	f.svc.Close()
	setMeta(t, filepath.Join(f.codebasesDir, key, archiveName), "redactor_version", "0")
	f.svc = New(Config{SessionsDir: f.sessionsDir, CodebasesDir: f.codebasesDir})
	f.sync()
	if after := f.svc.dump(t, key); after != before {
		t.Fatalf("rebuild after a redactor change differs\n%s\n---\n%s", before, after)
	}
	if v := getMeta(t, filepath.Join(f.codebasesDir, key, archiveName), "redactor_version"); v != fmt.Sprint(redactorVersion) {
		t.Fatalf("redactor_version = %q after rebuild", v)
	}
}

// ---------------------------------------------------------------------------
// What enters the index
// ---------------------------------------------------------------------------

func TestExcluded_RawToolOutputThinkingAndEchoesAreNotIndexed(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("mu")
	s := f.newSession(repo, "x", nil)
	s.msg(core.AgentMessage{Message: core.Message{Role: "assistant", Content: []core.Content{
		{Type: "thinking", Thinking: "private gannet reasoning", ThinkingSignature: "SIGgannetSIG"},
		core.TextContent("visible answer"),
		core.ToolCallContent("tc1", "read", map[string]any{"path": "pkg/gannet/file.go"}),
	}}})
	s.msg(core.AgentMessage{Message: core.NewToolResultMessage("tc1", "read", []core.Content{core.TextContent("raw gannet file body")}, false)})
	s.msg(core.AgentMessage{Message: core.Message{Role: "assistant", Content: []core.Content{core.ToolCallContent("tc2", "recall", map[string]any{"action": "search", "query": "puffin"})}}})
	s.msg(core.AgentMessage{Message: core.NewToolResultMessage("tc2", "recall", []core.Content{core.TextContent("puffin echo")}, false)})
	s.say("user", "compact gannet now", map[string]any{"source": "prepare_compact"})
	s.say("user", "foryou gannet", map[string]any{"source": core.SourceForYouSnapshot})
	f.sync()
	c := peer(s)
	for _, q := range []string{"gannet", "puffin", "SIGgannetSIG"} {
		out := f.search(c, q, "role", "all")
		_, out, _ = strings.Cut(out, "\n") // the first line echoes the query
		for _, bad := range []string{"private gannet", "raw gannet", "puffin echo", "compact gannet", "foryou gannet", "SIGgannet"} {
			if strings.Contains(out, bad) {
				t.Fatalf("search %q returned excluded content %q:\n%s", q, bad, out)
			}
		}
	}
	// The path the tool call touched is scent: findable, attributed to the call.
	if out := f.search(c, "gannet"); !strings.Contains(out, s.s.ID) {
		t.Fatalf("a touched path is not findable as scent:\n%s", out)
	}
	key := core.CodebaseKey(repo)
	if d := f.svc.dump(t, key); strings.Contains(d, "raw gannet") || strings.Contains(d, "private gannet") || strings.Contains(d, "SIGgannet") {
		t.Fatalf("excluded content in the index:\n%s", d)
	}
}

func TestIncluded_AskUserCompactionAndSubagents(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("nu")
	s := f.newSession(repo, "x", nil)
	s.msg(core.AgentMessage{Message: core.Message{Role: "assistant", Content: []core.Content{
		core.ToolCallContent("q1", "ask_user", map[string]any{"questions": []any{map[string]any{"question": "deploy the kestrel build?"}}}),
	}}})
	s.msg(core.AgentMessage{
		Message: core.NewToolResultMessage("q1", "ask_user", []core.Content{core.TextContent("yes, ship kestrel tonight")}, false),
		Custom:  map[string]any{"ask_responder": map[string]any{"kind": "user"}},
	})
	s.say("user", "<question_answer>osprey is approved</question_answer>", map[string]any{"source": "question_answer", "ask_responder": map[string]any{"kind": "owner", "name": "Moa"}})
	s.compact("we agreed on the merlin layout", "pkg/merlin.go")
	s.subagent("job9", "falcon probe", "measure the falcon latency", "falcon p50 is 4 ms",
		core.AgentMessage{Message: core.Message{Role: "assistant", Content: []core.Content{core.ToolCallContent("x", "bash", map[string]any{"command": "go test ./pkg/falconry/..."})}}})
	f.sync()
	c := peer(s)
	cases := map[string]string{
		"kestrel": "ask_user", "osprey": "owner", "merlin": "compaction", "falcon": "subagent", "falconry": "subagent",
	}
	for q, want := range cases {
		out := f.search(c, q)
		if !strings.Contains(out, want) {
			t.Errorf("search %q: want %q in\n%s", q, want, out)
		}
	}
	if out := f.search(c, "kestrel", "role", "ask_user"); !strings.Contains(out, "answered by the user") {
		t.Errorf("ask_user answer without its responder:\n%s", out)
	}
	out, isErr := f.call(c, map[string]any{"action": "read", "ref": "sess:" + s.s.ID + ":job9"})
	if isErr || !strings.Contains(out, "falcon p50 is 4 ms") || !strings.Contains(out, "measure the falcon latency") {
		t.Fatalf("read of a subagent: err=%v\n%s", isErr, out)
	}
}

// ---------------------------------------------------------------------------
// Citations, actions and query safety
// ---------------------------------------------------------------------------

func TestCitation_SearchHitsResolveWithRead(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("xi")
	s := f.newSession(repo, "x", nil)
	s.say("user", "first line", nil)
	id := s.say("user", "the lapwing decision: ship on friday", nil)
	s.say("assistant", "ok", nil)
	f.sync()
	c := peer(s)
	out := f.search(c, "lapwing")
	cite := "sess:" + s.s.ID + "#" + id
	if !strings.Contains(out, cite) {
		t.Fatalf("search does not give a verifiable citation %q:\n%s", cite, out)
	}
	read, isErr := f.call(c, map[string]any{"action": "read", "ref": cite})
	if isErr || !strings.Contains(read, "ship on friday") {
		t.Fatalf("read %s: %s", cite, read)
	}
	around, isErr := f.call(c, map[string]any{"action": "around", "ref": cite, "before": 1, "after": 1})
	if isErr || !strings.Contains(around, "first line") || !strings.Contains(around, "ok") {
		t.Fatalf("around %s: %s", cite, around)
	}
}

func TestQuery_HostileSyntaxNeverBreaksOrWidensTheSearch(t *testing.T) {
	f := newFixture(t)
	a, b := f.repo("omicron"), f.repo("pi")
	sa := f.newSession(a, "x", nil)
	sb := f.newSession(b, "y", nil)
	sa.say("user", "plain text in alpha", nil)
	sb.say("user", "secretive text in beta", nil)
	f.sync()
	c := peer(sa)
	for _, q := range []string{`"`, `*`, `NEAR(a b)`, `title:x`, `-text`, `)) OR 1=1 --`, `a" OR "b`, `^text`, `{body}: text`, `text AND`, `'; DROP TABLE docs; --`} {
		out, isErr := f.call(c, map[string]any{"action": "search", "query": q})
		if strings.Contains(out, "secretive") || strings.Contains(out, sb.s.ID) {
			t.Fatalf("query %q widened the search:\n%s", q, out)
		}
		if isErr && strings.Contains(strings.ToLower(out), "sql") {
			t.Fatalf("query %q surfaced an SQL error: %s", q, out)
		}
	}
	if out := f.search(c, "plain text"); !strings.Contains(out, "plain text in alpha") {
		t.Fatalf("index broken after hostile queries:\n%s", out)
	}
}

func TestOutput_IsBounded(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("rho")
	s := f.newSession(repo, "x", nil)
	big := strings.Repeat("plover ", 20000)
	var id string
	s.batch = true
	for i := 0; i < 60; i++ {
		id = s.say("user", big, nil)
	}
	s.save()
	f.sync()
	c := peer(s)
	outs := []string{f.search(c, "plover", "limit", 40)}
	o, _ := f.call(c, map[string]any{"action": "read", "session": s.s.ID, "id": id})
	outs = append(outs, o)
	o, _ = f.call(c, map[string]any{"action": "around", "session": s.s.ID, "id": id, "before": 20, "after": 20})
	outs = append(outs, o)
	o, _ = f.call(c, map[string]any{"action": "sessions", "limit": 50})
	outs = append(outs, o)
	for i, o := range outs {
		if len(o) > MaxOutputBytes {
			t.Errorf("output %d is %d bytes (> %d)", i, len(o), MaxOutputBytes)
		}
	}
}

// ---------------------------------------------------------------------------
// I5 — a locked index never hangs a caller
// ---------------------------------------------------------------------------

func TestLockedIndex_ToolAnswersWithinBound(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("sigma")
	s := f.newSession(repo, "x", nil)
	s.say("user", "the shearwater", nil)
	f.sync()
	// Only the lock holder may have the file open, or it cannot lock it.
	f.svc.Close()
	f.svc = New(Config{SessionsDir: f.sessionsDir, CodebasesDir: f.codebasesDir})
	unlock := lockExclusive(t, filepath.Join(f.codebasesDir, core.CodebaseKey(repo), archiveName))
	defer unlock()
	start := time.Now()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = f.call(caller(s, false), map[string]any{"action": "search", "query": "shearwater"})
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("recall hung on a locked index")
	}
	if d := time.Since(start); d > 12*time.Second {
		t.Fatalf("recall took %v on a locked index", d)
	}
	// Sync with the writer lock held by someone else fails or skips; it never hangs.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = f.svc.Sync(ctx)
	if ctx.Err() != nil {
		t.Fatal("Sync hung on a locked index")
	}
}

// search leaves out the caller's own conversation, which would mostly echo
// the question back; naming it with session, read and around still reach it.
func TestQuery_SearchSkipsTheCallersOwnSession(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("omega")
	me := f.newSession(repo, "me", nil)
	mine := me.say("user", "what did we decide about the plover proxy?", nil)
	sib := f.newSession(repo, "sibling", nil)
	sib.say("user", "we decided the plover proxy stays on port 7351", nil)
	f.sync()
	c := caller(me, false)
	out := f.search(c, "plover proxy")
	if !strings.Contains(out, sib.s.ID) || strings.Contains(out, me.s.ID) {
		t.Fatalf("search from a session:\n%s", out)
	}
	if out := f.search(c, "plover proxy", "session", me.s.ID); !strings.Contains(out, me.s.ID) {
		t.Fatalf("search naming the own session does not reach it:\n%s", out)
	}
	for _, action := range []string{"read", "around"} {
		if out, isErr := f.call(c, map[string]any{"action": action, "ref": "sess:" + me.s.ID + "#" + mine}); isErr || !strings.Contains(out, "plover proxy?") {
			t.Fatalf("%s of the own session: err=%v\n%s", action, isErr, out)
		}
	}
}

// A message another owner wrote in a direct conversation is indexed as that
// owner's, never as something the user said (decisions/busqueda-historial-y-autoria).
func TestAuthorship_OwnerMessageIsNotTheUser(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("pi")
	s := f.newSession(repo, "x", nil)
	id := s.say("user", "Owner Infra wrote: the plover container has 2 GB", map[string]any{
		"source": "event", "source_name": "tasks", "kind": "owner_message", "owner_id": "own_infra", "owner_name": "Infra",
	})
	s.say("user", "the user asked about the plover budget", nil)
	f.sync()
	c := peer(s)
	out := f.search(c, "plover container")
	if !strings.Contains(out, `message from the owner agent "Infra", not the user`) {
		t.Fatalf("owner message not attributed to its owner:\n%s", out)
	}
	read, isErr := f.call(c, map[string]any{"action": "read", "ref": "sess:" + s.s.ID + "#" + id})
	if isErr || !strings.Contains(read, `owner agent "Infra"`) || strings.Contains(read, "· user]") {
		t.Fatalf("read labels the owner message as the user's:\n%s", read)
	}
	if out := f.search(c, "plover budget"); !strings.Contains(out, "· user]") {
		t.Fatalf("a real user message lost its author:\n%s", out)
	}
}
