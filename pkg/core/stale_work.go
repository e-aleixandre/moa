package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// MaxStaleWorkHours keeps hours*time.Hour inside int64 with room to spare.
const MaxStaleWorkHours = 24 * 365 * 100

// StaleWorkConfig is the global opt-in for waking owners about orphaned
// tasks. The zero value means off.
type StaleWorkConfig struct {
	Hours  int              `json:"hours"`
	Owners map[string]int   `json:"owners,omitempty"`
	Window *StaleWorkWindow `json:"window,omitempty"`
}

// StaleWorkWindow limits when wakeups may start: [From, Until) in TZ.
type StaleWorkWindow struct {
	From  string `json:"from"`
	Until string `json:"until"`
	TZ    string `json:"tz"`

	loc      *time.Location
	from, to int
}

// LoadStaleWorkConfig reads the block from the user's global config only.
// Any invalid value yields the zero (off) config: an unreadable setting must
// never wake anybody.
func LoadStaleWorkConfig() StaleWorkConfig {
	raw := LoadGlobalConfig().StaleWork
	if len(bytes.TrimSpace(raw)) == 0 {
		return StaleWorkConfig{}
	}
	cfg, err := parseStaleWork(raw)
	if err != nil {
		return StaleWorkConfig{}
	}
	return cfg
}

func parseStaleWork(raw json.RawMessage) (StaleWorkConfig, error) {
	var cfg StaleWorkConfig
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return StaleWorkConfig{}, err
	}
	if err := checkStaleHours("hours", cfg.Hours); err != nil {
		return StaleWorkConfig{}, err
	}
	for id, h := range cfg.Owners {
		if strings.TrimSpace(id) == "" {
			return StaleWorkConfig{}, fmt.Errorf("owners: empty owner id")
		}
		if err := checkStaleHours("owners."+id, h); err != nil {
			return StaleWorkConfig{}, err
		}
	}
	if w := cfg.Window; w != nil {
		var ok1, ok2 bool
		w.from, ok1 = parseClock(w.From)
		w.to, ok2 = parseClock(w.Until)
		if !ok1 || !ok2 || w.from == w.to {
			return StaleWorkConfig{}, fmt.Errorf("window: from and until must be distinct HH:MM times")
		}
		if w.TZ == "" || w.TZ == "Local" {
			return StaleWorkConfig{}, fmt.Errorf("window: tz must be an IANA zone name")
		}
		loc, err := time.LoadLocation(w.TZ)
		if err != nil {
			return StaleWorkConfig{}, fmt.Errorf("window: %w", err)
		}
		w.loc = loc
	}
	return cfg, nil
}

func checkStaleHours(key string, h int) error {
	if h < 0 || h > MaxStaleWorkHours {
		return fmt.Errorf("%s: must be between 0 and %d", key, MaxStaleWorkHours)
	}
	return nil
}

func parseClock(s string) (int, bool) {
	t, err := time.Parse("15:04", s)
	if err != nil || len(s) != len("15:04") {
		return 0, false
	}
	return t.Hour()*60 + t.Minute(), true
}

// HoursFor is the threshold for an owner: its own entry (even 0) wins over
// the global value. 0 means off.
func (c StaleWorkConfig) HoursFor(ownerID string) int {
	if h, ok := c.Owners[ownerID]; ok {
		return h
	}
	return c.Hours
}

// Allows reports whether now falls inside the window; no window means always.
func (c StaleWorkConfig) Allows(now time.Time) bool {
	w := c.Window
	if w == nil {
		return true
	}
	if w.loc == nil {
		return false
	}
	t := now.In(w.loc)
	m := t.Hour()*60 + t.Minute()
	if w.from < w.to {
		return m >= w.from && m < w.to
	}
	return m >= w.from || m < w.to
}
