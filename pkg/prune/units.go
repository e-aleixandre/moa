package prune

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// Unit is the granule the model sees: one message, or an assistant message
// together with its tool results.
type Unit struct {
	ID        string `json:"id"`
	Start     int    `json:"start"` // index of the first message
	End       int    `json:"end"`   // one past the last message
	Kind      string `json:"kind"`
	Tok       int    `json:"tok"`
	Human     bool   `json:"human"`
	MsgID     string `json:"msg_id"`
	TS        string `json:"ts"`
	Preview   string `json:"preview"`
	Protected string `json:"protected,omitempty"` // "recent-user" or "open-turn"
	HasOutput bool   `json:"has_output"`
	OutTok    int    `json:"out_tok"`
}

// BuildUnits cuts msgs into units. convTokens is the real size of the
// conversation (without system prompt and tools); unit sizes are estimates
// scaled so they add up to it.
func BuildUnits(msgs []core.AgentMessage, convTokens int, keepRecentHuman int) []Unit {
	est := 0
	for _, m := range msgs {
		est += core.EstimateTokens(m.Message)
	}
	scale := 1.0
	if est > 0 && convTokens > 0 {
		scale = float64(convTokens) / float64(est)
	}
	var us []Unit
	for i := 0; i < len(msgs); {
		m := msgs[i]
		u := Unit{Start: i, MsgID: m.MsgID, TS: tsOf(m), Kind: kindOf(m), Human: isHuman(m)}
		j := i + 1
		if m.Role == "assistant" {
			for j < len(msgs) && msgs[j].Role == "tool_result" {
				j++
			}
			var tools []string
			cnt := map[string]int{}
			for _, c := range m.Content {
				if c.Type == "tool_call" {
					if cnt[c.ToolName] == 0 {
						tools = append(tools, c.ToolName)
					}
					cnt[c.ToolName]++
				}
			}
			var parts []string
			for _, n := range tools {
				if cnt[n] > 1 {
					parts = append(parts, fmt.Sprintf("%s×%d", n, cnt[n]))
				} else {
					parts = append(parts, n)
				}
			}
			if len(parts) > 0 {
				u.Kind = "assistant→" + strings.Join(parts, ",")
			}
			txt := textOf(m.Message)
			if strings.TrimSpace(txt) == "" {
				for _, c := range m.Content {
					if c.Type == "tool_call" {
						a, _ := json.Marshal(c.Arguments)
						txt = c.ToolName + " " + string(a)
						break
					}
				}
			}
			u.Preview = oneLine(txt, 90)
		} else {
			u.Preview = oneLine(textOf(m.Message), 90)
		}
		for k := i; k < j; k++ {
			t := core.EstimateTokens(msgs[k].Message)
			u.Tok += t
			if msgs[k].Role == "tool_result" {
				u.HasOutput = true
				u.OutTok += t
			}
		}
		u.Tok = int(float64(u.Tok) * scale)
		u.OutTok = int(float64(u.OutTok) * scale)
		u.End = j
		u.ID = fmt.Sprintf("u%03d", len(us)+1)
		us = append(us, u)
		i = j
	}
	// Recent user words are untouchable.
	seen := 0
	for k := len(us) - 1; k >= 0 && seen < keepRecentHuman; k-- {
		if us[k].Human {
			us[k].Protected = "recent-user"
			seen++
		}
	}
	// The open turn (from the last user-role message on) stays as it is.
	last := -1
	for k := range us {
		if strings.HasPrefix(us[k].Kind, "USER") || strings.HasPrefix(us[k].Kind, "user-role") {
			last = k
		}
	}
	for k := last; k >= 0 && k < len(us); k++ {
		if us[k].Protected == "" {
			us[k].Protected = "open-turn"
		}
	}
	return us
}

// Texts maps each human unit id to its message text.
func Texts(msgs []core.AgentMessage, us []Unit) map[string]string {
	texts := map[string]string{}
	for _, u := range us {
		if u.Human {
			texts[u.ID] = textOf(msgs[u.Start].Message)
		}
	}
	return texts
}

func oneLine(s string, n int) string {
	return clip(strings.Join(strings.Fields(s), " "), n)
}

func source(m core.AgentMessage) string {
	if s, ok := m.Custom["source"].(string); ok {
		return s
	}
	return ""
}

// isHuman: a message whose words are the user's (typed, or an answer to
// ask_user given by a person). Reports, snapshots, events and notices are
// user-role but not the user's words.
func isHuman(m core.AgentMessage) bool {
	if m.Role != "user" {
		return false
	}
	switch source(m) {
	case "":
		return strings.TrimSpace(textOf(m.Message)) != "" || hasMedia(m.Message)
	case "question_answer", "owner", "remote_mcp":
		return true
	}
	return false
}

func kindOf(m core.AgentMessage) string {
	switch m.Role {
	case "user":
		if isHuman(m) {
			switch source(m) {
			case "question_answer":
				return "USER-answer"
			case "owner":
				return "USER-owner"
			}
			return "USER"
		}
		if s := source(m); s != "" {
			return "user-role:" + s
		}
		return "user-role:empty"
	case "compaction_summary":
		return "prev-summary"
	}
	return m.Role
}

func textOf(m core.Message) string {
	var sb strings.Builder
	for _, c := range m.Content {
		if c.Type == "text" {
			sb.WriteString(c.Text)
		}
	}
	return sb.String()
}

func hasMedia(m core.Message) bool {
	for _, c := range m.Content {
		if c.Type == "image" || c.Type == "document" {
			return true
		}
	}
	return false
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + fmt.Sprintf("…[+%d chars]", len(r)-n)
}

func tsOf(m core.AgentMessage) string {
	if m.Timestamp == 0 {
		return ""
	}
	ts := time.UnixMilli(m.Timestamp)
	if m.Timestamp < 1e12 {
		ts = time.Unix(m.Timestamp, 0)
	}
	return ts.UTC().Format("2006-01-02 15:04")
}

func rawTok(ms []core.AgentMessage) int {
	t := 0
	for _, m := range ms {
		t += core.EstimateTokens(m.Message)
	}
	return t
}

func fmtK(t int) string { return fmt.Sprintf("%.1fK", float64(t)/1000) }
