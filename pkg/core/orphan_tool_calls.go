package core

// DropUnansweredToolCalls returns msgs without the assistant tool_calls that
// have no tool_result in the run of tool_result messages right after them,
// and without results that have no matching call in that batch (including
// late synthetic results and results exposed by a fold). Providers reject both
// halves for good (Anthropic: "tool_use ids were found without tool_result
// blocks immediately after", "unexpected tool_use_id"), so a session that once
// persisted an unanswered call would never recover. It only shapes a request:
// the input slice and the persisted history are left untouched, and when
// there is nothing to drop msgs is returned as-is.
func DropUnansweredToolCalls(msgs []Message) []Message {
	// Match by batch, not globally: a later call may reuse an ID.
	missing := map[int]map[string]bool{}
	orphan := map[int]bool{}
	var pending map[string]bool
	start := -1
	for i, m := range msgs {
		if m.Role == "tool_result" {
			if !pending[m.ToolCallID] {
				orphan[i] = true
			}
			delete(pending, m.ToolCallID)
			continue
		}
		if len(pending) > 0 {
			missing[start] = pending
		}
		pending = nil
		if m.Role == "assistant" {
			start = i
			for _, c := range m.Content {
				if c.Type == "tool_call" {
					if pending == nil {
						pending = map[string]bool{}
					}
					pending[c.ToolCallID] = true
				}
			}
		}
	}
	if len(pending) > 0 {
		missing[start] = pending
	}
	if len(missing) == 0 && len(orphan) == 0 {
		return msgs
	}
	out := make([]Message, 0, len(msgs))
	for i, m := range msgs {
		if orphan[i] {
			continue
		}
		if dropped := missing[i]; dropped != nil {
			kept := make([]Content, 0, len(m.Content))
			for _, c := range m.Content {
				if c.Type == "tool_call" && dropped[c.ToolCallID] {
					continue
				}
				kept = append(kept, c)
			}
			if len(kept) != len(m.Content) {
				m.Content = kept
			}
		}
		out = append(out, m)
	}
	return out
}
