package session

import (
	"encoding/json"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// EntryType identifies the kind of entry in the session log.
type EntryType string

const (
	EntryMessage    EntryType = "message"
	EntryCompaction EntryType = "compaction"
	EntryTrim       EntryType = "trim"
	// EntryFresh cuts the model's context without a summary. Versions that
	// predate it skip the entry and rebuild the full context.
	EntryFresh  EntryType = "fresh"
	EntryConfig EntryType = "config"
	EntryLabel  EntryType = "label"
	// EntryPrune is a context prune written by the session's own model
	// (context_mode = "prune"). Versions that predate it skip the entry and
	// rebuild the full context.
	EntryPrune EntryType = "prune"
)

// Entry is a single immutable unit in the session log.
// All fields are stored by value to enforce immutability.
type Entry struct {
	ID        string    `json:"id"`
	ParentID  string    `json:"parent_id,omitempty"`
	Timestamp time.Time `json:"ts"`
	Type      EntryType `json:"type"`

	// Type-specific data (only one populated per entry):
	Message    core.AgentMessage `json:"message,omitempty"`
	Compaction CompactionData    `json:"compaction,omitempty"`
	Trim       TrimData          `json:"trim,omitempty"`
	Fresh      FreshData         `json:"fresh,omitempty"`
	Config     ConfigChangeData  `json:"config,omitempty"`
	Label      string            `json:"label,omitempty"`
	Prune      PruneData         `json:"prune,omitzero"`
}

// CompactionData records a non-destructive compaction event.
type CompactionData struct {
	Summary          string   `json:"summary"`
	FirstKeptEntryID string   `json:"first_kept_entry_id"`
	TokensBefore     int      `json:"tokens_before"`
	ReadFiles        []string `json:"read_files,omitempty"`
	ModifiedFiles    []string `json:"modified_files,omitempty"`
	// Summarizer is the optional telemetry of the summarizing call; entries
	// written before it existed load with nil.
	Summarizer *core.CompactionSummarizer `json:"summarizer,omitempty"`
	// PruneFallback is set when this compaction ran because a prune could not
	// be applied (context_mode = "prune"): why, and what the attempt cost.
	PruneFallback *core.PruneTelemetry `json:"prune_fallback,omitempty"`
}

// PruneData records a context prune. Like a trim it is a projection rule, not
// a deletion: Spec holds the exact text that replaced each folded span and
// each elided output, so replaying it is a pure substitution. Telemetry
// reconstructs nothing.
type PruneData struct {
	Spec      core.PruneSpec      `json:"spec"`
	Telemetry core.PruneTelemetry `json:"telemetry"`
}

// IsEmpty reports a prune that changes nothing. An empty prune entry is what
// an older version leaves behind when it rewrites a session it does not fully
// understand; it is ignored.
func (p PruneData) IsEmpty() bool { return p.Spec.IsEmpty() }

// TrimData records a context trim: every eligible tool result between the
// previous trim's watermark and this one was replaced by a placeholder in the
// model's context. The originals stay in the tree — this entry is a projection
// rule, not a deletion.
//
// WatermarkEntryID and ProjectionVersion are the only reconstructive state.
// The version pins the elision rules that produced this region, so a later
// change to the placeholder format cannot rewrite it and break the byte
// identity the provider's prefix cache depends on. The counters are telemetry
// for the UI and the logs; they reconstruct nothing.
type TrimData struct {
	WatermarkEntryID  string `json:"watermark_entry_id"`
	ProjectionVersion int    `json:"projection_version"`
	TokensBefore      int    `json:"tokens_before,omitempty"`
	TokensRemoved     int    `json:"tokens_removed,omitempty"`
	Results           int    `json:"results,omitempty"`
}

// IsEmpty returns true if the TrimData has no watermark (zero value).
func (t TrimData) IsEmpty() bool { return t.WatermarkEntryID == "" }

// FreshData records a "start fresh": from here on the model's context starts
// at FirstKeptEntryID and nothing stands in for what came before. Like a
// compaction boundary, but without a summary. The token counters are
// telemetry; they reconstruct nothing.
type FreshData struct {
	FirstKeptEntryID string `json:"first_kept_entry_id,omitempty"`
	TokensBefore     int    `json:"tokens_before,omitempty"`
	TokensAfter      int    `json:"tokens_after,omitempty"`
}

// IsEmpty returns true if the FreshData has no cut point (zero value). An
// empty fresh entry is ignored: it is what an older version leaves behind when
// it rewrites a session it does not fully understand.
func (f FreshData) IsEmpty() bool { return f.FirstKeptEntryID == "" }

// ConfigChangeData records a configuration change (model, thinking, etc.).
type ConfigChangeData struct {
	Model    string `json:"model,omitempty"`
	Thinking string `json:"thinking,omitempty"`
}

// IsEmpty returns true if the CompactionData has no summary (zero value).
func (c CompactionData) IsEmpty() bool {
	return c.Summary == "" && c.FirstKeptEntryID == ""
}

// IsEmpty returns true if the ConfigChangeData is zero-valued.
func (c ConfigChangeData) IsEmpty() bool {
	return c.Model == "" && c.Thinking == ""
}

// DeepCopyEntry creates a deep copy of an Entry, including all mutable nested data.
func DeepCopyEntry(e Entry) Entry {
	switch e.Type {
	case EntryMessage:
		e.Message = DeepCopyMessage(e.Message)
	case EntryCompaction:
		if e.Compaction.ReadFiles != nil {
			e.Compaction.ReadFiles = append([]string(nil), e.Compaction.ReadFiles...)
		}
		if e.Compaction.ModifiedFiles != nil {
			e.Compaction.ModifiedFiles = append([]string(nil), e.Compaction.ModifiedFiles...)
		}
		e.Compaction.Summarizer = e.Compaction.Summarizer.Clone()
		if e.Compaction.PruneFallback != nil {
			t := e.Compaction.PruneFallback.Clone()
			e.Compaction.PruneFallback = &t
		}
	case EntryPrune:
		e.Prune.Spec = e.Prune.Spec.Clone()
		e.Prune.Telemetry = e.Prune.Telemetry.Clone()
	}
	return e
}

// DeepCopyMessage creates a deep copy of an AgentMessage,
// including Custom map and Content slices with their nested maps.
func DeepCopyMessage(msg core.AgentMessage) core.AgentMessage {
	// Deep copy Content slice
	if msg.Content != nil {
		cc := make([]core.Content, len(msg.Content))
		for i, c := range msg.Content {
			cc[i] = c
			// Deep copy tool_call arguments
			if c.Arguments != nil {
				cc[i].Arguments = deepCopyMap(c.Arguments)
			}
		}
		msg.Content = cc
	}

	// Deep copy Usage
	if msg.Usage != nil {
		u := *msg.Usage
		msg.Usage = &u
	}

	if msg.RateLimit != nil {
		rl := *msg.RateLimit
		msg.RateLimit = &rl
	}

	// Deep copy Custom map
	if msg.Custom != nil {
		msg.Custom = deepCopyMap(msg.Custom)
	}

	return msg
}

// deepCopyMap creates a deep copy of a map[string]any via JSON round-trip.
// This is the safest approach for nested structures.
func deepCopyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	data, err := json.Marshal(m)
	if err != nil {
		// Fallback: shallow copy (shouldn't happen with valid maps)
		cp := make(map[string]any, len(m))
		for k, v := range m {
			cp[k] = v
		}
		return cp
	}
	var cp map[string]any
	if err := json.Unmarshal(data, &cp); err != nil {
		cp = make(map[string]any, len(m))
		for k, v := range m {
			cp[k] = v
		}
	}
	return cp
}
