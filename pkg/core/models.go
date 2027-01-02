package core

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

var gpt6AstraReasoningEfforts = []string{"low", "medium", "high", "xhigh", "max"}

// Known models with context window sizes and API details.
var knownModels = map[string]Model{
	// --- Anthropic ---
	"claude-fable-5-2": {
		ID: "claude-fable-5-2", Provider: "anthropic", API: "anthropic-messages",
		Name: "Claude Fable 5.2", MaxInput: 1_000_000, MaxOutput: 128_000,
		StepDownModel: "claude-sonnet-5-6",
		// $8 / $40; cache reads are 2.5% of input ($0.20), writes 1.25x / 2x.
		Pricing: &Pricing{Input: 8, Output: 40, CacheRead: 0.2, CacheWrite: 10, CacheWrite1h: 16},
	},
	"claude-fable-5-1": {
		ID: "claude-fable-5-1", Provider: "anthropic", API: "anthropic-messages", Retired: true,
		Name: "Claude Fable 5.1", MaxInput: 1_000_000, MaxOutput: 131072,
		StepDownModel: "claude-sonnet-5-6",
		// Same input/output as Fable 5; cache reads are a quarter of that
		// model's ($0.25 vs $1). Writes stay 1.25x / 2x of input.
		Pricing: &Pricing{Input: 10, Output: 50, CacheRead: 0.25, CacheWrite: 12.5, CacheWrite1h: 20},
	},
	"claude-fable-5": {
		ID: "claude-fable-5", Provider: "anthropic", API: "anthropic-messages", Retired: true,
		Name: "Claude Fable 5", MaxInput: 1_000_000, MaxOutput: 131072,
		StepDownModel: "claude-sonnet-5-6",
		// 90% prompt-cache discount on input applies (cache read ~= Input*0.1).
		// Cache writes: 1.25x input for the 5m window, 2x for the 1h window.
		Pricing: &Pricing{Input: 10, Output: 50, CacheRead: 1, CacheWrite: 12.5, CacheWrite1h: 20},
	},
	"claude-opus-5-6": {
		ID: "claude-opus-5-6", Provider: "anthropic", API: "anthropic-messages",
		Name: "Claude Opus 5.6", MaxInput: 1_000_000, MaxOutput: 128_000,
		StepDownModel: "claude-sonnet-5-6",
		Pricing:       &Pricing{Input: 4, Output: 20, CacheRead: 0.2, CacheWrite: 5, CacheWrite1h: 8},
	},
	"claude-opus-5-5": {
		ID: "claude-opus-5-5", Provider: "anthropic", API: "anthropic-messages", Retired: true,
		Name: "Claude Opus 5.5", MaxInput: 1_000_000, MaxOutput: 128_000,
		StepDownModel: "claude-sonnet-5-5",
		Pricing:       &Pricing{Input: 4, Output: 20, CacheRead: 0.2, CacheWrite: 5, CacheWrite1h: 8},
	},
	"claude-opus-5": {
		ID: "claude-opus-5", Provider: "anthropic", API: "anthropic-messages", Retired: true,
		Name: "Claude Opus 5", MaxInput: 1_000_000, MaxOutput: 131072,
		StepDownModel: "claude-sonnet-5",
		Pricing:       &Pricing{Input: 5, Output: 25, CacheRead: 0.5, CacheWrite: 6.25, CacheWrite1h: 10},
	},
	"claude-opus-4-8": {
		ID: "claude-opus-4-8", Provider: "anthropic", API: "anthropic-messages", Retired: true,
		Name: "Claude Opus 4.8", MaxInput: 1_000_000, MaxOutput: 131072,
		StepDownModel: "claude-sonnet-5-6",
		Pricing:       &Pricing{Input: 5, Output: 25, CacheRead: 0.5, CacheWrite: 6.25, CacheWrite1h: 10},
	},
	"claude-sonnet-5-6": {
		ID: "claude-sonnet-5-6", Provider: "anthropic", API: "anthropic-messages",
		Name: "Claude Sonnet 5.6", MaxInput: 1_000_000, MaxOutput: 128_000,
		Pricing: &Pricing{Input: 2, Output: 10, CacheRead: 0.1, CacheWrite: 2.5, CacheWrite1h: 4},
	},
	"claude-sonnet-5-5": {
		ID: "claude-sonnet-5-5", Provider: "anthropic", API: "anthropic-messages", Retired: true,
		Name: "Claude Sonnet 5.5", MaxInput: 1_000_000, MaxOutput: 128_000,
		Pricing: &Pricing{Input: 2, Output: 10, CacheRead: 0.1, CacheWrite: 2.5, CacheWrite1h: 4},
	},
	"claude-sonnet-5": {
		ID: "claude-sonnet-5", Provider: "anthropic", API: "anthropic-messages", Retired: true,
		Name: "Claude Sonnet 5", MaxInput: 1_000_000, MaxOutput: 131072,
		Pricing: &Pricing{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75, CacheWrite1h: 6},
	},
	"claude-haiku-5-5": {
		ID: "claude-haiku-5-5", Provider: "anthropic", API: "anthropic-messages",
		Name: "Claude Haiku 5.5", MaxInput: 1_000_000, MaxOutput: 128_000,
		// Priced by prompt length: a request whose prompt (input + cache reads
		// + cache writes) is over 100,000 tokens pays the higher rates on all
		// of its tokens. Threshold is inclusive, so 100,001 is the first long
		// request. https://platform.claude.com/docs/en/models/haiku-5-5/overview
		Pricing: &Pricing{
			Input: 0.1, Output: 0.5, CacheRead: 0.01, CacheWrite: 0.125, CacheWrite1h: 0.2,
			Tiers: []PricingTier{
				{Threshold: 100_001, Input: 0.5, Output: 2.5, CacheRead: 0.05, CacheWrite: 0.625, CacheWrite1h: 1},
			},
		},
	},
	"claude-haiku-4-5-20251001": {
		ID: "claude-haiku-4-5-20251001", Provider: "anthropic", API: "anthropic-messages", Retired: true,
		Name: "Claude Haiku 4.5", MaxInput: 200_000, MaxOutput: 65536,
		Pricing: &Pricing{Input: 1, Output: 5, CacheRead: 0.1, CacheWrite: 1.25, CacheWrite1h: 2},
	},

	// --- OpenAI ---
	"gpt-5.3-codex": {
		ID: "gpt-5.3-codex", Provider: "openai", API: "openai-chat", Retired: true,
		Name: "GPT-5.3 Codex", MaxInput: 400_000, MaxOutput: 16384,
		Pricing: &Pricing{Input: 1.75, Output: 14, CacheRead: 0.175},
	},
	"gpt-5.3-codex-spark": {
		ID: "gpt-5.3-codex-spark", Provider: "openai", API: "openai-chat", Retired: true,
		Name: "GPT-5.3 Codex Spark", MaxInput: 128_000, MaxOutput: 16384,
		Pricing: &Pricing{Input: 1.75, Output: 14, CacheRead: 0.175},
	},
	"gpt-5.2-codex": {
		ID: "gpt-5.2-codex", Provider: "openai", API: "openai-chat", Retired: true,
		Name: "GPT-5.2 Codex", MaxInput: 256_000, MaxOutput: 16384,
		Pricing: &Pricing{Input: 1.25, Output: 10, CacheRead: 0.125},
	},
	"gpt-6.3-astra": {
		ID: "gpt-6.3-astra", Provider: "openai", API: "openai-chat",
		Name: "GPT-6.3 Astra", MaxInput: 1_050_000, MaxOutput: 128_000,
		StepDownModel: "gpt-6.2-sol",
		// Short-context (up to 272K input) pricing is $8/$40 input/output.
		// OpenAI bills the whole request at 2x input and cache rates and 1.5x
		// output above it, so the tier starts one token past 272K.
		Pricing: &Pricing{
			Input: 8, Output: 40, CacheRead: 0.4, CacheWrite: 10,
			Tiers: []PricingTier{
				{Threshold: 272_001, Input: 16, Output: 60, CacheRead: 0.8, CacheWrite: 20},
			},
		},
	},
	"gpt-6.2-astra": {
		ID: "gpt-6.2-astra", Provider: "openai", API: "openai-chat", Retired: true,
		Name: "GPT-6.2 Astra", MaxInput: 1_050_000, MaxOutput: 128_000,
		StepDownModel: "gpt-6.2-sol",
		// Short-context (up to 272K input) pricing is $8/$40 input/output.
		// OpenAI bills the whole request at 2x input and cache rates and 1.5x
		// output above it, so the tier starts one token past 272K.
		Pricing: &Pricing{
			Input: 8, Output: 40, CacheRead: 0.4, CacheWrite: 10,
			Tiers: []PricingTier{
				{Threshold: 272_001, Input: 16, Output: 60, CacheRead: 0.8, CacheWrite: 20},
			},
		},
	},
	"gpt-6.2-sol": {
		ID: "gpt-6.2-sol", Provider: "openai", API: "openai-chat",
		Name: "GPT-6.2 Sol", MaxInput: 1_050_000, MaxOutput: 128_000,
		// Short-context (up to 272K input) pricing is $2/$10 input/output.
		// OpenAI bills the whole request at 2x input and cache rates and 1.5x
		// output above it, so the tier starts one token past 272K.
		Pricing: &Pricing{
			Input: 2, Output: 10, CacheRead: 0.1, CacheWrite: 2.5,
			Tiers: []PricingTier{
				{Threshold: 272_001, Input: 4, Output: 15, CacheRead: 0.2, CacheWrite: 5},
			},
		},
	},
	"gpt-6-astra": {
		ID: "gpt-6-astra", Provider: "openai", API: "openai-chat", Retired: true,
		Name: "GPT-6 Astra", MaxInput: 1_050_000, MaxOutput: 128_000,
		StepDownModel: "gpt-6.2-sol",
		// Short-context (<=272K input) pricing shown here. Long-context
		// (>272K input) prompts are billed at 2x input and 1.5x output.
		Pricing: &Pricing{
			Input: 10, Output: 50, CacheRead: 1, CacheWrite: 12.5,
			Tiers: []PricingTier{
				{Threshold: 272_001, Input: 20, Output: 75, CacheRead: 2, CacheWrite: 25},
			},
		},
	},
	"gpt-6.1-terra": {
		ID: "gpt-6.1-terra", Provider: "openai", API: "openai-chat",
		Name: "GPT-6.1 Terra", MaxInput: 1_050_000, MaxOutput: 128_000,
		// Short-context (up to 272K input) pricing is $1/$5 input/output.
		// OpenAI bills the whole request at 2x input and cache rates and 1.5x
		// output above it, so the tier starts one token past 272K.
		Pricing: &Pricing{
			Input: 1, Output: 5, CacheRead: 0.05, CacheWrite: 1.25,
			Tiers: []PricingTier{
				{Threshold: 272_001, Input: 2, Output: 7.5, CacheRead: 0.1, CacheWrite: 2.5},
			},
		},
	},
	"gpt-6-sol": {
		ID: "gpt-6-sol", Provider: "openai", API: "openai-chat",
		Name: "GPT-6 Sol", MaxInput: 1_050_000, MaxOutput: 128_000,
		// Short-context (under 272K tokens) pricing is $2/$10 input/output.
		// OpenAI bills the whole request at its long-context rates above it.
		Pricing: &Pricing{
			Input: 2, Output: 10, CacheRead: 0.2, CacheWrite: 2.5,
			Tiers: []PricingTier{
				{Threshold: 272_000, Input: 4, Output: 15, CacheRead: 0.4, CacheWrite: 5},
			},
		},
	},
	"gpt-6.1-sol": {
		ID: "gpt-6.1-sol", Provider: "openai", API: "openai-chat", Retired: true,
		Name: "GPT-6.1 Sol", MaxInput: 1_050_000, MaxOutput: 128_000,
		// Short-context (up to 272K input tokens) pricing is $2/$10 input/output.
		// OpenAI bills the whole request at its long-context rates above it.
		Pricing: &Pricing{
			Input: 2, Output: 10, CacheRead: 0.1, CacheWrite: 2.5,
			Tiers: []PricingTier{
				{Threshold: 272_001, Input: 4, Output: 15, CacheRead: 0.2, CacheWrite: 5},
			},
		},
	},
	"gpt-5.6-sol": {
		ID: "gpt-5.6-sol", Provider: "openai", API: "openai-chat", Retired: true,
		Name: "GPT-5.6 Sol", MaxInput: 1_050_000, MaxOutput: 128_000,
		// Short-context (<=272K input) pricing shown here. Long-context
		// (>272K input) prompts are billed at 2x input and 1.5x output.
		Pricing: &Pricing{
			Input: 5, Output: 30, CacheRead: 0.5, CacheWrite: 6.25,
			Tiers: []PricingTier{
				{Threshold: 272_000, Input: 10, Output: 45, CacheRead: 1, CacheWrite: 12.5},
			},
		},
	},
	// Retired Daybreak alias. Daybreak is now a mode on GPT-6 Sol (see
	// daybreak.go); this entry stays so the history recorded under it keeps
	// its price and identity. It answered under gpt-5.6-sol, hence AliasOf
	// and Sol's pricing. Not offered for new sessions (see ListModels).
	"gpt-daybreak-blue-latest": {
		ID: "gpt-daybreak-blue-latest", Provider: "openai", API: "openai-chat", Retired: true,
		Name: "Daybreak Blue", MaxInput: 1_050_000, MaxOutput: 128_000,
		AliasOf: "gpt-5.6-sol",
		Pricing: &Pricing{
			Input: 5, Output: 30, CacheRead: 0.5, CacheWrite: 6.25,
			Tiers: []PricingTier{
				{Threshold: 272_000, Input: 10, Output: 45, CacheRead: 1, CacheWrite: 12.5},
			},
		},
	},
	"gpt-5.6-terra": {
		ID: "gpt-5.6-terra", Provider: "openai", API: "openai-chat", Retired: true,
		Name: "GPT-5.6 Terra", MaxInput: 1_050_000, MaxOutput: 128_000,
		// Short-context (<=272K input) pricing shown here. Long-context
		// (>272K input) prompts are billed at 2x input and 1.5x output.
		Pricing: &Pricing{
			Input: 2, Output: 12, CacheRead: 0.2, CacheWrite: 2.5,
			Tiers: []PricingTier{
				{Threshold: 272_000, Input: 4, Output: 18, CacheRead: 0.4, CacheWrite: 5},
			},
		},
	},
	"gpt-6-luna": {
		ID: "gpt-6-luna", Provider: "openai", API: "openai-chat",
		Name: "GPT-6 Luna", MaxInput: 1_050_000, MaxOutput: 128_000,
		// Short-context (under 272K tokens) pricing is $0.10/$0.50 input/output.
		// OpenAI bills the whole request at its long-context rates above it.
		Pricing: &Pricing{
			Input: 0.1, Output: 0.5, CacheRead: 0.01, CacheWrite: 0.125,
			Tiers: []PricingTier{
				{Threshold: 272_000, Input: 0.2, Output: 0.75, CacheRead: 0.02, CacheWrite: 0.25},
			},
		},
	},
	"gpt-5.6-luna": {
		ID: "gpt-5.6-luna", Provider: "openai", API: "openai-chat", Retired: true,
		Name: "GPT-5.6 Luna", MaxInput: 1_050_000, MaxOutput: 128_000,
		// Short-context (<=272K input) pricing shown here. Long-context
		// (>272K input) prompts are billed at 2x input and 1.5x output.
		Pricing: &Pricing{
			Input: 0.2, Output: 1.2, CacheRead: 0.02, CacheWrite: 0.25,
			Tiers: []PricingTier{
				{Threshold: 272_000, Input: 0.4, Output: 1.8, CacheRead: 0.04, CacheWrite: 0.5},
			},
		},
	},
	"gpt-5.5": {
		ID: "gpt-5.5", Provider: "openai", API: "openai-chat", Retired: true,
		Name: "GPT-5.5", MaxInput: 1_050_000, MaxOutput: 128_000,
		// Short-context (<=200K input) pricing shown here. Long-context
		// (>200K input) prompts are billed at higher rates.
		Pricing: &Pricing{
			Input: 5, Output: 30, CacheRead: 0.5,
			Tiers: []PricingTier{
				{Threshold: 200_000, Input: 10, Output: 45, CacheRead: 1},
			},
		},
	},
	"gpt-5.4-mini": {
		ID: "gpt-5.4-mini", Provider: "openai", API: "openai-chat", Retired: true,
		Name: "GPT-5.4 Mini", MaxInput: 400_000, MaxOutput: 128_000,
		Pricing: &Pricing{Input: 0.75, Output: 4.5, CacheRead: 0.075},
	},

	// --- xAI ---
	// Grok 4.5 charges its long-context rate to the whole request once the
	// prompt reaches 200K tokens, including cached input.
	"grok-4.5": {
		ID: "grok-4.5", Provider: "xai", API: "xai-responses", Retired: true,
		Name: "Grok 4.5", MaxInput: 500_000,
		Pricing: &Pricing{
			Input: 2, Output: 6, CacheRead: 0.3,
			Tiers: []PricingTier{
				{Threshold: 200_000, Input: 4, Output: 12, CacheRead: 0.6},
			},
		},
	},
	// Grok 4.6 applies the same whole-request long-context rule as 4.5, but its
	// cached input costs more (0.5 vs 0.3), which dominates in long sessions.
	"grok-4.6": {
		ID: "grok-4.6", Provider: "xai", API: "xai-responses", Retired: true,
		Name: "Grok 4.6", MaxInput: 500_000,
		Pricing: &Pricing{
			Input: 2, Output: 6, CacheRead: 0.5,
			Tiers: []PricingTier{
				{Threshold: 200_000, Input: 4, Output: 12, CacheRead: 1},
			},
		},
	},
	// Grok 4.7 applies the same whole-request long-context rule and token rates
	// as 4.6, including the doubled rates after the 200K-token threshold.
	"grok-4.7": {
		ID: "grok-4.7", Provider: "xai", API: "xai-responses",
		Name: "Grok 4.7", MaxInput: 500_000,
		Pricing: &Pricing{
			Input: 2, Output: 6, CacheRead: 0.5,
			Tiers: []PricingTier{
				{Threshold: 200_000, Input: 4, Output: 12, CacheRead: 1},
			},
		},
	},

	// --- Antigravity ---
	// agy's own default model. The models agy advertises are registered at
	// run time (RegisterProviderModels) as "agy.<value>".
	"antigravity": {
		ID: "antigravity", Provider: "antigravity", Name: "Gemini (Antigravity default)",
		// Paid by the user's Google plan, not per token.
		Pricing: &Pricing{},
	},

	// --- Meta ---
	// MaxOutput is not published. api.meta.ai accepts large
	// max_output_tokens values but reserves that capacity against the account's
	// output rate limit (a 5M request is refused with rate_limit_exceeded), so
	// this stays at the same cap as the other 1M-context models.
	"muse-spark-1.3": {
		ID: "muse-spark-1.3", Provider: "meta", API: "meta-responses",
		Name: "Muse Spark 1.3", MaxInput: 1_000_000, MaxOutput: 131072,
		Pricing: &Pricing{Input: 1.25, Output: 4.25, CacheRead: 0.15},
	},
	// The contributor SKU is cheap because Meta trains on its prompts. The
	// display name has to say so: it is the whole trade-off of picking it.
	"muse-spark-1.3-contributor": {
		ID: "muse-spark-1.3-contributor", Provider: "meta", API: "meta-responses",
		Name: "Muse Spark 1.3 (contributor, data shared)", MaxInput: 1_000_000, MaxOutput: 131072,
		Pricing: &Pricing{Input: 0.10, Output: 0.20, CacheRead: 0.002},
	},
	// Ember is Standard mode only (no contributor SKU). Unlike Spark it bills
	// a request whose input, cache included, exceeds 200K tokens entirely at
	// the long rates. Limits and prices: dev.meta.ai/docs/muse-ember and
	// /docs/pricing-rate-limits.
	"muse-ember-1.0": {
		ID: "muse-ember-1.0", Provider: "meta", API: "meta-responses",
		Name: "Muse Ember 1.0", MaxInput: 1_048_576, MaxOutput: 524_288,
		Pricing: &Pricing{
			Input: 0.10, Output: 0.50, CacheRead: 0.004,
			Tiers: []PricingTier{
				{Threshold: 200_001, Input: 0.30, Output: 1.50, CacheRead: 0.012},
			},
		},
	},
}

// ReasoningEffortsForModel returns the validated reasoning efforts a model
// accepts; empty for a provider model that names no levels at all. A nil
// result preserves the Responses API's existing behavior for
// models without an explicit capability declaration.
func ReasoningEffortsForModel(model Model) []string {
	if levels := CustomThinking(model); levels != nil {
		return levels
	}
	providerModels.RLock()
	efforts, named := providerModels.efforts[strings.ToLower(model.ID)]
	providerModels.RUnlock()
	if named && efforts != nil {
		return efforts // empty: a model with no thinking levels at all
	}
	if usesShiftedGPT6Efforts(model) {
		return gpt6AstraReasoningEfforts
	}
	return nil
}

// providerModels holds the models a provider advertises at run time, by id.
// They never shadow a built-in id.
var providerModels struct {
	sync.RWMutex
	byID map[string]Model
	// efforts labels the selector's thinking positions of a model that names
	// its levels itself (ReasoningEffortsForModel).
	efforts map[string][]string
}

// RegisterProviderModels replaces the run-time models of provider, and the
// thinking labels of each of its models that names its levels itself
// (efforts, by model id).
func RegisterProviderModels(provider string, models []Model, efforts map[string][]string) {
	providerModels.Lock()
	defer providerModels.Unlock()
	next := map[string]Model{}
	nextEfforts := map[string][]string{}
	for id, m := range providerModels.byID {
		if m.Provider != provider {
			next[id] = m
			nextEfforts[id] = providerModels.efforts[id]
		}
	}
	for _, m := range models {
		id := strings.ToLower(m.ID)
		if _, builtIn := knownModels[id]; !builtIn {
			next[id] = m
		}
	}
	// Labels may also name a built-in model of the provider (its default).
	for id, e := range efforts {
		nextEfforts[strings.ToLower(id)] = e
	}
	providerModels.byID, providerModels.efforts = next, nextEfforts
}

func providerHasModels(provider string) bool {
	providerModels.RLock()
	defer providerModels.RUnlock()
	for _, m := range providerModels.byID {
		if m.Provider == provider {
			return true
		}
	}
	return false
}

func providerModel(id string) (Model, bool) {
	providerModels.RLock()
	defer providerModels.RUnlock()
	m, ok := providerModels.byID[id]
	return m, ok
}

func init() {
	for _, model := range knownModels {
		if model.Pricing != nil && supportsFastModel(model) {
			model.Pricing.FastMultiplier = FastCostMultiplier(model)
		}
	}
}

// Short aliases → full model ID.
var modelAliases = map[string]string{
	// Anthropic
	"sonnet": "claude-sonnet-5-6",
	"opus":   "claude-opus-5-6",
	"haiku":  "claude-haiku-5-5",
	"fable":  "claude-fable-5-2",
	// OpenAI
	"astra": "gpt-6.3-astra",
	"sol":   "gpt-6.2-sol",
	"terra": "gpt-6.1-terra",
	"luna":  "gpt-6-luna",
	// xAI
	"grok": "grok-4.7",
	// The subscription backend names the same models "-build"; the API backend
	// omits the suffix. Same model, same pricing, so both spellings resolve to
	// one entry and cost/identity work whichever backend answered.
	"grok-4.7-build": "grok-4.7",
	// Meta
	"muse": "muse-spark-1.3",
	// Antigravity
	"gemini": "antigravity",
	// These name models agy advertises, so they only resolve once its model
	// catalog has been learned (RegisterProviderModels).
	"neon":     "agy.gemini-4-neon",
	"carbon":   "agy.gemini-4-carbon",
	"hydrogen": "agy.gemini-4-hydrogen",
}

// Historical spellings remain reserved and resolvable, but never advertised.
var legacyModelAliases = map[string]string{
	"codex":          "gpt-5.3-codex",
	"codex-spark":    "gpt-5.3-codex-spark",
	"codex-5.2":      "gpt-5.2-codex",
	"gpt-6":          "gpt-6-astra",
	"gpt-5.6":        "gpt-5.6-sol",
	"gpt5":           "gpt-5.5",
	"gpt5-mini":      "gpt-5.4-mini",
	"gpt5.5":         "gpt-5.5",
	"grok-4.6-build": "grok-4.6",
	"grok-4.5-build": "grok-4.5",
}

func modelAliasID(alias string) string {
	if id := modelAliases[alias]; id != "" {
		return id
	}
	return legacyModelAliases[alias]
}

// aliasTarget returns the model an alias names: a built-in one, or one a
// provider registered at run time.
func aliasTarget(alias string) (Model, bool) {
	full := modelAliasID(alias)
	if full == "" {
		return Model{}, false
	}
	return registeredModel(full)
}

func registeredModel(full string) (Model, bool) {
	if m, ok := catalog().byID[full]; ok {
		return m, true
	}
	if m, ok := knownModels[full]; ok {
		return m, true
	}
	return providerModel(full)
}

// ResolveModel resolves a model specifier to a fully-populated Model.
//
// Accepted formats:
//   - "sonnet"                     → alias lookup
//   - "claude-sonnet-4-6"   → direct registry lookup
//   - "anthropic/claude-sonnet-4"  → provider prefix (strips prefix, looks up rest)
//   - "openai/gpt-5.3-codex"      → provider prefix
//
// Otherwise a bare spec must match whole segments of exactly one visible
// model. ValidateModelSpec reports the choices when it is ambiguous.
// For unknown models, returns a Model with MaxInput=0 and ok=false.
//
// When a "provider/model" spec resolves to a known model whose registered
// Provider differs from the requested prefix (e.g. "openai/sonnet", where
// "sonnet" is an Anthropic model), ok is false — a provider/model mismatch on
// a *known* model name is treated as caller error, not as an intentional
// custom model. A provider/model pair that resolves to no known model at all
// is still accepted as a legitimate custom model spec (ok=false, but
// Provider/ID are populated verbatim so callers can still use it — pricing
// and context-window metadata will simply be absent). Use ValidateModelSpec
// to distinguish these two ok=false cases when that matters (e.g. to decide
// whether to fail fast at config-parse time).
func ResolveModel(spec string) (Model, bool) {
	m, ok, _ := resolveModelSpec(spec)
	return m, ok
}

// ValidateModelSpec reports whether spec can possibly be used to build a
// provider, without needing pricing/context metadata for it. It rejects two
// cases ResolveModel alone can't distinguish by its return value:
//   - a bare (no "provider/" prefix) spec that isn't a known alias, model
//     ID, display name, or unique segment match
//   - a "provider/model" spec whose model portion IS a known model but
//     registered under a *different* provider (almost certainly a typo,
//     e.g. "openai/sonnet" — sonnet is an Anthropic model)
//
// A "provider/model" spec whose model portion is simply absent from the
// registry is accepted (nil error): it's treated as a legitimate custom
// model, just without pricing/context-window metadata.
func ValidateModelSpec(spec string) error {
	m, ok, err := resolveModelSpec(spec)
	if err != nil || ok || m.Provider != "" {
		return err
	}
	if full, isAlias := modelAliases[strings.ToLower(strings.TrimSpace(spec))]; isAlias {
		// The alias is real but its model is not registered: say why, instead
		// of calling a documented name unknown.
		if strings.HasPrefix(full, "agy.") {
			if providerHasModels("antigravity") {
				return fmt.Errorf("model %q is %s, which agy doesn't offer right now", spec, full)
			}
			return fmt.Errorf("model %q is %s, which is not available: no Antigravity model list has been learned yet, so install agy and open a session with it first", spec, full)
		}
		return fmt.Errorf("model %q is %s, which is not available", spec, full)
	}
	return fmt.Errorf("unknown model %q (use \"<provider>/<model-id>\" for a custom model)", spec)
}

func resolveModelSpec(spec string) (Model, bool, error) {
	spec = strings.TrimSpace(spec)
	m, ok, mismatch := resolveExactModel(spec)
	if mismatch {
		return m, false, fmt.Errorf("model %q: provider/model mismatch (that model is registered under a different provider)", spec)
	}
	// Explicit routes (including unknown custom IDs) and reserved aliases must
	// never be reinterpreted as a search across other providers.
	if ok || m.Provider != "" || modelAliases[strings.ToLower(spec)] != "" {
		return m, ok, nil
	}
	matches := matchingModels(spec)
	switch len(matches) {
	case 0:
		return m, false, nil
	case 1:
		return matches[0].Model, true, nil
	default:
		var choices []string
		for _, e := range matches {
			choices = append(choices, e.Description())
		}
		return m, false, fmt.Errorf("ambiguous model %q — matches:\n%s", spec, strings.Join(choices, "\n"))
	}
}

// mismatch distinguishes an explicit route to the wrong provider from a
// genuine custom model that has no registry metadata.
func resolveExactModel(spec string) (m Model, ok bool, mismatch bool) {
	// Models write these names themselves ("ask Sol to review this"), so a spec
	// arrives capitalized or padded as often as not. Every alias, known ID and
	// provider name in the registry is lowercase, so folding case here only
	// makes specs resolve that would otherwise fail — it cannot change an
	// existing match. Custom "provider/model" IDs are NOT folded below: those
	// reach a real provider API, where case can be significant.
	lower := strings.ToLower(spec)

	// "daybreak" is a mode, not a model: it names GPT-6 Sol, and the callers
	// that care ask ResolveModelDaybreak whether the program comes with it.
	// The retired alias's id still resolves to its own entry below, because
	// history recorded under it is priced and identified by it.
	if lower == daybreakSpec || lower == "openai/"+daybreakSpec {
		m, _ := registeredModel(DaybreakModelID)
		return m, true, false
	}

	// Check alias first.
	if m, ok := aliasTarget(lower); ok {
		return m, true, false
	}

	// A slash starts an explicit route. Never search for the full spec as
	// a custom ID, even if its provider is unknown or has been removed.
	if m, ok := registeredModel(lower); ok && (!strings.Contains(lower, "/") || IsAgentProvider(m.Provider)) {
		return m, true, false
	}

	// Fallback: match by display Name (handles legacy session data
	// that stored "Claude Sonnet 4.6" instead of "claude-sonnet-4-6").
	for id, m := range knownModels {
		if strings.EqualFold(m.Name, spec) {
			resolved, _ := registeredModel(id)
			return resolved, true, false
		}
	}

	// Try provider/model format.
	if idx := strings.IndexByte(spec, '/'); idx > 0 {
		provider := strings.ToLower(spec[:idx])
		modelID := strings.TrimSpace(spec[idx+1:])
		// Only the lookup is case-folded; modelID keeps its original case so an
		// unknown one can still be passed through to its provider verbatim.
		lowerID := strings.ToLower(modelID)

		if m, ok := catalog().models[modelRoute{provider, lowerID}]; ok {
			return m, true, false
		}

		// An agent provider names its own models: after the first "/" comes
		// one of its model values, which may contain "/" itself
		// ("<agent>/<vendor>/<model>") and never means another provider's model.
		if IsAgentProvider(provider) {
			if m, ok := aliasTarget(lowerID); ok && m.Provider == provider {
				return m, true, false
			}
			if m, ok := agentModel(provider, modelID); ok {
				return m, true, false
			}
		}

		// Alias after stripping provider.
		if m, ok := aliasTarget(lowerID); ok {
			if m.Provider != provider {
				// Explicit provider mismatches the provider of the known
				// model the alias resolves to (e.g. "openai/sonnet"). This
				// is very likely a typo, not a real custom model — surface
				// it as unresolved rather than silently ignoring the
				// requested provider.
				return Model{ID: modelID, Provider: provider}, false, true
			}
			return m, true, false
		}

		// Direct lookup of model ID part.
		if m, ok := registeredModel(lowerID); ok {
			if m.Provider != provider {
				return Model{ID: modelID, Provider: provider}, false, true
			}
			return m, true, false
		}

		// Unknown model with explicit provider: treated as a valid custom
		// model spec (provider/model), just without pricing/context metadata.
		return Model{ID: modelID, Provider: provider}, false, false
	}

	return Model{ID: spec}, false, false
}

// ModelEntry pairs a catalog model with its shortest alias.
type ModelEntry struct {
	Model Model
	Alias string // shortest alias, empty if none
}

// modelDisplayOrder is the explicit order models appear in selectors (web
// dropdown). Grouped by provider, and within each provider roughly by
// generation and capability. Unranked models follow in provider/name order.
var modelDisplayOrder = []string{
	// Anthropic
	"claude-fable-5-2",
	"claude-opus-5-6",
	"claude-sonnet-5-6",
	"claude-haiku-5-5",
	// Antigravity (its advertised models follow, unranked)
	"antigravity",
	// Meta
	"muse-spark-1.3",
	"muse-spark-1.3-contributor",
	"muse-ember-1.0",
	// OpenAI
	"gpt-6.3-astra",
	"gpt-6.2-sol",
	"gpt-6.1-terra",
	DaybreakModelID, // GPT-6 Sol, not the newer model behind "sol"
	"gpt-6-luna",
	// xAI
	"grok-4.7",
}

// ListModels returns the visible catalog in selector order, once per route.
func ListModels() []ModelEntry {
	return listModels(false)
}

// SessionModelCatalog includes metadata for sessions using retired models.
// The legacy Daybreak alias is a mode now, never a separate session model.
func SessionModelCatalog() []ModelEntry {
	return listModels(true)
}

func listModels(includeRetired bool) []ModelEntry {
	byRoute := make(map[modelRoute]Model)
	for _, m := range knownModels {
		byRoute[modelRoute{m.Provider, strings.ToLower(m.ID)}] = m
	}
	providerModels.RLock()
	for _, m := range providerModels.byID {
		byRoute[modelRoute{m.Provider, strings.ToLower(m.ID)}] = m
	}
	providerModels.RUnlock()
	for route, m := range catalog().models {
		byRoute[route] = m
	}

	// Build reverse alias map: canonical ID → shortest alias. Equal-length
	// aliases use lexical order so map iteration cannot change what is shown.
	aliases := make(map[string]string)
	for alias, canonicalID := range modelAliases {
		if existing, ok := aliases[canonicalID]; !ok || len(alias) < len(existing) || len(alias) == len(existing) && alias < existing {
			aliases[canonicalID] = alias
		}
	}

	// Explicit display rank: listed models keep modelDisplayOrder; the rest
	// sort after them (provider then name).
	rank := make(map[string]int, len(modelDisplayOrder))
	for i, id := range modelDisplayOrder {
		rank[id] = i
	}

	result := make([]ModelEntry, 0, len(byRoute))
	for _, m := range byRoute {
		if m.ID == LegacyDaybreakModelID || (m.Retired && !includeRetired) {
			continue
		}
		alias := aliases[m.ID]
		if native, ok := knownModels[strings.ToLower(m.ID)]; ok && native.Provider != m.Provider {
			alias = ""
		}
		result = append(result, ModelEntry{
			Model: m,
			Alias: alias,
		})
	}

	sort.Slice(result, func(i, j int) bool {
		ri, oki := rank[result[i].Model.ID]
		rj, okj := rank[result[j].Model.ID]
		if oki && okj && ri != rj {
			return ri < rj
		}
		if oki != okj {
			return oki // ranked models come before unranked
		}
		if result[i].Model.Provider != result[j].Model.Provider {
			return result[i].Model.Provider < result[j].Model.Provider
		}
		if result[i].Model.Name != result[j].Model.Name {
			return result[i].Model.Name < result[j].Model.Name
		}
		return result[i].Model.ID < result[j].Model.ID
	})

	return result
}

// ModelAliases returns every alias that resolves to a known model, in the
// curated display order. Callers that need to *tell* a model which names are
// valid must derive the list from here rather than writing one by hand: a
// hand-kept copy silently drifts from modelAliases as models come and go.
func ModelAliases() []string {
	seen := make(map[string]bool, len(modelAliases))
	var aliases []string
	for _, entry := range ListModels() {
		if entry.Alias != "" && !seen[entry.Alias] {
			seen[entry.Alias] = true
			aliases = append(aliases, entry.Alias)
		}
	}
	// Daybreak is a mode, independent of its base model's visibility.
	return append(aliases, daybreakSpec)
}

// AllowedModelAliases returns the aliases of the models whose IDs appear in
// allowedIDs, in the same curated order as ModelAliases.
//
// An empty (or nil) allowedIDs means "no restriction" and yields every alias:
// the allowlist is opt-in, so an unset one must never shrink what callers may
// offer. IDs matching no known model are skipped rather than reported — the
// registry changes over time and a stale saved entry must not invalidate the
// rest of the list.
func AllowedModelAliases(allowedIDs []string) []string {
	if len(allowedIDs) == 0 {
		return ModelAliases()
	}
	seen := make(map[string]bool, len(allowedIDs))
	var aliases []string
	for _, entry := range ListModels() {
		if entry.Alias == "" || seen[entry.Alias] || !IsModelAllowed(entry.Model, allowedIDs) {
			continue
		}
		seen[entry.Alias] = true
		aliases = append(aliases, entry.Alias)
	}
	if daybreakAllowed(allowedIDs) {
		aliases = append(aliases, daybreakSpec)
	}
	return aliases
}

// SubagentStepDown returns the mid-tier sibling model a new subagent should
// use when launched from a flagship parent without an explicit model.
// Built-in flagship models declare StepDownModel in knownModels; runtime-
// discovered models (such as Antigravity's agy.* catalog) derive their
// same-provider sibling when present in the registry.
func SubagentStepDown(parent Model) (Model, bool) {
	id := strings.ToLower(strings.TrimSpace(parent.ID))
	if id == "" {
		return Model{}, false
	}
	target := strings.TrimSpace(parent.StepDownModel)
	if target == "" {
		if reg, ok := registeredModel(id); ok && (parent.Provider == "" || reg.Provider == parent.Provider) {
			target = strings.TrimSpace(reg.StepDownModel)
		}
	}
	if target != "" {
		return resolveSameProvider(parent.Provider, target)
	}
	switch {
	case strings.Contains(id, "claude-opus-"):
		return resolveSameProvider(parent.Provider, strings.Replace(id, "claude-opus-", "claude-sonnet-", 1))
	case strings.Contains(id, "carbon"):
		if m, ok := resolveSameProvider(parent.Provider, strings.Replace(id, "carbon", "neon", 1)); ok {
			return m, true
		}
		if parent.Provider == "" || parent.Provider == "antigravity" {
			return resolveSameProvider(parent.Provider, "neon")
		}
	}
	return Model{}, false
}

func resolveSameProvider(provider, spec string) (Model, bool) {
	if provider != "" {
		if m, ok := ResolveModel(provider + "/" + spec); ok && m.Provider == provider {
			return m, true
		}
	}
	if m, ok := ResolveModel(spec); ok && (provider == "" || m.Provider == provider) {
		return m, true
	}
	return Model{}, false
}

// IsModelAllowed reports whether model may be used under allowedIDs. An empty
// list means unrestricted, so existing installs keep working untouched.
func IsModelAllowed(model Model, allowedIDs []string) bool {
	if len(allowedIDs) == 0 {
		return true
	}
	// A bare ID authorizes its canonical route only, never every endpoint
	// that happens to offer that ID. A qualified ID selects a specific route.
	for _, id := range allowedIDs {
		if id != model.ID && id != model.Provider+"/"+model.ID {
			continue
		}
		allowed, ok := ResolveModel(id)
		if ok && allowed.ID == model.ID && (allowed.Provider == "" || allowed.Provider == model.Provider) {
			return true
		}
	}
	return false
}

// SuggestModelAlias returns the alias a misspelled spec most likely meant, or
// "" when nothing is close enough. It exists so an unknown-model error can
// teach the correct name instead of only rejecting the wrong one: agents write
// these names from memory and a near miss ("sonet", "grok/4") is far more
// common than an unknown model.
//
// Only unambiguous matches are offered: a suggestion that is wrong is worse
// than none, because it invites a second failed attempt.
func SuggestModelAlias(spec string) string {
	return SuggestAliasFrom(spec, ModelAliases())
}

// SuggestAliasFrom is SuggestModelAlias over an explicit alias set, so a
// caller that may only offer some models (a subagent allowlist) never teaches
// a name it would then refuse.
func SuggestAliasFrom(spec string, aliases []string) string {
	spec = strings.ToLower(strings.TrimSpace(spec))
	if idx := strings.IndexByte(spec, '/'); idx > 0 {
		// A "provider/model" typo is about the model portion; the provider is
		// checked separately by ValidateModelSpec.
		spec = strings.TrimSpace(spec[idx+1:])
	}
	if spec == "" {
		return ""
	}

	best, bestDistance, tied := "", 0, false
	for _, alias := range aliases {
		d := editDistance(spec, alias)
		// Tolerate more typing in longer names, but never so much that
		// unrelated short aliases match each other.
		budget := 1 + len(alias)/4
		if d > budget {
			continue
		}
		switch {
		case best == "" || d < bestDistance:
			best, bestDistance, tied = alias, d, false
		case d == bestDistance:
			tied = true
		}
	}
	if tied {
		return ""
	}
	return best
}

// editDistance is the Levenshtein distance between a and b, over bytes: model
// aliases are ASCII, so bytes and characters coincide.
func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		curr[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			curr[j] = min(prev[j]+1, min(curr[j-1]+1, prev[j-1]+cost))
		}
		prev, curr = curr, prev
	}
	return prev[len(b)]
}
