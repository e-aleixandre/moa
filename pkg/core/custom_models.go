package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"unicode"
)

// CustomProvider describes a server-side OpenAI-compatible endpoint. The only
// credential reference accepted here is the name of an environment variable.
type CustomProvider struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	BaseURL   string `json:"base_url"`
	APIKeyEnv string `json:"api_key_env,omitempty"`
	APIStyle  string `json:"api_style,omitempty"`
}

type customModel struct {
	ID        string   `json:"id"`
	Provider  string   `json:"provider"`
	Name      string   `json:"name"`
	MaxInput  *int     `json:"max_input"`
	MaxOutput *int     `json:"max_output"`
	Pricing   *Pricing `json:"pricing"`
	Thinking  []string `json:"thinking"`
}

// Publish one immutable overlay. Neither the embedded catalog nor the model
// lists learned from running agents are mutated by a config reload.
type customCatalog struct {
	providers map[string]CustomProvider
	models    map[string]Model
	thinking  map[string][]string
}

var configured atomic.Pointer[customCatalog]
var emptyCatalog customCatalog

func catalog() *customCatalog {
	if c := configured.Load(); c != nil {
		return c
	}
	return &emptyCatalog
}

// CustomProviderFor returns a copy of the current global endpoint settings.
func CustomProviderFor(id string) (CustomProvider, bool) {
	p, ok := catalog().providers[id]
	return p, ok
}

// CustomThinking distinguishes configured positions from provider-specific
// labels for the five standard positions. An explicit [] disables thinking.
func CustomThinking(m Model) []string {
	return catalog().thinking[strings.ToLower(m.ID)]
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Normalize applies the defaults and validates the server-side settings.
func (p *CustomProvider) Normalize() error {
	if !acpAgentID.MatchString(p.ID) {
		return fmt.Errorf("id must start with a lowercase letter and contain only a-z, digits, '-' or '_' (max 32)")
	}
	if p.Name == "" {
		p.Name = p.ID
	}
	u, err := url.Parse(p.BaseURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(p.BaseURL, "#") {
		return fmt.Errorf("base_url must be an HTTP(S) URL without credentials, query or fragment")
	}
	p.BaseURL = strings.TrimRight(p.BaseURL, "/")
	if p.APIKeyEnv != "" && !envName.MatchString(p.APIKeyEnv) {
		return fmt.Errorf("api_key_env must name an environment variable")
	}
	if p.APIStyle == "" {
		p.APIStyle = "chat_completions"
	}
	if p.APIStyle != "chat_completions" && p.APIStyle != "responses" {
		return fmt.Errorf("api_style must be chat_completions or responses")
	}
	return nil
}

// Decode entries independently so a type error cannot discard other settings.
func configEntries[T any](path string, raw json.RawMessage, add func(T, string) error) {
	if len(raw) == 0 {
		return
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil || items == nil {
		slog.Warn("config.json: expected an array", "field", path)
		return
	}
	for i, item := range items {
		var v T
		where := fmt.Sprintf("%s[%d]", path, i)
		d := json.NewDecoder(bytes.NewReader(item))
		d.DisallowUnknownFields()
		err := d.Decode(&v)
		if err == nil {
			err = add(v, where)
		}
		if err != nil {
			slog.Warn("config.json: skipping invalid entry", "field", where, "error", err)
		}
	}
}

func buildCustomCatalog(cfg MoaConfig) *customCatalog {
	c := &customCatalog{providers: map[string]CustomProvider{}, models: map[string]Model{}, thinking: map[string][]string{}}
	reserved := builtInNames()
	// These are reserved for API providers, not implemented natively.
	delete(reserved, "openrouter")
	delete(reserved, "ollama")
	reserved["openai-transcribe"] = true
	// Validate model IDs only after seeing every provider, including those
	// declared later in the file. An upstream namespace like org/model is
	// fine, but a provider/model route must stay with its provider.
	type modelList struct {
		provider, path string
		models         json.RawMessage
	}
	var lists []modelList
	for id := range cfg.ACPAgents {
		reserved[id] = true
	}
	configEntries("custom_providers", cfg.CustomProviders, func(entry struct {
		CustomProvider
		Models json.RawMessage `json:"models"`
	}, path string) error {
		p := entry.CustomProvider
		if err := p.Normalize(); err != nil {
			return err
		}
		if reserved[p.ID] || IsAgentProvider(p.ID) {
			return fmt.Errorf("duplicate or reserved provider id %q", p.ID)
		}
		reserved[p.ID] = true
		c.providers[p.ID] = p
		lists = append(lists, modelList{p.ID, path + ".models", entry.Models})
		return nil
	})
	lists = append(lists, modelList{"", "custom_models", cfg.CustomModels})
	for _, list := range lists {
		configEntries(list.path, list.models, func(m customModel, _ string) error {
			if list.provider != "" {
				if m.Provider != "" && m.Provider != list.provider {
					return fmt.Errorf("provider must match %q", list.provider)
				}
				m.Provider = list.provider
			}
			if prefix, _, ok := strings.Cut(strings.ToLower(m.ID), "/"); ok && prefix != m.Provider {
				_, agent := cfg.ACPAgents[prefix]
				if agent || c.isProvider(prefix) {
					return fmt.Errorf("model id %q conflicts with provider %q", m.ID, prefix)
				}
			}
			return c.addModel(m)
		})
	}
	return c
}

func (c *customCatalog) isProvider(id string) bool {
	if _, ok := c.providers[id]; ok || IsAgentProvider(id) {
		return true
	}
	for _, m := range knownModels {
		if m.Provider == id {
			return true
		}
	}
	return id == "gemini" || id == "grok" || id == "muse"
}

func (c *customCatalog) addModel(d customModel) error {
	if d.ID == "" || strings.IndexFunc(d.ID, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return fmt.Errorf("id must be nonempty and contain no whitespace")
	}
	switch d.Provider {
	case "grok":
		d.Provider = "xai"
	case "muse":
		d.Provider = "meta"
	case "gemini":
		d.Provider = "antigravity"
	}
	if d.Provider == "antigravity" && d.ID != "antigravity" && !strings.HasPrefix(d.ID, "agy.") {
		d.ID = "agy." + d.ID
	}
	id := strings.ToLower(d.ID)
	if _, alias := modelAliases[id]; alias || id == daybreakSpec || id == LegacyDaybreakModelID {
		return fmt.Errorf("id %q is reserved", d.ID)
	}
	if strings.HasPrefix(id, "agy.") && d.Provider != "antigravity" {
		return fmt.Errorf("id %q is reserved for Antigravity", d.ID)
	}
	if _, exists := c.models[id]; exists {
		return fmt.Errorf("duplicate model id %q", d.ID)
	}
	m, exists := knownModels[id]
	if !exists {
		m, exists = providerModel(id)
	}
	if exists && m.Provider != d.Provider {
		return fmt.Errorf("model %q belongs to %s", d.ID, m.Provider)
	}
	p, custom := c.providers[d.Provider]
	if !exists {
		m = Model{ID: d.ID, Name: d.ID, Provider: d.Provider}
		if custom {
			m.API = p.APIStyle
		} else {
			for _, base := range knownModels {
				if base.Provider == d.Provider {
					m.API = base.API
					break
				}
			}
			if m.API == "" && d.Provider != "antigravity" {
				return fmt.Errorf("missing or unknown provider %q", d.Provider)
			}
		}
	}
	if d.Name != "" {
		m.Name = d.Name
	}
	if d.MaxInput != nil {
		m.MaxInput = *d.MaxInput
	}
	if d.MaxOutput != nil {
		m.MaxOutput = *d.MaxOutput
	}
	if d.MaxInput != nil && m.MaxInput <= 0 || d.MaxOutput != nil && m.MaxOutput <= 0 {
		return fmt.Errorf("max_input and max_output must be positive when set")
	}
	if price := d.Pricing; price != nil {
		if min(price.Input, price.Output, price.CacheRead, price.CacheWrite, price.CacheWrite1h, price.FastMultiplier) < 0 {
			return fmt.Errorf("pricing rates must be nonnegative")
		}
		last := 0
		for _, t := range price.Tiers {
			if t.Threshold <= last || min(t.Input, t.Output, t.CacheRead, t.CacheWrite, t.CacheWrite1h) < 0 {
				return fmt.Errorf("pricing tiers require increasing positive thresholds and nonnegative rates")
			}
			last = t.Threshold
		}
		m.Pricing = price
	}
	if custom && d.Thinking == nil {
		d.Thinking = []string{}
	}
	for i, level := range d.Thinking {
		if !IsValidThinkingLevel(level) || slices.Contains(d.Thinking[:i], level) {
			return fmt.Errorf("thinking must contain distinct levels from %s", ThinkingLevelOptions())
		}
	}
	c.models[id] = m
	if d.Thinking != nil {
		// Keep the labels and positions in the selector's standard order.
		slices.SortFunc(d.Thinking, func(a, b string) int { return slices.Index(ThinkingLevels, a) - slices.Index(ThinkingLevels, b) })
		c.thinking[id] = d.Thinking
	}
	return nil
}
