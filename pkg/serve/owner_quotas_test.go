package serve

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/usage"
)

func f64(v float64) *float64 { return &v }

func quotaSnap(provider string, fetched time.Time, quotas ...usage.Quota) *usage.Snapshot {
	return &usage.Snapshot{Provider: provider, Quotas: quotas, FetchedAt: fetched}
}

// primedPoller returns a poller whose cache already holds snap; the fetcher
// fails the test if anything reads it again (list/new must never fetch).
func primedPoller(t *testing.T, snap *usage.Snapshot, reads *int, mu *sync.Mutex) *usage.Poller {
	t.Helper()
	p := usage.NewProviderPollerWithInterval(
		func(context.Context) (string, bool, error) { return "tok", true, nil },
		func(context.Context, *http.Client, string) (*usage.Snapshot, error) {
			mu.Lock()
			*reads++
			mu.Unlock()
			return snap, nil
		}, time.Hour)
	if _, err := p.Get(context.Background()); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestQuotasLineFormats(t *testing.T) {
	reset := time.Date(2026, 12, 17, 14, 0, 0, 0, time.Local) // Thursday
	var reads int
	var mu sync.Mutex
	week := usage.Quota{ID: "seven_day", Label: "week", PeriodKind: "week", Utilization: f64(84.4), PeriodEnd: &reset}
	five := usage.Quota{ID: "five_hour", Label: "5h", PeriodKind: "five_hour", Utilization: f64(12)}

	t.Run("omitted without data", func(t *testing.T) {
		mgr := &Manager{usagePoller: &usage.MultiPoller{}}
		if got := mgr.quotasLine(); got != "" {
			t.Fatalf("line = %q, want empty", got)
		}
		if got := (&Manager{}).quotasLine(); got != "" {
			t.Fatalf("nil poller line = %q", got)
		}
	})
	t.Run("one provider, reset on the weekly window", func(t *testing.T) {
		mgr := &Manager{usagePoller: &usage.MultiPoller{Pollers: map[string]*usage.Poller{
			"anthropic": primedPoller(t, quotaSnap("anthropic", time.Now(), five, week), &reads, &mu),
		}}}
		want := "Quotas: anthropic 5h 12% · wk 84% (resets Thu 14:00)"
		if got := mgr.quotasLine(); got != want {
			t.Fatalf("line = %q, want %q", got, want)
		}
	})
	t.Run("several providers; unread and zero-less ones omitted", func(t *testing.T) {
		mp := &usage.MultiPoller{Pollers: map[string]*usage.Poller{
			"anthropic": primedPoller(t, quotaSnap("anthropic", time.Now(), week), &reads, &mu),
			"gemini":    primedPoller(t, quotaSnap("gemini", time.Now(), usage.Quota{ID: "w", Label: "week", PeriodKind: "week", Utilization: f64(18)}), &reads, &mu),
			"xai":       usage.NewProviderPoller(func(context.Context) (string, bool, error) { return "", false, nil }, nil),
		}}
		mp.ObserveRateLimit("openai", "oauth", 0.3, 0.31)
		mgr := &Manager{usagePoller: mp}
		want := "Quotas: anthropic wk 84% (resets Thu 14:00) | gemini wk 18% | openai 5h 30% · wk 31%"
		if got := mgr.quotasLine(); got != want {
			t.Fatalf("line = %q, want %q", got, want)
		}
	})
	t.Run("a real zero is kept", func(t *testing.T) {
		mgr := &Manager{usagePoller: &usage.MultiPoller{Pollers: map[string]*usage.Poller{
			"gemini": primedPoller(t, quotaSnap("gemini", time.Now(), usage.Quota{ID: "w", Label: "week", PeriodKind: "week", Utilization: f64(0)}), &reads, &mu),
		}}}
		if got := mgr.quotasLine(); got != "Quotas: gemini wk 0%" {
			t.Fatalf("line = %q", got)
		}
	})
	t.Run("multi-account anthropic names accounts by position, never by label", func(t *testing.T) {
		acc := &usage.AccountPollers{New: func(key string) *usage.Poller {
			s := quotaSnap("anthropic", time.Now(), five)
			if key == "g2" {
				s = quotaSnap("anthropic", time.Now(), usage.Quota{ID: "five_hour", Label: "5h", PeriodKind: "five_hour", Utilization: f64(77)}, week)
			}
			return primedPoller(t, s, &reads, &mu)
		}}
		for _, k := range []string{"g1", "g2"} {
			if _, err := acc.Get(context.Background(), k); err != nil {
				t.Fatal(err)
			}
		}
		mgr := &Manager{usagePoller: &usage.MultiPoller{
			Pollers:        map[string]*usage.Poller{"anthropic": usage.NewProviderPoller(nil, nil)},
			Accounts:       acc,
			ServingAccount: func() (string, int, bool) { return "g1", 1, true },
		}}
		mgr.quotaAccounts = func() []providerAccount {
			return []providerAccount{{Generation: "g1", Position: 1, Label: "me@example.com", State: "active"}, {Generation: "g2", Position: 2, Label: "work@example.com"}, {Generation: "g3", Position: 3}}
		}
		got := mgr.quotasLine()
		want := "Quotas: anthropic#1 5h 12% | anthropic#2 5h 77% · wk 84% (resets Thu 14:00)"
		if got != want {
			t.Fatalf("line = %q, want %q", got, want)
		}
		if strings.Contains(got, "@") {
			t.Fatal("account label leaked")
		}
	})
}

func TestQuotasLineNeverFetches(t *testing.T) {
	var reads int
	var mu sync.Mutex
	p := usage.NewProviderPollerWithInterval(
		func(context.Context) (string, bool, error) { return "tok", true, nil },
		func(context.Context, *http.Client, string) (*usage.Snapshot, error) {
			mu.Lock()
			reads++
			mu.Unlock()
			return quotaSnap("anthropic", time.Now(), usage.Quota{ID: "five_hour", Label: "5h", Utilization: f64(5)}), nil
		}, time.Nanosecond)
	mgr := &Manager{usagePoller: &usage.MultiPoller{Pollers: map[string]*usage.Poller{"anthropic": p}}}
	// Nobody has read it yet: no data, and still no fetch.
	for i := 0; i < 3; i++ {
		if got := mgr.quotasLine(); got != "" {
			t.Fatalf("line = %q", got)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if reads != 0 {
		t.Fatalf("quotasLine fetched %d times", reads)
	}
}

func TestSessionsToolQuotas(t *testing.T) {
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	mgr := newTestManager(t, context.Background(), newMockProvider(nil))
	root := t.TempDir()
	_, ownerSess := ownerWithSession(t, mgr, root, "Winerim")

	// No data: list and new omit the line; quotas says so.
	mgr.usagePoller = &usage.MultiPoller{}
	if got := toolText(runSessionsTool(t, ownerSess, map[string]any{"action": "list"})); strings.Contains(got, "Quotas:") {
		t.Fatalf("list has a Quotas line without data:\n%s", got)
	}
	res := runSessionsTool(t, ownerSess, map[string]any{"action": "new", "cwd": root, "text": "hi", "task": "none"})
	if res.IsError || strings.Contains(toolText(res), "Quotas:") {
		t.Fatalf("new without data: %s", toolText(res))
	}
	if got := toolText(runSessionsTool(t, ownerSess, map[string]any{"action": "quotas"})); got != "No provider quota readings yet." {
		t.Fatalf("quotas without data = %q", got)
	}

	// With data.
	mgr.usagePoller.ObserveRateLimitWindows("openai", "oauth", core.RateLimit{FiveHourUtil: 0.1, SevenDayUtil: 0.31, FiveHourResetAt: time.Date(2026, 12, 16, 10, 35, 0, 0, time.Local).Unix(), SevenDayResetAt: time.Date(2026, 12, 17, 14, 0, 0, 0, time.Local).Unix()})
	for _, params := range []map[string]any{
		{"action": "list"},
		{"action": "new", "cwd": root, "text": "again", "task": "none"},
	} {
		got := toolText(runSessionsTool(t, ownerSess, params))
		if !strings.Contains(got, "\nQuotas: openai 5h 10% · wk 31%") {
			t.Fatalf("%v lacks the Quotas line:\n%s", params["action"], got)
		}
		if params["action"] == "new" && !strings.HasPrefix(got, "Started session ") {
			t.Fatalf("new result = %q", got)
		}
	}
	got := toolText(runSessionsTool(t, ownerSess, map[string]any{"action": "quotas"}))
	for _, want := range []string{"Provider quotas:", "- openai (read just now)", "5h 10% — resets Wed 2026-12-16 10:35", "week 31% — resets Thu 2026-12-17 14:00"} {
		if !strings.Contains(got, want) {
			t.Fatalf("quotas lacks %q:\n%s", want, got)
		}
	}
}

func TestQuotasConcurrentReads(t *testing.T) {
	mp := &usage.MultiPoller{}
	mgr := &Manager{usagePoller: mp}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				mp.ObserveRateLimit("openai", "oauth", 0.2, 0.4)
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				_ = mgr.quotasLine()
			}
		}()
	}
	wg.Wait()
	if got := mgr.quotasLine(); got != "Quotas: openai 5h 20% · wk 40%" {
		t.Fatalf("line = %q", got)
	}
}

func TestQuotasLineNamesUnlabelledWindows(t *testing.T) {
	var reads int
	var mu sync.Mutex
	// Antigravity leaves Label empty and sets only PeriodKind.
	snap := quotaSnap("antigravity", time.Now(),
		usage.Quota{ID: "a", PeriodKind: "five_hour", Utilization: f64(42)},
		usage.Quota{ID: "b", PeriodKind: "week", Utilization: f64(17)})
	mgr := &Manager{usagePoller: &usage.MultiPoller{Pollers: map[string]*usage.Poller{
		"antigravity": primedPoller(t, snap, &reads, &mu),
	}}}
	if got, want := mgr.quotasLine(), "Quotas: antigravity 5h 42% · wk 17%"; got != want {
		t.Fatalf("line = %q, want %q", got, want)
	}
}

func TestQuotasLineKeepsGeneralAnthropicWhenEnvOAuthRules(t *testing.T) {
	var reads int
	var mu sync.Mutex
	// Saved accounts exist, but no serving account (environment OAuth): the
	// general poller's reading is the one that applies.
	mgr := &Manager{usagePoller: &usage.MultiPoller{Pollers: map[string]*usage.Poller{
		"anthropic": primedPoller(t, quotaSnap("anthropic", time.Now(), usage.Quota{ID: "five_hour", Label: "5h", PeriodKind: "five_hour", Utilization: f64(9)}), &reads, &mu),
	}}}
	mgr.quotaAccounts = func() []providerAccount {
		return []providerAccount{{Generation: "g1", Position: 1}, {Generation: "g2", Position: 2}}
	}
	if got, want := mgr.quotasLine(), "Quotas: anthropic 5h 9%"; got != want {
		t.Fatalf("line = %q, want %q", got, want)
	}
}

func TestOwnerQuotasReturnsAtTheDeadlineWhenAPollerIsStuck(t *testing.T) {
	old := quotasRefreshTimeout
	quotasRefreshTimeout = 100 * time.Millisecond
	t.Cleanup(func() { quotasRefreshTimeout = old })
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	stuck := usage.NewProviderPoller(
		func(context.Context) (string, bool, error) { return "tok", true, nil },
		func(context.Context, *http.Client, string) (*usage.Snapshot, error) { <-release; return nil, nil })
	mp := &usage.MultiPoller{Pollers: map[string]*usage.Poller{"anthropic": stuck}}
	mp.ObserveRateLimit("openai", "oauth", 0.1, 0.2)
	mgr := &Manager{usagePoller: mp}
	start := time.Now()
	res := mgr.ownerQuotas(context.Background())
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("quotas took %v with a stuck poller", d)
	}
	if got := toolText(res); !strings.Contains(got, "- openai") || !strings.Contains(got, "wk") && !strings.Contains(got, "week 20%") {
		t.Fatalf("cached data missing:\n%s", got)
	}
}
