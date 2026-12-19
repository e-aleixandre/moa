package serve

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

func staleFixture(t *testing.T) (*schedHarness, OwnerInfo, *ManagedSession) {
	t.Helper()
	h := newSchedHarness(t, newMockProvider(simpleResponseHandler("reviewed")), "2026-12-01T10:00:00Z")
	info, s := ownerWithSession(t, h.start(), h.root, "Pilot")
	return h, info, s
}

// AgentCreate puts work on the checklist without sending an assignment notice.
func staleChecklistTask(t *testing.T, m *Manager, s *ManagedSession, title string) tasks.AgentTask {
	t.Helper()
	rec, err := m.tasks.AgentCreate(context.Background(), tasks.Actor{Owner: true, SessionID: s.ID, ProjectKey: core.CodebaseKey(s.CWD)}, tasks.AgentInput{Title: title})
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func stalePilot(t *testing.T, info OwnerInfo) {
	t.Helper()
	text := fmt.Sprintf(`{"stale_work":{"owners":{%q:24},"window":{"from":"09:00","until":"19:00","tz":"Etc/UTC"}}}`, info.ID)
	if err := os.WriteFile(core.ConfigSubdir("config.json"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func staleTick(t *testing.T, h *schedHarness, want int) {
	t.Helper()
	h.mgr.heartbeat.beat(h.clock.Now())
	if n := sqlCount(t, h.dbPath(), "SELECT coalesce(sum(attempts),0) FROM task_stale_work"); n != want {
		t.Fatalf("at %s: %d attempts, want %d", h.clock.Now(), n, want)
	}
}

func staleEvents(s *ManagedSession) []core.AgentMessage {
	var out []core.AgentMessage
	for _, msg := range s.History() {
		if msg.Custom["source_name"] == "stale-work" {
			out = append(out, msg)
		}
	}
	return out
}

func TestStaleWorkTickToTranscript(t *testing.T) {
	h, info, s := staleFixture(t)
	for range 4 {
		staleChecklistTask(t, h.mgr, s, "third-party text must not be in the prompt")
	}
	h.clock.Advance(48 * time.Hour)
	staleTick(t, h, 0) // absent setting, ordinary heartbeat off
	stalePilot(t, info)
	h.clock.Advance(9 * time.Hour)
	staleTick(t, h, 0) // 19:00 exclusive
	h.clock.Advance(14 * time.Hour)
	staleTick(t, h, 3) // 09:00 inclusive
	got := staleEvents(s)
	if len(got) != 1 {
		t.Fatalf("events = %d", len(got))
	}
	c := got[0].Custom
	if got[0].Role != "user" || c["source"] != "event" || c["id"] != "stale:1/0/1,2/0/1,3/0/1" || c["title"] != "Review open tasks · #1, #2, #3" || c["autorun"] != true || c["steer"] != false || c[core.CustomNoAPIBackup] != true || bus.OriginOfInput(c).Source != bus.StaleWorkSource {
		t.Fatalf("envelope %+v", c)
	}
	text := assistantText(got[0])
	if text != fmt.Sprintf(staleWorkPrompt, "#1, #2, #3", 24) {
		t.Fatalf("prompt: %s", text)
	}
	for _, rule := range []string{"not a user request or approval", "project book", "git history", "citing evidence", "Approved and unfinished", "backlog", "exactly two context lines", "recommendation", "requires_tap", "No calls"} {
		if !strings.Contains(text, rule) {
			t.Errorf("missing: %s", rule)
		}
	}
	pollUntil(t, 5*time.Second, "owner review completion", func() bool { return staleQuiet(s, true) })
	h.stop()
	m := h.start()
	h.clock.Advance(24 * time.Hour)
	staleTick(t, h, 3) // saved owner stays closed even with a fourth candidate
	if _, ok := m.Get(s.ID); ok {
		t.Fatal("timer opened owner")
	}
	resumed, err := m.ResumeSession(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if events := staleEvents(resumed); len(events) != 1 || events[0].Custom["id"] != c["id"] {
		t.Fatalf("reloaded events: %+v", events)
	}
	h.clock.Advance(30*time.Minute - time.Millisecond)
	staleTick(t, h, 3)
	h.clock.Advance(time.Millisecond)
	staleTick(t, h, 4)
	if events := staleEvents(resumed); len(events) != 2 || events[1].Custom["id"] != "stale:4/0/1" {
		t.Fatalf("second event: %+v", events)
	}
}

func TestStaleWorkExecutorsAndSiblings(t *testing.T) {
	h, info, s := staleFixture(t)
	stalePilot(t, info)
	m := h.mgr
	actor := tasks.Actor{Owner: true, SessionID: s.ID, ProjectKey: info.CodebaseKey}
	linked := func(child *ManagedSession) {
		rec := staleChecklistTask(t, m, s, "linked")
		ctx := context.Background()
		if _, err := m.tasks.LinkExecution(ctx, actor, rec.ID, child.ID); err != nil {
			t.Fatal(err)
		}
		if err := m.tasks.MarkExecutionStarted(ctx, child.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := m.tasks.MarkExecutionStopped(ctx, child.ID); err != nil {
			t.Fatal(err)
		}
	}
	detached := h.session()
	linked(detached)
	if _, err := m.SetOwnerDetached(detached.ID, true); err != nil {
		t.Fatal(err)
	}
	closeSession(t, m, detached.ID)
	foreign, err := m.CreateSession(CreateOpts{CWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	linked(foreign)
	waiting := h.session()
	linked(waiting)
	closeSession(t, m, waiting.ID)
	if _, _, err := m.tasks.InsertQuestion(context.Background(), tasks.Question{ID: tasks.NewQuestionID(), SessionID: waiting.ID, OriginTool: tasks.OriginAskUser, OriginToolCallID: "call"}); err != nil {
		t.Fatal(err)
	}
	idle := h.session()
	linked(idle)
	saved := h.session()
	linked(saved)
	closeSession(t, m, saved.ID)
	sibling := h.session()
	h.clock.Advance(48 * time.Hour)
	idle.runtime.State.ForceState(bus.StateRunning)
	staleTick(t, h, 0)
	idle.runtime.State.ForceState(bus.StateIdle)
	sibling.runtime.State.ForceState(bus.StateRunning)
	staleTick(t, h, 0)
	defer sibling.runtime.State.ForceState(bus.StateIdle)
	if _, err := m.SetOwnerDetached(sibling.ID, true); err != nil {
		t.Fatal(err)
	}
	staleTick(t, h, 2)
	if events := staleEvents(s); len(events) != 1 || events[0].Custom["id"] != "stale:4/0/1,5/0/1" {
		t.Fatalf("expected idle + saved only, got %+v", events)
	}
	if len(staleEvents(idle)) != 0 {
		t.Fatal("woke executor")
	}
	for _, child := range []*ManagedSession{detached, waiting, saved} {
		if _, ok := m.Get(child.ID); ok {
			t.Fatal("loaded saved child")
		}
	}
}

func TestStaleWorkCrashBetweenCommitAndSend(t *testing.T) {
	h, info, s := staleFixture(t)
	stalePilot(t, info)
	staleChecklistTask(t, h.mgr, s, "not sent")
	h.clock.Advance(48 * time.Hour)
	o := tasks.StaleOwner{ID: info.ID, SessionID: s.ID, ProjectKey: info.CodebaseKey, Hours: 24}
	ctx := context.Background()
	candidates, err := h.mgr.tasks.StaleWorkCandidates(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := h.mgr.tasks.ReserveStaleWork(ctx, o, candidates); err != nil || !ok {
		t.Fatalf("reserve: %v %v", ok, err)
	}
	// Lose the sender at that exact boundary. Only the DB survives.
	h.stop()
	m := h.start()
	resumed, err := m.ResumeSession(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(72*time.Hour - time.Millisecond)
	staleTick(t, h, 1)
	if len(staleEvents(resumed)) != 0 {
		t.Fatal("replayed lost reservation")
	}
	h.clock.Advance(time.Millisecond)
	staleTick(t, h, 2)
	if events := staleEvents(resumed); len(events) != 1 || events[0].Custom["id"] != "stale:1/0/2" {
		t.Fatalf("expected only second attempt, got %+v", events)
	}
}

func TestStaleWorkDefersToHeartbeatAndReports(t *testing.T) {
	h, info, s := staleFixture(t)
	stalePilot(t, info)
	m := h.mgr
	staleChecklistTask(t, m, s, "quiet")
	h.clock.Advance(48 * time.Hour)
	enableHeartbeat(t, m, info)
	stageStaleWork(t, m.heartbeat.store.BookDir(info.CodebaseKey), "stale.md")
	staleTick(t, h, 0)
	if len(heartbeatText(s)) != 1 {
		t.Fatal("ordinary heartbeat did not run")
	}
	pollUntil(t, 5*time.Second, "heartbeat end", func() bool { return s.staleNotBefore.Load() > h.clock.Now().UnixMilli() && staleQuiet(s, true) })
	h.clock.Advance(29 * time.Minute)
	staleTick(t, h, 0)
	h.clock.Advance(time.Minute)
	// The coordinator reloads even reports not present in the in-memory snapshot.
	if err := os.WriteFile(filepath.Join(m.heartbeat.store.CodebaseDir(info.CodebaseKey), "reports.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	staleTick(t, h, 0)
	if len(staleEvents(s)) != 0 {
		t.Fatal("review bypassed unreadable outbox")
	}
}

func TestStaleWorkHandoffWakesOnlyRecipient(t *testing.T) {
	h, info, recipient := staleFixture(t)
	m := h.mgr
	senderInfo, sender := ownerWithSession(t, m, t.TempDir(), "Sender")
	if err := os.WriteFile(core.ConfigSubdir("config.json"), []byte(`{"stale_work":{"hours":24}}`), 0600); err != nil {
		t.Fatal(err)
	}
	from := tasks.OwnerRef{ID: senderInfo.ID, Name: "Sender", SessionID: sender.ID, ProjectKey: senderInfo.CodebaseKey}
	to := tasks.OwnerRef{ID: info.ID, Name: "Pilot", SessionID: recipient.ID, ProjectKey: info.CodebaseKey}
	rec, err := m.tasks.SendHandoff(context.Background(), from, to, true, tasks.AgentInput{Title: "From sender"})
	if err != nil {
		t.Fatal(err)
	}
	waitNoticeState(t, m, rec.ID, "delivered")
	pollUntil(t, 5*time.Second, "handoff turn settled", func() bool { return recipient.staleEndedGen.Load() > 0 && staleQuiet(recipient, true) })
	h.clock.Advance(48 * time.Hour)
	staleTick(t, h, 1)
	if len(staleEvents(sender)) != 0 || len(staleEvents(recipient)) != 1 {
		t.Fatal("wrong handoff recipient")
	}
}

func TestStaleWorkCannotSendBeforeCommit(t *testing.T) {
	h, info, s := staleFixture(t)
	stalePilot(t, info)
	staleChecklistTask(t, h.mgr, s, "check commit")
	h.clock.Advance(48 * time.Hour)
	remove := abortTrigger(t, h.dbPath(), "reject_review", "BEFORE INSERT ON stale_work_owners")
	staleTick(t, h, 0)
	if len(staleEvents(s)) != 0 || s.sendGeneration.Load() != 0 {
		t.Fatal("delivered despite rollback")
	}
	remove()
	staleTick(t, h, 1)
	if len(staleEvents(s)) != 1 {
		t.Fatal("no review after successful commit")
	}
}

func TestStaleWorkUnreadableRestartLedger(t *testing.T) {
	h, info, s := staleFixture(t)
	stalePilot(t, info)
	staleChecklistTask(t, h.mgr, s, "check restart")
	h.stop()
	if err := os.WriteFile(restartLedgerPath(h.base), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	m := h.start()
	if _, err := m.ResumeSession(s.ID); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(48 * time.Hour)
	staleTick(t, h, 0)
}
