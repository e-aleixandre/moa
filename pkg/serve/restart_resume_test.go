package serve

// Waking what a moa restart cut (decisions/reanudar-tras-reinicio.md). Each
// test runs one Manager, cuts sessions in the middle of a turn, and starts a
// second Manager over the same directories, as a deploy or a crash would.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

// restartProvider runs a long bash for a prompt starting with LONG, blocks the
// model for one starting with BLOCK and answers "ok" to anything else.
// longAfterNote makes the run a restart wakes run a long bash as well, so a
// second restart cuts it again.
type restartProvider struct {
	longAfterNote bool
	mu            sync.Mutex
	notes         []restartNoteSeen
	reports       []restartNoteSeen
}

type restartNoteSeen struct {
	at   time.Time
	text string
	// noBackup: the request could not be paid with the backup API key.
	noBackup bool
}

func (p *restartProvider) Stream(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
	if isTestAutoTitleRequest(req) {
		return simpleResponse("title"), nil
	}
	role, text := lastPrompt(req)
	if role == "user" && strings.HasPrefix(text, "Report") {
		p.mu.Lock()
		p.reports = append(p.reports, restartNoteSeen{at: time.Now(), text: text, noBackup: core.APIBackupExcluded(ctx)})
		p.mu.Unlock()
	}
	if role == "user" && strings.HasPrefix(text, "FAIL") {
		return nil, errors.New("provider exploded")
	}
	if role == "user" && (strings.HasPrefix(text, "moa restarted") || strings.HasPrefix(text, "moa stopped")) {
		p.mu.Lock()
		p.notes = append(p.notes, restartNoteSeen{at: time.Now(), text: text, noBackup: core.APIBackupExcluded(ctx)})
		p.mu.Unlock()
		if p.longAfterNote {
			return toolCallHandlerFor(core.NewMsgID(), "bash", map[string]any{"command": "sleep 30"})(ctx, req)
		}
	}
	if role == "user" && strings.HasPrefix(text, "LONG") {
		return toolCallHandlerFor(core.NewMsgID(), "bash", map[string]any{"command": "sleep 30"})(ctx, req)
	}
	if role == "user" && strings.HasPrefix(text, "BLOCK") {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return simpleResponse("ok"), nil
}

// lastPrompt is lastText past the For you snapshot the loop may append after
// the prompt.
func lastPrompt(req core.Request) (string, string) {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		role, text := lastText(core.Request{Messages: req.Messages[i : i+1]})
		if role == "user" && strings.HasPrefix(text, "<foryou_snapshot>") {
			continue
		}
		return role, text
	}
	return "", ""
}

func (p *restartProvider) noteTimes() []time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]time.Time, 0, len(p.notes))
	for _, n := range p.notes {
		out = append(out, n.at)
	}
	return out
}

// restartEnv is what survives a restart: the directories and the provider.
type restartEnv struct {
	t        *testing.T
	sessions string
	root     string
	schedule string
	cfg      core.MoaConfig
	prov     *restartProvider
}

func newRestartEnv(t *testing.T) *restartEnv {
	t.Helper()
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	shortenRestartWake(t, 0, 300*time.Millisecond)
	return &restartEnv{
		t:        t,
		sessions: t.TempDir(),
		root:     t.TempDir(),
		schedule: t.TempDir() + "/schedules.json",
		cfg:      core.MoaConfig{DisableSandbox: true, AutoTitleModel: "off", SessionBriefModel: "off"},
		prov:     &restartProvider{},
	}
}

func shortenRestartWake(t *testing.T, delay, interval time.Duration) {
	t.Helper()
	origDelay, origInterval := restartWakeDelay, restartWakeInterval
	restartWakeDelay, restartWakeInterval = delay, interval
	t.Cleanup(func() { restartWakeDelay, restartWakeInterval = origDelay, origInterval })
}

// running is one moa process: its manager and the context a signal cancels.
type running struct {
	m      *Manager
	cancel context.CancelFunc
	once   sync.Once
	// shutdown runs once: a second Manager.Shutdown is not supported.
	shutdown func()
}

func (e *restartEnv) start() *running {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	m := NewManager(ctx, ManagerConfig{
		ProviderFactory: func(core.Model) (core.Provider, error) { return e.prov, nil },
		DefaultModel:    core.Model{ID: "test", Provider: "mock"},
		WorkspaceRoot:   e.root,
		MoaCfg:          e.cfg,
		ConfigLoader:    isolatedTestConfigLoader(e.t, e.cfg),
		SessionBaseDir:  e.sessions,
		SchedulePath:    e.schedule,
	})
	r := &running{m: m, cancel: cancel}
	r.shutdown = func() { r.once.Do(func() { cancel(); m.Shutdown() }) }
	e.t.Cleanup(r.shutdown)
	return r
}

// stop is an orderly restart: SIGTERM cancels the root context, then the
// server shuts the manager down.
func (r *running) stop() { r.shutdown() }

// crash simulates the process dying: the ledger is no longer written and
// nothing is shut down. What the old manager still does in memory cannot
// reach the ledger the next process reads.
func (r *running) crash() {
	r.m.restart.abandon()
}

func (e *restartEnv) loose(r *running, title string) *ManagedSession {
	e.t.Helper()
	s, err := r.m.CreateSession(CreateOpts{CWD: e.root, Title: title})
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

// saved runs one quick turn so the session exists on disk before a crash.
func saveFirstTurn(t *testing.T, r *running, s *ManagedSession) {
	t.Helper()
	if _, _, _, err := r.m.Send(s.ID, "hi", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "first turn saved", func() bool {
		return sessState(s) == StateIdle && len(s.History()) >= 2
	})
	if err := s.runtime.Flush(); err != nil {
		t.Fatal(err)
	}
}

// runLong starts a turn that is inside `bash sleep 30` when it returns.
func runLong(t *testing.T, r *running, s *ManagedSession) {
	t.Helper()
	if _, _, _, err := r.m.Send(s.ID, "LONG work", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	waitBashRunning(t, s)
}

func waitBashRunning(t *testing.T, s *ManagedSession) {
	t.Helper()
	pollUntil(t, 10*time.Second, "bash running in "+s.ID, func() bool {
		_, tools, _ := s.runtime.Context().SnapshotInFlightWithCut()
		for _, tc := range tools {
			if tc.ToolName == "bash" && tc.Phase == bus.LiveToolPhaseRunning {
				return true
			}
		}
		return false
	})
}

// restartNote is the wake-up note a session got in this process, if any.
func restartNote(m *Manager, id string) (string, bool) {
	s, ok := m.Get(id)
	if !ok {
		return "", false
	}
	for _, msg := range s.History() {
		if msg.Role == "user" && msg.Custom != nil && msg.Custom["source"] == "restart" {
			return assistantText(msg), true
		}
	}
	return "", false
}

func waitRestartNote(t *testing.T, m *Manager, id string) string {
	t.Helper()
	var note string
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var ok bool
		if note, ok = restartNote(m, id); ok {
			return note
		}
		time.Sleep(10 * time.Millisecond)
	}
	news, _ := m.listNews(context.Background())
	ledger, _ := os.ReadFile(restartLedgerPath(m.sessionBaseDir))
	t.Fatalf("no restart note in %s; news=%+v ledger=%s", id, news, ledger)
	return ""
}

// restartNews is the restart's single news item, which names id's session
// among the rest; it is filed under no session.
func restartNews(t *testing.T, m *Manager, id string) (NewsItem, bool) {
	t.Helper()
	list, err := m.listNews(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range list {
		if strings.HasPrefix(n.Key, "restart/") {
			return n, true
		}
	}
	return NewsItem{}, false
}

func waitRestartNews(t *testing.T, m *Manager, id string) NewsItem {
	t.Helper()
	var item NewsItem
	pollUntil(t, 10*time.Second, "restart news for "+id, func() bool {
		var ok bool
		item, ok = restartNews(t, m, id)
		return ok
	})
	return item
}

func assertNotWoken(t *testing.T, m *Manager, id string, window time.Duration) {
	t.Helper()
	if !f1Stable(window, func() bool { _, ok := restartNote(m, id); return !ok }) {
		note, _ := restartNote(m, id)
		t.Fatalf("session %s was woken:\n%s", id, note)
	}
}

// T1: a loose session cut inside a bash call wakes with a note that names the
// call, warns about its effects and carries the queued message.
func TestRestartWakesLooseSessionWithNote(t *testing.T) {
	e := newRestartEnv(t)
	r := e.start()
	s := e.loose(r, "loose")
	runLong(t, r, s)
	if _, _, _, err := r.m.Send(s.ID, "y luego mira X", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "message queued", func() bool {
		return len(s.runtime.Context().Agent.PendingSteers()) == 1
	})
	r.stop()

	r2 := e.start()
	note := waitRestartNote(t, r2.m, s.ID)
	for _, want := range []string{"sleep 30", "may or may not have had effects", "y luego mira X"} {
		if !strings.Contains(note, want) {
			t.Fatalf("note lacks %q:\n%s", want, note)
		}
	}
}

// T1b: the run a restart cuts says so, not that the user stopped it.
func TestRestartMarkerSaysMoaRestarted(t *testing.T) {
	e := newRestartEnv(t)
	r := e.start()
	s := e.loose(r, "blocked")
	if _, _, _, err := r.m.Send(s.ID, "BLOCK until stopped", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "run in the model", func() bool { return sessState(s) != StateIdle })
	time.Sleep(100 * time.Millisecond)
	r.stop()

	saved, _, err := session.FindSession(e.sessions, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	var markers []string
	for _, entry := range saved.Entries {
		if entry.Message.Role == "assistant" {
			markers = append(markers, assistantText(entry.Message))
		}
	}
	joined := strings.Join(markers, "\n")
	if !strings.Contains(joined, "(interrupted: moa restarted)") || strings.Contains(joined, "interrupted by user") {
		t.Fatalf("restart marker = %q", joined)
	}
}

// T2: an owner whose two children and own conversation were cut gets one
// notice naming all of them; the children stay asleep.
func TestRestartTellsOwnerOnceAndLeavesChildrenAsleep(t *testing.T) {
	shortReportWindow(t, 50*time.Millisecond)
	e := newRestartEnv(t)
	r := e.start()
	info, own := ownerWithSession(t, r.m, e.root, "Winerim")
	a := ownerChild(t, r.m, e.root, "child A")
	b := ownerChild(t, r.m, e.root, "child B")
	runLong(t, r, a)
	runLong(t, r, b)
	runLong(t, r, own)
	r.stop()
	for _, rep := range outbox(t, r.m, info.CodebaseKey) {
		if rep.InterruptedByRestart {
			t.Fatalf("per-child restart report still written: %+v", rep)
		}
	}

	r2 := e.start()
	var ownerSess *ManagedSession
	pollUntil(t, 10*time.Second, "owner woken", func() bool {
		var ok bool
		ownerSess, ok = r2.m.Get(info.SessionID)
		return ok && len(ownerReportText(ownerSess)) > 0
	})
	time.Sleep(time.Second)
	got := ownerReportText(ownerSess)
	if len(got) != 1 {
		t.Fatalf("owner got %d report messages, want one:\n%s", len(got), strings.Join(got, "\n---\n"))
	}
	text := got[0]
	for _, want := range []string{a.ID, b.ID, "child A", "child B", "sleep 30", "your own conversation"} {
		if !strings.Contains(text, want) {
			t.Fatalf("owner notice lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "interrupted by a moa restart") {
		t.Fatalf("owner notice repeats the per-child restart line:\n%s", text)
	}
	for _, child := range []string{a.ID, b.ID} {
		assertNotWoken(t, r2.m, child, 200*time.Millisecond)
	}
}

// T3: five loose sessions wake two at a time.
func TestRestartWakesTwoAtATime(t *testing.T) {
	e := newRestartEnv(t)
	interval := 600 * time.Millisecond
	shortenRestartWake(t, 0, interval)
	r := e.start()
	var ids []string
	for i := 0; i < 5; i++ {
		s := e.loose(r, "loose")
		runLong(t, r, s)
		ids = append(ids, s.ID)
	}
	r.stop()

	r2 := e.start()
	for _, id := range ids {
		waitRestartNote(t, r2.m, id)
	}
	pollUntil(t, 5*time.Second, "five notes at the provider", func() bool { return len(e.prov.noteTimes()) >= 5 })
	times := e.prov.noteTimes()
	min := interval * 8 / 10
	if times[1].Sub(times[0]) >= min || times[2].Sub(times[0]) < min || times[4].Sub(times[2]) < min {
		t.Fatalf("wakes not paced two at a time (interval %s): %v", interval, relTimes(times))
	}
}

func relTimes(times []time.Time) []time.Duration {
	out := make([]time.Duration, 0, len(times))
	for _, at := range times {
		out = append(out, at.Sub(times[0]))
	}
	return out
}

// T4: a turn paid with the backup API key is not repeated on its own; the
// user is told in For you.
func TestRestartDoesNotWakeAPIKeyTurn(t *testing.T) {
	e := newRestartEnv(t)
	r := e.start()
	s := e.loose(r, "paid")
	runLong(t, r, s)
	s.runtime.Bus.Publish(bus.ProviderExecutionChanged{SessionID: s.ID, RunGen: s.runtime.Context().RunGenAtomic.Load(),
		State: core.ProviderExecution{Phase: "working", Source: &core.ProviderSource{Kind: "api_backup"}}})
	time.Sleep(100 * time.Millisecond)
	r.stop()

	r2 := e.start()
	item := waitRestartNews(t, r2.m, s.ID)
	if !strings.Contains(item.Title+item.Body, "API key") {
		t.Fatalf("news does not say why: %+v", item)
	}
	assertNotWoken(t, r2.m, s.ID, 500*time.Millisecond)
}

// T5: a session a restart cut twice in a row is left stopped, and the user is
// told.
func TestRestartDoesNotWakeSessionCutTwice(t *testing.T) {
	e := newRestartEnv(t)
	e.prov.longAfterNote = true
	r := e.start()
	s := e.loose(r, "twice")
	runLong(t, r, s)
	r.stop()

	r2 := e.start()
	waitRestartNote(t, r2.m, s.ID)
	s2, _ := r2.m.Get(s.ID)
	waitBashRunning(t, s2)
	r2.stop()

	r3 := e.start()
	item := waitRestartNews(t, r3.m, s.ID)
	if !strings.Contains(item.Title+item.Body, "twice") {
		t.Fatalf("news does not say why: %+v", item)
	}
	assertNotWoken(t, r3.m, s.ID, 500*time.Millisecond)
}

// T6: after two crashes in a row nothing is woken.
func TestRestartSafeModeAfterTwoCrashes(t *testing.T) {
	e := newRestartEnv(t)
	r := e.start()
	s := e.loose(r, "first")
	saveFirstTurn(t, r, s)
	runLong(t, r, s)
	r.crash()

	r2 := e.start()
	waitRestartNote(t, r2.m, s.ID)
	fresh := e.loose(r2, "second")
	saveFirstTurn(t, r2, fresh)
	runLong(t, r2, fresh)
	r2.crash()

	r3 := e.start()
	item := waitRestartNews(t, r3.m, fresh.ID)
	if !strings.Contains(item.Title+item.Body, "crash") {
		t.Fatalf("news does not say why: %+v", item)
	}
	assertNotWoken(t, r3.m, fresh.ID, 500*time.Millisecond)
}

// T7: after a crash the session wakes, told its last turn may be lost.
func TestRestartAfterCrashWakesWithUnsavedWarning(t *testing.T) {
	e := newRestartEnv(t)
	r := e.start()
	s := e.loose(r, "crashed")
	saveFirstTurn(t, r, s)
	runLong(t, r, s)
	r.crash()

	r2 := e.start()
	note := waitRestartNote(t, r2.m, s.ID)
	if !strings.Contains(note, "may not have been saved") {
		t.Fatalf("crash note lacks the warning:\n%s", note)
	}
}

// T8: with resume_after_restart off nothing wakes (today's behaviour).
func TestRestartResumeCanBeTurnedOff(t *testing.T) {
	e := newRestartEnv(t)
	if err := json.Unmarshal([]byte(`{"disable_sandbox": true, "auto_title_model": "off", "session_brief_model": "off", "resume_after_restart": false}`), &e.cfg); err != nil {
		t.Fatal(err)
	}
	if e.cfg.ResumeAfterRestart == nil || *e.cfg.ResumeAfterRestart {
		t.Fatal("resume_after_restart not parsed")
	}
	r := e.start()
	s := e.loose(r, "off")
	runLong(t, r, s)
	r.stop()

	r2 := e.start()
	assertNotWoken(t, r2.m, s.ID, time.Second)
	if _, ok := restartNews(t, r2.m, s.ID); ok {
		t.Fatal("news published with the switch off")
	}
}

// T9 (guard): a session the user stopped is not woken by a later restart.
func TestRestartDoesNotWakeStoppedSession(t *testing.T) {
	e := newRestartEnv(t)
	r := e.start()
	s := e.loose(r, "stopped")
	runLong(t, r, s)
	if err := r.m.Cancel(s.ID); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 15*time.Second, "stopped", func() bool { return sessState(s) == StateIdle })
	r.stop()

	r2 := e.start()
	assertNotWoken(t, r2.m, s.ID, time.Second)
}
