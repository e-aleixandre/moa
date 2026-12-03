package recall

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

// worktree adds a git worktree of repo and returns its canonical path.
func (f *fixture) worktree(repo, name string) string {
	f.t.Helper()
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			f.t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("commit", "-q", "--allow-empty", "-m", "init")
	wt := filepath.Join(f.t.TempDir(), name)
	run("worktree", "add", "-q", wt)
	wt, _ = core.CanonicalizePath(wt)
	return wt
}

func (f *fixture) mustFind(c Caller, query, want string) {
	f.t.Helper()
	if out := f.search(c, query); !strings.Contains(out, want) {
		f.t.Fatalf("search %q does not find %q:\n%s", query, want, out)
	}
}

func (f *fixture) mustRead(c Caller, ref, want string) {
	f.t.Helper()
	out, isErr := f.call(c, map[string]any{"action": "read", "ref": ref})
	if isErr || !strings.Contains(out, want) {
		f.t.Fatalf("read %s: err=%v\n%s", ref, isErr, out)
	}
}

// A session records its project when it is created, so it is still found
// after the worktree it ran in is removed, even if it was never indexed
// while the worktree existed.
func TestProject_RecordedKeyOutlivesTheWorktree(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("epsilon")
	wt := f.worktree(repo, "feature")
	main := f.newSession(repo, "main", nil)
	s := f.newSession(wt, "feature work", map[string]any{session.MetaCodebaseKey: core.CodebaseKey(wt)})
	id := s.say("user", "the kestrel threshold is 12", nil)
	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}
	f.sync()
	c := caller(main, false)
	f.mustFind(c, "kestrel", s.s.ID)
	f.mustRead(c, "sess:"+s.s.ID+"#"+id, "kestrel threshold is 12")
}

// A session indexed while its worktree existed, from before keys were
// recorded, is not dropped when the worktree goes: neither by the next pass,
// nor after a restart, and new messages keep being indexed.
func TestProject_IndexedSessionStaysWhenItsWorktreeIsRemoved(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("zeta")
	wt := f.worktree(repo, "feature")
	main := f.newSession(repo, "main", nil)
	s := f.newSession(wt, "feature work", nil)
	first := s.say("user", "the osprey limit is 7", nil)
	f.sync()
	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}
	f.svc.keys = map[string]resolved{} // past resolveTTL
	later := s.say("user", "the osprey limit moved to 9", nil)
	f.sync()
	c := caller(main, false)
	f.mustRead(c, "sess:"+s.s.ID+"#"+first, "osprey limit is 7")
	f.mustRead(c, "sess:"+s.s.ID+"#"+later, "moved to 9")

	f.svc.Close()
	f.svc = New(Config{SessionsDir: f.sessionsDir, CodebasesDir: f.codebasesDir})
	t.Cleanup(f.svc.Close)
	s.say("user", "osprey again", nil)
	if err := f.svc.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mustFind(c, "osprey limit", s.s.ID)
	f.mustRead(c, "sess:"+s.s.ID+"#"+first, "osprey limit is 7")
}

// The recorded key, not where a path points now, decides the project: a
// directory re-pointed at another repository does not carry old sessions
// into it.
func TestProject_RecordedKeyIsNotMovedByARetargetedSymlink(t *testing.T) {
	f := newFixture(t)
	a, b := f.repo("alpha"), f.repo("beta")
	link := filepath.Join(t.TempDir(), "current")
	if err := os.Symlink(a, link); err != nil {
		t.Fatal(err)
	}
	sa := f.newSession(link, "alpha via link", map[string]any{session.MetaCodebaseKey: core.CodebaseKey(a)})
	sa.say("user", "alpha narwhal plan", nil)
	f.sync()
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(b, link); err != nil {
		t.Fatal(err)
	}
	sb := f.newSession(b, "beta", nil)
	sb.say("user", "beta", nil)
	f.svc.keys = map[string]resolved{}
	sa.say("user", "one more line", nil)
	f.sync()
	if out := f.search(caller(sb, false), "narwhal"); strings.Contains(out, "narwhal plan") {
		t.Fatalf("beta sees alpha's session after the link moved:\n%s", out)
	}
	f.mustFind(Caller{SessionID: "x", CodebaseKey: core.CodebaseKey(a)}, "narwhal", sa.s.ID)
}
