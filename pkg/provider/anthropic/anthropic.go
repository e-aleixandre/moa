package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/jsonutil"
	"github.com/e-aleixandre/moa/pkg/provider/retry"
	"github.com/e-aleixandre/moa/pkg/provider/sseutil"
)

// Anthropic implements core.Provider for the Anthropic Messages API.
// Supports both API key auth and OAuth tokens (Claude Max).
type Anthropic struct {
	apiKey   string
	isOAuth  bool // true if apiKey is an OAuth token (sk-ant-oat-...)
	baseURL  string
	client   *http.Client
	dispatch func(context.Context) (string, error)
}

// New creates an Anthropic provider.
// Automatically detects OAuth tokens by their "sk-ant-oat" prefix.
func New(apiKey string) *Anthropic {
	return &Anthropic{
		apiKey:  apiKey,
		isOAuth: isOAuthToken(apiKey),
		baseURL: "https://api.anthropic.com",
		client:  &http.Client{Timeout: 10 * time.Minute},
	}
}

// NewWithKind creates an Anthropic provider whose transport is chosen by the
// credential's stored kind, never by the token's shape: a pasted API key that
// looks like a subscription token still goes out as an API key.
func NewWithKind(key string, oauth bool) *Anthropic {
	a := New(key)
	a.isOAuth = oauth
	return a
}

// NewWithBaseURL creates an Anthropic provider with a custom base URL (for testing).
func NewWithBaseURL(apiKey, baseURL string) *Anthropic {
	a := New(apiKey)
	a.baseURL = baseURL
	return a
}

// WithHTTPClient replaces the HTTP client while keeping the pinned endpoint.
// It is a server-side seam for tests that route the fixed origin locally.
func (a *Anthropic) WithHTTPClient(c *http.Client) *Anthropic {
	a.client = c
	return a
}

// WithDispatch resolves credentials and current authorization separately for
// every HTTP attempt, after retry sleep. The body/profile remains immutable.
func (a *Anthropic) WithDispatch(fn func(context.Context) (string, error)) *Anthropic {
	a.dispatch = fn
	return a
}

// IsOAuth returns true if this provider is using an OAuth token.
func (a *Anthropic) IsOAuth() bool {
	return a.isOAuth
}

// SupportsDocuments returns true: Anthropic document blocks are GA for both
// API-key and OAuth auth.
func (a *Anthropic) SupportsDocuments() bool { return true }

// SupportsDeferredTools reports whether modelID loads deferred tools on
// demand: every model since the 4.5 family, unless a request was already
// refused for it (see Stream).
func (a *Anthropic) SupportsDeferredTools(modelID string) bool {
	if _, refused := deferralRefused.Load(deferralKey(a.baseURL, modelID)); refused {
		return false
	}
	return modelDefersTools(modelID)
}

// modelDefersTools is false for the models that predate tool search: Claude 3
// and the 4.0 and 4.1 releases.
func modelDefersTools(modelID string) bool {
	id := strings.ToLower(modelID)
	for _, old := range []string{"claude-3", "claude-opus-4-0", "claude-opus-4-1", "claude-opus-4-2025", "claude-sonnet-4-0", "claude-sonnet-4-2025"} {
		if strings.HasPrefix(id, old) {
			return false
		}
	}
	return true
}

// deferralRefused remembers, for the life of the process, the endpoint and
// model combinations that rejected deferred tools, so their later requests
// send the full list straight away. Providers are built per request, so this
// cannot live on one. The credential kind is not part of the key: the
// capability is asked of the selected login, while a request may go out on
// the API backup, and a refusal must reach both.
var deferralRefused sync.Map

func deferralKey(baseURL, modelID string) string {
	return baseURL + "|" + modelID
}

func hasDeferred(specs []core.ToolSpec) bool {
	for _, s := range specs {
		if s.Deferred {
			return true
		}
	}
	return false
}

// withoutDeferral is req with every tool loaded up front. Its tool_search
// results then go as text (toolResultContent), as nothing is deferred.
func withoutDeferral(req core.Request) core.Request {
	tools := make([]core.ToolSpec, len(req.Tools))
	for i, s := range req.Tools {
		s.Deferred = false
		tools[i] = s
	}
	req.Tools = tools
	return req
}

// isOAuthToken returns true if the key is an Anthropic OAuth token.
func isOAuthToken(key string) bool {
	return strings.HasPrefix(key, "sk-ant-oat")
}

// Stream sends a request to the Anthropic Messages API and returns a channel
// of normalized AssistantEvents.
//
// Error contract:
//   - Returns error for pre-stream failures (bad request, auth, network).
//   - If channel is returned, exactly one terminal event ("done" or "error")
//     will be sent before the channel is closed.
func (a *Anthropic) Stream(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
	// Override API key if provided in options — recompute OAuth mode
	apiKey := a.apiKey
	oauthMode := a.isOAuth
	if req.Options.APIKey != "" {
		apiKey = req.Options.APIKey
		oauthMode = isOAuthToken(apiKey)
	}

	profileOAuth := oauthMode || req.Options.AnthropicWireProfile == "oauth"
	var facts requestFacts
	body, err := buildRequestBodyWith(req, profileOAuth, oauthMode, func(ar *anthropicRequest) { facts = ar.facts })
	if err != nil {
		return nil, fmt.Errorf("anthropic: building request: %w", err)
	}

	// Offered once per logical request: retries below resend these same
	// bytes, while the fast-mode fallback builds a different body and so
	// offers its own. The thunk closes over the body, which is never mutated
	// after this point, and hashes nothing until called.
	if observe := req.Options.OnRequestFingerprint; observe != nil {
		builtAt := time.Now().UTC()
		observe(func() (core.RequestFingerprint, error) { return fingerprintRequestBody(body, builtAt) })
	}
	bodyHash := ""
	if core.CacheDebug() {
		bodyHash = sumHex(body)[:8]
	}
	rb := retry.NewRequestBody(body)
	defer rb.Release()

	fastMode := req.Options.Fast && core.SupportsFast(req.Model.ID)

	buildReq := func() (*http.Request, error) {
		requestKey := apiKey
		if a.dispatch != nil {
			var err error
			requestKey, err = a.dispatch(ctx)
			if err != nil {
				return nil, err
			}
		}
		r, err := rb.NewRequest(ctx, http.MethodPost, a.baseURL+"/v1/messages")
		if err != nil {
			return nil, err
		}
		a.setHeaders(r, requestKey, req.Model.ID, oauthMode, profileOAuth, fastMode, facts.perMessage)
		return r, nil
	}

	policy := retry.DefaultPolicy
	policy.NoNetworkRetry = !oauthMode && req.Options.AnthropicWireProfile == "oauth"
	policy.StartAttempt = req.Options.ProviderRetryAttempt
	if req.Options.OnProviderRetry != nil {
		policy.Wait = func(ctx context.Context, attempt, status int, delay time.Duration) error {
			observed := time.Now().UTC()
			return req.Options.OnProviderRetry(ctx, core.ProviderWait{Kind: "transport_retry", ObservedAt: observed,
				NextAttemptAt: observed.Add(delay), Attempt: attempt, Status: status})
		}
	}
	var weekly *core.ProviderWait
	policy.Retryable = func(resp *http.Response, body []byte) bool {
		if scope := planQuotaIdentity(resp.Header, resp.StatusCode, oauthMode, fastMode, resp.Request, body); scope != "" {
			w := planQuotaTiming(resp.Header, scope, time.Now().UTC(), retry.Backoff(0))
			weekly = &w
			return false
		}
		if !oauthMode && req.Options.AnthropicWireProfile == "oauth" {
			// Spend/credit denials are terminal. A lost network response is
			// not proof of rejection and must not be retried as a paid probe.
			return resp.StatusCode == 429 && !strings.Contains(string(body), "enforced_spend_limit_reached") && !strings.Contains(strings.ToLower(string(body)), "credit balance")
		}
		return !fastMode || resp.StatusCode != http.StatusTooManyRequests || !isFastModeUnavailable(body)
	}
	if fastMode {
		// A fast-mode request rejected for want of usage credits will be
		// rejected again a second later: retrying it five times with backoff
		// only delays the fallback to standard speed by half a minute.
		policy.Retryable = func(resp *http.Response, body []byte) bool {
			return resp.StatusCode != http.StatusTooManyRequests || !isFastModeUnavailable(body)
		}
	}

	resp, err := retry.Do(ctx, a.client, buildReq, policy, nil)
	if err != nil {
		return nil, fmt.Errorf("anthropic: %w", err)
	}

	// Non-retryable error status (400, 401, etc.) — returned as-is by retry.Do.
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close() //nolint:errcheck
		if weekly != nil {
			window := "weekly"
			if weekly.Scope == "five_hour" {
				window = "five_hour"
			}
			return nil, &core.QuotaExceededError{Provider: "anthropic", Window: window, Wait: weekly}
		}
		errBody, errText := retry.ErrorBody(resp.Body)
		// Fast mode is a paid upgrade, and an account without usage credits is
		// refused it while its ordinary quota still works. Falling back keeps
		// the turn alive at standard speed instead of failing the request the
		// user actually asked for; the caller turns the setting off so the
		// next turn doesn't pay this round trip again.
		if fastMode && resp.StatusCode == http.StatusTooManyRequests && isFastModeUnavailable(errBody) {
			slowReq := req
			slowReq.Options.Fast = false
			if req.Options.OnFastUnavailable != nil {
				req.Options.OnFastUnavailable()
			}
			return a.Stream(ctx, slowReq)
		}
		// A rejected credential is reported by status only: the body of an
		// auth failure can echo what was sent. There is no reactive refresh
		// here: a rejected subscription token means signing in again.
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, &core.ProviderAuthError{Provider: "anthropic", Status: resp.StatusCode}
		}
		// A model or endpoint that does not take deferred tools (a gateway, a
		// model newer checks missed) refuses the request outright. The same
		// request with every tool loaded keeps the session going; only if
		// that one is accepted was deferral the cause, and the combination is
		// remembered so later requests skip the round trip.
		refusal := resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity
		if refusal && hasDeferred(req.Tools) && !errors.Is(markLowCredit(errors.New(errText), resp.StatusCode, errBody), core.ErrAnthropicLowCredit) {
			ch, err := a.Stream(ctx, withoutDeferral(req))
			if err == nil {
				deferralRefused.Store(deferralKey(a.baseURL, req.Model.ID), true)
				// No body: an upstream error can echo what was sent, and this
				// log is outside the redaction applied to returned errors.
				slog.Warn("anthropic: deferred tools refused; sending the full tool list", "model", req.Model.ID, "status", resp.StatusCode)
			}
			return ch, err
		}
		return nil, markLowCredit(fmt.Errorf("anthropic: HTTP %d: %s", resp.StatusCode, errText), resp.StatusCode, errBody)
	}

	// Rate-limit state comes back in the response headers (available now, before
	// the SSE body). Emit it up front as its own event so callers get instant,
	// per-request plan-usage / overage awareness — and so it survives even if the
	// stream later errors or is cancelled mid-flight.
	rl := parseRateLimit(resp.Header)
	if core.CacheDebug() {
		// Joins this response to the request fingerprint line by body hash and
		// to Anthropic's own records by request-id. Hashes only.
		slog.Info("anthropic response", "request_id", resp.Header.Get("request-id"), "cache_key", req.Options.PromptCacheKey, "model", req.Model.ID, "body", bodyHash)
	}

	ch := make(chan core.AssistantEvent, 64)

	// Only the tool list is needed to decode the stream. Capturing req itself
	// would keep the whole request — every materialized image in base64 —
	// reachable for as long as the SSE body is being consumed.
	tools := req.Tools
	var onSource func(core.WebSource)
	if ws := req.Options.WebSearch; ws != nil {
		onSource = ws.OnSource
	}

	go func() {
		defer resp.Body.Close() //nolint:errcheck
		defer close(ch)
		if rl != nil {
			ch <- core.AssistantEvent{Type: core.ProviderEventRateLimit, RateLimit: rl, Provider: "anthropic"}
		}
		body := io.Reader(sseutil.NewIdleTimeoutReader(resp.Body, 5*time.Minute))
		a.consumeStream(ctx, body, ch, tools, profileOAuth, onSource, rl, facts)
	}()

	return ch, nil
}

// setHeaders sets the auth and beta headers shared by Stream and Prewarm.
func (a *Anthropic) setHeaders(r *http.Request, requestKey, modelID string, oauthMode, profileOAuth, fastMode, perMessage bool) {
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("anthropic-version", "2023-06-01")
	if oauthMode {
		r.Header.Set("Authorization", "Bearer "+requestKey)
		betas := "claude-code-20250219,oauth-2025-04-20,fine-grained-tool-streaming-2025-05-14,interleaved-thinking-2025-05-14"
		if bindsThinkingPrefix(modelID) {
			betas += "," + thinkingBindingBeta
		}
		if perMessage {
			betas += "," + perMessageEffortBeta
		}
		if fastMode {
			betas += "," + fastModeBeta
		}
		r.Header.Set("anthropic-beta", betas)
		r.Header.Set("User-Agent", "claude-cli/"+claudeCodeVersion)
		r.Header.Set("x-app", "cli")
	} else {
		r.Header.Set("X-API-Key", requestKey)
		var betas []string
		if profileOAuth {
			betas = append(betas, "interleaved-thinking-2025-05-14", "fine-grained-tool-streaming-2025-05-14")
		}
		if bindsThinkingPrefix(modelID) {
			betas = append(betas, thinkingBindingBeta)
		}
		if perMessage {
			betas = append(betas, perMessageEffortBeta)
		}
		if fastMode {
			betas = append(betas, fastModeBeta)
		}
		if len(betas) > 0 {
			r.Header.Set("anthropic-beta", strings.Join(betas, ","))
		}
	}
}

// consumeStream parses SSE frames and emits normalized events.
// Guarantees exactly one terminal event ("done" or "error") before returning.
func (a *Anthropic) consumeStream(ctx context.Context, body io.Reader, ch chan<- core.AssistantEvent, tools []core.ToolSpec, oauthMode bool, onSource func(core.WebSource), quota *core.RateLimit, facts requestFacts) {
	state := &streamState{requestTools: tools, isOAuth: oauthMode, onWebSource: onSource}
	state.rateLimit, state.facts = quota, facts
	sentTerminal := false

	defer func() {
		if !sentTerminal {
			// Unexpected exit without terminal event
			ch <- core.AssistantEvent{
				Type:  core.ProviderEventError,
				Error: fmt.Errorf("stream ended without terminal event"),
			}
		}
	}()

	err := parseSSEFramesUntil(body, func(eventType, data string) bool {
		// Check context cancellation
		if ctx.Err() != nil {
			return true
		}

		event := a.mapEvent(eventType, data, state)
		if event == nil {
			return false
		}

		ch <- *event

		if event.IsTerminal() {
			sentTerminal = true
			return true
		}
		return false
	})

	if sentTerminal {
		return
	}
	if ctx.Err() != nil {
		ch <- core.AssistantEvent{
			Type:  core.ProviderEventError,
			Error: ctx.Err(),
		}
		sentTerminal = true
		return
	}
	if err != nil {
		ch <- core.AssistantEvent{
			Type:  core.ProviderEventError,
			Error: fmt.Errorf("SSE parse: %w", err),
		}
		sentTerminal = true
	}
}

// streamState tracks the evolving message across SSE events.
type streamState struct {
	facts           requestFacts
	usageStartKnown bool
	// rateLimit is the quota the response headers reported, stamped on the
	// message so it is persisted with it.
	rateLimit      *core.RateLimit
	message        core.Message
	contentIdx     int
	blockType      string          // current block type being built
	jsonAccum      strings.Builder // accumulated JSON for tool_use input
	toolCallID     string
	toolCallName   string
	requestTools   []core.ToolSpec // original tool specs for reverse name mapping
	isOAuth        bool            // whether this request used OAuth (for tool name mapping)
	onWebSource    func(core.WebSource)
	textAccum      strings.Builder
	thinkingAccum  strings.Builder
	signatureAccum strings.Builder

	// Partial JSON parsing for streaming tool call arguments.
	partialParser jsonutil.PartialParser
	lastParseLen  int // len(jsonAccum) at last partial parse
}

// mapEvent converts an Anthropic SSE event to a normalized AssistantEvent.
func (a *Anthropic) mapEvent(eventType, data string, state *streamState) *core.AssistantEvent {
	switch eventType {
	case "message_start":
		return a.handleMessageStart(data, state)
	case "content_block_start":
		return a.handleContentBlockStart(data, state)
	case "content_block_delta":
		return a.handleContentBlockDelta(data, state)
	case "content_block_stop":
		return a.handleContentBlockStop(state)
	case "message_delta":
		return a.handleMessageDelta(data, state)
	case "message_stop":
		return a.handleMessageStop(state)
	case "error":
		return a.handleError(data)
	case "ping":
		return nil // keep-alive
	default:
		return nil
	}
}

func (a *Anthropic) handleError(data string) *core.AssistantEvent {
	var payload struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(data), &payload); err != nil {
		return &core.AssistantEvent{
			Type:  core.ProviderEventError,
			Error: errors.New("anthropic error (unparseable)"),
		}
	}
	return &core.AssistantEvent{
		Type: core.ProviderEventError,
		Error: &core.StreamFailureError{
			Err:       fmt.Errorf("anthropic %s: %s", payload.Error.Type, payload.Error.Message),
			Transient: transientStreamErrorType(payload.Error.Type),
		},
	}
}

// transientStreamErrorType reports whether an error event in the middle of a
// stream may clear by sending the same request again. Anthropic documents
// overloaded_error (HTTP 529) and api_error (HTTP 500) as its own transient
// failures; everything else is about the request, the account or the key.
func transientStreamErrorType(errType string) bool {
	switch errType {
	case "overloaded_error", "api_error":
		return true
	default:
		return false
	}
}

func (a *Anthropic) handleMessageStart(data string, state *streamState) *core.AssistantEvent {
	var payload struct {
		Message struct {
			ID    string `json:"id"`
			Model string `json:"model"`
			Usage struct {
				InputTokens  int    `json:"input_tokens"`
				OutputTokens int    `json:"output_tokens"`
				CacheRead    int    `json:"cache_read_input_tokens"`
				CacheCreate  int    `json:"cache_creation_input_tokens"`
				Speed        string `json:"speed"`
				// cache_creation splits the write between the 5-minute and
				// 1-hour windows, which are billed at 1.25x and 2x input.
				// Absent on older responses; then the whole write is 5m.
				CacheCreation *struct {
					Ephemeral5m int `json:"ephemeral_5m_input_tokens"`
					Ephemeral1h int `json:"ephemeral_1h_input_tokens"`
				} `json:"cache_creation"`
			} `json:"usage"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(data), &payload); err != nil {
		return &core.AssistantEvent{
			Type:  core.ProviderEventError,
			Error: fmt.Errorf("parse message_start: %w", err),
		}
	}

	usage := &core.Usage{
		Input:      payload.Message.Usage.InputTokens,
		Output:     payload.Message.Usage.OutputTokens,
		CacheRead:  payload.Message.Usage.CacheRead,
		CacheWrite: payload.Message.Usage.CacheCreate,
		Fast:       payload.Message.Usage.Speed == "fast",
	}
	if cc := payload.Message.Usage.CacheCreation; cc != nil {
		usage.CacheWrite1h = cc.Ephemeral1h
		// cache_creation_input_tokens is documented as the total, but trust the
		// breakdown when it disagrees: the split is what gets billed.
		if total := cc.Ephemeral5m + cc.Ephemeral1h; total > usage.CacheWrite {
			usage.CacheWrite = total
		}
	}

	state.message = core.Message{
		Effort:         state.facts.effort,
		TopLevelEffort: state.facts.topLevel,
		ImagesRetired:  state.facts.retired,
		ImagesSent:     state.facts.sent,
		Role:           "assistant",
		Provider:       "anthropic",
		Model:          payload.Message.Model,
		Usage:          usage,
		Timestamp:      time.Now().Unix(),
	}
	if state.rateLimit != nil {
		rl := *state.rateLimit
		state.message.RateLimit = &rl
	}
	state.usageStartKnown = usageFieldPresent(data, "message", "input_tokens")
	transformations, counts := readInputTransformations(data, "message")
	state.message.ProviderSource = &core.ProviderSource{InputTransformations: transformations, InputTransformationCounts: counts}

	partial := state.message // copy
	return &core.AssistantEvent{
		Type:    core.ProviderEventStart,
		Partial: &partial,
	}
}

func (a *Anthropic) handleContentBlockStart(data string, state *streamState) *core.AssistantEvent {
	var payload struct {
		Index        int `json:"index"`
		ContentBlock struct {
			Type string `json:"type"`
			ID   string `json:"id,omitempty"`
			Name string `json:"name,omitempty"`
			Data string `json:"data,omitempty"` // redacted_thinking payload
			// web_search_tool_result: the hits, or an error object.
			Content json.RawMessage `json:"content,omitempty"`
		} `json:"content_block"`
	}
	if err := json.Unmarshal([]byte(data), &payload); err != nil {
		return &core.AssistantEvent{
			Type:  core.ProviderEventError,
			Error: fmt.Errorf("parse content_block_start: %w", err),
		}
	}

	state.materializeContentBlock()
	state.textAccum.Reset()
	state.thinkingAccum.Reset()
	state.signatureAccum.Reset()
	state.contentIdx = payload.Index
	state.blockType = payload.ContentBlock.Type

	switch payload.ContentBlock.Type {
	case "text":
		state.message.Content = append(state.message.Content, core.TextContent(""))
		return &core.AssistantEvent{
			Type:         core.ProviderEventTextStart,
			ContentIndex: payload.Index,
		}

	case "thinking":
		state.message.Content = append(state.message.Content, core.ThinkingContent(""))
		return &core.AssistantEvent{
			Type:         core.ProviderEventThinkingStart,
			ContentIndex: payload.Index,
		}

	case "tool_use":
		toolName := payload.ContentBlock.Name
		if state.isOAuth {
			// Map CC-cased names back to our original tool names
			toolName = fromClaudeCodeName(toolName, state.requestTools)
		}
		state.toolCallID = payload.ContentBlock.ID
		state.toolCallName = toolName
		state.jsonAccum.Reset()
		state.partialParser.Reset()
		state.lastParseLen = 0
		state.message.Content = append(state.message.Content, core.ToolCallContent(
			payload.ContentBlock.ID,
			toolName,
			nil,
		))
		return &core.AssistantEvent{
			Type:         core.ProviderEventToolCallStart,
			ContentIndex: payload.Index,
			ToolCallID:   payload.ContentBlock.ID,
			ToolName:     toolName,
		}

	case "redacted_thinking":
		// Preserve the encrypted block verbatim: Anthropic requires it be
		// sent back in later turns that include tool use. Appending keeps our
		// Content aligned with the API's block indices. No user-visible event.
		state.message.Content = append(state.message.Content, core.Content{
			Type:              "thinking",
			Redacted:          true,
			ThinkingSignature: payload.ContentBlock.Data,
		})
		return nil

	case "web_search_tool_result":
		state.reportSearchResults(payload.ContentBlock.Content)
		state.message.Content = append(state.message.Content, core.Content{Type: "thinking"})
		return nil

	default:
		// Unknown block type: append an (empty) placeholder so subsequent
		// deltas, which reference the API's block index, still line up with
		// our Content slice. An empty thinking block is dropped on rebuild.
		state.message.Content = append(state.message.Content, core.Content{Type: "thinking"})
		return nil
	}
}

func (a *Anthropic) handleContentBlockDelta(data string, state *streamState) *core.AssistantEvent {
	var payload struct {
		Index int `json:"index"`
		Delta struct {
			Type        string `json:"type"`
			Text        string `json:"text,omitempty"`
			Thinking    string `json:"thinking,omitempty"`
			Signature   string `json:"signature,omitempty"`
			PartialJSON string `json:"partial_json,omitempty"`
			Citation    *struct {
				URL       string `json:"url"`
				Title     string `json:"title"`
				CitedText string `json:"cited_text"`
			} `json:"citation,omitempty"`
		} `json:"delta"`
	}
	if err := json.Unmarshal([]byte(data), &payload); err != nil {
		return &core.AssistantEvent{
			Type:  core.ProviderEventError,
			Error: fmt.Errorf("parse content_block_delta: %w", err),
		}
	}

	idx := payload.Index

	switch payload.Delta.Type {
	case "text_delta":
		// Append text to current content block
		if idx < len(state.message.Content) {
			state.textAccum.WriteString(payload.Delta.Text)
		}
		return &core.AssistantEvent{
			Type:         core.ProviderEventTextDelta,
			ContentIndex: idx,
			Delta:        payload.Delta.Text,
		}

	case "thinking_delta":
		if idx < len(state.message.Content) {
			state.thinkingAccum.WriteString(payload.Delta.Thinking)
		}
		return &core.AssistantEvent{
			Type:         core.ProviderEventThinkingDelta,
			ContentIndex: idx,
			Delta:        payload.Delta.Thinking,
		}

	case "signature_delta":
		// Thinking block signature — required for multi-turn with thinking.
		// Must be preserved unmodified in message history.
		if idx < len(state.message.Content) {
			state.signatureAccum.WriteString(payload.Delta.Signature)
		}
		return nil // No user-visible event for signatures

	case "citations_delta":
		if c := payload.Delta.Citation; c != nil && c.URL != "" && state.onWebSource != nil {
			state.onWebSource(core.WebSource{Title: c.Title, URL: c.URL, Snippet: c.CitedText})
		}
		return nil

	case "input_json_delta":
		state.jsonAccum.WriteString(payload.Delta.PartialJSON)
		evt := &core.AssistantEvent{
			Type:         core.ProviderEventToolCallDelta,
			ContentIndex: idx,
			Delta:        payload.Delta.PartialJSON,
			ToolCallID:   state.toolCallID,
			ToolName:     state.toolCallName,
		}
		// Throttled partial parse: only every 200 bytes to cap CPU cost.
		if state.jsonAccum.Len()-state.lastParseLen >= 200 {
			if parsed := state.partialParser.Parse(state.jsonAccum.String()); parsed != nil {
				evt.PartialArgs = parsed
				if idx < len(state.message.Content) {
					state.message.Content[idx].Arguments = parsed
				}
			}
			state.lastParseLen = state.jsonAccum.Len()
		}
		return evt

	default:
		return nil
	}
}

func (a *Anthropic) handleContentBlockStop(state *streamState) *core.AssistantEvent {
	idx := state.contentIdx
	state.materializeContentBlock()

	switch state.blockType {
	case "text":
		return &core.AssistantEvent{
			Type:         core.ProviderEventTextEnd,
			ContentIndex: idx,
		}

	case "thinking":
		return &core.AssistantEvent{
			Type:         core.ProviderEventThinkingEnd,
			ContentIndex: idx,
		}

	case "tool_use":
		// Parse accumulated JSON into arguments (authoritative final parse).
		if idx < len(state.message.Content) && state.jsonAccum.Len() > 0 {
			var args map[string]any
			if err := json.Unmarshal([]byte(state.jsonAccum.String()), &args); err == nil {
				state.message.Content[idx].Arguments = args
			} else {
				// The authoritative JSON didn't parse — typically truncated by
				// max_tokens mid-stream. The incremental partial parser may have
				// left a TRUNCATED Arguments map (e.g. a half-written `content`
				// string for a write); discard it so the tool runs on corrupt
				// input is impossible. With nil args ValidateToolCall rejects the
				// call and the model gets a clean error to retry, instead of a
				// silently corrupted file.
				state.message.Content[idx].Arguments = nil
			}
		}
		state.jsonAccum.Reset()
		return &core.AssistantEvent{
			Type:         core.ProviderEventToolCallEnd,
			ContentIndex: idx,
			ToolCallID:   state.toolCallID,
			ToolName:     state.toolCallName,
		}

	default:
		return nil
	}
}

func (a *Anthropic) handleMessageDelta(data string, state *streamState) *core.AssistantEvent {
	var payload struct {
		Delta struct {
			StopReason string `json:"stop_reason"`
			// stop_details carries the human-readable reason on a refusal (and
			// potentially other safety stops). category is "cyber"/"bio"/null;
			// explanation may be null. See Anthropic Messages API RefusalStopDetails.
			StopDetails *struct {
				Explanation string `json:"explanation"`
			} `json:"stop_details"`
		} `json:"delta"`
		Usage struct {
			OutputTokens int     `json:"output_tokens"`
			Speed        *string `json:"speed"`
		} `json:"usage"`
	}
	if err := json.Unmarshal([]byte(data), &payload); err != nil {
		return &core.AssistantEvent{
			Type:  core.ProviderEventError,
			Error: fmt.Errorf("parse message_delta: %w", err),
		}
	}
	if state.message.ProviderSource != nil {
		next := *state.message.ProviderSource
		if transformations, counts := readInputTransformations(data, ""); transformations != nil {
			next.InputTransformations = transformations
			next.InputTransformationCounts = counts
		}
		next.UsageComplete = state.usageStartKnown && usageFieldPresent(data, "", "output_tokens")
		state.message.ProviderSource = &next
	}

	// Guard against a stray message_delta with no stop_reason wiping a value we
	// may already have captured.
	if payload.Delta.StopReason != "" {
		state.message.StopReason = payload.Delta.StopReason
	}
	// Preserve the refusal explanation for the loop to surface as a visible
	// error. The turn's partial content (already streamed) stays intact.
	if payload.Delta.StopDetails != nil && payload.Delta.StopDetails.Explanation != "" {
		state.message.ErrorMessage = payload.Delta.StopDetails.Explanation
	}
	if state.message.Usage != nil {
		state.message.Usage.Output = payload.Usage.OutputTokens
		if payload.Usage.Speed != nil {
			state.message.Usage.Fast = *payload.Usage.Speed == "fast"
		}
		state.message.Usage.TotalTokens = state.message.Usage.Input +
			state.message.Usage.Output +
			state.message.Usage.CacheRead +
			state.message.Usage.CacheWrite
	}

	return nil // No normalized event for message_delta; info captured in state
}

func (a *Anthropic) handleMessageStop(state *streamState) *core.AssistantEvent {
	state.materializeContentBlock()
	final := state.message // copy
	return &core.AssistantEvent{
		Type:    core.ProviderEventDone,
		Message: &final,
	}
}

func (state *streamState) materializeContentBlock() {
	if state.contentIdx >= len(state.message.Content) {
		return
	}
	switch state.blockType {
	case "text":
		state.message.Content[state.contentIdx].Text = state.textAccum.String()
	case "thinking":
		state.message.Content[state.contentIdx].Thinking = state.thinkingAccum.String()
		state.message.Content[state.contentIdx].ThinkingSignature = state.signatureAccum.String()
	}
}

// isFastModeUnavailable reports whether a 429 rejected fast mode itself rather
// than throttling the account. The API answers a fast-mode request from an
// account without usage credits with "Usage credits are required for fast
// mode." — a verdict that will not change on a retry, unlike an ordinary rate
// limit.
func isFastModeUnavailable(body []byte) bool {
	return bytes.Contains(bytes.ToLower(body), []byte("fast mode"))
}

// PrewarmError is a non-200 answer to a prewarm. Body is empty for 401/403,
// whose bodies can echo credentials.
type PrewarmError struct {
	Status int
	Body   string
}

func (e *PrewarmError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("anthropic: prewarm HTTP %d", e.Status)
	}
	return fmt.Sprintf("anthropic: prewarm HTTP %d: %s", e.Status, e.Body)
}

// Prewarm refreshes the prompt cache for req without generating output. The
// body is the one Stream would send for req, through the same builder and the
// same OAuth profile (preamble, tool renaming, beta headers); only "stream"
// (false) and "max_tokens" (0) differ, so the cached prefix is the real
// request's prefix. The usage of the non-streaming response is returned.
// There is no retry: a ping is never replayed, and no credential is
// refreshed here. Manual extended thinking is refused before sending: the
// API rejects max_tokens 0 with a thinking budget, and changing the thinking
// to get past it would invalidate the very prefix the ping is for.
func (a *Anthropic) Prewarm(ctx context.Context, req core.Request) (core.Usage, error) {
	apiKey := a.apiKey
	oauthMode := a.isOAuth
	if req.Options.APIKey != "" {
		apiKey = req.Options.APIKey
		oauthMode = isOAuthToken(apiKey)
	}
	profileOAuth := oauthMode || req.Options.AnthropicWireProfile == "oauth"
	var facts requestFacts
	manualThinking := false
	body, err := buildRequestBodyWith(req, profileOAuth, oauthMode, func(ar *anthropicRequest) {
		facts = ar.facts
		ar.Stream = false
		// resolveMaxTokens turns 0 into the model default, so it is set here,
		// after the builder.
		ar.MaxTokens = 0
		manualThinking = ar.Thinking != nil && ar.Thinking.Type == "enabled"
	})
	if err != nil {
		return core.Usage{}, fmt.Errorf("anthropic: building prewarm request: %w", err)
	}
	if manualThinking {
		return core.Usage{}, core.ErrPrewarmUnsupported
	}
	if a.dispatch != nil {
		if apiKey, err = a.dispatch(ctx); err != nil {
			return core.Usage{}, err
		}
	}
	// The caller's last word, after the credential and right before the
	// POST: the ping may have stopped being worth sending meanwhile.
	if gate := req.Options.OnProviderDispatch; gate != nil {
		if err := gate(ctx, core.ProviderSource{Provider: req.Model.Provider, Model: req.Model.ID}); err != nil {
			return core.Usage{}, err
		}
	}
	rb := retry.NewRequestBody(body)
	defer rb.Release()
	r, err := rb.NewRequest(ctx, http.MethodPost, a.baseURL+"/v1/messages")
	if err != nil {
		return core.Usage{}, err
	}
	fastMode := req.Options.Fast && core.SupportsFast(req.Model.ID)
	a.setHeaders(r, apiKey, req.Model.ID, oauthMode, profileOAuth, fastMode, facts.perMessage)
	resp, err := a.client.Do(r)
	if err != nil {
		return core.Usage{}, fmt.Errorf("anthropic: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		pe := &PrewarmError{Status: resp.StatusCode}
		var raw []byte
		if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
			raw, pe.Body = retry.ErrorBody(resp.Body)
		}
		return core.Usage{}, markLowCredit(pe, resp.StatusCode, raw)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return core.Usage{}, fmt.Errorf("anthropic: reading prewarm response: %w", err)
	}
	return parsePrewarmUsage(data)
}

type lowCreditError struct{ error }

func (e *lowCreditError) Unwrap() error        { return e.error }
func (e *lowCreditError) Is(target error) bool { return target == core.ErrAnthropicLowCredit }

// Only the provider's explicit credit refusal is authoritative. Arbitrary
// error strings, other HTTP statuses and unrelated invalid requests are not.
func markLowCredit(err error, status int, body []byte) error {
	if status != http.StatusBadRequest {
		return err
	}
	var payload struct {
		Error struct{ Type, Message string } `json:"error"`
	}
	if json.Unmarshal(body, &payload) == nil && payload.Error.Type == "invalid_request_error" &&
		(payload.Error.Message == "Your credit balance is too low" || strings.HasPrefix(payload.Error.Message, "Your credit balance is too low to access the Anthropic API.")) {
		return &lowCreditError{err}
	}
	return err
}

func parsePrewarmUsage(data []byte) (core.Usage, error) {
	var payload struct {
		Usage *struct {
			InputTokens   int    `json:"input_tokens"`
			OutputTokens  int    `json:"output_tokens"`
			CacheRead     int    `json:"cache_read_input_tokens"`
			CacheCreate   int    `json:"cache_creation_input_tokens"`
			Speed         string `json:"speed"`
			CacheCreation *struct {
				Ephemeral5m int `json:"ephemeral_5m_input_tokens"`
				Ephemeral1h int `json:"ephemeral_1h_input_tokens"`
			} `json:"cache_creation"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return core.Usage{}, fmt.Errorf("anthropic: parsing prewarm response: %w", err)
	}
	if payload.Usage == nil {
		return core.Usage{}, fmt.Errorf("anthropic: no usage in prewarm response")
	}
	u := payload.Usage
	usage := core.Usage{Input: u.InputTokens, Output: u.OutputTokens, CacheRead: u.CacheRead, CacheWrite: u.CacheCreate, Fast: u.Speed == "fast"}
	if cc := u.CacheCreation; cc != nil {
		usage.CacheWrite1h = cc.Ephemeral1h
		if total := cc.Ephemeral5m + cc.Ephemeral1h; total > usage.CacheWrite {
			usage.CacheWrite = total
		}
	}
	usage.TotalTokens = usage.Input + usage.Output + usage.CacheRead + usage.CacheWrite
	return usage, nil
}

// reportSearchResults passes the hits of a web_search_tool_result to the
// request's listener. An error result (an object, not a list) reports
// nothing: the caller sees a search with no sources.
func (s *streamState) reportSearchResults(raw json.RawMessage) {
	if s.onWebSource == nil || len(raw) == 0 {
		return
	}
	var hits []struct {
		Type    string `json:"type"`
		Title   string `json:"title"`
		URL     string `json:"url"`
		PageAge string `json:"page_age"`
	}
	if json.Unmarshal(raw, &hits) != nil {
		return
	}
	for _, h := range hits {
		if h.Type == "web_search_result" && h.URL != "" {
			s.onWebSource(core.WebSource{Title: h.Title, URL: h.URL, Age: h.PageAge})
		}
	}
}
