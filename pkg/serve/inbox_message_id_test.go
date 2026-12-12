package serve

import (
	"context"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/events"
)

// eventMessageID is the MsgID of the transcript message an event became.
func eventMessageID(sess *ManagedSession, eventID string) string {
	for _, msg := range sess.History() {
		if msg.Custom["source"] == "event" && msg.Custom["id"] == eventID {
			return msg.MsgID
		}
	}
	return ""
}

func assertRoutedToMessage(t *testing.T, mgr *Manager, sess *ManagedSession, routed events.Event) {
	t.Helper()
	if routed.State != events.StateRouted || routed.RoutedTo != sess.ID {
		t.Fatalf("routed = %+v, want routed to %s", routed, sess.ID)
	}
	if routed.MessageID == "" {
		t.Fatal("routed event has no message_id")
	}
	pollUntil(t, 5*time.Second, "event message in the transcript", func() bool {
		return eventMessageID(sess, routed.ID) != ""
	})
	if got := eventMessageID(sess, routed.ID); got != routed.MessageID {
		t.Fatalf("transcript MsgID = %q, stored message_id = %q", got, routed.MessageID)
	}
	if stored, _ := mgr.events.Get(routed.ID); stored.MessageID != routed.MessageID {
		t.Fatalf("persisted message_id = %q, want %q", stored.MessageID, routed.MessageID)
	}
}

// Idle session, autorun off: the event is appended without a turn.
func TestRoutedEventRecordsAppendedMessageID(t *testing.T) {
	mgr, sess := newInjectSession(t)
	ev, _, err := mgr.events.Add(events.Event{Source: "ci", Title: "ping"})
	if err != nil {
		t.Fatal(err)
	}
	routed, err := mgr.routeEventTo(ev, sess.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	assertRoutedToMessage(t, mgr, sess, routed)
}

// Idle session, manual route: the event starts a turn as a prompt.
func TestRoutedEventRecordsPromptMessageID(t *testing.T) {
	mgr, sess := newInjectSession(t)
	ev, _, err := mgr.events.Add(events.Event{Source: "ci", Title: "ping"})
	if err != nil {
		t.Fatal(err)
	}
	routed, err := mgr.RouteEvent(ev.ID, sess.ID, false, "", "")
	if err != nil {
		t.Fatal(err)
	}
	assertRoutedToMessage(t, mgr, sess, routed)
}

// Working session: the event is steered, and the queue delivers it later under
// the ID recorded when it was routed.
func TestRoutedEventRecordsSteeredMessageID(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	prov := newMockProvider(func(ctx context.Context, _ core.Request) (<-chan core.AssistantEvent, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
			return simpleResponse("working"), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	mgr := newTestManager(t, ctx, prov)
	sess, err := mgr.CreateSession(CreateOpts{CWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.runtime.Bus.Execute(bus.SendPrompt{Text: "work"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("run did not start")
	}
	ev, _, err := mgr.events.Add(events.Event{Source: "ci", Title: "build failed"})
	if err != nil {
		t.Fatal(err)
	}
	routed, err := mgr.RouteEvent(ev.ID, sess.ID, false, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if eventMessageID(sess, ev.ID) != "" {
		t.Fatal("steer was delivered before the run let it in")
	}
	if !mgr.eventResponse(routed).Queued {
		t.Fatal("jump was offered before the event reached history")
	}
	close(release)
	assertRoutedToMessage(t, mgr, sess, routed)
	if mgr.eventResponse(routed).Queued {
		t.Fatal("jump remains blocked after delivery")
	}
}

// An idle session with a pending queue takes the event on the queue rail too:
// it lands behind the queued item, under the recorded ID.
func TestRoutedEventRecordsQueuedMessageID(t *testing.T) {
	mgr, sess := newInjectSession(t)
	sess.runtime.State.ForceState(bus.StateRunning) // hold the queue
	if err := sess.runtime.Bus.Execute(bus.SteerAgent{ID: "ahead", Text: "first"}); err != nil {
		t.Fatal(err)
	}
	sess.runtime.State.ForceState(bus.StateIdle)
	ev, _, err := mgr.events.Add(events.Event{Source: "ci", Title: "ping", Autorun: true})
	if err != nil {
		t.Fatal(err)
	}
	routed, err := mgr.routeEventTo(ev, sess.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	// Kick the pump the way a steer into an idle session does.
	if err := sess.runtime.Bus.Execute(bus.SteerAgent{ID: "kick", Text: "after"}); err != nil {
		t.Fatal(err)
	}
	assertRoutedToMessage(t, mgr, sess, routed)
}

// An owner's conversation follows the same rails and records the ID as well.
func TestRoutedOwnerEventRecordsMessageID(t *testing.T) {
	mgr := newOwnerTestManager(t, context.Background())
	info, ownerSess := ownerWithSession(t, mgr, t.TempDir(), "Winerim")
	ev, _, err := mgr.events.Add(events.Event{Source: "ci", Title: "build ok"})
	if err != nil {
		t.Fatal(err)
	}
	routed, err := mgr.RouteEventToOwner(ev.ID, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertRoutedToMessage(t, mgr, ownerSess, routed)
}

// A busy owner with autorun takes the event as a steer; the ID is recorded
// before the queue delivers it.
func TestRoutedBusyOwnerEventRecordsSteerMessageID(t *testing.T) {
	mgr := newOwnerTestManager(t, context.Background())
	info, ownerSess := ownerWithSession(t, mgr, t.TempDir(), "Winerim")
	ownerSess.runtime.State.ForceState(bus.StateRunning)
	t.Cleanup(func() { ownerSess.runtime.State.ForceState(bus.StateIdle) })
	ev, _, err := mgr.events.Add(events.Event{Source: "ci", Title: "build failed"})
	if err != nil {
		t.Fatal(err)
	}
	routed, err := mgr.routeEventToOwner(ev, info.SessionID, true)
	if err != nil {
		t.Fatal(err)
	}
	if routed.State != events.StateRouted || routed.MessageID == "" {
		t.Fatalf("routed = %+v, want routed with a message_id", routed)
	}
	ownerSess.runtime.State.ForceState(bus.StateIdle)
	if err := ownerSess.runtime.Bus.Execute(bus.SteerAgent{ID: "kick", Text: "after"}); err != nil {
		t.Fatal(err)
	}
	assertRoutedToMessage(t, mgr, ownerSess, routed)
}
