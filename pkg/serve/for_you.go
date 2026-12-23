package serve

import (
	"context"
	"log/slog"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

// ForYouItem is one thing a session is waiting on the user for: an open
// question (asynchronous or blocking), a tool permission or a password. It is
// a read-only view of objects that already exist; every answer goes through
// the session's own endpoints (/ask, /questions/{id}/dismiss, /permission),
// and a password is only ever entered in the session's secure sheet.
type ForYouItem struct {
	Kind      string    `json:"kind"` // question | permission | secret | task_request
	ID        string    `json:"id"`
	SessionID string    `json:"session_id"`
	Since     time.Time `json:"since"`
	// Blocking: the session has stopped until this is answered. An
	// asynchronous question does not block; its session keeps working.
	Blocking    bool               `json:"blocking"`
	Async       bool               `json:"async,omitempty"`
	RequiresTap bool               `json:"requires_tap,omitempty"`
	Questions   []askuser.Question `json:"questions,omitempty"`
	// Permission: the tool and the exact command or arguments it asked for.
	Tool string         `json:"tool,omitempty"`
	Args map[string]any `json:"args,omitempty"`
	// Secret: what the password is for, never a value.
	Label   string `json:"label,omitempty"`
	Command string `json:"command,omitempty"`
	// Task request: an agent's open request of the user (a task in You with a
	// requester). TaskID opens it in Tasks; Title and Description say what is
	// asked. Additive.
	TaskID      int64  `json:"task_id,omitempty"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	// TaskRevision lets the user close or drop the request from here with the
	// tasks API's optimistic check; Project is the requester's directory
	// name, to group old requests. Additive.
	TaskRevision int64  `json:"task_revision,omitempty"`
	Project      string `json:"project,omitempty"`
	// CallAt is when an unanswered asynchronous question calls the user
	// (only while that is pending); CallState is pending, calling or missed.
	// Additive.
	CallAt    *time.Time `json:"call_at,omitempty"`
	CallState string     `json:"call_state,omitempty"`
	// Replaces are the earlier versions of this question: a client reading
	// one of them knows this is what it became. Thread is what was said about
	// it, and ThreadWaiting whether a reply can still come. Additive.
	Replaces      []string        `json:"replaces,omitempty"`
	Thread        []ForYouMessage `json:"thread,omitempty"`
	ThreadWaiting bool            `json:"thread_waiting,omitempty"`
	// ThreadFull: nothing more can be asked about it. ThreadOmitted is how
	// many earlier messages Thread leaves out.
	ThreadFull    bool `json:"thread_full,omitempty"`
	ThreadOmitted int  `json:"thread_omitted,omitempty"`
}

// openQuestionIDsBySession maps each session to its open asynchronous
// questions. Best effort: without a question store there is nothing open.
func (m *Manager) openQuestionIDsBySession() map[string][]string {
	if m.tasks == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	qs, err := m.tasks.AllOpenQuestions(ctx)
	if err != nil || len(qs) == 0 {
		return nil
	}
	out := make(map[string][]string, len(qs))
	for _, q := range qs {
		out[q.SessionID] = append(out[q.SessionID], q.ID)
	}
	return out
}

// ForYou lists everything waiting on the user across every session: what
// stopped a session first, then the rest, each group oldest first. Blocking requests come from the loaded sessions' live state; open
// asynchronous questions come from the question store, so they are listed
// whether or not their session is loaded and survive a restart.
func (m *Manager) ForYou(ctx context.Context) []ForYouItem {
	items := []ForYouItem{}
	if m.tasks != nil {
		if qs, err := m.tasks.AllOpenQuestions(ctx); err == nil && len(qs) > 0 {
			threads, err := m.tasks.OpenQuestionThreads(ctx)
			if err != nil {
				slog.Warn("for you: reading the questions' threads failed", "error", err)
			}
			earlier, err := m.tasks.EarlierVersions(ctx)
			if err != nil {
				slog.Warn("for you: reading the questions' versions failed", "error", err)
			}
			for _, q := range qs {
				item := ForYouItem{
					Kind: "question", ID: q.ID, SessionID: q.SessionID,
					Since: time.UnixMilli(q.AskedAt), Async: true,
					RequiresTap: q.RequiresTap, Questions: q.Questions, Replaces: earlier[q.ID],
				}
				item.Thread, item.ThreadWaiting = m.questionThreadView(q.SessionID, threads[q.ID])
				item.ThreadFull = threadFull(threads[q.ID])
				_, item.ThreadOmitted = threadTail(threads[q.ID], maxThreadShownBytes)
				at, state := questionCallView(q)
				if !at.IsZero() {
					item.CallAt = &at
				}
				item.CallState = state
				items = append(items, item)
			}
		}
	}
	items = append(items, m.openTaskRequests(ctx)...)
	m.mu.RLock()
	loaded := make([]*ManagedSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		if s != nil {
			loaded = append(loaded, s)
		}
	}
	m.mu.RUnlock()
	for _, s := range loaded {
		b := s.runtime.Bus
		if pending, err := bus.QueryTyped[bus.GetPendingApproval, bus.PendingApprovalInfo](b, bus.GetPendingApproval{}); err == nil {
			if a := pending.Ask; a != nil && !a.Async {
				qs := make([]askuser.Question, 0, len(a.Questions))
				for _, q := range a.Questions {
					qs = append(qs, askuser.Question{Text: q.Text, Context: q.Context, Options: q.Options, Multiple: q.Multiple})
				}
				items = append(items, ForYouItem{
					Kind: "question", ID: a.ID, SessionID: s.ID, Since: a.RequestedAt,
					Blocking: true, RequiresTap: a.RequiresTap, Questions: qs,
				})
			}
			for _, p := range pending.Permissions {
				items = append(items, ForYouItem{
					Kind: "permission", ID: p.ID, SessionID: s.ID, Since: p.RequestedAt,
					Blocking: true, Tool: p.ToolName, Args: p.Args,
				})
			}
		}
		if broker := s.runtime.Context().SecretBroker; broker != nil {
			for _, req := range broker.Pending() {
				label := ""
				if len(req.Fields) > 0 {
					label = req.Fields[0].Label
				}
				items = append(items, ForYouItem{
					Kind: "secret", ID: req.ID, SessionID: s.ID, Since: req.RequestedAt,
					Blocking: true, Label: label, Command: req.Command,
				})
			}
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Blocking != items[j].Blocking {
			return items[i].Blocking
		}
		return items[i].Since.Before(items[j].Since)
	})
	return items
}

// handleForYou serves GET /api/for-you: read-only, additive. News that cannot
// be read leaves the field out, so a client keeps what it showed instead of
// emptying it, and the waiting items are still served.
func handleForYou(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body := map[string]any{"items": m.ForYou(r.Context())}
		if news, err := m.listNews(r.Context()); err != nil {
			slog.Warn("for you: reading the news failed", "error", err)
		} else {
			body["news"] = news
		}
		writeJSONConditional(w, r, body)
	}
}

// openTaskRequests are the agents' open requests of the user: tasks in You
// that a session asked (never the user's own notes, scheduled templates or
// tasks between owners, which have their own flow). They do not stop the
// session. Best effort, like the question store.
func (m *Manager) openTaskRequests(ctx context.Context) []ForYouItem {
	if m.tasks == nil {
		return nil
	}
	res, err := m.tasks.List(ctx, tasks.Filter{})
	if err != nil {
		slog.Warn("for you: reading task requests failed", "error", err)
		return nil
	}
	var out []ForYouItem
	for _, t := range res.Tasks {
		if t.Place != tasks.PlaceYou || t.RequesterSessionID == "" || t.Status == tasks.StatusDone ||
			t.When != nil || t.Handoff != nil {
			continue
		}
		out = append(out, ForYouItem{
			Kind: "task_request", ID: "task:" + strconv.FormatInt(t.ID, 10), SessionID: t.RequesterSessionID,
			Since: time.UnixMilli(t.CreatedAt), TaskID: t.ID, Title: t.Title, Description: t.Description,
			TaskRevision: t.Revision, Project: projectName(t.ProjectCWD),
		})
	}
	return out
}

func projectName(cwd string) string {
	if cwd == "" {
		return ""
	}
	return filepath.Base(cwd)
}
