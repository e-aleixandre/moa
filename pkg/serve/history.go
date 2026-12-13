package serve

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

const (
	defaultHistoryPageSize = 50
	// maxHistoryPageSize matches the init tail, so a jump can load a window
	// as large as the one a session opens with.
	maxHistoryPageSize = initHistoryMaxMessages
)

type historyResponse struct {
	Reactions  []core.Reaction     `json:"reactions,omitempty"`
	Messages   []core.AgentMessage `json:"messages"`
	NextBefore string              `json:"next_before,omitempty"`
	HasMore    bool                `json:"has_more"`
	// Set by ?around= and ?after=, the windows that do not reach the tail.
	NextAfter string `json:"next_after,omitempty"`
	HasNewer  bool   `json:"has_newer"`
}

// handleHistory returns chronological display history in pages. Without a
// cursor, or with ?before=, it pages backwards from the tail; ?around= is a
// window centred on one message (a search result the client jumps to) and
// ?after= pages forwards from such a window back towards the tail. Page size
// is an objective: a page may grow to keep an assistant and its contiguous
// tool results together, but remains bounded for mobile clients.
func handleHistory(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		before, after, around := query.Get("before"), query.Get("after"), query.Get("around")
		cursors := 0
		for _, c := range []string{before, after, around} {
			if c != "" {
				cursors++
			}
		}
		if cursors > 1 {
			http.Error(w, "use only one of before, after and around", http.StatusBadRequest)
			return
		}
		limit := defaultHistoryPageSize
		if raw := r.URL.Query().Get("limit"); raw != "" {
			value, err := strconv.Atoi(raw)
			if err != nil || value < 1 || value > maxHistoryPageSize {
				http.Error(w, "invalid limit", http.StatusBadRequest)
				return
			}
			limit = value
		}
		messages, err := m.historyMessages(r.PathValue("id"))
		if errors.Is(err, ErrNotFound) || errors.Is(err, session.ErrNotFound) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, "history unavailable", http.StatusConflict)
			return
		}
		var res historyResponse
		var ok bool
		switch {
		case around != "":
			res, ok = historyAround(messages, around, limit)
		case after != "":
			res, ok = historyAfter(messages, after, limit)
		default:
			res.Messages, res.NextBefore, res.HasMore, ok = historyPage(messages, before, limit)
		}
		if !ok {
			http.Error(w, "history anchor is no longer on this branch", http.StatusGone)
			return
		}
		if res.Messages == nil {
			res.Messages = []core.AgentMessage{}
		}
		// A reaction can be much newer than the page containing its target.
		targets := make(map[string]bool, len(res.Messages))
		for _, msg := range res.Messages {
			targets[msg.MsgID] = true
		}
		for _, msg := range messages {
			if reaction := core.ReactionFromCustom(msg.Custom); reaction != nil && !msg.IsError && targets[reaction.Target] {
				res.Reactions = append(res.Reactions, *reaction)
			}
		}
		writeJSON(w, http.StatusOK, res)
	}
}

func (m *Manager) historyMessages(id string) ([]core.AgentMessage, error) {
	if sess, ok := m.Get(id); ok {
		return bus.QueryTyped[bus.GetDisplayMessages, []core.AgentMessage](sess.runtime.Bus, bus.GetDisplayMessages{})
	}
	saved, _, err := session.FindSessionReadOnly(m.sessionBaseDir, id)
	if err != nil {
		return nil, err
	}
	if len(saved.Entries) == 0 {
		return saved.Messages, nil
	}
	tree, err := session.NewTreeFromEntriesRepairing(saved.Entries, saved.LeafID, m.questions.repairer(saved.ID))
	if err != nil {
		return nil, err
	}
	return tree.AllMessages(), nil
}

// historyPage returns a chronological page ending before before. An absent
// before selects the tail. A cursor absent from the current branch is invalid.
func historyPage(messages []core.AgentMessage, before string, limit int) ([]core.AgentMessage, string, bool, bool) {
	end := len(messages)
	if before != "" {
		end = -1
		for i, message := range messages {
			if message.MsgID == before {
				end = i
				break
			}
		}
		if end < 0 {
			return nil, "", false, false
		}
	}
	start := max(0, end-limit)
	start = historyPageStart(messages, end, start)
	if start >= end {
		return nil, "", false, true
	}
	page := boundedHistoryRange(messages[start:], end-start, true)
	if start == 0 || page[0].MsgID == "" {
		return page, "", false, true
	}
	return page, page[0].MsgID, true, true
}

func historyIndex(messages []core.AgentMessage, id string) int {
	for i := range messages {
		if messages[i].MsgID == id {
			return i
		}
	}
	return -1
}

// historyPageEnd extends a region's upper boundary over the tool results that
// answer the assistant just inside it, so a window never ends between a call
// and its results.
func historyPageEnd(messages []core.AgentMessage, end int) int {
	for end < len(messages) && messages[end].Role == "tool_result" {
		end++
	}
	return end
}

// historyWindow bounds messages[start:end] and reports the cursors on both
// sides of what it kept.
func historyWindow(messages []core.AgentMessage, start, end int) historyResponse {
	page := boundedHistoryRange(messages[start:], end-start, false)
	res := historyResponse{Messages: page}
	if len(page) == 0 {
		return res
	}
	if start > 0 && page[0].MsgID != "" {
		res.NextBefore, res.HasMore = page[0].MsgID, true
	}
	if last := page[len(page)-1]; start+len(page) < len(messages) && last.MsgID != "" {
		res.NextAfter, res.HasNewer = last.MsgID, true
	}
	return res
}

// historyAround returns about limit messages with id in the middle: half
// before it, the rest from it on. When the aggregate bound would cut the
// window before reaching id (a run of huge messages above it), the window
// starts at id instead, so the message asked for is always in it.
func historyAround(messages []core.AgentMessage, id string, limit int) (historyResponse, bool) {
	target := historyIndex(messages, id)
	if target < 0 {
		return historyResponse{}, false
	}
	start := historyPageStart(messages, target+1, max(0, target-limit/2))
	end := historyPageEnd(messages, min(len(messages), max(target+1, start+limit)))
	res := historyWindow(messages, start, end)
	if start+len(res.Messages) <= target {
		start = historyPageStart(messages, target+1, target)
		res = historyWindow(messages, start, historyPageEnd(messages, min(len(messages), start+limit)))
	}
	return res, true
}

// historyAfter returns up to limit messages after id, in order.
func historyAfter(messages []core.AgentMessage, id string, limit int) (historyResponse, bool) {
	at := historyIndex(messages, id)
	if at < 0 {
		return historyResponse{}, false
	}
	start := at + 1
	if start >= len(messages) {
		return historyResponse{}, true
	}
	return historyWindow(messages, start, historyPageEnd(messages, min(len(messages), start+limit))), true
}
