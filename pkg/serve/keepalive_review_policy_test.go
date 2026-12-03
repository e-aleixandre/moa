package serve

import (
	"context"
	"encoding/json"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/tasks"
	"math"
	"testing"
	"time"
)

func TestReviewPingCostPersistsAndResumeDoesNotPing(t *testing.T) {
	h := newKAServe(t, allKA())
	before := sessionCostOf(t, h.sess)
	msgsBefore, _ := json.Marshal(h.sess.runtime.Context().Agent.Messages())
	h.advance(56 * time.Minute)
	// The ping is charged at once; it reaches disk with the next save that
	// happens anyway (here the close), not with a rewrite of its own.
	pollUntil(t, 3*time.Second, "ping charged to the session", func() bool {
		return sessionCostOf(t, h.sess) > before
	})
	after := sessionCostOf(t, h.sess)
	if got := h.sess.info().KeepAlive; got == nil || math.Abs(after-before-got.CostUSD) > 1e-9 {
		t.Fatalf("cost not isolated: before=%v after=%v keepalive=%+v", before, after, got)
	}
	msgsAfter, _ := json.Marshal(h.sess.runtime.Context().Agent.Messages())
	if string(msgsBefore) != string(msgsAfter) {
		t.Fatal("ping modified history")
	}
	id := h.sess.ID
	closeWhenQuiet(t, h.mgr, id)
	if v, ok := diskSessionCost(t, h.mgr, id); !ok || math.Abs(asFloat(v)-after) > 1e-9 {
		t.Fatalf("saved cost after close=%v want %v", v, after)
	}
	h.advance(3 * time.Hour)
	if n := h.prov.pingCount(); n != 1 {
		t.Fatalf("pings after close=%d want 1", n)
	}
	resumed, err := h.mgr.ResumeSession(id)
	if err != nil {
		t.Fatal(err)
	}
	if got := sessionCostOf(t, resumed); math.Abs(got-after) > 1e-9 {
		t.Fatalf("resume cost=%v want %v", got, after)
	}
	h.advance(3 * time.Hour)
	if n := h.prov.pingCount(); n != 1 {
		t.Fatalf("pings after resume without real send=%d want 1", n)
	}
	t.Logf("ping increment=%0.8f durable; history unchanged; close/resume adds no pings", after-before)
}

func TestReviewKnownScheduledSessionMustNotPing(t *testing.T) {
	h := newKAServe(t, allKA())
	mkTemplate(t, h.mgr.tasks, "known future wake", onceAt(time.Now().Add(15*time.Hour), toSession(h.sess.ID), tasks.Delivery{}))
	records, err := h.mgr.sessionScheduled(context.Background(), h.sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("setup: known schedules=%d want 1", len(records))
	}
	h.advance(56 * time.Minute)
	if got := h.prov.pingCount(); got != 0 {
		t.Fatalf("known-scheduled session sent %d ping(s), policy requires none", got)
	}
}

func asFloat(v any) float64 {
	f, ok := v.(float64)
	if !ok {
		return math.NaN()
	}
	return f
}

// A keep-alive ping is not activity: closing a session whose only change
// since its last save is pings saves their cost without moving the session's
// updated time, so it does not rise in the recent list
// (decisions/rendimiento-continuo).
func TestPingOnlyCloseKeepsUpdated(t *testing.T) {
	h := newKAServe(t, allKA())
	id := h.sess.ID
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !h.sess.runtime.WaitSettled(ctx) {
		t.Fatal("run did not settle")
	}
	h.sess.runtime.Bus.Drain(5 * time.Second)
	before, _, err := session.FindSession(h.mgr.sessionBaseDir, id)
	if err != nil {
		t.Fatal(err)
	}
	cost := sessionCostOf(t, h.sess)
	h.advance(56 * time.Minute)
	pollUntil(t, 3*time.Second, "ping charged to the session", func() bool {
		return sessionCostOf(t, h.sess) > cost
	})
	after := sessionCostOf(t, h.sess)
	closeWhenQuiet(t, h.mgr, id)
	saved, _, err := session.FindSession(h.mgr.sessionBaseDir, id)
	if err != nil {
		t.Fatal(err)
	}
	if v := asFloat(saved.Metadata[session.MetaSessionCostUSD]); math.Abs(v-after) > 1e-9 {
		t.Fatalf("saved cost after close=%v want %v", v, after)
	}
	if len(before.Entries) == 0 || len(saved.Entries) != len(before.Entries) {
		t.Fatalf("fixture: %d entries saved before the ping, %d after", len(before.Entries), len(saved.Entries))
	}
	if !saved.Updated.Equal(before.Updated) {
		t.Fatalf("closing after pings moved updated from %v to %v", before.Updated, saved.Updated)
	}
}
