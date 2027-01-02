package core

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// AppliedOutputCap reports the output cap of a built request. Reported is false
// until a provider has built the request; Tokens is 0 when the request carries
// no cap (e.g. the ChatGPT OAuth backend rejects max_output_tokens).
type AppliedOutputCap struct {
	Reported bool
	Tokens   int
}

// Report records the cap of a built request. Safe on a nil receiver.
func (c *AppliedOutputCap) Report(tokens int) {
	if c != nil {
		c.Reported, c.Tokens = true, tokens
	}
}

// Provider streams LLM responses. Each provider (Anthropic, OpenAI, etc.)
// implements this interface, emitting normalized AssistantEvents.
//
// Error contract:
//   - Returns error immediately for pre-stream failures (auth, invalid model, network).
//   - If channel is returned, it ALWAYS receives exactly one terminal event
//     ("done" or "error") before being closed.
//   - The caller must drain the channel to avoid goroutine leaks.
//   - Context cancellation causes an "error" event with ctx.Err().
type Provider interface {
	Stream(ctx context.Context, req Request) (<-chan AssistantEvent, error)
}

// DocumentCapableProvider is an optional interface a Provider may implement to
// declare whether it accepts native "document" content blocks (e.g. PDFs).
// Providers that don't implement it are treated as NOT document-capable.
type DocumentCapableProvider interface {
	SupportsDocuments() bool
}

// ProviderUnwrapper is optionally implemented by Provider decorators to expose
// the provider they wrap. Capability helpers follow this chain so decorators
// do not hide optional provider interfaces.
//
// Unwrap must return nil when there is no wrapped provider.
type ProviderUnwrapper interface {
	Unwrap() Provider
}

// ProviderSupportsDocuments reports whether p accepts native document blocks.
// Conservative: an unknown provider (not implementing DocumentCapableProvider)
// returns false, so callers fall back to disk rather than silently dropping a
// PDF the provider can't handle.
func ProviderSupportsDocuments(p Provider) bool {
	for p != nil {
		if dc, ok := p.(DocumentCapableProvider); ok {
			return dc.SupportsDocuments()
		}
		unwrapper, ok := p.(ProviderUnwrapper)
		if !ok {
			return false
		}
		p = unwrapper.Unwrap()
	}
	return false
}

// DeferredToolsProvider is optionally implemented by a provider that, for
// modelID, accepts deferred tool definitions (ToolSpec.Deferred) and expands
// the tool_reference blocks of a tool_search result into them.
type DeferredToolsProvider interface {
	SupportsDeferredTools(modelID string) bool
}

// ProviderSupportsDeferredTools reports whether p, following decorators,
// loads deferred tools on demand for modelID. Unknown providers report false:
// they get every definition, as before.
func ProviderSupportsDeferredTools(p Provider, modelID string) bool {
	for p != nil {
		if dp, ok := p.(DeferredToolsProvider); ok {
			return dp.SupportsDeferredTools(modelID)
		}
		unwrapper, ok := p.(ProviderUnwrapper)
		if !ok {
			return false
		}
		p = unwrapper.Unwrap()
	}
	return false
}

// ProviderToolResolver is implemented by a provider whose backend is itself an
// agent that runs its own tools (Antigravity). The calls it reports are
// resolved by the provider, not the session's registry: executing one only
// mirrors what the backend does.
type ProviderToolResolver interface {
	ProviderTool(name string) (Tool, bool)
}

// ProviderTool resolves name against p's own tools, following decorators.
func ProviderTool(p Provider, name string) (Tool, bool) {
	for p != nil {
		if r, ok := p.(ProviderToolResolver); ok {
			return r.ProviderTool(name)
		}
		unwrapper, ok := p.(ProviderUnwrapper)
		if !ok {
			return Tool{}, false
		}
		p = unwrapper.Unwrap()
	}
	return Tool{}, false
}

// NativeContext is implemented by a provider whose backend keeps the
// conversation's context itself (Antigravity). moa reads the usage the
// backend reports and asks the backend to compact or start over, instead of
// measuring or rewriting its own copy of the messages.
type NativeContext interface {
	// ContextUsage is the last usage the backend reported: tokens in its
	// context and the size of its window.
	ContextUsage(sessionKey string) (used, window int, ok bool)
	// CompactContext has the backend compact its context.
	CompactContext(ctx context.Context, sessionKey string) error
	// StartFreshContext makes the backend's next turn start a new
	// conversation holding only what follows msgs. False when there is
	// nothing to drop.
	StartFreshContext(sessionKey string, msgs []Message) (bool, error)
}

// AsNativeContext finds p's NativeContext, following decorators.
func AsNativeContext(p Provider) (NativeContext, bool) {
	for p != nil {
		if n, ok := p.(NativeContext); ok {
			return n, true
		}
		unwrapper, ok := p.(ProviderUnwrapper)
		if !ok {
			return nil, false
		}
		p = unwrapper.Unwrap()
	}
	return nil, false
}

// Request contains everything needed for an LLM call.
type Request struct {
	Model    Model
	System   string     // System prompt
	Messages []Message  // Conversation history (user, assistant, tool_result)
	Tools    []ToolSpec // Available tools for tool_use
	Options  StreamOptions
}

// ToolSpec is a tool definition sent to the LLM (name + description + JSON schema).
// Separate from the executable Tool to keep the provider layer dependency-free.
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
	// Deferred asks the provider to keep the definition out of the model's
	// context until a tool_search result references it. Set only by the agent,
	// and only for a provider that reports SupportsDeferredTools.
	Deferred bool `json:"deferred,omitempty"`
}

// Model identifies an LLM model.
type Model struct {
	ID        string   `json:"id"`
	Provider  string   `json:"provider"`
	API       string   `json:"api"`
	Name      string   `json:"name"`
	MaxInput  int      `json:"max_input"`
	MaxOutput int      `json:"max_output"`
	Pricing   *Pricing `json:"pricing,omitempty"`
	// AliasOf names the model this alias currently resolves to, when the
	// provider answers under that other id. Responses record the effective
	// id, so without this an alias's own history looks like a different
	// model's on replay and its encrypted reasoning is discarded every turn.
	// Empty for ordinary models, whose responses come back under the
	// requested id.
	AliasOf string `json:"alias_of,omitempty"`
	// StepDownModel names the mid-tier sibling model a new subagent steps down
	// to when launched from this flagship model without an explicit model.
	// Empty for models that do not step down.
	StepDownModel string `json:"-"`
	Retired       bool   `json:"-"` // Hidden from discovery; still resolves for history and pricing.
}

// DefaultMaxOutputTokens bounds a single model response when the caller has
// not selected a smaller cap. It leaves room for reasoning without allowing
// one request to consume a model's entire output allowance.
const DefaultMaxOutputTokens = 32_000

// ResolveMaxOutputTokens returns the effective output cap for a request. An
// explicit caller value wins, subject to the model's advertised capability;
// otherwise the shared operational default is used.
func ResolveMaxOutputTokens(model Model, requested *int) int {
	maxTokens := DefaultMaxOutputTokens
	if requested != nil && *requested > 0 {
		maxTokens = *requested
	}
	if model.MaxOutput > 0 && maxTokens > model.MaxOutput {
		return model.MaxOutput
	}
	return maxTokens
}

// Pricing holds per-token costs in USD per million tokens.
//
// Some providers (e.g. OpenAI's long-context GPT models) charge a different
// flat rate once the prompt exceeds a context-length threshold. Tiers lists
// those higher-context rates in ascending Threshold order; the base
// Input/Output/CacheRead/CacheWrite fields are the tier that applies below
// the first threshold ("short context"). Cost picks the tier by the
// request's total input context (Input+CacheRead+CacheWrite tokens count toward the
// prompt length the provider bills against) and applies it to the *whole*
// request, matching how these providers actually bill — not a blended rate.
type Pricing struct {
	Input      float64 `json:"input"`       // $/M input tokens
	Output     float64 `json:"output"`      // $/M output tokens
	CacheRead  float64 `json:"cache_read"`  // $/M cached input tokens
	CacheWrite float64 `json:"cache_write"` // $/M cache write tokens (5-minute window)
	// FastMultiplier is the premium-tier price multiplier. Zero means this
	// model does not support a premium tier.
	FastMultiplier float64 `json:"fast_multiplier,omitempty"`
	// CacheWrite1h is the $/M rate for writes into the extended 1-hour cache
	// (Anthropic bills these at 2x input, versus 1.25x for the 5-minute
	// window). Zero means the model has no extended window, and Usage's
	// CacheWrite1h tokens — which will also be zero — fall back to CacheWrite.
	CacheWrite1h float64 `json:"cache_write_1h,omitempty"`

	// Tiers holds additional pricing tiers keyed by a context-length
	// threshold, for providers that charge more once the prompt exceeds a
	// given size. Must be sorted ascending by Threshold.
	Tiers []PricingTier `json:"tiers,omitempty"`
}

// PricingTier is a pricing tier that applies once the request's context
// (input + cache-read + cache-write tokens) reaches Threshold tokens.
type PricingTier struct {
	Threshold    int     `json:"threshold"`                // tier applies when Input+CacheRead+CacheWrite >= this
	Input        float64 `json:"input"`                    // $/M input tokens
	Output       float64 `json:"output"`                   // $/M output tokens
	CacheRead    float64 `json:"cache_read"`               // $/M cached input tokens
	CacheWrite   float64 `json:"cache_write"`              // $/M cache write tokens (5-minute window)
	CacheWrite1h float64 `json:"cache_write_1h,omitempty"` // $/M extended-window cache write tokens
}

// Cost calculates the USD cost for a given Usage, selecting the pricing
// tier based on the request's total context (Input+CacheRead+CacheWrite tokens) and
// applying that tier's rates to the entire request.
//
// Cache writes are split: Usage.CacheWrite1h is the portion written into the
// extended 1-hour window and is billed at the higher CacheWrite1h rate; the
// remainder is billed at the 5-minute CacheWrite rate. When either the usage
// split or the extended rate is absent, the whole write falls back to
// CacheWrite, which is the pre-split behavior.
func (p *Pricing) Cost(u Usage) float64 {
	if p == nil {
		return 0
	}
	rate := struct {
		Input, Output, CacheRead, CacheWrite, CacheWrite1h float64
	}{p.Input, p.Output, p.CacheRead, p.CacheWrite, p.CacheWrite1h}

	context := u.Input + u.CacheRead + u.CacheWrite
	for _, t := range p.Tiers {
		if context >= t.Threshold {
			rate.Input, rate.Output, rate.CacheRead, rate.CacheWrite = t.Input, t.Output, t.CacheRead, t.CacheWrite
			rate.CacheWrite1h = t.CacheWrite1h
		}
	}

	const m = 1_000_000.0
	cost := float64(u.Input)*rate.Input/m + float64(u.Output)*rate.Output/m
	if rate.CacheRead > 0 {
		cost += float64(u.CacheRead) * rate.CacheRead / m
	}
	// Split the write between the extended and base windows. Guard against a
	// CacheWrite1h larger than the reported total so a provider inconsistency
	// can never produce a negative base-rate charge.
	write1h := u.CacheWrite1h
	if write1h > u.CacheWrite {
		write1h = u.CacheWrite
	}
	if rate.CacheWrite1h <= 0 {
		write1h = 0 // no extended rate known: bill everything at the base rate
	}
	if rate.CacheWrite1h > 0 && write1h > 0 {
		cost += float64(write1h) * rate.CacheWrite1h / m
	}
	if rate.CacheWrite > 0 {
		cost += float64(u.CacheWrite-write1h) * rate.CacheWrite / m
	}
	if u.Fast && p.FastMultiplier > 0 {
		cost *= p.FastMultiplier
	}
	return cost
}

// StreamOptions configures an LLM request.
type StreamOptions struct {
	OnProviderDispatch   ProviderDispatch  `json:"-"`
	OnProviderPrepare    ProviderDispatch  `json:"-"`
	ProviderBinding      *ProviderSource   `json:"-"`
	AnthropicWireProfile string            `json:"-"`
	OnProviderRetry      ProviderRetryWait `json:"-"`
	ProviderRetryAttempt int               `json:"-"`
	Temperature          *float64          `json:"temperature,omitempty"`
	MaxTokens            *int              `json:"max_tokens,omitempty"`
	// AppliedCap, when set, is filled by the provider with the output cap the
	// wire request really carries. It is telemetry for the caller (the
	// compaction record) and never part of a provider payload.
	AppliedCap    *AppliedOutputCap `json:"-"`
	APIKey        string            `json:"-"`
	ThinkingLevel string            `json:"thinking_level,omitempty"`
	// CacheRetention selects the prompt-cache TTL: "" is the provider default
	// (5 minutes), "1h" opts into the long TTL, and CacheOff suppresses cache
	// writes entirely.
	CacheRetention string `json:"cache_retention,omitempty"`
	// PromptCacheKey identifies the conversation this request belongs to, so
	// requests sharing a prefix are routed to the machine holding its cache.
	// Consumed by the Responses providers (OpenAI, xAI); Anthropic has no
	// equivalent and ignores it.
	PromptCacheKey string `json:"prompt_cache_key,omitempty"`
	// Fast asks the provider to serve this request at a premium speed and
	// price. Each provider spells it differently — Anthropic takes a beta
	// header plus `speed`, the Responses providers a `service_tier` — and a
	// provider that has no such notion, or a model that doesn't support it,
	// ignores the flag rather than failing.
	Fast bool `json:"fast,omitempty"`
	// OnFastUnavailable is called when a provider rejects a fast request
	// because the account cannot use the premium tier. It is process-local
	// state coordination, never part of a provider payload.
	OnFastUnavailable func() `json:"-"`
	// AccessProgram is the access program this request asks for (Daybreak's
	// DaybreakAccessProgram), "" for standard. Only a transport that supports
	// it sends it; everyone else ignores it.
	AccessProgram string `json:"access_program,omitempty"`
	// OnRequestFingerprint, when set, receives a lazy thunk for the final
	// provider request body, once per logical request, before it is sent.
	// Providers that do not fingerprint requests ignore it. The consumer
	// decides when to evaluate it: subagents hash the first request here and
	// retain only the latest thunk for evaluation when the job ends.
	OnRequestFingerprint func(RequestFingerprintFunc) `json:"-"`
	// WebSearch, when set, lets the model run the provider's own server-side
	// web search in this request and reports what it found. Only the
	// isolated one-shot search of the web_search tool sets it; a session
	// request never does, so no server-tool block reaches a transcript.
	// Providers without native search ignore it.
	WebSearch *NativeWebSearch `json:"-"`
}

// NativeWebSearch configures a provider's server-side web search for one
// request.
type NativeWebSearch struct {
	// MaxUses caps the searches the model may run (0 = provider default).
	MaxUses int
	// OnSource receives every result and citation the stream reports, in
	// stream order and possibly repeated. It runs on the stream's goroutine.
	OnSource func(WebSource)
}

// WebSource is one web page a native search returned or cited. Any field
// but URL may be empty.
type WebSource struct {
	Title   string
	URL     string
	Snippet string
	Age     string
}

// RequestFingerprintFunc computes the fingerprint of one final request body on
// demand. It holds only that immutable body, so retaining it keeps one request
// alive; the cost of hashing is paid only when it is called.
type RequestFingerprintFunc func() (RequestFingerprint, error)

// RequestFingerprint describes one final provider request without carrying any
// of its content: only SHA-256 digests and the positions of cache markers, so
// it is safe to persist. Equal Prefixes mean the converted request content
// matches up to that point; they do not guarantee a cache hit, which also
// depends on the model, options, TTL and the provider's cache backend. Markers
// are recorded apart from content so moving one does not change any content hash.
type RequestFingerprint struct {
	BuiltAt       time.Time           `json:"built_at"`
	BodySHA256    string              `json:"body_sha256"`
	ToolsSHA256   string              `json:"tools_sha256,omitempty"`
	SystemSHA256  string              `json:"system_sha256,omitempty"`
	OptionsSHA256 string              `json:"options_sha256"`
	Prefixes      []RequestPrefixHash `json:"prefixes,omitempty"`
	Breakpoints   []RequestBreakpoint `json:"breakpoints,omitempty"`
}

// RequestPrefixHash is the rolling hash of the request up to and including one
// block. Section is "tools", "system" or "messages"; Message is the message
// index (-1 outside messages) and Block the block index within its section or
// message.
type RequestPrefixHash struct {
	Section string `json:"section"`
	Message int    `json:"message"`
	Block   int    `json:"block"`
	SHA256  string `json:"sha256"`
}

// RequestBreakpoint is one cache_control marker: where it sits and its TTL
// ("5m" by default, or "1h"). TTLExplicit tells whether the request spelled the
// TTL out or relied on the provider default.
type RequestBreakpoint struct {
	Section     string `json:"section"`
	Message     int    `json:"message"`
	Block       int    `json:"block"`
	TTL         string `json:"ttl"`
	TTLExplicit bool   `json:"ttl_explicit,omitempty"`
}

// CacheOff is the CacheRetention value for a request whose prefix will never
// be reused. A cache write is billed at a premium over plain input, so paying
// it for an entry no later request can hit is pure cost: conversation turns
// share a prefix and benefit, one-shot requests built from a different system
// prompt and a flattened transcript do not.
const CacheOff = "off"

// ThinkingLevels is the canonical list of valid thinking levels.
// All validation and UI should reference this slice — not hardcoded strings.
var ThinkingLevels = []string{"off", "low", "medium", "high", "xhigh"}

// IsValidThinkingLevel reports whether level is a recognized thinking level.
func IsValidThinkingLevel(level string) bool {
	for _, l := range ThinkingLevels {
		if level == l {
			return true
		}
	}
	return false
}

// ThinkingLevelOptions returns a human-readable list for error messages.
func ThinkingLevelOptions() string {
	s := ""
	for i, l := range ThinkingLevels {
		if i > 0 {
			s += ", "
		}
		s += l
	}
	return s
}

// AnthropicThinking describes how an Anthropic model thinks, per
// https://platform.claude.com/docs/en/build-with-claude/effort (levels,
// defaults) and
// https://platform.claude.com/docs/en/build-with-claude/thinking-troubleshooting#thinking-support-defaults-and-rejected-configurations
// (which thinking types each model accepts). Moa does not expose "max".
//
//	model       thinking            levels (moa)           API default effort
//	Fable 5.2   adaptive, always on low medium high xhigh  high
//	Fable 5.1   adaptive, always on low medium high xhigh  high
//	Fable 5     adaptive, always on low medium high xhigh  high
//	Opus 5.6    adaptive, always on low medium high xhigh  medium
//	Opus 5.5    adaptive, always on low medium high xhigh  medium
//	Sonnet 5.6  adaptive, always on low medium high xhigh  medium
//	Sonnet 5.5  adaptive, on        off low … xhigh        high  (off = between_tools)
//	Opus 5      adaptive, on        off low … xhigh        high
//	Opus 4.8    adaptive, off       off low … xhigh        high
//	Sonnet 5    adaptive, on        off low … xhigh        high
//	Haiku 4.5   extended (budget)   off low medium high    — (no effort)
type AnthropicThinking struct {
	// PerMessageEffort allows adaptive effort overrides inside messages.
	PerMessageEffort bool
	// Adaptive models take output_config.effort; the rest take budget_tokens.
	Adaptive bool
	// AlwaysOn models reject thinking disabled: off is not a real setting.
	AlwaysOn bool
	// OnByDefault models think when the request omits thinking, so off must
	// send thinking disabled explicitly.
	OnByDefault bool
	// OffType is the thinking type off sends on an OnByDefault model. Empty
	// means "disabled". Sonnet 5.5 rejects disabled; its lowest setting is
	// "between_tools" (no up-front thinking), accepted at high effort or below,
	// so off sends it without an effort and the API applies its default, high.
	OffType string
	// DefaultEffort is the effort the API applies when the request omits it.
	DefaultEffort string
	// XHigh reports whether effort "xhigh" exists for the model.
	XHigh bool
}

// anthropicThinking is ordered: a prefix that is a substring of a later ID
// (opus-5 in opus-5-5/opus-5-6, fable-5 in fable-5-1 and fable-5-2, sonnet-5 in
// sonnet-5-5/sonnet-5-6) must come after it.
var anthropicThinking = []struct {
	ids  []string
	spec AnthropicThinking
}{
	{[]string{"fable-5-2", "fable-5.2"}, AnthropicThinking{Adaptive: true, PerMessageEffort: true, AlwaysOn: true, DefaultEffort: "high", XHigh: true}},
	{[]string{"mythos-5-2", "mythos-5.2"}, AnthropicThinking{Adaptive: true, PerMessageEffort: true, AlwaysOn: true, DefaultEffort: "high", XHigh: true}},
	{[]string{"fable-5-1", "fable-5.1"}, AnthropicThinking{Adaptive: true, PerMessageEffort: true, AlwaysOn: true, DefaultEffort: "high", XHigh: true}},
	{[]string{"mythos-5-1", "mythos-5.1"}, AnthropicThinking{Adaptive: true, PerMessageEffort: true, AlwaysOn: true, DefaultEffort: "high", XHigh: true}},
	{[]string{"fable-5"}, AnthropicThinking{Adaptive: true, AlwaysOn: true, DefaultEffort: "high", XHigh: true}},
	{[]string{"opus-5-6", "opus-5.6"}, AnthropicThinking{Adaptive: true, PerMessageEffort: true, AlwaysOn: true, DefaultEffort: "medium", XHigh: true}},
	{[]string{"opus-5-5", "opus-5.5"}, AnthropicThinking{Adaptive: true, PerMessageEffort: true, AlwaysOn: true, DefaultEffort: "medium", XHigh: true}},
	{[]string{"opus-5"}, AnthropicThinking{Adaptive: true, PerMessageEffort: true, OnByDefault: true, DefaultEffort: "high", XHigh: true}},
	{[]string{"opus-4-8", "opus-4.8"}, AnthropicThinking{Adaptive: true, DefaultEffort: "high", XHigh: true}},
	// Sonnet 5.6 rejects thinking.type="between_tools" and defaults to medium effort.
	{[]string{"sonnet-5-6", "sonnet-5.6"}, AnthropicThinking{Adaptive: true, PerMessageEffort: true, AlwaysOn: true, DefaultEffort: "medium", XHigh: true}},
	{[]string{"sonnet-5-5", "sonnet-5.5"}, AnthropicThinking{Adaptive: true, PerMessageEffort: true, OnByDefault: true, OffType: "between_tools", DefaultEffort: "high", XHigh: true}},
	{[]string{"sonnet-5"}, AnthropicThinking{Adaptive: true, OnByDefault: true, DefaultEffort: "high", XHigh: true}},
	{[]string{"haiku-5-5", "haiku-5.5"}, AnthropicThinking{Adaptive: true, PerMessageEffort: true, OnByDefault: true, DefaultEffort: "medium", XHigh: true}},
	{[]string{"haiku-4-5", "haiku-4.5"}, AnthropicThinking{}},
}

// AnthropicThinkingFor returns the thinking spec of a known Anthropic model.
// Aliases resolve first, so "opus" and "fable" work.
func AnthropicThinkingFor(model Model) (AnthropicThinking, bool) {
	id := strings.ToLower(model.ID)
	if resolved, ok := ResolveModel(model.ID); ok {
		id = strings.ToLower(resolved.ID)
	}
	for _, entry := range anthropicThinking {
		for _, sub := range entry.ids {
			if strings.Contains(id, sub) {
				spec := entry.spec
				// Substring matching preserves the existing thinking defaults for
				// custom IDs, but must not opt unknown revisions into a gated beta.
				if spec.PerMessageEffort && id != sub && id != "claude-"+sub {
					spec.PerMessageEffort = false
				}
				return spec, true
			}
		}
	}
	return AnthropicThinking{}, false
}

// ThinkingAlwaysOn reports whether a model thinks on every turn. Off is not a
// real setting there: the API still thinks, at its default effort.
func ThinkingAlwaysOn(model Model) bool {
	spec, ok := AnthropicThinkingFor(model)
	return ok && spec.AlwaysOn
}

// alwaysOnThinkingRoom is what SetTextBudget adds to the output cap of a model
// that cannot stop thinking. It is a ceiling, not a target: unused room costs
// nothing, while a cap reached mid-thought costs the text.
const alwaysOnThinkingRoom = 16_000

// SetTextBudget sets up a one-shot request that writes up to textTokens of
// plain text and gains nothing from reasoning. Thinking is charged against the
// same output cap as the text, so it is turned off; a model that always thinks
// gets the lowest effort and room for it on top of the text instead.
func SetTextBudget(opts *StreamOptions, model Model, textTokens int) {
	opts.ThinkingLevel = ""
	if ThinkingAlwaysOn(model) {
		opts.ThinkingLevel = "low"
		textTokens += alwaysOnThinkingRoom
	}
	limit := ResolveMaxOutputTokens(model, &textTokens)
	opts.MaxTokens = &limit
}

// EffectiveThinkingLevel resolves a persisted level for a model. xAI requires
// reasoning and only accepts low/medium/high. Meta also requires it; "off"
// becomes "low" so a session never persists a level the selector can't show,
// while internal callers may ask for "minimal" explicitly. GPT-6 Astra maps
// Moa's five selector positions onto its five supported efforts. Anthropic
// models whose thinking cannot be turned off promote "off" to their API
// default effort, and models without "xhigh" cap it at "high".
// Other providers keep the value.
func EffectiveThinkingLevel(model Model, level string) (string, error) {
	if levels := CustomThinking(model); levels != nil {
		if level == "max" {
			level = "xhigh"
		}
		if !IsValidThinkingLevel(level) {
			return "", fmt.Errorf("invalid thinking level %q", level)
		}
		if len(levels) == 0 {
			return "off", nil
		}
		if slices.Contains(levels, level) {
			return level, nil
		}
		// A session switching models may carry an unavailable effort.
		if slices.Contains(levels, "high") {
			return "high", nil
		}
		return levels[0], nil
	}
	if model.Provider == "xai" {
		switch level {
		case "off", "minimal", "low":
			return "low", nil
		case "medium":
			return "medium", nil
		case "high", "xhigh":
			return "high", nil
		default:
			return "", fmt.Errorf("invalid xAI thinking level %q (choose: low, medium, high)", level)
		}
	}
	if model.Provider == "meta" {
		switch level {
		case "off", "low":
			return "low", nil
		case "minimal", "medium", "high", "xhigh":
			return level, nil
		default:
			return "", fmt.Errorf("invalid Meta thinking level %q (choose: low, medium, high, xhigh)", level)
		}
	}
	if usesShiftedGPT6Efforts(model) {
		switch level {
		case "off":
			return "low", nil
		case "low":
			return "medium", nil
		case "medium":
			return "high", nil
		case "high":
			return "xhigh", nil
		case "xhigh", "max":
			return "max", nil
		default:
			return "", fmt.Errorf("invalid %s thinking level %q (choose: off, low, medium, high, xhigh)", model.Name, level)
		}
	}
	// "max" is persisted only while Astra is active. Translate it back to the
	// nearest selector value before switching to any model that does not expose
	// it, so a model switch cannot leave an unselectable setting behind.
	if level == "max" {
		level = "xhigh"
	}
	if !IsValidThinkingLevel(level) {
		return "", fmt.Errorf("invalid thinking level %q", level)
	}
	if spec, ok := AnthropicThinkingFor(model); ok {
		if spec.AlwaysOn && level == "off" {
			return spec.DefaultEffort, nil
		}
		if !spec.XHigh && level == "xhigh" {
			return "high", nil
		}
	}
	return level, nil
}

// usesShiftedGPT6Efforts reports the models whose selector positions are
// shifted one notch up onto low..max (no "none" below low).
func usesShiftedGPT6Efforts(model Model) bool {
	if CustomThinking(model) != nil {
		return false
	}
	switch strings.ToLower(model.ID) {
	case "gpt-6-astra", "gpt-6.1-sol", "gpt-6.1-terra", "gpt-6.2-astra", "gpt-6.2-sol", "gpt-6.3-astra":
		return true
	}
	return false
}

// ThinkingPosition is the inverse of EffectiveThinkingLevel for the models
// that shift selector positions onto other efforts (GPT-6 Astra, GPT-6.1 Sol, GPT-6.1 Terra, GPT-6.2 Astra, GPT-6.2 Sol, GPT-6.3 Astra):
// it turns a persisted or running effort back into the selector position that
// produced it. Re-feeding an effort as a position would raise it one notch on
// every pass (high -> xhigh -> max). Other models use the same words for both.
func ThinkingPosition(model Model, effort string) string {
	if usesShiftedGPT6Efforts(model) {
		switch effort {
		case "low":
			return "off"
		case "medium":
			return "low"
		case "high":
			return "medium"
		case "xhigh":
			return "high"
		case "max":
			return "xhigh"
		}
	}
	return effort
}

// AssistantEvent is emitted by providers during streaming.
//
// Terminal events: "done" (success) or "error" (failure).
// Every stream ends with exactly one terminal event, then channel close.
type AssistantEvent struct {
	Type         string   `json:"type"`
	ContentIndex int      `json:"content_index,omitempty"`
	Delta        string   `json:"delta,omitempty"`
	Partial      *Message `json:"partial,omitempty"`
	Message      *Message `json:"message,omitempty"`
	Error        error    `json:"-"`

	// Tool call metadata — populated for toolcall_start, toolcall_delta, toolcall_end events.
	ToolCallID  string         `json:"tool_call_id,omitempty"`
	ToolName    string         `json:"tool_name,omitempty"`
	PartialArgs map[string]any `json:"partial_args,omitempty"`

	// RateLimit — populated for the "ratelimit" event, emitted once at stream
	// start from the response headers (independent of message success).
	RateLimit *RateLimit `json:"rate_limit,omitempty"`

	// Provider identifies which provider produced this event (e.g. "openai",
	// "anthropic"). Populated alongside RateLimit so consumers can attribute
	// each reading to the provider that actually served this request, instead
	// of relying on the session's provider at some other point in time — the
	// two can differ when the model changes mid-run.
	Provider string `json:"provider,omitempty"`
}

// IsTerminal returns true for "done" or "error" events.
func (e AssistantEvent) IsTerminal() bool {
	return e.Type == ProviderEventDone || e.Type == ProviderEventError
}

// Provider event type constants.
const (
	ProviderEventStart         = "start"
	ProviderEventTextStart     = "text_start"
	ProviderEventTextDelta     = "text_delta"
	ProviderEventTextEnd       = "text_end"
	ProviderEventThinkingStart = "thinking_start"
	ProviderEventThinkingDelta = "thinking_delta"
	ProviderEventThinkingEnd   = "thinking_end"
	ProviderEventToolCallStart = "toolcall_start"
	ProviderEventToolCallDelta = "toolcall_delta"
	ProviderEventToolCallEnd   = "toolcall_end"
	ProviderEventRateLimit     = "ratelimit"
	ProviderEventDone          = "done"
	ProviderEventError         = "error"
)
