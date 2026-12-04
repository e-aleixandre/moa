package core

import (
	"encoding/json"
	"testing"
)

func TestGetContextMode(t *testing.T) {
	for raw, want := range map[string]string{
		`{}`:                         ContextModeCompact,
		`{"context_mode":"compact"}`: ContextModeCompact,
		`{"context_mode":"prune"}`:   ContextModePrune,
		`{"context_mode":"Prune"}`:   ContextModeCompact,
		`{"context_mode":"pune"}`:    ContextModeCompact,
	} {
		var cfg MoaConfig
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			t.Fatal(err)
		}
		if got := GetContextMode(cfg); got != want {
			t.Errorf("%s: mode %q, want %q", raw, got, want)
		}
		if got := CompactionFromConfig(0, false, GetContextMode(cfg)).Prune; got != (want == ContextModePrune) {
			t.Errorf("%s: settings.Prune = %v", raw, got)
		}
	}
}

// The mode is one global switch: a project config cannot turn it on or off.
func TestContextModeIsGlobalOnly(t *testing.T) {
	global := MoaConfig{ContextMode: ContextModePrune}
	if got := GetContextMode(mergeConfigs(global, MoaConfig{ContextMode: ContextModeCompact})); got != ContextModePrune {
		t.Fatalf("project turned prune off: %q", got)
	}
	if got := GetContextMode(mergeConfigs(MoaConfig{}, MoaConfig{ContextMode: ContextModePrune})); got != ContextModeCompact {
		t.Fatalf("project turned prune on: %q", got)
	}
}
