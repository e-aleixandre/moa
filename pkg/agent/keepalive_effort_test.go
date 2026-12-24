package agent

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestKeepAliveEffortChangePreservesIdleSnapshot(t *testing.T) {
	h := newKAHarness(t, core.KeepAliveRoleOwner, 250_000, "1h")
	h.prov.responseEffort = true
	h.send("hello")
	for _, level := range []string{"medium", "high", "low"} {
		if err := h.agent.SetThinkingLevel(level); err != nil {
			t.Fatal(err)
		}
	}
	h.advance(55 * time.Minute)
	if h.prov.pingCount() != 1 {
		t.Fatal("compatible change lost the ping")
	}
	h.prov.mu.Lock()
	ping, original := h.prov.pings[0], h.prov.streams[0]
	h.prov.mu.Unlock()
	if ping.Options.ThinkingLevel != "high" || !reflect.DeepEqual(ping.Messages, original.Messages) {
		t.Fatalf("ping did not preserve the original request: %+v", ping.Options)
	}
	h.send("wake")
	h.prov.mu.Lock()
	wakeLevel := h.prov.streams[1].Options.ThinkingLevel
	h.prov.mu.Unlock()
	if wakeLevel != "low" {
		t.Fatalf("next request effort = %q, want low", wakeLevel)
	}
	if wakes := h.eventsOf(KeepAliveWake); len(wakes) != 1 || wakes[0].Pings != 1 {
		t.Fatalf("wake did not account for the preserved ping: %+v", wakes)
	}
}

func TestKeepAliveCompatibleEffortChangeKeepsPendingDispatch(t *testing.T) {
	h, entered, release, arrived, finished := reviewWireSetup(t, "auth")
	h.prov.responseEffort = true
	h.send("hello")
	h.clock.advance(4*time.Minute+30*time.Second, nil)
	ctx := criticalReceive(t, entered, "pending prewarm")
	if err := h.agent.SetThinkingLevel("low"); err != nil {
		t.Fatal(err)
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("compatible effort canceled the ping: %v", err)
	}
	release()
	if err := criticalReceive(t, finished, "prewarm completion"); err != nil {
		t.Fatal(err)
	}
	_ = criticalReceive(t, arrived, "loopback prewarm")
}

func TestKeepAliveOffStillCancelsPendingDispatchWithEffortMetadata(t *testing.T) {
	h, entered, release, arrived, finished := reviewWireSetup(t, "auth")
	h.prov.responseEffort = true
	h.send("hello")
	h.clock.advance(4*time.Minute+30*time.Second, nil)
	ctx := criticalReceive(t, entered, "pending prewarm")
	if err := h.agent.SetThinkingLevel("off"); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != context.Canceled {
		t.Fatalf("off did not cancel ping: %v", ctx.Err())
	}
	release()
	_ = criticalReceive(t, finished, "canceled prewarm")
	select {
	case <-arrived:
		t.Fatal("canceled ping reached the server")
	default:
	}
}
