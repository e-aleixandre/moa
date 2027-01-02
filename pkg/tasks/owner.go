package tasks

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/e-aleixandre/moa/pkg/core"
)

// CreateInput is a task written by the owner (UI, REST or CLI).
type CreateInput struct {
	Title       string
	Description string
	Place       Place
	Status      string // default pending

	// ProjectKey wins over ProjectCWD; with only a CWD the key is derived from
	// it (core.CodebaseKey), so worktrees of one repo share a project.
	ProjectKey string
	ProjectCWD string

	RequesterSessionID string // PlaceYou only: makes it a request from that session
	AssigneeSessionID  string // PlaceAgent only

	Subtasks []SubtaskInput
	WaitsFor []int64

	// Deliver is the owner's choice for a saved recipient: DeliverWake or
	// DeliverHold ("" means hold). A loaded recipient gets the notice at once.
	Deliver string

	// Schedule makes the task a scheduled template: a private task of yours
	// that the scheduler turns into runs. It has no requester or assignee.
	Schedule *ScheduleDef
}

// Patch is a partial owner edit; nil fields are left alone.
type Patch struct {
	Title       *string
	Description *string
	Status      *string
	Place       *Place // a move: an explicit gesture, see applyMove

	ProjectKey        *string
	ProjectCWD        *string
	AssigneeSessionID *string
	CompletionNote    *string
	// Outcome closes a task between owners as done or cant_do (which needs
	// a note). Only such a task accepts it.
	Outcome *string

	Subtasks *[]SubtaskInput
	WaitsFor *[]int64

	// Notify is "Save and notify": the saved task is sent to its assignee (or
	// to the requester of a request). Assigning or completing notifies anyway.
	Notify  bool
	Deliver string // see CreateInput.Deliver

	// Schedule replaces a template's definition, from its next unconsumed
	// slot on. Only a template accepts it.
	Schedule *ScheduleDef
}

func validStatus(s string) bool {
	return s == StatusPending || s == StatusInProgress || s == StatusDone
}

// checkPlace mirrors the table's CHECK constraints so the caller gets a
// message instead of a constraint failure.
func checkPlace(rec *Record) error {
	switch rec.Place {
	case PlaceBacklog:
		if rec.ProjectKey == "" {
			return invalid("a backlog task belongs to a project")
		}
		if rec.RequesterSessionID != "" || rec.AssigneeSessionID != "" {
			return invalid("a backlog task has no requester or assignee")
		}
	case PlaceAgent:
		if rec.AssigneeSessionID == "" {
			return invalid("an agent task needs a session")
		}
	case PlaceYou:
		if rec.AssigneeSessionID != "" {
			return invalid("a task for you has no assignee")
		}
	default:
		return invalid("unknown place %q", rec.Place)
	}
	return nil
}

func projectKeyFor(key, cwd string) string {
	if key != "" || cwd == "" {
		return key
	}
	return core.CodebaseKey(cwd)
}

// Create stores a task as the owner.
func (r *Repo) Create(ctx context.Context, in CreateInput) (Record, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return Record{}, invalid("title is required")
	}
	status := in.Status
	if status == "" {
		status = StatusPending
	}
	if !validStatus(status) {
		return Record{}, invalid("unknown status %q", status)
	}
	if err := validDeliver(in.Deliver); err != nil {
		return Record{}, err
	}
	rec := Record{
		Title: title, Description: in.Description, Status: status, Place: in.Place,
		ProjectKey: projectKeyFor(in.ProjectKey, in.ProjectCWD), ProjectCWD: in.ProjectCWD,
		RequesterSessionID: in.RequesterSessionID, AssigneeSessionID: in.AssigneeSessionID,
	}
	var firstDue int64
	if in.Schedule != nil {
		def := *in.Schedule
		in.Schedule = &def
		var err error
		if firstDue, err = r.checkTemplateInput(&in, &rec); err != nil {
			return Record{}, err
		}
	}
	if err := checkPlace(&rec); err != nil {
		return Record{}, err
	}
	var out Record
	err := r.write(ctx, func(tx *sql.Tx) (bool, error) {
		id, err := r.insertTask(ctx, tx, rec, in.Subtasks, in.WaitsFor)
		if err != nil {
			return false, err
		}
		if in.Schedule != nil {
			if err := r.createSchedule(ctx, tx, id, *in.Schedule, firstDue); err != nil {
				return false, err
			}
		}
		out, err = getRecord(ctx, tx, id)
		if err != nil {
			return false, err
		}
		kind, to := ownerNotice(nil, out, false)
		return true, r.addNotice(ctx, tx, kind, to, in.Deliver, out)
	})
	return out, err
}

// insertTask inserts a task with its subtasks and waits. Shared by the owner
// and agent paths, which differ only in what they allow beforehand.
func (r *Repo) insertTask(ctx context.Context, tx *sql.Tx, rec Record, subs []SubtaskInput, waits []int64) (int64, error) {
	now := r.now().UnixMilli()
	var completed any
	if rec.Status == StatusDone {
		completed = now
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO tasks(title, description, status, place, project_key, project_cwd,
		requester_session_id, assignee_session_id, completion_note, created_at, updated_at, completed_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		rec.Title, rec.Description, rec.Status, string(rec.Place), nullStr(rec.ProjectKey), nullStr(rec.ProjectCWD),
		nullStr(rec.RequesterSessionID), nullStr(rec.AssigneeSessionID), rec.CompletionNote, now, now, completed)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if len(subs) > 0 {
		if err := replaceSubtasks(ctx, tx, id, subs); err != nil {
			return 0, err
		}
	}
	if len(waits) > 0 {
		if err := replaceWaits(ctx, tx, id, waits); err != nil {
			return 0, err
		}
	}
	return id, nil
}

// applyMove changes a task's place. Moving is the only thing that clears the
// requester: a request never becomes visible backlog by an ordinary edit.
func applyMove(cur *Record, to Place, p Patch) error {
	cur.Place = to
	switch to {
	case PlaceBacklog:
		cur.RequesterSessionID, cur.AssigneeSessionID = "", ""
	case PlaceYou:
		cur.RequesterSessionID, cur.AssigneeSessionID = "", ""
	case PlaceAgent:
		cur.RequesterSessionID = ""
		cur.AssigneeSessionID = ""
		if p.AssigneeSessionID != nil {
			cur.AssigneeSessionID = *p.AssigneeSessionID
		}
	}
	return nil
}

// Update applies an owner edit. revision must be the one the caller last
// saw: a stale form gets a *ConflictError carrying the current task instead
// of overwriting a change the CLI or an agent made in between.
func (r *Repo) Update(ctx context.Context, id, revision int64, p Patch) (Record, error) {
	if revision <= 0 {
		return Record{}, invalid("revision is required")
	}
	if err := validDeliver(p.Deliver); err != nil {
		return Record{}, err
	}
	var out Record
	err := r.write(ctx, func(tx *sql.Tx) (bool, error) {
		cur, err := getRecord(ctx, tx, id)
		if err != nil {
			return false, err
		}
		if cur.Revision != revision {
			return false, &ConflictError{Current: cur}
		}
		before := cur
		if err := checkScheduledPatch(cur, p); err != nil {
			return false, err
		}
		if err := r.applyPatch(&cur, p); err != nil {
			return false, err
		}
		if p.Schedule != nil {
			if err := r.editSchedule(ctx, tx, &cur, *p.Schedule); err != nil {
				return false, err
			}
		}
		if err := r.saveTask(ctx, tx, cur, revision); err != nil {
			return false, err
		}
		if err := r.userClosesHandoff(ctx, tx, before, cur, p.Outcome); err != nil {
			return false, err
		}
		if p.Subtasks != nil {
			if err := replaceSubtasks(ctx, tx, id, *p.Subtasks); err != nil {
				return false, err
			}
		}
		if p.WaitsFor != nil {
			if err := replaceWaits(ctx, tx, id, *p.WaitsFor); err != nil {
				return false, err
			}
		}
		out, err = getRecord(ctx, tx, id)
		if err != nil {
			return false, err
		}
		kind, to := ownerNotice(&before, out, p.Notify)
		if kind == NoticeAgentDone && out.OccurrenceID != 0 {
			// A run completed before its assignment was reserved: the session
			// never heard of it, so it hears nothing now either.
			withdrawn, err := assignmentWithdrawn(ctx, tx, out.OccurrenceID)
			if err != nil || withdrawn {
				return true, err
			}
		}
		return true, r.addNotice(ctx, tx, kind, to, p.Deliver, out)
	})
	return out, err
}

// checkScheduledPatch refuses owner edits that would bypass the scheduler: a
// template is never moved, assigned, completed or notified by hand, and a
// run's child only changes session through Send to another session.
func checkScheduledPatch(cur Record, p Patch) error {
	if cur.template {
		if p.Place != nil && *p.Place != cur.Place || p.AssigneeSessionID != nil || p.Status != nil && *p.Status != cur.Status || p.Notify {
			return invalid("a scheduled task runs from its schedule; it cannot be moved, assigned, completed or notified")
		}
		return nil
	}
	if p.Schedule != nil {
		return invalid("task #%d is not scheduled", cur.ID)
	}
	if cur.OccurrenceID != 0 && (p.Place != nil && *p.Place != cur.Place ||
		p.AssigneeSessionID != nil && *p.AssigneeSessionID != cur.AssigneeSessionID) {
		return invalid("a scheduled run changes session only through Send to another session")
	}
	return nil
}

func (r *Repo) applyPatch(cur *Record, p Patch) error {
	if p.Title != nil {
		t := strings.TrimSpace(*p.Title)
		if t == "" {
			return invalid("title is required")
		}
		cur.Title = t
	}
	if p.Description != nil {
		cur.Description = *p.Description
	}
	if p.ProjectCWD != nil {
		cur.ProjectCWD = *p.ProjectCWD
	}
	if p.ProjectKey != nil {
		cur.ProjectKey = *p.ProjectKey
	} else if p.ProjectCWD != nil {
		cur.ProjectKey = projectKeyFor("", *p.ProjectCWD)
	}
	if p.Place != nil && *p.Place != cur.Place {
		if err := applyMove(cur, *p.Place, p); err != nil {
			return err
		}
	} else if p.AssigneeSessionID != nil && cur.Place == PlaceAgent {
		cur.AssigneeSessionID = *p.AssigneeSessionID
	}
	if p.Status != nil {
		if !validStatus(*p.Status) {
			return invalid("unknown status %q", *p.Status)
		}
		r.applyStatus(cur, *p.Status)
	}
	if p.CompletionNote != nil {
		cur.CompletionNote = *p.CompletionNote
	}
	return checkPlace(cur)
}

// applyStatus sets the status and the dates that depend on it: completion
// stamps completed_at; reopening clears it, the archive mark and the note.
func (r *Repo) applyStatus(cur *Record, status string) {
	was := cur.Status
	cur.Status = status
	switch {
	case status == StatusDone && was != StatusDone:
		cur.CompletedAt = r.now().UnixMilli()
		cur.ArchivedAt = 0
	case status != StatusDone && was == StatusDone:
		cur.CompletedAt, cur.ArchivedAt = 0, 0
		cur.CompletionNote = ""
	}
}

func (r *Repo) saveTask(ctx context.Context, tx *sql.Tx, t Record, revision int64) error {
	res, err := tx.ExecContext(ctx, `UPDATE tasks SET title=?, description=?, status=?, place=?, project_key=?, project_cwd=?,
		requester_session_id=?, assignee_session_id=?, completion_note=?, updated_at=?, completed_at=?, archived_at=?,
		revision = revision + 1 WHERE id=? AND revision=?`,
		t.Title, t.Description, t.Status, string(t.Place), nullStr(t.ProjectKey), nullStr(t.ProjectCWD),
		nullStr(t.RequesterSessionID), nullStr(t.AssigneeSessionID), t.CompletionNote, r.now().UnixMilli(),
		nullInt(t.CompletedAt), nullInt(t.ArchivedAt), t.ID, revision)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		cur, err := getRecord(ctx, tx, t.ID)
		if err != nil {
			return err
		}
		return &ConflictError{Current: cur}
	}
	if t.Handoff != nil && t.Status != StatusDone {
		// Reopening a task between owners drops its outcome, whoever reopens.
		if _, err := tx.ExecContext(ctx, `UPDATE task_handoffs SET outcome = NULL WHERE task_id = ? AND outcome IS NOT NULL`, t.ID); err != nil {
			return err
		}
	}
	if t.OccurrenceID != 0 {
		// Every status path (owner, agent, /tasks) writes through here, so a
		// run can never disagree with its child.
		return r.settleChildStatus(ctx, tx, t)
	}
	return nil
}

// Delete removes a task with its subtasks and dependency edges. Deleting an
// open request tells nobody: the owner decided that. Deleting a session's open
// task tells that session; a finished one tells nobody. deliver is as in
// CreateInput.
func (r *Repo) Delete(ctx context.Context, id, revision int64, deliver string) error {
	if revision <= 0 {
		return invalid("revision is required")
	}
	if err := validDeliver(deliver); err != nil {
		return err
	}
	return r.deleteAs(ctx, nil, id, revision, deliver)
}

// AgentDeleteSchedule is the session's own Delete: only a task it scheduled.
// Its runs already on a checklist stay there, as with the owner's Delete.
func (r *Repo) AgentDeleteSchedule(ctx context.Context, a Actor, id int64) error {
	return r.deleteAs(ctx, a.ownSchedule, id, 0, "")
}

// deleteAs is Delete behind guard; with a guard, revision 0 means the
// current one.
func (r *Repo) deleteAs(ctx context.Context, guard func(*Record) error, id, revision int64, deliver string) error {
	return r.write(ctx, func(tx *sql.Tx) (bool, error) {
		cur, err := getRecord(ctx, tx, id)
		if errors.Is(err, ErrNotFound) && guard != nil {
			return false, notAvailable(id)
		}
		if err != nil {
			return false, err
		}
		if guard != nil {
			if err := guard(&cur); err != nil {
				return false, err
			}
			if revision == 0 {
				revision = cur.Revision
			}
		}
		if cur.Revision != revision {
			return false, &ConflictError{Current: cur}
		}
		heard := true
		if cur.OccurrenceID != 0 {
			if heard, err = r.settleRemovedChild(ctx, tx, cur.OccurrenceID); err != nil {
				return false, err
			}
		}
		if cur.template {
			if err := r.settleDeletedTemplate(ctx, tx, id); err != nil {
				return false, err
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM tasks WHERE id = ?", id); err != nil {
			return false, err
		}
		if cur.Place == PlaceAgent && cur.Status != StatusDone && heard {
			return true, r.addNotice(ctx, tx, NoticeAgentDeleted, cur.AssigneeSessionID, deliver, cur)
		}
		return true, nil
	})
}

// Get returns one task with its relations, archived or not. The owner's view:
// agents go through Actor methods.
func (r *Repo) Get(ctx context.Context, id int64) (Record, error) {
	r.archiveDue(ctx)
	rd, err := r.reader()
	if err != nil {
		return Record{}, err
	}
	if rd == nil {
		return Record{}, notAvailable(id)
	}
	return getRecord(ctx, rd, id)
}

// Filter narrows an owner listing.
type Filter struct {
	// ProjectKey limits backlog and agent tasks to one project. Tasks in You
	// are the owner's own and are always returned.
	ProjectKey      string
	IncludeAgents   bool
	IncludeArchived bool
	// AgentSessions are checklists returned even without IncludeAgents: the
	// owners' conversations, which Tasks shows by default.
	AgentSessions []string
}

// Counts summarizes a listing. OpenRequests is the number the sidebar shows:
// only requests agents made that are still open.
type Counts struct {
	OpenRequests int `json:"open_requests"`
	// LateOccurrences are runs waiting for the owner's Run or Skip, counted
	// per run (a paused template's included); Attention adds them to the
	// open requests for the footer.
	LateOccurrences int `json:"late_occurrences"`
	Attention       int `json:"attention"`
	You             int `json:"you"`
	Backlog         int `json:"backlog"`
	Agents          int `json:"agents"`
}

// ListResult is an owner listing with the global revision it was read at.
type ListResult struct {
	Tasks    []Record `json:"tasks"`
	Counts   Counts   `json:"counts"`
	Revision int64    `json:"revision"`
}

// List returns the owner's view. Archived tasks are left out unless asked
// for, and never counted.
func (r *Repo) List(ctx context.Context, f Filter) (ListResult, error) {
	r.archiveDue(ctx)
	res := ListResult{Tasks: []Record{}}
	rd, err := r.reader()
	if err != nil || rd == nil {
		return res, err
	}
	// One read transaction so tasks and revision are the same snapshot.
	tx, err := rd.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := tx.QueryRowContext(ctx, "SELECT revision FROM tasks_meta WHERE id = 1").Scan(&res.Revision); err != nil {
		return res, err
	}
	where := []string{"1=1"}
	var args []any
	if !f.IncludeArchived {
		where = append(where, "archived_at IS NULL")
	}
	if !f.IncludeAgents {
		if len(f.AgentSessions) == 0 {
			where = append(where, "place <> 'agent'")
		} else {
			where = append(where, "(place <> 'agent' OR assignee_session_id IN ("+placeholders(len(f.AgentSessions))+"))")
			for _, id := range f.AgentSessions {
				args = append(args, id)
			}
		}
	}
	if f.ProjectKey != "" {
		where = append(where, "(place = 'you' OR project_key = ?)")
		args = append(args, f.ProjectKey)
	}
	recs, err := loadRecords(ctx, tx, strings.Join(where, " AND "), args...)
	if err != nil {
		return res, err
	}
	if recs != nil {
		res.Tasks = recs
	}
	ids := make([]int64, len(res.Tasks))
	for i := range res.Tasks {
		ids[i] = res.Tasks[i].ID
	}
	states, err := latestNoticeStatesFor(ctx, tx, ids)
	if err != nil {
		return res, err
	}
	for i := range res.Tasks {
		// Only an undelivered outcome is worth a mark in the list; sent is on
		// its way and delivered is done.
		switch st := states[res.Tasks[i].ID]; st {
		case NoticeHeld, NoticePending, NoticeFailed:
			res.Tasks[i].NoticeState = st
		}
	}
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_occurrences WHERE state = 'late'").Scan(&res.Counts.LateOccurrences); err != nil {
		return res, err
	}
	for _, t := range recs {
		if t.ArchivedAt != 0 || t.Status == StatusDone {
			continue
		}
		switch t.Place {
		case PlaceYou:
			if !t.template {
				res.Counts.You++
			}
			if t.RequesterSessionID != "" {
				res.Counts.OpenRequests++
			}
		case PlaceBacklog:
			res.Counts.Backlog++
		case PlaceAgent:
			res.Counts.Agents++
		}
	}
	res.Counts.Attention = res.Counts.OpenRequests + res.Counts.LateOccurrences
	return res, nil
}

// SummaryResult is the lightweight count + revision snapshot used at cold
// start before the full task list is opened. RecurringWatch carries the small
// set of unreviewed agent-created recurring templates that For you surfaces
// under "Running on its own". StaleAgentChecklists is populated only when
// SummaryWithStaleCutoff is called with a positive cutoff for IncludeAgents
// without IncludeArchived, from the same SQLite read transaction as Counts.
type SummaryResult struct {
	Counts               Counts         `json:"counts"`
	Revision             int64          `json:"revision"`
	RecurringWatch       []Record       `json:"recurring_watch,omitempty"`
	StaleAgentChecklists map[string]int `json:"-"`
}

// Summary returns Counts, Revision, and RecurringWatch matching List(ctx, f)
// without loading ordinary task bodies, subtasks, comments, or notice histories.
func (r *Repo) Summary(ctx context.Context, f Filter) (SummaryResult, error) {
	return r.SummaryWithStaleCutoff(ctx, f, 0)
}

// SummaryWithStaleCutoff is like Summary, and when f.IncludeAgents && !f.IncludeArchived
// && staleCutoffMs > 0 it also queries open, non-archived, non-template agent
// checklist counts untouched since staleCutoffMs inside the same read-only
// SQLite transaction so callers can discount closed sessions from the exact
// same snapshot as Counts and Revision.
func (r *Repo) SummaryWithStaleCutoff(ctx context.Context, f Filter, staleCutoffMs int64) (SummaryResult, error) {
	r.archiveDue(ctx)
	var res SummaryResult
	rd, err := r.reader()
	if err != nil || rd == nil {
		return res, err
	}
	tx, err := rd.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := tx.QueryRowContext(ctx, "SELECT revision FROM tasks_meta WHERE id = 1").Scan(&res.Revision); err != nil {
		return res, err
	}
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_occurrences WHERE state = 'late'").Scan(&res.Counts.LateOccurrences); err != nil {
		return res, err
	}
	// Archived and done tasks are never counted, regardless of IncludeArchived.
	where := []string{"tasks.archived_at IS NULL", "tasks.status <> 'done'"}
	var args []any
	if !f.IncludeAgents {
		if len(f.AgentSessions) == 0 {
			where = append(where, "tasks.place <> 'agent'")
		} else {
			where = append(where, "(tasks.place <> 'agent' OR tasks.assignee_session_id IN ("+placeholders(len(f.AgentSessions))+"))")
			for _, id := range f.AgentSessions {
				args = append(args, id)
			}
		}
	}
	if f.ProjectKey != "" {
		where = append(where, "(tasks.place = 'you' OR tasks.project_key = ?)")
		args = append(args, f.ProjectKey)
	}
	q := `SELECT
		COALESCE(SUM(CASE WHEN tasks.place = 'you' AND s.task_id IS NULL THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN tasks.place = 'you' AND COALESCE(NULLIF(h.from_session_id, ''), tasks.requester_session_id, '') <> '' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN tasks.place = 'backlog' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN tasks.place = 'agent' THEN 1 ELSE 0 END), 0)
		FROM tasks
		LEFT JOIN task_schedules s ON s.task_id = tasks.id
		LEFT JOIN task_handoffs h ON h.task_id = tasks.id
		WHERE ` + strings.Join(where, " AND ")
	if err := tx.QueryRowContext(ctx, q, args...).Scan(
		&res.Counts.You,
		&res.Counts.OpenRequests,
		&res.Counts.Backlog,
		&res.Counts.Agents,
	); err != nil {
		return res, err
	}
	res.Counts.Attention = res.Counts.OpenRequests + res.Counts.LateOccurrences

	// Populate RecurringWatch: unreviewed, enabled recurring templates created
	// by a session that have run at least 3 times (matching frontend watchList).
	watchWhere := append(append([]string(nil), where...),
		"s.enabled = 1",
		"COALESCE(s.created_by_session_id, '') <> ''",
		"json_extract(s.when_json, '$.kind') = 'repeat'",
		"r.kept_at IS NULL",
		"(SELECT COUNT(*) FROM task_occurrences o WHERE o.schedule_task_id = tasks.id AND o.state IN ('assigned', 'done')) >= 3",
	)
	rows, err := tx.QueryContext(ctx, `SELECT tasks.id
		FROM tasks
		JOIN task_schedules s ON s.task_id = tasks.id
		LEFT JOIN task_schedule_reviews r ON r.task_id = tasks.id
		WHERE `+strings.Join(watchWhere, " AND ")+`
		ORDER BY tasks.id`, args...)
	if err != nil {
		return res, err
	}
	var watchIDs []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return res, err
		}
		watchIDs = append(watchIDs, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return res, err
	}
	_ = rows.Close()
	if len(watchIDs) > 0 {
		idArgs := make([]any, len(watchIDs))
		for i, id := range watchIDs {
			idArgs[i] = id
		}
		recs, err := loadRecords(ctx, tx, "id IN ("+placeholders(len(watchIDs))+")", idArgs...)
		if err != nil {
			return res, err
		}
		res.RecurringWatch = recs
	}

	if f.IncludeAgents && !f.IncludeArchived && staleCutoffMs > 0 && res.Counts.Agents > 0 {
		if r.hookSummaryBeforeStale != nil {
			r.hookSummaryBeforeStale()
		}
		staleWhere := []string{
			"t.archived_at IS NULL",
			"t.status <> 'done'",
			"t.place = 'agent'",
			"s.task_id IS NULL",
			"COALESCE(t.assignee_session_id, '') <> ''",
			"t.updated_at < ?",
		}
		staleArgs := []any{staleCutoffMs}
		if f.ProjectKey != "" {
			staleWhere = append(staleWhere, "t.project_key = ?")
			staleArgs = append(staleArgs, f.ProjectKey)
		}
		srows, err := tx.QueryContext(ctx, `SELECT t.assignee_session_id, COUNT(*)
			FROM tasks t
			LEFT JOIN task_schedules s ON s.task_id = t.id
			WHERE `+strings.Join(staleWhere, " AND ")+`
			GROUP BY t.assignee_session_id`, staleArgs...)
		if err != nil {
			return res, err
		}
		staleCounts := map[string]int{}
		for srows.Next() {
			var sid string
			var n int
			if err := srows.Scan(&sid, &n); err != nil {
				_ = srows.Close()
				return res, err
			}
			staleCounts[sid] = n
		}
		if err := srows.Err(); err != nil {
			_ = srows.Close()
			return res, err
		}
		_ = srows.Close()
		if len(staleCounts) > 0 {
			res.StaleAgentChecklists = staleCounts
		}
	}
	return res, nil
}

// Titles returns the current titles for the given task IDs (including archived
// tasks) via primary-key lookups, so chat rows can name referenced tasks
// without downloading the full task list.
func (r *Repo) Titles(ctx context.Context, ids []int64) (map[int64]string, error) {
	out := map[int64]string{}
	if len(ids) == 0 {
		return out, nil
	}
	seen := make(map[int64]struct{}, len(ids))
	uniq := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		uniq = append(uniq, id)
	}
	if len(uniq) == 0 {
		return out, nil
	}
	rd, err := r.reader()
	if err != nil || rd == nil {
		return out, err
	}
	err = inChunks(uniq, func(chunk []int64) error {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := rd.QueryContext(ctx, `SELECT id, title FROM tasks WHERE id IN (`+placeholders(len(chunk))+`)`, args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id int64
			var title string
			if err := rows.Scan(&id, &title); err != nil {
				return err
			}
			out[id] = title
		}
		return rows.Err()
	})
	return out, err
}

// OpenTaskRequests returns the open requests sessions have filed in You
// (excluding the owner's own notes, scheduled templates, and handoffs between
// owners), in ID order, without scanning or joining the rest of the tasks table.
func (r *Repo) OpenTaskRequests(ctx context.Context) ([]Record, error) {
	rd, err := r.reader()
	if err != nil || rd == nil {
		return nil, err
	}
	rows, err := rd.QueryContext(ctx, `SELECT id, title, description, project_cwd, requester_session_id, created_at, revision
		FROM tasks
		WHERE archived_at IS NULL
		  AND place = 'you'
		  AND requester_session_id IS NOT NULL AND requester_session_id <> ''
		  AND status <> 'done'
		  AND NOT EXISTS(SELECT 1 FROM task_schedules s WHERE s.task_id = tasks.id)
		  AND NOT EXISTS(SELECT 1 FROM task_handoffs h WHERE h.task_id = tasks.id)
		ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Record
	for rows.Next() {
		var rec Record
		var projCWD, requester sql.NullString
		if err := rows.Scan(&rec.ID, &rec.Title, &rec.Description, &projCWD, &requester, &rec.CreatedAt, &rec.Revision); err != nil {
			return nil, err
		}
		rec.Place = PlaceYou
		rec.ProjectCWD = projCWD.String
		rec.RequesterSessionID = requester.String
		out = append(out, rec)
	}
	return out, rows.Err()
}

// Project is a project the owner can file tasks under.
type Project struct {
	Key string `json:"key"`
	CWD string `json:"cwd,omitempty"`
}

// TaskProjects lists the projects tasks already refer to, most recent first
// wins for the display path.
func (r *Repo) TaskProjects(ctx context.Context) ([]Project, error) {
	rd, err := r.reader()
	if err != nil || rd == nil {
		return nil, err
	}
	rows, err := rd.QueryContext(ctx, `SELECT project_key, project_cwd FROM tasks
		WHERE project_key IS NOT NULL ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	seen := map[string]bool{}
	var out []Project
	for rows.Next() {
		var key string
		var cwd sql.NullString
		if err := rows.Scan(&key, &cwd); err != nil {
			return nil, err
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, Project{Key: key, CWD: cwd.String})
	}
	return out, rows.Err()
}
