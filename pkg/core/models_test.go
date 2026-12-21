package core

import (
	"math"
	"reflect"
	"strings"
	"testing"
)

func TestResolveModel_Alias(t *testing.T) {
	m, ok := ResolveModel("sonnet")
	if !ok {
		t.Fatal("expected ok")
	}
	if m.ID != "claude-sonnet-5-6" {
		t.Fatalf("got %s", m.ID)
	}
	if m.Provider != "anthropic" {
		t.Fatalf("provider: %s", m.Provider)
	}
}

func TestResolveModel_Sonnet56(t *testing.T) {
	for _, spec := range []string{"sonnet", "claude-sonnet-5-6", "anthropic/claude-sonnet-5-6", "Claude Sonnet 5.6"} {
		m, ok := ResolveModel(spec)
		if !ok || m.ID != "claude-sonnet-5-6" || m.Provider != "anthropic" {
			t.Errorf("ResolveModel(%q) = %+v, %v", spec, m, ok)
		}
	}
	m, _ := ResolveModel("claude-sonnet-5-6")
	if m.Retired || m.MaxInput != 1_000_000 || m.MaxOutput != 128_000 {
		t.Fatalf("unexpected sonnet-5-6 metadata: %+v", m)
	}
	wantPricing := Pricing{Input: 2, Output: 10, CacheRead: 0.1, CacheWrite: 2.5, CacheWrite1h: 4}
	if m.Pricing == nil || !reflect.DeepEqual(*m.Pricing, wantPricing) {
		t.Fatalf("sonnet-5-6 pricing = %+v, want %+v", m.Pricing, wantPricing)
	}
}

func TestResolveModel_Sonnet55(t *testing.T) {
	for _, spec := range []string{"claude-sonnet-5-5", "anthropic/claude-sonnet-5-5", "Claude Sonnet 5.5"} {
		m, ok := ResolveModel(spec)
		if !ok || m.ID != "claude-sonnet-5-5" || m.Provider != "anthropic" || !m.Retired {
			t.Errorf("ResolveModel(%q) = %+v, %v", spec, m, ok)
		}
	}
	// Sonnet 5 stays reachable by its ID.
	if m, ok := ResolveModel("claude-sonnet-5"); !ok || m.ID != "claude-sonnet-5" {
		t.Errorf("ResolveModel(claude-sonnet-5) = %+v, %v", m, ok)
	}
}

func TestResolveModel_Opus56(t *testing.T) {
	for _, spec := range []string{"opus", "claude-opus-5-6", "anthropic/claude-opus-5-6", "Claude Opus 5.6"} {
		m, ok := ResolveModel(spec)
		if !ok || m.ID != "claude-opus-5-6" || m.Provider != "anthropic" {
			t.Errorf("ResolveModel(%q) = %+v, %v", spec, m, ok)
		}
	}
	m, _ := ResolveModel("claude-opus-5-6")
	if m.Retired || m.MaxInput != 1_000_000 || m.MaxOutput != 128_000 {
		t.Fatalf("unexpected opus-5-6 metadata: %+v", m)
	}
	wantPricing := Pricing{Input: 4, Output: 20, CacheRead: 0.2, CacheWrite: 5, CacheWrite1h: 8}
	if m.Pricing == nil || !reflect.DeepEqual(*m.Pricing, wantPricing) {
		t.Fatalf("opus-5-6 pricing = %+v, want %+v", m.Pricing, wantPricing)
	}
}

func TestResolveModel_Opus55(t *testing.T) {
	for _, spec := range []string{"claude-opus-5-5", "anthropic/claude-opus-5-5"} {
		m, ok := ResolveModel(spec)
		if !ok || m.ID != "claude-opus-5-5" || m.Provider != "anthropic" || !m.Retired {
			t.Errorf("ResolveModel(%q) = %+v, %v", spec, m, ok)
		}
	}
}

func TestResolveModel_Grok(t *testing.T) {
	// The short alias tracks the newest model; older ones stay reachable by ID.
	for _, spec := range []string{"grok", "grok-4.7", "xai/grok-4.7", "grok-4.7-build"} {
		m, ok := ResolveModel(spec)
		if !ok || m.ID != "grok-4.7" || m.Provider != "xai" {
			t.Errorf("ResolveModel(%q) = %+v, %v", spec, m, ok)
		}
	}
	for _, spec := range []string{"grok-4.6", "xai/grok-4.6", "grok-4.6-build"} {
		m, ok := ResolveModel(spec)
		if !ok || m.ID != "grok-4.6" || m.Provider != "xai" {
			t.Errorf("ResolveModel(%q) = %+v, %v", spec, m, ok)
		}
	}
	for _, spec := range []string{"grok-4.5", "xai/grok-4.5", "grok-4.5-build"} {
		m, ok := ResolveModel(spec)
		if !ok || m.ID != "grok-4.5" || m.Provider != "xai" {
			t.Errorf("ResolveModel(%q) = %+v, %v", spec, m, ok)
		}
	}
}

func TestResolveModel_Muse(t *testing.T) {
	for _, spec := range []string{"muse", "muse-spark-1.3", "meta/muse-spark-1.3"} {
		m, ok := ResolveModel(spec)
		if !ok || m.ID != "muse-spark-1.3" || m.Provider != "meta" {
			t.Errorf("ResolveModel(%q) = %+v, %v", spec, m, ok)
		}
	}
	// The contributor SKU shares prompts with Meta, so it is only reachable by
	// its explicit ID — never through the short alias.
	m, ok := ResolveModel("muse-spark-1.3-contributor")
	if !ok || m.Provider != "meta" || m.MaxInput != 1_000_000 {
		t.Fatalf("contributor = %+v, %v", m, ok)
	}
	if m.Pricing == nil || m.Pricing.Input != 0.10 || m.Pricing.Output != 0.20 || m.Pricing.CacheRead != 0.002 {
		t.Fatalf("contributor pricing = %+v", m.Pricing)
	}
	if !strings.Contains(strings.ToLower(m.Name), "contributor") {
		t.Fatalf("contributor display name hides the trade-off: %q", m.Name)
	}
	base, _ := ResolveModel("muse")
	if base.Pricing == nil || base.Pricing.Input != 1.25 || base.Pricing.Output != 4.25 || base.Pricing.CacheRead != 0.15 {
		t.Fatalf("muse-spark-1.3 pricing = %+v", base.Pricing)
	}
}

// Source: dev.meta.ai/docs/muse-ember and /docs/pricing-rate-limits (08/11).
func TestMuseEmberPricing(t *testing.T) {
	model, ok := ResolveModel("meta/muse-ember-1.0")
	if !ok || model.Provider != "meta" || model.API != "meta-responses" || model.Pricing == nil {
		t.Fatalf("muse-ember-1.0 must resolve under meta with pricing: %+v, %v", model, ok)
	}
	if model.MaxInput != 1_048_576 || model.MaxOutput != 524_288 {
		t.Fatalf("limits = %d/%d", model.MaxInput, model.MaxOutput)
	}
	want := Pricing{Input: 0.10, Output: 0.50, CacheRead: 0.004, Tiers: []PricingTier{{Threshold: 200_001, Input: 0.30, Output: 1.50, CacheRead: 0.012}}}
	if !reflect.DeepEqual(*model.Pricing, want) {
		t.Fatalf("pricing = %+v, want %+v", *model.Pricing, want)
	}
	// Exactly 200K stays short; cached tokens count toward the tier.
	if got, w := model.Pricing.Cost(Usage{Input: 200_000}), 0.02; math.Abs(got-w) > 1e-12 {
		t.Fatalf("200K cost = %v, want %v", got, w)
	}
	if got, w := model.Pricing.Cost(Usage{Input: 100_000, CacheRead: 100_001, Output: 1_000}), 0.03+100_001*0.012/1e6+0.0015; math.Abs(got-w) > 1e-12 {
		t.Fatalf("long cost = %v, want %v", got, w)
	}
	if _, ok := ResolveModel("muse-ember-1.0-contributor"); ok {
		t.Fatal("Ember has no contributor variant")
	}
	if m, _ := ResolveModel("muse"); m.ID != "muse-spark-1.3" {
		t.Fatalf("muse alias must stay on Spark, got %s", m.ID)
	}
}

func TestGrokPricing(t *testing.T) {
	model, ok := ResolveModel("grok-4.5")
	if !ok || model.Pricing == nil {
		t.Fatal("Grok pricing missing")
	}
	p := model.Pricing
	if model.MaxInput != 500_000 || p.Input != 2 || p.Output != 6 || p.CacheRead != 0.3 {
		t.Fatalf("base Grok definition = %+v, pricing = %+v", model, p)
	}
	if len(p.Tiers) != 1 || p.Tiers[0] != (PricingTier{Threshold: 200_000, Input: 4, Output: 12, CacheRead: 0.6}) {
		t.Fatalf("Grok tiers = %+v", p.Tiers)
	}
	short := p.Cost(Usage{Input: 199_999, Output: 1_000})
	long := p.Cost(Usage{Input: 200_000, Output: 1_000})
	if math.Abs(short-0.405998) > 1e-12 || math.Abs(long-0.812) > 1e-12 {
		t.Fatalf("Grok costs = short %v, long %v", short, long)
	}
}

func TestGrok46Pricing(t *testing.T) {
	model, ok := ResolveModel("grok-4.6")
	if !ok || model.Pricing == nil {
		t.Fatal("Grok 4.6 pricing missing")
	}
	p := model.Pricing
	// Same token rates as 4.5; only cached input differs (0.5 vs 0.3), and it
	// doubles past the long-context threshold.
	if model.MaxInput != 500_000 || p.Input != 2 || p.Output != 6 || p.CacheRead != 0.5 {
		t.Fatalf("base Grok 4.6 definition = %+v, pricing = %+v", model, p)
	}
	if len(p.Tiers) != 1 || p.Tiers[0] != (PricingTier{Threshold: 200_000, Input: 4, Output: 12, CacheRead: 1}) {
		t.Fatalf("Grok 4.6 tiers = %+v", p.Tiers)
	}
	// A cached-heavy turn is where 4.6 costs more than 4.5.
	cached := Usage{Input: 1_000, CacheRead: 100_000}
	got45 := mustPricing(t, "grok-4.5").Cost(cached)
	got46 := p.Cost(cached)
	if got46 <= got45 {
		t.Fatalf("4.6 cached cost %v should exceed 4.5 %v", got46, got45)
	}
}

func TestGrok47Pricing(t *testing.T) {
	model, ok := ResolveModel("grok-4.7")
	if !ok || model.Pricing == nil {
		t.Fatal("Grok 4.7 pricing missing")
	}
	p := model.Pricing
	if model.MaxInput != 500_000 || p.Input != 2 || p.Output != 6 || p.CacheRead != 0.5 {
		t.Fatalf("base Grok 4.7 definition = %+v, pricing = %+v", model, p)
	}
	if len(p.Tiers) != 1 || p.Tiers[0] != (PricingTier{Threshold: 200_000, Input: 4, Output: 12, CacheRead: 1}) {
		t.Fatalf("Grok 4.7 tiers = %+v", p.Tiers)
	}
	if got, want := p.Cost(Usage{Input: 200_000, CacheRead: 100_000, Output: 1_000}), 0.912; math.Abs(got-want) > 1e-12 {
		t.Fatalf("Grok 4.7 long-context cost = %v, want %v", got, want)
	}
}

func TestFable51Pricing(t *testing.T) {
	model, ok := ResolveModel("claude-fable-5-1")
	if !ok || model.Pricing == nil {
		t.Fatalf("claude-fable-5-1 = %+v, %v; want a priced catalog entry", model, ok)
	}
	p := model.Pricing
	if model.MaxInput != 1_000_000 || model.MaxOutput != 131072 ||
		p.Input != 10 || p.Output != 50 || p.CacheRead != 0.25 ||
		p.CacheWrite != 12.5 || p.CacheWrite1h != 20 {
		t.Fatalf("Fable 5.1 definition = %+v, pricing = %+v", model, p)
	}
	// Previous generation stays reachable by ID at the old cache-read price.
	prev, ok := ResolveModel("claude-fable-5")
	if !ok || prev.Pricing == nil || prev.Pricing.CacheRead != 1 {
		t.Fatalf("claude-fable-5 = %+v, %v; want cache read $1", prev, ok)
	}
}

func TestOpus56Pricing(t *testing.T) {
	model, ok := ResolveModel("opus")
	if !ok || model.ID != "claude-opus-5-6" || model.Pricing == nil {
		t.Fatalf("opus alias = %+v, %v; want claude-opus-5-6", model, ok)
	}
	p := model.Pricing
	if model.MaxInput != 1_000_000 || model.MaxOutput != 128_000 ||
		p.Input != 4 || p.Output != 20 || p.CacheRead != 0.2 ||
		p.CacheWrite != 5 || p.CacheWrite1h != 8 {
		t.Fatalf("Opus 5.6 definition = %+v, pricing = %+v", model, p)
	}
	if got, want := p.Cost(Usage{Input: 1_000, CacheRead: 2_000, CacheWrite: 7_000, CacheWrite1h: 4_000, Output: 5_000}), 0.1514; math.Abs(got-want) > 1e-12 {
		t.Fatalf("Opus 5.6 cost = %v, want %v", got, want)
	}
}

func TestOpus55Pricing(t *testing.T) {
	model, ok := ResolveModel("claude-opus-5-5")
	if !ok || model.ID != "claude-opus-5-5" || model.Pricing == nil {
		t.Fatalf("claude-opus-5-5 = %+v, %v; want claude-opus-5-5", model, ok)
	}
	p := model.Pricing
	if model.MaxInput != 1_000_000 || model.MaxOutput != 128_000 ||
		p.Input != 4 || p.Output != 20 || p.CacheRead != 0.2 ||
		p.CacheWrite != 5 || p.CacheWrite1h != 8 {
		t.Fatalf("Opus 5.5 definition = %+v, pricing = %+v", model, p)
	}
	if got, want := p.Cost(Usage{Input: 1_000, CacheRead: 2_000, CacheWrite: 7_000, CacheWrite1h: 4_000, Output: 5_000}), 0.1514; math.Abs(got-want) > 1e-12 {
		t.Fatalf("Opus 5.5 cost = %v, want %v", got, want)
	}
}

func TestSonnet56Pricing(t *testing.T) {
	model, ok := ResolveModel("sonnet")
	if !ok || model.ID != "claude-sonnet-5-6" || model.Pricing == nil {
		t.Fatalf("sonnet alias = %+v, %v; want claude-sonnet-5-6", model, ok)
	}
	p := model.Pricing
	if model.MaxInput != 1_000_000 || model.MaxOutput != 128_000 ||
		p.Input != 2 || p.Output != 10 || p.CacheRead != 0.1 ||
		p.CacheWrite != 2.5 || p.CacheWrite1h != 4 {
		t.Fatalf("Sonnet 5.6 definition = %+v, pricing = %+v", model, p)
	}
	if got, want := p.Cost(Usage{Input: 1_000, CacheRead: 2_000, CacheWrite: 7_000, CacheWrite1h: 4_000, Output: 5_000}), 0.0757; math.Abs(got-want) > 1e-12 {
		t.Fatalf("Sonnet 5.6 cost = %v, want %v", got, want)
	}
}

func TestSonnet55Pricing(t *testing.T) {
	model, ok := ResolveModel("claude-sonnet-5-5")
	if !ok || model.ID != "claude-sonnet-5-5" || model.Pricing == nil {
		t.Fatalf("claude-sonnet-5-5 = %+v, %v; want claude-sonnet-5-5", model, ok)
	}
	p := model.Pricing
	if model.MaxInput != 1_000_000 || model.MaxOutput != 128_000 ||
		p.Input != 2 || p.Output != 10 || p.CacheRead != 0.1 ||
		p.CacheWrite != 2.5 || p.CacheWrite1h != 4 {
		t.Fatalf("Sonnet 5.5 definition = %+v, pricing = %+v", model, p)
	}
	if got, want := p.Cost(Usage{Input: 1_000, CacheRead: 2_000, CacheWrite: 7_000, CacheWrite1h: 4_000, Output: 5_000}), 0.0757; math.Abs(got-want) > 1e-12 {
		t.Fatalf("Sonnet 5.5 cost = %v, want %v", got, want)
	}
}

func TestHaiku55Pricing(t *testing.T) {
	model, ok := ResolveModel("claude-haiku-5-5")
	if !ok || model.Provider != "anthropic" || model.Pricing == nil {
		t.Fatalf("claude-haiku-5-5 = %+v, %v", model, ok)
	}
	if model.MaxInput != 1_000_000 || model.MaxOutput != 128_000 {
		t.Fatalf("Haiku 5.5 limits = %d/%d", model.MaxInput, model.MaxOutput)
	}
	if alias, _ := ResolveModel("haiku"); alias.ID != model.ID {
		t.Fatalf("haiku alias = %q", alias.ID)
	}
	p := model.Pricing
	usage := Usage{Input: 1_000, CacheRead: 2_000, CacheWrite: 7_000, CacheWrite1h: 4_000, Output: 5_000}
	// 1000*.10 + 2000*.01 + 3000*.125 + 4000*.20 + 5000*.50 = 3795e-6 USD
	if got, want := p.Cost(usage), 0.003795; math.Abs(got-want) > 1e-12 {
		t.Fatalf("Haiku 5.5 short cost = %v, want %v", got, want)
	}
	// Exactly 100K is still the short tier; the long tier prices the whole
	// request, cache reads and writes included, once the prompt exceeds it.
	if got, want := p.Cost(Usage{Input: 90_000, CacheRead: 10_000, Output: 1_000}), 0.0096; math.Abs(got-want) > 1e-12 {
		t.Fatalf("Haiku 5.5 at 100K = %v, want %v", got, want)
	}
	// 50000*.50 + 40000*.05 + 10001*.625 + 1000*2.50, all at the long-prompt rates
	long := Usage{Input: 50_000, CacheRead: 40_000, CacheWrite: 10_001, Output: 1_000}
	if got, want := p.Cost(long), 0.025+0.002+10_001*0.625/1e6+0.0025; math.Abs(got-want) > 1e-12 {
		t.Fatalf("Haiku 5.5 long cost = %v, want %v", got, want)
	}
	if got, want := p.Cost(Usage{Input: 100_001, CacheWrite: 0, CacheWrite1h: 0}), 100_001*0.5/1e6; math.Abs(got-want) > 1e-12 {
		t.Fatalf("Haiku 5.5 just over 100K = %v, want %v", got, want)
	}
	if got, want := p.Cost(Usage{Input: 1, CacheWrite: 100_000, CacheWrite1h: 100_000}), 0.5/1e6+100_000*1.0/1e6; math.Abs(got-want) > 1e-12 {
		t.Fatalf("Haiku 5.5 long 1h write = %v, want %v", got, want)
	}
}

func mustPricing(t *testing.T, id string) *Pricing {
	t.Helper()
	m, ok := ResolveModel(id)
	if !ok || m.Pricing == nil {
		t.Fatalf("no pricing for %q", id)
	}
	return m.Pricing
}

func TestGPT56TerraPricing(t *testing.T) {
	model, ok := ResolveModel("gpt-5.6-terra")
	if !ok || model.Pricing == nil {
		t.Fatal("Terra pricing missing")
	}
	p := model.Pricing
	if got, want := *p, (Pricing{Input: 2, Output: 12, CacheRead: 0.2, CacheWrite: 2.5, FastMultiplier: 2, Tiers: []PricingTier{{Threshold: 272_000, Input: 4, Output: 18, CacheRead: 0.4, CacheWrite: 5}}}); !reflect.DeepEqual(got, want) {
		t.Fatalf("Terra pricing = %+v, want %+v", got, want)
	}
	if got, want := p.Cost(Usage{Input: 259_999, CacheRead: 10_000, CacheWrite: 2_000, Output: 1_000}), 0.538998; math.Abs(got-want) > 1e-12 {
		t.Fatalf("short Terra cost = %v, want %v", got, want)
	}
	if got, want := p.Cost(Usage{Input: 262_000, CacheRead: 10_000, CacheWrite: 2_000, Output: 1_000}), 1.08; math.Abs(got-want) > 1e-12 {
		t.Fatalf("long Terra cost = %v, want %v", got, want)
	}
}

func TestGPT6AstraPricing(t *testing.T) {
	model, ok := ResolveModel("gpt-6-astra")
	if !ok || model.ID != "gpt-6-astra" || model.Pricing == nil {
		t.Fatalf("astra = %+v, %v", model, ok)
	}
	if model.MaxInput != 1_050_000 || model.MaxOutput != 128_000 {
		t.Fatalf("Astra limits = %+v", model)
	}
	p := model.Pricing
	if got, want := *p, (Pricing{Input: 10, Output: 50, CacheRead: 1, CacheWrite: 12.5, FastMultiplier: 2, Tiers: []PricingTier{{Threshold: 272_001, Input: 20, Output: 75, CacheRead: 2, CacheWrite: 25}}}); !reflect.DeepEqual(got, want) {
		t.Fatalf("Astra pricing = %+v, want %+v", got, want)
	}
	if got, want := p.Cost(Usage{Input: 269_998, CacheRead: 1, CacheWrite: 2_000, Output: 1_000}), 2.774981; math.Abs(got-want) > 1e-12 {
		t.Fatalf("short Astra cost = %v, want %v", got, want)
	}
	if got, want := p.Cost(Usage{Input: 272_001, CacheRead: 1, CacheWrite: 2_000, Output: 1_000}), 5.565022; math.Abs(got-want) > 1e-12 {
		t.Fatalf("long Astra cost = %v, want %v", got, want)
	}
}

func TestGPT6SolPricing(t *testing.T) {
	model, ok := ResolveModel("gpt-6-sol")
	if !ok || model.ID != "gpt-6-sol" || model.Pricing == nil {
		t.Fatalf("sol = %+v, %v; want gpt-6-sol", model, ok)
	}
	p := model.Pricing
	if model.MaxInput != 1_050_000 || model.MaxOutput != 128_000 ||
		p.Input != 2 || p.Output != 10 || p.CacheRead != 0.2 || p.CacheWrite != 2.5 {
		t.Fatalf("GPT-6 Sol definition = %+v, pricing = %+v", model, p)
	}
	if got, want := p.Cost(Usage{Input: 269_998, CacheRead: 1, CacheWrite: 2_000, Output: 1_000}), 0.5549962; math.Abs(got-want) > 1e-12 {
		t.Fatalf("short GPT-6 Sol cost = %v, want %v", got, want)
	}
	if got, want := p.Cost(Usage{Input: 272_000, CacheRead: 1, CacheWrite: 2_000, Output: 1_000}), 1.1130004; math.Abs(got-want) > 1e-12 {
		t.Fatalf("long GPT-6 Sol cost = %v, want %v", got, want)
	}
}

func TestGPT61SolPricingAndAlias(t *testing.T) {
	model, ok := ResolveModel("gpt-6.1-sol")
	if !ok || model.ID != "gpt-6.1-sol" || model.Pricing == nil {
		t.Fatalf("sol = %+v, %v; want gpt-6.1-sol", model, ok)
	}
	p := model.Pricing
	if got, want := *p, (Pricing{Input: 2, Output: 10, CacheRead: 0.1, CacheWrite: 2.5, FastMultiplier: 2, Tiers: []PricingTier{{Threshold: 272_001, Input: 4, Output: 15, CacheRead: 0.2, CacheWrite: 5}}}); !reflect.DeepEqual(got, want) {
		t.Fatalf("pricing = %+v, want %+v", got, want)
	}
	// 269_998*2 + 1*0.1 + 2000*2.5 + 1000*10 per MTok.
	if got, want := p.Cost(Usage{Input: 269_998, CacheRead: 1, CacheWrite: 2_000, Output: 1_000}), 0.5549961; math.Abs(got-want) > 1e-12 {
		t.Fatalf("short cost = %v, want %v", got, want)
	}
	// 272_001*4 + 1*0.2 + 2000*5 + 1000*15 per MTok.
	if got, want := p.Cost(Usage{Input: 272_001, CacheRead: 1, CacheWrite: 2_000, Output: 1_000}), 1.1130042; math.Abs(got-want) > 1e-12 {
		t.Fatalf("long cost = %v, want %v", got, want)
	}
}

func TestEffectiveThinkingLevel_GPT61SolNeverNone(t *testing.T) {
	model, _ := ResolveModel("gpt-6.1-sol")
	for input, want := range map[string]string{
		"off": "low", "low": "medium", "medium": "high", "high": "xhigh", "xhigh": "max",
	} {
		got, err := EffectiveThinkingLevel(model, input)
		if err != nil || got != want || got == "none" || got == "minimal" {
			t.Errorf("EffectiveThinkingLevel(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	if got := ReasoningEffortsForModel(model); !reflect.DeepEqual(got, []string{"low", "medium", "high", "xhigh", "max"}) {
		t.Errorf("efforts = %v", got)
	}
}

func TestGPT61TerraPricingAndEfforts(t *testing.T) {
	model, ok := ResolveModel("gpt-6.1-terra")
	if !ok || model.Pricing == nil {
		t.Fatalf("gpt-6.1-terra must resolve with pricing: %+v, %v", model, ok)
	}
	if model.MaxInput != 1_050_000 || model.MaxOutput != 128_000 {
		t.Fatalf("limits = %d/%d", model.MaxInput, model.MaxOutput)
	}
	want := Pricing{Input: 1, Output: 5, CacheRead: 0.05, CacheWrite: 1.25, FastMultiplier: 2, Tiers: []PricingTier{{Threshold: 272_001, Input: 2, Output: 7.5, CacheRead: 0.1, CacheWrite: 2.5}}}
	if !reflect.DeepEqual(*model.Pricing, want) {
		t.Fatalf("pricing = %+v, want %+v", *model.Pricing, want)
	}
	// 269_998*1 + 1*0.05 + 2000*1.25 + 1000*5 per MTok.
	if got, w := model.Pricing.Cost(Usage{Input: 269_998, CacheRead: 1, CacheWrite: 2_000, Output: 1_000}), 0.27749805; math.Abs(got-w) > 1e-12 {
		t.Fatalf("short cost = %v, want %v", got, w)
	}
	// Exactly 272K is still short context; one token more is long.
	if got, w := model.Pricing.Cost(Usage{Input: 272_000}), 0.272; math.Abs(got-w) > 1e-12 {
		t.Fatalf("272K cost = %v, want %v", got, w)
	}
	if got, w := model.Pricing.Cost(Usage{Input: 272_001}), 0.544002; math.Abs(got-w) > 1e-12 {
		t.Fatalf("272,001 cost = %v, want %v", got, w)
	}
	// The whole request is billed at the long-context rates above 272K input.
	if got, w := model.Pricing.Cost(Usage{Input: 272_000, CacheRead: 1, CacheWrite: 2_000, Output: 1_000}), 0.5565001; math.Abs(got-w) > 1e-12 {
		t.Fatalf("long cost = %v, want %v", got, w)
	}
	if alias, _ := ResolveModel("terra"); alias.ID != "gpt-6.1-terra" {
		t.Fatalf("terra alias = %s, want gpt-6.1-terra", alias.ID)
	}
	if old, ok := ResolveModel("gpt-5.6-terra"); !ok || old.ID != "gpt-5.6-terra" {
		t.Fatalf("gpt-5.6-terra must stay selectable by ID: %+v, %v", old, ok)
	}
	for input, want := range map[string]string{
		"off": "low", "low": "medium", "medium": "high", "high": "xhigh", "xhigh": "max",
	} {
		if got, err := EffectiveThinkingLevel(model, input); err != nil || got != want {
			t.Errorf("EffectiveThinkingLevel(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	if got := ReasoningEffortsForModel(model); !reflect.DeepEqual(got, []string{"low", "medium", "high", "xhigh", "max"}) {
		t.Errorf("efforts = %v", got)
	}
}

func TestGPT6LunaPricing(t *testing.T) {
	model, ok := ResolveModel("luna")
	if !ok || model.ID != "gpt-6-luna" || model.Pricing == nil {
		t.Fatalf("luna = %+v, %v; want gpt-6-luna", model, ok)
	}
	p := model.Pricing
	if model.MaxInput != 1_050_000 || model.MaxOutput != 128_000 ||
		p.Input != 0.1 || p.Output != 0.5 || p.CacheRead != 0.01 || p.CacheWrite != 0.125 {
		t.Fatalf("GPT-6 Luna definition = %+v, pricing = %+v", model, p)
	}
	if got, want := p.Cost(Usage{Input: 269_998, CacheRead: 1, CacheWrite: 2_000, Output: 1_000}), 0.02774981; math.Abs(got-want) > 1e-12 {
		t.Fatalf("short GPT-6 Luna cost = %v, want %v", got, want)
	}
	if got, want := p.Cost(Usage{Input: 272_000, CacheRead: 1, CacheWrite: 2_000, Output: 1_000}), 0.05565002; math.Abs(got-want) > 1e-12 {
		t.Fatalf("long GPT-6 Luna cost = %v, want %v", got, want)
	}
}

func TestGPT56LunaPricing(t *testing.T) {
	model, ok := ResolveModel("gpt-5.6-luna")
	if !ok || model.Pricing == nil {
		t.Fatal("Luna pricing missing")
	}
	p := model.Pricing
	if got, want := *p, (Pricing{Input: .2, Output: 1.2, CacheRead: .02, CacheWrite: .25, FastMultiplier: 2, Tiers: []PricingTier{{Threshold: 272_000, Input: .4, Output: 1.8, CacheRead: .04, CacheWrite: .5}}}); !reflect.DeepEqual(got, want) {
		t.Fatalf("Luna pricing = %+v, want %+v", got, want)
	}
	if got, want := p.Cost(Usage{Input: 259_999, CacheRead: 10_000, CacheWrite: 2_000, Output: 1_000}), .0538998; math.Abs(got-want) > 1e-12 {
		t.Fatalf("short Luna cost = %v, want %v", got, want)
	}
	if got, want := p.Cost(Usage{Input: 262_000, CacheRead: 10_000, CacheWrite: 2_000, Output: 1_000}), .108; math.Abs(got-want) > 1e-12 {
		t.Fatalf("long Luna cost = %v, want %v", got, want)
	}
}

func TestEffectiveThinkingLevel_Grok(t *testing.T) {
	model := Model{Provider: "xai", ID: "grok-4.5"}
	for input, want := range map[string]string{"off": "low", "low": "low", "medium": "medium", "high": "high", "xhigh": "high"} {
		got, err := EffectiveThinkingLevel(model, input)
		if err != nil || got != want {
			t.Errorf("EffectiveThinkingLevel(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	if _, err := EffectiveThinkingLevel(model, "unknown"); err == nil {
		t.Fatal("unknown Grok level must fail")
	}
}

// Muse Spark cannot disable reasoning ("reasoning.effort does not support
// none with this model"), so "off" resolves to a real level.
func TestEffectiveThinkingLevel_Muse(t *testing.T) {
	model := Model{Provider: "meta", ID: "muse-spark-1.3"}
	for input, want := range map[string]string{"off": "low", "minimal": "minimal", "low": "low", "medium": "medium", "high": "high", "xhigh": "xhigh"} {
		got, err := EffectiveThinkingLevel(model, input)
		if err != nil || got != want {
			t.Errorf("EffectiveThinkingLevel(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	if _, err := EffectiveThinkingLevel(model, "unknown"); err == nil {
		t.Fatal("unknown Meta level must fail")
	}
}

func TestEffectiveThinkingLevel_GPT6Astra(t *testing.T) {
	model, ok := ResolveModel("astra")
	if !ok {
		t.Fatal("astra must resolve")
	}
	for input, want := range map[string]string{
		"off": "low", "low": "medium", "medium": "high", "high": "xhigh", "xhigh": "max",
	} {
		got, err := EffectiveThinkingLevel(model, input)
		if err != nil || got != want {
			t.Errorf("EffectiveThinkingLevel(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	if _, err := EffectiveThinkingLevel(model, "minimal"); err == nil {
		t.Fatal("minimal Astra level must fail")
	}

	// The internal Astra-only max value must return to an option the selector
	// can represent when switching models.
	other, ok := ResolveModel("gpt-5.6-terra")
	if !ok {
		t.Fatal("gpt-5.6-terra must resolve")
	}
	if got, err := EffectiveThinkingLevel(other, "max"); err != nil || got != "xhigh" {
		t.Fatalf("switching Astra max to Terra = %q, %v; want xhigh", got, err)
	}
}

func TestFable52Definition(t *testing.T) {
	model, ok := ResolveModel("claude-fable-5-2")
	if !ok || model.Pricing == nil {
		t.Fatalf("claude-fable-5-2 not in catalog: %+v, %v", model, ok)
	}
	p := *model.Pricing
	// platform.claude.com pricing: $8 / $40, cache read 2.5% of input.
	if model.Name != "Claude Fable 5.2" || model.MaxInput != 1_000_000 ||
		p.Input != 8 || p.Output != 40 || p.CacheRead != 0.2 || p.CacheWrite != 10 || p.CacheWrite1h != 16 {
		t.Fatalf("Fable 5.2 definition = %+v, pricing = %+v", model, p)
	}
	if alias, _ := ResolveModel("fable"); alias.ID != "claude-fable-5-2" {
		t.Fatalf("fable alias = %s, want claude-fable-5-2 (owner decision 08/11)", alias.ID)
	}
	// Fast mode: $16 / $80 per the pricing page, i.e. 2x on every rate, and
	// the cache multipliers stack on top of it.
	if p.FastMultiplier != 2 {
		t.Fatalf("Fable 5.2 FastMultiplier = %v, want 2", p.FastMultiplier)
	}
	u := Usage{Input: 1_000_000, Output: 1_000_000, CacheRead: 1_000_000, Fast: true}
	if got, want := p.Cost(u), 2*(8.0+40+0.2); got != want {
		t.Fatalf("fast cost = %v, want %v", got, want)
	}
}

func TestThinkingAlwaysOn_PerModel(t *testing.T) {
	cases := map[string]bool{
		"claude-fable-5-2":          true,
		"claude-fable-5-1":          true,
		"fable":                     true,
		"claude-fable-5":            true,
		"claude-opus-5-6":           true,
		"claude-opus-5-5":           true,
		"opus":                      true,
		"claude-opus-5":             false,
		"claude-opus-4-8":           false,
		"claude-sonnet-5-6":         true,
		"claude-sonnet-5-5":         false,
		"sonnet":                    true,
		"claude-sonnet-5":           false,
		"claude-haiku-4-5-20251001": false,
		"claude-haiku-5-5":          false,
		"gpt-6-sol":                 false,
	}
	for id, want := range cases {
		if got := ThinkingAlwaysOn(Model{ID: id}); got != want {
			t.Errorf("ThinkingAlwaysOn(%s) = %v, want %v", id, got, want)
		}
	}
}

// TestEffectiveThinkingLevel_AnthropicPerModel pins what a persisted level
// becomes on every catalog Anthropic model.
func TestEffectiveThinkingLevel_AnthropicPerModel(t *testing.T) {
	levels := []string{"off", "low", "medium", "high", "xhigh", "max"}
	want := map[string][]string{
		"claude-fable-5-2":          {"high", "low", "medium", "high", "xhigh", "xhigh"},
		"claude-fable-5-1":          {"high", "low", "medium", "high", "xhigh", "xhigh"},
		"claude-fable-5":            {"high", "low", "medium", "high", "xhigh", "xhigh"},
		"claude-opus-5-6":           {"medium", "low", "medium", "high", "xhigh", "xhigh"},
		"claude-opus-5-5":           {"medium", "low", "medium", "high", "xhigh", "xhigh"},
		"claude-opus-5":             {"off", "low", "medium", "high", "xhigh", "xhigh"},
		"claude-opus-4-8":           {"off", "low", "medium", "high", "xhigh", "xhigh"},
		"claude-sonnet-5-6":         {"medium", "low", "medium", "high", "xhigh", "xhigh"},
		"claude-sonnet-5-5":         {"off", "low", "medium", "high", "xhigh", "xhigh"},
		"claude-sonnet-5":           {"off", "low", "medium", "high", "xhigh", "xhigh"},
		"claude-haiku-4-5-20251001": {"off", "low", "medium", "high", "high", "high"},
		"claude-haiku-5-5":          {"off", "low", "medium", "high", "xhigh", "xhigh"},
	}
	for id, expected := range want {
		model, ok := ResolveModel(id)
		if !ok {
			t.Fatalf("%s must resolve", id)
		}
		for i, level := range levels {
			got, err := EffectiveThinkingLevel(model, level)
			if err != nil || got != expected[i] {
				t.Errorf("EffectiveThinkingLevel(%s, %q) = %q, %v; want %q", id, level, got, err, expected[i])
			}
		}
	}
}

func TestResolveModel_DirectID(t *testing.T) {
	m, ok := ResolveModel("gpt-5.3-codex")
	if !ok {
		t.Fatal("expected ok")
	}
	if m.Provider != "openai" {
		t.Fatalf("provider: %s", m.Provider)
	}
}

func TestResolveModel_ProviderPrefix(t *testing.T) {
	m, ok := ResolveModel("openai/gpt-5.3-codex")
	if !ok {
		t.Fatal("expected ok")
	}
	if m.ID != "gpt-5.3-codex" {
		t.Fatalf("id: %s", m.ID)
	}
	if m.Provider != "openai" {
		t.Fatalf("provider: %s", m.Provider)
	}
}

func TestResolveModel_ProviderPrefixAlias(t *testing.T) {
	m, ok := ResolveModel("anthropic/sonnet")
	if !ok {
		t.Fatal("expected ok for provider/alias")
	}
	if m.ID != "claude-sonnet-5-6" {
		t.Fatalf("id: %s", m.ID)
	}
}

func TestResolveModel_Unknown(t *testing.T) {
	m, ok := ResolveModel("some-future-model")
	if ok {
		t.Fatal("expected not ok")
	}
	if m.ID != "some-future-model" {
		t.Fatalf("id should be passthrough: %s", m.ID)
	}
}

func TestResolveModel_UnknownWithProvider(t *testing.T) {
	m, ok := ResolveModel("google/gemini-2")
	if ok {
		t.Fatal("expected not ok")
	}
	if m.ID != "gemini-2" {
		t.Fatalf("id: %s", m.ID)
	}
	if m.Provider != "google" {
		t.Fatalf("provider: %s", m.Provider)
	}
}

// F16/A6: an explicit provider prefix that mismatches a *known* model's
// registered provider is rejected (ok=false), not silently resolved to the
// wrong provider's model.
func TestResolveModel_ProviderMismatchOnKnownAlias(t *testing.T) {
	m, ok := ResolveModel("openai/sonnet")
	if ok {
		t.Fatal("expected not ok for provider/model mismatch on known alias")
	}
	if m.Provider != "openai" {
		t.Fatalf("provider should be the requested one, got %s", m.Provider)
	}
	if m.ID != "sonnet" {
		t.Fatalf("id should be passthrough, got %s", m.ID)
	}
}

func TestResolveModel_ProviderMismatchOnKnownDirectID(t *testing.T) {
	m, ok := ResolveModel("openai/claude-sonnet-5")
	if ok {
		t.Fatal("expected not ok for provider/model mismatch on known direct id")
	}
	if m.Provider != "openai" {
		t.Fatalf("provider should be the requested one, got %s", m.Provider)
	}
}

// A provider/model spec that resolves to no known model at all remains a
// valid custom-model spec (still ok=false since metadata is absent, but the
// provider/id are preserved verbatim so callers can still use it).
func TestResolveModel_CustomProviderModelStillPreserved(t *testing.T) {
	m, ok := ResolveModel("openai/my-fine-tuned-model")
	if ok {
		t.Fatal("expected not ok (no pricing/context known)")
	}
	if m.Provider != "openai" || m.ID != "my-fine-tuned-model" {
		t.Fatalf("custom provider/model should be preserved verbatim, got %+v", m)
	}
}

// F16/A6: ValidateModelSpec is the entry point CLI/API use to fail fast.
func TestValidateModelSpec(t *testing.T) {
	cases := []struct {
		name    string
		spec    string
		wantErr bool
	}{
		{"known alias", "sonnet", false},
		{"known direct id", "gpt-5.3-codex", false},
		{"known provider/alias", "anthropic/sonnet", false},
		{"known provider/id", "openai/gpt-5.3-codex", false},
		{"provider mismatch on alias", "openai/sonnet", true},
		{"provider mismatch on direct id", "openai/claude-sonnet-5", true},
		{"bare unknown", "some-future-model", true},
		{"custom provider/model", "openai/my-fine-tuned-model", false},
		{"custom unknown provider", "google/gemini-2", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateModelSpec(tc.spec)
			if tc.wantErr && err == nil {
				t.Fatalf("ValidateModelSpec(%q): expected error, got nil", tc.spec)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("ValidateModelSpec(%q): unexpected error: %v", tc.spec, err)
			}
		})
	}
}

func TestListModels_Deduplicated(t *testing.T) {
	models := ListModels()
	if len(models) == 0 {
		t.Fatal("expected models")
	}

	// Check no duplicate IDs.
	seen := make(map[string]bool)
	for _, e := range models {
		if seen[e.Model.ID] {
			t.Fatalf("duplicate: %s", e.Model.ID)
		}
		seen[e.Model.ID] = true
	}
}

func TestListModels_HasGrok47SelectorEntry(t *testing.T) {
	for _, entry := range ListModels() {
		if entry.Model.ID == "grok-4.7" {
			if entry.Model.Provider != "xai" || entry.Alias != "grok" || entry.Model.MaxInput != 500_000 {
				t.Fatalf("Grok 4.7 selector entry = %+v", entry)
			}
			return
		}
	}
	t.Fatal("Grok 4.7 missing from model selector catalog")
}

func TestListModels_HasAliases(t *testing.T) {
	models := ListModels()
	foundAlias := false
	for _, e := range models {
		if e.Alias != "" {
			foundAlias = true
			break
		}
	}
	if !foundAlias {
		t.Fatal("expected at least one alias")
	}
}

func TestListModels_PrefersLexicalAliasOnEqualLength(t *testing.T) {
	for range 100 {
		for _, entry := range ListModels() {
			if entry.Model.ID == "gpt-6.3-astra" && entry.Alias != "astra" {
				t.Fatalf("GPT-6.3 Astra alias = %q, want astra", entry.Alias)
			}
		}
	}
}

// Owner decision 2026-11-18: astra and sol follow GPT-6.2; gpt-6 stays on
// GPT-6 Astra; the older models stay selectable by ID.
func TestResolveModel_GPT6Aliases(t *testing.T) {
	for alias, want := range map[string]string{
		"astra": "gpt-6.3-astra", "gpt-6.2-astra": "gpt-6.2-astra", "gpt-6.3-astra": "gpt-6.3-astra", "sol": "gpt-6.2-sol", "gpt-6": "gpt-6-astra",
		"gpt-6-astra": "gpt-6-astra", "gpt-6.1-sol": "gpt-6.1-sol", "gpt-6-sol": "gpt-6-sol",
	} {
		model, ok := ResolveModel(alias)
		if !ok || model.ID != want {
			t.Errorf("ResolveModel(%q) = %+v, %v; want %s", alias, model, ok, want)
		}
	}
}

func TestListModels_SortedByProvider(t *testing.T) {
	models := ListModels()
	for i := 1; i < len(models); i++ {
		if models[i].Model.Provider < models[i-1].Model.Provider {
			t.Fatalf("not sorted by provider: %s < %s",
				models[i].Model.Provider, models[i-1].Model.Provider)
		}
	}
}

func TestPricing_Cost(t *testing.T) {
	p := &Pricing{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75}
	u := Usage{Input: 1_000_000, Output: 500_000, CacheRead: 2_000_000, CacheWrite: 100_000}
	cost := p.Cost(u)
	// 1M * 3/1M + 500K * 15/1M + 2M * 0.3/1M + 100K * 3.75/1M
	// = 3.0 + 7.5 + 0.6 + 0.375 = 11.475
	want := 11.475
	if cost < want-0.001 || cost > want+0.001 {
		t.Errorf("cost = %f, want %f", cost, want)
	}
}

// TestPricing_Cost_ExtendedCacheWrite covers the 1h/5m cache-write split. The
// extended window bills at 2x input versus 1.25x for the short one, so pricing
// the whole write at the base rate understated the cost of every 1h session.
func TestPricing_Cost_ExtendedCacheWrite(t *testing.T) {
	// Sonnet-shaped rates: 1.25x input for 5m, 2x for 1h.
	p := &Pricing{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75, CacheWrite1h: 6}

	// A write entirely into the 1h window bills at the extended rate.
	if got, want := p.Cost(Usage{CacheWrite: 1_000_000, CacheWrite1h: 1_000_000}), 6.0; math.Abs(got-want) > 1e-9 {
		t.Errorf("all-1h write: cost = %f, want %f", got, want)
	}
	// A mixed write splits: 400K at 6/M + 600K at 3.75/M = 2.4 + 2.25.
	if got, want := p.Cost(Usage{CacheWrite: 1_000_000, CacheWrite1h: 400_000}), 4.65; math.Abs(got-want) > 1e-9 {
		t.Errorf("mixed write: cost = %f, want %f", got, want)
	}
	// No split reported (5m session, or a provider that omits the breakdown):
	// the whole write stays on the base rate, as before.
	if got, want := p.Cost(Usage{CacheWrite: 1_000_000}), 3.75; math.Abs(got-want) > 1e-9 {
		t.Errorf("no split: cost = %f, want %f", got, want)
	}
	// A model with no extended rate ignores the split rather than dropping the
	// tokens: everything bills at CacheWrite.
	noExt := &Pricing{Input: 3, CacheWrite: 3.75}
	if got, want := noExt.Cost(Usage{CacheWrite: 1_000_000, CacheWrite1h: 1_000_000}), 3.75; math.Abs(got-want) > 1e-9 {
		t.Errorf("no extended rate: cost = %f, want %f", got, want)
	}
	// An inconsistent provider report (1h > total) must not bill negative
	// tokens at the base rate; the split is clamped to the total.
	if got, want := p.Cost(Usage{CacheWrite: 500_000, CacheWrite1h: 1_000_000}), 3.0; math.Abs(got-want) > 1e-9 {
		t.Errorf("clamped split: cost = %f, want %f", got, want)
	}
}

func TestPricing_Cost_NilPricing(t *testing.T) {
	var p *Pricing
	cost := p.Cost(Usage{Input: 1000, Output: 500})
	if cost != 0 {
		t.Errorf("nil pricing should return 0, got %f", cost)
	}
}

func TestPricing_Cost_NoCacheFields(t *testing.T) {
	p := &Pricing{Input: 1, Output: 4}
	u := Usage{Input: 1_000_000, Output: 1_000_000, CacheRead: 500_000}
	cost := p.Cost(u)
	// CacheRead price is 0, so only Input + Output
	// 1M * 1/1M + 1M * 4/1M = 5.0
	want := 5.0
	if cost < want-0.001 || cost > want+0.001 {
		t.Errorf("cost = %f, want %f", cost, want)
	}
}

func TestPricing_Cost_Tiers(t *testing.T) {
	p := &Pricing{
		Input: 5, Output: 30, CacheRead: 0.5, CacheWrite: 6.25,
		Tiers: []PricingTier{
			{Threshold: 272_000, Input: 10, Output: 45, CacheRead: 1, CacheWrite: 12.5},
		},
	}

	t.Run("below threshold uses base tier", func(t *testing.T) {
		u := Usage{Input: 271_999, Output: 1000}
		got := p.Cost(u)
		want := float64(271_999)*5/1e6 + float64(1000)*30/1e6
		if got < want-1e-9 || got > want+1e-9 {
			t.Errorf("cost = %v, want %v", got, want)
		}
	})

	t.Run("at threshold uses upper tier", func(t *testing.T) {
		u := Usage{Input: 272_000, Output: 1000}
		got := p.Cost(u)
		want := float64(272_000)*10/1e6 + float64(1000)*45/1e6
		if got < want-1e-9 || got > want+1e-9 {
			t.Errorf("cost = %v, want %v", got, want)
		}
	})

	t.Run("above threshold uses upper tier, applies to whole request", func(t *testing.T) {
		u := Usage{Input: 300_000, Output: 5000, CacheWrite: 1000}
		got := p.Cost(u)
		want := float64(300_000)*10/1e6 + float64(5000)*45/1e6 + float64(1000)*12.5/1e6
		if got < want-1e-9 || got > want+1e-9 {
			t.Errorf("cost = %v, want %v", got, want)
		}
	})

	t.Run("cache read counts toward threshold", func(t *testing.T) {
		// Input alone is below threshold, but Input+CacheRead crosses it.
		u := Usage{Input: 100_000, CacheRead: 200_000, Output: 1000}
		got := p.Cost(u)
		want := float64(100_000)*10/1e6 + float64(1000)*45/1e6 + float64(200_000)*1/1e6
		if got < want-1e-9 || got > want+1e-9 {
			t.Errorf("cost = %v, want %v", got, want)
		}
	})

	t.Run("cache write counts toward threshold", func(t *testing.T) {
		// Responses usage reports cache writes inside input_tokens, but splits
		// them into their own billing bucket. They still occupy context and can
		// put the entire request on the long-context rate.
		u := Usage{Input: 100_000, CacheWrite: 172_000, Output: 1_000}
		got := p.Cost(u)
		want := float64(100_000)*10/1e6 + float64(1_000)*45/1e6 + float64(172_000)*12.5/1e6
		if got < want-1e-9 || got > want+1e-9 {
			t.Errorf("cost = %v, want %v", got, want)
		}
	})

	t.Run("no tiers behaves like base pricing", func(t *testing.T) {
		base := &Pricing{Input: 1, Output: 4}
		u := Usage{Input: 1_000_000, Output: 1_000_000}
		got := base.Cost(u)
		want := 5.0
		if got < want-1e-9 || got > want+1e-9 {
			t.Errorf("cost = %v, want %v", got, want)
		}
	})
}

func TestKnownModels_PricingIsExplicit(t *testing.T) {
	for id, m := range knownModels {
		if m.Pricing == nil {
			t.Errorf("model %s has no pricing", id)
		}
	}
}

// Models name these aliases themselves when delegating ("ask Sol to review
// this"), so specs arrive capitalized or padded. Before this was folded, only
// the exact lowercase form resolved and everything else failed.
func TestResolveModel_CaseAndSpaceInsensitive(t *testing.T) {
	cases := map[string]string{
		"Sol":             "gpt-6.2-sol",
		"SOL":             "gpt-6.2-sol",
		"Terra":           "gpt-6.1-terra",
		"Luna":            "gpt-6-luna",
		"Astra":           "gpt-6.3-astra",
		"Opus":            "claude-opus-5-6",
		"Fable":           "claude-fable-5-2",
		" sol ":           "gpt-6.2-sol",
		"openai/Sol":      "gpt-6.2-sol",
		"ANTHROPIC/Opus":  "claude-opus-5-6",
		"Claude-Sonnet-5": "claude-sonnet-5",
		"Claude Sonnet 5": "claude-sonnet-5",
	}
	for spec, want := range cases {
		m, ok := ResolveModel(spec)
		if !ok {
			t.Errorf("ResolveModel(%q): expected it to resolve", spec)
			continue
		}
		if m.ID != want {
			t.Errorf("ResolveModel(%q) = %q, want %q", spec, m.ID, want)
		}
	}
}

// A custom model ID reaches a provider API verbatim, where case can be
// significant, so folding must stop at the registry lookup.
func TestResolveModel_CustomIDKeepsItsCase(t *testing.T) {
	m, ok := ResolveModel("openai/My-Custom-Model")
	if ok {
		t.Fatal("a custom model is not a known one")
	}
	if m.ID != "My-Custom-Model" {
		t.Fatalf("custom ID was rewritten: got %q", m.ID)
	}
	if m.Provider != "openai" {
		t.Fatalf("provider: %q", m.Provider)
	}
}

// The alias list an agent is shown must come from the registry, so it cannot
// drift as models are added or retired.
func TestModelAliases_ComeFromTheRegistry(t *testing.T) {
	aliases := ModelAliases()
	if len(aliases) == 0 {
		t.Fatal("no aliases returned")
	}
	seen := map[string]bool{}
	for _, alias := range aliases {
		if seen[alias] {
			t.Errorf("duplicate alias %q", alias)
		}
		seen[alias] = true
		if _, ok := ResolveModel(alias); !ok {
			t.Errorf("advertised alias %q does not resolve", alias)
		}
	}
	// Every known model reachable by alias must be advertised under one of
	// them. Synonyms ("grok-4.7-build" alongside "grok") are not listed:
	// the agent needs one working name per model, not every spelling.
	for alias, id := range modelAliases {
		if _, known := knownModels[id]; !known {
			continue
		}
		advertised := false
		for _, shown := range aliases {
			if modelAliases[shown] == id {
				advertised = true
				break
			}
		}
		if !advertised {
			t.Errorf("model %q is reachable via alias %q but never advertised", id, alias)
		}
	}
}

// A suggestion that is wrong is worse than none: it invites a second failed
// attempt. Near misses must be corrected, unrelated names left alone.
func TestSuggestModelAlias(t *testing.T) {
	for spec, want := range map[string]string{
		"sonet":       "sonnet",
		"Sonet":       "sonnet",
		"tera":        "terra",
		"lunna":       "luna",
		"grock":       "grok",
		"opeanai/sol": "sol",
		"banana":      "",
		"":            "",
		"claude":      "",
	} {
		if got := SuggestModelAlias(spec); got != want {
			t.Errorf("SuggestModelAlias(%q) = %q, want %q", spec, got, want)
		}
	}
}

// The official Haiku 5.5 guide caps max_tokens at 128,000, not 128Ki.
func TestReviewHaikuOfficialOutputLimit(t *testing.T) {
	model, ok := ResolveModel("claude-haiku-5-5")
	if !ok {
		t.Fatal("claude-haiku-5-5 must resolve")
	}
	requested := 200_000
	if got := ResolveMaxOutputTokens(model, &requested); got != 128_000 {
		t.Fatalf("max output for requested=200000 = %d, want 128000", got)
	}
}

// Only models whose official guide states max_tokens "128,000" are pinned to
// that figure. The other Anthropic overviews say "128K", which does not settle
// 128,000 vs 131,072, so they keep their existing value until a source does.
func TestAnthropicMaxOutputPinnedBySource(t *testing.T) {
	for id, want := range map[string]int{
		"claude-opus-5-6":   128_000, // models/opus-5-6/overview
		"claude-opus-5-5":   128_000, // prompting-claude-opus-5-5
		"claude-sonnet-5-6": 128_000, // models/sonnet-5-6/overview
		"claude-sonnet-5-5": 128_000, // prompting-claude-sonnet-5-5
		"claude-haiku-5-5":  128_000, // prompting-claude-haiku-5-5
		"claude-fable-5-2":  128_000, // fable-5-2 overview/migration guide: "128k max output tokens"
		"claude-fable-5-1":  131072,  // unverified: overview says only "128K"
		"claude-fable-5":    131072,
		"claude-opus-5":     131072,
		"claude-opus-4-8":   131072,
		"claude-sonnet-5":   131072,
	} {
		model, ok := ResolveModel(id)
		if !ok || model.MaxOutput != want {
			t.Errorf("%s MaxOutput = %d, want %d", id, model.MaxOutput, want)
		}
	}
}

// GPT-6.3 Astra shares the 6.2 Astra figures (developers.openai.com/api/docs/models/gpt-6.3-astra, checked 2026-12-11).
// GPT-6.2 figures: https://developers.openai.com/api/docs/models/gpt-6.2-astra
// and .../gpt-6.2-sol (checked 2026-11-18). The long tier applies to "more
// than 272K input tokens", so it starts at 272_001.
func TestGPT62PricingAndEfforts(t *testing.T) {
	cases := []struct {
		id    string
		want  Pricing
		short float64 // Cost of {269_998 in, 1 cache read, 2000 cache write, 1000 out}
		long  float64 // Cost of {272_001 in, 1 cache read, 2000 cache write, 1000 out}
	}{
		{"gpt-6.3-astra", Pricing{Input: 8, Output: 40, CacheRead: 0.4, CacheWrite: 10, FastMultiplier: 2, Tiers: []PricingTier{{Threshold: 272_001, Input: 16, Output: 60, CacheRead: 0.8, CacheWrite: 20}}},
			269_998*8e-6 + 0.4e-6 + 2000*10e-6 + 1000*40e-6, 272_001*16e-6 + 0.8e-6 + 2000*20e-6 + 1000*60e-6},
		{"gpt-6.2-astra", Pricing{Input: 8, Output: 40, CacheRead: 0.4, CacheWrite: 10, FastMultiplier: 2, Tiers: []PricingTier{{Threshold: 272_001, Input: 16, Output: 60, CacheRead: 0.8, CacheWrite: 20}}},
			269_998*8e-6 + 0.4e-6 + 2000*10e-6 + 1000*40e-6, 272_001*16e-6 + 0.8e-6 + 2000*20e-6 + 1000*60e-6},
		{"gpt-6.2-sol", Pricing{Input: 2, Output: 10, CacheRead: 0.1, CacheWrite: 2.5, FastMultiplier: 2, Tiers: []PricingTier{{Threshold: 272_001, Input: 4, Output: 15, CacheRead: 0.2, CacheWrite: 5}}},
			269_998*2e-6 + 0.1e-6 + 2000*2.5e-6 + 1000*10e-6, 272_001*4e-6 + 0.2e-6 + 2000*5e-6 + 1000*15e-6},
	}
	for _, c := range cases {
		model, ok := ResolveModel(c.id)
		if !ok || model.Pricing == nil || model.MaxInput != 1_050_000 || model.MaxOutput != 128_000 {
			t.Fatalf("%s = %+v, %v", c.id, model, ok)
		}
		if !reflect.DeepEqual(*model.Pricing, c.want) {
			t.Errorf("%s pricing = %+v, want %+v", c.id, *model.Pricing, c.want)
		}
		if got := model.Pricing.Cost(Usage{Input: 269_998, CacheRead: 1, CacheWrite: 2_000, Output: 1_000}); math.Abs(got-c.short) > 1e-12 {
			t.Errorf("%s short cost = %v, want %v", c.id, got, c.short)
		}
		if got := model.Pricing.Cost(Usage{Input: 272_000}); math.Abs(got-272_000*c.want.Input/1e6) > 1e-12 {
			t.Errorf("%s at 272K must still be short context, got %v", c.id, got)
		}
		if got := model.Pricing.Cost(Usage{Input: 272_001, CacheRead: 1, CacheWrite: 2_000, Output: 1_000}); math.Abs(got-c.long) > 1e-12 {
			t.Errorf("%s long cost = %v, want %v", c.id, got, c.long)
		}
		// The API rejects reasoning effort "none": off must map to low.
		for input, want := range map[string]string{"off": "low", "low": "medium", "medium": "high", "high": "xhigh", "xhigh": "max"} {
			if got, err := EffectiveThinkingLevel(model, input); err != nil || got != want {
				t.Errorf("%s EffectiveThinkingLevel(%q) = %q, %v; want %q", c.id, input, got, err, want)
			}
			if got := ThinkingPosition(model, want); got != input {
				t.Errorf("%s ThinkingPosition(%q) = %q, want %q", c.id, want, got, input)
			}
		}
		if got := ReasoningEffortsForModel(model); !reflect.DeepEqual(got, []string{"low", "medium", "high", "xhigh", "max"}) {
			t.Errorf("%s efforts = %v", c.id, got)
		}
	}
}
