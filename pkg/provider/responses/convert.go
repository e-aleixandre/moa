// Package responses implements the provider-neutral Responses API wire codec.
package responses

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/e-aleixandre/moa/pkg/core"
)

// responsesRequest is the JSON body for POST /v1/responses (or /codex/responses).
type responsesRequest struct {
	Model             string           `json:"model"`
	Input             []map[string]any `json:"input"`
	Instructions      string           `json:"instructions,omitempty"`
	Tools             []map[string]any `json:"tools,omitempty"`
	Stream            bool             `json:"stream"`
	Store             bool             `json:"store"`
	MaxTokens         *int             `json:"max_output_tokens,omitempty"`
	Temperature       *float64         `json:"temperature,omitempty"`
	Reasoning         *reasoning       `json:"reasoning,omitempty"`
	ToolChoice        string           `json:"tool_choice,omitempty"`
	Include           []string         `json:"include,omitempty"`
	ParallelToolCalls bool             `json:"parallel_tool_calls,omitempty"`
	// PromptCacheKey groups requests that share a prefix so they reach the
	// same cache. Omitted when empty: an empty string would lump every
	// unidentified request into one routing group.
	PromptCacheKey string `json:"prompt_cache_key,omitempty"`
	// PromptCacheOptions selects implicit vs explicit-only caching on GPT-5.6+.
	// Omitted on earlier models and on xAI, which reject the field.
	PromptCacheOptions *promptCacheOptions `json:"prompt_cache_options,omitempty"`
	// ServiceTier buys latency at a premium. The wire value is "priority" on
	// both transports: "fast" is the name the UIs give it, and the API
	// rejects it as an unknown tier.
	ServiceTier string `json:"service_tier,omitempty"`
	// AccessPrograms asks for an access program (Daybreak). Omitted for a
	// standard request and on transports that do not support it.
	AccessPrograms *accessPrograms `json:"access_programs,omitempty"`
}

type accessPrograms struct {
	Cyber string `json:"cyber"`
}

type promptCacheOptions struct {
	Mode string `json:"mode,omitempty"`
}

type reasoning struct {
	Effort  string `json:"effort"`
	Summary string `json:"summary,omitempty"`
}

// Dialect describes the validated Responses API capabilities of a transport.
// It intentionally contains protocol features only; URLs, credentials and retry
// policies stay in the owning provider.
type Dialect struct {
	Provider                         string
	Model                            string
	SupportsDocuments                bool
	SupportsMaxOutputTokens          bool
	SupportsParallelToolCalls        bool
	SupportsPromptCacheKey           bool
	SupportsExplicitCacheBreakpoints bool
	SupportsServiceTier              bool
	// SupportsAccessPrograms gates access_programs: only the ChatGPT plan
	// transport is known to honour it.
	SupportsAccessPrograms bool
	// SupportsToolSearch lets deferred tools load on demand through the
	// native client-executed tool_search. Verified only on the ChatGPT plan
	// transport (/codex/responses).
	SupportsToolSearch bool
	// SupportsWebSearch lets a request ask for the native web_search tool
	// (core.StreamOptions.WebSearch). WebSearchSources also asks for the
	// list of pages each search consulted.
	SupportsWebSearch       bool
	WebSearchSources        bool
	AllowedReasoningEfforts []string
}

// BuildRequestBody encodes a stateless streaming Responses API request.
func BuildRequestBody(req core.Request, dialect Dialect) ([]byte, error) {
	r := responsesRequest{
		Model:             req.Model.ID,
		Stream:            true,
		Store:             false,
		Instructions:      req.System,
		Include:           []string{"reasoning.encrypted_content"},
		ParallelToolCalls: dialect.SupportsParallelToolCalls,
	}

	program := ""
	if dialect.SupportsAccessPrograms {
		program = req.Options.AccessProgram
	}
	if program != "" {
		r.AccessPrograms = &accessPrograms{Cyber: program}
	}

	search := newToolSearch(req, dialect)
	r.Input = convertMessagesWith(req.Messages, dialect, program, search)

	if dialect.SupportsExplicitCacheBreakpoints {
		// GPT-5.6+ places a single implicit breakpoint at the latest user/tool
		// message. A mismatch anywhere in the prefix then misses tools,
		// instructions and history together. Explicit breakpoints keep those
		// stable prefixes readable; implicit mode is kept so the latest
		// message still writes. Top-level `instructions` cannot carry a
		// breakpoint, so the system prompt moves into a developer input item.
		//
		// Markers are cheap to declare: OpenAI considers up to 50 of them for
		// reads. Only four writes are created per request (implicit uses one),
		// so extra markers do not each incur a cache-write charge. Marking
		// every user/tool boundary is what the caching guide recommends for
		// multi-turn agents, so a later mismatch still hits the longest
		// surviving prefix.
		r.PromptCacheOptions = &promptCacheOptions{Mode: "implicit"}
		if r.Instructions != "" {
			r.Input = prependDeveloperInstructions(r.Input, r.Instructions)
			r.Instructions = ""
		}
	}

	if len(req.Tools) > 0 {
		r.Tools = convertToolSpecs(req.Tools, search)
		r.ToolChoice = "auto"
	}
	if req.Options.WebSearch != nil && dialect.SupportsWebSearch {
		// Live search: the cached index ("external_web_access": false)
		// answers with stale pages.
		r.Tools = append(r.Tools, map[string]any{"type": "web_search"})
		r.ToolChoice = "auto"
		if dialect.WebSearchSources {
			r.Include = append(r.Include, "web_search_call.action.sources")
		}
	}

	// The public Responses API (/v1/responses) accepts max_output_tokens; the
	// ChatGPT OAuth backend (/codex/responses) rejects it with HTTP 400
	// ("Unsupported parameter: max_output_tokens"). Only send the cap where it's
	// supported.
	if dialect.SupportsMaxOutputTokens {
		maxTokens := core.ResolveMaxOutputTokens(req.Model, req.Options.MaxTokens)
		r.MaxTokens = &maxTokens
	}
	if r.MaxTokens != nil {
		req.Options.AppliedCap.Report(*r.MaxTokens)
	} else {
		req.Options.AppliedCap.Report(0)
	}
	if req.Options.Temperature != nil {
		r.Temperature = req.Options.Temperature
	}

	// Cache entries live on specific machines, so both OpenAI and xAI use this
	// key to route requests that share a prefix to the same one. It only
	// influences routing — the prefix must still match for a cache read.
	if dialect.SupportsPromptCacheKey {
		r.PromptCacheKey = req.Options.PromptCacheKey
	}

	if effort := MapReasoningEffort(req.Options.ThinkingLevel, dialect.AllowedReasoningEfforts); effort != "" {
		r.Reasoning = &reasoning{Effort: effort, Summary: "auto"}
	}

	if RequestsPriority(req, dialect) {
		r.ServiceTier = "priority"
	}

	return json.Marshal(r)
}

// RequestsPriority reports whether BuildRequestBody will request the premium
// Responses service tier. Providers pass this to stream consumption as the
// fallback when an upstream response omits its service_tier echo.
func RequestsPriority(req core.Request, dialect Dialect) bool {
	return req.Options.Fast && dialect.SupportsServiceTier && core.SupportsFast(req.Model.ID)
}

// MapReasoningEffort maps Moa's effective thinking level to an OpenAI
// reasoning effort. Some models, including GPT-6 Astra, also support max.
func MapReasoningEffort(level string, allowed []string) string {
	var effort string
	switch strings.ToLower(level) {
	case "off", "none", "":
		effort = ""
	case "minimal":
		effort = "minimal"
	case "low":
		effort = "low"
	case "medium":
		effort = "medium"
	case "high":
		effort = "high"
	case "xhigh":
		effort = "xhigh"
	case "max":
		effort = "max"
	default:
		effort = "medium"
	}
	if effort == "" || len(allowed) == 0 {
		return effort
	}
	for _, candidate := range allowed {
		if effort == candidate {
			return effort
		}
	}
	return ""
}

// convertMessages maps core messages to Responses API input format.
// dialect.SupportsDocuments gates native "document" blocks: when false (e.g.
// the codex OAuth path), any persisted document block is degraded to a text
// note instead of being emitted as an input_file the provider would reject or
// silently drop. dialect.Model is the target model of THIS request; assistant
// items produced by a different model omit their provider-assigned output-item
// ids to avoid pairing validation errors (see convertAssistantMessage).
func convertMessages(msgs []core.Message, dialect Dialect) []map[string]any {
	return convertMessagesForProgram(msgs, dialect, "")
}

// convertMessagesForProgram is convertMessages for a request sent with the
// given access program ("" = standard). Assistant state recorded under another
// program is replayed as another model's would be.
func convertMessagesForProgram(msgs []core.Message, dialect Dialect, program string) []map[string]any {
	return convertMessagesWith(msgs, dialect, program, nil)
}

// convertMessagesWith is convertMessagesForProgram for a request that loads
// deferred tools through search (nil when it does not).
func convertMessagesWith(msgs []core.Message, dialect Dialect, program string, search *toolSearch) []map[string]any {
	var result []map[string]any

	// A function_call with no output right after it is rejected on every
	// future request, so such calls are not replayed.
	msgs = core.DropUnansweredToolCalls(msgs)

	for i, msg := range msgs {
		items := convertMessageForProgram(msg, dialect, program, i, search)
		result = append(result, items...)
	}

	return result
}

func convertMessageForDialect(msg core.Message, dialect Dialect, msgIndex int) []map[string]any {
	return convertMessageForProgram(msg, dialect, msg.AccessProgram, msgIndex, nil)
}

func convertMessageForProgram(msg core.Message, dialect Dialect, program string, msgIndex int, search *toolSearch) []map[string]any {
	switch msg.Role {
	case "user":
		content := convertUserContent(msg.Content, dialect.SupportsDocuments)
		if dialect.SupportsExplicitCacheBreakpoints {
			markLastInputTextBreakpoint(content)
		}
		return []map[string]any{
			{
				"role":    "user",
				"content": content,
			},
		}

	case "assistant":
		return convertAssistantMessageForProgram(msg, dialect.Provider, dialect.Model, program, msgIndex, search)

	case "tool_result":
		if search.answers(msg.ToolCallID) {
			return []map[string]any{search.output(msg)}
		}
		item := map[string]any{
			"type":    "function_call_output",
			"call_id": msg.ToolCallID,
		}
		item["output"] = convertToolResultOutput(msg.Content, dialect)
		return []map[string]any{item}

	default:
		return nil
	}
}

// convertToolResultOutput builds the function_call_output payload. A tool
// result that carries images (a read of a screenshot, an MCP tool returning a
// picture) must reach the model as input_image parts: joining only the text
// blocks is what made those images invisible, with no error anywhere.
//
// The array form with an input_image was verified live against all three
// transports that share this codec — OpenAI (/codex/responses), xAI and Meta —
// by returning an image-only tool result and having the model read a code
// printed in it. So there is no per-dialect gate here, exactly as user-message
// images have none.
//
// Text-only results keep their exact previous shape — a plain string, or a
// single input_text part when explicit breakpoints are on — so cached prefixes
// recorded before this change still match byte for byte.
func convertToolResultOutput(blocks []core.Content, dialect Dialect) any {
	if !hasImage(blocks) {
		text := extractTextParts(blocks)
		if !dialect.SupportsExplicitCacheBreakpoints {
			return text
		}
		// Array form is what lets a tool result carry a breakpoint; the
		// string form used without the flag is still accepted by the API.
		return []map[string]any{
			{
				"type":                    "input_text",
				"text":                    text,
				"prompt_cache_breakpoint": explicitCacheBreakpoint(),
			},
		}
	}

	parts := make([]map[string]any, 0, len(blocks))
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if b.Text == "" {
				continue
			}
			parts = append(parts, map[string]any{"type": "input_text", "text": b.Text})
		case "image":
			parts = append(parts, imagePart(b))
		}
	}
	if dialect.SupportsExplicitCacheBreakpoints {
		markLastInputTextBreakpoint(parts)
	}
	return parts
}

func hasImage(blocks []core.Content) bool {
	for _, b := range blocks {
		if b.Type == "image" {
			return true
		}
	}
	return false
}

// convertAssistantMessage converts an assistant message to Responses API items.
// In the Responses API, assistant content is represented as individual output items
// (message, function_call, reasoning) at the top level of the input array.
//
// Round-trip fidelity matters: the API keeps no server-side state (store:false),
// so replaying an assistant turn means reconstructing each output item as
// faithfully as the model emitted it. In particular the message item's id/phase
// and the function_call item's id are preserved — OpenAI documents that dropping
// them on manual replay causes "early stopping and other misbehavior" (empty or
// stalled turns on later requests).
//
// modelID is the current request's model. When an assistant message in history
// was produced by a DIFFERENT model (the user switched models mid-session), the
// function_call's provider-assigned fc_ id belongs to that other model's
// response and OpenAI's reasoning-pairing validation can reject it, so it is
// omitted (keeping call_id/name/args). Message items instead get a stable
// synthetic id (msgIndex-based) when no real signature id is available or the
// message is cross-model — a message id is not pairing-validated, and always
// sending one reduces early stopping (matches pi).
func convertAssistantMessageForDialect(msg core.Message, provider, modelID string, msgIndex int) []map[string]any {
	return convertAssistantMessageForProgram(msg, provider, modelID, msg.AccessProgram, msgIndex, nil)
}

// convertAssistantMessageForProgram is convertAssistantMessageForDialect for a
// request sent with program. Encrypted reasoning produced under one access
// program is not known to be valid under another, so a program change is
// treated like a model change.
func convertAssistantMessageForProgram(msg core.Message, provider, modelID, program string, msgIndex int, search *toolSearch) []map[string]any {
	// Responses messages written before model provenance was added still carry
	// their provider. Preserve that known-provider legacy metadata, while
	// continuing to reject unknown-provider and explicitly cross-model state.
	// An alias is answered under its target's id, so its own turns are
	// recorded as the target's; SameResponseOrigin accepts those instead of
	// discarding the session's whole reasoning history on every replay.
	sameOrigin := msg.Provider != "" && modelID != "" && msg.Provider == provider && (msg.Model == "" || core.SameResponseOrigin(modelID, msg.Model))
	foreignModel := !sameOrigin || msg.AccessProgram != program

	var items []map[string]any
	textBlockIndex := 0

	for _, c := range msg.Content {
		switch c.Type {
		case "text":
			m := map[string]any{
				"type": "message",
				"role": "assistant",
				"content": []map[string]any{
					{"type": "output_text", "text": c.Text, "annotations": []any{}},
				},
				"status": "completed",
			}
			id, phase := ParseTextSignature(c.TextSignature)
			// Message items should always carry an id: OpenAI documents that
			// replaying assistant text without it contributes to early
			// stopping. When we have a real signature id (same model), use it;
			// otherwise synthesize a stable id from the message position — the
			// same fallback pi uses (openai-responses-shared.ts:188). Unlike a
			// function_call's fc_ id, a message id is not subject to reasoning
			// pairing validation, so a synthetic one is safe even cross-model.
			// (phase is not recoverable when absent, so it stays omitted.)
			if id == "" || foreignModel {
				if textBlockIndex == 0 {
					id = fmt.Sprintf("msg_moa_%d", msgIndex)
				} else {
					id = fmt.Sprintf("msg_moa_%d_%d", msgIndex, textBlockIndex)
				}
			}
			m["id"] = id
			if phase != "" {
				m["phase"] = phase
			}
			textBlockIndex++
			items = append(items, m)

		case "tool_call":
			args := c.Arguments
			if args == nil {
				args = map[string]any{}
			}
			if search.answers(c.ToolCallID) {
				items = append(items, search.call(c, args, foreignModel))
				continue
			}
			argsJSON, _ := json.Marshal(args)
			fc := map[string]any{
				"type":      "function_call",
				"call_id":   c.ToolCallID,
				"name":      c.ToolName,
				"arguments": string(argsJSON),
			}
			// A search recorded as a native tool_search_call carries that
			// item's id, which no function_call may claim.
			if c.ToolCallItemID != "" && !foreignModel && !strings.HasPrefix(c.ToolCallItemID, toolSearchCallIDPrefix) {
				fc["id"] = c.ToolCallItemID
			}
			items = append(items, fc)

		case "thinking":
			// Encrypted reasoning is provider/model-bound. Replaying it across
			// providers or models is invalid and leaks opaque provider state.
			if foreignModel {
				continue
			}
			// Re-serialize the encrypted reasoning item if we have a signature.
			if c.ThinkingSignature != "" {
				var item map[string]any
				if json.Unmarshal([]byte(c.ThinkingSignature), &item) == nil {
					items = append(items, item)
				}
			}
		}
	}

	return items
}

// convertUserContent handles text and image content blocks.
func convertUserContent(blocks []core.Content, supportsDocuments bool) []map[string]any {
	var parts []map[string]any
	for _, b := range blocks {
		switch b.Type {
		case "text":
			parts = append(parts, map[string]any{
				"type": "input_text",
				"text": b.Text,
			})
		case "image":
			parts = append(parts, imagePart(b))
		case "document":
			if !supportsDocuments {
				// Provider (e.g. codex OAuth) can't accept native documents.
				// Degrade to a text note so the block is never silently
				// dropped, even if it was persisted while a document-capable
				// provider was active and the user later switched.
				name := b.Filename
				if name == "" {
					name = "document"
				}
				parts = append(parts, map[string]any{
					"type": "input_text",
					"text": "[Documento adjunto \"" + name + "\" no reenviado: el proveedor actual no soporta documentos nativos.]",
				})
				continue
			}
			parts = append(parts, map[string]any{
				"type":      "input_file",
				"filename":  b.Filename,
				"file_data": "data:" + b.MimeType + ";base64," + b.Data,
			})
		}
	}
	return parts
}

// imagePart renders an image block as a Responses input_image part.
//
// The recorded media type can disagree with the bytes (e.g. a GIF read from a
// .png). Declare what the bytes actually are: history is portable across
// providers, and a data URL that lies about its type is what Anthropic rejects
// outright.
func imagePart(b core.Content) map[string]any {
	return map[string]any{
		"type":      "input_image",
		"detail":    "auto",
		"image_url": "data:" + core.CorrectImageMime(b.Data, b.MimeType) + ";base64," + b.Data,
	}
}

func extractTextParts(blocks []core.Content) string {
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "")
}

// convertToolSpecs maps specs to Responses tools. With search, the deferred
// definitions stay out (a tool_search_output loads them) and tool_search goes
// as the native client-executed tool; without it, every spec is a function.
func convertToolSpecs(specs []core.ToolSpec, search *toolSearch) []map[string]any {
	result := make([]map[string]any, 0, len(specs))
	for _, s := range specs {
		switch {
		case search != nil && s.Deferred:
			continue
		case search != nil && s.Name == core.ToolSearchName:
			tool := functionTool(s)
			tool["type"] = "tool_search"
			tool["execution"] = "client"
			delete(tool, "name")
			result = append(result, tool)
		default:
			result = append(result, functionTool(s))
		}
	}
	return result
}

func functionTool(s core.ToolSpec) map[string]any {
	tool := map[string]any{
		"type":        "function",
		"name":        s.Name,
		"description": s.Description,
	}
	if len(s.Parameters) > 0 {
		var schema any
		if err := json.Unmarshal(s.Parameters, &schema); err == nil {
			tool["parameters"] = schema
		}
	}
	return tool
}

func explicitCacheBreakpoint() map[string]any {
	return map[string]any{"mode": "explicit"}
}

func prependDeveloperInstructions(input []map[string]any, text string) []map[string]any {
	dev := map[string]any{
		"role": "developer",
		"content": []map[string]any{
			{
				"type":                    "input_text",
				"text":                    text,
				"prompt_cache_breakpoint": explicitCacheBreakpoint(),
			},
		},
	}
	out := make([]map[string]any, 0, len(input)+1)
	out = append(out, dev)
	return append(out, input...)
}

func markLastInputTextBreakpoint(parts []map[string]any) {
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i]["type"] == "input_text" {
			parts[i]["prompt_cache_breakpoint"] = explicitCacheBreakpoint()
			return
		}
	}
}
