package core

import (
	"fmt"
	"strings"
	"time"
)

// Cache states an owner or a parent reads when deciding between resuming a
// conversation and starting a new one with a short handoff.
const (
	CacheWarm = "warm"
	CacheCold = "cold"
)

// LargeContextTokens is the context size from which a cold cache makes
// resuming expensive enough to weigh against a fresh start.
const LargeContextTokens = 60_000

// CacheExpiry is when the provider's prompt cache of a conversation goes cold:
// the last request that reached it plus the provider's window. Zero when
// either is unknown — no request yet, or a provider with no documented window
// (xAI, ACP agents, ...) — so callers say nothing instead of guessing.
func CacheExpiry(provider, model string, anthropic1h bool, lastCall time.Time) time.Time {
	window := cacheWindowFor(provider, model, anthropic1h)
	if window == 0 || lastCall.IsZero() {
		return time.Time{}
	}
	return lastCall.Add(window)
}

// CacheWarmth names the state of a cache that expires at expiresAt, or ""
// when the expiry is unknown.
func CacheWarmth(expiresAt, now time.Time) string {
	switch {
	case expiresAt.IsZero():
		return ""
	case now.Before(expiresAt):
		return CacheWarm
	default:
		return CacheCold
	}
}

// ContextNote is the compact "model · ~185k ctx · cache cold" tag. Each part
// is left out when unknown (empty model, tokens <= 0, empty warmth), never
// replaced by a placeholder; with nothing known the result is "".
func ContextNote(model string, tokens int, warmth string) string {
	var parts []string
	if model != "" {
		parts = append(parts, model)
	}
	switch {
	case tokens >= 1000:
		parts = append(parts, fmt.Sprintf("~%dk ctx", (tokens+500)/1000))
	case tokens > 0:
		parts = append(parts, fmt.Sprintf("~%d ctx", tokens))
	}
	if warmth != "" {
		parts = append(parts, "cache "+warmth)
	}
	return strings.Join(parts, " · ")
}
