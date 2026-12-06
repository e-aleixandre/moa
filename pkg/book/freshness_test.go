package book

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// initGitRepo creates a real temporary Git repository with deterministic
// author/committer identity and returns a helper to commit files.
func initGitRepo(t *testing.T) (string, func(msg string, files map[string]string) string) {
	t.Helper()
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_AUTHOR_NAME=test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test",
			"GIT_COMMITTER_EMAIL=test@example.com",
			"GIT_TERMINAL_PROMPT=0",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "--initial-branch=main")
	commit := func(msg string, files map[string]string) string {
		t.Helper()
		for rel, content := range files {
			full := filepath.Join(repo, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		git("add", "-A")
		git("commit", "-q", "-m", msg)
		return git("rev-parse", "HEAD")
	}
	return repo, commit
}

// --- 1. H1 title fallback ---

func TestH1FallbackActivatesTitleWeightAndListing(t *testing.T) {
	dir := t.TempDir()
	// Long sheet without frontmatter: its H1 must give it title weight (4x) so
	// it beats a short sheet that merely mentions the term once.
	writeSheet(t, dir, "areas/erp/albaran.md", "# Importación de albaranes\n\n"+
		strings.Repeat("Detalle del proceso con tablas, servicios y pasos operativos.\n", 60))
	writeSheet(t, dir, "areas/otros/corto.md", "# Otra cosa\n\nAquí se menciona un albarán.\n")

	hits, _, err := SearchBook(dir, "albaran", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || hits[0].Path != "areas/erp/albaran.md" {
		t.Fatalf("H1 sheet lost to short mention: %+v", hits)
	}
	if hits[0].Title != "Importación de albaranes" {
		t.Fatalf("Hit.Title = %q, want H1 fallback", hits[0].Title)
	}

	listed := resultText(run(t, NewTool(dir, false), map[string]any{"action": "list", "path": "areas/erp"}))
	if !strings.Contains(listed, "areas/erp/albaran.md — Importación de albaranes") {
		t.Fatalf("list did not use H1 fallback: %q", listed)
	}
}

func TestFirstH1ParsingRules(t *testing.T) {
	cases := []struct {
		name string
		text string
		want string
	}{
		{
			name: "frontmatter title wins over H1",
			text: "---\ntitle: Explicit Title\n---\n\n# Body H1\n",
			want: "Explicit Title",
		},
		{
			name: "skips fenced code blocks and H2",
			text: "## Subtitle\n\n```sh\n# not a heading\n```\n\n~~~python\n# also not a heading\n~~~\n\n# Real Title #\n",
			want: "Real Title",
		},
		{
			name: "no H1 returns empty",
			text: "## Only H2\n\nSome prose with #hashtag.\n",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fm, body := parseFrontmatter(tc.text)
			if got := resolveTitle(fm, body); got != tc.want {
				t.Fatalf("resolveTitle = %q, want %q", got, tc.want)
			}
		})
	}
}

// --- 2. Git freshness ---

func TestBookReadGitFreshness(t *testing.T) {
	repo, commit := initGitRepo(t)
	baseSHA := commit("initial", map[string]string{
		"pkg/a.go":     "package pkg\n// v1\n",
		"pkg/b.go":     "package pkg\n// v1\n",
		"pkg/other.go": "package pkg\n// v1\n",
	})
	shortBase := baseSHA[:8]

	bookDir := t.TempDir()
	writeSheet(t, bookDir, "areas/core/inline.md", "---\ntitle: Core\nverified_commit: "+shortBase+"\nkey_files: [pkg/a.go, pkg/b.go]\n---\n\n# Core\n\nBody.\n")
	writeSheet(t, bookDir, "areas/core/section.md", "---\ntitle: Section\nverified_commit: "+shortBase+"\n---\n\n# Section\n\n## Ficheros clave\n\n- `pkg/a.go` — main logic\n- [b.go](pkg/b.go#L1-L5)\n")

	tool := NewTool(bookDir, true, WithRepoDir(repo))

	// Commit touching an unrelated file must NOT mark the sheet stale.
	commit("unrelated change", map[string]string{"pkg/other.go": "package pkg\n// v2\n"})
	got := resultText(run(t, tool, map[string]any{"action": "read", "path": "areas/core/inline.md"}))
	if strings.Contains(got, "[STALE:") {
		t.Fatalf("unrelated commit marked sheet stale:\n%s", got)
	}

	// One commit touching pkg/a.go -> singular "1 commit", cache invalidated by new HEAD.
	commit("update a", map[string]string{"pkg/a.go": "package pkg\n// v2\n"})
	got = resultText(run(t, tool, map[string]any{"action": "read", "path": "areas/core/inline.md"}))
	want1 := "[STALE: 1 commit since " + shortBase + " on pkg/a.go]\n\n"
	if !strings.HasPrefix(got, want1) {
		t.Fatalf("expected prefix %q, got:\n%s", want1, got)
	}

	// Child ReadOnlyVariant must preserve repoDir and show the same banner.
	child, ok := ReadOnlyVariant(tool)
	if !ok {
		t.Fatal("ReadOnlyVariant returned false")
	}
	childGot := resultText(run(t, child, map[string]any{"action": "read", "path": "areas/core/inline.md"}))
	if !strings.HasPrefix(childGot, want1) {
		t.Fatalf("child ReadOnlyVariant missing stale banner:\n%s", childGot)
	}

	// Two more commits touching pkg/a.go and pkg/b.go -> "3 commits".
	commit("update b", map[string]string{"pkg/b.go": "package pkg\n// v2\n"})
	commit("update a again", map[string]string{"pkg/a.go": "package pkg\n// v3\n"})

	got = resultText(run(t, tool, map[string]any{"action": "read", "path": "areas/core/inline.md"}))
	want3 := "[STALE: 3 commits since " + shortBase + " on pkg/a.go, pkg/b.go]\n\n"
	if !strings.HasPrefix(got, want3) {
		t.Fatalf("expected prefix %q, got:\n%s", want3, got)
	}

	// Sheet with "## Ficheros clave" fallback (no key_files in frontmatter).
	gotSec := resultText(run(t, tool, map[string]any{"action": "read", "path": "areas/core/section.md"}))
	if !strings.HasPrefix(gotSec, want3) {
		t.Fatalf("section key_files fallback failed, got:\n%s", gotSec)
	}

	// Paged read (offset > 0) must not prepend the banner again.
	paged := resultText(run(t, tool, map[string]any{"action": "read", "path": "areas/core/inline.md", "offset": 10}))
	if strings.Contains(paged, "[STALE:") {
		t.Fatalf("paged read prepended stale banner:\n%s", paged)
	}
}

func TestBookReadGitFreshnessGracefulDegradation(t *testing.T) {
	repo, commit := initGitRepo(t)
	commit("initial", map[string]string{"pkg/a.go": "package pkg\n"})

	bookDir := t.TempDir()
	writeSheet(t, bookDir, "areas/unknown-sha.md", "---\nverified_commit: deadbeef\nkey_files: [pkg/a.go]\n---\n\nBody.\n")
	writeSheet(t, bookDir, "areas/bad-ref.md", "---\nverified_commit: --all\nkey_files: [pkg/a.go]\n---\n\nBody.\n")
	writeSheet(t, bookDir, "areas/no-keys.md", "---\nverified_commit: deadbeef\n---\n\nBody.\n")

	// With real repo: unknown SHA, invalid ref, and missing key_files all return clean content without error.
	tool := NewTool(bookDir, false, WithRepoDir(repo))
	for _, p := range []string{"areas/unknown-sha.md", "areas/bad-ref.md", "areas/no-keys.md"} {
		res := run(t, tool, map[string]any{"action": "read", "path": p})
		if res.IsError {
			t.Fatalf("read %s returned error: %s", p, resultText(res))
		}
		if strings.Contains(resultText(res), "[STALE:") {
			t.Fatalf("read %s unexpectedly flagged stale: %s", p, resultText(res))
		}
	}

	// Non-git directory: must succeed silently with no banner.
	nonGit := t.TempDir()
	toolNonGit := NewTool(bookDir, false, WithRepoDir(nonGit))
	res := run(t, toolNonGit, map[string]any{"action": "read", "path": "areas/unknown-sha.md"})
	if res.IsError || strings.Contains(resultText(res), "[STALE:") {
		t.Fatalf("non-git repo read failed or flagged stale: isErr=%v text=%q", res.IsError, resultText(res))
	}
}

func TestCheckBookFreshnessSkipsArchive(t *testing.T) {
	repo, commit := initGitRepo(t)
	baseSHA := commit("initial", map[string]string{"pkg/a.go": "v1\n"})
	commit("change a", map[string]string{"pkg/a.go": "v2\n"})

	bookDir := t.TempDir()
	sheet := "---\nverified_commit: " + baseSHA[:8] + "\nkey_files:\n  - pkg/a.go\n---\n\n# A\n"
	writeSheet(t, bookDir, "areas/a.md", sheet)
	writeSheet(t, bookDir, "archivo/areas/old.md", sheet)

	stale := CheckBookFreshness(context.Background(), bookDir, repo)
	if len(stale) != 1 || stale[0].Path != "areas/a.md" || stale[0].Commits != 1 {
		t.Fatalf("CheckBookFreshness = %+v, want only areas/a.md", stale)
	}
}

// --- 3. Search coverage footer ---

func TestSearchCoverageFooter(t *testing.T) {
	dir := t.TempDir()
	writeSheet(t, dir, "areas/a.md", "# Alpha\n\nneedle\n")
	writeSheet(t, dir, "areas/huge.md", strings.Repeat("x", maxFileBytes+128))
	writeSheet(t, dir, "archivo/old1.md", "# Old 1\n\nhidden-archive-term\n")
	writeSheet(t, dir, "archivo/old2.md", "# Old 2\n\nother\n")
	writeSheet(t, dir, OwnerFile, "# Owner\n\nsecret owner pref\n")

	tool := NewTool(dir, true)

	// 1. Hits present + skipped oversized + skipped archive.
	got := resultText(run(t, tool, map[string]any{"action": "search", "query": "needle"}))
	if !strings.Contains(got, "Coverage: searched 2 files · 1 skipped (>64 KiB) · 2 archived (use include_archive=true)") {
		t.Fatalf("missing/wrong coverage footer on hit:\n%s", got)
	}

	// 2. Zero hits: coverage footer still warns that files were skipped!
	empty := resultText(run(t, tool, map[string]any{"action": "search", "query": "hidden-archive-term"}))
	if !strings.Contains(empty, "Nothing in the book matches") {
		t.Fatalf("expected 0 hits:\n%s", empty)
	}
	if !strings.Contains(empty, "1 skipped (>64 KiB)") || !strings.Contains(empty, "2 archived (use include_archive=true)") {
		t.Fatalf("0-hit search missing coverage footer:\n%s", empty)
	}

	// 3. include_archive=true searches archive and only reports the oversized file.
	withArch := resultText(run(t, tool, map[string]any{"action": "search", "query": "hidden-archive-term", "include_archive": true}))
	if !strings.Contains(withArch, "archivo/old1.md") {
		t.Fatalf("include_archive=true missed archived file:\n%s", withArch)
	}
	if !strings.Contains(withArch, "Coverage: searched 4 files · 1 skipped (>64 KiB)") || strings.Contains(withArch, "archived") {
		t.Fatalf("unexpected coverage footer with include_archive=true:\n%s", withArch)
	}

	// 4. Child ReadOnlyVariant must NOT count OWNER.md in Searched.
	child, _ := ReadOnlyVariant(tool)
	childGot := resultText(run(t, child, map[string]any{"action": "search", "query": "needle"}))
	if !strings.Contains(childGot, "Coverage: searched 1 file · 1 skipped (>64 KiB) · 2 archived (use include_archive=true)") {
		t.Fatalf("child coverage leaked OWNER.md:\n%s", childGot)
	}

	// 5. Clean book with nothing skipped omits the coverage footer.
	cleanDir := t.TempDir()
	writeSheet(t, cleanDir, "areas/a.md", "# Alpha\n\nneedle\n")
	cleanGot := resultText(run(t, NewTool(cleanDir, false), map[string]any{"action": "search", "query": "needle"}))
	if strings.Contains(cleanGot, "Coverage:") {
		t.Fatalf("clean search unexpectedly printed Coverage:\n%s", cleanGot)
	}
}

func TestBookReadGitFreshnessFromSubdirectory(t *testing.T) {
	repo, commit := initGitRepo(t)
	baseSHA := commit("initial", map[string]string{
		"pkg/a.go":          "package pkg\n// v1\n",
		"pkg/sub/deep/x.go": "package deep\n",
	})
	commit("update a", map[string]string{"pkg/a.go": "package pkg\n// v2\n"})

	bookDir := t.TempDir()
	writeSheet(t, bookDir, "areas/a.md", "---\nverified_commit: "+baseSHA[:8]+"\nkey_files: [pkg/a.go]\n---\n\n# A\n")

	// repoDir points inside a nested subdirectory; pathspec pkg/a.go must still
	// resolve relative to the repo root via --show-toplevel.
	subDir := filepath.Join(repo, "pkg", "sub", "deep")
	tool := NewTool(bookDir, false, WithRepoDir(subDir))
	got := resultText(run(t, tool, map[string]any{"action": "read", "path": "areas/a.md"}))
	want := "[STALE: 1 commit since " + baseSHA[:8] + " on pkg/a.go]\n\n"
	if !strings.HasPrefix(got, want) {
		t.Fatalf("subdirectory repoDir missed staleness, got:\n%s", got)
	}
}

func TestTwoWorktreesDoNotCrossRepoDir(t *testing.T) {
	// Two separate Git worktrees sharing the exact same bookDir (as two
	// concurrent sessions of the same codebase do).
	repoA, commitA := initGitRepo(t)
	baseSHA := commitA("initial", map[string]string{"pkg/a.go": "package pkg\n// v1\n"})

	// Add a second worktree on a new branch with an extra commit touching pkg/a.go.
	repoB := filepath.Join(t.TempDir(), "wt-b")
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_AUTHOR_NAME=test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test",
			"GIT_COMMITTER_EMAIL=test@example.com",
			"GIT_TERMINAL_PROMPT=0",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git(repoA, "worktree", "add", "-b", "feat-b", repoB)
	if err := os.WriteFile(filepath.Join(repoB, "pkg", "a.go"), []byte("package pkg\n// v2 on feat-b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(repoB, "add", "-A")
	git(repoB, "commit", "-q", "-m", "update a on feat-b")

	bookDir := t.TempDir()
	writeSheet(t, bookDir, "areas/a.md", "---\nverified_commit: "+baseSHA[:8]+"\nkey_files: [pkg/a.go]\n---\n\n# A\n")

	// Construct toolA first, then toolB for the SAME bookDir.
	toolA := NewTool(bookDir, true, WithRepoDir(repoA))
	toolB := NewTool(bookDir, true, WithRepoDir(repoB))
	childA, okA := ReadOnlyVariant(toolA)
	childB, okB := ReadOnlyVariant(toolB)
	if !okA || !okB {
		t.Fatalf("ReadOnlyVariant failed: okA=%v okB=%v", okA, okB)
	}

	// toolA and childA are at baseSHA -> must stay fresh even though toolB was
	// created afterwards for the same bookDir.
	if got := resultText(run(t, toolA, map[string]any{"action": "read", "path": "areas/a.md"})); strings.Contains(got, "[STALE:") {
		t.Fatalf("worktree A unexpectedly stale:\n%s", got)
	}
	if got := resultText(run(t, childA, map[string]any{"action": "read", "path": "areas/a.md"})); strings.Contains(got, "[STALE:") {
		t.Fatalf("child of worktree A unexpectedly stale (crossed repoDir):\n%s", got)
	}

	// toolB and childB are 1 commit ahead on pkg/a.go -> must report stale.
	wantB := "[STALE: 1 commit since " + baseSHA[:8] + " on pkg/a.go]\n\n"
	if got := resultText(run(t, toolB, map[string]any{"action": "read", "path": "areas/a.md"})); !strings.HasPrefix(got, wantB) {
		t.Fatalf("worktree B missing stale banner:\n%s", got)
	}
	if got := resultText(run(t, childB, map[string]any{"action": "read", "path": "areas/a.md"})); !strings.HasPrefix(got, wantB) {
		t.Fatalf("child of worktree B missing stale banner:\n%s", got)
	}
}

func TestFreshnessDoesNotCacheCancelledContext(t *testing.T) {
	repo, commit := initGitRepo(t)
	baseSHA := commit("initial", map[string]string{"pkg/a.go": "v1\n"})
	commit("update a", map[string]string{"pkg/a.go": "v2\n"})
	sheet := "---\nverified_commit: " + baseSHA[:8] + "\nkey_files: [pkg/a.go]\n---\n\n# A\n"

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, stale := CheckFreshness(cancelled, repo, sheet); stale {
		t.Fatal("cancelled context unexpectedly returned stale=true")
	}
	// A subsequent live check at the same HEAD must NOT see a poisoned negative cache entry.
	info, stale := CheckFreshness(context.Background(), repo, sheet)
	if !stale || info.Commits != 1 {
		t.Fatalf("live check after cancelled check = (%+v, %v), want stale=true commits=1", info, stale)
	}
}

func TestCleanRepoPathRejectsGitMagicPathspec(t *testing.T) {
	for _, bad := range []string{":!pkg/a.go", ":(top)pkg/a.go", ":(exclude)pkg/a.go", "-foo/bar.go", "../escape.go", "/abs/path.go"} {
		if got := cleanRepoPath(bad); got != "" {
			t.Errorf("cleanRepoPath(%q) = %q, want empty", bad, got)
		}
	}
}
