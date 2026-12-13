package serve

import (
	"context"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/usage"
)

func TestOpenAIUsageCacheObservesRateLimitAcrossSessions(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := t.TempDir()
	provider := newMockProvider(func(_ context.Context, _ core.Request) (<-chan core.AssistantEvent, error) {
		ch := make(chan core.AssistantEvent, 8)
		go func() {
			defer close(ch)
			ch <- core.AssistantEvent{Type: core.ProviderEventRateLimit, RateLimit: &core.RateLimit{FiveHourUtil: 0.4, SevenDayUtil: 0.51, FiveHourResetAt: 1800000000, SevenDayResetAt: 1800200000}}
			for event := range simpleResponse("done") {
				ch <- event
			}
		}()
		return ch, nil
	})
	mgr := newTestManagerWithRoot(t, ctx, provider, root)
	mgr.usagePoller = &usage.MultiPoller{}

	sess, err := mgr.CreateSession(CreateOpts{CWD: root, Model: "openai/gpt-5.6-sol"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := mgr.Send(sess.ID, "hello", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, time.Second, "OpenAI usage observed", func() bool {
		snap, _ := mgr.usagePoller.GetProvider(context.Background(), "openai")
		return snap != nil && snap.FiveHour != nil && snap.SevenDay != nil
	})

	snap, _ := mgr.usagePoller.GetProvider(context.Background(), "openai")
	if snap.FiveHour.Utilization != 40 || snap.SevenDay.Utilization != 51 {
		t.Errorf("OpenAI windows = (%v, %v), want (40, 51)", snap.FiveHour.Utilization, snap.SevenDay.Utilization)
	}
	if snap.FiveHour.ResetsAt.Unix() != 1800000000 || snap.SevenDay.ResetsAt.Unix() != 1800200000 || len(snap.Quotas) != 2 {
		t.Fatalf("OpenAI reset times not projected: %+v", snap)
	}
	for i, w := range []*usage.Window{snap.FiveHour, snap.SevenDay} {
		if end := snap.Quotas[i].PeriodEnd; end == nil || !end.Equal(w.ResetsAt) {
			t.Errorf("quota %d end = %v, want %v", i, end, w.ResetsAt)
		}
	}
}

func TestOpenAIUsageLiveResets(t *testing.T) {
	rl := core.RateLimit{FiveHourResetAt: 1800000000, SevenDayResetAt: 1800200000}
	event, ok := wsEventFromBus(bus.RateLimitUpdated{Provider: "openai", RateLimit: rl})
	data, typed := event.Data.(RateLimitData)
	if !ok || !typed || data.FiveHourResetAt != rl.FiveHourResetAt || data.SevenDayResetAt != rl.SevenDayResetAt {
		t.Fatalf("live rate limit: %+v", event)
	}
}
