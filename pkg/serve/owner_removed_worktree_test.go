package serve

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	args = append([]string{"-C", dir, "-c", "user.email=t@t.t", "-c", "user.name=t"}, args...)
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func repoWithWorktree(t *testing.T) (repo, wt string) {
	t.Helper()
	repo = gitRepo(t, "repo")
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "init")
	wt = filepath.Join(filepath.Dir(repo), "wt")
	git(t, repo, "worktree", "add", "-q", "-b", "feature", wt)
	return repo, wt
}

// rosterEntry is a session as GET /api/sessions returns it.
func rosterEntry(t *testing.T, mgr *Manager, id string) SessionInfo {
	t.Helper()
	response := httptest.NewRecorder()
	NewServer(mgr).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/sessions", nil))
	var list []SessionInfo
	if err := json.Unmarshal(response.Body.Bytes(), &list); err != nil {
		t.Fatalf("GET /api/sessions = %d: %s", response.Code, response.Body.String())
	}
	for _, info := range list {
		if info.ID == id {
			return info
		}
	}
	t.Fatalf("session %s is not in the roster", id)
	return SessionInfo{}
}

func TestSessionKeepsItsOwnerAfterItsWorktreeIsRemoved(t *testing.T) {
	ctx := context.Background()
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	sessionDir := t.TempDir()
	repo, wt := repoWithWorktree(t)
	_, strangerWT := repoWithWorktree(t)
	mgr := newRestartableManager(t, ctx, sessionDir)
	own, ownerSess := ownerWithSession(t, mgr, repo, "Winerim")

	create := func(cwd, title string) *ManagedSession {
		t.Helper()
		sess, err := mgr.CreateSession(CreateOpts{CWD: cwd, Title: title, Origin: "owner"})
		if err != nil {
			t.Fatal(err)
		}
		return sess
	}
	live := create(wt, "live")
	saved := create(wt, "saved")
	detached := create(wt, "detached")
	stranger := create(strangerWT, "stranger")
	if _, err := mgr.SetOwnerDetached(detached.ID, true); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{saved.ID, detached.ID} {
		if err := mgr.CloseSession(id); err != nil {
			t.Fatal(err)
		}
	}
	git(t, repo, "worktree", "remove", "--force", wt)
	git(t, strangerWT, "worktree", "remove", "--force", strangerWT)

	check := func(m *Manager) {
		t.Helper()
		// Whatever was resolved while the directory existed is gone.
		m.invalidateOwnerRefs()
		for _, id := range []string{live.ID, saved.ID} {
			if info := rosterEntry(t, m, id); info.OwnerID != own.ID {
				t.Fatalf("session %s (%s): owner %q, want %q", id, info.State, info.OwnerID, own.ID)
			}
		}
		if info := rosterEntry(t, m, detached.ID); info.OwnerID != "" || info.DetachedOwnerID != own.ID {
			t.Fatalf("detached session: owner %q, detached %q", info.OwnerID, info.DetachedOwnerID)
		}
		if info := rosterEntry(t, m, stranger.ID); info.OwnerID != "" || info.DetachedOwnerID != "" {
			t.Fatalf("session of a project with no owner: owner %q, detached %q", info.OwnerID, info.DetachedOwnerID)
		}
	}
	check(mgr)

	for _, id := range []string{live.ID, saved.ID} {
		if res := runSessionsTool(t, ownerSess, map[string]any{"action": "read", "session_id": id}); res.IsError {
			t.Fatalf("read %s: %s", id, toolText(res))
		}
	}
	for _, id := range []string{detached.ID, stranger.ID} {
		if res := runSessionsTool(t, ownerSess, map[string]any{"action": "read", "session_id": id}); !res.IsError {
			t.Fatalf("read %s must be refused: %s", id, toolText(res))
		}
	}
	listed := toolText(runSessionsTool(t, ownerSess, map[string]any{"action": "list"}))
	if !strings.Contains(listed, live.ID) || strings.Contains(listed, stranger.ID+" [saved]") {
		t.Fatalf("owner list:\n%s", listed)
	}
	mentions := httptest.NewRecorder()
	NewServer(mgr).ServeHTTP(mentions, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/sessions/"+ownerSess.ID+"/mention-sessions", nil))
	if body := mentions.Body.String(); !strings.Contains(body, live.ID) || !strings.Contains(body, saved.ID) || strings.Contains(body, stranger.ID) {
		t.Fatalf("@ menu: %s", body)
	}
	if res := runSessionsTool(t, ownerSess, map[string]any{"action": "close", "session_id": live.ID}); res.IsError {
		t.Fatalf("close: %s", toolText(res))
	}
	check(mgr)

	ownerSessionID := ownerSess.ID
	if err := mgr.CloseSession(stranger.ID); err != nil {
		t.Fatal(err)
	}
	mgr.Shutdown()
	restarted := newRestartableManager(t, ctx, sessionDir)
	check(restarted)
	ownerSess, err := restarted.ResumeSession(ownerSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if res := runSessionsTool(t, ownerSess, map[string]any{"action": "read", "session_id": saved.ID}); res.IsError {
		t.Fatalf("read after restart: %s", toolText(res))
	}

	if key, _, _ := restarted.sessionProject(saved.ID); restarted.sessionProjectKey(key, wt) != own.CodebaseKey {
		t.Fatalf("task project of the session = %q", key)
	}
	task, err := restarted.tasks.Create(ctx, tasks.CreateInput{Title: "t", Place: tasks.PlaceBacklog, ProjectKey: own.CodebaseKey})
	if err != nil {
		t.Fatal(err)
	}
	patch := httptest.NewRecorder()
	body, _ := json.Marshal(map[string]any{"revision": task.Revision, "place": "agent", "assignee_session_id": saved.ID})
	NewServer(restarted).ServeHTTP(patch, patchRequest("http://127.0.0.1/api/tasks/"+itoa(task.ID), string(body)))
	if got, err := restarted.tasks.Get(ctx, task.ID); err != nil || got.ProjectKey != own.CodebaseKey {
		t.Fatalf("assigned task project = %q, want %q (%v, PATCH %d %s)", got.ProjectKey, own.CodebaseKey, err, patch.Code, patch.Body.String())
	}

	// Its directory is back as a plain folder, outside any repository: reopened,
	// it still has the project's book and reports to its owner.
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	resumed, err := restarted.ResumeSession(saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	check(restarted)
	if _, ok := resumed.infra.toolReg.Get("book"); !ok {
		t.Fatal("the resumed session lost the project book")
	}
	if resumed.ownerObserver == nil {
		t.Fatal("the resumed session does not report to its owner")
	}
}

// The key recorded in a session wins over its directory: another repository
// created later at the same path does not take the session over.
func TestSessionOwnerSurvivesAnotherRepositoryAtItsPath(t *testing.T) {
	mgr := newOwnerTestManager(t, context.Background())
	repo, wt := repoWithWorktree(t)
	own, ownerSess := ownerWithSession(t, mgr, repo, "Winerim")
	child, err := mgr.CreateSession(CreateOpts{CWD: wt})
	if err != nil {
		t.Fatal(err)
	}
	git(t, repo, "worktree", "remove", "--force", wt)
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, wt, "init", "-q")
	other, _ := ownerWithSession(t, mgr, wt, "Other")

	if info := rosterEntry(t, mgr, child.ID); info.OwnerID != own.ID {
		t.Fatalf("owner = %q, want %q (not %q)", info.OwnerID, own.ID, other.ID)
	}
	if res := runSessionsTool(t, ownerSess, map[string]any{"action": "read", "session_id": child.ID}); res.IsError {
		t.Fatalf("read: %s", toolText(res))
	}
}

// A session from before keys were recorded, whose directory is gone, names no
// project: nothing is guessed from where the directory used to be.
func TestSessionWithoutRecordedKeyAndDirectoryHasNoOwner(t *testing.T) {
	ctx := context.Background()
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	sessionDir := t.TempDir()
	repo, wt := repoWithWorktree(t)
	mgr := newRestartableManager(t, ctx, sessionDir)
	ownerWithSession(t, mgr, repo, "Winerim")

	store, err := session.NewFileStore(sessionDir, wt)
	if err != nil {
		t.Fatal(err)
	}
	old := store.Create()
	old.SetRuntimeMetadata("", wt, "", "")
	if err := store.Save(old); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "worktree", "remove", "--force", wt)

	if info := rosterEntry(t, mgr, old.ID); info.OwnerID != "" {
		t.Fatalf("owner = %q, want none", info.OwnerID)
	}
}

func patchRequest(url, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPatch, url, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Moa-Request", "1")
	return r
}

// A symlink counts as the directory it points to: an owner cannot start a
// session in another project through a link inside its own, and can start one
// in its own through a link from outside.
func TestSessionsNewFollowsSymlinks(t *testing.T) {
	mgr := newOwnerTestManager(t, context.Background())
	repo, other := gitRepo(t, "a"), gitRepo(t, "b")
	for _, dir := range []string{filepath.Join(repo, "sub"), filepath.Join(other, "sub")} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	intoOther := filepath.Join(repo, "link")
	intoRepo := filepath.Join(t.TempDir(), "outside")
	for link, target := range map[string]string{intoOther: filepath.Join(other, "sub"), intoRepo: filepath.Join(repo, "sub")} {
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	_, ownerSess := ownerWithSession(t, mgr, repo, "Winerim")
	newIn := func(cwd string) core.Result {
		return runSessionsTool(t, ownerSess, map[string]any{"action": "new", "cwd": cwd, "text": "hi", "task": "none"})
	}

	if res := newIn(intoOther); !res.IsError || !strings.Contains(toolText(res), "does not belong to this project") {
		t.Errorf("new through a link into another project: %s", toolText(res))
	}
	if res := newIn(intoRepo); res.IsError {
		t.Fatalf("new through a link into this project: %s", toolText(res))
	}
}
