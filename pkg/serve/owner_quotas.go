package serve

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/e-aleixandre/moa/pkg/auth"
	"github.com/e-aleixandre/moa/pkg/book"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/usage"
)

// quotasRefreshTimeout bounds the one place an owner's quota read may touch
// the network: the explicit quotas action. list and new never do.
var quotasRefreshTimeout = 5 * time.Second

// quotaEntry is one provider (or one account of a multi-account chain) with a
// reading to show.
type quotaEntry struct {
	name    string // "anthropic", "openai", "anthropic#2"
	note    string // account state, for the detailed view
	snap    *usage.Snapshot
	missing string // why an account has no reading, when it has none
}

// quotaEntries reads the usage cache as it stands: no network, no poller
// started. Providers without a reading are left out (never shown as 0%),
// except the accounts of a multi-account chain, which keep their place so the
// owner knows which one has no reading.
func (m *Manager) quotaEntries(includeMissing bool) []quotaEntry {
	if m.usagePoller == nil {
		return nil
	}
	cached := m.usagePoller.Cached()
	var accounts []providerAccount
	if m.quotaAccounts != nil {
		accounts = m.quotaAccounts()
	}
	// Per-account lines only when the chain is what serves Anthropic; with an
	// environment-managed OAuth the general poller is the one that applies.
	_, _, perAccount := m.servingAccountKey()
	perAccount = perAccount && len(accounts) > 1
	var out []quotaEntry
	for name, snap := range cached {
		if name == "anthropic" && perAccount {
			continue // expanded per account below
		}
		out = append(out, quotaEntry{name: name, snap: snap})
	}
	if perAccount {
		byKey := m.usagePoller.Accounts.PeekAll()
		for _, a := range accounts {
			e := quotaEntry{name: fmt.Sprintf("anthropic#%d", a.Position), snap: byKey[a.Generation]}
			if a.State != "" {
				e.note = a.State
			}
			if serving, _, ok := m.servingAccountKey(); ok && serving == a.Generation {
				e.note = strings.TrimPrefix(e.note+", serving", ", ")
			}
			if e.snap == nil {
				if !includeMissing {
					continue
				}
				e.missing = "no reading yet"
			}
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

func (m *Manager) servingAccountKey() (string, int, bool) {
	if m.usagePoller == nil || m.usagePoller.ServingAccount == nil {
		return "", 0, false
	}
	return m.usagePoller.ServingAccount()
}

// quotaLabel names a window. Providers that leave Label empty (Gemini's
// Antigravity) are named by their period kind instead.
func quotaLabel(q usage.Quota, short bool) string {
	label := q.Label
	if label == "" {
		switch q.PeriodKind {
		case "five_hour":
			label = "5h"
		case "week":
			label = "week"
		default:
			label = strings.ReplaceAll(q.PeriodKind, "_", " ")
		}
	}
	if short {
		if label == "week" {
			return "wk"
		}
		return strings.ToLower(label)
	}
	return label
}

func fmtReset(t time.Time) string {
	return t.Local().Format("Mon 15:04")
}

// quotaParts renders each quota with a known utilization as "<label> <n>%".
// The reset, when the provider reports one, is attached to the weekly window
// (or the last one) so the line stays short.
func quotaParts(s *usage.Snapshot, withReset func(usage.Quota) bool) []string {
	var parts []string
	for _, q := range s.Quotas {
		if q.Utilization == nil {
			continue
		}
		p := fmt.Sprintf("%s %d%%", quotaLabel(q, true), int(math.Round(*q.Utilization)))
		if withReset(q) && q.PeriodEnd != nil && !q.PeriodEnd.IsZero() {
			p += " (resets " + fmtReset(*q.PeriodEnd) + ")"
		}
		parts = append(parts, p)
	}
	return parts
}

// quotasLine is the compact one-liner list and new append. It is empty when
// no provider has a reading. For on-demand Antigravity it triggers a
// non-blocking bounded refresh (respecting minInterval) so subsequent reads
// stay fresh without delaying list/new.
func (m *Manager) quotasLine() string {
	if m.usagePoller != nil {
		if p := m.usagePoller.OnDemand["antigravity"]; p != nil {
			timeout := quotasRefreshTimeout
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				defer cancel()
				_, _ = p.Get(ctx)
			}()
		}
	}
	var items []string
	for _, e := range m.quotaEntries(false) {
		if e.snap == nil {
			continue
		}
		last := -1
		for i, q := range e.snap.Quotas {
			if q.Utilization != nil && (q.PeriodKind == "week" || last < 0 || e.snap.Quotas[last].PeriodKind != "week") {
				last = i
			}
		}
		parts := quotaParts(e.snap, func(q usage.Quota) bool {
			return last >= 0 && e.snap.Quotas[last].ID == q.ID
		})
		if len(parts) == 0 {
			continue
		}
		items = append(items, e.name+" "+strings.Join(parts, " · "))
	}
	if len(items) == 0 {
		return ""
	}
	return "Quotas: " + strings.Join(items, " | ")
}

// withQuotasLine appends the compact line, if any, on its own line.
func (m *Manager) withQuotasLine(text string) string {
	line := m.quotasLine()
	if line == "" {
		return text
	}
	return strings.TrimRight(text, "\n") + "\n" + line
}

// ownerQuotas is the quotas action: the cached breakdown per provider, after
// a short bounded refresh of the pollers that are due (the same ones Settings
// reads, with their own minimum interval).
func (m *Manager) ownerQuotas(ctx context.Context) core.Result {
	if m.usagePoller == nil {
		return core.TextResult("Provider quotas are not available on this server.")
	}
	rctx, cancel := context.WithTimeout(ctx, quotasRefreshTimeout)
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); m.usagePoller.GetAll(rctx) }()
	if p := m.usagePoller.OnDemand["antigravity"]; p != nil {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = p.Get(rctx) }()
	}
	if m.quotaAccounts != nil && m.usagePoller.Accounts != nil {
		for _, a := range m.quotaAccounts() {
			if a.State == auth.AccountReconnect || a.Generation == "" {
				continue
			}
			wg.Add(1)
			go func() { defer wg.Done(); _, _ = m.usagePoller.Accounts.Get(rctx, a.Generation) }()
		}
	}
	// A slow poller must not hold the answer past the deadline: return what
	// the cache has. The stragglers finish (or fail) on their own.
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-rctx.Done():
	}

	entries := m.quotaEntries(true)
	if len(entries) == 0 {
		return core.TextResult("No provider quota readings yet.")
	}
	now := time.Now()
	var sb strings.Builder
	sb.WriteString("Provider quotas:\n")
	for _, e := range entries {
		fmt.Fprintf(&sb, "- %s", e.name)
		var tags []string
		if e.note != "" {
			tags = append(tags, e.note)
		}
		if e.snap != nil {
			if e.snap.Stale {
				tags = append(tags, "stale")
			}
			if !e.snap.FetchedAt.IsZero() {
				tags = append(tags, "read "+book.RelativeAge(now.Sub(e.snap.FetchedAt)))
			}
		}
		if e.missing != "" {
			tags = append(tags, e.missing)
		}
		if len(tags) > 0 {
			fmt.Fprintf(&sb, " (%s)", strings.Join(tags, ", "))
		}
		sb.WriteString("\n")
		if e.snap == nil {
			continue
		}
		for _, q := range e.snap.Quotas {
			if q.Utilization == nil {
				continue
			}
			fmt.Fprintf(&sb, "    %s %d%%", quotaLabel(q, false), int(math.Round(*q.Utilization)))
			if q.PeriodEnd != nil && !q.PeriodEnd.IsZero() {
				fmt.Fprintf(&sb, " — resets %s", q.PeriodEnd.Local().Format("Mon 2006-01-02 15:04 MST"))
			}
			sb.WriteString("\n")
		}
	}
	return core.TextResult(strings.TrimRight(sb.String(), "\n"))
}
