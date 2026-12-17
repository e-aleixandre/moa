package responses

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/jsonutil"
)

// Responses API SSE event types we handle.
const (
	eventOutputItemAdded   = "response.output_item.added"
	eventOutputTextDelta   = "response.output_text.delta"
	eventRefusalDone       = "response.refusal.done"
	eventFuncCallArgsDelta = "response.function_call_arguments.delta"
	eventFuncCallArgsDone  = "response.function_call_arguments.done"
	eventOutputItemDone    = "response.output_item.done"
	eventCompleted         = "response.completed"
	eventIncomplete        = "response.incomplete"
	eventFailed            = "response.failed"
	eventError             = "error"
	// Reasoning summary events (thinking).
	eventReasoningSummaryDelta = "response.reasoning_summary_text.delta"
)

// event is the raw SSE JSON payload from the Responses API.
type event struct {
	Type        string          `json:"type"`
	Item        *item           `json:"item,omitempty"`
	ItemRaw     json.RawMessage `json:"-"` // full JSON of item (set during parsing)
	Delta       string          `json:"delta,omitempty"`
	Refusal     string          `json:"refusal,omitempty"`
	ItemID      string          `json:"item_id,omitempty"`
	OutputIndex int             `json:"output_index"`
	Response    *response       `json:"response,omitempty"`
	// For function_call_arguments.done
	Arguments string `json:"arguments,omitempty"`
	// For error events
	Message string `json:"message,omitempty"`
	Code    string `json:"code,omitempty"`
	// Nested error object, as sent by OpenAI/Codex:
	// {"type":"error","error":{"code":...,"message":...,"type":...}}.
	Error *struct {
		Message string `json:"message"`
		Code    string `json:"code"`
		Type    string `json:"type"`
	} `json:"error,omitempty"`
}

// errorDetail returns the code and message of an error event, preferring the
// nested error object over the flat top-level fields. The nested type is the
// code of last resort.
func (e *event) errorDetail() (code, message string) {
	code, message = e.Code, e.Message
	if n := e.Error; n != nil {
		if strings.TrimSpace(n.Code) != "" {
			code = n.Code
		} else if strings.TrimSpace(code) == "" {
			code = n.Type
		}
		if strings.TrimSpace(n.Message) != "" {
			message = n.Message
		}
	}
	return code, message
}

// response is the response object carried by response.* events. It is a named
// type because tests construct it directly: as an anonymous struct it had to be
// spelled out again field by field, and any change here silently broke them.
type response struct {
	ID     string            `json:"id"`
	Model  string            `json:"model"`
	Status string            `json:"status"`
	Usage  *responseUsage    `json:"usage"`
	Output []json.RawMessage `json:"output"`
	// ServiceTier is nil when the response omits the echo, which requires
	// falling back to the tier requested for this stream.
	ServiceTier *string `json:"service_tier"`
	Error       *struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	} `json:"error"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	// EndTurn mirrors codex's ResponseCompleted.end_turn (Option<bool>): the
	// backend can mark a completed response as "not the end of the turn —
	// resend the conversation as-is to continue". nil means the field was
	// absent (the common case on the current backend). A *bool is required
	// to tell absent (nil) from false.
	EndTurn *bool `json:"end_turn"`
}

// responseUsage is the token accounting of a completed response. InputTokens is
// the total and INCLUDES both the cached and the cache-written tokens, so the
// three buckets have to be split apart before pricing.
type responseUsage struct {
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	TotalTokens        int `json:"total_tokens"`
	InputTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
		// CacheWriteTokens is billed at 1.25x the uncached input rate on
		// GPT-5.6 and later. Absent on models with no cache-write charge
		// (and on xAI), where it stays zero.
		CacheWriteTokens int `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
}

type item struct {
	Type      string        `json:"type"` // "message", "function_call", "tool_search_call", "reasoning"
	ID        string        `json:"id,omitempty"`
	CallID    string        `json:"call_id,omitempty"`
	Name      string        `json:"name,omitempty"`
	Arguments itemArguments `json:"arguments,omitempty"`
	Status    string        `json:"status,omitempty"`
	// Phase is the output-message phase ("commentary"/"final_answer"). OpenAI
	// warns that dropping it when replaying manually causes early stopping.
	Phase   string `json:"phase,omitempty"`
	Content []struct {
		Type    string `json:"type"` // "output_text" | "refusal" | reasoning "text"
		Text    string `json:"text"`
		Refusal string `json:"refusal"`
		// Annotations carry the url_citation of a native web search.
		Annotations []annotation `json:"annotations,omitempty"`
	} `json:"content,omitempty"`
	// Action is what a web_search_call did, read by reportSearchCall. Kept
	// raw so an unexpected shape cannot make the whole event unreadable.
	Action  json.RawMessage `json:"action,omitempty"`
	Summary []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"summary,omitempty"`
}

// itemArguments is an item's arguments as JSON text. A function_call sends
// them as a JSON string; a tool_search_call, as the object itself.
type itemArguments string

func (a *itemArguments) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*a = itemArguments(s)
		return nil
	}
	if string(b) == "null" {
		*a = ""
		return nil
	}
	*a = itemArguments(b)
	return nil
}

// asToolSearchCall turns the model's tool_search_call into the function call
// it stands for: the agent runs it as its tool_search tool. The item has no
// name, and its arguments come whole on done, with no delta events.
func (it *item) asToolSearchCall() {
	if it != nil && it.Type == "tool_search_call" {
		it.Type = "function_call"
		it.Name = core.ToolSearchName
	}
}

// slot tracks one output item of a response, keyed by its output_index. The
// Responses API interleaves events from multiple concurrent output items
// (reasoning, message, function_call), each carrying an output_index; keeping a
// per-index slot — as the reference clients (pi, codex) do — is the only way to
// route deltas and finalizations to the right content block without collapsing
// or duplicating them.
type slot struct {
	kind         string // "message" | "function_call" | "reasoning"
	contentIndex int    // index into message.Content this slot owns

	// function_call
	callID   string
	callName string
	callItem string // "fc_..." output-item id
	argsJSON strings.Builder
	// partial JSON parsing for streaming tool call arguments
	partialParser jsonutil.PartialParser
	lastParseLen  int
	done          bool // materialized already (dedupe args.done vs item.done)

	// message
	msgItemID string
	msgPhase  string
	text      strings.Builder
}

// streamState tracks the evolving message across SSE events.
type streamState struct {
	message           core.Message
	started           bool
	sawRefusal        bool
	toolErr           error // deferred until the response tells us whether calls can run
	sanitizeErrors    bool
	requestedPriority bool
	onWebSource       func(core.WebSource)

	// slots holds the in-flight output items keyed by output_index.
	slots map[int]*slot
}

// getSlot returns the slot for an output index if it matches kind.
func (s *streamState) getSlot(idx int, kind string) *slot {
	sl := s.slots[idx]
	if sl != nil && sl.kind == kind {
		return sl
	}
	return nil
}

// consumeStream parses Responses API SSE and emits normalized AssistantEvents.
func ConsumeStream(ctx context.Context, body io.Reader, ch chan<- core.AssistantEvent, provider, model string) {
	ConsumeStreamWithPriority(ctx, body, ch, provider, model, false)
}

// ConsumeStreamWithPriority parses a Responses stream and records whether the
// request asked for the priority tier when the response omits its tier echo.
func ConsumeStreamWithPriority(ctx context.Context, body io.Reader, ch chan<- core.AssistantEvent, provider, model string, requestedPriority bool) {
	consumeStream(ctx, body, ch, provider, model, false, requestedPriority)
}

// ConsumeStreamSanitized parses a Responses stream without exposing upstream
// error messages. Private compatibility backends can echo request metadata in
// SSE errors, so their adapters use this stricter boundary.
func ConsumeStreamSanitized(ctx context.Context, body io.Reader, ch chan<- core.AssistantEvent, provider, model string) {
	ConsumeStreamSanitizedWithPriority(ctx, body, ch, provider, model, false)
}

// ConsumeStreamSanitizedWithPriority is ConsumeStreamWithPriority without
// exposing upstream error messages.
func ConsumeStreamSanitizedWithPriority(ctx context.Context, body io.Reader, ch chan<- core.AssistantEvent, provider, model string, requestedPriority bool) {
	consumeStream(ctx, body, ch, provider, model, true, requestedPriority)
}

// StreamConfig describes one stream for Consume.
type StreamConfig struct {
	Provider, Model   string
	SanitizeErrors    bool
	RequestedPriority bool
	// WebSearch is the request's native web search, if it asked for one.
	WebSearch *core.NativeWebSearch
}

// Consume is the general form of the ConsumeStream variants.
func Consume(ctx context.Context, body io.Reader, ch chan<- core.AssistantEvent, cfg StreamConfig) {
	var onSource func(core.WebSource)
	if cfg.WebSearch != nil {
		onSource = cfg.WebSearch.OnSource
	}
	consumeStreamWith(ctx, body, ch, cfg.Provider, cfg.Model, cfg.SanitizeErrors, cfg.RequestedPriority, onSource)
}

func consumeStream(ctx context.Context, body io.Reader, ch chan<- core.AssistantEvent, provider, model string, sanitizeErrors, requestedPriority bool) {
	consumeStreamWith(ctx, body, ch, provider, model, sanitizeErrors, requestedPriority, nil)
}

func consumeStreamWith(ctx context.Context, body io.Reader, ch chan<- core.AssistantEvent, provider, model string, sanitizeErrors, requestedPriority bool, onSource func(core.WebSource)) {
	state := &streamState{
		onWebSource: onSource,
		message: core.Message{
			Role:      "assistant",
			Provider:  provider,
			Model:     model,
			Timestamp: time.Now().Unix(),
		},
		slots:             make(map[int]*slot),
		sanitizeErrors:    sanitizeErrors,
		requestedPriority: requestedPriority,
	}
	sentTerminal := false

	defer func() {
		if !sentTerminal {
			err := state.toolErr
			if err == nil {
				err = fmt.Errorf("stream ended without response.completed")
			}
			ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: err}
		}
	}()

	reader := bufio.NewReaderSize(body, 1024*1024)

	for {
		if ctx.Err() != nil {
			ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: ctx.Err()}
			sentTerminal = true
			return
		}

		line, err := readLine(reader)
		if err != nil {
			if err == io.EOF {
				return
			}
			ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: fmt.Errorf("read: %w", err)}
			sentTerminal = true
			return
		}

		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		// Some Responses API events use "event:" lines — we only need "data:" lines.
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := line[6:]
		if data == "[DONE]" {
			return
		}

		var ev event
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			continue
		}
		// For output_item.done events, preserve the raw JSON of the item so we
		// can store it verbatim as ThinkingSignature (avoids losing unknown fields).
		if code, msg := ev.errorDetail(); ev.Type == eventError && strings.TrimSpace(msg) == "" && strings.TrimSpace(code) == "" {
			payload := data
			if len(payload) > 4096 {
				payload = payload[:4096]
			}
			slog.Warn("provider stream error without code or message",
				"provider", provider,
				"payload", payload)
		}
		if ev.Type == eventOutputItemDone {
			var raw struct {
				Item json.RawMessage `json:"item"`
			}
			if json.Unmarshal([]byte(data), &raw) == nil {
				ev.ItemRaw = raw.Item
			}
		}

		ev.Item.asToolSearchCall()
		terminal := processEvent(state, &ev, ch)
		if terminal {
			sentTerminal = true
			return
		}
	}
}

// processEvent handles a single SSE event. Returns true if it emitted a terminal event.
func processEvent(state *streamState, ev *event, ch chan<- core.AssistantEvent) bool {
	switch ev.Type {
	case eventOutputItemAdded:
		if ev.Item == nil {
			return false
		}
		state.ensureStarted(ch)
		switch ev.Item.Type {
		case "function_call":
			if ev.Item.CallID == "" || ev.Item.Name == "" {
				ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: fmt.Errorf("%s: function call missing call_id or name", state.message.Provider)}
				return true
			}
			sl := &slot{
				kind:     "function_call",
				callID:   ev.Item.CallID,
				callName: ev.Item.Name,
				callItem: ev.Item.ID,
			}
			if ev.Item.Arguments != "" {
				sl.argsJSON.WriteString(string(ev.Item.Arguments))
			}
			// Reserve a content block now so the call keeps a stable index even
			// when other output items interleave; arguments are filled on done.
			tc := core.ToolCallContent(sl.callID, sl.callName, nil)
			tc.ToolCallItemID = sl.callItem
			sl.contentIndex = state.appendBlock(tc)
			state.slots[ev.OutputIndex] = sl
			ch <- core.AssistantEvent{
				Type:         core.ProviderEventToolCallStart,
				ContentIndex: sl.contentIndex,
				ToolCallID:   sl.callID,
				ToolName:     sl.callName,
			}
		case "message":
			sl := &slot{kind: "message", msgItemID: ev.Item.ID, msgPhase: ev.Item.Phase}
			sl.contentIndex = state.appendBlock(core.TextContent(""))
			state.slots[ev.OutputIndex] = sl
		case "reasoning":
			sl := &slot{kind: "reasoning"}
			sl.contentIndex = state.appendBlock(core.Content{Type: "thinking"})
			state.slots[ev.OutputIndex] = sl
		}

	case eventOutputTextDelta:
		state.ensureStarted(ch)
		if ev.Delta == "" {
			return false
		}
		sl := state.getSlot(ev.OutputIndex, "message")
		if sl != nil {
			sl.text.WriteString(ev.Delta)
		} else {
			// Fallback: a text delta without a preceding message item.
			state.message.Content = appendOrUpdateText(state.message.Content, ev.Delta)
		}
		ch <- core.AssistantEvent{Type: core.ProviderEventTextDelta, Delta: ev.Delta}

	case eventRefusalDone:
		// Some streams send the final refusal part but no message.done.
		// An authoritative item, if it follows, replaces the accumulated text.
		state.ensureStarted(ch)
		state.sawRefusal = true
		sl := state.getSlot(ev.OutputIndex, "message")
		if sl == nil {
			sl = &slot{kind: "message", msgItemID: ev.ItemID, contentIndex: state.appendBlock(core.TextContent(""))}
			state.slots[ev.OutputIndex] = sl
		}
		sl.text.WriteString(ev.Refusal)

	case eventReasoningSummaryDelta:
		if ev.Delta != "" {
			ch <- core.AssistantEvent{Type: core.ProviderEventThinkingDelta, Delta: ev.Delta}
		}

	case eventFuncCallArgsDelta:
		sl := state.getSlot(ev.OutputIndex, "function_call")
		if sl == nil || ev.Delta == "" {
			return false
		}
		sl.argsJSON.WriteString(ev.Delta)
		evt := core.AssistantEvent{
			Type:         core.ProviderEventToolCallDelta,
			ContentIndex: sl.contentIndex,
			Delta:        ev.Delta,
			ToolCallID:   sl.callID,
			ToolName:     sl.callName,
		}
		// Throttled partial parse: only every 200 bytes to cap CPU cost.
		accumulated := sl.argsJSON.String()
		if len(accumulated)-sl.lastParseLen >= 200 {
			if parsed := sl.partialParser.Parse(accumulated); parsed != nil {
				evt.PartialArgs = parsed
			}
			sl.lastParseLen = len(accumulated)
		}
		ch <- evt

	case eventFuncCallArgsDone:
		sl := state.getSlot(ev.OutputIndex, "function_call")
		if sl == nil {
			return false
		}
		state.finalizeToolCall(sl, ev.Arguments, ch)

	case eventOutputItemDone:
		if ev.Item == nil {
			return false
		}
		switch ev.Item.Type {
		case "web_search_call":
			state.reportSearchCall(ev.Item)
		case "message":
			state.reportCitations(ev.Item)
			state.finishMessage(ev.OutputIndex, ev.Item, false, ch)
		case "function_call":
			// A done item is authoritative too: accepting an incomplete done item
			// can otherwise end a call that was only partially described on added.
			if ev.Item.CallID == "" || ev.Item.Name == "" {
				ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: fmt.Errorf("%s: function call missing call_id or name", state.message.Provider)}
				return true
			}
			sl := state.getSlot(ev.OutputIndex, "function_call")
			if ev.Item.Status == "incomplete" {
				// Even syntactically valid arguments are not safe to run here.
				state.toolErr = fmt.Errorf("%s: incomplete function call for %q", state.message.Provider, ev.Item.Name)
			} else if sl != nil && !sl.done {
				// The authoritative item can arrive without arguments.done.
				sl.callID, sl.callName = ev.Item.CallID, ev.Item.Name
				if ev.Item.ID != "" {
					sl.callItem = ev.Item.ID
				}
				state.finalizeToolCall(sl, string(ev.Item.Arguments), ch)
			}
			delete(state.slots, ev.OutputIndex)
		case "reasoning":
			sl := state.getSlot(ev.OutputIndex, "reasoning")
			// Store the raw item JSON as ThinkingSignature so it can be sent
			// back verbatim in future requests (preserves encrypted_content,
			// summary[].type, and any other fields the API requires).
			signature := string(ev.ItemRaw)
			if signature == "" {
				// Fallback: re-marshal the parsed item (lossy but better than nothing).
				if raw, err := json.Marshal(ev.Item); err == nil {
					signature = string(raw)
				}
			}
			// Prefer the summary; fall back to reasoning content text for the
			// human-visible thinking (matches pi: summary || content).
			var thinkingText string
			for _, s := range ev.Item.Summary {
				if thinkingText != "" {
					thinkingText += "\n\n"
				}
				thinkingText += s.Text
			}
			if thinkingText == "" {
				for _, c := range ev.Item.Content {
					if c.Text == "" {
						continue
					}
					if thinkingText != "" {
						thinkingText += "\n\n"
					}
					thinkingText += c.Text
				}
			}
			if sl != nil {
				state.message.Content[sl.contentIndex].Thinking = thinkingText
				state.message.Content[sl.contentIndex].ThinkingSignature = signature
			} else {
				state.message.Content = append(state.message.Content, core.Content{
					Type: "thinking", Thinking: thinkingText, ThinkingSignature: signature,
				})
			}
			delete(state.slots, ev.OutputIndex)
		}

	case eventCompleted:
		return state.finalize(ev, ch)

	case eventIncomplete:
		// Distinct terminal event (the canonical form; some backends send it
		// instead of response.completed with status "incomplete"). Handle it
		// identically so the agent receives the persisted max_tokens result.
		return state.finalize(ev, ch)

	case eventFailed:
		errMsg := "response failed"
		if !state.sanitizeErrors && ev.Response != nil && ev.Response.Error != nil {
			errMsg = ev.Response.Error.Message
		}
		ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: fmt.Errorf("%s: %s", state.message.Provider, errMsg)}
		return true

	case eventError:
		errMsg := "stream error"
		if !state.sanitizeErrors {
			code, msg := ev.errorDetail()
			switch {
			case ev.Error != nil && code != "" && msg != "":
				errMsg = code + ": " + msg
			case msg != "":
				errMsg = msg
			case code != "":
				errMsg = code
			default:
				errMsg = "unknown error"
			}
		}
		ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: fmt.Errorf("%s: %s", state.message.Provider, errMsg)}
		return true
	}

	return false
}

// appendBlock appends a content block and returns its index.
func (s *streamState) appendBlock(c core.Content) int {
	s.message.Content = append(s.message.Content, c)
	return len(s.message.Content) - 1
}

// ensureStarted emits the ProviderEventStart exactly once.
func (s *streamState) ensureStarted(ch chan<- core.AssistantEvent) {
	if s.started {
		return
	}
	s.started = true
	partial := s.message
	ch <- core.AssistantEvent{Type: core.ProviderEventStart, Partial: &partial}
}

// finishMessage reconciles the streamed text with the authoritative item.
// The terminal output array is only a fallback for missing refusal events;
// it must not replay text or tool calls that were already streamed.
func (s *streamState) finishMessage(index int, it *item, fallback bool, ch chan<- core.AssistantEvent) {
	var text string
	var refused bool
	for _, c := range it.Content {
		switch c.Type {
		case "output_text":
			text += c.Text
		case "refusal":
			refused = true
			text += c.Refusal
		}
	}
	sl := s.getSlot(index, "message")
	if !refused && (fallback || sl == nil) {
		return
	}
	if refused {
		s.sawRefusal = true
	}
	if sl == nil {
		s.ensureStarted(ch)
		sl = &slot{contentIndex: s.appendBlock(core.TextContent(""))}
	}
	if text == "" {
		text = sl.text.String()
	}
	// Keep the item id and phase for replay: dropping phase can make
	// OpenAI stop early on later turns.
	id, phase := it.ID, it.Phase
	if id == "" {
		id = sl.msgItemID
	}
	if phase == "" {
		phase = sl.msgPhase
	}
	blk := &s.message.Content[sl.contentIndex]
	blk.Text = text
	blk.TextSignature = encodeTextSignature(id, phase)
	delete(s.slots, index)
}

// finalizeToolCall fills a slot's reserved tool_call block with parsed arguments
// and emits ToolCallEnd once, marking the slot done so the same call is not
// finalized twice (args.done then item.done).
func (s *streamState) finalizeToolCall(sl *slot, argsStr string, ch chan<- core.AssistantEvent) {
	if sl.done {
		return
	}
	if argsStr == "" {
		argsStr = sl.argsJSON.String()
	}
	var args map[string]any
	if argsStr == "" || json.Unmarshal([]byte(argsStr), &args) != nil || args == nil {
		// arguments.done has no status: a later refusal or token cutoff
		// can explain truncated JSON. Keep the reserved call for the loop.
		s.toolErr = fmt.Errorf("%s: malformed function call arguments for %q", s.message.Provider, sl.callName)
		return
	}
	blk := &s.message.Content[sl.contentIndex]
	blk.ToolCallID = sl.callID
	blk.ToolName = sl.callName
	blk.ToolCallItemID = sl.callItem
	blk.Arguments = args
	sl.done = true
	ch <- core.AssistantEvent{
		Type: core.ProviderEventToolCallEnd, ContentIndex: sl.contentIndex,
		ToolCallID: sl.callID, ToolName: sl.callName,
	}
}

// finalize handles response.completed or response.incomplete. Precedence:
// (1) incomplete → max_tokens, completed with explicit refusal → refusal;
// (2) tool calls → tool_use;
// (3) end_turn:false → "continue" (the backend wants the conversation resent
// as-is to keep going — codex turn.rs:2298); (4) no substantive content and no
// continue signal → typed EmptyResponseError (the loop re-samples once before
// surfacing it); (5) normal Done.
func (s *streamState) finalize(ev *event, ch chan<- core.AssistantEvent) bool {
	if ev.Response != nil && !s.sawRefusal {
		for index, raw := range ev.Response.Output {
			var it item
			if json.Unmarshal(raw, &it) == nil && it.Type == "message" {
				s.finishMessage(index, &it, true, ch)
			}
		}
	}
	// A completed response does not always include output_item.done. Materialize
	// any open message slots before the final message crosses the goroutine
	// boundary or is inspected for substantive content.
	for _, sl := range s.slots {
		if sl.kind == "message" {
			s.message.Content[sl.contentIndex].Text = sl.text.String()
		}
	}

	var endTurn *bool
	if ev.Response != nil {
		endTurn = ev.Response.EndTurn
		s.message.StopReason = mapStatus(ev.Response.Status)
		if ev.Response.Status == "completed" && s.sawRefusal {
			s.message.StopReason = "refusal"
		}
		if ev.Response.Usage != nil {
			u := ev.Response.Usage
			// Responses API input_tokens INCLUDES both cached and
			// cache-written tokens; the cost model bills each as its own
			// bucket. Cache reads are ~10x cheaper and writes cost 1.25x the
			// uncached rate on GPT-5.6 and later, so split all three out.
			// Without the read split the whole prompt is billed at full input
			// price — up to ~10x the real cost on cache-heavy runs, tripping
			// max_budget early; without the write split, every written token
			// is undercharged by 25%.
			cached, written := 0, 0
			if u.InputTokensDetails != nil {
				cached = u.InputTokensDetails.CachedTokens
				written = u.InputTokensDetails.CacheWriteTokens
			}
			// Clamp so a provider inconsistency cannot make the ordinary
			// bucket negative and refund tokens that were actually billed.
			if written > u.InputTokens-cached {
				written = u.InputTokens - cached
			}
			if written < 0 {
				written = 0
			}
			nonCached := u.InputTokens - cached - written
			if nonCached < 0 {
				nonCached = 0
			}
			s.message.Usage = &core.Usage{
				Input:       nonCached,
				Output:      u.OutputTokens,
				CacheRead:   cached,
				CacheWrite:  written,
				TotalTokens: u.TotalTokens,
				Fast:        s.requestedPriority,
			}
			if ev.Response.ServiceTier != nil {
				s.message.Usage.Fast = *ev.Response.ServiceTier == "priority"
			}
		}
		// Response.Model is the actual model used (e.g. "gpt-5.5"); Response.ID
		// is "resp_..." and would poison per-model cost attribution/ResolveModel.
		// Canonicalize it: xAI names the same model "grok-4.6-build" on the
		// subscription backend and "grok-4.6" on the API one, and storing the
		// backend's spelling makes an identical model look like two.
		if ev.Response.Model != "" {
			s.message.Model = core.CanonicalModelID(ev.Response.Model)
		}

		// (1) Neither a truncated response nor a refusal should execute
		// pending tools. Let the agent close those calls and decide whether
		// to retry (max_tokens only), even if the refusal text is empty.
		if s.message.StopReason == "max_tokens" || s.message.StopReason == "refusal" {
			s.ensureStarted(ch)
			final := s.message
			ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: &final}
			return true
		}
	}

	if s.toolErr != nil {
		ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: s.toolErr}
		return true
	}

	// (2) Any tool call → tool_use. This wins over end_turn: the loop must run
	// the tools and reply with their results (which is itself the continuation),
	// so it must NOT short-circuit to a bare "continue" that skips execution.
	hasToolCall := false
	for _, c := range s.message.Content {
		if c.Type == "tool_call" {
			s.message.StopReason = "tool_use"
			hasToolCall = true
			break
		}
	}

	// (3) end_turn == false (backend explicitly says "not done"): mark the turn
	// as a continuation so the loop resends the conversation as-is and lets the
	// model keep going, whether or not this response carried text. Skips the
	// empty guard below — an empty/reasoning-only response with end_turn:false
	// is a legitimate mid-turn pause, not a stall. (On the current backend
	// end_turn is usually absent, so this rarely fires; it's the correct,
	// forward-compatible behavior and mirrors codex.)
	if !hasToolCall && endTurn != nil && !*endTurn {
		s.message.StopReason = "continue"
		s.ensureStarted(ch) // guarantee Start/End bracketing even with no items
		final := s.message
		ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: &final}
		return true
	}

	// (4) A "completed" response with no substantive content (no text and no
	// tool call; reasoning-only counts as empty) and no continue signal is the
	// empty/stalled turn. Surface it as a TYPED error so the loop can re-sample
	// once (a transient empty turn during polling self-corrects) before ending
	// the run — instead of dying in silence or failing on the first occurrence.
	if !hasSubstantiveContent(s.message.Content) {
		ch <- core.AssistantEvent{
			Type:  core.ProviderEventError,
			Error: &core.EmptyResponseError{Provider: s.message.Provider, Usage: s.message.Usage},
		}
		return true
	}

	// (5) Normal end of turn.
	final := s.message
	ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: &final}
	return true
}

func mapStatus(status string) string {
	switch status {
	case "completed":
		return "end_turn"
	case "cancelled":
		return "cancelled"
	case "failed":
		return "error"
	case "incomplete":
		return "max_tokens"
	default:
		return status
	}
}

// hasSubstantiveContent reports whether an assistant message contains anything
// the agent can act on or show: a non-blank text block or a tool call. A message
// with only empty/whitespace text or only reasoning is NOT substantive — that is
// the empty/stalled turn we must not treat as a legitimate completion.
func hasSubstantiveContent(blocks []core.Content) bool {
	for _, c := range blocks {
		switch c.Type {
		case "text":
			if strings.TrimSpace(c.Text) != "" {
				return true
			}
		case "tool_call":
			return true
		}
	}
	return false
}

// appendOrUpdateText appends text to the last text content block, or creates one.
func appendOrUpdateText(blocks []core.Content, text string) []core.Content {
	for i := len(blocks) - 1; i >= 0; i-- {
		if blocks[i].Type == "text" {
			blocks[i].Text += text
			return blocks
		}
	}
	return append(blocks, core.TextContent(text))
}

// encodeTextSignature packs an output-message item id and phase into a compact
// JSON blob stored on the text block's TextSignature. Returns "" when there is
// nothing worth round-tripping (mirrors pi's encodeTextSignatureV1).
func encodeTextSignature(id, phase string) string {
	if id == "" && phase == "" {
		return ""
	}
	sig := textSignatureV1{V: 1, ID: id}
	if phase == "commentary" || phase == "final_answer" {
		sig.Phase = phase
	}
	raw, err := json.Marshal(sig)
	if err != nil {
		return ""
	}
	return string(raw)
}

// textSignatureV1 is the JSON shape stored in core.Content.TextSignature for
// OpenAI Responses message items.
type textSignatureV1 struct {
	V     int    `json:"v"`
	ID    string `json:"id,omitempty"`
	Phase string `json:"phase,omitempty"`
}

// parseTextSignature decodes a TextSignature blob back into id/phase. Tolerates
// empty/legacy values.
func ParseTextSignature(sig string) (id, phase string) {
	if sig == "" {
		return "", ""
	}
	if strings.HasPrefix(sig, "{") {
		var v textSignatureV1
		if json.Unmarshal([]byte(sig), &v) == nil && v.V == 1 {
			// Only echo back a phase OpenAI accepts; a corrupt/foreign phase
			// would make the replayed request invalid.
			if v.Phase != "commentary" && v.Phase != "final_answer" {
				return v.ID, ""
			}
			return v.ID, v.Phase
		}
		return "", ""
	}
	// Legacy: bare id string.
	return sig, ""
}

// readLine reads a single line handling long lines.
func readLine(r *bufio.Reader) (string, error) {
	var sb strings.Builder
	for {
		segment, isPrefix, err := r.ReadLine()
		if err != nil {
			return "", err
		}
		sb.Write(segment)
		if !isPrefix {
			return sb.String(), nil
		}
	}
}

// annotation is one output_text annotation; only url_citation is read.
type annotation struct {
	Type       string `json:"type"`
	URL        string `json:"url"`
	Title      string `json:"title"`
	StartIndex int    `json:"start_index"`
}

// reportSearchCall passes the sources a web_search_call consulted.
func (s *streamState) reportSearchCall(it *item) {
	if s.onWebSource == nil || len(it.Action) == 0 {
		return
	}
	var action struct {
		Sources []struct {
			URL   string `json:"url"`
			Title string `json:"title"`
		} `json:"sources"`
	}
	if json.Unmarshal(it.Action, &action) != nil {
		return
	}
	for _, src := range action.Sources {
		if src.URL != "" {
			s.onWebSource(core.WebSource{Title: src.Title, URL: src.URL})
		}
	}
}

// reportCitations passes each url_citation of a message, with the line of
// the answer it supports as the snippet.
func (s *streamState) reportCitations(it *item) {
	if s.onWebSource == nil {
		return
	}
	for _, c := range it.Content {
		text := []rune(c.Text)
		for _, a := range c.Annotations {
			if a.Type != "url_citation" || a.URL == "" {
				continue
			}
			s.onWebSource(core.WebSource{Title: a.Title, URL: a.URL, Snippet: citedLine(text, a.StartIndex)})
		}
	}
}

// citedLine is the line of text holding the citation that starts at at
// (a character index), with markdown links reduced to their labels.
func citedLine(text []rune, at int) string {
	if at < 0 || at > len(text) {
		return ""
	}
	start, end := at, at
	for start > 0 && text[start-1] != '\n' {
		start--
	}
	for end < len(text) && text[end] != '\n' {
		end++
	}
	line := inlineCitation.ReplaceAllString(string(text[start:end]), "")
	line = markdownLink.ReplaceAllString(line, "$1")
	return strings.TrimLeft(strings.TrimSpace(line), "-*• ")
}

var (
	// inlineCitation is a " ([label](url))" citation, which the snippet drops.
	inlineCitation = regexp.MustCompile(`\s*\(\[[^\]]*\]\([^)]*\)\)`)
	// markdownLink is any other [label](url), which keeps its label.
	markdownLink = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
)
