package serve

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/recall"
	"github.com/e-aleixandre/moa/pkg/session"
)

type recallEnv struct {
	mgr       *Manager
	svc       *recall.Service
	codebases string
}

func newRecallTestManager(t *testing.T, prov core.Provider) recallEnv {
	t.Helper()
	cfgDir := t.TempDir()
	t.Setenv("MOA_CONFIG_DIR", cfgDir)
	sessions := filepath.Join(cfgDir, "sessions")
	codebases := filepath.Join(cfgDir, "codebases")
	svc := recall.New(recall.Config{SessionsDir: sessions, CodebasesDir: codebases})
	moaCfg := core.MoaConfig{DisableSandbox: true, AutoTitleModel: "off", SessionBriefModel: "haiku"}
	mgr := NewManager(context.Background(), ManagerConfig{
		ProviderFactory: func(_ core.Model) (core.Provider, error) { return prov, nil },
		AuxiliaryModelResolver: func(spec string) (core.Model, bool, error) {
			return core.ResolveAuxiliaryModel(spec, func(string) bool { return true })
		},
		DefaultModel:   core.Model{ID: "claude-haiku-4-5-20251001", Provider: "anthropic"},
		WorkspaceRoot:  t.TempDir(),
		MoaCfg:         moaCfg,
		ConfigLoader:   isolatedTestConfigLoader(t, moaCfg),
		SessionBaseDir: sessions,
		SchedulePath:   filepath.Join(t.TempDir(), "schedules.json"),
		Recall:         svc,
	})
	t.Cleanup(func() {
		mgr.mu.RLock()
		ids := make([]string, 0, len(mgr.sessions))
		for id := range mgr.sessions {
			ids = append(ids, id)
		}
		mgr.mu.RUnlock()
		for _, id := range ids {
			_ = mgr.Delete(id)
		}
		mgr.Shutdown()
		svc.Close()
	})
	return recallEnv{mgr: mgr, svc: svc, codebases: codebases}
}

func gitRepo(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	canonical, err := core.CanonicalizePath(dir)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

func recallSendAndWait(t *testing.T, mgr *Manager, sess *ManagedSession, text string) {
	t.Helper()
	if _, _, _, err := mgr.Send(sess.ID, text, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 10*time.Second, "run idle", func() bool { return sessState(sess) == StateIdle })
	// The transcript is saved after the run ends, asynchronously; the index
	// reads the file, so wait for the text to be on disk.
	pollUntil(t, 10*time.Second, "transcript saved", func() bool {
		files, _ := filepath.Glob(filepath.Join(os.Getenv("MOA_CONFIG_DIR"), "sessions", "*", sess.ID+".json"))
		for _, f := range files {
			if b, err := os.ReadFile(f); err == nil && strings.Contains(string(b), text) {
				return true
			}
		}
		return false
	})
}

// A session finds what another session of its project said, through the
// model calling recall, and never what a session of another project said.
func TestRecallToolFindsSiblingSessionsButNotOtherProjects(t *testing.T) {
	result := make(chan string, 1)
	prov := &scriptedProvider{}
	prov.fn = func(req core.Request) <-chan core.AssistantEvent {
		last := lastMessage(req)
		text := ""
		if len(last.Content) > 0 {
			text = last.Content[0].Text
		}
		switch {
		case last.Role == "tool_result" && last.ToolName == "recall":
			select {
			case result <- text:
			default:
			}
			return simpleResponse("found it")
		case last.Role == "user" && strings.Contains(text, "what was the heron number"):
			return toolCallResponse("tc-r", "recall", map[string]any{"action": "search", "query": "heron number"})
		}
		return simpleResponse("ok")
	}
	env := newRecallTestManager(t, prov)
	a, b := gitRepo(t, "alpha"), gitRepo(t, "beta")
	sib, err := env.mgr.CreateSession(CreateOpts{CWD: a})
	if err != nil {
		t.Fatal(err)
	}
	other, err := env.mgr.CreateSession(CreateOpts{CWD: b})
	if err != nil {
		t.Fatal(err)
	}
	asker, err := env.mgr.CreateSession(CreateOpts{CWD: a})
	if err != nil {
		t.Fatal(err)
	}
	recallSendAndWait(t, env.mgr, sib, "note: the heron number is 41")
	recallSendAndWait(t, env.mgr, other, "note: the heron number is 99")
	if err := env.svc.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := env.mgr.Send(asker.ID, "what was the heron number?", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	var got string
	select {
	case got = <-result:
	case <-time.After(10 * time.Second):
		t.Fatal("the model never received the recall result")
	}
	if !strings.Contains(got, "heron number is 41") || !strings.Contains(got, "sess:"+sib.ID+"#") {
		t.Fatalf("recall did not find the sibling session:\n%s", got)
	}
	if strings.Contains(got, "heron number is 99") || strings.Contains(got, other.ID) {
		t.Fatalf("recall crossed projects:\n%s", got)
	}
}

func TestRecallToolIsOfferedToSessionsAndOwnersButNotChildren(t *testing.T) {
	env := newRecallTestManager(t, newMockProvider(simpleResponseHandler("hello")))
	repo := gitRepo(t, "gamma")
	info, err := env.mgr.CreateOwner(CreateOwnerOpts{Root: repo, Name: "Gamma"})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := env.mgr.CreateSession(CreateOpts{CWD: repo})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sess.infra.toolReg.Get("recall"); !ok {
		t.Fatal("an ordinary session has no recall tool")
	}
	ownerSess, ok := env.mgr.Get(info.SessionID)
	if !ok {
		t.Fatal("owner session missing")
	}
	ownerTool, ok := ownerSess.infra.toolReg.Get("recall")
	if !ok {
		t.Fatal("the owner has no recall tool")
	}
	// The server, not the model, says who is asking: only the owner's tool
	// sees the owner's own conversation.
	recallSendAndWait(t, env.mgr, ownerSess, "owner note")
	if err := env.svc.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	sessTool, _ := sess.infra.toolReg.Get("recall")
	list := func(tool core.Tool) string {
		res, err := tool.Execute(context.Background(), map[string]any{"action": "sessions"}, nil)
		if err != nil || len(res.Content) == 0 {
			t.Fatalf("sessions: %v %+v", err, res)
		}
		return res.Content[0].Text
	}
	if got := list(ownerTool); !strings.Contains(got, "sess:"+info.SessionID) {
		t.Fatalf("the owner's recall does not see its own conversation:\n%s", got)
	}
	if got := list(sessTool); strings.Contains(got, info.SessionID) {
		t.Fatalf("an ordinary session's recall sees the owner's conversation:\n%s", got)
	}
}

// I5: the index is not on the turn's path. With archive.sqlite locked by
// another connection, a turn completes as usual.
func TestRecallLockedIndexDoesNotDelayATurn(t *testing.T) {
	env := newRecallTestManager(t, newMockProvider(simpleResponseHandler("hello")))
	repo := gitRepo(t, "delta")
	sess, err := env.mgr.CreateSession(CreateOpts{CWD: repo})
	if err != nil {
		t.Fatal(err)
	}
	recallSendAndWait(t, env.mgr, sess, "seed the shard")
	if err := env.svc.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	shard := filepath.Join(env.codebases, core.CodebaseKey(repo), "archive.sqlite")
	if _, err := os.Stat(shard); err != nil {
		t.Fatalf("no shard: %v", err)
	}
	// Something new to index, so the indexer has to write.
	recallSendAndWait(t, env.mgr, sess, "pending for the index")
	unlock := lockShardExclusive(t, shard)
	defer unlock()
	// The indexer is stuck on the lock while the turn runs.
	syncDone := make(chan error, 1)
	go func() { syncDone <- env.svc.Sync(context.Background()) }()
	start := time.Now()
	recallSendAndWait(t, env.mgr, sess, "a turn while the index is locked")
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("a turn took %v with the index locked", d)
	}
	select {
	case err := <-syncDone:
		t.Fatalf("the indexer was not held by the lock (sync returned %v)", err)
	default:
	}
	unlock()
	<-syncDone
}

// lockShardExclusive holds the shard's write lock with a write pending: the
// indexer cannot write to it until unlock (readers still can, in WAL).
func lockShardExclusive(t *testing.T, path string) func() {
	t.Helper()
	u := url.URL{Scheme: "file", Path: path}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{`PRAGMA busy_timeout=10000`, `BEGIN IMMEDIATE`, `UPDATE meta SET value = value`} {
		if _, err := conn.ExecContext(t.Context(), stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_, _ = conn.ExecContext(t.Context(), `ROLLBACK`)
			_ = conn.Close()
			_ = db.Close()
		})
	}
}

// A session records its project when it is created, and keeps it through its
// saves: once its worktree is removed, the rest of the project still finds
// what it said. A directory outside any repository records nothing.
func TestRecallSessionKeepsItsProjectAfterItsWorktreeIsRemoved(t *testing.T) {
	env := newRecallTestManager(t, &scriptedProvider{fn: func(core.Request) <-chan core.AssistantEvent { return simpleResponse("ok") }})
	repo := gitRepo(t, "eta")
	git := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("commit", "-q", "--allow-empty", "-m", "init")
	wt := filepath.Join(t.TempDir(), "feature")
	git("worktree", "add", "-q", wt)
	wt, _ = core.CanonicalizePath(wt)

	worker, err := env.mgr.CreateSession(CreateOpts{CWD: wt})
	if err != nil {
		t.Fatal(err)
	}
	recallSendAndWait(t, env.mgr, worker, "note: the plover budget is 300")
	store, err := session.NewFileStore(filepath.Join(os.Getenv("MOA_CONFIG_DIR"), "sessions"), wt)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := store.LoadReadOnly(worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := session.CodebaseKeyIn(saved.Metadata), core.CodebaseKey(repo); got != want {
		t.Fatalf("recorded codebase key = %q, want %q", got, want)
	}

	plainDir := t.TempDir()
	plain, err := env.mgr.CreateSession(CreateOpts{CWD: plainDir})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := plain.infra.toolReg.Get("recall"); !ok {
		t.Fatal("a session outside a repository has no recall tool")
	}
	plainStore, _ := session.NewFileStore(filepath.Join(os.Getenv("MOA_CONFIG_DIR"), "sessions"), plainDir)
	recallSendAndWait(t, env.mgr, plain, "hello")
	if s, err := plainStore.LoadReadOnly(plain.ID); err != nil || session.CodebaseKeyIn(s.Metadata) != "" {
		t.Fatalf("a directory outside any repository recorded a key: %v %v", err, s.Metadata)
	}

	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	asker, err := env.mgr.CreateSession(CreateOpts{CWD: repo})
	if err != nil {
		t.Fatal(err)
	}
	tool, _ := asker.infra.toolReg.Get("recall")
	res, err := tool.Execute(context.Background(), map[string]any{"action": "search", "query": "plover budget"}, nil)
	if err != nil || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "sess:"+worker.ID+"#") {
		t.Fatalf("the removed worktree's session is not found: %v %+v", err, res)
	}
}

// Recall's project is the owner's CodebaseKey, also for a directory outside
// any repository with repositories inside it (iread). The owner finds the
// sessions it started there and the user's sessions there; it does not reach
// a repository below its root, which is another project. new refuses that
// repository, so an owner directs no session outside its own key.
func TestRecallProjectIsTheOwnersCodebaseKey(t *testing.T) {
	env := newRecallTestManager(t, &scriptedProvider{fn: func(core.Request) <-chan core.AssistantEvent { return simpleResponse("ok") }})
	parent := filepath.Join(t.TempDir(), "iread")
	if out, err := exec.Command("git", "init", "-q", filepath.Join(parent, "api")).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	parent, _ = core.CanonicalizePath(parent)
	api := filepath.Join(parent, "api")

	info, err := env.mgr.CreateOwner(CreateOwnerOpts{Root: parent, Name: "Iread"})
	if err != nil {
		t.Fatal(err)
	}
	ownerSess, ok := env.mgr.Get(info.SessionID)
	if !ok {
		t.Fatal("owner session missing")
	}
	if got, want := info.CodebaseKey, codebaseKeyOf(parent); got != want {
		t.Fatalf("owner key %s, directory key %s", got, want)
	}
	if key, ok := env.svc.Project("", parent); !ok || key != info.CodebaseKey {
		t.Fatalf("recall's project for the owner's root = %s %v, owner's key %s", key, ok, info.CodebaseKey)
	}

	if res := runSessionsTool(t, ownerSess, map[string]any{"action": "new", "cwd": api, "text": "work in api", "task": "none"}); !res.IsError {
		t.Fatal("the owner started a session in a repository below its root")
	}
	res := runSessionsTool(t, ownerSess, map[string]any{"action": "new", "cwd": parent, "text": "note: the ibis plan is ready", "task": "none"})
	if res.IsError {
		t.Fatalf("new: %s", res.Content[0].Text)
	}
	user, err := env.mgr.CreateSession(CreateOpts{CWD: parent})
	if err != nil {
		t.Fatal(err)
	}
	recallSendAndWait(t, env.mgr, user, "note: the ibis budget is 20")
	inAPI, err := env.mgr.CreateSession(CreateOpts{CWD: api})
	if err != nil {
		t.Fatal(err)
	}
	recallSendAndWait(t, env.mgr, inAPI, "note: the ibis endpoint is v3")
	pollUntil(t, 10*time.Second, "owner-started session saved", func() bool {
		files, _ := filepath.Glob(filepath.Join(os.Getenv("MOA_CONFIG_DIR"), "sessions", "*", "*.json"))
		for _, f := range files {
			if b, err := os.ReadFile(f); err == nil && strings.Contains(string(b), "the ibis plan is ready") {
				return true
			}
		}
		return false
	})
	if err := env.svc.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	tool, _ := ownerSess.infra.toolReg.Get("recall")
	out, err := tool.Execute(context.Background(), map[string]any{"action": "search", "query": "ibis"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := out.Content[0].Text
	if !strings.Contains(got, "ibis plan is ready") || !strings.Contains(got, "ibis budget is 20") {
		t.Fatalf("the owner does not find its project's sessions:\n%s", got)
	}
	if strings.Contains(got, "ibis endpoint") || strings.Contains(got, inAPI.ID) {
		t.Fatalf("the owner reaches a repository below its root:\n%s", got)
	}
}

// A session from before keys were recorded gets its repository's key when it
// is opened again, so a full rebuild of the index after its worktree is
// removed still files it in its project (review P3-c).
func TestRecallResumedOldSessionRecordsItsKey(t *testing.T) {
	env := newRecallTestManager(t, &scriptedProvider{fn: func(core.Request) <-chan core.AssistantEvent { return simpleResponse("ok") }})
	repo := gitRepo(t, "theta")
	git := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("commit", "-q", "--allow-empty", "-m", "init")
	wt := filepath.Join(t.TempDir(), "theta-app")
	git("worktree", "add", "-q", wt)
	wt, _ = core.CanonicalizePath(wt)

	// Written as an older moa did: no codebase_key.
	sessionsDir := filepath.Join(os.Getenv("MOA_CONFIG_DIR"), "sessions")
	store, err := session.NewFileStore(sessionsDir, wt)
	if err != nil {
		t.Fatal(err)
	}
	old := store.Create()
	old.SetRuntimeMetadata("claude-haiku-4-5-20251001", wt, "yolo", "low")
	if err := store.Save(old); err != nil {
		t.Fatal(err)
	}
	sess, err := env.mgr.ResumeSession(old.ID)
	if err != nil {
		t.Fatal(err)
	}
	recallSendAndWait(t, env.mgr, sess, "note: the heron app ships in may")
	saved, err := store.LoadReadOnly(old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := session.CodebaseKeyIn(saved.Metadata), core.CodebaseKey(repo); got != want {
		t.Fatalf("recorded key after resume = %q, want %q", got, want)
	}

	// Worktree gone, index rebuilt from nothing.
	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}
	env.svc.Close()
	if err := os.RemoveAll(env.codebases); err != nil {
		t.Fatal(err)
	}
	fresh := recall.New(recall.Config{SessionsDir: sessionsDir, CodebasesDir: env.codebases})
	t.Cleanup(fresh.Close)
	if err := fresh.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	res, err := fresh.Tool(recall.Caller{SessionID: "someone-else", CodebaseKey: core.CodebaseKey(repo)}).
		Execute(context.Background(), map[string]any{"action": "search", "query": "heron app"}, nil)
	if err != nil || !strings.Contains(res.Content[0].Text, "sess:"+old.ID+"#") {
		t.Fatalf("the resumed session is lost after a rebuild: %v %+v", err, res)
	}
}
