package serve

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/owner"
)

func TestSessionInfoContextNote(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		info SessionInfo
		want string
	}{
		{"cold with context", SessionInfo{Model: "gpt-6.3-astra", ContextPercent: 50, ContextWindow: 370_000, CacheExpiresAt: now.Add(-time.Minute)},
			"gpt-6.3-astra · ~185k ctx · cache cold"},
		{"warm", SessionInfo{Model: "opus", ContextPercent: 10, ContextWindow: 200_000, CacheExpiresAt: now.Add(time.Minute)},
			"opus · ~20k ctx · cache warm"},
		{"no cache window known", SessionInfo{Model: "grok", ContextPercent: 10, ContextWindow: 200_000}, "grok · ~20k ctx"},
		{"unknown context is not zero", SessionInfo{Model: "opus", ContextPercent: -1, ContextWindow: 200_000, CacheExpiresAt: now.Add(time.Minute)},
			"opus · cache warm"},
		{"saved session: model only", SessionInfo{Model: "opus", State: StateSaved}, "opus"},
		{"nothing known", SessionInfo{}, ""},
	}
	for _, c := range cases {
		if got := c.info.contextNote(now); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestReportsMessageCarriesConversationNote(t *testing.T) {
	cold := owner.Report{ID: "r1", SessionID: "s1", Status: callbackStatusDone, Model: "gpt-6.3-astra", ContextTokens: 185_000,
		CacheExpiresAtMs: time.Now().Add(-time.Minute).UnixMilli()}
	warm := cold
	warm.ID, warm.CacheExpiresAtMs = "r2", time.Now().Add(time.Hour).UnixMilli()
	bare := owner.Report{ID: "r3", SessionID: "s3", Status: callbackStatusDone}

	if out := reportsMessage(owner.Owner{}, []owner.Report{cold}); !strings.Contains(out, "conversation: gpt-6.3-astra · ~185k ctx · cache cold\n") {
		t.Errorf("cold report lacks the note:\n%s", out)
	}
	if out := reportsMessage(owner.Owner{}, []owner.Report{warm}); !strings.Contains(out, "conversation: gpt-6.3-astra · ~185k ctx · cache warm\n") {
		t.Errorf("warm report lacks the note:\n%s", out)
	}
	if out := reportsMessage(owner.Owner{}, []owner.Report{bare}); strings.Contains(out, "conversation:") {
		t.Errorf("a report with no data must not invent a conversation line:\n%s", out)
	}
}

func TestRosterShowsCacheNote(t *testing.T) {
	ctx := context.Background()
	mgr := newOwnerTestManager(t, ctx)
	root := t.TempDir()
	_, ownerSess := ownerWithSession(t, mgr, root, "Winerim")
	child, err := mgr.CreateSession(CreateOpts{CWD: root, Title: "work"})
	if err != nil {
		t.Fatal(err)
	}
	before := toolText(runSessionsTool(t, ownerSess, map[string]any{"action": "list"}))
	if strings.Contains(before, "cache ") {
		t.Fatalf("no request yet: the roster must not claim a cache state:\n%s", before)
	}
	provider := findInfo(t, mgr, child.ID).Provider
	if cacheWindow(provider, time.Hour) == 0 {
		t.Skipf("test provider %q has no known cache window", provider)
	}
	child.mu.Lock()
	child.lastRunAt, child.lastRunProvider = time.Now().Add(-3*time.Hour), provider
	child.mu.Unlock()
	if out := toolText(runSessionsTool(t, ownerSess, map[string]any{"action": "list"})); !strings.Contains(out, "cache cold") {
		t.Fatalf("roster lacks cache cold:\n%s", out)
	}
}

// A report queued while the owner was busy keeps the expiry it was written
// with; a keep-alive ping since then must win when it is delivered.
func TestQueuedReportFollowsLiveCacheExpiry(t *testing.T) {
	ctx := context.Background()
	mgr := newOwnerTestManager(t, ctx)
	root := t.TempDir()
	child, err := mgr.CreateSession(CreateOpts{CWD: root, Title: "work"})
	if err != nil {
		t.Fatal(err)
	}
	provider := findInfo(t, mgr, child.ID).Provider
	if cacheWindow(provider, time.Hour) == 0 {
		t.Skipf("test provider %q has no known cache window", provider)
	}
	child.mu.Lock()
	child.lastRunAt, child.lastRunProvider = time.Now(), provider // a ping just refreshed it
	child.mu.Unlock()

	stale := owner.Report{ID: "r1", SessionID: child.ID, Status: callbackStatusDone, Model: "m", ContextTokens: 100_000,
		CacheExpiresAtMs: time.Now().Add(-time.Minute).UnixMilli()}
	if out := reportsMessage(owner.Owner{}, []owner.Report{stale}); !strings.Contains(out, "cache cold") {
		t.Fatalf("precondition: the stored expiry reads cold:\n%s", out)
	}
	got := mgr.withLiveCache([]owner.Report{stale})
	if out := reportsMessage(owner.Owner{}, got); !strings.Contains(out, "cache warm") {
		t.Errorf("delivered report ignores the live expiry:\n%s", out)
	}
	if stale.CacheExpiresAtMs > time.Now().UnixMilli() {
		t.Error("withLiveCache mutated the queued report")
	}
	// A session that is gone keeps the stored value.
	gone := stale
	gone.SessionID = "no-such-session"
	if got := mgr.withLiveCache([]owner.Report{gone}); got[0].CacheExpiresAtMs != gone.CacheExpiresAtMs {
		t.Error("unknown session changed the stored expiry")
	}
}
