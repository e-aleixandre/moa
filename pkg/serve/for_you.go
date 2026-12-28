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
	// Original is the session's question an owner's question takes to the user,
	// and Missed says why a session's question reached them as it was written:
	// its owner did not handle it. Additive.
	Original *ForYouOriginal `json:"original,omitempty"`
	Missed   *ForYouMissed   `json:"missed,omitempty"`
}

// ForYouOriginal is a session's question as the session wrote it.
type ForYouOriginal struct {
	ID        string   `json:"id"`
	SessionID string   `json:"session_id"`
	Title     string   `json:"title,omitempty"`
	Questions []string `json:"questions"`
}

// ForYouMissed is what the user needs to place a question that was written for
// somebody else: who should have handled it, why it did not, and what the
// session is there to do: the owner's task it is on, or else what its brief
// says it attempts.
type ForYouMissed struct {
	Owner  string `json:"owner"`
	Reason string `json:"reason"` // timeout | quota | error | detached | gone | tap
	Title  string `json:"title,omitempty"`
	TaskID int64  `json:"task_id,omitempty"`
	Work   string `json:"work,omitempty"`
}

// OwnerQuestion is a session's open question that its owner has, for a client
// that only knows the session from the roster.
type OwnerQuestion struct {
	ID    string `json:"id"`
	Owner string `json:"owner"`
	// Raised: the owner asked the user with a question of its own.
	Raised bool `json:"raised,omitempty"`
}

// openQuestions is every open asynchronous question by session: the ones the
// user is asked, and the ones an owner has.
type openQuestions struct {
	user  map[string][]string
	owner map[string]*OwnerQuestion
}

// openQuestionsBySession is best effort: without a question store there is
// nothing open.
func (m *Manager) openQuestionsBySession() openQuestions {
	var out openQuestions
	if m.tasks == nil {
		return out
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	qs, err := m.tasks.AllOpenQuestions(ctx)
	if err != nil || len(qs) == 0 {
		return out
	}
	out.user, out.owner = map[string][]string{}, map[string]*OwnerQuestion{}
	var names map[string]string
	for _, q := range qs {
		if !q.WithOwner() {
			out.user[q.SessionID] = append(out.user[q.SessionID], q.ID)
			continue
		}
		if names == nil {
			names = m.ownerNames()
		}
		out.owner[q.SessionID] = &OwnerQuestion{ID: q.ID, Owner: names[q.OwnerID], Raised: q.OwnerState == tasks.OwnerRaised}
	}
	return out
}

// questionItem is a stored question, open or not, with up to maxThread bytes of
// what was said about it.
func (m *Manager) questionItem(q tasks.Question, thread []tasks.QuestionMessage, maxThread int) ForYouItem {
	item := ForYouItem{
		Kind: "question", ID: q.ID, SessionID: q.SessionID,
		Since: time.UnixMilli(q.AskedAt), Async: true,
		RequiresTap: q.RequiresTap, Questions: q.Questions,
	}
	item.Thread, item.ThreadWaiting = m.questionThreadView(q.SessionID, thread, maxThread)
	item.ThreadFull = threadFull(thread)
	_, item.ThreadOmitted = threadTail(thread, maxThread)
	return item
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
			byID := make(map[string]tasks.Question, len(qs))
			for _, q := range qs {
				byID[q.ID] = q
			}
			for _, q := range qs {
				if q.WithOwner() {
					continue // not asked of the user
				}
				item := m.questionItem(q, threads[q.ID], maxThreadShownBytes)
				item.Replaces = earlier[q.ID]
				if original, ok := byID[q.Raises]; ok {
					item.Original = &ForYouOriginal{ID: original.ID, SessionID: original.SessionID, Title: m.sessionTitle(original.SessionID), Questions: questionTexts(original)}
				}
				if q.OwnerState == tasks.OwnerPassed {
					// It waits for the user since it became theirs.
					item.Since = time.UnixMilli(q.OwnerAt)
					item.Missed = m.missedQuestion(ctx, q)
				}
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
			if p := pending.Permission; p != nil {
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

// missedQuestion places a question its owner did not handle.
func (m *Manager) missedQuestion(ctx context.Context, q tasks.Question) *ForYouMissed {
	out := &ForYouMissed{Owner: m.ownerName(q.OwnerID), Reason: q.OwnerReason, Title: m.sessionTitle(q.SessionID)}
	if conversation := m.ownerSessionOf(q.OwnerID); conversation != "" {
		recs, err := m.tasks.OwnerExecutions(ctx, conversation)
		if err != nil {
			slog.Warn("for you: reading the task of a session failed", "session", q.SessionID, "error", err)
		}
		for _, r := range recs {
			if r.Execution != nil && r.Execution.SessionID == q.SessionID {
				out.TaskID, out.Work = r.ID, r.Title
				return out
			}
		}
	}
	if sess, ok := m.Get(q.SessionID); ok {
		out.Work = sess.info().BriefAttempting
	}
	return out
}

func projectName(cwd string) string {
	if cwd == "" {
		return ""
	}
	return filepath.Base(cwd)
}
