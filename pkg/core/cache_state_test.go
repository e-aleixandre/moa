package core

import (
	"testing"
	"time"
)

func TestCacheWarmthByProvider(t *testing.T) {
	last := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		provider string
		model    string
		oneHour  bool
		after    time.Duration
		want     string
	}{
		{"anthropic 5m warm", "anthropic", "claude-opus-5-5", false, 4 * time.Minute, CacheWarm},
		{"anthropic 5m cold", "anthropic", "claude-opus-5-5", false, 6 * time.Minute, CacheCold},
		{"anthropic 1h warm at 30m", "anthropic", "claude-opus-5-5", true, 30 * time.Minute, CacheWarm},
		{"anthropic 1h cold", "anthropic", "claude-opus-5-5", true, 61 * time.Minute, CacheCold},
		{"gpt-6.3 warm at 29m", "openai", "gpt-6.3-astra", false, 29 * time.Minute, CacheWarm},
		{"gpt-6.3 cold at 31m", "openai", "gpt-6.3-astra", false, 31 * time.Minute, CacheCold},
		{"unknown window omitted", "xai", "grok-4.6", false, time.Minute, ""},
		{"acp omitted", "acp", "opencode/x", false, time.Hour, ""},
	}
	for _, c := range cases {
		got := CacheWarmth(CacheExpiry(c.provider, c.model, c.oneHour, last), last.Add(c.after))
		if got != c.want {
			t.Errorf("%s: warmth = %q, want %q", c.name, got, c.want)
		}
	}
	if got := CacheWarmth(CacheExpiry("anthropic", "m", true, time.Time{}), time.Now()); got != "" {
		t.Errorf("no last call: warmth = %q, want empty", got)
	}
}

func TestContextNote(t *testing.T) {
	cases := []struct {
		model  string
		tokens int
		warmth string
		want   string
	}{
		{"gpt-6.3-astra", 185_200, CacheCold, "gpt-6.3-astra · ~185k ctx · cache cold"},
		{"opus", 62_600, CacheWarm, "opus · ~63k ctx · cache warm"},
		{"opus", 0, CacheWarm, "opus · cache warm"},
		{"opus", 800, "", "opus · ~800 ctx"},
		{"grok", 90_000, "", "grok · ~90k ctx"},
		{"", 0, "", ""},
	}
	for _, c := range cases {
		if got := ContextNote(c.model, c.tokens, c.warmth); got != c.want {
			t.Errorf("ContextNote(%q,%d,%q) = %q, want %q", c.model, c.tokens, c.warmth, got, c.want)
		}
	}
}
