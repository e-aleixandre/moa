package serve

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/recall"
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
	// Only the lock holder may have the file open, or it cannot lock it.
	env.svc.Close()
	unlock := lockShardExclusive(t, shard)
	defer unlock()
	start := time.Now()
	recallSendAndWait(t, env.mgr, sess, "a turn while the index is locked")
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("a turn took %v with the index locked", d)
	}
}

// lockShardExclusive holds the shard in exclusive locking mode with a write
// pending: no other connection can read or write it until unlock.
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
	for _, stmt := range []string{`PRAGMA locking_mode=EXCLUSIVE`, `BEGIN EXCLUSIVE`, `UPDATE meta SET value = value`} {
		if _, err := conn.ExecContext(t.Context(), stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	return func() {
		_, _ = conn.ExecContext(t.Context(), `ROLLBACK`)
		_ = conn.Close()
		_ = db.Close()
	}
}
