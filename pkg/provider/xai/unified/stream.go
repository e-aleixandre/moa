package unified

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

const runInferencePath = "/aiserver.v1.InferenceService/RunInference"

// Unified implements core.Provider for Grok Build's unified backend
// (https://api2.cursor.sh) using Connect-RPC bidirectional streaming over HTTP/2.
type Unified struct {
	accessToken  string
	teamID       int64
	baseURL      string
	refreshOAuth func(ctx context.Context, rejectedToken string) (string, error)
	client       *http.Client
}

// New creates a unified xAI OAuth provider pinned to https://api2.cursor.sh.
func New(accessToken string, teamID int64, refresh func(ctx context.Context, rejectedToken string) (string, error)) *Unified {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ForceAttemptHTTP2 = true
	return &Unified{
		accessToken:  accessToken,
		teamID:       teamID,
		baseURL:      DefaultBaseURL,
		refreshOAuth: refresh,
		client:       &http.Client{Transport: tr, Timeout: 10 * time.Minute},
	}
}

// WithHTTPClient replaces the HTTP client while keeping the pinned endpoint.
// Server-side Go seam for tests.
func (u *Unified) WithHTTPClient(c *http.Client) *Unified {
	u.client = c
	return u
}

// WithBaseURL overrides the base URL (intended for tests).
func (u *Unified) WithBaseURL(baseURL string) *Unified {
	u.baseURL = strings.TrimRight(baseURL, "/")
	return u
}

// SupportsDocuments reports false until unified input_file support is verified.
func (*Unified) SupportsDocuments() bool { return false }

// Stream executes one model turn via aiserver.v1.InferenceService/RunInference.
func (u *Unified) Stream(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
	token := u.accessToken
	if req.Options.APIKey != "" {
		token = req.Options.APIKey
	}
	tc, err := ResolveThinking(req.Options.ThinkingLevel)
	if err != nil {
		return nil, err
	}

	conversationID := req.Options.PromptCacheKey
	if conversationID == "" {
		conversationID = newRequestID()
	}
	invocationID := newRequestID()

	streamReqBytes, err := EncodeInferenceStreamRequest(req, tc, conversationID, invocationID)
	if err != nil {
		return nil, fmt.Errorf("xai unified: building request: %w", err)
	}
	runReqFrame := EncodeRunRequestMessage(conversationID, req.Options.PromptCacheKey, req.Model.ID, tc, 1)

	resp, pw, err := u.openRun(ctx, token, runReqFrame)
	if err != nil {
		var authErr *core.ProviderAuthError
		if errors.As(err, &authErr) && authErr.Status == http.StatusUnauthorized && u.refreshOAuth != nil {
			fresh, refreshErr := u.refreshOAuth(ctx, token)
			if refreshErr != nil {
				return nil, core.ReactiveRefreshError("xai", refreshErr)
			}
			token = fresh
			resp, pw, err = u.openRun(ctx, token, runReqFrame)
		}
		if err != nil {
			return nil, err
		}
	}

	ch := make(chan core.AssistantEvent, 64)
	modelID := req.Model.ID

	go func() {
		defer close(ch)
		u.consume(ctx, token, modelID, invocationID, runReqFrame, streamReqBytes, resp, pw, ch)
	}()
	return ch, nil
}

func (u *Unified) openRun(ctx context.Context, token string, runReqFrame []byte) (*http.Response, *io.PipeWriter, error) {
	pr, pw := io.Pipe()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, u.baseURL+runInferencePath, pr)
	if err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return nil, nil, err
	}
	SetHeaders(httpReq.Header, token, u.teamID, true)

	// Send the initial RunInferenceRunRequest frame asynchronously so Client.Do
	// can establish the HTTP/2 stream and read response headers concurrently.
	go func() {
		if err := WriteEnvelope(pw, FlagNone, runReqFrame); err != nil {
			_ = pw.CloseWithError(err)
		}
	}()

	resp, err := u.client.Do(httpReq)
	if err != nil {
		_ = pw.Close()
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, fmt.Errorf("xai unified: request failed: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		_ = pw.Close()
		return nil, nil, classifyHTTPStatus(resp.StatusCode)
	}
	return resp, pw, nil
}

type inFlightTool struct {
	contentIdx int
	id         string
	name       string
	args       strings.Builder
	completed  bool
}

func (u *Unified) consume(
	ctx context.Context,
	token, modelID, invocationID string,
	runReqFrame, streamReqBytes []byte,
	resp *http.Response,
	pw *io.PipeWriter,
	ch chan<- core.AssistantEvent,
) {
	retried := false
	for {
		retryAuth, err := u.consumeOnce(ctx, modelID, invocationID, streamReqBytes, resp, pw, ch, !retried && u.refreshOAuth != nil)
		_ = resp.Body.Close()
		_ = pw.Close()
		if retryAuth && !retried && u.refreshOAuth != nil {
			retried = true
			fresh, refreshErr := u.refreshOAuth(ctx, token)
			if refreshErr != nil {
				ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: core.ReactiveRefreshError("xai", refreshErr)}
				return
			}
			token = fresh
			nextResp, nextPW, openErr := u.openRun(ctx, token, runReqFrame)
			if openErr != nil {
				ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: openErr}
				return
			}
			resp, pw = nextResp, nextPW
			continue
		}
		if err != nil {
			ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: err}
		}
		return
	}
}

func (u *Unified) consumeOnce(
	ctx context.Context,
	modelID, invocationID string,
	streamReqBytes []byte,
	resp *http.Response,
	pw *io.PipeWriter,
	ch chan<- core.AssistantEvent,
	canRetryAuth bool,
) (retryAuth bool, retErr error) {
	msg := &core.Message{
		Role:      "assistant",
		Provider:  "xai",
		Model:     modelID,
		Timestamp: time.Now().Unix(),
	}

	emittedAny := false
	invokeSent := false
	textIdx := -1
	thinkingIdx := -1
	var thinkingMetaAcc thinkingMeta
	toolsByID := make(map[string]*inFlightTool)
	var toolOrder []*inFlightTool

	closeText := func() {
		if textIdx >= 0 {
			ch <- core.AssistantEvent{Type: core.ProviderEventTextEnd, ContentIndex: textIdx}
			textIdx = -1
		}
	}
	closeThinking := func() {
		if thinkingIdx >= 0 {
			msg.Content[thinkingIdx].ThinkingSignature = encodeThinkingMeta(thinkingMetaAcc)
			ch <- core.AssistantEvent{Type: core.ProviderEventThinkingEnd, ContentIndex: thinkingIdx}
			thinkingIdx = -1
			thinkingMetaAcc = thinkingMeta{}
		}
	}
	finalizeTool := func(t *inFlightTool) {
		if t.completed {
			return
		}
		t.completed = true
		raw := strings.TrimSpace(t.args.String())
		args := map[string]any{}
		if raw != "" {
			_ = json.Unmarshal([]byte(raw), &args)
		}
		msg.Content[t.contentIdx].Arguments = args
		ch <- core.AssistantEvent{
			Type:         core.ProviderEventToolCallEnd,
			ContentIndex: t.contentIdx,
			ToolCallID:   t.id,
			ToolName:     t.name,
			PartialArgs:  args,
		}
	}

	for {
		flags, payload, err := ReadEnvelope(resp.Body)
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			return false, fmt.Errorf("xai unified: reading stream: %w", err)
		}

		if flags&FlagEndStream != 0 {
			if endErr := ParseEndStreamError(payload); endErr != nil {
				if isConnectAuthCode(endErr.Code) {
					if !emittedAny && canRetryAuth {
						return true, nil
					}
					return false, &core.ProviderAuthError{Provider: "xai", Status: http.StatusUnauthorized}
				}
				return false, classifyConnectError(endErr)
			}
			break
		}

		srvMsg, err := DecodeServerMessage(payload)
		if err != nil {
			return false, fmt.Errorf("xai unified: decoding frame: %w", err)
		}

		switch {
		case srvMsg.Heartbeat:
			continue

		case srvMsg.RunReady != nil:
			if !invokeSent {
				invokeSent = true
				invFrame := EncodeInvokeModelMessage(invocationID, streamReqBytes, srvMsg.RunReady.ConfigFingerprint, 2)
				if err := WriteEnvelope(pw, FlagNone, invFrame); err != nil {
					return false, fmt.Errorf("xai unified: sending invoke_model: %w", err)
				}
			}

		case srvMsg.InvocationResponse != nil:
			sr := srvMsg.InvocationResponse.Response

			if sr.Error != nil {
				if sr.Error.ErrorType == StreamErrAuthentication {
					if !emittedAny && canRetryAuth {
						return true, nil
					}
					return false, &core.ProviderAuthError{Provider: "xai", Status: http.StatusUnauthorized}
				}
				return false, classifyStreamError(sr.Error)
			}

			if sr.ThinkingPart != nil {
				tp := sr.ThinkingPart
				closeText()
				if !emittedAny {
					emittedAny = true
					ch <- core.AssistantEvent{Type: core.ProviderEventStart, Partial: msg}
				}
				if thinkingIdx < 0 {
					thinkingIdx = len(msg.Content)
					msg.Content = append(msg.Content, core.Content{
						Type:     "thinking",
						Redacted: tp.RedactedData != "",
					})
					thinkingMetaAcc = thinkingMeta{}
					ch <- core.AssistantEvent{Type: core.ProviderEventThinkingStart, ContentIndex: thinkingIdx}
				}
				if tp.Text != "" {
					msg.Content[thinkingIdx].Thinking += tp.Text
					ch <- core.AssistantEvent{
						Type:         core.ProviderEventThinkingDelta,
						ContentIndex: thinkingIdx,
						Delta:        tp.Text,
					}
				}
				if tp.Signature != "" {
					thinkingMetaAcc.Signature = tp.Signature
				}
				if tp.RedactedData != "" {
					thinkingMetaAcc.RedactedData = tp.RedactedData
					msg.Content[thinkingIdx].Redacted = true
				}
				if tp.ModelName != "" {
					thinkingMetaAcc.ModelName = tp.ModelName
				}
				if tp.IsFinal {
					closeThinking()
				}
			}

			if sr.TextPart != nil {
				tp := sr.TextPart
				closeThinking()
				if !emittedAny {
					emittedAny = true
					ch <- core.AssistantEvent{Type: core.ProviderEventStart, Partial: msg}
				}
				if textIdx < 0 && tp.Text != "" {
					textIdx = len(msg.Content)
					msg.Content = append(msg.Content, core.Content{Type: "text"})
					ch <- core.AssistantEvent{Type: core.ProviderEventTextStart, ContentIndex: textIdx}
				}
				if tp.Text != "" {
					msg.Content[textIdx].Text += tp.Text
					ch <- core.AssistantEvent{
						Type:         core.ProviderEventTextDelta,
						ContentIndex: textIdx,
						Delta:        tp.Text,
					}
				}
				if tp.IsFinal {
					closeText()
				}
			}

			if sr.ToolCallPart != nil {
				tc := sr.ToolCallPart
				closeThinking()
				closeText()
				if !emittedAny {
					emittedAny = true
					ch <- core.AssistantEvent{Type: core.ProviderEventStart, Partial: msg}
				}
				key := tc.ToolCallID
				if key == "" && tc.HasToolIndex {
					key = fmt.Sprintf("idx:%d", tc.ToolIndex)
				}
				entry, exists := toolsByID[key]
				if !exists {
					idx := len(msg.Content)
					msg.Content = append(msg.Content, core.Content{
						Type:       "tool_call",
						ToolCallID: tc.ToolCallID,
						ToolName:   tc.ToolName,
					})
					entry = &inFlightTool{contentIdx: idx, id: tc.ToolCallID, name: tc.ToolName}
					toolsByID[key] = entry
					toolOrder = append(toolOrder, entry)
					ch <- core.AssistantEvent{
						Type:         core.ProviderEventToolCallStart,
						ContentIndex: idx,
						ToolCallID:   tc.ToolCallID,
						ToolName:     tc.ToolName,
					}
				}
				if tc.ToolCallID != "" && entry.id == "" {
					entry.id = tc.ToolCallID
					msg.Content[entry.contentIdx].ToolCallID = tc.ToolCallID
				}
				if tc.ToolName != "" && entry.name == "" {
					entry.name = tc.ToolName
					msg.Content[entry.contentIdx].ToolName = tc.ToolName
				}
				if tc.Args != "" {
					entry.args.WriteString(tc.Args)
					ch <- core.AssistantEvent{
						Type:         core.ProviderEventToolCallDelta,
						ContentIndex: entry.contentIdx,
						Delta:        tc.Args,
						ToolCallID:   entry.id,
						ToolName:     entry.name,
					}
				}
				if tc.IsComplete {
					finalizeTool(entry)
				}
			}

			if sr.ExtendedUsage != nil {
				eu := sr.ExtendedUsage
				if msg.Usage == nil {
					msg.Usage = &core.Usage{}
				}
				msg.Usage.Input = int(eu.InputTokens)
				msg.Usage.Output = int(eu.OutputTokens)
				msg.Usage.CacheRead = int(eu.CacheReadTokens)
				msg.Usage.CacheWrite = int(eu.CacheWriteTokens)
				msg.Usage.TotalTokens = msg.Usage.Input + msg.Usage.Output + msg.Usage.CacheRead + msg.Usage.CacheWrite
			} else if sr.Usage != nil && msg.Usage == nil {
				msg.Usage = &core.Usage{
					Input:       int(sr.Usage.PromptTokens),
					Output:      int(sr.Usage.CompletionTokens),
					TotalTokens: int(sr.Usage.TotalTokens),
				}
				if msg.Usage.TotalTokens == 0 {
					msg.Usage.TotalTokens = msg.Usage.Input + msg.Usage.Output
				}
			}

			if sr.LineageTags != nil {
				applyLineageTags(msg, sr.LineageTags.Tags)
			}

		case srvMsg.InvocationEnd != nil:
			if srvMsg.InvocationEnd.Error != nil {
				ie := srvMsg.InvocationEnd.Error
				if ie.Code == 16 { // gRPC/Connect UNAUTHENTICATED
					if !emittedAny && canRetryAuth {
						return true, nil
					}
					return false, &core.ProviderAuthError{Provider: "xai", Status: http.StatusUnauthorized}
				}
				return false, fmt.Errorf("xai unified: invocation error (code %d)", ie.Code)
			}
			// Send finish_run and close client write side cleanly.
			_ = WriteEnvelope(pw, FlagNone, EncodeFinishRunMessage(false, true, 3))
			_ = pw.Close()

			closeThinking()
			closeText()
			for _, t := range toolOrder {
				finalizeTool(t)
			}
			if !emittedAny {
				ch <- core.AssistantEvent{Type: core.ProviderEventStart, Partial: msg}
			}
			if len(toolOrder) > 0 {
				msg.StopReason = "tool_use"
			} else {
				msg.StopReason = "end_turn"
			}
			ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: msg}
			return false, nil
		}
	}

	// Stream ended via EOF or empty EndStream without explicit InvocationEnd.
	closeThinking()
	closeText()
	for _, t := range toolOrder {
		finalizeTool(t)
	}
	if !emittedAny {
		ch <- core.AssistantEvent{Type: core.ProviderEventStart, Partial: msg}
	}
	if len(toolOrder) > 0 {
		msg.StopReason = "tool_use"
	} else {
		msg.StopReason = "end_turn"
	}
	ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: msg}
	return false, nil
}

func applyLineageTags(msg *core.Message, tags []LineageTag) {
	if len(tags) == 0 {
		return
	}
	// Apply the last tag (corresponding to the newly generated assistant message).
	last := tags[len(tags)-1]
	if last.Tag != "" {
		for i := range msg.Content {
			if msg.Content[i].Type == "text" {
				msg.Content[i].TextSignature = last.Tag
				break
			}
		}
	}
	if len(last.ReasoningTags) > 0 {
		rIdx := 0
		for i := range msg.Content {
			if msg.Content[i].Type == "thinking" && rIdx < len(last.ReasoningTags) {
				meta := decodeThinkingMeta(msg.Content[i].ThinkingSignature)
				meta.LineageTag = last.ReasoningTags[rIdx]
				msg.Content[i].ThinkingSignature = encodeThinkingMeta(meta)
				rIdx++
			}
		}
	}
}

func isConnectAuthCode(code string) bool {
	return strings.EqualFold(code, "unauthenticated")
}

func classifyHTTPStatus(status int) error {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return &core.ProviderAuthError{Provider: "xai", Status: status}
	case http.StatusTooManyRequests:
		return &core.QuotaExceededError{Provider: "xai", Message: "API quota exceeded"}
	default:
		if status >= 500 {
			return fmt.Errorf("xai unified: service temporarily unavailable (HTTP %d)", status)
		}
		return fmt.Errorf("xai unified: request failed (HTTP %d)", status)
	}
}

func classifyConnectError(e *ConnectEndStreamError) error {
	switch strings.ToLower(e.Code) {
	case "unauthenticated":
		return &core.ProviderAuthError{Provider: "xai", Status: http.StatusUnauthorized}
	case "permission_denied":
		return &core.ProviderAuthError{Provider: "xai", Status: http.StatusForbidden}
	case "resource_exhausted":
		return &core.QuotaExceededError{Provider: "xai", Message: "API quota exceeded"}
	default:
		return fmt.Errorf("xai unified: %s", e.Code)
	}
}

func classifyStreamError(e *StreamError) error {
	switch e.ErrorType {
	case StreamErrAuthentication:
		return &core.ProviderAuthError{Provider: "xai", Status: http.StatusUnauthorized}
	case StreamErrPermission:
		return &core.ProviderAuthError{Provider: "xai", Status: http.StatusForbidden}
	case StreamErrRateLimit:
		return &core.QuotaExceededError{Provider: "xai", Message: "API quota exceeded"}
	case StreamErrInputTokenLimit:
		return fmt.Errorf("xai unified: input token limit exceeded")
	case StreamErrOutputTokenLimit:
		return fmt.Errorf("xai unified: output token limit exceeded")
	case StreamErrOverloaded:
		return fmt.Errorf("xai unified: service overloaded")
	case StreamErrContentFilter:
		return fmt.Errorf("xai unified: content filtered")
	default:
		if e.Code != "" {
			return fmt.Errorf("xai unified: stream error (%s)", e.Code)
		}
		return fmt.Errorf("xai unified: stream error")
	}
}
