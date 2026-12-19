package core

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

func modelWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

func matchingModels(spec string) []ModelEntry {
	words := modelWords(spec)
	// A version number or a single letter isn't a model hint on its own.
	meaningful := slices.ContainsFunc(words, func(w string) bool {
		return utf8.RuneCountInString(w) >= 3 && strings.IndexFunc(w, unicode.IsLetter) >= 0
	})
	if !meaningful {
		return nil
	}
	var matches []ModelEntry
models:
	for _, e := range ListModels() {
		parts := modelWords(e.Model.ID + " " + e.Model.Name)
		for _, word := range words {
			if !slices.Contains(parts, word) {
				continue models
			}
		}
		matches = append(matches, e)
	}
	return matches
}

// Spec is ready for sessions new. ACP IDs already contain their namespace;
// compatible endpoints need a route even if just one offers the ID today.
func (e ModelEntry) Spec() string {
	m := e.Model
	if _, custom := CustomProviderFor(m.Provider); custom || strings.Contains(m.ID, "/") && !IsAgentProvider(m.Provider) {
		return m.Provider + "/" + m.ID
	}
	return m.ID
}

// Description uses selector positions, not wire efforts (e.g. "max" isn't
// a valid sessions new argument, even on models whose top effort is max).
func (e ModelEntry) Description() string {
	m := e.Model
	spec := e.Spec()
	if e.Alias != "" {
		spec += " (" + e.Alias + ")"
	}
	thinking := "no thinking"
	if levels := modelThinkingLevels(m); len(levels) > 0 {
		thinking = "thinking: " + strings.Join(levels, ",")
	}
	return fmt.Sprintf("%s — %s (%s) · %s", spec, m.Name, m.Provider, thinking)
}

func modelThinkingLevels(m Model) []string {
	if levels := CustomThinking(m); levels != nil {
		return levels
	}
	if IsAgentProvider(m.Provider) {
		if labels := ReasoningEffortsForModel(m); labels != nil {
			return ThinkingLevels[1:min(1+len(labels), len(ThinkingLevels))]
		}
	}
	if usesShiftedGPT6Efforts(m) {
		return ThinkingLevels
	}
	var levels []string
	for _, level := range ThinkingLevels {
		if effective, err := EffectiveThinkingLevel(m, level); err == nil && effective == level {
			levels = append(levels, level)
		}
	}
	return levels
}
