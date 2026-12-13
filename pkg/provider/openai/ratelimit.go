package openai

import (
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// parseRateLimit extracts the unified rate-limit state from a ChatGPT/Codex
// response's x-codex-* headers (present on every /codex/responses reply, not
// just 429s). The headers include their own window durations, so use those
// rather than assuming that "primary" always means 5h: OpenAI can swap or
// temporarily disable either plan window. ChatGPT has no pay-as-you-go overage
// concept, so OverageStatus/OverageUtil are left empty/-1.
//
// Returns nil when neither used-percent header is present (e.g. an API-key
// request to api.openai.com, which never emits these headers), so callers
// degrade gracefully and never show a bogus 0%.
//
// These headers are undocumented (reconstructed from the Codex client); parse
// defensively and treat missing/garbage values as unknown (-1).
func parseRateLimit(h http.Header) *core.RateLimit {
	primary := h.Get("x-codex-primary-used-percent")
	secondary := h.Get("x-codex-secondary-used-percent")
	if primary == "" && secondary == "" {
		return nil
	}
	rl := &core.RateLimit{FiveHourUtil: -1, SevenDayUtil: -1, OverageUtil: -1}
	now := time.Now()
	first := parseCodexWindow(h, "x-codex-primary-", primary, now)
	second := parseCodexWindow(h, "x-codex-secondary-", secondary, now)
	// Prefer every declared duration before falling back to the historical slot
	// order. This avoids an undated primary claim masking a secondary header
	// that explicitly identifies itself as the 5h window.
	first.assignDeclared(rl)
	second.assignDeclared(rl)
	first.assignFallback(rl, true)
	second.assignFallback(rl, false)
	return rl
}

const (
	fiveHourMinutes = 5 * 60
	sevenDayMinutes = 7 * 24 * 60
)

type codexWindow struct {
	util            float64
	resetAt         int64
	minutes         int
	durationPresent bool
}

func parseCodexWindow(h http.Header, prefix, used string, now time.Time) codexWindow {
	minutes, present := parseWindowMinutes(h.Get(prefix + "window-minutes"))
	w := codexWindow{util: parseUsedPercent(used), minutes: minutes, durationPresent: present}
	if at := headerUnix(h, prefix+"reset-at"); !at.IsZero() {
		w.resetAt = at.Unix()
	} else if after := headerSeconds(h, prefix+"reset-after-seconds"); after > 0 {
		w.resetAt = now.Add(after).Unix()
	}
	return w
}

func (w codexWindow) assignDeclared(rl *core.RateLimit) {
	if w.util < 0 {
		return
	}
	switch w.minutes {
	case fiveHourMinutes:
		if rl.FiveHourUtil < 0 {
			rl.FiveHourUtil, rl.FiveHourResetAt = w.util, w.resetAt
		}
	case sevenDayMinutes:
		if rl.SevenDayUtil < 0 {
			rl.SevenDayUtil, rl.SevenDayResetAt = w.util, w.resetAt
		}
	}
}

// A legacy window without a duration fills the remaining slot, preferring
// the historical order when neither slot has been claimed.
func (w codexWindow) assignFallback(rl *core.RateLimit, primary bool) {
	if w.durationPresent {
		return
	}
	if primary && rl.FiveHourUtil < 0 || rl.SevenDayUtil >= 0 {
		w.minutes = fiveHourMinutes
	} else {
		w.minutes = sevenDayMinutes
	}
	w.assignDeclared(rl)
}

// parseWindowMinutes distinguishes omitted legacy headers from a header that
// OpenAI supplied but disabled or malformed. Only the former may use the
// historical slot fallback.
func parseWindowMinutes(s string) (minutes int, present bool) {
	if s == "" {
		return 0, false
	}
	minutes, err := strconv.Atoi(s)
	if err != nil || minutes <= 0 {
		return 0, true
	}
	return minutes, true
}

// parseUsedPercent converts a used-percent header (0-100, possibly fractional)
// into a [0,1] utilization fraction. It returns -1 ("unknown") for empty,
// unparseable, or non-finite input, and clamps to [0,1] so a malformed or
// over-100 value (seen at exhaustion) can never corrupt the displayed meter.
func parseUsedPercent(s string) float64 {
	if s == "" {
		return -1
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return -1
	}
	f /= 100
	if f < 0 {
		return 0
	}
	if f > 1 {
		return 1
	}
	return f
}
