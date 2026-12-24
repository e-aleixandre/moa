package core

import (
	"encoding/json"
	"fmt"
	"strings"
)

// PlanToolWork visits only the prefix before the normal compaction cut. A
// batch is indivisible, even when its results arrived out of order. Resolve
// obsolete state here, not during replay when more turns may have arrived.
func PlanToolWork(msgs []AgentMessage, cut int) PruneSpec {
	work := make(map[string]string)
	latest := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		if IsForYouSnapshot(msgs[i]) {
			latest = i
			break
		}
	}
	old := msgs[:cut]
	for i, m := range old {
		if m.MsgID == "" {
			continue
		}
		if i != latest && stalePrompt(m) {
			work[m.MsgID] = ""
			continue
		}
		if m.Role != "assistant" {
			continue
		}
		results := toolBatch(old[i:])
		if len(results) == 0 {
			// Don't change reasoning attached to a call straddling the cut.
			thinking, call := false, false
			for _, c := range m.Content {
				thinking = thinking || c.Type == "thinking"
				call = call || c.Type == "tool_call"
			}
			if thinking && !call {
				work[m.MsgID] = ""
			}
			continue
		}
		var lines []string
		for _, c := range m.Content {
			if c.Type != "tool_call" {
				continue
			}
			r := results[c.ToolCallID]
			lines = append(lines, fmt.Sprintf("[%s/%s] %s", m.MsgID, r.MsgID, toolTrace(c, r)))
		}
		work[m.MsgID] = strings.Join(lines, "\n")
	}
	return PruneSpec{ToolWork: work}
}

// A new epoch makes the old compaction warning inapplicable. Never use
// text matching: even a verbatim copy in a user's message must survive.
func stalePrompt(m AgentMessage) bool {
	return IsForYouSnapshot(m) || (m.Role == "user" && m.Custom["source"] == "compaction_notice" && m.Custom["internal"] == true)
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

// A reference is a projection-only prune note. The stable ID lets a later
// prune name the block; a compaction must not take it as a new user turn.
func ToolWorkNoteID(first string) string { return "removed-" + first }

func applyToolWork(msgs []AgentMessage, work map[string]string) []AgentMessage {
	out := make([]AgentMessage, 0, len(msgs))
	var first AgentMessage
	var lines []string
	human := false
	flush := func() {
		if len(lines) == 0 {
			return
		}
		note := PruneNoteMessage(PruneFold{NoteMsgID: ToolWorkNoteID(first.MsgID), Timestamp: first.Timestamp,
			Text: "<removed_tool_work>\n[moa] Old tool work. Respect recorded permissions and answers. For [call/result] use history action=read id=<either id>.\n" + strings.Join(lines, "\n") + "\n</removed_tool_work>"})
		note.Custom["internal"] = true
		note.Custom["kind"] = "removed_tool_work"
		if human {
			note.Custom[ColdQuestionKey] = true
		}
		out = append(out, note)
		lines = nil
		human = false
	}
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		text, edit := work[m.MsgID]
		if edit && text == "" && stalePrompt(m) {
			continue
		}
		if edit && m.Role == "assistant" {
			batch := toolBatch(msgs[i:])
			if text != "" && len(batch) == 0 { // Bad/partial batch: leave both sides alone.
				flush()
				out = append(out, m)
				continue
			}
			m.Content = nil
			for _, c := range msgs[i].Content {
				switch c.Type {
				case "thinking":
					continue
				case "tool_call":
					if text != "" {
						continue
					}
				case "text":
					// A Responses item ID may require its original reasoning. Keep
					// the phase and let the adapter mint a fresh, stable message ID.
					if m.Provider == "openai" && c.TextSignature != "" {
						c.TextSignature = phaseOnly(c.TextSignature)
					}
				}
				m.Content = append(m.Content, c)
			}
			if len(m.Content) > 0 {
				flush()
				out = append(out, m)
			}
			if text != "" {
				if len(lines) == 0 {
					first = m
				}
				lines = append(lines, text)
				for _, c := range msgs[i].Content {
					if c.Type == "tool_call" && toolTraceHuman(c, batch[c.ToolCallID]) {
						human = true
					}
				}
				i += len(batch)
			}
			continue
		}
		flush()
		out = append(out, m)
	}
	flush()
	return out
}

func phaseOnly(sig string) string {
	var v struct {
		V     int    `json:"v"`
		Phase string `json:"phase"`
	}
	if json.Unmarshal([]byte(sig), &v) != nil || v.V != 1 || (v.Phase != "commentary" && v.Phase != "final_answer") {
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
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
