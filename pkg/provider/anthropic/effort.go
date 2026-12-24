package anthropic

import (
	"strings"

	"github.com/e-aleixandre/moa/pkg/core"
)

const perMessageEffortBeta = "mid-conversation-output-config-2026-07-01"

// requestFacts travels with the exact body that produced a response, including
// on retry. It never retains any of the materialized messages.
type requestFacts struct {
	effort, topLevel string
	perMessage       bool
	retired, sent    int
}

// effortHistory indexes responses by their position AFTER orphan filtering and
// role merging. The preceding wire user turn may contain several tool results
// and a steer. Only the current model's uninterrupted adaptive run is replayable.
type effortHistory struct {
	model     string
	anchor    string
	responses map[int]string
}

func (h *effortHistory) observe(index int, m core.Message) {
	// A local interruption marker is not a response from another model.
	if m.Model == "" {
		return
	}
	if (m.Provider != "" && m.Provider != "anthropic") || m.Effort == "off" || (m.Model != h.model && !core.SameModelIdentity(h.model, m.Model)) {
		h.anchor, h.responses = "", nil
		return
	}
	if m.Effort == "" {
		return
	}
	if h.anchor == "" {
		h.anchor = m.Effort
		h.responses = make(map[int]string)
	}
	h.responses[index] = m.Effort
}

func (ar *anthropicRequest) applyEffort(req core.Request, spec core.AnthropicThinking, history effortHistory) {
	f := &ar.facts
	if ar.OutputConfig == nil {
		f.effort = "off"
		if ar.Thinking != nil && ar.Thinking.Type == "enabled" {
			f.effort = strings.ToLower(req.Options.ThinkingLevel)
			if f.effort == "xhigh" {
				f.effort = "high"
			}
		}
		// Manual budgets can be clamped independently of the selector. Do
		// not diagnose a global effort change from a requested budget alone.
		if spec.Adaptive {
			f.topLevel = f.effort
		}
		return
	}
	requested := ar.OutputConfig.Effort
	f.effort, f.topLevel = requested, requested
	if !spec.PerMessageEffort || history.anchor == "" {
		return
	}
	ar.OutputConfig.Effort = history.anchor
	f.topLevel = history.anchor
	active := history.anchor
	var out []map[string]any
	start := 0
	for i, msg := range ar.Messages {
		if msg["role"] != "user" {
			continue
		}
		level := history.responses[i+1]
		if i == len(ar.Messages)-1 {
			level = requested
		}
		if level == "" || level == active {
			continue
		}
		// A results-only continuation cannot change effort. A merged steer
		// can, but nothing may split a tool_use from its tool_result blocks.
		blocks, _ := msg["content"].([]any)
		results := 0
		for _, raw := range blocks {
			block, _ := raw.(map[string]any)
			if block["type"] == "tool_result" {
				results++
			}
		}
		if results == len(blocks) {
			continue
		}
		pos := i
		if results > 0 {
			pos++
		}
		out = append(out, ar.Messages[start:pos]...)
		out = append(out, map[string]any{"role": "system", "content": []any{}, "output_config": outputConfig{Effort: level}})
		start, active = pos, level
	}
	if out != nil {
		ar.Messages = append(out, ar.Messages[start:]...)
		f.perMessage = true
	}
	f.effort = active
}
