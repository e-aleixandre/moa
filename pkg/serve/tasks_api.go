package serve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

// tasksWatchInterval is how often the change watcher looks at
// PRAGMA data_version. A commit by this process wakes it immediately; this is
// the ceiling on how long a CLI write goes unnoticed.
const tasksWatchInterval = 500 * time.Millisecond

// changeHub fans out invalidations to /api/tasks/ws. Keep one slot per
// topic so a slow socket can't lose a task revision to a roster update.
type changeHub[T any] struct {
	mu      sync.Mutex
	clients map[chan T]struct{}
}

func (h *changeHub[T]) subscribe() (<-chan T, func()) {
	ch := make(chan T, 1)
	h.mu.Lock()
	if h.clients == nil {
		h.clients = make(map[chan T]struct{})
	}
	h.clients[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.clients, ch)
		h.mu.Unlock()
	}
}

func (h *changeHub[T]) broadcast(value T) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.clients {
		// Replace an unread value. The mutex excludes every other sender.
		select {
		case <-ch:
		default:
		}
		ch <- value
	}
}

// startTasksWatcher turns commits by any process into the global tasks_changed
// invalidation. The task database is the authority; the signal carries no state
// a client must trust over a fresh GET.
func (m *Manager) startTasksWatcher(ctx context.Context) {
	if m.tasks == nil {
		return
	}
	done := make(chan struct{})
	m.tasksWatcherDone = done
	go func() {
		defer close(done)
		m.tasks.Watch(ctx, tasksWatchInterval, m.tasksChanged)
	}()
}

// tasksChanged is the watcher's callback for a commit at rev.
func (m *Manager) tasksChanged(rev int64) {
	m.taskHub.broadcast(rev)
	// Agents write notices too (a task sent to another owner, a comment,
	// a close): the dispatcher learns of them here.
	m.notices.nudge()
	// A schedule created or moved by any writer may change the planner's
	// next wake-up.
	m.planner.nudge()
	// Remote MCP watches on For you, news and tasks diff on the same signal.
	m.remoteTasksChanged()
}

// sessionCWD returns the working directory of a live or saved session.
func (m *Manager) sessionCWD(id string) (cwd string, known bool) {
	_, cwd, known = m.sessionProject(id)
	return cwd, known
}

// sessionProject returns the recorded project key and the working directory of
// a live or saved session.
func (m *Manager) sessionProject(id string) (recordedKey, cwd string, known bool) {
	if s, ok := m.Get(id); ok {
		return s.codebaseKey, s.CWD, true
	}
	saved, _ := m.loadSavedSessions()
	for _, sum := range saved {
		if sum.ID == id {
			c, _ := sum.Metadata[session.MetaCWD].(string)
			return session.CodebaseKeyIn(sum.Metadata), c, true
		}
	}
	return "", "", false
}

func writeTaskError(w http.ResponseWriter, err error) {
	var conflict *tasks.ConflictError
	var occConflict *tasks.OccurrenceConflictError
	switch {
	case errors.As(err, &conflict):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "current": conflict.Current})
	case errors.As(err, &occConflict):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "current": occConflict.Current})
	case errors.Is(err, tasks.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, tasks.ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, tasks.ErrForbidden):
		writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
	case errors.Is(err, tasks.ErrSchemaTooNew), errors.Is(err, tasks.ErrUnavailable):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
}

func decodeStrict(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return false
	}
	return true
}

func taskID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid task id"})
		return 0, false
	}
	return id, true
}

func boolQuery(r *http.Request, key string) bool {
	v := r.URL.Query().Get(key)
	return v == "1" || v == "true"
}

func handleListTasks(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		includeOwners := boolQuery(r, "include_owners")
		f := tasks.Filter{
			ProjectKey:      r.URL.Query().Get("project"),
			IncludeAgents:   boolQuery(r, "include_agents"),
			IncludeArchived: boolQuery(r, "include_archived"),
		}
		if includeOwners && !f.IncludeAgents {
			f.AgentSessions = m.ownerSessionIDs()
		}
		if boolQuery(r, "summary") {
			res, err := m.summaryTasks(r.Context(), f)
			if err != nil {
				writeTaskError(w, err)
				return
			}
			writeJSONConditional(w, r, res)
			return
		}
		if f.ProjectKey != "" {
			res, err := m.listTasks(r.Context(), f)
			if err != nil {
				writeTaskError(w, err)
				return
			}
			writeJSONConditional(w, r, res)
			return
		}
		variant := strconv.FormatBool(f.IncludeAgents) + "|" + strconv.FormatBool(includeOwners) + "|" + strconv.FormatBool(f.IncludeArchived)
		since := strings.TrimSpace(r.Header.Get("X-Moa-Tasks-Since"))
		tracker := m.tasksListTracker(variant)
		var res tasks.ListResult
		_, syncRev, upserted, deleted, isDelta, err := tracker.observe(r.Context(), since, func() ([]tasks.Record, error) {
			var listErr error
			res, listErr = m.listTasks(r.Context(), f)
			return res.Tasks, listErr
		})
		if err != nil {
			if r.Context().Err() != nil {
				return
			}
			writeTaskError(w, err)
			return
		}
		w.Header().Set("X-Moa-Tasks-Rev", syncRev)
		w.Header().Add("Vary", "X-Moa-Tasks-Since")
		if isDelta {
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, tasksListDelta{
				Delta:    true,
				SyncRev:  syncRev,
				Revision: res.Revision,
				Counts:   res.Counts,
				Upserted: upserted,
				Deleted:  deleted,
			})
			return
		}
		writeJSONConditional(w, r, res)
	}
}

const maxTaskTitleIDs = 200

func handleTaskTitles(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw := strings.TrimSpace(r.URL.Query().Get("ids"))
		var ids []int64
		if raw != "" {
			seen := make(map[int64]struct{})
			for _, part := range strings.Split(raw, ",") {
				id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
				if err != nil || id <= 0 {
					continue
				}
				if _, dup := seen[id]; dup {
					continue
				}
				seen[id] = struct{}{}
				ids = append(ids, id)
				if len(ids) >= maxTaskTitleIDs {
					break
				}
			}
		}
		titles, err := m.tasks.Titles(r.Context(), ids)
		if err != nil {
			writeTaskError(w, err)
			return
		}
		out := make(map[string]string, len(titles))
		for id, title := range titles {
			out[strconv.FormatInt(id, 10)] = title
		}
		writeJSON(w, http.StatusOK, map[string]any{"titles": out})
	}
}

func handleGetTask(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := taskID(w, r)
		if !ok {
			return
		}
		rec, err := m.tasks.Get(r.Context(), id)
		if err != nil {
			writeTaskError(w, err)
			return
		}
		notices, err := m.tasks.TaskNotices(r.Context(), id, noticeDetailLimit)
		if err != nil {
			writeTaskError(w, err)
			return
		}
		if notices == nil {
			notices = []tasks.Notice{}
		}
		detail := taskDetail{Record: rec, Recipient: m.noticeRecipientOf(rec), Notices: notices}
		if rec.When != nil {
			before, _ := strconv.ParseInt(r.URL.Query().Get("runs_before"), 10, 64)
			runs, err := m.tasks.Runs(r.Context(), id, before, runsPageSize)
			if err != nil {
				writeTaskError(w, err)
				return
			}
			if runs == nil {
				runs = []tasks.Occurrence{}
			}
			detail.Runs = &runs
			decisions, err := m.tasks.LateRuns(r.Context(), id)
			if err != nil {
				writeTaskError(w, err)
				return
			}
			if decisions == nil {
				decisions = []tasks.Occurrence{}
			}
			detail.Decisions = &decisions
		}
		writeJSON(w, http.StatusOK, detail)
	}
}

// taskDetail is the owner's task view: the task, who a gesture would notify
// now, and what the latest notices did.
type taskDetail struct {
	tasks.Record
	Recipient *noticeRecipient `json:"recipient,omitempty"`
	Notices   []tasks.Notice   `json:"notices"`
	// Runs is a template's history, newest first (a page of runsPageSize;
	// runs_before pages back). Ordinary tasks have none.
	Runs *[]tasks.Occurrence `json:"runs,omitempty"`
	// Decisions are every run of a template waiting for the owner's Run or
	// Skip (state late), oldest first, whatever Runs page they fall on.
	Decisions *[]tasks.Occurrence `json:"decisions,omitempty"`
}

// handleDeliverNotice is "Wake now" / "Retry" on a notice that has not
// reached its session.
func handleDeliverNotice(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if m.notices == nil {
			writeTaskError(w, tasks.ErrUnavailable)
			return
		}
		n, err := m.notices.deliverNow(r.Context(), r.PathValue("id"))
		switch {
		case errors.Is(err, errNoticeSettled):
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "notice": n})
		case err != nil:
			writeTaskError(w, err)
		default:
			writeJSON(w, http.StatusOK, n)
		}
	}
}

// handleSessionTasks serves the checklist and requests of one session, live or
// saved: the projection Pulse and the session panel read, from the database.
func handleSessionTasks(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if _, known := m.sessionCWD(id); !known {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		checklist, err := m.tasks.Checklist(r.Context(), id)
		if err != nil {
			writeTaskError(w, err)
			return
		}
		requests, err := m.tasks.Requests(r.Context(), id)
		if err != nil {
			writeTaskError(w, err)
			return
		}
		if checklist == nil {
			checklist = []tasks.Task{}
		}
		if requests == nil {
			requests = []tasks.Task{}
		}
		scheduled, err := m.sessionScheduled(r.Context(), id)
		if err != nil {
			writeTaskError(w, err)
			return
		}
		// An owner's Tasks show what every session of its project scheduled,
		// so nothing runs in the project without the user seeing it there.
		if scheduled, err = m.withProjectScheduled(r.Context(), id, scheduled); err != nil {
			writeTaskError(w, err)
			return
		}
		if scheduled == nil {
			scheduled = []tasks.Record{}
		}
		writeJSONConditional(w, r, map[string]any{"checklist": checklist, "requests": requests, "scheduled": scheduled})
	}
}

// sessionProjectKey is projectKey for a session, whose recorded key wins over
// its directory (core.SessionCodebaseKey).
func (m *Manager) sessionProjectKey(recordedKey, cwd string) string {
	if recordedKey != "" {
		return recordedKey
	}
	return m.projectKey(cwd)
}

func (m *Manager) projectKey(cwd string) string {
	if v, ok := m.projectKeys.Load(cwd); ok {
		return v.(string)
	}
	key := core.CodebaseKey(cwd)
	m.projectKeys.Store(cwd, key)
	return key
}

// taskProject is a backlog the owner can pick, with every directory the
// server knows that belongs to it, so the client can put each session under
// its project (worktrees of one repository share a key).
type taskProject struct {
	Key  string   `json:"key"`
	CWD  string   `json:"cwd,omitempty"`
	CWDs []string `json:"cwds,omitempty"`
}

// taskProjectList is every project the owner can pick, with the directories
// this server knows for it: the projects of stored tasks, then the working
// directories of the live and saved sessions.
func (m *Manager) taskProjectList(ctx context.Context) ([]taskProject, error) {
	known, err := m.tasks.TaskProjects(ctx)
	if err != nil {
		return nil, err
	}
	index := map[string]int{}
	out := []taskProject{}
	add := func(p tasks.Project) *taskProject {
		if p.Key == "" {
			return nil
		}
		if i, ok := index[p.Key]; ok {
			return &out[i]
		}
		index[p.Key] = len(out)
		out = append(out, taskProject{Key: p.Key, CWD: p.CWD})
		return &out[len(out)-1]
	}
	for _, p := range known {
		add(p)
	}
	cwds := map[string]bool{}
	m.mu.RLock()
	for _, s := range m.sessions {
		if s != nil && s.CWD != "" {
			cwds[s.CWD] = true
		}
	}
	m.mu.RUnlock()
	saved, _ := m.loadSavedSessions()
	for _, sum := range saved {
		if c, _ := sum.Metadata[session.MetaCWD].(string); c != "" {
			cwds[c] = true
		}
	}
	sorted := make([]string, 0, len(cwds))
	for cwd := range cwds {
		sorted = append(sorted, cwd)
	}
	sort.Strings(sorted)
	for _, cwd := range sorted {
		if p := add(tasks.Project{Key: m.projectKey(cwd), CWD: cwd}); p != nil {
			p.CWDs = append(p.CWDs, cwd)
		}
	}
	return out, nil
}

func handleTaskProjects(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out, err := m.taskProjectList(r.Context())
		if err != nil {
			writeTaskError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"projects": out})
	}
}

type createTaskBody struct {
	Title             string               `json:"title"`
	Description       string               `json:"description"`
	Place             tasks.Place          `json:"place"`
	Status            string               `json:"status"`
	ProjectKey        string               `json:"project_key"`
	ProjectCWD        string               `json:"project_cwd"`
	AssigneeSessionID string               `json:"assignee_session_id"`
	Subtasks          []tasks.SubtaskInput `json:"subtasks"`
	WaitsFor          []int64              `json:"waits_for"`
	Notify            *bool                `json:"notify"`  // assigning always notifies; accepted for symmetry with PATCH
	Deliver           string               `json:"deliver"` // "wake" | "hold" for a saved assignee; absent means hold
	scheduleFields
}

func handleCreateTask(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var b createTaskBody
		if !decodeStrict(w, r, &b) {
			return
		}
		in := tasks.CreateInput{
			Title: b.Title, Description: b.Description, Place: b.Place, Status: b.Status,
			ProjectKey: b.ProjectKey, ProjectCWD: b.ProjectCWD, AssigneeSessionID: b.AssigneeSessionID,
			Subtasks: b.Subtasks, WaitsFor: b.WaitsFor, Deliver: b.Deliver,
		}
		def, err := m.scheduleFromBody(b.scheduleFields, nil)
		if err != nil {
			writeTaskError(w, err)
			return
		}
		if def != nil {
			if b.Notify != nil && *b.Notify {
				writeTaskError(w, badRequest("a scheduled task is not notified when it is created"))
				return
			}
			in.Schedule = def
			if in.ProjectKey == "" && in.ProjectCWD == "" {
				in.ProjectCWD = m.templateProject(def)
			}
		}
		if b.Place == tasks.PlaceAgent && def == nil {
			key, cwd, known := m.sessionProject(b.AssigneeSessionID)
			if !known {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown assignee session"})
				return
			}
			// The project comes from the session's persisted directory, never
			// from whatever the browser happens to be looking at.
			in.ProjectKey, in.ProjectCWD = key, cwd
		}
		rec, err := m.tasks.Create(r.Context(), in)
		if err != nil {
			writeTaskError(w, err)
			return
		}
		m.notices.nudge()
		m.planner.nudge()
		writeJSON(w, http.StatusCreated, rec)
	}
}

type patchTaskBody struct {
	Revision          int64                 `json:"revision"`
	Title             *string               `json:"title"`
	Description       *string               `json:"description"`
	Status            *string               `json:"status"`
	Place             *tasks.Place          `json:"place"`
	ProjectKey        *string               `json:"project_key"`
	ProjectCWD        *string               `json:"project_cwd"`
	AssigneeSessionID *string               `json:"assignee_session_id"`
	CompletionNote    *string               `json:"completion_note"`
	Outcome           *string               `json:"outcome"` // done | cant_do, tasks between owners only
	Subtasks          *[]tasks.SubtaskInput `json:"subtasks"`
	WaitsFor          *[]int64              `json:"waits_for"`
	Notify            *bool                 `json:"notify"`  // "Save and notify"
	Deliver           string                `json:"deliver"` // "wake" | "hold" for a saved recipient; absent means hold
	scheduleFields
}

func handlePatchTask(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := taskID(w, r)
		if !ok {
			return
		}
		var b patchTaskBody
		if !decodeStrict(w, r, &b) {
			return
		}
		p := tasks.Patch{
			Title: b.Title, Description: b.Description, Status: b.Status, Place: b.Place,
			ProjectKey: b.ProjectKey, ProjectCWD: b.ProjectCWD, AssigneeSessionID: b.AssigneeSessionID,
			CompletionNote: b.CompletionNote, Outcome: b.Outcome, Subtasks: b.Subtasks, WaitsFor: b.WaitsFor,
			Notify: b.Notify != nil && *b.Notify, Deliver: b.Deliver,
		}
		if b.present() {
			cur, err := m.tasks.Get(r.Context(), id)
			if err != nil {
				writeTaskError(w, err)
				return
			}
			def, err := m.scheduleFromBody(b.scheduleFields, &cur)
			if err != nil {
				writeTaskError(w, err)
				return
			}
			p.Schedule = def
		}
		if b.AssigneeSessionID != nil && *b.AssigneeSessionID != "" {
			if _, known := m.sessionCWD(*b.AssigneeSessionID); !known {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown assignee session"})
				return
			}
		}
		if b.AssigneeSessionID != nil || b.ProjectKey != nil || b.ProjectCWD != nil || b.Place != nil && *b.Place == tasks.PlaceAgent {
			cur, err := m.tasks.Get(r.Context(), id)
			if err != nil {
				writeTaskError(w, err)
				return
			}
			if b.Place != nil && *b.Place == tasks.PlaceAgent || b.Place == nil && cur.Place == tasks.PlaceAgent {
				assignee := cur.AssigneeSessionID
				if b.AssigneeSessionID != nil {
					assignee = *b.AssigneeSessionID
				}
				if assignee != "" {
					key, cwd, known := m.sessionProject(assignee)
					if !known {
						writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown assignee session"})
						return
					}
					// An assigned task always belongs to the target session's project.
					p.ProjectKey, p.ProjectCWD = nil, &cwd
					if key != "" {
						p.ProjectKey = &key
					}
				}
			}
		}
		rec, err := m.tasks.Update(r.Context(), id, b.Revision, p)
		if err != nil {
			writeTaskError(w, err)
			return
		}
		m.notices.nudge()
		m.planner.nudge()
		writeJSON(w, http.StatusOK, rec)
	}
}

// handleTaskComments is a task's thread, oldest first.
func handleTaskComments(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := taskID(w, r)
		if !ok {
			return
		}
		cs, err := m.tasks.Comments(r.Context(), id)
		if err != nil {
			writeTaskError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"comments": cs})
	}
}

// handleAddTaskComment is the user writing in a thread. Every party of the
// task hears it.
func handleAddTaskComment(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := taskID(w, r)
		if !ok {
			return
		}
		var b struct {
			Body string `json:"body"`
		}
		if !decodeStrict(w, r, &b) {
			return
		}
		c, err := m.tasks.HumanComment(r.Context(), id, b.Body)
		if err != nil {
			writeTaskError(w, err)
			return
		}
		m.notices.nudge()
		writeJSON(w, http.StatusCreated, c)
	}
}

// handleResolveHandoff answers a request from one owner to send a task to
// another: send, allow (send, and from now on without asking) or decline.
// allow writes the sender's owner.json before the task moves, so a failure
// there leaves the request as it was.
func handleResolveHandoff(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := taskID(w, r)
		if !ok {
			return
		}
		var b struct {
			Action   string `json:"action"`
			Revision int64  `json:"revision"`
		}
		if !decodeStrict(w, r, &b) {
			return
		}
		action := b.Action
		switch b.Action {
		case "allow":
			cur, err := m.tasks.Get(r.Context(), id)
			if err != nil {
				writeTaskError(w, err)
				return
			}
			if cur.Revision != b.Revision {
				writeTaskError(w, &tasks.ConflictError{Current: cur})
				return
			}
			if cur.Handoff == nil || cur.Handoff.State != tasks.HandoffAwaiting {
				writeTaskError(w, badRequest("this task is not waiting for permission"))
				return
			}
			if err := m.grantTaskSend(cur.Handoff.FromOwnerID, cur.Handoff.ToOwnerID); err != nil {
				writeTaskError(w, err)
				return
			}
			action = tasks.HandoffActionSend
		case tasks.HandoffActionSend, tasks.HandoffActionDecline:
		default:
			writeTaskError(w, badRequest(`action must be "send", "allow" or "decline"`))
			return
		}
		rec, err := m.tasks.ResolveHandoff(r.Context(), id, b.Revision, action)
		if err != nil {
			writeTaskError(w, err)
			return
		}
		m.notices.nudge()
		writeJSON(w, http.StatusOK, rec)
	}
}

func handleDeleteTask(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := taskID(w, r)
		if !ok {
			return
		}
		rev, _ := strconv.ParseInt(r.URL.Query().Get("revision"), 10, 64)
		deliver := r.URL.Query().Get("deliver")
		// The body is optional: {"revision": N, "deliver": "wake"} works as
		// well as the query string.
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body: " + err.Error()})
			return
		}
		if len(bytes.TrimSpace(body)) > 0 {
			var b struct {
				Revision int64  `json:"revision"`
				Deliver  string `json:"deliver"`
			}
			dec := json.NewDecoder(bytes.NewReader(body))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&b); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
				return
			}
			if b.Revision != 0 {
				rev = b.Revision
			}
			if b.Deliver != "" {
				deliver = b.Deliver
			}
		}
		if err := m.tasks.Delete(r.Context(), id, rev, deliver); err != nil {
			writeTaskError(w, err)
			return
		}
		m.notices.nudge()
		w.WriteHeader(http.StatusNoContent)
	}
}

// The global socket carries two invalidations. Only tasks_changed needs a
// task list refresh; both can affect the roster and For you. Keep the task
// revision greeting first so reconnects recover missed changes.
func handleTasksWebSocket(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, wsAcceptOptions())
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "") //nolint:errcheck
		lease, err := deviceLeaseForWebSocket(r, func(string) { _ = conn.CloseNow() })
		if err != nil {
			_ = conn.CloseNow()
			return
		}
		var leaseDone <-chan struct{}
		if lease != nil {
			defer lease.release()
			leaseDone = lease.Done()
		}
		ctx := conn.CloseRead(r.Context())
		changes, cancel := m.taskHub.subscribe()
		defer cancel()
		roster, unsubscribe := m.rosterHub.subscribe()
		defer unsubscribe()

		rev, _ := m.tasks.Revision(ctx)
		send := func(rev int64) bool {
			return wsWriteJSON(ctx, conn, map[string]any{"type": "tasks_changed", "revision": rev}) == nil
		}
		if !send(rev) {
			return
		}
		ping := time.NewTicker(30 * time.Second)
		defer ping.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-leaseDone:
				return
			case <-roster:
				if wsWriteJSON(ctx, conn, map[string]string{"type": "roster_changed"}) != nil {
					return
				}
			case rev := <-changes:
				if !send(rev) {
					return
				}
			case <-ping.C:
				pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
				err := conn.Ping(pctx)
				pcancel()
				if err != nil {
					return
				}
			}
		}
	}
}
