package agent

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// Each time threshold fires exactly once, at the first reading that crosses
// it, however many turns follow.
func TestBudgetSignals_TimeFiresOncePerThreshold(t *testing.T) {
	var s budgetSignals
	total := 100 * time.Second
	fired := map[int]string{}
	for pct := 0; pct <= 100; pct++ {
		if text := s.next(budgetReading{elapsed: time.Duration(pct) * time.Second, total: total}); text != "" {
			fired[pct] = text
		}
	}
	if len(fired) != 2 {
		t.Fatalf("fired at %v, want exactly at 75 and 90", keys(fired))
	}
	if !strings.Contains(fired[75], "1m15s of 1m40s used, 25s left") || !strings.Contains(fired[75], "Plan to finish") {
		t.Errorf("75%% reminder: %q", fired[75])
	}
	if !strings.Contains(fired[90], "10s left") || !strings.Contains(fired[90], "Wrap up now") {
		t.Errorf("90%% reminder: %q", fired[90])
	}
	for _, text := range fired {
		if !strings.HasPrefix(text, "<system-reminder>\n") || !strings.HasSuffix(text, "</system-reminder>") {
			t.Errorf("not a system-reminder: %q", text)
		}
	}
}

// A run that jumps past both thresholds between turns gets the late reminder
// only, and never the early one afterwards.
func TestBudgetSignals_JumpPastBothGivesOnlyTheLateOne(t *testing.T) {
	var s budgetSignals
	first := s.next(budgetReading{elapsed: 95 * time.Second, total: 100 * time.Second})
	if !strings.Contains(first, "Wrap up now") {
		t.Fatalf("want the late reminder, got %q", first)
	}
	if again := s.next(budgetReading{elapsed: 99 * time.Second, total: 100 * time.Second}); again != "" {
		t.Errorf("fired twice: %q", again)
	}
}

func TestBudgetSignals_TurnsAndSpendAt80(t *testing.T) {
	var s budgetSignals
	var turnFires []int
	for turn := 1; turn <= 100; turn++ {
		if text := s.next(budgetReading{turn: turn, maxTurns: 100}); text != "" {
			turnFires = append(turnFires, turn)
			if !strings.Contains(text, "turn 80 of 100") {
				t.Errorf("turn reminder: %q", text)
			}
		}
	}
	if fmt.Sprint(turnFires) != "[80]" {
		t.Errorf("turn reminder fired at %v, want [80]", turnFires)
	}

	s = budgetSignals{}
	var spendFires []float64
	for spent := 0.0; spent <= 1.0; spent += 0.05 {
		if text := s.next(budgetReading{spent: spent, limit: 1}); text != "" {
			spendFires = append(spendFires, spent)
			if !strings.Contains(text, "of the $1.00 budget used") {
				t.Errorf("spend reminder: %q", text)
			}
		}
	}
	if len(spendFires) != 1 || spendFires[0] < 0.8-1e-9 || spendFires[0] > 0.85 {
		t.Errorf("spend reminder fired at %v, want once at 0.80", spendFires)
	}
}

// No limit, no reminder; a turn cap too small to pace against stays quiet too.
func TestBudgetSignals_NoLimitsNeverFire(t *testing.T) {
	var s budgetSignals
	for turn := 1; turn <= 1000; turn++ {
		r := budgetReading{elapsed: time.Duration(turn) * time.Hour, turn: turn, spent: float64(turn)}
		if text := s.next(r); text != "" {
			t.Fatalf("fired without limits at turn %d: %q", turn, text)
		}
	}
	for turn := 1; turn <= 4; turn++ {
		if text := s.next(budgetReading{turn: turn, maxTurns: 4}); text != "" {
			t.Fatalf("fired for a 4-turn cap: %q", text)
		}
	}
}

type fakeClock struct {
	mu      sync.Mutex
	elapsed time.Duration
	total   time.Duration
}

func (c *fakeClock) Total() time.Duration { return c.total }

func (c *fakeClock) Elapsed() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.elapsed
}

func (c *fakeClock) set(d time.Duration) {
	c.mu.Lock()
	c.elapsed = d
	c.mu.Unlock()
}

// The loop side: reminders land in the history as internal messages, are
// announced live, and arrive once per threshold.
func TestAppendBudgetNotice_AppendsAndAnnouncesOncePerThreshold(t *testing.T) {
	clock := &fakeClock{total: 10 * time.Minute}
	var evMu sync.Mutex
	var events []core.AgentEvent
	cfg := &loopConfig{
		state:   &AgentState{},
		stateMu: &sync.Mutex{},
		emitter: NewEmitter(nil),
		hooks:   schedHooks{},
		clock:   clock,
		signals: &budgetSignals{},
	}
	cfg.emitter.Subscribe(func(e core.AgentEvent) {
		if e.Type == core.AgentEventUserMessage {
			evMu.Lock()
			events = append(events, e)
			evMu.Unlock()
		}
	})
	for turn, minute := range []time.Duration{1, 5, 7, 8, 8, 9, 9, 10} {
		clock.set(minute * time.Minute)
		cfg.appendBudgetNotice(turn + 1)
	}
	// Subscribers are fed asynchronously.
	deadline := time.Now().Add(5 * time.Second)
	for {
		evMu.Lock()
		n := len(events)
		evMu.Unlock()
		if n >= 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	evMu.Lock()
	defer evMu.Unlock()
	msgs := cfg.state.Messages
	if len(msgs) != 2 || len(events) != 2 {
		t.Fatalf("messages=%d events=%d, want 2/2", len(msgs), len(events))
	}
	for i, m := range msgs {
		if m.Custom["source"] != "budget_notice" || m.Custom["internal"] != true || m.MsgID == "" {
			t.Errorf("notice %d not marked internal with an id: %+v", i, m.Custom)
		}
		if events[i].MsgID != m.MsgID {
			t.Errorf("event %d announces %q, history has %q", i, events[i].MsgID, m.MsgID)
		}
	}
	if !strings.Contains(messageText(msgs[0]), "8m of 10m used") || !strings.Contains(messageText(msgs[1]), "9m of 10m used") {
		t.Errorf("unexpected reminders: %q / %q", messageText(msgs[0]), messageText(msgs[1]))
	}
}

func TestAppendBudgetNotice_DisabledWithoutSignals(t *testing.T) {
	cfg := &loopConfig{
		state:   &AgentState{},
		stateMu: &sync.Mutex{},
		emitter: NewEmitter(nil),
		hooks:   schedHooks{},
		clock:   &fakeClock{total: time.Minute, elapsed: time.Minute},
	}
	cfg.appendBudgetNotice(1)
	if len(cfg.state.Messages) != 0 {
		t.Fatal("a run without signals (a preparation turn) was reminded")
	}
}

// End to end through the loop: the turn reminder arrives before the request
// that crosses 80%, the system prompt never changes, and every request extends
// the previous one, so the cached prefix survives the reminder.
func TestLoop_TurnReminderIsCacheSafe(t *testing.T) {
	var runs atomic.Int32
	var mu sync.Mutex
	var reqs []core.Request
	record := func(h providerHandler) providerHandler {
		return func(req core.Request) (<-chan core.AssistantEvent, error) {
			mu.Lock()
			reqs = append(reqs, req)
			mu.Unlock()
			return h(req)
		}
	}
	var handlers []providerHandler
	for i := 1; i <= 4; i++ {
		handlers = append(handlers, record(callN(i, "noop", fmt.Sprint(i))))
	}
	handlers = append(handlers, record(finalTextResponse("done")))
	ag := newTestAgent(NewMockProvider(handlers...), constTool("noop", &runs, func(n int32) string { return fmt.Sprint("ok ", n) }))
	ag.config.MaxTurns = 5

	if _, err := ag.Run(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 5 {
		t.Fatalf("requests=%d, want 5", len(reqs))
	}
	for i, req := range reqs {
		if req.System != "You are a test agent." {
			t.Errorf("request %d system prompt changed: %q", i+1, req.System)
		}
		if i > 0 && !reflect.DeepEqual(req.Messages[:len(reqs[i-1].Messages)], reqs[i-1].Messages) {
			t.Errorf("request %d does not extend request %d: the cached prefix would be lost", i+1, i)
		}
		has := false
		for _, m := range req.Messages {
			if strings.Contains(requestText(m), "this is turn 4 of 5") {
				has = true
			}
		}
		if has != (i >= 3) {
			t.Errorf("request %d carries the turn reminder=%v", i+1, has)
		}
	}
	var notices int
	for _, m := range ag.Messages() {
		if m.Custom["source"] == "budget_notice" {
			notices++
		}
	}
	if notices != 1 {
		t.Errorf("notices=%d, want 1", notices)
	}
}

// The time reminder through the loop, on the active-time budget subagents use.
func TestLoop_ActiveTimeReminder(t *testing.T) {
	var runs atomic.Int32
	slow := func(h providerHandler, d time.Duration) providerHandler {
		return func(req core.Request) (<-chan core.AssistantEvent, error) {
			time.Sleep(d)
			return h(req)
		}
	}
	ag := newTestAgent(NewMockProvider(
		slow(callN(1, "noop", "a"), 1600*time.Millisecond),
		finalTextResponse("done"),
	), constTool("noop", &runs, func(int32) string { return "ok" }))
	ag.config.MaxRunDuration = 2 * time.Second
	ag.config.PauseQuotaBudget = true

	if _, err := ag.Run(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, m := range ag.Messages() {
		if m.Custom["source"] == "budget_notice" {
			texts = append(texts, messageText(m))
		}
	}
	if len(texts) != 1 || !strings.Contains(texts[0], "of 2s used") || !strings.Contains(texts[0], "Plan to finish") {
		t.Fatalf("time reminders: %q", texts)
	}
}

func TestActiveBudget_ElapsedExcludesPauses(t *testing.T) {
	_, b := newActiveBudget(context.Background(), time.Hour)
	defer b.close()
	if b.Total() != time.Hour {
		t.Fatalf("total=%s", b.Total())
	}
	time.Sleep(20 * time.Millisecond)
	if err := b.pause(); err != nil {
		t.Fatal(err)
	}
	paused := b.Elapsed()
	if paused < 20*time.Millisecond {
		t.Fatalf("elapsed=%s before the pause, want >=20ms", paused)
	}
	time.Sleep(30 * time.Millisecond)
	if got := b.Elapsed(); got != paused {
		t.Fatalf("elapsed moved while paused: %s -> %s", paused, got)
	}
	if b.Remaining()+b.Elapsed() != time.Hour {
		t.Fatalf("remaining+elapsed != total")
	}
	b.resume()
	time.Sleep(10 * time.Millisecond)
	if got := b.Elapsed(); got < paused+10*time.Millisecond || got > paused+25*time.Millisecond+time.Second {
		t.Fatalf("elapsed after resume=%s, paused at %s", got, paused)
	}
}

func TestActiveBudget_ExpiredHasNothingLeft(t *testing.T) {
	ctx, b := newActiveBudget(context.Background(), 10*time.Millisecond)
	defer b.close()
	<-ctx.Done()
	if b.Remaining() != 0 || b.Elapsed() != 10*time.Millisecond {
		t.Fatalf("remaining=%s elapsed=%s after expiry", b.Remaining(), b.Elapsed())
	}
}

// Readers race the watchdog and pause/resume (run with -race).
func TestActiveBudget_ConcurrentReads(t *testing.T) {
	_, b := newActiveBudget(context.Background(), 50*time.Millisecond)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				if r, e := b.Remaining(), b.Elapsed(); r < 0 || e < 0 || e > b.Total() {
					t.Errorf("remaining=%s elapsed=%s", r, e)
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 100; j++ {
			_ = b.pause()
			b.resume()
		}
	}()
	wg.Wait()
	b.close()
}

func keys(m map[int]string) []int {
	var out []int
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestRunBudgetNotice(t *testing.T) {
	msg, ok := runBudgetNotice(100, 10*time.Minute)
	if !ok || msg.Custom["source"] != "budget_notice" || msg.Custom["internal"] != true {
		t.Fatalf("notice = %+v ok=%v", msg.Custom, ok)
	}
	if text := messageText(msg); !strings.Contains(text, "Run budget for the task that follows: 10m of active time and 100 turns.") {
		t.Fatalf("notice text = %q", text)
	}
	if _, ok := runBudgetNotice(0, 0); ok {
		t.Fatal("a run without limits got a budget notice")
	}
}
