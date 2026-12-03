//go:build linux

package serve

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

const promptCrashChildEnv = "MOA_TEST_PROMPT_CRASH_CHILD"

// savedTexts is every message text of the session as Load returns it.
func savedTexts(t *testing.T, dir, id string) string {
	t.Helper()
	var texts []string
	for _, e := range loadSaved(t, dir, id).Entries {
		if e.Type == session.EntryMessage {
			for _, c := range e.Message.Content {
				texts = append(texts, c.Text)
			}
		}
	}
	return strings.Join(texts, "|")
}

// killOnPrompt is a provider that answers until a request carries marker, and
// then kills its own process: the crash lands after the prompt was admitted
// and the provider called, before any reply or end-of-run save.
func killOnPrompt(marker string) mockHandler {
	return func(_ context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
		for _, m := range req.Messages {
			for _, c := range m.Content {
				if strings.Contains(c.Text, marker) {
					_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
					select {}
				}
			}
		}
		return pricedResponse("an answer")(context.Background(), req)
	}
}

// A prompt the user sent is on disk before the provider reads it: a crash
// while the model works keeps it (decisions/ttft-3a-3d, rendimiento-continuo).
func TestPromptSurvivesCrashAfterAdmission(t *testing.T) {
	const marker = "PROMPT-THAT-MUST-SURVIVE"
	if out := os.Getenv(promptCrashChildEnv); out != "" {
		promptCrashChild(t, out, marker)
		return
	}
	out := filepath.Join(t.TempDir(), "where")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPromptSurvivesCrashAfterAdmission$", "-test.count=1", "-test.timeout=50s")
	cmd.Env = append(os.Environ(), promptCrashChildEnv+"="+out)
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err == nil || !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("child did not die at the provider call: %v\n%s", err, output)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("child left no session: %v\n%s", err, output)
	}
	dir, id, _ := strings.Cut(string(raw), "\n")
	got := savedTexts(t, dir, id)
	if !strings.Contains(got, "first prompt") || !strings.Contains(got, "an answer") {
		t.Fatalf("the completed turn is missing after the crash: %q", got)
	}
	if !strings.Contains(got, marker) {
		t.Fatalf("the prompt the provider was reading is not on disk after the crash: %q", got)
	}
}

func promptCrashChild(t *testing.T, out, marker string) {
	ctx := context.Background()
	mgr := newTestManager(t, ctx, &mockProvider{handlers: []mockHandler{killOnPrompt(marker), killOnPrompt(marker)}})
	sess, err := mgr.CreateSession(CreateOpts{Title: "crash", Model: "haiku"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, []byte(sess.persister.store.Dir()+"\n"+sess.ID), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := mgr.Send(sess.ID, "first prompt", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	settleSaves(t, sess)
	if _, _, _, err := mgr.Send(sess.ID, marker, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Second)
	t.Fatal("the provider was never called with the prompt")
}

// The receipt before inference appends to the session's journal instead of
// rewriting the whole transcript (2-4 s on a large session).
func TestAdmissionAppendsInsteadOfRewriting(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var writesAtCall []int
	var w *transcriptWrites
	record := func(_ context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
		writesAtCall = append(writesAtCall, w.take())
		return pricedResponse("an answer")(ctx, req)
	}
	mgr := newTestManager(t, ctx, newMockProvider(pricedResponse("an answer"), record))
	sess, err := mgr.CreateSession(CreateOpts{Title: "append", Model: "haiku"})
	if err != nil {
		t.Fatal(err)
	}
	id := sess.ID
	dir := sess.persister.store.Dir()
	sendTurns(t, mgr, sess, 1)
	w = watchTranscriptWrites(t, dir, id)
	if _, _, _, err := mgr.Send(id, "second prompt", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	settleSaves(t, sess)
	if len(writesAtCall) != 1 || writesAtCall[0] != 0 {
		t.Fatalf("transcript rewrites before the provider call: %v, want [0]", writesAtCall)
	}
	if _, err := os.Stat(filepath.Join(dir, id+".wal.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("the journal outlived the end-of-run save: %v", err)
	}
	if got := savedTexts(t, dir, id); !strings.Contains(got, "second prompt") {
		t.Fatalf("saved transcript lacks the prompt: %q", got)
	}
}

func journalExists(dir, id string) bool {
	_, err := os.Stat(filepath.Join(dir, id+".wal.jsonl"))
	return err == nil
}

// A rename while a turn's prompt sits in the journal writes the file with the
// journaled entries and retires the journal (DISENO §12.2 W4).
func TestRenameWhileJournalOpenKeepsTheJournaledEntries(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mgr *Manager
	var id, dir string
	checks := make(chan string, 4)
	during := func(_ context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
		if !journalExists(dir, id) {
			checks <- "the prompt was not journaled before the provider call"
		}
		if _, err := mgr.SetTitle(id, "renamed"); err != nil {
			checks <- "rename: " + err.Error()
		}
		if journalExists(dir, id) {
			checks <- "the rename left the journal in place"
		}
		if got := savedTexts(t, dir, id); !strings.Contains(got, "second prompt") {
			checks <- "the rename wrote the file without the journaled prompt: " + got
		}
		return pricedResponse("second answer")(ctx, req)
	}
	mgr = newTestManager(t, ctx, newMockProvider(pricedResponse("an answer"), during))
	sess, err := mgr.CreateSession(CreateOpts{Title: "rename", Model: "haiku"})
	if err != nil {
		t.Fatal(err)
	}
	id, dir = sess.ID, sess.persister.store.Dir()
	sendTurns(t, mgr, sess, 1)
	if _, _, _, err := mgr.Send(id, "second prompt", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	settleSaves(t, sess)
	close(checks)
	for c := range checks {
		t.Error(c)
	}
	saved := loadSaved(t, dir, id)
	if saved.Title != "renamed" || len(saved.Entries) != 4 || journalExists(dir, id) {
		t.Fatalf("after the turn: %d entries titled %q, journal %v", len(saved.Entries), saved.Title, journalExists(dir, id))
	}
}

// A journal left by a crash is merged when the session reopens, and the first
// save writes it into the file and retires it, even with nothing else new
// (DISENO §12.2 W3).
func TestJournalLeftByACrashIsWrittenOnReopen(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr := newTestManager(t, ctx, newMockProvider(pricedResponse("an answer")))
	sess, err := mgr.CreateSession(CreateOpts{Title: "crashed", Model: "haiku"})
	if err != nil {
		t.Fatal(err)
	}
	id, dir := sess.ID, sess.persister.store.Dir()
	sendTurns(t, mgr, sess, 1)
	if err := mgr.CloseSession(id); err != nil {
		t.Fatal(err)
	}
	saved := loadSaved(t, dir, id)
	extra := core.WrapMessage(core.NewUserMessage("prompt of the crashed turn"))
	extra.EnsureMsgID()
	entry := session.Entry{ID: extra.MsgID, ParentID: saved.LeafID, Type: session.EntryMessage, Message: extra, Timestamp: time.Now()}
	store, err := session.NewFileStore(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AppendJournal(id, len(saved.Entries), saved.LeafID, []session.Entry{entry}, entry.ID); err != nil {
		t.Fatal(err)
	}

	resumed, err := mgr.ResumeSession(id)
	if err != nil {
		t.Fatal(err)
	}
	settleSaves(t, resumed)
	if err := mgr.CloseSession(id); err != nil {
		t.Fatal(err)
	}
	if journalExists(dir, id) {
		t.Fatal("the crashed turn's journal outlived reopening and closing the session")
	}
	if got := savedTexts(t, dir, id); !strings.Contains(got, "prompt of the crashed turn") {
		t.Fatalf("the file lacks the journaled prompt: %q", got)
	}
}

// A session cleared after its last save has no tail to journal: the receipt
// is a full save, and nothing stale is replayed.
func TestAdmissionAfterClearSavesTheSession(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr := newTestManager(t, ctx, newMockProvider(pricedResponse("an answer"), pricedResponse("after clear")))
	sess, err := mgr.CreateSession(CreateOpts{Title: "clear", Model: "haiku"})
	if err != nil {
		t.Fatal(err)
	}
	id, dir := sess.ID, sess.persister.store.Dir()
	sendTurns(t, mgr, sess, 1)
	if err := sess.runtime.Bus.Execute(bus.ClearSession{SessionID: id}); err != nil {
		t.Fatal(err)
	}
	if err := sess.runtime.CheckpointAcknowledged(ctx); err != nil {
		t.Fatal(err)
	}
	if journalExists(dir, id) {
		t.Fatal("a cleared tree was journaled")
	}
	if saved := loadSaved(t, dir, id); len(saved.Entries) != 0 {
		t.Fatalf("after clear the file holds %d entries", len(saved.Entries))
	}
}

// A crash leaves the turn's prompt in the journal. The next start folds every
// journal into its session file before serving anything, so the disk holds
// only what a binary without journals reads (rolling back after a crash needs
// one start and an orderly stop), and folding wakes or re-delivers nothing.
func TestStartupFoldsJournalsLeftByACrash(t *testing.T) {
	const marker = "PROMPT-FOLDED-AT-START"
	if out := os.Getenv(promptCrashChildEnv); out != "" {
		promptCrashChild(t, out, marker)
		return
	}
	out := filepath.Join(t.TempDir(), "where")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStartupFoldsJournalsLeftByACrash$", "-test.count=1", "-test.timeout=50s")
	cmd.Env = append(os.Environ(), promptCrashChildEnv+"="+out)
	if output, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("child did not crash:\n%s", output)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	dir, id, _ := strings.Cut(string(raw), "\n")
	if !journalExists(dir, id) {
		t.Fatal("fixture: the crash left no journal")
	}

	var calls atomic.Int32
	prov := newMockProvider()
	counting := &countingProvider{inner: prov, calls: &calls}
	moaCfg := core.MoaConfig{DisableSandbox: true, AutoTitleModel: "off", SessionBriefModel: "haiku"}
	mgr := NewManager(ctx, ManagerConfig{
		ProviderFactory: func(core.Model) (core.Provider, error) { return counting, nil },
		AuxiliaryModelResolver: func(spec string) (core.Model, bool, error) {
			return core.ResolveAuxiliaryModel(spec, func(string) bool { return true })
		},
		DefaultModel:   core.Model{ID: "claude-haiku-4-5-20251001", Provider: "anthropic"},
		WorkspaceRoot:  t.TempDir(),
		MoaCfg:         moaCfg,
		ConfigLoader:   isolatedTestConfigLoader(t, moaCfg),
		SessionBaseDir: filepath.Dir(dir),
		SchedulePath:   filepath.Join(t.TempDir(), "schedules.json"),
	})
	defer mgr.Shutdown()

	if journalExists(dir, id) {
		t.Fatal("the start left the crash's journal on disk")
	}
	// What a binary without journals reads: the session file alone.
	data, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var file session.Session
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, e := range file.Entries {
		for _, c := range e.Message.Content {
			texts = append(texts, c.Text)
		}
	}
	if got := strings.Join(texts, "|"); !strings.Contains(got, marker) {
		t.Fatalf("the session file lacks the journaled prompt: %q", got)
	}
	time.Sleep(time.Second)
	if n := calls.Load(); n != 0 {
		t.Fatalf("folding at start called the provider %d times", n)
	}
	if _, loaded := mgr.Get(id); loaded {
		t.Fatal("folding at start loaded the session")
	}
}

type countingProvider struct {
	inner core.Provider
	calls *atomic.Int32
}

func (p *countingProvider) Stream(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
	p.calls.Add(1)
	return p.inner.Stream(ctx, req)
}
