package serve

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/history"
	"github.com/e-aleixandre/moa/pkg/recall"
	"github.com/e-aleixandre/moa/pkg/session"
)

const (
	defaultSearchLimit  = 20
	maxSearchLimit      = 50
	defaultAroundWindow = 4
	searchTimeout       = 5 * time.Second
)

type searchMatch struct {
	ID            string `json:"id"`
	Role          string `json:"role"`
	Timestamp     int64  `json:"timestamp,omitempty"`
	Snippet       string `json:"snippet"`
	BeforeCompact bool   `json:"before_compact"`
	Author        string `json:"author,omitempty"`
}

type searchResponse struct {
	Matches []searchMatch `json:"matches"`
	Total   int           `json:"total"`
	HasMore bool          `json:"has_more"`
}

type aroundMessage struct {
	ID        string `json:"id"`
	Role      string `json:"role"`
	Timestamp int64  `json:"timestamp,omitempty"`
	Text      string `json:"text"`
	Target    bool   `json:"target"`
	Author    string `json:"author,omitempty"`
}

// author is the owner agent's name for a user message an owner sent.
func author(source, ownerName string) string {
	switch source {
	case "owner":
		return ownerName
	case core.SourceRemoteMCP:
		return "Via " + ownerName
	}
	return ""
}

// transcriptVisitor reads a session's original transcript, the one the
// history tool searches: the live runtime's when loaded, else the saved file
// opened read-only. compactionID is the latest compaction marker of the branch.
func (m *Manager) transcriptVisitor(id string) (visit history.Visitor, compactionID string, err error) {
	if sess, ok := m.Get(id); ok {
		if sess.runtime == nil || sess.runtime.Context() == nil {
			return nil, "", ErrNotFound
		}
		sctx := sess.runtime.Context()
		if sctx.Tree != nil {
			compactionID = sctx.Tree.LastCompactionID()
		}
		return func(fn func(*core.AgentMessage)) error {
			sctx.VisitTranscript(fn)
			return nil
		}, compactionID, nil
	}
	saved, _, err := session.FindSessionReadOnly(m.sessionBaseDir, id)
	if err != nil {
		return nil, "", err
	}
	if len(saved.Entries) == 0 {
		msgs := saved.Messages
		return func(fn func(*core.AgentMessage)) error {
			for i := range msgs {
				fn(&msgs[i])
			}
			return nil
		}, "", nil
	}
	tree, err := session.NewTreeFromEntriesRepairing(saved.Entries, saved.LeafID, m.questions.repairer(saved.ID))
	if err != nil {
		return nil, "", err
	}
	return func(fn func(*core.AgentMessage)) error {
		tree.VisitTranscript(fn)
		return nil
	}, tree.LastCompactionID(), nil
}

func isNotFound(err error) bool {
	return errors.Is(err, ErrNotFound) || errors.Is(err, session.ErrNotFound)
}

// handleSessionSearch searches one session's messages, newest first.
func handleSessionSearch(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		if q == "" {
			http.Error(w, "q is required", http.StatusBadRequest)
			return
		}
		if len(q) > history.MaxQueryBytes {
			http.Error(w, "q is too long", http.StatusBadRequest)
			return
		}
		limit, ok := parseLimit(w, r, defaultSearchLimit, maxSearchLimit)
		if !ok {
			return
		}
		visit, compactionID, err := m.transcriptVisitor(r.PathValue("id"))
		if isNotFound(err) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, "history unavailable", http.StatusConflict)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), searchTimeout)
		defer cancel()
		res, err := history.Search(ctx, visit, history.Query{Text: q, Limit: limit, CompactionID: compactionID})
		if err != nil {
			if ctx.Err() != nil {
				http.Error(w, "search timed out", http.StatusGatewayTimeout)
				return
			}
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		out := searchResponse{Matches: make([]searchMatch, 0, len(res.Matches)), Total: res.Total, HasMore: res.Total > len(res.Matches)}
		for _, h := range res.Matches {
			out.Matches = append(out.Matches, searchMatch{ID: h.ID, Role: h.Role, Timestamp: h.Timestamp, Snippet: h.Snippet, BeforeCompact: h.BeforeCompact, Author: author(h.Source, h.OwnerName)})
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// handleSessionSearchAround returns the conversation around one message.
func handleSessionSearchAround(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		if id == "" {
			http.Error(w, "id is required", http.StatusBadRequest)
			return
		}
		before, ok := parseWindow(w, r, "before")
		if !ok {
			return
		}
		after, ok := parseWindow(w, r, "after")
		if !ok {
			return
		}
		visit, _, err := m.transcriptVisitor(r.PathValue("id"))
		if isNotFound(err) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, "history unavailable", http.StatusConflict)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), searchTimeout)
		defer cancel()
		items, err := history.Around(ctx, visit, id, before, after)
		if err != nil {
			if ctx.Err() != nil {
				http.Error(w, "search timed out", http.StatusGatewayTimeout)
				return
			}
			http.Error(w, "message not found", http.StatusNotFound)
			return
		}
		out := make([]aroundMessage, 0, len(items))
		for _, it := range items {
			out = append(out, aroundMessage{ID: it.ID, Role: it.Role, Timestamp: it.Timestamp, Text: it.Text, Target: it.Target, Author: author(it.Source, it.OwnerName)})
		}
		writeJSON(w, http.StatusOK, map[string][]aroundMessage{"messages": out})
	}
}

// parseLimit reads the optional limit query parameter, answering 400 itself
// when it is not an integer in 1..max.
func parseLimit(w http.ResponseWriter, r *http.Request, def, hi int) (int, bool) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return def, true
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < 1 || v > hi {
		http.Error(w, "invalid limit", http.StatusBadRequest)
		return 0, false
	}
	return v, true
}

func parseWindow(w http.ResponseWriter, r *http.Request, key string) (int, bool) {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return defaultAroundWindow, true
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < 0 {
		http.Error(w, "invalid "+key, http.StatusBadRequest)
		return 0, false
	}
	return min(v, 20), true
}

const (
	defaultGlobalSearchLimit = 20
	maxGlobalSearchLimit     = 40
	// minGlobalQueryRunes: a single character matches too much to be a search.
	minGlobalQueryRunes = 2
)

type globalSearchMatch struct {
	SessionID    string `json:"session_id"`
	SessionTitle string `json:"session_title"`
	CWD          string `json:"cwd,omitempty"`
	OwnerID      string `json:"owner_id,omitempty"`
	OwnerName    string `json:"owner_name,omitempty"`
	MessageID    string `json:"message_id"`
	Role         string `json:"role"`
	Timestamp    int64  `json:"timestamp,omitempty"`
	Snippet      string `json:"snippet"`
}

type globalSearchResponse struct {
	Matches []globalSearchMatch `json:"matches"`
	HasMore bool                `json:"has_more"`
}

// handleGlobalMessageSearch searches the messages of every session (or of one
// project), newest first. Only readable=1 restricts matches to conversation text.
func handleGlobalMessageSearch(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if m.recall == nil {
			// Not an empty result: "nothing found" would be a false answer.
			http.Error(w, "search is not available on this server", http.StatusServiceUnavailable)
			return
		}
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		if q == "" {
			http.Error(w, "q is required", http.StatusBadRequest)
			return
		}
		limit, ok := parseLimit(w, r, defaultGlobalSearchLimit, maxGlobalSearchLimit)
		if !ok {
			return
		}
		out := globalSearchResponse{Matches: []globalSearchMatch{}}
		if utf8.RuneCountInString(q) < minGlobalQueryRunes {
			writeJSON(w, http.StatusOK, out)
			return
		}
		query := recall.MessageQuery{Text: q, Limit: limit, Readable: r.URL.Query().Get("readable") == "1"}
		if cwd := r.URL.Query().Get("cwd"); cwd != "" {
			key, ok := m.recall.Project("", cwd)
			if !ok {
				writeJSON(w, http.StatusOK, out)
				return
			}
			query.Keys = []string{key}
		}
		res, err := m.recall.SearchMessages(r.Context(), query)
		if err != nil {
			// Only a rejected query or the deadline gets here: unreadable
			// shards are skipped inside.
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				http.Error(w, "search timed out", http.StatusGatewayTimeout)
				return
			}
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		owners := m.ownersBySession(res.Hits)
		out.HasMore = res.HasMore
		for _, h := range res.Hits {
			title := h.SessionTitle
			if sess, ok := m.Get(h.SessionID); ok {
				if t := sess.title(); t != "" {
					title = t
				}
			}
			match := globalSearchMatch{SessionID: h.SessionID, SessionTitle: title, MessageID: h.MessageID, Role: h.Role, Timestamp: h.Timestamp, Snippet: h.Snippet}
			if query.Readable {
				match.CWD = h.CWD
			}
			if own, ok := owners[h.SessionID]; ok {
				match.OwnerID, match.OwnerName = own.ID, own.Name
			}
			out.Matches = append(out.Matches, match)
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// ownersBySession maps the owner conversations among hits to their owner. A
// failing owner store only leaves them unlabelled.
func (m *Manager) ownersBySession(hits []recall.MessageHit) map[string]OwnerInfo {
	wanted := false
	for _, h := range hits {
		if h.Kind == session.KindOwner {
			wanted = true
			break
		}
	}
	if !wanted {
		return nil
	}
	owners, err := m.ListOwners()
	if err != nil {
		return nil
	}
	out := make(map[string]OwnerInfo, len(owners))
	for _, o := range owners {
		if o.SessionID != "" {
			out[o.SessionID] = o
		}
	}
	return out
}
