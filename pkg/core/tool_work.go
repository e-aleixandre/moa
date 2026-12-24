package core

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
)

// PlanToolWork visits only the prefix before the normal compaction cut. A
// batch is indivisible, even when its results arrived out of order.
func PlanToolWork(old []AgentMessage) PruneSpec {
	work := make(map[string]string)
	for i, m := range old {
		if m.Role != "assistant" || m.MsgID == "" {
			continue
		}
		results := toolBatch(old[i:])
		if len(results) == 0 {
			continue
		}
		var lines []string
		for _, c := range m.Content {
			if c.Type != "tool_call" {
				continue
			}
			r := results[c.ToolCallID]
			lines = append(lines, fmt.Sprintf("[history read: call=%s result=%s] %s", m.MsgID, r.MsgID, toolTrace(c, r)))
		}
		if len(work) == 0 {
			lines = append([]string{"[moa] Old tool work removed. To recover a call or its result use history action=read id=<id>."}, lines...)
		}
		work[m.MsgID] = strings.Join(lines, "\n")
	}
	return PruneSpec{ToolWork: work}
}

// Check the pairings on replay too: a partial or malformed batch must never
// lose one side. A later boundary may have removed the batch altogether.
func toolBatch(msgs []AgentMessage) map[string]Message {
	var results map[string]Message
	for _, r := range msgs[1:] {
		if r.Role != "tool_result" {
			break
		}
		if r.ToolCallID == "" || r.MsgID == "" {
			return nil
		}
		if results == nil {
			results = make(map[string]Message)
		}
		if _, ok := results[r.ToolCallID]; ok {
			return nil
		}
		results[r.ToolCallID] = r.Message
	}
	seen := map[string]bool{}
	for _, c := range msgs[0].Content {
		if c.Type != "tool_call" {
			continue
		}
		if _, ok := results[c.ToolCallID]; !ok || seen[c.ToolCallID] {
			return nil
		}
		seen[c.ToolCallID] = true
	}
	if len(seen) != len(results) {
		return nil
	}
	return results
}

func applyToolWork(msgs []AgentMessage, work map[string]string) []AgentMessage {
	out := make([]AgentMessage, 0, len(msgs))
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		if text := work[m.MsgID]; m.Role == "assistant" && text != "" {
			if n := len(toolBatch(msgs[i:])); n > 0 {
				m.Content = nil
				for _, c := range msgs[i].Content {
					if c.Type == "tool_call" && c.ToolName == "ask_user" {
						// A blocking reply was a result, not a separate user message.
						// Keep the same protection when a later model prune sees it.
						m.Custom = maps.Clone(m.Custom)
						if m.Custom == nil {
							m.Custom = make(map[string]any)
						}
						m.Custom[ColdQuestionKey] = true
					}
					if c.Type != "tool_call" && c.Type != "thinking" {
						m.Content = append(m.Content, c)
					}
				}
				m.Content = append(m.Content, TextContent(text))
				i += n
			}
		}
		out = append(out, m)
	}
	return out
}

// Questions (including legacy blocking answers), assignments and task writes
// may be the only copy of a constraint, or of the ID returned on creation.
// Keep those exchanges literal. Reads and listings are recoverable by ID.
func toolTrace(c Content, r Message) string {
	action, _ := c.Arguments["action"].(string)
	keep := false
	switch c.ToolName {
	case "ask_user", "request_call", "converse", "subagent", "subagent_steer":
		keep = true
	case "tasks":
		// tasks get returns the thread and completion note. Don't copy
		// every progress log back into the context.
		keep = action == "create" || action == "ask" || action == "send" || action == "update" || action == "claim"
	case "sessions":
		// The prompt itself is also a message in the child. Keep the
		// receipt: it names the new session, linked task, pending question
		// or refusal. A send is not evidence that the child received it.
		keep = action == "answer" || r.IsError
		if action == "send" && (len(r.Content) == 0 || !strings.HasPrefix(r.Content[0].Text, "Sent to ")) {
			// A queued steer may not have reached the child's transcript.
			keep = true
		}
	}
	if keep {
		args, _ := json.Marshal(c.Arguments)
		text := c.ToolName + " " + string(args)
		for _, b := range r.Content {
			if b.Type == "text" {
				text += "\n" + c.ToolName + " result: " + b.Text
			}
		}
		return text
	}
	var fields []string
	for _, key := range []string{"action", "path", "id", "session_id", "title", "to", "query", "command", "url", "name"} {
		v := c.Arguments[key]
		if v == nil || v == "" {
			continue
		}
		limit := 60
		if key == "command" || key == "title" {
			limit = 90
		}
		s := strings.Join(strings.Fields(fmt.Sprint(v)), " ")
		if chars := []rune(s); len(chars) > limit {
			s = string(chars[:limit-1]) + "…"
		}
		fields = append(fields, s)
	}
	trace := c.ToolName + "(" + strings.Join(fields, ", ") + ")"
	if c.ToolName == "sessions" && (action == "new" || action == "send" || action == "close" || action == "stop") {
		for _, b := range r.Content {
			if b.Type == "text" {
				trace += " · " + b.Text
			}
		}
	}
	return trace
}

const ColdQuestionKey = "cold_question"

// ColdReturn is the public quote, never the projected messages or tool data.
type ColdReturn struct {
	BeforeUSD float64 `json:"before_usd,omitempty"`
	AfterUSD  float64 `json:"after_usd,omitempty"`
	CanDrop   bool    `json:"can_drop"`
}

// ColdInputCost prices only the input we know now, not a future reply.
func ColdInputCost(model Model, fast, extended bool, n int) float64 {
	p := model.Pricing
	if p == nil || n <= 0 {
		return 0
	}
	u := Usage{Fast: fast, CacheWrite: n}
	switch model.Provider {
	case "anthropic":
		if extended {
			// Cost normally falls back to the short rate. Don't quote that as
			// the price of an extended write if the catalog doesn't list it.
			rate := p.CacheWrite1h
			for _, tier := range p.Tiers {
				if n >= tier.Threshold {
					rate = tier.CacheWrite1h
				}
			}
			if rate <= 0 {
				return 0
			}
			u.CacheWrite1h = n
		}
	case "openai":
		// Older models have no separate write rate.
		if p.CacheWrite == 0 {
			u.Input = n
			u.CacheWrite = 0
		}
	default:
		return 0
	}
	return p.Cost(u)
}
