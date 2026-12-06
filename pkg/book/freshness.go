package book

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// freshnessTimeout bounds a single Git freshness check so a slow filesystem
// or unreachable worktree can never stall book read or nightly dreaming.
var freshnessTimeout = 2 * time.Second

const (
	freshnessCacheLimit = 256
	maxBannerFiles      = 5
)

// StaleInfo describes how a book sheet has drifted behind the project's Git
// repository since its recorded verified_commit.
type StaleInfo struct {
	Path           string
	VerifiedCommit string
	Commits        int
	ChangedFiles   []string
}

// Banner formats the discrete one-line warning prepended to a stale sheet on
// book read.
func (s StaleInfo) Banner() string {
	commitWord := "commits"
	if s.Commits == 1 {
		commitWord = "commit"
	}
	short := s.VerifiedCommit
	if len(short) > 8 {
		short = short[:8]
	}
	return fmt.Sprintf("[STALE: %d %s since %s on %s]", s.Commits, commitWord, short, formatChangedFiles(s.ChangedFiles))
}

func formatChangedFiles(files []string) string {
	if len(files) == 0 {
		return "tracked files"
	}
	if len(files) <= maxBannerFiles {
		return strings.Join(files, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(files[:maxBannerFiles], ", "), len(files)-maxBannerFiles)
}

type freshnessCacheKey struct {
	repoDir        string
	head           string
	verifiedCommit string
	keyFiles       string
}

type freshnessCacheEntry struct {
	info  StaleInfo
	stale bool
}

var (
	freshnessMu    sync.RWMutex
	freshnessCache = map[freshnessCacheKey]freshnessCacheEntry{}
)

// CheckFreshness inspects a single sheet's frontmatter (verified_commit and
// key_files, falling back to the "Ficheros clave" / "Key files" body section)
// against repoDir. It returns (info, true) only when at least one commit
// between verified_commit and HEAD touched a tracked file. Any missing repo,
// unknown commit, timeout, or Git error returns (zero, false) silently.
func CheckFreshness(ctx context.Context, repoDir, sheetText string) (StaleInfo, bool) {
	if repoDir == "" {
		return StaleInfo{}, false
	}
	fm, body := parseFrontmatter(sheetText)
	if !isValidCommitRef(fm.VerifiedCommit) {
		return StaleInfo{}, false
	}
	keyFiles := extractKeyFiles(fm, body)
	if len(keyFiles) == 0 {
		return StaleInfo{}, false
	}
	resolved, head, ok := resolveGitRepo(ctx, repoDir)
	if !ok {
		return StaleInfo{}, false
	}
	return checkFreshnessAtHead(ctx, resolved, head, fm.VerifiedCommit, keyFiles)
}

// CheckBookFreshness scans bookDir (excluding archivo/) and returns every
// sheet whose tracked key files changed in repoDir after its verified_commit,
// sorted by book-relative path. Returns nil if repoDir is empty or not a Git
// repository.
func CheckBookFreshness(ctx context.Context, bookDir, repoDir string) []StaleInfo {
	if bookDir == "" || repoDir == "" {
		return nil
	}
	resolved, head, ok := resolveGitRepo(ctx, repoDir)
	if !ok {
		return nil
	}
	var stale []StaleInfo
	_ = walkBook(bookDir, func(rel, full string) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if strings.HasPrefix(rel, ArchiveDir) || ReservedFiles[rel] {
			return nil
		}
		data, err := os.ReadFile(full)
		if err != nil || len(data) > maxFileBytes {
			return nil
		}
		fm, body := parseFrontmatter(string(data))
		if !isValidCommitRef(fm.VerifiedCommit) {
			return nil
		}
		keyFiles := extractKeyFiles(fm, body)
		if len(keyFiles) == 0 {
			return nil
		}
		if info, isStale := checkFreshnessAtHead(ctx, resolved, head, fm.VerifiedCommit, keyFiles); isStale {
			info.Path = rel
			stale = append(stale, info)
		}
		return nil
	})
	sort.Slice(stale, func(i, j int) bool { return stale[i].Path < stale[j].Path })
	return stale
}

func checkFreshnessAtHead(ctx context.Context, repoDir, head, verifiedCommit string, keyFiles []string) (StaleInfo, bool) {
	if strings.HasPrefix(strings.ToLower(head), strings.ToLower(verifiedCommit)) {
		return StaleInfo{}, false
	}
	cacheKey := freshnessCacheKey{
		repoDir:        repoDir,
		head:           head,
		verifiedCommit: strings.ToLower(verifiedCommit),
		keyFiles:       strings.Join(keyFiles, "\x00"),
	}
	freshnessMu.RLock()
	if entry, ok := freshnessCache[cacheKey]; ok {
		freshnessMu.RUnlock()
		return entry.info, entry.stale
	}
	freshnessMu.RUnlock()

	args := make([]string, 0, 7+len(keyFiles))
	args = append(args, "-c", "core.quotepath=false", "log", "--format=COMMIT:%H", "--name-only", verifiedCommit+"..HEAD", "--")
	args = append(args, keyFiles...)
	out, ok, aborted := runGit(ctx, repoDir, args...)
	if !ok {
		if !aborted {
			storeFreshnessCache(cacheKey, freshnessCacheEntry{})
		}
		return StaleInfo{}, false
	}
	commits, changed := parseGitLogFiles(out)
	if commits == 0 {
		storeFreshnessCache(cacheKey, freshnessCacheEntry{})
		return StaleInfo{}, false
	}
	info := StaleInfo{
		VerifiedCommit: verifiedCommit,
		Commits:        commits,
		ChangedFiles:   changed,
	}
	storeFreshnessCache(cacheKey, freshnessCacheEntry{info: info, stale: true})
	return info, true
}

func storeFreshnessCache(key freshnessCacheKey, entry freshnessCacheEntry) {
	freshnessMu.Lock()
	if len(freshnessCache) >= freshnessCacheLimit {
		clear(freshnessCache)
	}
	freshnessCache[key] = entry
	freshnessMu.Unlock()
}

func parseGitLogFiles(raw string) (int, []string) {
	commits := 0
	seen := map[string]bool{}
	var files []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "COMMIT:") {
			commits++
			continue
		}
		if !seen[line] {
			seen[line] = true
			files = append(files, line)
		}
	}
	sort.Strings(files)
	return commits, files
}

func resolveGitRepo(ctx context.Context, repoDir string) (string, string, bool) {
	if head, ok := gitHead(ctx, repoDir); ok {
		// Resolve to the working tree root so repo-relative pathspecs work
		// even when repoDir is a subdirectory; bare repos fail --show-toplevel
		// and already interpret pathspecs from the repo root.
		if top, ok, _ := runGit(ctx, repoDir, "rev-parse", "--show-toplevel"); ok && top != "" {
			return top, head, true
		}
		return repoDir, head, true
	}
	// Bare-worktree layouts store the repository in a sibling .bare directory.
	bare := filepath.Join(repoDir, ".bare")
	if info, err := os.Stat(bare); err == nil && info.IsDir() {
		if head, ok := gitHead(ctx, bare); ok {
			return bare, head, true
		}
	}
	return "", "", false
}

func gitHead(ctx context.Context, dir string) (string, bool) {
	out, ok, _ := runGit(ctx, dir, "rev-parse", "--verify", "HEAD")
	if !ok || out == "" {
		return "", false
	}
	return out, true
}

func runGit(ctx context.Context, dir string, args ...string) (out string, ok bool, aborted bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return "", false, true
	}
	runCtx, cancel := context.WithTimeout(ctx, freshnessTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "git", args...)
	cmd.Dir = dir
	cmd.WaitDelay = 500 * time.Millisecond
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return "", false, ctx.Err() != nil || runCtx.Err() != nil
	}
	return strings.TrimSpace(stdout.String()), true, false
}

// isValidCommitRef accepts only hexadecimal commit hashes (4..40 chars) so
// arbitrary frontmatter text can never be passed as a Git flag or rev-spec.
func isValidCommitRef(s string) bool {
	if len(s) < 4 || len(s) > 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}
