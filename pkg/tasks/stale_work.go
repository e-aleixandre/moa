package tasks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// The stale-work wakeup (#6796) reminds an open owner of checklist tasks
// nobody has touched for its threshold. The repository only answers which
// tasks qualify and spends the budget: it never touches tasks, their thread
// or their links, and never bumps a revision.
const (
	// StaleWorkBatchMax is the most task IDs one reminder can carry.
	StaleWorkBatchMax = 3
	// StaleWorkAttempts is how many reminders a task gets until a new human
	// comment on it.
	StaleWorkAttempts        = 2
	staleWorkTaskRetry       = 72 * time.Hour
	staleWorkProjectCooldown = 24 * time.Hour
	staleWorkGlobalCooldown  = 6 * time.Hour
)

// StaleOwner is an open owner the wakeup may remind: its stable ID, its
// session and its codebase, and its effective threshold in hours (> 0).
type StaleOwner struct {
	ID, SessionID, ProjectKey string
	Hours                     int
}

// StaleTask is a task of an owner's checklist that qualifies as stale. Every
// field but Used is compared again before the budget is spent and after it
// was: a change in any of them means someone moved the task.
type StaleTask struct {
	ID       int64
	Revision int64
	// Executor is the linked session, "" when the task was never delegated.
	Executor                       string
	LinkedAt, StartedAt, StoppedAt int64
	// Activity is the latest recorded activity (Unix ms) the age counts from.
	Activity int64
	// HumanID is the latest human comment on the task, 0 when none.
	HumanID int64
	// Used is how many reminders the task already got since that comment.
	Used int
}

func (o StaleOwner) valid() bool {
	return strings.TrimSpace(o.ID) != "" && strings.TrimSpace(o.SessionID) != "" &&
		strings.TrimSpace(o.ProjectKey) != "" && o.Hours > 0 && o.Hours <= core.MaxStaleWorkHours
}

var errStaleOwner = errors.New("stale work: invalid owner")

// staleReader is the read pool, refusing a database this binary cannot vouch
// for: a stand-in for missing budget tables would read as an unspent budget.
func (r *Repo) staleReader() (*sql.DB, error) {
	w, rd, tooNew, err := r.ensure(false)
	if err != nil || w == nil {
		return nil, err
	}
	if tooNew {
		return nil, ErrSchemaTooNew
	}
	r.mu.Lock()
	noCompat := r.noCompat
	r.mu.Unlock()
	if noCompat != nil {
		return nil, fmt.Errorf("%w: tasks are read-only: %s", ErrUnavailable, strings.TrimPrefix(noCompat.Error(), "tasks "))
	}
	return rd, nil
}

// StaleWorkOrder returns the owners whose project and the installation still
// have budget now, in the order they are to be tried: least recently reminded
// project first, then by project key. Invalid owners, and owners sharing a
// session or a project with another one, are left out.
func (r *Repo) StaleWorkOrder(ctx context.Context, owners []StaleOwner) ([]StaleOwner, error) {
	rd, err := r.staleReader()
	if err != nil || rd == nil {
		return nil, err
	}
	now := r.now().UnixMilli()
	var global sql.NullInt64
	if err := rd.QueryRowContext(ctx, `SELECT max(last_at) FROM stale_work_owners`).Scan(&global); err != nil {
		return nil, err
	}
	if global.Valid && global.Int64 > now-staleWorkGlobalCooldown.Milliseconds() {
		return nil, nil
	}
	rows, err := rd.QueryContext(ctx, `SELECT project_key, last_at FROM stale_work_owners`)
	if err != nil {
		return nil, err
	}
	last := map[string]int64{}
	for rows.Next() {
		var key string
		var at int64
		if err := rows.Scan(&key, &at); err != nil {
			_ = rows.Close()
			return nil, err
		}
		last[key] = at
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	sessions, projects := map[string]int{}, map[string]int{}
	for _, o := range owners {
		sessions[o.SessionID]++
		projects[o.ProjectKey]++
	}
	var out []StaleOwner
	for _, o := range owners {
		if !o.valid() || sessions[o.SessionID] > 1 || projects[o.ProjectKey] > 1 {
			continue
		}
		if at, ok := last[o.ProjectKey]; ok && at > now-staleWorkProjectCooldown.Milliseconds() {
			continue
		}
		out = append(out, o)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := last[out[i].ProjectKey], last[out[j].ProjectKey]
		if a != b {
			return a < b
		}
		return out[i].ProjectKey < out[j].ProjectKey
	})
	return out, nil
}

// StaleWorkCandidates returns the owner's stale tasks that still have budget,
// fewest reminders first, then longest without activity, then lowest ID. It
// does not check the owner's or the project's cooldown (StaleWorkOrder does)
// nor whether an executor is alive: the caller filters those before taking up
// to StaleWorkBatchMax.
func (r *Repo) StaleWorkCandidates(ctx context.Context, owner StaleOwner) ([]StaleTask, error) {
	if !owner.valid() {
		return nil, errStaleOwner
	}
	rd, err := r.staleReader()
	if err != nil || rd == nil {
		return nil, err
	}
	return staleSelect(ctx, rd, owner, r.now(), true, nil)
}

// ReserveStaleWork spends the budget for batch, all or nothing, in one write
// transaction: the installation and the project must be past their cooldown,
// and every task must still be exactly the candidate the caller read. It
// reports whether it reserved; false with a nil error means something moved
// and nothing was written. Only a reservation that committed may be sent.
func (r *Repo) ReserveStaleWork(ctx context.Context, owner StaleOwner, batch []StaleTask) (bool, error) {
	if !owner.valid() {
		return false, errStaleOwner
	}
	ids, err := staleBatchIDs(batch)
	if err != nil {
		return false, err
	}
	var reserved bool
	err = r.write(ctx, func(tx *sql.Tx) (bool, error) {
		reserved = false // write may run this again after BUSY
		now := r.now()
		ms := now.UnixMilli()
		var global, project sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT max(last_at) FROM stale_work_owners`).Scan(&global); err != nil {
			return false, err
		}
		if global.Valid && global.Int64 > ms-staleWorkGlobalCooldown.Milliseconds() {
			return false, nil
		}
		if err := tx.QueryRowContext(ctx, `SELECT last_at FROM stale_work_owners WHERE project_key = ?`,
			owner.ProjectKey).Scan(&project); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		if project.Valid && project.Int64 > ms-staleWorkProjectCooldown.Milliseconds() {
			return false, nil
		}
		got, err := staleSelect(ctx, tx, owner, now, true, ids)
		if err != nil {
			return false, err
		}
		if !sameStaleBatch(got, batch, true) {
			return false, nil
		}
		for _, t := range batch {
			if _, err := tx.ExecContext(ctx, `INSERT INTO task_stale_work(task_id, last_at, attempts, human_id) VALUES (?, ?, ?, ?)
				ON CONFLICT(task_id) DO UPDATE SET last_at = excluded.last_at, attempts = excluded.attempts, human_id = excluded.human_id`,
				t.ID, ms, t.Used+1, t.HumanID); err != nil {
				return false, err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO stale_work_owners(project_key, last_at) VALUES (?, ?)
			ON CONFLICT(project_key) DO UPDATE SET last_at = excluded.last_at`, owner.ProjectKey, ms); err != nil {
			return false, err
		}
		reserved = true
		// Internal bookkeeping: no task changed, so no revision moves.
		return false, nil
	})
	if err != nil {
		return false, err
	}
	return reserved, nil
}

// CheckStaleWork is the last look after a reservation committed: every task
// of batch is still stale exactly as read, its consumed budget aside. False
// means the reminder is no longer warranted; the reservation stays spent.
func (r *Repo) CheckStaleWork(ctx context.Context, owner StaleOwner, batch []StaleTask) (bool, error) {
	if !owner.valid() {
		return false, errStaleOwner
	}
	ids, err := staleBatchIDs(batch)
	if err != nil {
		return false, err
	}
	rd, err := r.staleReader()
	if err != nil || rd == nil {
		return false, err
	}
	got, err := staleSelect(ctx, rd, owner, r.now(), false, ids)
	if err != nil {
		return false, err
	}
	return sameStaleBatch(got, batch, false), nil
}

func staleBatchIDs(batch []StaleTask) ([]int64, error) {
	if len(batch) == 0 || len(batch) > StaleWorkBatchMax {
		return nil, fmt.Errorf("stale work: batch of %d tasks, want 1 to %d", len(batch), StaleWorkBatchMax)
	}
	seen := map[int64]bool{}
	ids := make([]int64, 0, len(batch))
	for _, t := range batch {
		if t.ID <= 0 || seen[t.ID] {
			return nil, fmt.Errorf("stale work: bad or repeated task id %d", t.ID)
		}
		seen[t.ID] = true
		ids = append(ids, t.ID)
	}
	return ids, nil
}

// sameStaleBatch reports whether got holds exactly the tasks of want, field
// by field; Used only counts when withBudget.
func sameStaleBatch(got, want []StaleTask, withBudget bool) bool {
	if len(got) != len(want) {
		return false
	}
	byID := make(map[int64]StaleTask, len(got))
	for _, t := range got {
		byID[t.ID] = t
	}
	for _, w := range want {
		g, ok := byID[w.ID]
		if !ok {
			return false
		}
		if !withBudget {
			g.Used = w.Used
		}
		if g != w {
			return false
		}
	}
	return true
}

type staleQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// staleSelect is the selector of the design (#6796 §3.2). Every condition is
// a veto, so anything unexpected leaves a task out. withBudget applies the
// per-task budget; ids, when given, restricts it to those tasks.
func staleSelect(ctx context.Context, q staleQuerier, o StaleOwner, now time.Time, withBudget bool, ids []int64) ([]StaleTask, error) {
	ms := now.UnixMilli()
	args := []any{
		sql.Named("sid", o.SessionID),
		sql.Named("oid", o.ID),
		sql.Named("project", o.ProjectKey),
		sql.Named("cut", ms-int64(o.Hours)*time.Hour.Milliseconds()),
		sql.Named("retry_cut", ms-staleWorkTaskRetry.Milliseconds()),
		sql.Named("attempts", StaleWorkAttempts),
	}
	only := ""
	if len(ids) > 0 {
		marks := make([]string, len(ids))
		for i, id := range ids {
			name := fmt.Sprintf("id%d", i)
			marks[i] = ":" + name
			args = append(args, sql.Named(name, id))
		}
		only = " AND t.id IN (" + strings.Join(marks, ",") + ")"
	}
	tail := `SELECT c.*, 0 AS used FROM candidate c WHERE c.activity < :cut ORDER BY c.activity, c.id`
	if withBudget {
		tail = `, budget AS (
  SELECT c.*, CASE WHEN p.task_id IS NULL OR c.h > p.human_id THEN 0 ELSE p.attempts END AS used
  FROM candidate c LEFT JOIN task_stale_work p ON p.task_id = c.id
  WHERE c.activity < :cut
    AND (p.task_id IS NULL OR (p.last_at <= :retry_cut AND c.h >= p.human_id))
)
SELECT * FROM budget WHERE used < :attempts ORDER BY used, activity, id`
	}
	query := `WITH waiting AS (
  SELECT DISTINCT session_id FROM questions WHERE state = 'open' OR work = 'due'
), candidate AS (
  SELECT t.id, t.revision, coalesce(e.session_id, '') AS executor,
         coalesce(e.linked_at, 0) AS linked_at, coalesce(e.started_at, 0) AS started_at,
         coalesce(e.stopped_at, 0) AS stopped_at,
         max(t.created_at, t.updated_at, coalesce(e.linked_at, 0),
             coalesce(e.started_at, 0), coalesce(e.stopped_at, 0),
             coalesce((SELECT max(c.created_at) FROM task_comments c WHERE c.task_id = t.id), 0),
             coalesce((SELECT max(b.completed_at) FROM task_dependencies d
                       JOIN tasks b ON b.id = d.waits_for_id WHERE d.task_id = t.id), 0),
             coalesce((SELECT max(n.delivered_at) FROM task_notifications n
                       WHERE n.task_id = t.id AND n.recipient_session_id = :sid), 0)) AS activity,
         coalesce((SELECT max(c.id) FROM task_comments c
                   WHERE c.task_id = t.id AND c.author_kind = 'human'), 0) AS h
  FROM tasks t
  LEFT JOIN task_execution_links e ON e.task_id = t.id
  LEFT JOIN task_handoffs x ON x.task_id = t.id
  WHERE t.place = 'agent' AND t.archived_at IS NULL
    AND t.status IN ('pending', 'in_progress') AND t.updated_at < :cut
    AND t.assignee_session_id = :sid AND t.project_key = :project` + only + `
    AND (x.task_id IS NULL OR (x.state = 'sent' AND x.to_owner_id = :oid
         AND x.to_session_id = :sid AND x.outcome IS NULL))
    AND NOT EXISTS (SELECT 1 FROM task_schedules s WHERE s.task_id = t.id)
    AND NOT EXISTS (SELECT 1 FROM task_occurrences oc WHERE oc.child_task_id = t.id)
    AND NOT EXISTS (SELECT 1 FROM task_dependencies d LEFT JOIN tasks b ON b.id = d.waits_for_id
                    WHERE d.task_id = t.id AND (b.id IS NULL OR b.status <> 'done'))
    AND NOT EXISTS (SELECT 1 FROM task_notifications n WHERE n.task_id = t.id
                    AND n.recipient_session_id = :sid AND n.state IN ('pending', 'held', 'sent'))
    AND NOT EXISTS (SELECT 1 FROM session_discards z WHERE z.session_id IN (:sid, e.session_id))
    AND NOT EXISTS (SELECT 1 FROM waiting w WHERE w.session_id IN (:sid, e.session_id))
    AND (e.started_at IS NULL OR e.stopped_at IS NOT NULL)
    AND (e.session_id IS NULL OR NOT EXISTS (
      SELECT 1 FROM task_schedules s WHERE s.enabled = 1 AND s.next_due_at IS NOT NULL
        AND json_extract(s.target_json, '$.kind') = 'session'
        AND json_extract(s.target_json, '$.id') = e.session_id))
)
` + tail
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []StaleTask
	for rows.Next() {
		var t StaleTask
		if err := rows.Scan(&t.ID, &t.Revision, &t.Executor, &t.LinkedAt, &t.StartedAt, &t.StoppedAt,
			&t.Activity, &t.HumanID, &t.Used); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
