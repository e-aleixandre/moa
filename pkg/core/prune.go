package core

import "maps"

// Context pruning (context_mode = "prune") lets the session's own model fold
// closed spans of its context into notes and elide heavy tool outputs, instead
// of handing the whole conversation to a summarizer. Like a trim, a prune is a
// projection rule over the messages, never a deletion: the originals stay in
// the session tree, history and recall.
//
// A PruneSpec stores the exact text that replaced each span and each output.
// Replaying it is a pure substitution, so a later change to the note or
// placeholder format can never rewrite a region pruned by an older build —
// which is what keeps a restored context byte-identical to the one the
// provider saw, and its prefix cache warm.

// Context modes (MoaConfig.ContextMode).
const (
	ContextModeCompact = "compact"
	ContextModePrune   = "prune"
)

// PruneNoteSource is the Custom["source"] of a fold note. Notes exist only in
// the model's context: they are rebuilt from the prune entry and must never be
// persisted as ordinary messages.
const PruneNoteSource = "prune_note"

// PruneFold replaces the messages FromMsgID..ToMsgID (inclusive) with a single
// user message carrying Text.
type PruneFold struct {
	FromMsgID string `json:"from_msg_id"`
	ToMsgID   string `json:"to_msg_id"`
	NoteMsgID string `json:"note_msg_id"`
	Text      string `json:"text"`
	Timestamp int64  `json:"timestamp,omitempty"`
}

// PruneElide replaces the content of one tool result with Text. The message,
// its MsgID and its ToolCallID stay.
type PruneElide struct {
	MsgID string `json:"msg_id"`
	Text  string `json:"text"`
}

// PruneSpec is everything a prune substitutes, in the order it was applied.
type PruneSpec struct {
	// ToolWork maps message IDs to frozen history pointers. An empty
	// value drops an obsolete internal prompt or strips assistant thinking.
	// No edit replaces dialogue or changes its role or ID.
	ToolWork map[string]string `json:"tool_work,omitempty"`
	Folds    []PruneFold       `json:"folds,omitempty"`
	Elides   []PruneElide      `json:"elides,omitempty"`
}

// IsEmpty reports a spec that changes nothing. An empty prune entry is what an
// older build leaves behind when it rewrites a session it does not understand;
// it is ignored.
func (s PruneSpec) IsEmpty() bool {
	return len(s.Folds) == 0 && len(s.Elides) == 0 && len(s.ToolWork) == 0
}

// Clone returns a deep copy.
func (s PruneSpec) Clone() PruneSpec {
	return PruneSpec{
		ToolWork: maps.Clone(s.ToolWork),
		Folds:    append([]PruneFold(nil), s.Folds...),
		Elides:   append([]PruneElide(nil), s.Elides...),
	}
}

// PruneNoteMessage is the message that stands in for a folded span.
func PruneNoteMessage(f PruneFold) AgentMessage {
	return AgentMessage{
		Message: Message{
			Role:      "user",
			MsgID:     f.NoteMsgID,
			Content:   []Content{TextContent(f.Text)},
			Timestamp: f.Timestamp,
		},
		Custom: map[string]any{"source": PruneNoteSource},
	}
}

// IsPruneNote reports whether m is a fold note (a projection artifact).
func IsPruneNote(m AgentMessage) bool {
	return m.Role == "user" && customString(m.Custom, "source") == PruneNoteSource
}

// IsHiddenInternalPrompt reports a user-role message moa adds to the model's
// context but never records in the session tree: the automatic prepare-compact
// instruction and prune notes (rebuilt from their prune entry instead).
func IsHiddenInternalPrompt(m AgentMessage) bool {
	if m.Role != "user" {
		return false
	}
	switch customString(m.Custom, "source") {
	case "prepare_compact", PruneNoteSource:
		return true
	}
	return false
}

// RebuiltOnReload reports whether m comes back, under the same MsgID, in the
// context a session rebuilds from its tree, so a fold can name it as an
// endpoint. The tree rebuilds only LLM roles (session.isLLMRole) and never
// records a hidden internal prompt. A prune note qualifies all the same: its
// prune entry rebuilds it, and so does the compaction summary, which carries
// its boundary's ID.
func RebuiltOnReload(m AgentMessage) bool {
	switch m.Role {
	case "user":
		return !IsHiddenInternalPrompt(m) || IsPruneNote(m)
	case "assistant", "tool_result", "compaction_summary":
		return true
	}
	return false
}

// ApplyPrune returns msgs with spec applied. Both the live prune and the
// reconstruction from the session tree go through it.
//
// A fold whose endpoints are not both present, in order, was cut away by a
// later compaction (everything a compaction keeps is newer than the span) and
// is skipped, like a trim whose watermark disappeared. An elide whose message
// is gone or is not a tool result is skipped too. msgs is not modified.
func ApplyPrune(msgs []AgentMessage, spec PruneSpec) []AgentMessage {
	if len(msgs) == 0 || spec.IsEmpty() {
		return msgs
	}
	if len(spec.ToolWork) > 0 {
		return applyToolWork(msgs, spec.ToolWork)
	}
	out := make([]AgentMessage, len(msgs))
	copy(out, msgs)
	for _, el := range spec.Elides {
		i := indexOfMsgID(out, el.MsgID)
		if i < 0 || out[i].Role != "tool_result" {
			continue
		}
		m := out[i]
		m.Content = []Content{TextContent(el.Text)}
		out[i] = m
	}
	for _, f := range spec.Folds {
		s, e := indexOfMsgID(out, f.FromMsgID), indexOfMsgID(out, f.ToMsgID)
		if s < 0 || e < s {
			continue
		}
		next := make([]AgentMessage, 0, len(out)-(e-s))
		next = append(next, out[:s]...)
		next = append(next, PruneNoteMessage(f))
		next = append(next, out[e+1:]...)
		out = next
	}
	return out
}

// FoldBalanced reports whether msgs[s..e] can be folded without leaving a tool
// call or a tool result whose counterpart is outside the span.
func FoldBalanced(msgs []AgentMessage, s, e int) bool {
	calls := map[string]bool{}
	for i := s; i <= e && i < len(msgs); i++ {
		switch msgs[i].Role {
		case "assistant":
			for _, c := range msgs[i].Content {
				if c.Type == "tool_call" && c.ToolCallID != "" {
					calls[c.ToolCallID] = true
				}
			}
		case "tool_result":
			if !calls[msgs[i].ToolCallID] {
				return false
			}
			delete(calls, msgs[i].ToolCallID)
		}
	}
	return len(calls) == 0
}

// ContextEdit is one trim or prune on a session path. Exactly one is set.
type ContextEdit struct {
	Trim  *TrimSpan
	Prune *PruneSpec
}

// ApplyContextEdits replays trims and prunes in the order they happened, which
// is the order that reproduces the live context by construction. (With the
// current rules the order happens not to change the result: trim elision is a
// static, idempotent function of each message, and a prune's texts are stored
// verbatim. Replaying chronologically keeps that true if either ever stops
// being so.)
//
// Each trim starts where the last applied trim stopped, looked up in the list
// as it stands at that point (0 when a fold removed it) — what PlanTrim does
// live with the agent's watermark. Without prunes this is exactly ApplyTrims.
func ApplyContextEdits(msgs []AgentMessage, edits []ContextEdit) []AgentMessage {
	if len(msgs) == 0 || len(edits) == 0 {
		return msgs
	}
	out := make([]AgentMessage, len(msgs))
	copy(out, msgs)
	prevWM := ""
	for _, ed := range edits {
		switch {
		case ed.Trim != nil:
			span := *ed.Trim
			if span.WatermarkMsgID == "" {
				continue
			}
			wm := indexOfMsgID(out, span.WatermarkMsgID)
			if wm < 0 {
				continue
			}
			start := 0
			if prevWM != "" {
				if i := indexOfMsgID(out, prevWM); i >= 0 {
					start = i
				}
			}
			if wm < start {
				continue
			}
			applyTrimSpan(out, start, wm, span.Version)
			prevWM = span.WatermarkMsgID
		case ed.Prune != nil:
			out = ApplyPrune(out, *ed.Prune)
		}
	}
	return out
}

// PrunePayload is the typed result of a prune event.
type PrunePayload struct {
	ID   string    `json:"id"`
	Spec PruneSpec `json:"spec"`
	PruneTelemetry
}

// PruneAttempt records only rule codes and estimated conversation tokens
// (excluding system and tools). No estimate is available for malformed calls.
type PruneAttempt struct {
	Rejections     []string `json:"rejections,omitempty"`
	TokensAfterEst int      `json:"tokens_after_est,omitempty"`
}

// PruneTelemetry describes one prune turn, accepted or not. It reconstructs
// nothing; it is what lets the prune be compared with compaction.
type PruneTelemetry struct {
	Model          string         `json:"model,omitempty"`
	TokensBefore   int            `json:"tokens_before,omitempty"`
	TokensAfterEst int            `json:"tokens_after_est,omitempty"`
	Attempts       int            `json:"attempts,omitempty"`
	TargetTokens   int            `json:"target_tokens,omitempty"`   // conversation only, shared by all attempts
	AttemptDetails []PruneAttempt `json:"attempt_details,omitempty"` // includes the free correction
	FreeRetries    int            `json:"free_retries,omitempty"`
	Outlines       int            `json:"outlines,omitempty"`
	Calls          int            `json:"calls,omitempty"`
	Rejections     []string       `json:"rejections,omitempty"` // rule codes, one per rejection
	Usage          *Usage         `json:"usage,omitempty"`
	DurationMS     int64          `json:"duration_ms,omitempty"`
	// Reason is set when the prune was not applied (PruneFallback*).
	Reason string `json:"reason,omitempty"`

	// Manual distinguishes a cold return from an automatic model prune.
	Manual bool `json:"manual,omitempty"`
}

// Clone returns a deep copy.
func (t PruneTelemetry) Clone() PruneTelemetry {
	c := t
	c.Rejections = append([]string(nil), t.Rejections...)
	c.AttemptDetails = append([]PruneAttempt(nil), t.AttemptDetails...)
	for i, a := range t.AttemptDetails {
		c.AttemptDetails[i].Rejections = append([]string(nil), a.Rejections...)
	}
	if t.Usage != nil {
		u := *t.Usage
		c.Usage = &u
	}
	return c
}

// Why a prune fell back to compaction.
const (
	PruneFallbackInfeasible    = "infeasible"
	PruneFallbackInvalid       = "invalid"
	PruneFallbackProviderError = "provider_error"
	PruneFallbackNoGain        = "no_gain"
)
