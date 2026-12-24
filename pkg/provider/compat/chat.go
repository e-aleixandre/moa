package compat

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/provider/responses"
)

// buildChatBody encodes a streaming Chat Completions request. Thinking blocks
// are not replayed: the format has no portable slot for them.
func buildChatBody(req core.Request) ([]byte, error) {
	msgs := make([]map[string]any, 0, len(req.Messages)+1)
	if req.System != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": req.System})
	}
	var pendingImages []core.Content // tool messages are text-only; images follow the run
	flush := func() {
		if len(pendingImages) == 0 {
			return
		}
		parts := []map[string]any{{"type": "text", "text": "Images returned by the tool results above:"}}
		for _, b := range pendingImages {
			parts = append(parts, imageURLPart(b))
		}
		msgs = append(msgs, map[string]any{"role": "user", "content": parts})
		pendingImages = nil
	}
	for _, m := range core.DropUnansweredToolCalls(req.Messages) {
		if m.Role != "tool_result" {
			flush()
		}
		switch m.Role {
		case "user":
			msgs = append(msgs, map[string]any{"role": "user", "content": userContent(m.Content)})
		case "assistant":
			if msg := assistantMessage(m); msg != nil {
				msgs = append(msgs, msg)
			}
		case "tool_result":
			text := textOf(m.Content)
			for _, b := range m.Content {
				if b.Type == "image" {
					pendingImages = append(pendingImages, b)
				}
			}
			msgs = append(msgs, map[string]any{"role": "tool", "tool_call_id": m.ToolCallID, "content": text})
		}
	}
	flush()

	body := map[string]any{
		"model":          req.Model.ID,
		"messages":       msgs,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
	if req.Model.MaxOutput > 0 || req.Options.MaxTokens != nil {
		limit := core.ResolveMaxOutputTokens(req.Model, req.Options.MaxTokens)
		req.Options.AppliedCap.Report(limit)
		body["max_tokens"] = limit
	}
	if req.Options.Temperature != nil {
		body["temperature"] = *req.Options.Temperature
	}
	if effort := reasoningEffort(req); effort != "" {
		body["reasoning_effort"] = effort
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			params := t.Parameters
			if len(params) == 0 {
				params = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{
				"name": t.Name, "description": t.Description, "parameters": params,
			}})
		}
		body["tools"] = tools
		body["tool_choice"] = "auto"
	}
	return json.Marshal(body)
}

// reasoningEffort is empty unless the model declares thinking levels: an
// external model has none by default, and an unknown level must not reach a
// server that may reject the field.
func reasoningEffort(req core.Request) string {
	allowed := core.ReasoningEffortsForModel(req.Model)
	if len(allowed) == 0 {
		return ""
	}
	return responses.MapReasoningEffort(req.Options.ThinkingLevel, allowed)
}

func textOf(blocks []core.Content) string {
	var sb strings.Builder
	for _, b := range blocks {
		if b.Type == "text" {
			sb.WriteString(b.Text)
		}
	}
	return sb.String()
}

func imageURLPart(b core.Content) map[string]any {
	return map[string]any{"type": "image_url", "image_url": map[string]any{
		"url": "data:" + core.CorrectImageMime(b.Data, b.MimeType) + ";base64," + b.Data,
	}}
}

// userContent is a plain string unless the message carries an image.
func userContent(blocks []core.Content) any {
	var parts []map[string]any
	hasImage := false
	for _, b := range blocks {
		switch b.Type {
		case "text":
			parts = append(parts, map[string]any{"type": "text", "text": b.Text})
		case "image":
			hasImage = true
			parts = append(parts, imageURLPart(b))
		case "document":
			name := b.Filename
			if name == "" {
				name = "document"
			}
			parts = append(parts, map[string]any{"type": "text", "text": "[Attached document \"" + name + "\" not sent: the current provider does not support native documents.]"})
		}
	}
	if !hasImage {
		var sb strings.Builder
		for _, p := range parts {
			sb.WriteString(p["text"].(string))
		}
		return sb.String()
	}
	return parts
}

func assistantMessage(m core.Message) map[string]any {
	text := textOf(m.Content)
	var calls []map[string]any
	for _, b := range m.Content {
		if b.Type != "tool_call" {
			continue
		}
		args, _ := json.Marshal(b.Arguments)
		if b.Arguments == nil {
			args = []byte("{}")
		}
		calls = append(calls, map[string]any{"id": b.ToolCallID, "type": "function",
			"function": map[string]any{"name": b.ToolName, "arguments": string(args)}})
	}
	if text == "" && len(calls) == 0 {
		return nil
	}
	msg := map[string]any{"role": "assistant"}
	if text != "" {
		msg["content"] = text
	} else {
		msg["content"] = nil
	}
	if len(calls) > 0 {
		msg["tool_calls"] = calls
	}
	return msg
}

type chatChunk struct {
	Model   string `json:"model"`
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
			ToolCalls        []struct {
				Index    *int   `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens        int `json:"prompt_tokens"`
		CompletionTokens    int `json:"completion_tokens"`
		TotalTokens         int `json:"total_tokens"`
		PromptTokensDetails *struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type chatCall struct {
	block    int
	id, name string
	args     strings.Builder
	started  bool
}

// consumeChat reads a Chat Completions SSE stream and emits normalized events.
// Exactly one terminal event is sent.
func consumeChat(ctx context.Context, body io.Reader, ch chan<- core.AssistantEvent, provider, model, secret string) {
	msg := core.Message{Role: "assistant", Provider: provider, Model: model, Timestamp: time.Now().Unix()}
	var (
		started   bool
		text      strings.Builder
		finish    string
		textBlock = -1
		calls     = map[int]*chatCall{}
	)
	start := func() {
		if !started {
			started = true
			partial := msg
			ch <- core.AssistantEvent{Type: core.ProviderEventStart, Partial: &partial}
		}
	}
	fail := func(err error) {
		ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: err}
	}

	reader := bufio.NewScanner(body)
	reader.Buffer(nil, 16<<20)
	for reader.Scan() {
		if ctx.Err() != nil {
			fail(ctx.Err())
			return
		}
		line := reader.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(line[5:])
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			break
		}
		var c chatChunk
		if json.Unmarshal([]byte(data), &c) != nil {
			fail(fmt.Errorf("%s: malformed stream chunk", provider))
			return
		}
		if c.Error != nil {
			fail(fmt.Errorf("%s: %s", provider, redact(strings.TrimSpace(c.Error.Message), secret)))
			return
		}
		if c.Model != "" && c.Model != msg.Model {
			msg.Model = core.CanonicalModelID(c.Model)
		}
		if u := c.Usage; u != nil {
			cached := 0
			if u.PromptTokensDetails != nil {
				cached = u.PromptTokensDetails.CachedTokens
			}
			if cached > u.PromptTokens {
				cached = u.PromptTokens
			}
			total := u.TotalTokens
			if total == 0 {
				total = u.PromptTokens + u.CompletionTokens
			}
			msg.Usage = &core.Usage{Input: u.PromptTokens - cached, Output: u.CompletionTokens, CacheRead: cached, TotalTokens: total}
		}
		for _, choice := range c.Choices {
			d := choice.Delta
			if r := d.ReasoningContent + d.Reasoning; r != "" {
				start()
				ch <- core.AssistantEvent{Type: core.ProviderEventThinkingDelta, Delta: r}
			}
			if d.Content != "" {
				start()
				if textBlock < 0 {
					msg.Content = append(msg.Content, core.TextContent(""))
					textBlock = len(msg.Content) - 1
				}
				text.WriteString(d.Content)
				ch <- core.AssistantEvent{Type: core.ProviderEventTextDelta, ContentIndex: textBlock, Delta: d.Content}
			}
			for pos, tc := range d.ToolCalls {
				index := pos
				if tc.Index != nil {
					index = *tc.Index
				}
				start()
				call := calls[index]
				if call == nil {
					call = &chatCall{id: fmt.Sprintf("call_%d", index)}
					calls[index] = call
				}
				if tc.ID != "" {
					if call.started && call.id != tc.ID {
						fail(fmt.Errorf("%s: conflicting tool call ids", provider))
						return
					}
					call.id = tc.ID
				}
				if tc.Function.Name != "" {
					call.name = tc.Function.Name
				}
				call.args.WriteString(tc.Function.Arguments)
				if !call.started && call.name != "" {
					call.started = true
					msg.Content = append(msg.Content, core.ToolCallContent(call.id, call.name, nil))
					call.block = len(msg.Content) - 1
					ch <- core.AssistantEvent{Type: core.ProviderEventToolCallStart, ContentIndex: call.block, ToolCallID: call.id, ToolName: call.name}
				}
			}
			if choice.FinishReason != nil && *choice.FinishReason != "" {
				finish = *choice.FinishReason
			}
		}
	}
	if err := reader.Err(); err != nil {
		fail(fmt.Errorf("read: %w", err))
		return
	}
	if finish == "" {
		fail(fmt.Errorf("%s: stream ended without finish_reason", provider))
		return
	}
	start()

	if textBlock >= 0 {
		msg.Content[textBlock].Text = text.String()
	}
	idx := make([]int, 0, len(calls))
	for i := range calls {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		call := calls[i]
		if !call.started {
			fail(fmt.Errorf("%s: tool call without a name", provider))
			return
		}
		args := map[string]any{}
		if s := strings.TrimSpace(call.args.String()); s != "" && (json.Unmarshal([]byte(s), &args) != nil || args == nil) {
			if finish == "length" {
				break // truncated by the cap; reported as max_tokens below
			}
			fail(fmt.Errorf("%s: malformed function call arguments for %q", provider, call.name))
			return
		}
		msg.Content[call.block].Arguments = args
		ch <- core.AssistantEvent{Type: core.ProviderEventToolCallEnd, ContentIndex: call.block, ToolCallID: call.id, ToolName: call.name}
	}

	switch finish {
	case "length":
		msg.StopReason = "max_tokens"
		// A truncated call is unusable; drop the ones never closed.
		kept := msg.Content[:0]
		for _, b := range msg.Content {
			if b.Type != "tool_call" || b.Arguments != nil {
				kept = append(kept, b)
			}
		}
		msg.Content = kept
	case "content_filter":
		msg.StopReason = "refusal"
	default:
		msg.StopReason = "end_turn"
		for _, b := range msg.Content {
			if b.Type == "tool_call" {
				msg.StopReason = "tool_use"
				break
			}
		}
	}
	if msg.StopReason == "end_turn" && strings.TrimSpace(textOf(msg.Content)) == "" {
		fail(&core.EmptyResponseError{Provider: provider, Usage: msg.Usage})
		return
	}
	final := msg
	ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: &final}
}
