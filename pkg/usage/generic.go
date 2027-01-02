package usage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/provider/xai"
	xaiunified "github.com/e-aleixandre/moa/pkg/provider/xai/unified"
)

// Quota is a provider-neutral plan meter. Utilization is nil when the provider
// reports a period but not its consumption (zero is therefore preserved).
type Quota struct {
	ID          string     `json:"id"`
	Label       string     `json:"label"`
	Utilization *float64   `json:"utilization,omitempty"`
	PeriodKind  string     `json:"period_kind,omitempty"`
	PeriodStart *time.Time `json:"period_start,omitempty"`
	PeriodEnd   *time.Time `json:"period_end,omitempty"`
}

// MoneyBucket is an amount in minor units. Each pointer distinguishes an actual
// zero from an unreported value.
type MoneyBucket struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Used      *int64 `json:"used_minor,omitempty"`
	Limit     *int64 `json:"limit_minor,omitempty"`
	Remaining *int64 `json:"remaining_minor,omitempty"`
	Currency  string `json:"currency,omitempty"`
	Decimals  *int   `json:"decimals,omitempty"`
}

// Plan describes an account plan without making it a billing authority.
type Plan struct {
	Tier    string `json:"tier,omitempty"`
	Privacy string `json:"privacy,omitempty"`
}

// Snapshot is the generic, provider-qualified usage contract. The legacy
// Anthropic fields remain during migration for old REST clients and callers.
type Snapshot struct {
	Provider  string        `json:"provider,omitempty"`
	AuthKind  string        `json:"auth_kind,omitempty"`
	Plan      Plan          `json:"plan,omitempty"`
	Quotas    []Quota       `json:"quotas,omitempty"`
	Money     []MoneyBucket `json:"money,omitempty"`
	FetchedAt time.Time     `json:"fetched_at"`
	Stale     bool          `json:"stale,omitempty"`
	Stability string        `json:"stability,omitempty"`

	FiveHour       *Window `json:"five_hour,omitempty"`
	SevenDay       *Window `json:"seven_day,omitempty"`
	SevenDayOpus   *Window `json:"seven_day_opus,omitempty"`
	SevenDaySonnet *Window `json:"seven_day_sonnet,omitempty"`
	Extra          Extra   `json:"extra_usage,omitempty"`
}

func floatp(v float64) *float64    { return &v }
func int64p(v int64) *int64        { return &v }
func intp(v int) *int              { return &v }
func timep(v time.Time) *time.Time { return &v }

// NormalizeAnthropic fills the generic fields while retaining the wire fields
// consumed by older clients.
func (s *Snapshot) NormalizeAnthropic() {
	s.Provider, s.AuthKind, s.Stability = "anthropic", "oauth", "private_best_effort"
	q := []struct {
		id, label, period string
		w                 *Window
	}{{"five_hour", "5h", "five_hour", s.FiveHour}, {"seven_day", "week", "week", s.SevenDay}, {"seven_day_opus", "Opus week", "week", s.SevenDayOpus}, {"seven_day_sonnet", "Sonnet week", "week", s.SevenDaySonnet}}
	s.Quotas = s.Quotas[:0]
	for _, v := range q {
		if v.w != nil {
			end := v.w.ResetsAt
			s.Quotas = append(s.Quotas, Quota{ID: v.id, Label: v.label, Utilization: floatp(v.w.Utilization), PeriodKind: v.period, PeriodEnd: timep(end)})
		}
	}
	if s.Extra.IsEnabled {
		b := MoneyBucket{ID: "payg", Label: "PAYG", Currency: s.Extra.Currency, Decimals: s.Extra.DecimalPlaces}
		if s.Extra.UsedCredits != nil {
			b.Used = int64p(int64(*s.Extra.UsedCredits))
		}
		if s.Extra.MonthlyLimit != nil {
			b.Limit = int64p(int64(*s.Extra.MonthlyLimit))
		}
		s.Money = []MoneyBucket{b}
	}
}

// FetchXAI retrieves best-effort consumer plan data. It intentionally accepts
// only an OAuth token; callers must not invoke it for API-key authentication.
func FetchXAI(ctx context.Context, client *http.Client, token string) (*Snapshot, error) {
	get := func(path, userID string, out any) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, xai.ConsumerBaseURL+path, nil)
		if err != nil {
			return err
		}
		xai.SetConsumerHeaders(req, token, "application/json", "")
		if userID != "" {
			req.Header.Set("x-userid", userID)
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close() //nolint:errcheck
		if resp.StatusCode != http.StatusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 2048))
			return fmt.Errorf("xai usage HTTP %d", resp.StatusCode)
		}
		return json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(out)
	}
	var user struct {
		UserID           string `json:"userId"`
		ID               string `json:"id"`
		SubscriptionTier string `json:"subscriptionTier"`
	}
	if err := get("/v1/user?include=subscription", "", &user); err != nil {
		return nil, err
	}
	type cent struct {
		Val int64 `json:"val"`
	}
	var billing struct {
		SubscriptionTier string `json:"subscriptionTier"`
		OnDemandEnabled  *bool  `json:"onDemandEnabled"`
		Config           *struct {
			CreditUsagePercent *float64 `json:"creditUsagePercent"`
			CurrentPeriod      *struct {
				Type  string     `json:"type"`
				Start *time.Time `json:"start"`
				End   *time.Time `json:"end"`
			} `json:"currentPeriod"`
			MonthlyLimit       *cent      `json:"monthlyLimit"`
			Used               *cent      `json:"used"`
			OnDemandCap        *cent      `json:"onDemandCap"`
			OnDemandUsed       *cent      `json:"onDemandUsed"`
			PrepaidBalance     *cent      `json:"prepaidBalance"`
			BillingPeriodStart *time.Time `json:"billingPeriodStart"`
			BillingPeriodEnd   *time.Time `json:"billingPeriodEnd"`
		} `json:"config"`
	}
	userID := user.UserID
	if userID == "" {
		userID = user.ID
	}
	if err := get("/v1/billing?format=credits", userID, &billing); err != nil {
		return nil, err
	}
	s := &Snapshot{Provider: "xai", AuthKind: "oauth", Stability: "private_best_effort", FetchedAt: time.Now(), Plan: Plan{Tier: billing.SubscriptionTier}}
	if s.Plan.Tier == "" {
		s.Plan.Tier = user.SubscriptionTier
	}
	if billing.Config == nil {
		return s, nil
	}
	c := billing.Config
	pct := c.CreditUsagePercent
	if pct == nil && c.MonthlyLimit != nil && c.Used != nil && c.MonthlyLimit.Val != 0 {
		v := float64(c.Used.Val) * 100 / float64(c.MonthlyLimit.Val)
		pct = &v
	}
	periodKind, start, end := "monthly", c.BillingPeriodStart, c.BillingPeriodEnd
	if c.CurrentPeriod != nil {
		periodKind = c.CurrentPeriod.Type
		start = c.CurrentPeriod.Start
		end = c.CurrentPeriod.End
	}
	if periodKind == "USAGE_PERIOD_TYPE_WEEKLY" {
		periodKind = "weekly"
	}
	if periodKind == "USAGE_PERIOD_TYPE_MONTHLY" {
		periodKind = "monthly"
	}
	if pct != nil || end != nil {
		q := Quota{ID: "plan", Label: periodKind, Utilization: pct, PeriodKind: periodKind, PeriodStart: start, PeriodEnd: end}
		s.Quotas = []Quota{q}
	}
	toMinor := func(v *cent) *int64 {
		if v == nil {
			return nil
		}
		return int64p(v.Val)
	}
	if c.OnDemandUsed != nil || c.OnDemandCap != nil {
		b := MoneyBucket{ID: "payg", Label: "PAYG", Used: toMinor(c.OnDemandUsed), Limit: toMinor(c.OnDemandCap), Currency: "USD", Decimals: intp(2)}
		if b.Used != nil && b.Limit != nil {
			b.Remaining = int64p(*b.Limit - *b.Used)
		}
		s.Money = append(s.Money, b)
	}
	if c.PrepaidBalance != nil {
		s.Money = append(s.Money, MoneyBucket{ID: "prepaid", Label: "Credits", Remaining: toMinor(c.PrepaidBalance), Currency: "USD", Decimals: intp(2)})
	}
	return s, nil
}

// FetchXAIUnified retrieves best-effort consumer plan usage from Grok Build's
// unified backend (api2.cursor.sh DashboardService/GetCurrentPeriodUsage and
// GetPlanInfo). Callers must invoke it only for xai-unified OAuth credentials.
func FetchXAIUnified(ctx context.Context, client *http.Client, token string, teamID int64) (*Snapshot, error) {
	if client == nil {
		client = http.DefaultClient
	}
	callUnary := func(path string, reqPayload []byte) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, xaiunified.DefaultBaseURL+path, bytes.NewReader(reqPayload))
		if err != nil {
			return nil, err
		}
		xaiunified.SetHeaders(req.Header, token, teamID, false)
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close() //nolint:errcheck
		if resp.StatusCode != http.StatusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 2048))
			return nil, fmt.Errorf("xai unified usage HTTP %d", resp.StatusCode)
		}
		return io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	}

	usageRaw, err := callUnary("/aiserver.v1.DashboardService/GetCurrentPeriodUsage", xaiunified.EncodeGetCurrentPeriodUsageRequest(teamID))
	if err != nil {
		return nil, err
	}
	cur, err := xaiunified.DecodeGetCurrentPeriodUsageResponse(usageRaw)
	if err != nil {
		return nil, fmt.Errorf("decoding GetCurrentPeriodUsage: %w", err)
	}

	var plan xaiunified.PlanInfo
	if planRaw, err := callUnary("/aiserver.v1.DashboardService/GetPlanInfo", nil); err == nil {
		plan, _ = xaiunified.DecodeGetPlanInfoResponse(planRaw)
	}

	s := &Snapshot{
		Provider:  "xai",
		AuthKind:  "oauth",
		Stability: "private_best_effort",
		FetchedAt: time.Now(),
		Plan:      Plan{Tier: plan.PlanName},
	}

	var pct *float64
	if cur.HasTotalPercentUsed {
		pct = floatp(cur.TotalPercentUsed)
	} else if cur.LimitCents > 0 {
		pct = floatp(float64(cur.IncludedSpendCents) * 100 / float64(cur.LimitCents))
	}

	periodKind := "monthly"
	if plan.IncludedUsagePeriod == xaiunified.IncludedUsagePeriodWeekly {
		periodKind = "weekly"
	}
	var start, end *time.Time
	if cur.BillingCycleStartMs > 0 {
		start = timep(time.UnixMilli(cur.BillingCycleStartMs).UTC())
	}
	switch {
	case plan.IncludedUsageResetsMs > 0:
		end = timep(time.UnixMilli(plan.IncludedUsageResetsMs).UTC())
	case cur.BillingCycleEndMs > 0:
		end = timep(time.UnixMilli(cur.BillingCycleEndMs).UTC())
	case plan.BillingCycleEndMs > 0:
		end = timep(time.UnixMilli(plan.BillingCycleEndMs).UTC())
	}

	if pct != nil || end != nil {
		s.Quotas = []Quota{{
			ID:          "plan",
			Label:       periodKind,
			Utilization: pct,
			PeriodKind:  periodKind,
			PeriodStart: start,
			PeriodEnd:   end,
		}}
	}

	if cur.OnDemandUsedCents > 0 || cur.HasOnDemandLimit {
		b := MoneyBucket{
			ID:       "payg",
			Label:    "PAYG",
			Used:     int64p(int64(cur.OnDemandUsedCents)),
			Currency: "USD",
			Decimals: intp(2),
		}
		if cur.HasOnDemandLimit {
			b.Limit = int64p(int64(cur.OnDemandLimitCents))
			b.Remaining = int64p(int64(cur.OnDemandLimitCents - cur.OnDemandUsedCents))
		}
		s.Money = append(s.Money, b)
	}
	return s, nil
}

// ErrSignedOut is a provider's fetch saying its CLI is not signed in: the
// status is signed_out, never an error.
var ErrSignedOut = errors.New("usage: provider not signed in")

// ErrNotInstalled is a provider's fetch saying its CLI binary is missing: the
// status is not_installed, never an error.
var ErrNotInstalled = errors.New("usage: provider CLI not installed")

// Fetcher permits provider-specific pollers.
type Fetcher func(context.Context, *http.Client, string) (*Snapshot, error)

// NewProviderPoller creates a generic provider poller. NewPoller remains the
// Anthropic compatibility constructor.
func NewProviderPoller(tokenFn TokenFunc, fetch Fetcher) *Poller {
	return NewProviderPollerWithInterval(tokenFn, fetch, time.Minute)
}

// NewProviderPollerWithInterval creates a generic provider poller with a
// custom minimum refresh interval.
func NewProviderPollerWithInterval(tokenFn TokenFunc, fetch Fetcher, minInterval time.Duration) *Poller {
	p := NewPoller(tokenFn)
	p.fetch = fetch
	p.minInterval = minInterval
	return p
}

// MultiPoller serves independent provider caches. A failed provider does not
// hide healthy providers.
type MultiPoller struct {
	Pollers      map[string]*Poller
	StaticStatus map[string]ProviderStatus

	// Accounts and ServingAccount make Anthropic's snapshot the one of the
	// account being spent when the plan has several sign-ins. ServingAccount
	// returns its identity and 1-based place in the chain; without it (the
	// environment manages the credential, no sign-in) the "anthropic" poller
	// answers as before.
	Accounts       *AccountPollers
	ServingAccount func() (key string, position int, ok bool)

	// OnDemand pollers are costly to read (they run a process), so GetAll
	// serves only what they last read; GetAllRefreshing names those a
	// client asked to read now.
	OnDemand map[string]*Poller

	// observed holds provider usage reported opportunistically in successful
	// model response headers. Unlike Pollers, these sources have no usage
	// endpoint to refresh; their lifetime is intentionally just this process.
	observedMu sync.RWMutex
	observed   map[string]*Snapshot
}

// Status is returned even without a snapshot, so UIs never have to infer an
// API-key credential from absence. Values: pending, temporarily_unavailable,
// unsupported.
type ProviderStatus struct {
	Available bool   `json:"available"`
	AuthKind  string `json:"auth_kind,omitempty"`
	// Account and AccountID say which account of a chain the snapshot is for
	// (its 1-based place and its opaque identity), when there are several.
	Account   int    `json:"account,omitempty"`
	AccountID string `json:"account_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Error     string `json:"error,omitempty"`
}

// ObserveRateLimit records the latest account-wide plan windows reported by a
// provider response. Unknown windows (< 0) preserve their previous value, so
// a partial header set cannot erase useful telemetry from an earlier request.
// Values are fractions in [0,1], matching core.RateLimit.
func (m *MultiPoller) ObserveRateLimit(provider, authKind string, fiveHour, sevenDay float64) {
	m.ObserveRateLimitWindows(provider, authKind, core.RateLimit{FiveHourUtil: fiveHour, SevenDayUtil: sevenDay})
}

// ObserveRateLimitWindows keeps each window's reset paired with its reading.
func (m *MultiPoller) ObserveRateLimitWindows(provider, authKind string, rl core.RateLimit) {
	fiveHour, sevenDay := rl.FiveHourUtil, rl.SevenDayUtil
	if m == nil || (fiveHour < 0 && sevenDay < 0) {
		return
	}
	m.observedMu.Lock()
	defer m.observedMu.Unlock()
	if m.observed == nil {
		m.observed = make(map[string]*Snapshot)
	}
	var next Snapshot
	if previous := m.observed[provider]; previous != nil {
		if cloned := cloneSnapshot(previous); cloned != nil {
			next = *cloned
		}
	}
	next.Provider = provider
	next.AuthKind = authKind
	next.Stability = "response_headers"
	next.FetchedAt = time.Now()
	next.Quotas = next.Quotas[:0]
	observe := func(previous *Window, util float64, reset int64, id, label, kind string) *Window {
		w := previous
		if util >= 0 {
			w = &Window{Utilization: util * 100}
			if reset > 0 {
				w.ResetsAt = time.Unix(reset, 0).UTC()
			} else if previous != nil && previous.ResetsAt.After(next.FetchedAt) {
				w.ResetsAt = previous.ResetsAt
			}
		}
		if w != nil {
			q := Quota{ID: id, Label: label, PeriodKind: kind, Utilization: floatp(w.Utilization)}
			if !w.ResetsAt.IsZero() {
				q.PeriodEnd = timep(w.ResetsAt)
			}
			next.Quotas = append(next.Quotas, q)
		}
		return w
	}
	next.FiveHour = observe(next.FiveHour, fiveHour, rl.FiveHourResetAt, "five_hour", "5h", "five_hour")
	next.SevenDay = observe(next.SevenDay, sevenDay, rl.SevenDayResetAt, "seven_day", "week", "week")
	m.observed[provider] = &next
}

func (m *MultiPoller) observedSnapshot(provider string) *Snapshot {
	if m == nil {
		return nil
	}
	m.observedMu.RLock()
	defer m.observedMu.RUnlock()
	return cloneSnapshot(m.observed[provider])
}

func (m *MultiPoller) GetAll(ctx context.Context) (map[string]*Snapshot, map[string]ProviderStatus) {
	return m.GetAllRefreshing(ctx, nil)
}

// GetAllRefreshing is GetAll that also reads the on-demand pollers in
// refresh whose reading is older than their interval.
func (m *MultiPoller) GetAllRefreshing(ctx context.Context, refresh map[string]bool) (map[string]*Snapshot, map[string]ProviderStatus) {
	return m.GetAllRefreshingWithForce(ctx, refresh, nil)
}

// GetAllRefreshingWithForce is GetAllRefreshing that also allows force-refreshing
// named on-demand pollers (bypassing their cache interval up to a short debounce).
func (m *MultiPoller) GetAllRefreshingWithForce(ctx context.Context, refresh, force map[string]bool) (map[string]*Snapshot, map[string]ProviderStatus) {
	snaps := map[string]*Snapshot{}
	statuses := map[string]ProviderStatus{}
	for name, p := range m.OnDemand {
		var s *Snapshot
		var err error
		switch {
		case force[name]:
			s, err = p.ForceGet(ctx)
		case refresh[name]:
			s, err = p.Get(ctx)
		default:
			s, err = p.Peek()
		}
		switch {
		case s != nil:
			snaps[name] = s
			statuses[name] = ProviderStatus{Available: true, AuthKind: s.AuthKind}
		case errors.Is(err, ErrSignedOut):
			statuses[name] = ProviderStatus{Reason: "signed_out"}
		case errors.Is(err, ErrNotInstalled):
			statuses[name] = ProviderStatus{Reason: "not_installed"}
		case err != nil:
			statuses[name] = ProviderStatus{Reason: "temporarily_unavailable", Error: "usage temporarily unavailable"}
		default:
			statuses[name] = ProviderStatus{Reason: "pending"}
		}
	}
	for name, status := range m.StaticStatus {
		statuses[name] = status
	}
	for name, p := range m.Pollers {
		if _, fixed := m.StaticStatus[name]; fixed {
			continue
		}
		var s *Snapshot
		var err error
		var account ProviderStatus
		if key, position, ok := m.serving(name); ok {
			s, err = m.Accounts.Get(ctx, key)
			account = ProviderStatus{Account: position, AccountID: key}
		} else {
			s, err = p.Get(ctx)
		}
		if s != nil {
			snaps[name] = s
			account.Available, account.AuthKind = true, s.AuthKind
			statuses[name] = account
			continue
		}
		if err != nil {
			statuses[name] = ProviderStatus{Reason: "temporarily_unavailable", Error: "usage temporarily unavailable"}
		} else {
			statuses[name] = ProviderStatus{Reason: "pending"}
		}
	}
	// Header-observed sources are intentionally applied after pollers: an
	// endpoint-backed snapshot remains authoritative for its own provider, but
	// OpenAI/Codex has no such endpoint and is represented here.
	m.observedMu.RLock()
	for name, observed := range m.observed {
		snaps[name] = cloneSnapshot(observed)
		statuses[name] = ProviderStatus{Available: true, AuthKind: observed.AuthKind}
	}
	m.observedMu.RUnlock()
	return snaps, statuses
}

// Cached returns what every provider's poller last read, without touching the
// network or starting a poller: a provider nobody has read yet is absent, never
// zero. Anthropic is the serving account's reading when the plan has several
// sign-ins; the other accounts come from AccountPollers.PeekAll.
func (m *MultiPoller) Cached() map[string]*Snapshot {
	out := map[string]*Snapshot{}
	if m == nil {
		return out
	}
	for name, p := range m.OnDemand {
		if s, _ := p.Peek(); s != nil {
			out[name] = s
		}
	}
	accounts := map[string]*Snapshot(nil)
	for name, p := range m.Pollers {
		if _, fixed := m.StaticStatus[name]; fixed {
			continue
		}
		if key, _, ok := m.serving(name); ok {
			if accounts == nil {
				accounts = m.Accounts.PeekAll()
			}
			if s := accounts[key]; s != nil {
				out[name] = s
			}
			continue
		}
		if s, _ := p.Peek(); s != nil {
			out[name] = s
		}
	}
	m.observedMu.RLock()
	for name, observed := range m.observed {
		out[name] = cloneSnapshot(observed)
	}
	m.observedMu.RUnlock()
	return out
}

func (m *MultiPoller) serving(provider string) (string, int, bool) {
	if provider != "anthropic" || m.ServingAccount == nil || m.Accounts == nil {
		return "", 0, false
	}
	return m.ServingAccount()
}

func (m *MultiPoller) GetProvider(ctx context.Context, provider string) (*Snapshot, error) {
	if m == nil {
		return nil, nil
	}
	if observed := m.observedSnapshot(provider); observed != nil {
		return observed, nil
	}
	if key, _, ok := m.serving(provider); ok {
		return m.Accounts.Get(ctx, key)
	}
	if m.Pollers[provider] == nil {
		return nil, nil
	}
	return m.Pollers[provider].Get(ctx)
}

// StaticProviderStatus returns a provider state that is known without polling,
// such as an API-key account whose consumer-plan usage is unsupported.
func (m *MultiPoller) StaticProviderStatus(provider string) (ProviderStatus, bool) {
	if m == nil {
		return ProviderStatus{}, false
	}
	status, ok := m.StaticStatus[provider]
	return status, ok
}
