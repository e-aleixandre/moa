package serve

// What the adversarial review of PR #200 found in waking after a restart
// (tmp/reanudar/REVIEW-200.md): each test fails on the code it reviewed.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/owner"
)

func setResumeAfterRestart(e *restartEnv, on bool) {
	v := on
	e.cfg.ResumeAfterRestart = &v
}

func markAPIKey(t *testing.T, s *ManagedSession) {
	t.Helper()
	s.runtime.Bus.Publish(bus.ProviderExecutionChanged{SessionID: s.ID, RunGen: s.runtime.Context().RunGenAtomic.Load(),
		State: core.ProviderExecution{Phase: "working", Source: &core.ProviderSource{Kind: "api_backup"}}})
	time.Sleep(100 * time.Millisecond)
}

// noRestartNote fails if the session gets a wake note: it waits for this
// process's wake to be over, then gives a note already sent time to land.
func noRestartNote(t *testing.T, m *Manager, id string) {
	t.Helper()
	waitRestartWakeDone(t, m)
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		if note, ok := restartNote(m, id); ok {
			t.Fatalf("session %s was woken:\n%s", id, note)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// waitRestartWakeDone waits for the wake goroutine, if this process has one.
func waitRestartWakeDone(t *testing.T, m *Manager) {
	t.Helper()
	l := m.restart
	if l == nil {
		return
	}
	l.mu.Lock()
	done := l.wakeDone
	l.mu.Unlock()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("the restart wake did not finish")
	}
}

// restartNewsItems is every restart news item For you holds.
func restartNewsItems(t *testing.T, m *Manager) []NewsItem {
	t.Helper()
	list, err := m.listNews(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []NewsItem
	for _, n := range list {
		if strings.HasPrefix(n.Key, "restart/") {
			out = append(out, n)
		}
	}
	return out
}

// ownerNoticeRan reports whether the owner answered its restart notice: an
// assistant message after it.
func ownerNoticeRan(sess *ManagedSession) bool {
	seen := false
	for _, msg := range sess.History() {
		if msg.Role == "user" && msg.Custom != nil && msg.Custom["source"] == reportSource {
			seen = true
			continue
		}
		if seen && msg.Role == "assistant" {
			return true
		}
	}
	return false
}

// P1-1 (R8): a session whose last turn ended in an error is at rest; a
// restart does not cut it, so nothing wakes it.
func TestRestartErroredSessionIsNotWoken(t *testing.T) {
	e := newRestartEnv(t)
	r := e.start()
	s := e.loose(r, "errored")
	if _, _, _, err := r.m.Send(s.ID, "FAIL please", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "error state", func() bool { return sessState(s) == StateError })
	time.Sleep(300 * time.Millisecond)
	r.stop()

	r2 := e.start()
	noRestartNote(t, r2.m, s.ID)
}

// P1-2 (R4): the owner is told that a child's cut turn was paid with the API
// key, and not to resume it on its own.
func TestRestartOwnerToldChildPaidWithAPIKey(t *testing.T) {
	shortReportWindow(t, 50*time.Millisecond)
	e := newRestartEnv(t)
	r := e.start()
	info, _ := ownerWithSession(t, r.m, e.root, "Winerim")
	a := ownerChild(t, r.m, e.root, "child A")
	runLong(t, r, a)
	markAPIKey(t, a)
	r.stop()

	r2 := e.start()
	var text string
	pollUntil(t, 10*time.Second, "owner told", func() bool {
		o, ok := r2.m.Get(info.SessionID)
		if !ok {
			return false
		}
		if got := ownerReportText(o); len(got) > 0 {
			text = got[0]
			return true
		}
		return false
	})
	lower := strings.ToLower(text)
	if !strings.Contains(lower, "api key") || !strings.Contains(lower, "do not resume it") {
		t.Fatalf("owner notice does not warn about child %s paid with the API key:\n%s", a.ID, text)
	}
}

// P1-2: each child the owner must not resume on its own says so, with why.
func TestRestartOwnerNoticeSaysWhichNotToResume(t *testing.T) {
	var b strings.Builder
	writeRestartSessions(&b, owner.Report{RestartSessions: []owner.ReportRestartSession{
		{SessionID: "s-key", Title: "paid", APIKey: true},
		{SessionID: "s-twice", Title: "twice", Chain: 2},
		{SessionID: "s-plain", Title: "plain"},
	}})
	text := b.String()
	if !strings.Contains(strings.ToLower(text), "backup api key") {
		t.Fatalf("notice lacks the API key:\n%s", text)
	}
	if n := strings.Count(text, "do not resume it"); n != 2 {
		t.Fatalf("notice says not to resume %d sessions, want 2:\n%s", n, text)
	}
}

// P2-1 (R3): the owner's own turn was paid with the API key, so it is not
// woken; the list of its cut children still reaches its conversation, without
// starting a turn there.
func TestRestartBlockedOwnerStillGetsItsChildren(t *testing.T) {
	shortReportWindow(t, 50*time.Millisecond)
	e := newRestartEnv(t)
	r := e.start()
	info, own := ownerWithSession(t, r.m, e.root, "Winerim")
	a := ownerChild(t, r.m, e.root, "child A")
	runLong(t, r, a)
	runLong(t, r, own)
	markAPIKey(t, own)
	r.stop()

	r2 := e.start()
	var ownSess *ManagedSession
	var text string
	pollUntil(t, 10*time.Second, "children listed in the owner's conversation", func() bool {
		var ok bool
		if ownSess, ok = r2.m.Get(info.SessionID); !ok {
			return false
		}
		if got := ownerReportText(ownSess); len(got) > 0 {
			text = got[0]
			return true
		}
		return false
	})
	for _, want := range []string{a.ID, "child A", "sleep 30", "API key"} {
		if !strings.Contains(text, want) {
			t.Fatalf("owner's list lacks %q:\n%s", want, text)
		}
	}
	waitRestartWakeDone(t, r2.m)
	time.Sleep(300 * time.Millisecond)
	e.prov.mu.Lock()
	reported := len(e.prov.reports)
	e.prov.mu.Unlock()
	if ownerNoticeRan(ownSess) || reported > 0 {
		t.Fatal("the blocked owner was given a turn")
	}
}

// P2-2 (R1): turning the switch off forgets what the last process recorded:
// a later process with the switch on does not wake it with a stale note.
func TestRestartSwitchOffForgetsTheLedger(t *testing.T) {
	e := newRestartEnv(t)
	r := e.start()
	s := e.loose(r, "stale")
	runLong(t, r, s)
	r.stop()

	setResumeAfterRestart(e, false)
	r2 := e.start()
	noRestartNote(t, r2.m, s.ID)
	r2.stop()

	setResumeAfterRestart(e, true)
	r3 := e.start()
	noRestartNote(t, r3.m, s.ID)
}

// P2-2 (R2): the restart that applies "off" is run by the binary with it on,
// which leaves the owner's notice to the next process. With the switch off
// that process still tells the owner, and wakes nothing.
func TestRestartSwitchOffStillTellsOwner(t *testing.T) {
	shortReportWindow(t, 50*time.Millisecond)
	e := newRestartEnv(t)
	r := e.start()
	info, _ := ownerWithSession(t, r.m, e.root, "Winerim")
	a := ownerChild(t, r.m, e.root, "child A")
	runLong(t, r, a)
	r.stop()

	setResumeAfterRestart(e, false)
	r2 := e.start()
	var ownSess *ManagedSession
	var text string
	pollUntil(t, 10*time.Second, "owner told with the switch off", func() bool {
		var ok bool
		if ownSess, ok = r2.m.Get(info.SessionID); !ok {
			return false
		}
		if got := ownerReportText(ownSess); len(got) > 0 {
			text = got[0]
			return true
		}
		return false
	})
	if !strings.Contains(text, a.ID) {
		t.Fatalf("owner notice lacks the child:\n%s", text)
	}
	waitRestartWakeDone(t, r2.m)
	time.Sleep(300 * time.Millisecond)
	if ownerNoticeRan(ownSess) {
		t.Fatal("the owner was woken with the switch off")
	}
	noRestartNote(t, r2.m, a.ID)
}

// P2-2: a cut recorded long ago is not woken: the next start is not a
// restart any more but a return after an outage. The user is told.
func TestRestartOldCutIsNotWoken(t *testing.T) {
	e := newRestartEnv(t)
	r := e.start()
	s := e.loose(r, "long ago")
	runLong(t, r, s)
	r.stop()

	path := restartLedgerPath(e.sessions)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-3 * time.Hour).UTC().Format(time.RFC3339Nano)
	for _, run := range state["running"].(map[string]any) {
		entry := run.(map[string]any)
		entry["since"], entry["cut"] = old, old
	}
	if data, err = json.Marshal(state); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	then := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(path, then, then); err != nil {
		t.Fatal(err)
	}

	r2 := e.start()
	noRestartNote(t, r2.m, s.ID)
	pollUntil(t, 5*time.Second, "news naming the old cut", func() bool {
		for _, n := range restartNewsItems(t, r2.m) {
			if strings.Contains(n.Title+n.Body, "long ago") {
				return true
			}
		}
		return false
	})
}

// P2-3 (R7): a wake the last process never reached is dropped once the user
// has continued the session.
func TestRestartPendingWakeDroppedAfterUserContinued(t *testing.T) {
	e := newRestartEnv(t)
	r := e.start()
	s := e.loose(r, "pending")
	runLong(t, r, s)
	r.stop()

	shortenRestartWake(t, time.Hour, 300*time.Millisecond)
	r2 := e.start()
	s2, err := r2.m.ResumeSession(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := r2.m.Send(s2.ID, "user goes on", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "turn done", func() bool { return sessState(s2) == StateIdle && len(s2.History()) > 4 })
	time.Sleep(200 * time.Millisecond)
	r2.stop()

	shortenRestartWake(t, 0, 300*time.Millisecond)
	r3 := e.start()
	noRestartNote(t, r3.m, s.ID)
}

// P2-3: the user writing to a cut session before its turn to be woken
// comes cancels the wake in the same process.
func TestRestartWakeSkipsSessionTheUserResumed(t *testing.T) {
	e := newRestartEnv(t)
	r := e.start()
	s := e.loose(r, "resumed by hand")
	runLong(t, r, s)
	r.stop()

	shortenRestartWake(t, time.Second, 300*time.Millisecond)
	r2 := e.start()
	s2, err := r2.m.ResumeSession(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := r2.m.Send(s2.ID, "user goes on", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	noRestartNote(t, r2.m, s.ID)
}

// P2-4: the turn a wake starts, a loose session's or an owner's, can never
// be paid with the backup API key.
func TestRestartWakeNeverPaysWithAPIBackup(t *testing.T) {
	shortReportWindow(t, 50*time.Millisecond)
	e := newRestartEnv(t)
	r := e.start()
	_, _ = ownerWithSession(t, r.m, e.root, "Winerim")
	a := ownerChild(t, r.m, e.root, "child A")
	runLong(t, r, a)
	r.stop()

	r2 := e.start()
	pollUntil(t, 10*time.Second, "owner notice at the provider", func() bool {
		e.prov.mu.Lock()
		defer e.prov.mu.Unlock()
		return len(e.prov.reports) > 0
	})
	e.prov.mu.Lock()
	reports := append([]restartNoteSeen(nil), e.prov.reports...)
	e.prov.mu.Unlock()
	for _, rep := range reports {
		if !rep.noBackup {
			t.Fatalf("the owner's restart notice may be paid with the API key:\n%s", rep.text)
		}
	}
	r2.stop()

	e2 := newRestartEnv(t)
	r3 := e2.start()
	s := e2.loose(r3, "loose")
	runLong(t, r3, s)
	r3.stop()
	r4 := e2.start()
	waitRestartNote(t, r4.m, s.ID)
	pollUntil(t, 5*time.Second, "note at the provider", func() bool { return len(e2.prov.noteTimes()) > 0 })
	e2.prov.mu.Lock()
	defer e2.prov.mu.Unlock()
	if !e2.prov.notes[0].noBackup {
		t.Fatal("the wake of a loose session may be paid with the API key")
	}
}

// P2-5: one news item per restart, about everything it cut, that no
// session's model reads as something it told the user.
func TestRestartOneNewsPerRestartOutsideSessions(t *testing.T) {
	shortReportWindow(t, 50*time.Millisecond)
	e := newRestartEnv(t)
	r := e.start()
	l1 := e.loose(r, "loose one")
	l2 := e.loose(r, "loose two")
	runLong(t, r, l1)
	runLong(t, r, l2)
	r.stop()

	r2 := e.start()
	waitRestartNote(t, r2.m, l1.ID)
	waitRestartNote(t, r2.m, l2.ID)
	waitRestartWakeDone(t, r2.m)
	items := restartNewsItems(t, r2.m)
	if len(items) != 1 {
		t.Fatalf("restart news items = %d, want one per restart: %+v", len(items), items)
	}
	item := items[0]
	for _, want := range []string{"loose one", "loose two"} {
		if !strings.Contains(item.Title+item.Body, want) {
			t.Fatalf("news lacks %q: %+v", want, item)
		}
	}
	if item.SessionID != "" {
		t.Fatalf("restart news is bound to session %q: its model reads it as its own", item.SessionID)
	}
	for _, id := range []string{l1.ID, l2.ID} {
		block, err := r2.m.recentNewsBlock(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(block, item.ID) {
			t.Fatalf("session %s reads the restart news as its own:\n%s", id, block)
		}
	}
}

// P3: a wake that finds the session being loaded by someone else waits for
// that load, then sends its note.
func TestRestartWakeWaitsForConcurrentLoad(t *testing.T) {
	e := newRestartEnv(t)
	r := e.start()
	s := e.loose(r, "loading")
	saveFirstTurn(t, r, s)
	r.stop()

	r2 := e.start()
	r2.m.mu.Lock()
	r2.m.resuming[s.ID] = struct{}{}
	r2.m.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		done <- r2.m.wakeLoose(context.Background(), &restartWake{id: s.ID, run: ledgerRun{Orderly: true}}, "boot")
	}()
	time.Sleep(200 * time.Millisecond)
	r2.m.mu.Lock()
	delete(r2.m.resuming, s.ID)
	r2.m.mu.Unlock()
	if _, err := r2.m.ResumeSession(s.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the wake did not follow the concurrent load")
	}
	waitRestartNote(t, r2.m, s.ID)
}

// P3: the wait for a concurrent load ends with the wake's context, so
// Shutdown does not wait for it.
func TestRestartWakeBusyWaitEndsWithContext(t *testing.T) {
	e := newRestartEnv(t)
	r := e.start()
	s := e.loose(r, "loading")
	saveFirstTurn(t, r, s)
	r.stop()

	r2 := e.start()
	r2.m.mu.Lock()
	r2.m.resuming[s.ID] = struct{}{}
	r2.m.mu.Unlock()
	t.Cleanup(func() {
		r2.m.mu.Lock()
		delete(r2.m.resuming, s.ID)
		r2.m.mu.Unlock()
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- r2.m.wakeLoose(ctx, &restartWake{id: s.ID, run: ledgerRun{Orderly: true}}, "boot")
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("wake ended with %v, want the context's end", err)
		}
	case <-time.After(time.Second):
		t.Fatal("the wait for a concurrent load ignores its context")
	}
}

// P3: a session that only had subagents alive (its turn had ended or was
// stopped) is not told its turn was cut.
func TestRestartNoteForLiveSubagentsOnly(t *testing.T) {
	note := restartNoteText(ledgerRun{Orderly: true, Idle: true, Subagents: []string{"sub_1 «review»"}}, time.Now())
	if strings.Contains(note, "your turn was cut") || strings.Contains(note, "while you were working") {
		t.Fatalf("note claims a turn was cut:\n%s", note)
	}
	if !strings.Contains(note, "sub_1") {
		t.Fatalf("note lacks the subagent:\n%s", note)
	}
}

// Guard (R6): a damaged ledger neither panics nor wakes.
func TestRestartDamagedLedgerFailsClosed(t *testing.T) {
	e := newRestartEnv(t)
	r := e.start()
	s := e.loose(r, "corrupt")
	runLong(t, r, s)
	r.stop()
	path := restartLedgerPath(e.sessions)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data[:len(data)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	r2 := e.start()
	noRestartNote(t, r2.m, s.ID)
	r2.stop()
	if err := os.WriteFile(path, []byte(`{"boots":null,"running":{"x":null},"pending":{"y":{}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r3 := e.start()
	waitRestartWakeDone(t, r3.m)
	r3.stop()
}

type rvSubProvider struct {
	*restartProvider
	sawSub  chan bool
	sawBg   chan bool
	subUsed bool
}

func (p *rvSubProvider) Stream(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
	role, text := lastPrompt(req)
	if role == "user" && strings.Contains(text, "SUBTASK-SYNC") {
		select {
		case p.sawSub <- core.APIBackupExcluded(ctx):
		default:
		}
		return simpleResponse("sub done"), nil
	}
	if role == "user" && strings.Contains(text, "SUBTASK-ASYNC") {
		select {
		case p.sawBg <- core.APIBackupExcluded(ctx):
		default:
		}
		return simpleResponse("sub done"), nil
	}
	if role == "user" && strings.HasPrefix(text, "moa restarted") {
		return toolCallHandlerFor(core.NewMsgID(), "subagent", map[string]any{"task": "SUBTASK-SYNC do it"})(ctx, req)
	}
	if role == "tool_result" {
		if !p.subUsed {
			p.subUsed = true
			return toolCallHandlerFor(core.NewMsgID(), "subagent", map[string]any{"task": "SUBTASK-ASYNC do it", "async": true})(ctx, req)
		}
		return simpleResponse("ok"), nil
	}
	return p.restartProvider.Stream(ctx, req)
}

// R9: subagents launched by a woken run inherit "never on the API key".
func TestRestartSubagentsOfWokenRunNeverUseAPIBackup(t *testing.T) {
	e := newRestartEnv(t)
	sp := &rvSubProvider{restartProvider: e.prov, sawSub: make(chan bool, 1), sawBg: make(chan bool, 1)}
	start := func() *running {
		ctx, cancel := context.WithCancel(context.Background())
		m := NewManager(ctx, ManagerConfig{
			ProviderFactory: func(core.Model) (core.Provider, error) { return sp, nil },
			DefaultModel:    core.Model{ID: "test", Provider: "mock"}, WorkspaceRoot: e.root, MoaCfg: e.cfg,
			ConfigLoader: isolatedTestConfigLoader(e.t, e.cfg), SessionBaseDir: e.sessions, SchedulePath: e.schedule,
		})
		r := &running{m: m, cancel: cancel}
		r.shutdown = func() { r.once.Do(func() { cancel(); m.Shutdown() }) }
		t.Cleanup(r.shutdown)
		return r
	}
	r := start()
	s := e.loose(r, "sub")
	runLong(t, r, s)
	r.stop()
	r2 := start()
	for name, ch := range map[string]chan bool{"sync": sp.sawSub, "async": sp.sawBg} {
		select {
		case ex := <-ch:
			t.Logf("%s subagent request excluded from the key: %v", name, ex)
			if !ex {
				t.Errorf("%s subagent of a woken run may be paid with the API key", name)
			}
		case <-time.After(15 * time.Second):
			t.Errorf("%s subagent never called the provider", name)
		}
	}
	_ = r2
}

