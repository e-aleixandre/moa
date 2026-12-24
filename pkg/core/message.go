package core

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
)

// Content is a tagged union. Type determines which fields are populated.
//
//	"text"      → Text
//	"thinking"  → Thinking, ThinkingSignature, Redacted
//	"image"     → Data, MimeType
//	"document"  → Data, MimeType, Filename
//	"tool_call" → ToolCallID, ToolName, Arguments
//	"tool_reference" → ToolName (a deferred tool a tool_search result loads)
type Content struct {
	Type string `json:"type"`

	// text
	Text string `json:"text,omitempty"`
	// TextSignature carries provider round-trip metadata for a text/message
	// block so the exact item can be replayed on the next request. For the
	// OpenAI Responses API this is a small JSON blob {id, phase} — the model's
	// output message id and its phase ("commentary"/"final_answer"). OpenAI
	// warns that dropping the phase when replaying manually causes "early
	// stopping and other misbehavior", which manifests as empty/stalled turns.
	// Opaque to everything except the provider/model pair that produced it.
	// Replay adapters must discard it when Message.Provider or Message.Model
	// differs from their target.
	TextSignature string `json:"text_signature,omitempty"`

	// thinking
	Thinking          string `json:"thinking,omitempty"`
	ThinkingSignature string `json:"thinking_signature,omitempty"`
	Redacted          bool   `json:"redacted,omitempty"`

	// image/document
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
	Filename string `json:"filename,omitempty"`
	// ModelData is an ingress-prepared variant; Data remains the original.
	ModelData     string `json:"model_data,omitempty"`
	ModelMimeType string `json:"model_mime_type,omitempty"`
	// attachment reference (image/document stored out-of-line in the blob store).
	// When AttachmentID is set, Data is empty in persisted/in-memory history and is
	// rehydrated only at request time by the materializer. Size is the decoded byte
	// size, kept so budgeting/sizing works without reading the blob.
	AttachmentID   string `json:"attachment_id,omitempty"`
	AttachmentSize int64  `json:"attachment_size,omitempty"`

	// tool_call
	ToolCallID string         `json:"tool_call_id,omitempty"`
	ToolName   string         `json:"tool_name,omitempty"`
	Arguments  map[string]any `json:"arguments,omitempty"`
	// ToolCallItemID is the provider's output-item id for a tool_call (OpenAI
	// Responses: the "fc_..." id, distinct from ToolCallID which is the
	// "call_id" that pairs the call with its function_call_output). Preserved
	// so the function_call item can be replayed with its original id, matching
	// how the reasoning item that preceded it was paired. Empty for providers
	// that don't use a separate item id.
	ToolCallItemID string `json:"tool_call_item_id,omitempty"`
}

// Constructors for clarity.
func TextContent(text string) Content { return Content{Type: "text", Text: text} }
func ImageContent(data, mime string) Content {
	return Content{Type: "image", Data: data, MimeType: mime}
}
func DocumentContent(data, mime, filename string) Content {
	return Content{Type: "document", Data: data, MimeType: mime, Filename: filename}
}
func ThinkingContent(text string) Content { return Content{Type: "thinking", Thinking: text} }

// ToolReferenceContent points a tool result at a deferred tool, which the
// provider then loads into the model's context. Codecs that do not defer
// tools ignore it; the result also carries text for them.
func ToolReferenceContent(name string) Content {
	return Content{Type: "tool_reference", ToolName: name}
}
func ToolCallContent(id, name string, args map[string]any) Content {
	return Content{Type: "tool_call", ToolCallID: id, ToolName: name, Arguments: args}
}

// NativeDocBytes sums the decoded size of the native document/image blocks in
// content — the base64 payloads that count against a session's native-content
// budget. Text/thinking/tool blocks contribute nothing.
func NativeDocBytes(content []Content) int64 {
	var total int64
	for _, c := range content {
		if c.Type == "image" || c.Type == "document" {
			if c.AttachmentSize > 0 {
				total += c.AttachmentSize
			} else {
				total += int64(base64.StdEncoding.DecodedLen(len(c.Data)))
			}
		}
	}
	return total
}

// Clone returns a deep copy of the content: every field is copied by value
// except Arguments (a map[string]any), which is cloned so the copy shares no
// mutable backing state with the original. Nested values inside Arguments are
// copied via cloneAny (maps and slices are rebuilt recursively). Used at
// ownership boundaries (e.g. when the agent takes a caller-supplied content
// block into its own state) so a later mutation by the caller can't change the
// stored message or race a concurrent reader.
func (c Content) Clone() Content {
	c.Arguments = cloneArgs(c.Arguments)
	return c
}

// CloneContent returns a deep copy of a content slice (see Content.Clone). A nil
// input yields a nil output.
func CloneContent(in []Content) []Content {
	if in == nil {
		return nil
	}
	out := make([]Content, len(in))
	for i, c := range in {
		out[i] = c.Clone()
	}
	return out
}

// CloneArgs deep-copies a tool call's JSON-shaped arguments. Exported for
// callers outside core that hold on to an args map the agent keeps mutating
// (pkg/bus's live-tool registry), where a shallow copy would still share the
// nested maps and slices.
func CloneArgs(m map[string]any) map[string]any {
	return cloneArgs(m)
}

func cloneArgs(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneAny(v)
	}
	return out
}

// cloneAny deep-copies the JSON-shaped values that can appear in a tool_call's
// Arguments (maps, slices, scalars). Scalars are returned as-is.
func cloneAny(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return cloneArgs(t)
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = cloneAny(e)
		}
		return out
	default:
		return t
	}
}

// Message is a tagged union. Role determines which fields are relevant.
//
//	"user"        → Content
//	"assistant"   → Content, Provider, Model, Usage, StopReason
//	"tool_result" → ToolCallID, ToolName, Content, IsError
type Message struct {
	MsgID     string    `json:"msg_id,omitempty"`
	Role      string    `json:"role"`
	Content   []Content `json:"content"`
	Timestamp int64     `json:"timestamp"`

	// assistant-only
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	// Effort is the effective level for this response, not the current selector.
	// Empty means unrecorded; "off" is an explicit setting.
	Effort string `json:"effort,omitempty"`
	// Request-level effort and the image frontier distinguish prefix rewrites
	// from in-conversation changes and repeated omissions of the same images.
	TopLevelEffort string `json:"top_level_effort,omitempty"`
	ImagesRetired  int    `json:"images_retired,omitempty"`
	ImagesSent     int    `json:"images_sent,omitempty"`
	// RequestedModel is the normalized model selected for this response; Model
	// is the effective model reported by the provider.
	RequestedModel string `json:"requested_model,omitempty"`
	// AccessProgram is the access program requested for this response (see
	// StreamOptions.AccessProgram). Empty means standard, which is also what
	// every response written before it was recorded asked for.
	AccessProgram  string          `json:"access_program,omitempty"`
	ProviderSource *ProviderSource `json:"provider_source,omitempty"`
	Usage          *Usage          `json:"usage,omitempty"`
	// RateLimit is the plan-quota state the provider reported on the response
	// that produced this message (percent used and reset per window, no
	// content). Absent when the provider sent none.
	RateLimit    *RateLimit `json:"rate_limit,omitempty"`
	StopReason   string     `json:"stop_reason,omitempty"`
	ErrorMessage string     `json:"error_message,omitempty"`

	// tool_result-only
	ToolCallID string `json:"tool_call_id,omitempty"`
	ToolName   string `json:"tool_name,omitempty"`
	IsError    bool   `json:"is_error,omitempty"`
}

// CustomDurableAdmission is the Custom key of a message whose admission to the
// conversation must be on disk before the model reads it: the loop saves the
// session, acknowledged, before the next request that would carry it. A failed
// save ends the run without inferring, so a receipt (the message in the saved
// transcript) always precedes the work that message causes.
const CustomDurableAdmission = "durable_admission"

// SourceForYouSnapshot is the Custom "source" of a user-role message that
// carries the session's For you state as moa observed it (its open questions
// and recent News). The loop appends one when that state changes, and never
// edits or moves an earlier one: the latest in the context governs, the
// earlier ones are history. It is moa talking to the model, not the user.
const SourceForYouSnapshot = "foryou_snapshot"

// SourceRemoteMCP is the Custom "source" of a user message a remote MCP client
// sent on the user's behalf; Custom["client_name"] names the client. The
// server stamps it from the authenticated connection, never from a request
// field.
const SourceRemoteMCP = "remote_mcp"

// CustomSnapshotEpoch is the Custom key of a For you snapshot holding the
// compaction epoch it was added under, so a context rebuilt after a
// compaction (even across a restart) knows it still owes a fresh one.
const CustomSnapshotEpoch = "snapshot_epoch"

// IsForYouSnapshot reports whether m is a For you snapshot.
func IsForYouSnapshot(m AgentMessage) bool {
	return m.Role == "user" && m.Custom != nil && m.Custom["source"] == SourceForYouSnapshot
}

// EnsureMsgID assigns a stable identifier when the message does not have one.
func (m *Message) EnsureMsgID() {
	if m.MsgID != "" {
		return
	}
	b := make([]byte, 8)
	if _, err := rand.Read(b); err == nil {
		m.MsgID = hex.EncodeToString(b)
		return
	}
	m.MsgID = time.Now().UTC().Format("20060102150405.000000000")
}

// SteerItem is a queued item in the agent's unified queue rail. It is either a
// steering message (text, optionally with image/content blocks) injected into a
// run, or a queued command that acts as a turn barrier (see Command). Items are
// consumed in strict FIFO order, so a command queued between two messages runs
// exactly in that position.
type SteerItem struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	// Custom is persisted with the eventual conversation message. It lets
	// internal ingress retain its rendering/source metadata when it has to wait
	// on the queue rail instead of starting a direct run.
	Custom map[string]any `json:"-"`
	// MsgID, when set, is the identity the eventual conversation message lands
	// under, so a producer that must record where its message is (an inbox
	// event) knows it before the queue delivers it. Empty mints one at delivery.
	MsgID string `json:"-"`
	// Content, when non-nil, is the full payload of a steer (text plus image or
	// other content blocks). It is injected with NewUserMessageWithContent. A
	// nil Content means a plain-text steer carried in Text.
	Content []Content `json:"content,omitempty"`
	// Command, when non-empty, marks this item as a queued command (a BARRIER):
	// it holds the raw normalized command line (e.g. "/compact", "/model sonnet").
	// A barrier item is never injected as a conversation message — it stops the
	// queue drain, and is executed at the next idle point (RunEnded) by the bus.
	// Invariant: a barrier carries no Content, and an Internal item is never a
	// barrier.
	Command string `json:"command,omitempty"`
	// Internal marks a system-generated steer (e.g. a subagent/bash completion
	// injected into the parent run) as opposed to a user-typed message. Internal
	// steers are delivered to the agent but excluded from the authoritative
	// queue snapshot, since their delivery event is suppressed and they must not
	// surface as user-visible "queued" chips.
	Internal bool `json:"-"`
	// Redirect marks an instruction that must take effect before the run's
	// next tool starts: calls not yet started are withdrawn for it. Without
	// it a message waits for the current tool batch and cuts nothing. Only
	// instruction sources redirect (see the agent's withdrawsPendingTools);
	// automatic items never do, even when marked.
	Redirect bool `json:"redirect,omitempty"`
}

// IsBarrier reports whether this item is a queued command that stops the run
// (a turn barrier) rather than a steer injected into the current run.
func (it SteerItem) IsBarrier() bool { return it.Command != "" }

// IsIncoming reports whether a queued item is something that arrived for the
// agent on its own — an Events webhook, a task notice (a scheduled run, another
// owner's message, a task change) or a report — rather than words the user, a
// parent or an owner wrote. Such items are not the user's to recall: bringing
// the queue back to the composer leaves them queued for the agent
// (decisions/la-cola-no-se-gestiona.md, 14/12).
func (it SteerItem) IsIncoming() bool {
	if it.Internal || it.IsBarrier() {
		return false
	}
	switch it.Custom["source"] {
	case "event", "report":
		return true
	}
	return false
}

// NewSteerID mints a random identifier for a steer item, using the same
// crypto/rand mechanism as Message.EnsureMsgID.
func NewSteerID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err == nil {
		return hex.EncodeToString(b)
	}
	return time.Now().UTC().Format("20060102150405.000000000")
}

// NewMsgID mints a stable message identifier, using the same mechanism as
// Message.EnsureMsgID. Used when a caller needs a message's ID before the
// message is built (e.g. to correlate a later event with it).
func NewMsgID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err == nil {
		return hex.EncodeToString(b)
	}
	return time.Now().UTC().Format("20060102150405.000000000")
}

// NewUserMessage creates a user message with text content.
func NewUserMessage(text string) Message {
	return Message{
		Role:      "user",
		Content:   []Content{TextContent(text)},
		Timestamp: time.Now().Unix(),
	}
}

// NewUserMessageWithContent creates a user message with arbitrary content blocks.
func NewUserMessageWithContent(content []Content) Message {
	return Message{
		Role:      "user",
		Content:   content,
		Timestamp: time.Now().Unix(),
	}
}

// NewToolResultMessage creates a tool_result message.
func NewToolResultMessage(toolCallID, toolName string, content []Content, isError bool) Message {
	return Message{
		Role:       "tool_result",
		Content:    content,
		Timestamp:  time.Now().Unix(),
		ToolCallID: toolCallID,
		ToolName:   toolName,
		IsError:    isError,
	}
}

// CustomKeyHumanSessionMentions is the Custom key under which the serve layer
// records the sessions a human explicitly selected (@) in a message. It is a
// receipt minted only by the human /send path; read_session authorizes against
// it, never against the message text.
const CustomKeyHumanSessionMentions = "human_session_mentions"

// HumanSessionMentionsCustom builds the Custom of a human message that selected
// the given sessions. The IDs are stored as []any so a deep clone (and the
// JSON round trip of persistence) never shares or changes their shape.
func HumanSessionMentionsCustom(ids []string) map[string]any {
	if len(ids) == 0 {
		return nil
	}
	list := make([]any, len(ids))
	for i, id := range ids {
		list[i] = id
	}
	return map[string]any{CustomKeyHumanSessionMentions: list}
}

// AgentMessage wraps Message with extension-custom data.
// Custom messages (role not user/assistant/tool_result) are filtered before LLM calls.
type AgentMessage struct {
	Message
	Custom map[string]any `json:"custom,omitempty"`
}

// IsLLMMessage returns true if this message should be sent to the LLM.
func (m AgentMessage) IsLLMMessage() bool {
	return m.Role == "user" || m.Role == "assistant" || m.Role == "tool_result"
}

// WrapMessage converts a Message to an AgentMessage.
func WrapMessage(m Message) AgentMessage {
	return AgentMessage{Message: m}
}

// Usage tracks token consumption for a single LLM call.
type Usage struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cache_read"`
	CacheWrite int `json:"cache_write"`
	// Fast reports that the provider actually served this request at its
	// premium tier, rather than merely that it was requested.
	Fast bool `json:"fast,omitempty"`
	// CacheWrite1h is the subset of CacheWrite billed at the extended
	// (1-hour) cache-write rate rather than the 5-minute one. Anthropic
	// reports the split in cache_creation; providers without an extended
	// window leave it zero, which prices the whole write at the base rate.
	CacheWrite1h int `json:"cache_write_1h,omitempty"`
	TotalTokens  int `json:"total_tokens"`
}

// RateLimit captures the unified rate-limit state a provider reports on each
// response (Anthropic's anthropic-ratelimit-unified-* headers).
//
// Utilization fields are fractions in [0,1], or -1 when the corresponding header
// was absent/invalid — callers must treat -1 as "unknown" and NOT overwrite a
// known value with it (the endpoint is reverse-engineered and may change shape).
//
// It lets callers see, per request, how much of each plan window is used and
// whether the request was served from pay-as-you-go "extra usage" — instantly,
// without polling the account-global usage endpoint.
type RateLimit struct {
	Status              string  `json:"status,omitempty"`               // allowed / allowed_warning / rejected
	RepresentativeClaim string  `json:"representative_claim,omitempty"` // window that currently binds: five_hour / seven_day / overage / ...
	FiveHourUtil        float64 `json:"five_hour_util"`                 // [0,1], or -1 if unknown
	SevenDayUtil        float64 `json:"seven_day_util"`                 // [0,1], or -1 if unknown
	OverageStatus       string  `json:"overage_status,omitempty"`
	OverageUtil         float64 `json:"overage_util"` // [0,1], or -1 if unknown
	// FiveHourResetAt and SevenDayResetAt are when each window resets, in Unix
	// seconds; 0 when the provider did not say.
	FiveHourResetAt int64 `json:"five_hour_reset_at,omitempty"`
	SevenDayResetAt int64 `json:"seven_day_reset_at,omitempty"`
}

// OnOverage reports whether the request is currently being served from extra
// usage — i.e. the binding rate-limit window is the overage bucket.
func (r RateLimit) OnOverage() bool {
	return r.RepresentativeClaim == "overage"
}

// EstimateTokens estimates the token count of a single message using
// a chars/4 heuristic. Conservative (overestimates slightly).
func EstimateTokens(m Message) int {
	chars := 0
	for _, c := range m.Content {
		switch c.Type {
		case "text":
			chars += len(c.Text)
		case "thinking":
			chars += len(c.Thinking)
		case "tool_call":
			chars += len(c.ToolName)
			if c.Arguments != nil {
				b, _ := json.Marshal(c.Arguments)
				chars += len(b)
			}
		case "image":
			chars += 4800 // ~1200 tokens
		case "document":
			chars += 12000 // ~3000 tokens; PDFs vary, overestimate
		}
	}
	if m.Role == "tool_result" {
		chars += len(m.ToolName) + len(m.ToolCallID)
	}
	if chars == 0 {
		return 0
	}
	return (chars + 3) / 4
}

// EstimateOutputTokens estimates the logical output generated by an assistant
// message. It intentionally excludes thinking and counts only text and tool
// calls, which are the content returned to the user or sent to tools.
func EstimateOutputTokens(m Message) int {
	chars := 0
	for _, c := range m.Content {
		switch c.Type {
		case "text":
			chars += len(c.Text)
		case "tool_call":
			chars += len(c.ToolName)
			if c.Arguments != nil {
				b, _ := json.Marshal(c.Arguments)
				chars += len(b)
			}
		}
	}
	if chars == 0 {
		return 0
	}
	return (chars + 3) / 4
}

// ContextEstimate holds the result of a context size estimation.
type ContextEstimate struct {
	Tokens         int // total estimated context tokens
	UsageTokens    int // from provider-reported usage (0 if none valid)
	TrailingTokens int // estimated tokens for messages after last valid usage
	OverheadTokens int // system prompt + tool specs
}

// EstimateContextTokens estimates total context size including system prompt
// and tool spec overhead. Uses provider-reported Usage from the last assistant
// message whose compaction epoch matches the current one. Stale usage from
// pre-compaction messages is ignored.
func EstimateContextTokens(msgs []AgentMessage, systemPrompt string, toolSpecs []ToolSpec, compactionEpoch int) ContextEstimate {
	overhead := (len(systemPrompt) + 3) / 4
	for _, t := range toolSpecs {
		overhead += (len(t.Name) + len(t.Description) + len(t.Parameters) + 3) / 4
	}

	// Find last valid assistant usage (matching current compaction epoch).
	lastUsageIdx := -1
	var lastUsage *Usage
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Role == "assistant" && m.Usage != nil && m.StopReason != "error" {
			msgEpoch := 0
			if m.Custom != nil {
				if e, ok := m.Custom["compaction_epoch"].(float64); ok {
					msgEpoch = int(e)
				}
				// Also handle int (non-JSON path).
				if e, ok := m.Custom["compaction_epoch"].(int); ok {
					msgEpoch = e
				}
			}
			if msgEpoch == compactionEpoch {
				lastUsageIdx = i
				lastUsage = m.Usage
				break
			}
		}
	}

	if lastUsage == nil {
		// No valid provider usage — estimate everything from chars.
		total := 0
		for _, m := range msgs {
			total += EstimateTokens(m.Message)
		}
		return ContextEstimate{
			Tokens:         total + overhead,
			TrailingTokens: total,
			OverheadTokens: overhead,
		}
	}

	// Provider usage already includes system prompt + tool specs + all messages
	// up to the response, so we don't add overhead again.
	usageTokens := lastUsage.TotalTokens
	if usageTokens == 0 {
		usageTokens = lastUsage.Input + lastUsage.Output + lastUsage.CacheRead + lastUsage.CacheWrite
	}

	trailing := 0
	for i := lastUsageIdx + 1; i < len(msgs); i++ {
		trailing += EstimateTokens(msgs[i].Message)
	}

	return ContextEstimate{
		Tokens:         usageTokens + trailing,
		UsageTokens:    usageTokens,
		TrailingTokens: trailing,
		OverheadTokens: overhead,
	}
}

// ExtractFinalAssistantText returns the concatenated text content of the last
// assistant message in the conversation. Returns "" if none found.
func ExtractFinalAssistantText(msgs []AgentMessage) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role != "assistant" {
			continue
		}
		return ExtractAssistantText(msgs[i])
	}
	return ""
}

// ExtractAssistantText returns the concatenated non-empty text blocks of an
// assistant message. Keeping this rule separate lets streaming transcript
// readers reuse the exact outcome extraction semantics without materializing
// every preceding message.
func ExtractAssistantText(msg AgentMessage) string {
	if msg.Role != "assistant" {
		return ""
	}
	var parts []string
	for _, c := range msg.Content {
		if c.Type == "text" && c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "")
}
