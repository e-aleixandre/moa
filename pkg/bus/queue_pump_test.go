package bus

import (
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// collect subscribes and records events of type T until the test ends.
func collect[T any](b EventBus) (*[]T, *sync.Mutex) {
	var (
		mu   sync.Mutex
		list []T
	)
	b.Subscribe(func(e T) {
		mu.Lock()
		list = append(list, e)
		mu.Unlock()
	})
	return &list, &mu
}

// waitForLen polls until the guarded slice reaches at least n entries or the
// deadline passes. The pump runs on its own goroutine, so tests can't rely on a
// single bus Drain; they wait on the observable outcome instead.
func waitForLen[T any](b EventBus, list *[]T, mu *sync.Mutex, n int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		b.Drain(50 * time.Millisecond)
		mu.Lock()
		got := len(*list)
		mu.Unlock()
		if got >= n {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// A queued /compact barrier is executed by the pump at the idle point and the
// pump announces CommandDequeued{Executed:true}.
func TestPump_QueuedBarrierExecutesAtIdle(t *testing.T) {
	b := NewLocalBus()
	defer b.Close()
	fa := &fakeAgent{}
	sctx := newTestSessionContextWithState(b, fa)
	RegisterHandlers(sctx)

	deq, dmu := collect[CommandDequeued](b)
	compactStarted, cmu := collect[CompactionStarted](b)

	// Enqueue a /compact barrier (as QueueCommand would).
	fa.Steer(core.SteerItem{ID: "c1", Text: "/compact", Command: "/compact"})

	// Drive an idle signal (as a finished run would).
	requestPump(sctx)
	if !waitForLen(b, deq, dmu, 1, 2*time.Second) {
		t.Fatal("barrier never dequeued")
	}

	dmu.Lock()
	defer dmu.Unlock()
	if len(*deq) != 1 || (*deq)[0].ID != "c1" || !(*deq)[0].Executed {
		t.Fatalf("expected 1 executed CommandDequeued for c1, got %+v", *deq)
	}
	cmu.Lock()
	defer cmu.Unlock()
	if len(*compactStarted) != 1 {
		t.Fatalf("expected the barrier to run compact once, got %d CompactionStarted", len(*compactStarted))
	}
	// Barrier consumed.
	if len(fa.PendingSteers()) != 0 {
		t.Fatalf("barrier still queued: %+v", fa.PendingSteers())
	}
}

// A queued `/compact <focus>` barrier carries its focus argument through to the
// agent, the same as the immediate path.
func TestPump_QueuedCompactBarrierForwardsFocus(t *testing.T) {
	b := NewLocalBus()
	defer b.Close()
	fa := &fakeAgent{}
	sctx := newTestSessionContextWithState(b, fa)
	RegisterHandlers(sctx)

	compactStarted, cmu := collect[CompactionStarted](b)
	fa.Steer(core.SteerItem{ID: "c1", Text: "/compact focus on phase 3", Command: "/compact focus on phase 3"})
	requestPump(sctx)
	if !waitForLen(b, compactStarted, cmu, 1, 2*time.Second) {
		t.Fatal("barrier never ran compact")
	}
	if got := fa.focusPassed(); got != "focus on phase 3" {
		t.Fatalf("focus passed via barrier = %q, want %q", got, "focus on phase 3")
	}
}

// A QueueCommand that lands on an already-idle session (the classifier saw the
// session busy, but the run finished and drained an empty queue before the
// barrier arrived) must still be executed: the handler kicks the pump after
// enqueuing, so the barrier is not stranded. Regression for the orphan-barrier
// race.
func TestHandler_QueueCommand_IdleSelfDrains(t *testing.T) {
	b := NewLocalBus()
	defer b.Close()
	fa := &fakeAgent{}
	sctx := newTestSessionContextWithState(b, fa)
	RegisterHandlers(sctx)
	// State is idle: no external requestPump is issued; only the handler's own
	// post-enqueue kick can drain the barrier.

	deq, dmu := collect[CommandDequeued](b)
	if err := b.Execute(QueueCommand{ID: "c1", Raw: "/compact"}); err != nil {
		t.Fatalf("QueueCommand: %v", err)
	}
	if !waitForLen(b, deq, dmu, 1, 2*time.Second) {
		t.Fatal("idle barrier never executed — orphaned")
	}
	dmu.Lock()
	defer dmu.Unlock()
	if (*deq)[0].ID != "c1" || !(*deq)[0].Executed {
		t.Fatalf("expected executed barrier c1, got %+v", *deq)
	}
	if len(fa.PendingSteers()) != 0 {
		t.Fatalf("barrier still queued: %+v", fa.PendingSteers())
	}
}

// Strict send order: message → /compact → message. The steer before the barrier
// stays queued for the current run (not tested here), the barrier runs at idle,
// and the trailing steer starts a fresh run via SendItems.
func TestPump_BarrierThenTrailingSteer(t *testing.T) {
	b := NewLocalBus()
	defer b.Close()
	fa := &fakeAgent{}
	sctx := newTestSessionContextWithState(b, fa)
	RegisterHandlers(sctx)

	// Queue: barrier /compact, then a trailing steer.
	fa.Steer(core.SteerItem{ID: "c1", Text: "/compact", Command: "/compact"})
	fa.Steer(core.SteerItem{ID: "s2", Text: "after compact"})

	requestPump(sctx)
	b.Drain(2 * time.Second)

	// Poll until the trailing steer was delivered as a fresh run.
	deadline := time.After(2 * time.Second)
	for {
		fa.mu.Lock()
		n := len(fa.sentItems)
		fa.mu.Unlock()
		if n >= 1 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("trailing steer never delivered after barrier")
		case <-time.After(5 * time.Millisecond):
		}
	}
	fa.mu.Lock()
	defer fa.mu.Unlock()
	if fa.sentItems[0].ID != "s2" {
		t.Fatalf("expected trailing steer s2 delivered, got %+v", fa.sentItems)
	}
}

// Order under the asynchronous compact: a queued /compact barrier now returns
// from Bus.Execute as soon as it is accepted, so the pump could pop it and
// deliver the message behind it while the compaction is still running — the
// message would reach a model whose context is being rewritten. The state
// machine prevents it: the barrier leaves the session running, so the pump
// abstains until the compaction's own CompactionEnded + requestPump.
func TestPump_TrailingSteerWaitsForAsyncCompact(t *testing.T) {
	b := NewLocalBus()
	defer b.Close()
	release := make(chan struct{})
	entered := make(chan struct{})
	fa := &fakeAgent{}
	fa.compactHook = func() {
		close(entered)
		<-release
	}
	sctx := newTestSessionContextWithState(b, fa)
	RegisterHandlers(sctx)
	ended, emu := collect[CompactionEnded](b)

	fa.Steer(core.SteerItem{ID: "c1", Text: "/compact", Command: "/compact"})
	fa.Steer(core.SteerItem{ID: "s2", Text: "after compact"})

	requestPump(sctx)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the barrier never started the compaction")
	}
	// Compaction in flight: the trailing message must NOT have been delivered.
	b.Drain(200 * time.Millisecond)
	fa.mu.Lock()
	delivered := len(fa.sentItems)
	fa.mu.Unlock()
	if delivered != 0 {
		t.Fatalf("trailing steer delivered mid-compaction: %+v", fa.sentItems)
	}

	close(release)
	if !waitForLen(b, ended, emu, 1, 2*time.Second) {
		t.Fatal("compaction never ended")
	}
	deadline := time.After(2 * time.Second)
	for {
		fa.mu.Lock()
		n := len(fa.sentItems)
		fa.mu.Unlock()
		if n >= 1 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("trailing steer never delivered after the compaction finished")
		case <-time.After(5 * time.Millisecond):
		}
	}
	fa.mu.Lock()
	defer fa.mu.Unlock()
	if fa.sentItems[0].ID != "s2" {
		t.Fatalf("expected trailing steer s2 delivered, got %+v", fa.sentItems)
	}
}

// A barrier is only executed when the session is idle: if a run is in flight the
// pump defers, then runs once the session returns to idle.
func TestPump_DefersWhileRunning(t *testing.T) {
	b := NewLocalBus()
	defer b.Close()
	fa := &fakeAgent{}
	sctx := newTestSessionContextWithState(b, fa)
	RegisterHandlers(sctx)
	// Move to running.
	if err := sctx.State.Transition(StateRunning); err != nil {
		t.Fatal(err)
	}

	deq, dmu := collect[CommandDequeued](b)
	fa.Steer(core.SteerItem{ID: "c1", Text: "/compact", Command: "/compact"})

	requestPump(sctx)
	b.Drain(time.Second)

	dmu.Lock()
	if len(*deq) != 0 {
		dmu.Unlock()
		t.Fatalf("barrier ran while session busy: %+v", *deq)
	}
	dmu.Unlock()
	if len(fa.PendingSteers()) != 1 {
		t.Fatalf("barrier should still be queued while busy, got %+v", fa.PendingSteers())
	}

	// Return to idle and pump again.
	if err := sctx.State.Transition(StateIdle); err != nil {
		t.Fatal(err)
	}
	requestPump(sctx)
	if !waitForLen(b, deq, dmu, 1, 2*time.Second) {
		t.Fatal("barrier should run once idle")
	}

	dmu.Lock()
	defer dmu.Unlock()
	if len(*deq) != 1 {
		t.Fatalf("barrier should run once idle, got %+v", *deq)
	}
}

// Concurrent idle signals must not spawn overlapping pumps that double-execute a
// barrier. popBarrier makes execution single-winner; this drives many pumps
// concurrently and asserts exactly one execution.
func TestPump_CoalescesConcurrentSignals(t *testing.T) {
	b := NewLocalBus()
	defer b.Close()
	fa := &fakeAgent{}
	sctx := newTestSessionContextWithState(b, fa)
	RegisterHandlers(sctx)

	deq, dmu := collect[CommandDequeued](b)
	fa.Steer(core.SteerItem{ID: "c1", Text: "/clear", Command: "/clear"})

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			requestPump(sctx)
		}()
	}
	wg.Wait()
	if !waitForLen(b, deq, dmu, 1, 2*time.Second) {
		t.Fatal("barrier never executed")
	}
	// Give any erroneously-spawned second pump a chance to double-execute.
	b.Drain(200 * time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	b.Drain(200 * time.Millisecond)

	dmu.Lock()
	defer dmu.Unlock()
	if len(*deq) != 1 {
		t.Fatalf("expected exactly one barrier execution, got %d: %+v", len(*deq), *deq)
	}
}

// An empty queue is a no-op: the pump returns without side effects.
func TestPump_EmptyQueueNoop(t *testing.T) {
	b := NewLocalBus()
	defer b.Close()
	fa := &fakeAgent{}
	sctx := newTestSessionContextWithState(b, fa)
	RegisterHandlers(sctx)

	deq, dmu := collect[CommandDequeued](b)
	requestPump(sctx)
	b.Drain(time.Second)

	dmu.Lock()
	defer dmu.Unlock()
	if len(*deq) != 0 {
		t.Fatalf("empty queue produced events: %+v", *deq)
	}
}

// INV-2 producer gate: a user SendPrompt that arrives while the queue is
// non-empty must NOT start a run (which would jump ahead of the queued item);
// it is converted into a steer at the tail of the queue.
func TestPump_SendPromptGatedWhenQueueNonEmpty(t *testing.T) {
	b := NewLocalBus()
	defer b.Close()
	// The barrier's compaction is held, so the queue is observed at a fixed
	// point: once it is released the pump legitimately drains it.
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	releaseCompact := func() { once.Do(func() { close(release) }) }
	defer releaseCompact()
	fa := &fakeAgent{compactHook: func() { close(entered); <-release }}
	sctx := newTestSessionContextWithState(b, fa)
	RegisterHandlers(sctx)

	// A barrier is already queued (e.g. /compact issued mid-run).
	fa.Steer(core.SteerItem{ID: "c1", Text: "/compact", Command: "/compact"})

	if err := b.Execute(SendPrompt{Text: "later message"}); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("pump did not reach the barrier")
	}

	// The prompt must not have started a run: it waits behind the barrier.
	if fa.wasSendCalled() {
		t.Fatal("SendPrompt started a run despite a non-empty queue (jumped the barrier)")
	}
	pending := fa.PendingSteers()
	if len(pending) == 0 || pending[len(pending)-1].Text != "later message" {
		t.Fatalf("expected the prompt queued behind the barrier, got %+v", pending)
	}
	if pending[len(pending)-1].IsBarrier() {
		t.Fatal("the gated prompt must be a steer, not a barrier")
	}

	// Released, the barrier's work runs first and the steer is delivered by
	// the queue, never as a direct run.
	releaseCompact()
	deadline := time.Now().Add(5 * time.Second)
	for {
		fa.mu.Lock()
		delivered := len(fa.sentItems) == 1 && fa.sentItems[0].Text == "later message"
		fa.mu.Unlock()
		if delivered {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the gated steer was not delivered after the barrier")
		}
		time.Sleep(time.Millisecond)
	}
	if fa.wasSendCalled() || !fa.wasCompactCalled() {
		t.Fatalf("direct run=%v compact=%v, want false, true", fa.wasSendCalled(), fa.wasCompactCalled())
	}
}

// An internal prompt (goal relaunch / auto-verify) is exempt from the gate: it
// starts its run even with items queued, since it is the machinery the queue is
// waiting on.
func TestPump_InternalPromptExemptFromGate(t *testing.T) {
	b := NewLocalBus()
	defer b.Close()
	fa := &fakeAgent{}
	sctx := newTestSessionContextWithState(b, fa)
	RegisterHandlers(sctx)

	fa.Steer(core.SteerItem{ID: "c1", Text: "/compact", Command: "/compact"})

	if err := b.Execute(SendPrompt{Text: "goal turn", Custom: map[string]any{"source": "goal"}}); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !fa.wasSendCalled() {
		time.Sleep(5 * time.Millisecond)
	}
	if !fa.wasSendCalled() {
		t.Fatal("internal (goal) prompt should be exempt from the queue gate and start its run")
	}
}

// Stress the strict-order window: with a barrier queued and repeated idle
// signals racing concurrent user SendPrompts, no user prompt may ever start a
// run ahead of the barrier. Any prompt that arrives while the queue is
// non-empty must land behind it (INV-2), and the pump is the only consumer.
func TestPump_StrictOrderUnderRace(t *testing.T) {
	for iter := 0; iter < 50; iter++ {
		b := NewLocalBus()
		fa := &fakeAgent{}
		sctx := newTestSessionContextWithState(b, fa)
		RegisterHandlers(sctx)

		// Block the compact so the barrier occupies the session while the racing
		// SendPrompt tries to sneak in.
		compactGate := make(chan struct{})
		fa.compactHook = func() { <-compactGate }

		fa.Steer(core.SteerItem{ID: "c1", Text: "/compact", Command: "/compact"})

		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); requestPump(sctx) }()
		go func() { defer wg.Done(); _ = b.Execute(SendPrompt{Text: "racer"}) }()

		// Let the race resolve, then release the compact.
		time.Sleep(2 * time.Millisecond)
		close(compactGate)
		wg.Wait()
		b.Drain(2 * time.Second)

		// The racer must never have started a run before the barrier: since the
		// barrier held the session, SendPrompt either saw the non-empty queue
		// (gated → steer) or a busy state (transition failed). Either way, Send
		// must not have been invoked with "racer" ahead of the compact.
		if fa.getSendPrompt() == "racer" && !fa.wasCompactCalled() {
			b.Close()
			t.Fatalf("iter %d: racer ran before the barrier compact", iter)
		}
		b.Close()
	}
}

// A client reconnecting the instant it sees a Steered event must find that
// steer in the history snapshot it then fetches. The announcement is published
// from the agent's post-append hook precisely so the two can overlap but never
// both miss it; announcing before the append (as launchQueuedSteers used to)
// left a window where a reconnect cut covered the event while the snapshot
// still predated the message — the steer vanished until a reload.
//
// The subscriber below IS that reconnect: it reads the display history the
// moment the event arrives, with no sleeps.
func TestPump_SteeredAnnouncedOnlyAfterAppend(t *testing.T) {
	b := NewLocalBus()
	defer b.Close()
	fa := &fakeAgent{}
	sctx := newTestSessionContextWithState(b, fa)
	RegisterHandlers(sctx)

	type snapshot struct {
		msgID     string
		inHistory bool
	}
	seen := make(chan snapshot, 4)
	b.Subscribe(func(e Steered) {
		found := false
		msgs, _ := QueryTyped[GetDisplayMessages, []core.AgentMessage](b, GetDisplayMessages{})
		for _, m := range msgs {
			if m.MsgID == e.MsgID {
				found = true
			}
		}
		seen <- snapshot{msgID: e.MsgID, inHistory: found}
	})

	// A barrier followed by a steer: the pump executes the barrier, then starts
	// a fresh run for the trailing steer via SendItems.
	fa.Steer(core.SteerItem{ID: "c1", Text: "/compact", Command: "/compact"})
	fa.Steer(core.SteerItem{ID: "s1", Text: "y ahora esto"})

	requestPump(sctx)

	select {
	case got := <-seen:
		if got.msgID == "" {
			t.Fatal("Steered carried an empty MsgID")
		}
		if !got.inHistory {
			t.Fatal("a client reconnecting on Steered would not find the steer in history")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the trailing steer was never announced")
	}
}

func TestPump_RestartPromptBatchExcludesAPIBackup(t *testing.T) {
	marked := core.SteerItem{Text: "moa restarted", Custom: map[string]any{core.CustomNoAPIBackup: true}}
	typed := core.SteerItem{Text: "use the key"}
	if !excludesAPIBackup([]core.SteerItem{marked}) {
		t.Fatal("a queued restart note started a run that may be paid with the API key")
	}
	if excludesAPIBackup([]core.SteerItem{marked, typed}) {
		t.Fatal("a batch with a message someone typed must be paid as usual")
	}
	if excludesAPIBackup(nil) {
		t.Fatal("an empty batch excludes nothing")
	}
}
