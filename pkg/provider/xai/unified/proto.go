package unified

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/e-aleixandre/moa/pkg/core"
)

// Protobuf field numbers and enum values below are extracted directly from
// xai-grok-agent-host.cjs (Grok Build v2.0.31, aiserver.v1.InferenceService
// and aiserver.v1.DashboardService).

// InferenceMessageRole enum (inference_pb.js).
const (
	RoleUnspecified int32 = 0
	RoleUser        int32 = 1
	RoleAssistant   int32 = 2
	RoleTool        int32 = 3
	RoleSystem      int32 = 4
)

// InferenceAssistantPartKind enum (inference_pb.js).
const (
	PartKindUnspecified int32 = 0
	PartKindReasoning   int32 = 1
	PartKindText        int32 = 2
	PartKindToolCall    int32 = 3
)

// RunInferenceAgentModuleSource enum (inference_pb.js).
const (
	AgentModuleSourceUnspecified int32 = 0
	AgentModuleSourceStatic      int32 = 1
)

// InferenceStreamErrorType enum (inference_pb.js).
const (
	StreamErrUnspecified      int32 = 0
	StreamErrUnknown          int32 = 1
	StreamErrInputTokenLimit  int32 = 2
	StreamErrOutputTokenLimit int32 = 3
	StreamErrRateLimit        int32 = 4
	StreamErrAuthentication   int32 = 5
	StreamErrPermission       int32 = 6
	StreamErrOverloaded       int32 = 7
	StreamErrContentFilter    int32 = 8
)

// IncludedUsagePeriod enum (GetPlanInfoResponse.IncludedUsagePeriod).
const (
	IncludedUsagePeriodUnspecified int32 = 0
	IncludedUsagePeriodMonthly     int32 = 1
	IncludedUsagePeriodWeekly      int32 = 2
)

// ThinkingConfig holds the resolved Grok Build unified model parameters.
type ThinkingConfig struct {
	ReasoningEffort string
	Context         string
	MaxMode         bool
}

// ResolveThinking maps Moa's ThinkingLevel to Grok Build unified parameters:
//   - "" / "off"          -> reasoning_effort="low", context="256k", max_mode=false
//   - "low"/"medium"/"high" -> reasoning_effort=level, context="256k", max_mode=false
//   - "xhigh" / "max"     -> reasoning_effort="max", context="576k", max_mode=true
func ResolveThinking(level string) (ThinkingConfig, error) {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "", "off", "low":
		return ThinkingConfig{ReasoningEffort: "low", Context: "256k", MaxMode: false}, nil
	case "medium":
		return ThinkingConfig{ReasoningEffort: "medium", Context: "256k", MaxMode: false}, nil
	case "high":
		return ThinkingConfig{ReasoningEffort: "high", Context: "256k", MaxMode: false}, nil
	case "xhigh", "max":
		return ThinkingConfig{ReasoningEffort: "max", Context: "576k", MaxMode: true}, nil
	default:
		return ThinkingConfig{}, fmt.Errorf("xai: invalid thinking level %q (choose: low, medium, high, xhigh)", level)
	}
}

// EncodeRequestedModel encodes InferenceRequestedModel:
//
//	1: model_id (string)
//	2: max_mode (bool)
//	3: parameters (repeated InferenceModelParameterValue { 1: id, 2: value })
//	4: built_in_model (bool)
func EncodeRequestedModel(modelID string, tc ThinkingConfig) []byte {
	var b []byte
	b = AppendString(b, 1, modelID)
	b = AppendBool(b, 2, tc.MaxMode)
	if tc.Context != "" {
		b = AppendMessage(b, 3, encodeModelParam("context", tc.Context))
	}
	if tc.ReasoningEffort != "" {
		b = AppendMessage(b, 3, encodeModelParam("reasoning_effort", tc.ReasoningEffort))
	}
	b = AppendBool(b, 4, true)
	return b
}

func encodeModelParam(id, value string) []byte {
	var b []byte
	b = AppendString(b, 1, id)
	b = AppendString(b, 2, value)
	return b
}

// EncodeRunRequestMessage encodes RunInferenceClientMessage { run_request = 1, append_seq = 100 }.
//
// RunInferenceRunRequest fields (inference_pb.js):
//
//	1:  conversation_id (string)
//	3:  requested_model (InferenceRequestedModel)
//	11: agent_module (RunInferenceAgentModule: 1 generation, 2 source, 3 channel)
//	17: supports_agent_loop_error (bool)
//	28: prompt_cache_key (optional string)
func EncodeRunRequestMessage(conversationID, promptCacheKey, modelID string, tc ThinkingConfig, appendSeq uint64) []byte {
	var mod []byte
	mod = AppendString(mod, 1, "static")
	mod = AppendInt32(mod, 2, AgentModuleSourceStatic)
	mod = AppendString(mod, 3, "stable")

	var req []byte
	req = AppendString(req, 1, conversationID)
	req = AppendMessage(req, 3, EncodeRequestedModel(modelID, tc))
	req = AppendMessage(req, 11, mod)
	req = AppendBool(req, 17, true)
	if promptCacheKey != "" {
		req = AppendString(req, 28, promptCacheKey)
	}

	var msg []byte
	msg = AppendMessageAlways(msg, 1, req)
	msg = AppendUint64(msg, 100, appendSeq)
	return msg
}

// EncodeInvokeModelMessage encodes RunInferenceClientMessage { invoke_model = 2, append_seq = 100 }.
//
// RunInferenceInvokeModel fields (inference_pb.js):
//
//	1: invocation_id (string)
//	2: request (InferenceStreamRequest)
//	6: config_fingerprint (optional bytes)
func EncodeInvokeModelMessage(invocationID string, streamReq, configFingerprint []byte, appendSeq uint64) []byte {
	var inv []byte
	inv = AppendString(inv, 1, invocationID)
	inv = AppendMessageAlways(inv, 2, streamReq)
	if len(configFingerprint) > 0 {
		inv = AppendBytes(inv, 6, configFingerprint)
	}
	var msg []byte
	msg = AppendMessageAlways(msg, 2, inv)
	msg = AppendUint64(msg, 100, appendSeq)
	return msg
}

// EncodeFinishRunMessage encodes RunInferenceClientMessage { finish_run = 4, append_seq = 100 }.
//
// RunInferenceFinishRun fields (inference_pb.js):
//
//	1: aborted (bool)
//	2: turn_completed (optional bool)
func EncodeFinishRunMessage(aborted, turnCompleted bool, appendSeq uint64) []byte {
	var fin []byte
	fin = AppendBool(fin, 1, aborted)
	fin = AppendBoolAlways(fin, 2, turnCompleted)

	var msg []byte
	msg = AppendMessageAlways(msg, 4, fin)
	msg = AppendUint64(msg, 100, appendSeq)
	return msg
}

// thinkingMeta is the opaque JSON payload stored in core.Content.ThinkingSignature
// so thinking signatures, redacted blobs, and lineage tags round-trip cleanly.
type thinkingMeta struct {
	Signature    string `json:"sig,omitempty"`
	RedactedData string `json:"redacted,omitempty"`
	LineageTag   string `json:"lineage,omitempty"`
	ModelName    string `json:"model,omitempty"`
}

func encodeThinkingMeta(m thinkingMeta) string {
	if m.Signature == "" && m.RedactedData == "" && m.LineageTag == "" && m.ModelName == "" {
		return ""
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func decodeThinkingMeta(raw string) thinkingMeta {
	if raw == "" {
		return thinkingMeta{}
	}
	var m thinkingMeta
	if strings.HasPrefix(raw, "{") && json.Unmarshal([]byte(raw), &m) == nil {
		return m
	}
	return thinkingMeta{Signature: raw}
}

// EncodeInferenceStreamRequest encodes InferenceStreamRequest (inference_pb.js):
//
//	1: messages (repeated InferenceCoreMessage)
//	2: tools (repeated InferenceAgentTool)
//	4: model_config (optional InferenceModelConfig)
//	5: model_id (optional string)
//	6: invocation_id (optional string)
//	7: requested_model (optional InferenceRequestedModel)
//	8: conversation_id (optional string)
func EncodeInferenceStreamRequest(req core.Request, tc ThinkingConfig, conversationID, invocationID string) ([]byte, error) {
	var b []byte

	// System prompt as first SYSTEM message.
	if req.System != "" {
		var sys []byte
		sys = AppendInt32(sys, 1, RoleSystem)
		sys = AppendString(sys, 2, req.System)
		b = AppendMessage(b, 1, sys)
	}

	// Conversation messages. Group consecutive tool_result messages into one TOOL message.
	for i := 0; i < len(req.Messages); i++ {
		m := req.Messages[i]
		switch m.Role {
		case "user":
			encoded := encodeUserMessage(m)
			b = AppendMessage(b, 1, encoded)
		case "assistant":
			encoded := encodeAssistantMessage(m, req.Model.ID)
			b = AppendMessage(b, 1, encoded)
		case "tool_result":
			var resultParts []byte
			for j := i; j < len(req.Messages) && req.Messages[j].Role == "tool_result"; j++ {
				resultParts = AppendMessage(resultParts, 1, encodeToolResultPart(req.Messages[j]))
				i = j
			}
			var toolMsg []byte
			toolMsg = AppendInt32(toolMsg, 1, RoleTool)
			toolMsg = AppendMessageAlways(toolMsg, 6, resultParts) // field 6: tool_content
			b = AppendMessage(b, 1, toolMsg)
		}
	}

	// Tools (InferenceAgentTool: 1 name, 2 description, 3 parameters Struct).
	for _, tool := range req.Tools {
		encoded, err := encodeAgentTool(tool)
		if err != nil {
			return nil, fmt.Errorf("encoding tool %q: %w", tool.Name, err)
		}
		b = AppendMessage(b, 2, encoded)
	}

	// Optional model_config (1 max_tokens int32, 2 temperature float).
	if req.Options.MaxTokens != nil || req.Options.Temperature != nil {
		var mc []byte
		if req.Options.MaxTokens != nil && *req.Options.MaxTokens > 0 {
			mc = AppendInt32(mc, 1, int32(*req.Options.MaxTokens))
		}
		if req.Options.Temperature != nil {
			mc = AppendFloat32(mc, 2, float32(*req.Options.Temperature))
		}
		if len(mc) > 0 {
			b = AppendMessage(b, 4, mc)
		}
	}

	b = AppendString(b, 5, req.Model.ID)
	b = AppendString(b, 6, invocationID)
	b = AppendMessage(b, 7, EncodeRequestedModel(req.Model.ID, tc))
	b = AppendString(b, 8, conversationID)
	return b, nil
}

func encodeUserMessage(m core.Message) []byte {
	var b []byte
	b = AppendInt32(b, 1, RoleUser)

	hasImages := false
	for _, c := range m.Content {
		if c.Type == "image" {
			hasImages = true
			break
		}
	}
	if !hasImages {
		var texts []string
		for _, c := range m.Content {
			if c.Type == "text" && c.Text != "" {
				texts = append(texts, c.Text)
			}
		}
		b = AppendStringAlways(b, 2, strings.Join(texts, "\n"))
		return b
	}

	// InferenceContentParts (field 3): repeated InferenceContentPart (field 1).
	var parts []byte
	for _, c := range m.Content {
		switch c.Type {
		case "text":
			if c.Text == "" {
				continue
			}
			// InferenceTextPart { 1: text } inside InferenceContentPart { 1: text }
			tp := AppendStringAlways(nil, 1, c.Text)
			cp := AppendMessageAlways(nil, 1, tp)
			parts = AppendMessage(parts, 1, cp)
		case "image":
			data := c.ModelData
			if data == "" {
				data = c.Data
			}
			mime := c.ModelMimeType
			if mime == "" {
				mime = c.MimeType
			}
			// InferenceImagePart { 1: data, 2: mime_type } inside InferenceContentPart { 2: image }
			var ip []byte
			ip = AppendString(ip, 1, data)
			ip = AppendString(ip, 2, mime)
			cp := AppendMessageAlways(nil, 2, ip)
			parts = AppendMessage(parts, 1, cp)
		}
	}
	b = AppendMessageAlways(b, 3, parts)
	return b
}

func encodeAssistantMessage(m core.Message, currentModelID string) []byte {
	var b []byte
	b = AppendInt32(b, 1, RoleAssistant)

	sameModel := m.Provider == "" || (m.Provider == "xai" && (m.Model == "" || m.Model == currentModelID))

	var (
		allTexts      []string
		partOrder     []int32
		messageTag    string
		reasoningMsgs [][]byte
		toolCallMsgs  [][]byte
	)

	for _, c := range m.Content {
		switch c.Type {
		case "text":
			if c.Text != "" {
				allTexts = append(allTexts, c.Text)
				partOrder = append(partOrder, PartKindText)
			}
			if sameModel && c.TextSignature != "" && messageTag == "" {
				messageTag = c.TextSignature
			}
		case "thinking":
			if !sameModel {
				continue
			}
			meta := decodeThinkingMeta(c.ThinkingSignature)
			// InferenceReasoningPart (inference_pb.js):
			// 1: is_redacted (bool), 2: text (string), 3: signature (string?),
			// 4: redacted_data (string?), 5: model_name (string?), 6: lineage_tag (string?)
			var rp []byte
			rp = AppendBool(rp, 1, c.Redacted || meta.RedactedData != "")
			rp = AppendString(rp, 2, c.Thinking)
			rp = AppendString(rp, 3, meta.Signature)
			rp = AppendString(rp, 4, meta.RedactedData)
			rp = AppendString(rp, 5, meta.ModelName)
			rp = AppendString(rp, 6, meta.LineageTag)
			if len(rp) > 0 {
				reasoningMsgs = append(reasoningMsgs, rp)
				partOrder = append(partOrder, PartKindReasoning)
			}
		case "tool_call":
			// InferenceToolCall (inference_pb.js):
			// 1: tool_call_id (string), 2: tool_name (string),
			// 3: args (google.protobuf.Struct), 4: raw_tool_call_args (string?)
			var tc []byte
			tc = AppendString(tc, 1, c.ToolCallID)
			tc = AppendString(tc, 2, c.ToolName)
			tc = AppendMessageAlways(tc, 3, EncodeStruct(c.Arguments))
			if len(c.Arguments) > 0 {
				if raw, err := json.Marshal(c.Arguments); err == nil {
					tc = AppendString(tc, 4, string(raw))
				}
			}
			toolCallMsgs = append(toolCallMsgs, tc)
			partOrder = append(partOrder, PartKindToolCall)
		}
	}

	if len(allTexts) > 0 {
		b = AppendString(b, 2, strings.Join(allTexts, ""))
	}
	for _, tc := range toolCallMsgs {
		b = AppendMessage(b, 4, tc)
	}
	for _, rp := range reasoningMsgs {
		b = AppendMessage(b, 7, rp)
	}
	for _, kind := range partOrder {
		b = AppendInt32(b, 16, kind)
	}
	for _, txt := range allTexts {
		b = AppendStringAlways(b, 17, txt)
	}
	if messageTag != "" {
		b = AppendString(b, 19, messageTag)
	}
	return b
}

func encodeToolResultPart(m core.Message) []byte {
	var textParts []string
	for _, c := range m.Content {
		if c.Type == "text" && c.Text != "" {
			textParts = append(textParts, c.Text)
		}
	}
	resultStr := strings.Join(textParts, "\n")

	// InferenceToolResultPart (inference_pb.js):
	// 1: tool_call_id (string), 2: tool_name (string), 3: result (google.protobuf.Value), 4: is_error (bool)
	var p []byte
	p = AppendString(p, 1, m.ToolCallID)
	p = AppendString(p, 2, m.ToolName)
	p = AppendMessageAlways(p, 3, EncodeValue(resultStr))
	p = AppendBool(p, 4, m.IsError)
	return p
}

func encodeAgentTool(t core.ToolSpec) ([]byte, error) {
	var params map[string]any
	if len(t.Parameters) > 0 {
		if err := json.Unmarshal(t.Parameters, &params); err != nil {
			return nil, fmt.Errorf("invalid tool parameters schema: %w", err)
		}
	}
	if params == nil {
		params = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	// InferenceAgentTool (inference_pb.js):
	// 1: name (string), 2: description (string), 3: parameters (google.protobuf.Struct)
	var b []byte
	b = AppendString(b, 1, t.Name)
	b = AppendString(b, 2, t.Description)
	b = AppendMessageAlways(b, 3, EncodeStruct(params))
	return b, nil
}

// --- Server response message types and decoders ---

type ServerMessage struct {
	Heartbeat          bool
	RunReady           *RunReady
	InvocationResponse *InvocationResponse
	InvocationEnd      *InvocationEnd
	Seq                uint64
}

type RunReady struct {
	ConfigFingerprint []byte
}

type InvocationResponse struct {
	InvocationID string
	Response     StreamResponse
}

type InvocationEnd struct {
	InvocationID string
	Error        *InvocationError
}

type InvocationError struct {
	Code    int32
	Message string
}

type StreamResponse struct {
	TextPart      *TextStreamPart
	ToolCallPart  *ToolCallStreamPart
	Usage         *UsageInfo
	ExtendedUsage *ExtendedUsageInfo
	Error         *StreamError
	ThinkingPart  *ThinkingStreamPart
	LineageTags   *LineageTagsInfo
}

type TextStreamPart struct {
	Text    string
	IsFinal bool
}

type ThinkingStreamPart struct {
	Text         string
	Signature    string
	IsFinal      bool
	ModelName    string
	RedactedData string
}

type ToolCallStreamPart struct {
	ToolCallID    string
	ToolName      string
	Args          string
	IsComplete    bool
	ToolIndex     int32
	HasToolIndex  bool
	CallSignature string
}

type UsageInfo struct {
	PromptTokens     int32
	CompletionTokens int32
	TotalTokens      int32
}

type ExtendedUsageInfo struct {
	InputTokens      int32
	OutputTokens     int32
	CacheReadTokens  int32
	CacheWriteTokens int32
	ReasoningTokens  int32
}

type StreamError struct {
	Message              string
	Code                 string
	IsInputTokenLimit    bool
	IsOutputTokenLimit   bool
	ErrorType            int32
}

type LineageTagsInfo struct {
	Tags []LineageTag
}

type LineageTag struct {
	MessageIndex  int32
	Tag           string
	ReasoningTags []string
}

// DecodeServerMessage decodes RunInferenceServerMessage (inference_pb.js):
//
//	1:   heartbeat
//	2:   run_ready (RunInferenceRunReady)
//	3:   invocation_response (RunInferenceInvocationResponse)
//	4:   invocation_end (RunInferenceInvocationEnd)
//	100: seq (uint64)
func DecodeServerMessage(b []byte) (ServerMessage, error) {
	var out ServerMessage
	for len(b) > 0 {
		num, wt, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch num {
		case 1: // heartbeat
			m, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			_ = m
			out.Heartbeat = true
			b = b[n:]
		case 2: // run_ready
			m, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			rr, err := decodeRunReady(m)
			if err != nil {
				return out, err
			}
			out.RunReady = &rr
			b = b[n:]
		case 3: // invocation_response
			m, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			ir, err := decodeInvocationResponse(m)
			if err != nil {
				return out, err
			}
			out.InvocationResponse = &ir
			b = b[n:]
		case 4: // invocation_end
			m, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			ie, err := decodeInvocationEnd(m)
			if err != nil {
				return out, err
			}
			out.InvocationEnd = &ie
			b = b[n:]
		case 100: // seq
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.Seq = v
			b = b[n:]
		default:
			n, err := SkipField(b, wt)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func decodeRunReady(b []byte) (RunReady, error) {
	var out RunReady
	for len(b) > 0 {
		num, wt, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch num {
		case 17: // config_fingerprint (bytes)
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.ConfigFingerprint = append([]byte(nil), v...)
			b = b[n:]
		default:
			n, err := SkipField(b, wt)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func decodeInvocationResponse(b []byte) (InvocationResponse, error) {
	var out InvocationResponse
	for len(b) > 0 {
		num, wt, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch num {
		case 1:
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.InvocationID = string(v)
			b = b[n:]
		case 2:
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			sr, err := decodeStreamResponse(v)
			if err != nil {
				return out, err
			}
			out.Response = sr
			b = b[n:]
		default:
			n, err := SkipField(b, wt)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func decodeInvocationEnd(b []byte) (InvocationEnd, error) {
	var out InvocationEnd
	for len(b) > 0 {
		num, wt, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch num {
		case 1:
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.InvocationID = string(v)
			b = b[n:]
		case 2:
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			ie, err := decodeInvocationError(v)
			if err != nil {
				return out, err
			}
			out.Error = &ie
			b = b[n:]
		default:
			n, err := SkipField(b, wt)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func decodeInvocationError(b []byte) (InvocationError, error) {
	var out InvocationError
	for len(b) > 0 {
		num, wt, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch num {
		case 1:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.Code = int32(v)
			b = b[n:]
		case 2:
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.Message = string(v)
			b = b[n:]
		default:
			n, err := SkipField(b, wt)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

// decodeStreamResponse decodes InferenceStreamResponse (inference_pb.js):
//
//	1:  text_part
//	2:  tool_call_part
//	3:  usage
//	5:  extended_usage
//	8:  error
//	9:  thinking_part
//	11: lineage_tags
func decodeStreamResponse(b []byte) (StreamResponse, error) {
	var out StreamResponse
	for len(b) > 0 {
		num, wt, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch num {
		case 1: // text_part
			m, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			tp, err := decodeTextPart(m)
			if err != nil {
				return out, err
			}
			out.TextPart = &tp
			b = b[n:]
		case 2: // tool_call_part
			m, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			tc, err := decodeToolCallPart(m)
			if err != nil {
				return out, err
			}
			out.ToolCallPart = &tc
			b = b[n:]
		case 3: // usage
			m, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			u, err := decodeUsageInfo(m)
			if err != nil {
				return out, err
			}
			out.Usage = &u
			b = b[n:]
		case 5: // extended_usage
			m, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			eu, err := decodeExtendedUsageInfo(m)
			if err != nil {
				return out, err
			}
			out.ExtendedUsage = &eu
			b = b[n:]
		case 8: // error
			m, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			se, err := decodeStreamError(m)
			if err != nil {
				return out, err
			}
			out.Error = &se
			b = b[n:]
		case 9: // thinking_part
			m, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			th, err := decodeThinkingPart(m)
			if err != nil {
				return out, err
			}
			out.ThinkingPart = &th
			b = b[n:]
		case 11: // lineage_tags
			m, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			lt, err := decodeLineageTags(m)
			if err != nil {
				return out, err
			}
			out.LineageTags = &lt
			b = b[n:]
		default:
			n, err := SkipField(b, wt)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func decodeTextPart(b []byte) (TextStreamPart, error) {
	var out TextStreamPart
	for len(b) > 0 {
		num, wt, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch num {
		case 1:
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.Text = string(v)
			b = b[n:]
		case 2:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.IsFinal = v != 0
			b = b[n:]
		default:
			n, err := SkipField(b, wt)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func decodeThinkingPart(b []byte) (ThinkingStreamPart, error) {
	var out ThinkingStreamPart
	for len(b) > 0 {
		num, wt, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch num {
		case 1:
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.Text = string(v)
			b = b[n:]
		case 2:
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.Signature = string(v)
			b = b[n:]
		case 3:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.IsFinal = v != 0
			b = b[n:]
		case 5:
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.ModelName = string(v)
			b = b[n:]
		case 6:
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.RedactedData = string(v)
			b = b[n:]
		default:
			n, err := SkipField(b, wt)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func decodeToolCallPart(b []byte) (ToolCallStreamPart, error) {
	var out ToolCallStreamPart
	for len(b) > 0 {
		num, wt, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch num {
		case 1:
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.ToolCallID = string(v)
			b = b[n:]
		case 2:
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.ToolName = string(v)
			b = b[n:]
		case 3:
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.Args = string(v)
			b = b[n:]
		case 4:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.IsComplete = v != 0
			b = b[n:]
		case 5:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.ToolIndex = int32(v)
			out.HasToolIndex = true
			b = b[n:]
		case 6:
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.CallSignature = string(v)
			b = b[n:]
		default:
			n, err := SkipField(b, wt)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func decodeUsageInfo(b []byte) (UsageInfo, error) {
	var out UsageInfo
	for len(b) > 0 {
		num, wt, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch num {
		case 1:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.PromptTokens = int32(v)
			b = b[n:]
		case 2:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.CompletionTokens = int32(v)
			b = b[n:]
		case 3:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.TotalTokens = int32(v)
			b = b[n:]
		default:
			n, err := SkipField(b, wt)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func decodeExtendedUsageInfo(b []byte) (ExtendedUsageInfo, error) {
	var out ExtendedUsageInfo
	for len(b) > 0 {
		num, wt, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch num {
		case 1:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.InputTokens = int32(v)
			b = b[n:]
		case 2:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.OutputTokens = int32(v)
			b = b[n:]
		case 3:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.CacheReadTokens = int32(v)
			b = b[n:]
		case 4:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.CacheWriteTokens = int32(v)
			b = b[n:]
		case 6:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.ReasoningTokens = int32(v)
			b = b[n:]
		default:
			n, err := SkipField(b, wt)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func decodeStreamError(b []byte) (StreamError, error) {
	var out StreamError
	for len(b) > 0 {
		num, wt, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch num {
		case 1:
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.Message = string(v)
			b = b[n:]
		case 2:
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.Code = string(v)
			b = b[n:]
		case 3:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.IsInputTokenLimit = v != 0
			b = b[n:]
		case 4:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.IsOutputTokenLimit = v != 0
			b = b[n:]
		case 5:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.ErrorType = int32(v)
			b = b[n:]
		default:
			n, err := SkipField(b, wt)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func decodeLineageTags(b []byte) (LineageTagsInfo, error) {
	var out LineageTagsInfo
	for len(b) > 0 {
		num, wt, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch num {
		case 1:
			m, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			tag, err := decodeLineageTag(m)
			if err != nil {
				return out, err
			}
			out.Tags = append(out.Tags, tag)
			b = b[n:]
		default:
			n, err := SkipField(b, wt)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func decodeLineageTag(b []byte) (LineageTag, error) {
	var out LineageTag
	for len(b) > 0 {
		num, wt, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch num {
		case 1:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.MessageIndex = int32(v)
			b = b[n:]
		case 2:
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.Tag = string(v)
			b = b[n:]
		case 3:
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.ReasoningTags = append(out.ReasoningTags, string(v))
			b = b[n:]
		default:
			n, err := SkipField(b, wt)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

// --- DashboardService messages (dashboard_pb.js) ---

// CurrentPeriodUsage is the decoded GetCurrentPeriodUsageResponse.
type CurrentPeriodUsage struct {
	BillingCycleStartMs int64
	BillingCycleEndMs   int64
	Enabled             bool
	HasTotalPercentUsed bool
	TotalPercentUsed    float64
	IncludedSpendCents  int32
	LimitCents          int32
	OnDemandUsedCents   int32
	OnDemandLimitCents  int32
	HasOnDemandLimit    bool
}

// PlanInfo is the decoded GetPlanInfoResponse.PlanInfo.
type PlanInfo struct {
	PlanName               string
	IncludedUsagePeriod    int32 // 1=MONTHLY, 2=WEEKLY
	IncludedUsageResetsMs  int64
	BillingCycleEndMs      int64
}

// EncodeGetCurrentPeriodUsageRequest encodes GetCurrentPeriodUsageRequest:
//
//	1: team_id (int32?)
func EncodeGetCurrentPeriodUsageRequest(teamID int64) []byte {
	if teamID <= 0 {
		return nil
	}
	return AppendInt32(nil, 1, int32(teamID))
}

// DecodeGetCurrentPeriodUsageResponse decodes GetCurrentPeriodUsageResponse:
//
//	1: billing_cycle_start (int64)
//	2: billing_cycle_end (int64)
//	3: plan_usage (PlanUsage: 2 included_spend, 5 limit, 14 total_percent_used double?)
//	4: spend_limit_usage (SpendLimitUsage: 1 total_spend, 5 individual_limit?, 6 individual_used)
//	6: enabled (bool)
func DecodeGetCurrentPeriodUsageResponse(b []byte) (CurrentPeriodUsage, error) {
	var out CurrentPeriodUsage
	for len(b) > 0 {
		num, wt, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch num {
		case 1:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.BillingCycleStartMs = int64(v)
			b = b[n:]
		case 2:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.BillingCycleEndMs = int64(v)
			b = b[n:]
		case 3:
			m, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			if err := decodePlanUsage(m, &out); err != nil {
				return out, err
			}
			b = b[n:]
		case 4:
			m, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			if err := decodeSpendLimitUsage(m, &out); err != nil {
				return out, err
			}
			b = b[n:]
		case 6:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.Enabled = v != 0
			b = b[n:]
		default:
			n, err := SkipField(b, wt)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func decodePlanUsage(b []byte, out *CurrentPeriodUsage) error {
	for len(b) > 0 {
		num, wt, n, err := ConsumeTag(b)
		if err != nil {
			return err
		}
		b = b[n:]
		switch num {
		case 2:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return err
			}
			out.IncludedSpendCents = int32(v)
			b = b[n:]
		case 5:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return err
			}
			out.LimitCents = int32(v)
			b = b[n:]
		case 14:
			v, n, err := ConsumeFixed64(b)
			if err != nil {
				return err
			}
			out.TotalPercentUsed = math.Float64frombits(v)
			out.HasTotalPercentUsed = true
			b = b[n:]
		default:
			n, err := SkipField(b, wt)
			if err != nil {
				return err
			}
			b = b[n:]
		}
	}
	return nil
}

func decodeSpendLimitUsage(b []byte, out *CurrentPeriodUsage) error {
	for len(b) > 0 {
		num, wt, n, err := ConsumeTag(b)
		if err != nil {
			return err
		}
		b = b[n:]
		switch num {
		case 5:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return err
			}
			out.OnDemandLimitCents = int32(v)
			out.HasOnDemandLimit = true
			b = b[n:]
		case 6:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return err
			}
			out.OnDemandUsedCents = int32(v)
			b = b[n:]
		default:
			n, err := SkipField(b, wt)
			if err != nil {
				return err
			}
			b = b[n:]
		}
	}
	return nil
}

// DecodeGetPlanInfoResponse decodes GetPlanInfoResponse:
//
//	1: plan_info (PlanInfo: 1 plan_name, 4 billing_cycle_end?, 6 included_usage_period, 7 included_usage_resets_at?)
func DecodeGetPlanInfoResponse(b []byte) (PlanInfo, error) {
	var out PlanInfo
	for len(b) > 0 {
		num, wt, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch num {
		case 1:
			m, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			if err := decodePlanInfo(m, &out); err != nil {
				return out, err
			}
			b = b[n:]
		default:
			n, err := SkipField(b, wt)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func decodePlanInfo(b []byte, out *PlanInfo) error {
	for len(b) > 0 {
		num, wt, n, err := ConsumeTag(b)
		if err != nil {
			return err
		}
		b = b[n:]
		switch num {
		case 1:
			v, n, err := ConsumeBytes(b)
			if err != nil {
				return err
			}
			out.PlanName = string(v)
			b = b[n:]
		case 4:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return err
			}
			out.BillingCycleEndMs = int64(v)
			b = b[n:]
		case 6:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return err
			}
			out.IncludedUsagePeriod = int32(v)
			b = b[n:]
		case 7:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return err
			}
			out.IncludedUsageResetsMs = int64(v)
			b = b[n:]
		default:
			n, err := SkipField(b, wt)
			if err != nil {
				return err
			}
			b = b[n:]
		}
	}
	return nil
}
