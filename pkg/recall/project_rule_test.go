package recall

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

// bareContainer lays out a checkout like moa's own: <dir>/.bare is the bare
// repository, <dir>/.git points at it, and worktrees live beside them.
func bareContainer(t *testing.T) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), "src")
	gitIn(t, t.TempDir(), "init", "-q", "-b", "main", src)
	gitIn(t, src, "commit", "-q", "--allow-empty", "-m", "init")
	dir := filepath.Join(t.TempDir(), "proj")
	gitIn(t, t.TempDir(), "clone", "-q", "--bare", src, filepath.Join(dir, ".bare"))
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: ./.bare\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	canonical, err := core.CanonicalizePath(dir)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

func addWorktree(t *testing.T, container, name string) string {
	t.Helper()
	wt := filepath.Join(container, name)
	gitIn(t, container, "worktree", "add", "-q", "-b", name, wt, "main")
	return wt
}

// A bare repository with its worktrees (moa, winerim-backend, autowow) is one
// project: the container, every worktree and folders deep inside them. A
// session from before keys were recorded, never indexed while its worktree
// existed, is recovered when the nearest directory left above it is the
// container. Nothing else is guessed.
func TestProject_BareContainerIsOneProject(t *testing.T) {
	f := newFixture(t)
	container := bareContainer(t)
	main := addWorktree(t, container, "trunk")
	feature := addWorktree(t, container, "feature")
	nested := filepath.Join(container, "tmp", "scratch")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(main, "docs", "design")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	asker := f.newSession(main, "main", nil)
	atRoot := f.newSession(container, "at the container", nil)
	atRoot.say("user", "the bittern plan from the root", nil)
	inDeep := f.newSession(deep, "deep", nil)
	inDeep.say("user", "the bittern design note", nil)
	s := f.newSession(feature, "feature work", nil)
	id := s.say("user", "the bittern ratio is 3", nil)
	stray := f.newSession(nested, "scratch", nil)
	stray.say("user", "the bittern draft", nil)
	if err := os.RemoveAll(feature); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(nested); err != nil {
		t.Fatal(err)
	}
	f.sync()
	c := caller(asker, false)
	if want := core.CodebaseKey(container); c.CodebaseKey != want {
		t.Fatalf("worktree key %s, container key %s", c.CodebaseKey, want)
	}
	out := f.search(c, "bittern")
	if !strings.Contains(out, s.s.ID) {
		t.Fatalf("the removed worktree's session is not recovered:\n%s", out)
	}
	// The container itself and a deep folder of a worktree are the same
	// project as every worktree.
	if !strings.Contains(out, atRoot.s.ID) || !strings.Contains(out, inDeep.s.ID) {
		t.Fatalf("the container or a deep folder is another project:\n%s", out)
	}
	f.mustRead(c, "sess:"+s.s.ID+"#"+id, "bittern ratio is 3")
	// Its nearest directory left is <container>/tmp, which is not the
	// container itself.
	if strings.Contains(out, stray.s.ID) {
		t.Fatalf("a session below a plain subdirectory of the container was guessed:\n%s", out)
	}
}

// A removed directory inside an ordinary (non-bare) repository is not
// attributed to it.
func TestProject_RemovedDirectoryInAnOrdinaryRepoIsNotGuessed(t *testing.T) {
	f := newFixture(t)
	repo := f.repo("plainrepo")
	sub := filepath.Join(repo, "gone")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	asker := f.newSession(repo, "root", nil)
	s := f.newSession(sub, "sub", nil)
	s.say("user", "the shrike memo", nil)
	if err := os.RemoveAll(sub); err != nil {
		t.Fatal(err)
	}
	f.sync()
	if out := f.search(caller(asker, false), "shrike"); strings.Contains(out, s.s.ID) {
		t.Fatalf("a removed directory was attributed to the repository above it:\n%s", out)
	}
}

// A directory outside any repository is a project of its own, even with
// repositories below it, and it shares nothing with them: no hierarchy.
func TestProject_PlainDirectoryWithReposInsideIsItsOwnProject(t *testing.T) {
	f := newFixture(t)
	parent := filepath.Join(t.TempDir(), "iread")
	for _, r := range []string{"api", "web"} {
		gitIn(t, t.TempDir(), "init", "-q", filepath.Join(parent, r))
	}
	parent, _ = core.CanonicalizePath(parent)
	api := filepath.Join(parent, "api")
	p1 := f.newSession(parent, "parent one", nil)
	p1.say("user", "the avocet launch is in march", nil)
	p2 := f.newSession(parent, "parent two", nil)
	a := f.newSession(api, "api", nil)
	a.say("user", "the avocet endpoint is v2", nil)
	f.sync()

	cp, ca := caller(p2, false), caller(a, false)
	if cp.CodebaseKey == ca.CodebaseKey {
		t.Fatal("the parent directory and a repository below it share a key")
	}
	out := f.search(cp, "avocet")
	if !strings.Contains(out, p1.s.ID) {
		t.Fatalf("a session of the parent directory does not find its sibling:\n%s", out)
	}
	if strings.Contains(out, a.s.ID) {
		t.Fatalf("the parent directory reaches a repository below it:\n%s", out)
	}
	if out := f.search(ca, "avocet"); strings.Contains(out, p1.s.ID) {
		t.Fatalf("a repository reaches the directory above it:\n%s", out)
	}
	if _, isErr := f.call(cp, map[string]any{"action": "read", "ref": "sess:" + a.s.ID + "#m001"}); !isErr {
		t.Fatal("the parent directory reads a session of a repository below it")
	}
}

// Every directory outside a repository is a project of its own, whatever
// it is (the home directory, /tmp, a folder of notes) and wherever it is: a
// plain directory below another is not part of it.
func TestProject_EachPlainDirectoryIsItsOwnProject(t *testing.T) {
	f := newFixture(t)
	outer, _ := core.CanonicalizePath(t.TempDir())
	inner := filepath.Join(outer, "notes")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	o1 := f.newSession(outer, "outer one", nil)
	o1.say("user", "the dunlin budget", nil)
	o2 := f.newSession(outer, "outer two", nil)
	in := f.newSession(inner, "inner", nil)
	in.say("user", "the dunlin notes", nil)
	f.sync()
	out := f.search(caller(o2, false), "dunlin")
	if !strings.Contains(out, o1.s.ID) || strings.Contains(out, in.s.ID) {
		t.Fatalf("search from the outer directory:\n%s", out)
	}
	if out := f.search(caller(in, false), "dunlin"); strings.Contains(out, o1.s.ID) {
		t.Fatalf("the inner directory reaches the outer one:\n%s", out)
	}
	if _, ok := f.svc.Project("", outer); !ok {
		t.Fatal("a plain directory has no recall")
	}
}
