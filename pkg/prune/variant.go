// Package prune holds the rules of context pruning: it cuts a conversation
// into units, tells the session's own model which spans may be folded, checks
// the model's prune call against hard rules and turns it into a core.PruneSpec.
//
// The rules are a port of the offline experiment "poda v15"; behaviour, prompt
// texts and error messages are meant to stay byte-identical to it (the golden
// tests compare against the experiment's own output). Everything here is pure:
// no I/O, no provider calls.
package prune

import (
	_ "embed"
	"encoding/json"
	"strings"
)

// Variant is the tunable part of the rules: prompt texts and thresholds.
type Variant struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Intro, Rules and NoteGuidance may use {{TOKENS}}, {{TARGET_MAX}},
	// {{TARGET_AIM}}, {{FLOOR}}, {{TARGET_MIN}}, {{KEEP_RECENT}}, {{MAX_FOLD}},
	// {{MIN_FOLD_UNITS}} and {{MAX_FOLD_UNITS}}.
	Intro        string  `json:"intro"`
	Rules        string  `json:"rules"`
	NoteGuidance string  `json:"note_guidance"`
	MaxKeepRatio float64 `json:"max_keep_ratio"`
	MinKeepRatio float64 `json:"min_keep_ratio"`
	// KeepRecentUser is how many of the latest human messages stay untouched.
	KeepRecentUser int `json:"keep_recent_user"`
	MinFolds       int `json:"min_folds"`
	MaxFolds       int `json:"max_folds"`
	MinFoldUnits   int `json:"min_fold_units"`
	MaxFoldUnits   int `json:"max_fold_units"`
	MaxFoldTokens  int `json:"max_fold_tokens"`
	// MinNoteCharsPer10K: minimum note length per 10K folded tokens, only for
	// folds of at least MinNoteCharsMinFoldTokens.
	MinNoteCharsPer10K        int  `json:"min_note_chars_per_10k"`
	MinNoteCharsMinFoldTokens int  `json:"min_note_chars_min_fold_tokens"`
	LiteralUserQuotes         bool `json:"literal_user_quotes"`
	AllowDropUser             bool `json:"allow_drop_user"`
	ForbidFoldAcrossUser      bool `json:"forbid_fold_across_user"`
	// MaxKeepTokens / MaxKeepOverFloor / MaxKeepAdditiveFloor /
	// MaxKeepFoldablePct define the ceiling of the remaining conversation (see Ceiling).
	MaxKeepTokens        int `json:"max_keep_tokens"`
	MaxKeepOverFloor     int `json:"max_keep_over_floor"`
	MaxKeepAdditiveFloor int `json:"max_keep_additive_floor"`
	MaxKeepFoldablePct   int `json:"max_keep_foldable_pct"`
	// FoldByRange: folds name a precomputed range id instead of from/to.
	FoldByRange bool `json:"fold_by_range"`
	AllowCheck  bool `json:"allow_check"`
	// TargetAimPct is the percentage of the ceiling announced as the aim (default 85).
	TargetAimPct int `json:"target_aim_pct"`
	// UserRefPolicy: "", "quote_only" or "forbid_all".
	UserRefPolicy      string `json:"user_ref_policy"`
	AllowElideOpenTurn bool   `json:"allow_elide_open_turn"`
	AllowElide         bool   `json:"allow_elide"`
	Thinking           string `json:"thinking"`
	Attempts           int    `json:"attempts"`
	// FreeValidationRetries: without AllowCheck, this many rejected applies do
	// not count as an attempt.
	FreeValidationRetries int `json:"free_validation_retries"`
	// ForbidUserStateEcho enables the state-echo rule (needs forbid_all).
	ForbidUserStateEcho bool `json:"forbid_user_state_echo"`
	// OutlineMinNoteChars shows "(min NNNc)" next to ranges that need a minimum note.
	OutlineMinNoteChars bool `json:"outline_min_note_chars"`
}

//go:embed v15.json
var v15JSON []byte

// V15 returns the validated variant that ships.
func V15() Variant {
	var v Variant
	if err := json.Unmarshal(v15JSON, &v); err != nil {
		panic("prune: embedded v15.json: " + err.Error())
	}
	return v
}

// FreeRetry reports whether a rejected apply is returned without counting as
// an attempt; used is how many free retries were already granted.
func FreeRetry(v Variant, used int) bool {
	return !v.AllowCheck && used < v.FreeValidationRetries
}

func render(tmpl string, kv map[string]string) string {
	for k, v := range kv {
		tmpl = strings.ReplaceAll(tmpl, "{{"+k+"}}", v)
	}
	return tmpl
}
