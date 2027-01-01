package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// scheduleRow is a template's definition as stored.
type scheduleRow struct {
	TaskID    int64
	Def       ScheduleDef
	Enabled   bool
	NextDueAt int64 // 0: nothing left to consume
	whenJSON  string
}

const scheduleCols = `task_id, when_json, tz, target_json, busy, saved, late, enabled, next_due_at, created_by_session_id`

func scanSchedule(sc interface{ Scan(...any) error }) (scheduleRow, error) {
	var (
		s                 scheduleRow
		whenJSON, tgtJSON string
		enabled           int
		next              sql.NullInt64
		creator           sql.NullString
		busy, saved, late string
	)
	if err := sc.Scan(&s.TaskID, &whenJSON, &s.Def.TZ, &tgtJSON, &busy, &saved, &late, &enabled, &next, &creator); err != nil {
		return scheduleRow{}, err
	}
	if err := json.Unmarshal([]byte(whenJSON), &s.Def.When); err != nil {
		return scheduleRow{}, fmt.Errorf("schedule #%d when: %w", s.TaskID, err)
	}
	if err := json.Unmarshal([]byte(tgtJSON), &s.Def.Target); err != nil {
		return scheduleRow{}, fmt.Errorf("schedule #%d target: %w", s.TaskID, err)
	}
	s.Def.Delivery = Delivery{Busy: busy, Saved: saved, Late: late}
	s.Def.CreatedBySessionID = creator.String
	s.Enabled, s.NextDueAt, s.whenJSON = enabled == 1, next.Int64, whenJSON
	return s, nil
}

func getSchedule(ctx context.Context, q querier, taskID int64) (scheduleRow, bool, error) {
	s, err := scanSchedule(q.QueryRowContext(ctx, "SELECT "+scheduleCols+" FROM task_schedules WHERE task_id = ?", taskID))
	if errors.Is(err, sql.ErrNoRows) {
		return scheduleRow{}, false, nil
	}
	return s, err == nil, err
}

func saveSchedule(ctx context.Context, tx *sql.Tx, s scheduleRow) error {
	enabled := 0
	if s.Enabled {
		enabled = 1
	}
	d := s.Def
	_, err := tx.ExecContext(ctx, `INSERT INTO task_schedules(task_id, when_json, tz, target_json, busy, saved, late, enabled,
		next_due_at, created_by_session_id) VALUES (?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(task_id) DO UPDATE SET when_json=excluded.when_json, tz=excluded.tz, target_json=excluded.target_json,
		busy=excluded.busy, saved=excluded.saved, late=excluded.late, enabled=excluded.enabled, next_due_at=excluded.next_due_at`,
		s.TaskID, mustJSON(d.When), d.TZ, mustJSON(d.Target), d.Delivery.Busy, d.Delivery.Saved, d.Delivery.Late, enabled,
		nullInt(s.NextDueAt), nullStr(d.CreatedBySessionID))
	return err
}

const occCols = `id, schedule_task_id, due_at, definition_revision, spec_json, trigger, observed_at, state, reason, note,
	confirmed_at, resolved_session_id, child_task_id, notice_id, admitted_at, completed_at, missed_count,
	created_at, updated_at, revision, reserved_session_id`

func scanOccurrence(sc interface{ Scan(...any) error }) (Occurrence, error) {
	var (
		o                                    Occurrence
		spec                                 string
		confirmed, child, admitted, complete sql.NullInt64
		session, notice, reserved            sql.NullString
	)
	if err := sc.Scan(&o.ID, &o.ScheduleTaskID, &o.DueAt, &o.DefinitionRevision, &spec, &o.Trigger, &o.ObservedAt,
		&o.State, &o.Reason, &o.Note, &confirmed, &session, &child, &notice, &admitted, &complete, &o.MissedCount,
		&o.CreatedAt, &o.UpdatedAt, &o.Revision, &reserved); err != nil {
		return Occurrence{}, err
	}
	if err := json.Unmarshal([]byte(spec), &o.Spec); err != nil {
		return Occurrence{}, fmt.Errorf("run #%d spec: %w", o.ID, err)
	}
	o.ConfirmedAt, o.ChildTaskID, o.AdmittedAt, o.CompletedAt = confirmed.Int64, child.Int64, admitted.Int64, complete.Int64
	o.SessionID, o.NoticeID, o.ReservedSessionID = session.String, notice.String, reserved.String
	return o, nil
}

func queryOccurrences(ctx context.Context, q querier, where string, args ...any) ([]Occurrence, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+occCols+" FROM task_occurrences WHERE "+where, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Occurrence
	for rows.Next() {
		o, err := scanOccurrence(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func getOccurrence(ctx context.Context, q querier, id int64) (Occurrence, error) {
	os, err := queryOccurrences(ctx, q, "id = ?", id)
	if err != nil {
		return Occurrence{}, err
	}
	if len(os) == 0 {
		return Occurrence{}, fmt.Errorf("run #%d: %w", id, ErrOccurrenceNotFound)
	}
	return os[0], nil
}

// saveOccurrence is a CAS write of an occurrence's mutable columns.
func (r *Repo) saveOccurrence(ctx context.Context, tx *sql.Tx, o Occurrence) error {
	res, err := tx.ExecContext(ctx, `UPDATE task_occurrences SET state=?, reason=?, note=?, confirmed_at=?, resolved_session_id=?,
		child_task_id=?, notice_id=?, admitted_at=?, completed_at=?, updated_at=?, revision = revision + 1
		WHERE id = ? AND revision = ?`,
		o.State, o.Reason, o.Note, nullInt(o.ConfirmedAt), nullStr(o.SessionID), nullInt(o.ChildTaskID), nullStr(o.NoticeID),
		nullInt(o.AdmittedAt), nullInt(o.CompletedAt), r.now().UnixMilli(), o.ID, o.Revision)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		cur, err := getOccurrence(ctx, tx, o.ID)
		if err != nil {
			return err
		}
		return &OccurrenceConflictError{Current: cur}
	}
	return nil
}

// attachSchedules fills the template fields of the templates among recs.
func attachSchedules(ctx context.Context, q querier, recs []Record) error {
	idx := map[int64]int{}
	var ids []int64
	for i := range recs {
		if recs[i].template {
			idx[recs[i].ID] = i
			ids = append(ids, recs[i].ID)
		}
	}
	return inChunks(ids, func(chunk []int64) error {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		ph := placeholders(len(chunk))
		rows, err := q.QueryContext(ctx, "SELECT "+scheduleCols+" FROM task_schedules WHERE task_id IN ("+ph+")", args...)
		if err != nil {
			return err
		}
		enabled := map[int64]bool{}
		for rows.Next() {
			s, err := scanSchedule(rows)
			if err != nil {
				_ = rows.Close()
				return err
			}
			rec := &recs[idx[s.TaskID]]
			w, tgt, del := s.Def.When, s.Def.Target, s.Def.Delivery
			rec.When, rec.TZ, rec.Target, rec.Delivery, rec.Next = &w, s.Def.TZ, &tgt, &del, s.NextDueAt
			enabled[s.TaskID] = s.Enabled
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
		// latest: no later run of the same template exists. A recurring
		// template is failed only while its most recent run is; a later run
		// supersedes an older failure.
		rows, err = q.QueryContext(ctx, `SELECT o.schedule_task_id, o.state, o.id, o.reason, o.note,
			NOT EXISTS (SELECT 1 FROM task_occurrences l WHERE l.schedule_task_id = o.schedule_task_id AND l.due_at > o.due_at)
			FROM task_occurrences o
			WHERE o.state IN ('late','failed') AND o.schedule_task_id IN (`+ph+`) ORDER BY o.due_at, o.id`, args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var parent, id int64
			var state, reason, note string
			var latest bool
			if err := rows.Scan(&parent, &state, &id, &reason, &note, &latest); err != nil {
				return err
			}
			rec := &recs[idx[parent]]
			switch {
			case state == OccLate:
				rec.LateCount++
			case latest || rec.When == nil || rec.When.Kind == WhenOnce:
				rec.Failure = &RunFailure{OccurrenceID: id, Reason: reason, Note: note}
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err := attachRunStats(ctx, q, recs, idx, ph, args); err != nil {
			return err
		}
		for _, id := range chunk {
			rec := &recs[idx[id]]
			switch {
			case rec.Status == StatusDone:
			case !enabled[id]:
				rec.ScheduleState = "paused"
			case rec.LateCount > 0:
				rec.ScheduleState = OccLate
			case rec.Failure != nil:
				rec.ScheduleState = OccFailed
			default:
				rec.ScheduleState = "scheduled"
			}
		}
		return nil
	})
}

// attachRunStats fills RunStats on the templates in one chunk. A once task's
// last run is its newest one: Run now followed by an earlier date leaves an
// older run with a later due time (see touchTemplate).
func attachRunStats(ctx context.Context, q querier, recs []Record, idx map[int64]int, ph string, args []any) error {
	rows, err := q.QueryContext(ctx, `SELECT s.task_id, s.ran, s.first_at,
		l.due_at, l.state, l.completed_at, l.resolved_session_id, l.admitted_at,
		COALESCE(l.admitted_at IS NULL AND n.state = 'failed', 0)
		FROM (SELECT o.schedule_task_id AS task_id,
			SUM(o.state IN ('assigned','done')) AS ran,
			MIN(CASE WHEN o.state IN ('assigned','done') THEN o.due_at END) AS first_at
			FROM task_occurrences o WHERE o.schedule_task_id IN (`+ph+`) GROUP BY o.schedule_task_id) s
		JOIN task_schedules t ON t.task_id = s.task_id
		LEFT JOIN task_occurrences l ON l.id = (SELECT id FROM task_occurrences
			WHERE schedule_task_id = s.task_id AND state <> 'late'
			ORDER BY CASE json_extract(t.when_json, '$.kind') WHEN 'once' THEN 0 ELSE due_at END DESC, id DESC LIMIT 1)
		LEFT JOIN task_notifications n ON n.id = l.notice_id`, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var parent int64
		var ran sql.NullInt64
		var first, lastDue, lastDone, lastIn sql.NullInt64
		var lastState, lastSession sql.NullString
		var withdrawn bool
		if err := rows.Scan(&parent, &ran, &first, &lastDue, &lastState, &lastDone, &lastSession, &lastIn, &withdrawn); err != nil {
			return err
		}
		st := &RunStats{Ran: int(ran.Int64), FirstAt: first.Int64}
		if lastDue.Valid {
			st.Last = &LastRun{DueAt: lastDue.Int64, State: lastState.String, CompletedAt: lastDone.Int64,
				SessionID: lastSession.String, AdmittedAt: lastIn.Int64, Withdrawn: withdrawn}
		}
		recs[idx[parent]].RunStats = st
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_ = rows.Close()
	kept, err := q.QueryContext(ctx, "SELECT task_id, kept_at FROM task_schedule_reviews WHERE task_id IN ("+ph+")", args...)
	if err != nil {
		return err
	}
	defer func() { _ = kept.Close() }()
	for kept.Next() {
		var id, at int64
		if err := kept.Scan(&id, &at); err != nil {
			return err
		}
		recs[idx[id]].KeptAt = at
	}
	return kept.Err()
}

// Keep records that the user reviewed a recurring task and wants it to go on
// running: For you stops asking about it. The template's revision moves so
// every client sees the change.
func (r *Repo) Keep(ctx context.Context, taskID, revision int64) (Record, error) {
	if revision <= 0 {
		return Record{}, invalid("revision is required")
	}
	var out Record
	err := r.write(ctx, func(tx *sql.Tx) (bool, error) {
		cur, err := getRecord(ctx, tx, taskID)
		if err != nil {
			return false, err
		}
		if !cur.template || cur.When == nil || cur.When.Kind != WhenRepeat {
			return false, invalid("only a recurring task can be kept")
		}
		if cur.Revision != revision {
			return false, &ConflictError{Current: cur}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_schedule_reviews(task_id, kept_at) VALUES (?, ?)
			ON CONFLICT(task_id) DO UPDATE SET kept_at = excluded.kept_at`, taskID, r.now().UnixMilli()); err != nil {
			return false, err
		}
		if err := r.saveTask(ctx, tx, cur, revision); err != nil {
			return false, err
		}
		out, err = getRecord(ctx, tx, taskID)
		return true, err
	})
	return out, err
}

// createSchedule writes the definition of a template inserted in tx.
func (r *Repo) createSchedule(ctx context.Context, tx *sql.Tx, taskID int64, def ScheduleDef, next int64) error {
	return saveSchedule(ctx, tx, scheduleRow{TaskID: taskID, Def: def, Enabled: true, NextDueAt: next})
}

// checkTemplateInput validates an owner create of a template and returns its
// first cursor.
func (r *Repo) checkTemplateInput(in *CreateInput, rec *Record) (int64, error) {
	if in.Place != "" && in.Place != PlaceYou {
		return 0, invalid("a scheduled task is yours until it runs")
	}
	if in.RequesterSessionID != "" || in.AssigneeSessionID != "" || in.Deliver != "" {
		return 0, invalid("a scheduled task has no requester or assignee")
	}
	if rec.Status != StatusPending {
		return 0, invalid("a scheduled task starts pending")
	}
	now := r.now()
	loc, err := in.Schedule.normalize(now, false)
	if err != nil {
		return 0, err
	}
	rec.Place = PlaceYou
	return in.Schedule.firstDue(now, loc)
}

func specOf(rec Record, def ScheduleDef) OccurrenceSpec {
	sp := OccurrenceSpec{V: 1, Title: rec.Title, Description: rec.Description, WaitsFor: rec.WaitsFor,
		ProjectKey: rec.ProjectKey, ProjectCWD: rec.ProjectCWD, When: def.When, TZ: def.TZ, Target: def.Target,
		Delivery: def.Delivery, CreatedBySessionID: def.CreatedBySessionID}
	for _, s := range rec.Subtasks {
		sp.Subtasks = append(sp.Subtasks, SpecSubtask{Title: s.Title})
	}
	return sp
}

// slotPlan is what consuming a template's cursor produces.
type slotPlan struct {
	due, next int64 // next 0: nothing left
	missed    int
}

// planSlot computes the slot to consume from cursor. A cursor already past is
// caught up by coalescing: only the latest slot at or before now is kept and
// the earlier ones are counted. A cursor still in the future (Run now, Skip
// next) is consumed early and the rule continues after it.
func planSlot(def ScheduleDef, cursor int64, now time.Time) (slotPlan, error) {
	if def.When.Kind == WhenOnce {
		return slotPlan{due: cursor}, nil
	}
	loc, err := LoadZone(def.TZ)
	if err != nil {
		return slotPlan{}, err
	}
	p := slotPlan{due: cursor}
	for i := 0; ; i++ {
		n, err := NextSlot(*def.When.Rule, time.UnixMilli(p.due), loc)
		if err != nil {
			return slotPlan{}, err
		}
		if n.After(now) || cursor > now.UnixMilli() {
			p.next = n.UnixMilli()
			return p, nil
		}
		if i > 200000 {
			return slotPlan{}, fmt.Errorf("schedule catch-up does not end")
		}
		p.due, p.missed = n.UnixMilli(), p.missed+1
	}
}

// errSlotGone reports that a consumption decided on a stale read no longer
// applies: another writer consumed, edited, paused or deleted first.
var errSlotGone = errors.New("slot no longer due")

// consume is one slot consumption (T0): the occurrence INSERT, the cursor
// move and the template's summary commit together. expectRev 0 skips the
// template revision check (the timer); an owner control passes the revision
// and due time it saw, so a retry never consumes the following slot.
func (r *Repo) consume(ctx context.Context, taskID, expectRev, expectDue int64, trigger string) (Occurrence, error) {
	now := r.now()
	rd, err := r.reader()
	if err != nil {
		return Occurrence{}, err
	}
	if rd == nil {
		return Occurrence{}, notAvailable(taskID)
	}
	// The calendar is walked outside the writer lock; the transaction below
	// checks the definition it was computed from is still the current one.
	seen, ok, err := getSchedule(ctx, rd, taskID)
	if err != nil {
		return Occurrence{}, err
	}
	if !ok {
		if expectRev == 0 {
			return Occurrence{}, errSlotGone
		}
		return Occurrence{}, r.controlTarget(ctx, rd, taskID)
	}
	plan, err := planSlot(seen.Def, expectDue, now)
	if err != nil {
		return Occurrence{}, err
	}
	if r.hookAfterPlan != nil {
		r.hookAfterPlan()
	}
	var out Occurrence
	err = r.write(ctx, func(tx *sql.Tx) (bool, error) {
		cur, err := getRecord(ctx, tx, taskID)
		if err != nil {
			if expectRev == 0 && errors.Is(err, ErrNotFound) {
				return false, errSlotGone
			}
			return false, err
		}
		s, ok, err := getSchedule(ctx, tx, taskID)
		if err != nil {
			return false, err
		}
		if expectRev != 0 {
			if cur.Revision != expectRev {
				return false, &ConflictError{Current: cur}
			}
			if ok && !s.Enabled {
				return false, invalid("the schedule is paused; resume it first")
			}
		}
		stale := !ok || !s.Enabled || s.NextDueAt != expectDue || s.whenJSON != seen.whenJSON || s.Def.TZ != seen.Def.TZ ||
			cur.Status == StatusDone || cur.ArchivedAt != 0
		if stale {
			if expectRev == 0 {
				return false, errSlotGone
			}
			return false, &ConflictError{Current: cur}
		}
		if trigger != TriggerSkipNext && s.Def.When.Kind == WhenRepeat {
			superseded, err := r.supersedeUndelivered(ctx, tx, taskID)
			if err != nil {
				return false, err
			}
			plan.missed += superseded
		}
		o := Occurrence{ScheduleTaskID: taskID, DueAt: plan.due, DefinitionRevision: cur.Revision,
			Spec: specOf(cur, s.Def), Trigger: trigger, ObservedAt: now.UnixMilli(), MissedCount: plan.missed}
		switch {
		case trigger == TriggerRunNow:
			o.State = OccReady
		case trigger == TriggerSkipNext:
			o.State, o.Reason = OccSkipped, ReasonOwnerSkip
		case now.UnixMilli()-plan.due < LateAfter.Milliseconds():
			o.State = OccReady
		case s.Def.Delivery.Late == LateRun:
			o.State = OccReady
		case s.Def.Delivery.Late == LateSkip:
			o.State, o.Reason = OccSkipped, ReasonLateSkip
		default:
			o.State = OccLate
		}
		if o.ID, err = r.insertOccurrence(ctx, tx, o); err != nil {
			return false, err
		}
		res, err := tx.ExecContext(ctx, "UPDATE task_schedules SET next_due_at = ? WHERE task_id = ? AND next_due_at = ?",
			nullInt(plan.next), taskID, expectDue)
		if err != nil {
			return false, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return false, fmt.Errorf("schedule #%d cursor moved inside its transaction", taskID)
		}
		if err := r.touchTemplate(ctx, tx, cur, o); err != nil {
			return false, err
		}
		out, err = getOccurrence(ctx, tx, o.ID)
		return true, err
	})
	return out, err
}

// supersedeUndelivered coalesces a recurring template's earlier runs into the
// one a new slot (its timer or Run now) is about to create, so a recurrence
// has one pending candidate: every run not admitted by its session (ready,
// late, or assigned with its notice waiting or reserved), whoever authorized
// it, is skipped as superseded and gives up its child and assignment. It
// returns how many slots the new run stands for in their place, their own
// coalesced slots included. A run whose delivery is uncertain (reserved
// without an acknowledgment, or already such a decision) may have run: it
// goes to history without being counted. Only an admitted run is left
// alone: its child's status does not keep it.
//
// The caller serializes it with the delivery attempts' short span from
// reservation to acknowledgment or refusal, so a reserved assignment seen
// here is not in flight.
func (r *Repo) supersedeUndelivered(ctx context.Context, tx *sql.Tx, taskID int64) (int, error) {
	os, err := queryOccurrences(ctx, tx, `schedule_task_id = ? AND state IN ('ready','assigned','late')
		AND admitted_at IS NULL ORDER BY id`, taskID)
	if err != nil {
		return 0, err
	}
	now := r.now().UnixMilli()
	n := 0
	for _, o := range os {
		uncertain := o.State == OccLate && o.Reason == ReasonUncertain
		if o.NoticeID != "" {
			var state string
			if err := tx.QueryRowContext(ctx, "SELECT state FROM task_notifications WHERE id = ?", o.NoticeID).Scan(&state); err != nil {
				return 0, err
			}
			reason := ReasonSuperseded
			switch state {
			case NoticePending, NoticeHeld:
			case NoticeSent:
				uncertain, reason = true, ReasonUncertain
			default:
				continue
			}
			if _, err := tx.ExecContext(ctx, `UPDATE task_notifications SET state = 'failed', reason = ?, updated_at = ?
				WHERE id = ?`, reason, now, o.NoticeID); err != nil {
				return 0, err
			}
		}
		if o.ChildTaskID != 0 {
			if _, err := tx.ExecContext(ctx, "DELETE FROM tasks WHERE id = ?", o.ChildTaskID); err != nil {
				return 0, err
			}
		}
		o.ChildTaskID, o.NoticeID, o.SessionID = 0, "", ""
		o.State, o.Reason, o.Note = OccSkipped, ReasonSuperseded, "Superseded by a later run"
		if uncertain {
			o.Note = "Superseded by a later run; it may already have been delivered"
		} else {
			n += 1 + o.MissedCount
		}
		if err := r.saveOccurrence(ctx, tx, o); err != nil {
			return 0, err
		}
	}
	return n, nil
}

// SlotDue reports whether a recurring template has a slot due that the
// planner has not taken yet: a delivery of one of its older runs would be
// superseded by it, and waits for it instead.
func (r *Repo) SlotDue(ctx context.Context, taskID int64) (bool, error) {
	rd, err := r.reader()
	if err != nil || rd == nil {
		return false, err
	}
	var due bool
	err = rd.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM task_schedules WHERE task_id = ? AND enabled = 1
		AND json_extract(when_json, '$.kind') = ? AND next_due_at IS NOT NULL AND next_due_at <= ?)`,
		taskID, WhenRepeat, r.now().UnixMilli()).Scan(&due)
	return due, err
}

// controlTarget is the error for an owner control on a task that is not an
// active template.
func (r *Repo) controlTarget(ctx context.Context, q querier, taskID int64) error {
	if _, err := getRecord(ctx, q, taskID); err != nil {
		return err
	}
	return invalid("task #%d is not scheduled", taskID)
}

func (r *Repo) insertOccurrence(ctx context.Context, tx *sql.Tx, o Occurrence) (int64, error) {
	now := r.now().UnixMilli()
	res, err := tx.ExecContext(ctx, `INSERT INTO task_occurrences(schedule_task_id, due_at, definition_revision, spec_json,
		trigger, observed_at, state, reason, note, confirmed_at, missed_count, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		o.ScheduleTaskID, o.DueAt, o.DefinitionRevision, mustJSON(o.Spec), o.Trigger, o.ObservedAt, o.State, o.Reason,
		o.Note, nullInt(o.ConfirmedAt), o.MissedCount, now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// touchTemplate records on the template that one of its runs changed: its
// revision moves (so stale owner forms conflict), and a once template whose
// run was skipped or finished follows it to Done.
func (r *Repo) touchTemplate(ctx context.Context, tx *sql.Tx, tmpl Record, o Occurrence) error {
	once := o.Spec.When.Kind == WhenOnce
	if once {
		// An older run (Run now, then a new date) does not speak for the
		// template while a newer run or an accepted date is still pending.
		var drives bool
		if err := tx.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1 FROM task_schedules WHERE task_id = ? AND next_due_at IS NOT NULL)
			AND NOT EXISTS (SELECT 1 FROM task_occurrences WHERE schedule_task_id = ? AND id > ?)`,
			tmpl.ID, tmpl.ID, o.ID).Scan(&drives); err != nil {
			return err
		}
		once = drives
	}
	switch {
	case once && o.State == OccSkipped && tmpl.Status != StatusDone:
		r.applyStatus(&tmpl, StatusDone)
		tmpl.CompletionNote = skippedNote
	case once && o.State == OccDone && tmpl.Status != StatusDone:
		r.applyStatus(&tmpl, StatusDone)
		tmpl.CompletionNote = o.Note
	case once && o.State != OccDone && o.State != OccSkipped && tmpl.Status == StatusDone:
		r.applyStatus(&tmpl, StatusPending)
	case once && (o.State == OccLate || o.State == OccReady || o.State == OccAssigned):
		// Rerouting, admission, or a restart's late gate can put an
		// archived run back in play. It must be visible again.
		tmpl.ArchivedAt = 0
	}
	return r.saveTask(ctx, tx, tmpl, tmpl.Revision)
}

// touchTemplateByID is touchTemplate for a template that may have been
// deleted: authorized runs outlive it.
func (r *Repo) touchTemplateByID(ctx context.Context, tx *sql.Tx, o Occurrence) error {
	tmpl, err := getRecord(ctx, tx, o.ScheduleTaskID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return r.touchTemplate(ctx, tx, tmpl, o)
}

// MaterializeDue consumes every enabled template whose cursor is at or before
// now (at most limit of them), and returns the occurrences it created. It is
// the scheduler's T0: safe to repeat, and safe against another process doing
// the same, because each consumption checks the cursor it read.
func (r *Repo) MaterializeDue(ctx context.Context, limit int) ([]Occurrence, error) {
	rd, err := r.reader()
	if err != nil || rd == nil {
		return nil, err
	}
	rows, err := rd.QueryContext(ctx, `SELECT task_id, next_due_at FROM task_schedules
		WHERE enabled = 1 AND next_due_at IS NOT NULL AND next_due_at <= ? ORDER BY next_due_at, task_id LIMIT ?`,
		r.now().UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	type due struct{ id, at int64 }
	var list []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.id, &d.at); err != nil {
			_ = rows.Close()
			return nil, err
		}
		list = append(list, d)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return nil, err
	}
	var out []Occurrence
	for _, d := range list {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		o, err := r.consume(ctx, d.id, 0, d.at, TriggerTimer)
		if errors.Is(err, errSlotGone) {
			continue
		}
		if err != nil {
			return out, err
		}
		out = append(out, o)
	}
	return out, nil
}

// NextDueAt is the earliest cursor of an enabled template, 0 when none.
func (r *Repo) NextDueAt(ctx context.Context) (int64, error) {
	rd, err := r.reader()
	if err != nil || rd == nil {
		return 0, err
	}
	var next sql.NullInt64
	err = rd.QueryRowContext(ctx, `SELECT MIN(next_due_at) FROM task_schedules WHERE enabled = 1 AND next_due_at IS NOT NULL`).Scan(&next)
	return next.Int64, err
}

// RunNow consumes the template's next slot now, as an authorized run: it is
// that slot early, not an extra run. dueAt and revision are what the owner
// saw, so a retried request cannot consume the following slot.
func (r *Repo) RunNow(ctx context.Context, taskID, revision, dueAt int64) (Occurrence, error) {
	if revision <= 0 || dueAt <= 0 {
		return Occurrence{}, invalid("revision and due time are required")
	}
	return r.consume(ctx, taskID, revision, dueAt, TriggerRunNow)
}

// SkipNext records the next slot of an active recurring template as skipped
// and moves on to the following one.
func (r *Repo) SkipNext(ctx context.Context, taskID, revision, dueAt int64) (Occurrence, error) {
	if revision <= 0 || dueAt <= 0 {
		return Occurrence{}, invalid("revision and due time are required")
	}
	if err := r.requireRepeat(ctx, taskID); err != nil {
		return Occurrence{}, err
	}
	return r.consume(ctx, taskID, revision, dueAt, TriggerSkipNext)
}

func (r *Repo) requireRepeat(ctx context.Context, taskID int64) error {
	rd, err := r.reader()
	if err != nil {
		return err
	}
	if rd == nil {
		return notAvailable(taskID)
	}
	s, ok, err := getSchedule(ctx, rd, taskID)
	if err != nil {
		return err
	}
	if !ok {
		return r.controlTarget(ctx, rd, taskID)
	}
	if s.Def.When.Kind != WhenRepeat {
		return invalid("only a recurring task can skip its next run")
	}
	return nil
}

// Pause stops a recurring template from consuming slots. Runs already
// authorized continue; late decisions stay answerable.
func (r *Repo) Pause(ctx context.Context, taskID, revision int64) (Record, error) {
	return r.setEnabled(ctx, taskID, revision, false)
}

// Resume re-enables a recurring template. The paused dates are not caught
// up: the next slot is strictly after now.
func (r *Repo) Resume(ctx context.Context, taskID, revision int64) (Record, error) {
	return r.setEnabled(ctx, taskID, revision, true)
}

func (r *Repo) setEnabled(ctx context.Context, taskID, revision int64, enabled bool) (Record, error) {
	if revision <= 0 {
		return Record{}, invalid("revision is required")
	}
	return r.setEnabledAs(ctx, nil, taskID, revision, enabled)
}

// AgentPause and AgentResume are the session's own Pause and Resume: only on
// a recurring task it scheduled, at its current revision.
func (r *Repo) AgentPause(ctx context.Context, a Actor, taskID int64) (Record, error) {
	return r.setEnabledAs(ctx, a.ownSchedule, taskID, 0, false)
}

func (r *Repo) AgentResume(ctx context.Context, a Actor, taskID int64) (Record, error) {
	return r.setEnabledAs(ctx, a.ownSchedule, taskID, 0, true)
}

// ownSchedule allows a gesture only on a template this session scheduled
// (its creator), checked inside the gesture's transaction. A task it cannot
// read does not exist for it.
func (a Actor) ownSchedule(t *Record) error {
	if !a.reads(t) {
		return notAvailable(t.ID)
	}
	if !t.template {
		return invalid("task #%d is not a scheduled task: pause, resume and delete only act on a task you scheduled", t.ID)
	}
	if t.CreatedBySessionID == "" || t.CreatedBySessionID != a.SessionID {
		return ErrForbidden
	}
	return nil
}

// setEnabledAs is Pause/Resume behind guard; with a guard, revision 0 means
// the current one.
func (r *Repo) setEnabledAs(ctx context.Context, guard func(*Record) error, taskID, revision int64, enabled bool) (Record, error) {
	var out Record
	err := r.write(ctx, func(tx *sql.Tx) (bool, error) {
		cur, err := getRecord(ctx, tx, taskID)
		if errors.Is(err, ErrNotFound) && guard != nil {
			return false, notAvailable(taskID)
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
		s, ok, err := getSchedule(ctx, tx, taskID)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, invalid("task #%d is not scheduled", taskID)
		}
		if s.Def.When.Kind != WhenRepeat {
			return false, invalid("only a recurring task can be paused")
		}
		if cur.Revision != revision {
			return false, &ConflictError{Current: cur}
		}
		if s.Enabled == enabled {
			out = cur
			return false, nil
		}
		s.Enabled = enabled
		if enabled {
			if s.NextDueAt, err = r.cursorAfterEdit(ctx, tx, taskID, s.Def); err != nil {
				return false, err
			}
		}
		if err := saveSchedule(ctx, tx, s); err != nil {
			return false, err
		}
		if err := r.saveTask(ctx, tx, cur, revision); err != nil {
			return false, err
		}
		out, err = getRecord(ctx, tx, taskID)
		return true, err
	})
	return out, err
}

// cursorAfterEdit is a recurring template's next slot after a rule change or
// a resume: strictly after now, and after every slot already consumed (a
// slot taken early by Run now is not offered again).
func (r *Repo) cursorAfterEdit(ctx context.Context, q querier, taskID int64, def ScheduleDef) (int64, error) {
	loc, err := LoadZone(def.TZ)
	if err != nil {
		return 0, err
	}
	var last sql.NullInt64
	if err := q.QueryRowContext(ctx, "SELECT MAX(due_at) FROM task_occurrences WHERE schedule_task_id = ?", taskID).Scan(&last); err != nil {
		return 0, err
	}
	after := r.now()
	if last.Valid && time.UnixMilli(last.Int64).After(after) {
		after = time.UnixMilli(last.Int64)
	}
	t, err := NextSlot(*def.When.Rule, after, loc)
	if err != nil {
		return 0, err
	}
	return t.UnixMilli(), nil
}

// editSchedule applies an owner's new definition to a template, from its
// next unconsumed slot on: occurrences already taken keep their snapshot.
func (r *Repo) editSchedule(ctx context.Context, tx *sql.Tx, cur *Record, def ScheduleDef) error {
	s, ok, err := getSchedule(ctx, tx, cur.ID)
	if err != nil {
		return err
	}
	if !ok {
		return invalid("task #%d is not scheduled", cur.ID)
	}
	if cur.Status == StatusDone {
		return invalid("a finished scheduled task cannot be rescheduled")
	}
	def.CreatedBySessionID = s.Def.CreatedBySessionID
	sameOnce := def.When.Kind == WhenOnce && s.Def.When.Kind == WhenOnce && def.When.At == s.Def.When.At
	if _, err := def.normalize(r.now(), sameOnce); err != nil {
		return err
	}
	var runs int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_occurrences WHERE schedule_task_id = ?", cur.ID).Scan(&runs); err != nil {
		return err
	}
	if def.When.Kind != s.Def.When.Kind && runs > 0 {
		return invalid("a task that already ran cannot change between once and recurring")
	}
	calendarChanged := mustJSON(def.When) != s.whenJSON || def.TZ != s.Def.TZ
	s.Def = def
	if calendarChanged {
		if def.When.Kind == WhenOnce {
			var taken int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_occurrences WHERE schedule_task_id = ? AND due_at = ?",
				cur.ID, def.When.At).Scan(&taken); err != nil {
				return err
			}
			if taken > 0 {
				return invalid("that time already ran")
			}
			s.NextDueAt = def.When.At
			// A new date revives an archived one-off. consume ignores archives.
			cur.ArchivedAt = 0
		} else {
			if s.NextDueAt, err = r.cursorAfterEdit(ctx, tx, cur.ID, def); err != nil {
				return err
			}
		}
	}
	return saveSchedule(ctx, tx, s)
}

// ConfirmOccurrence answers a late run: "run" authorizes it (once), "skip"
// settles it. revision is the occurrence's; of two answers one wins.
func (r *Repo) ConfirmOccurrence(ctx context.Context, id, revision int64, action string) (Occurrence, error) {
	if action != LateRun && action != LateSkip {
		return Occurrence{}, invalid("action must be %q or %q", LateRun, LateSkip)
	}
	var out Occurrence
	err := r.write(ctx, func(tx *sql.Tx) (bool, error) {
		o, err := getOccurrence(ctx, tx, id)
		if err != nil {
			return false, err
		}
		if o.Revision != revision || o.State != OccLate {
			return false, &OccurrenceConflictError{Current: o}
		}
		if action == LateRun {
			o.State, o.ConfirmedAt = OccReady, r.now().UnixMilli()
		} else {
			o.State, o.Reason = OccSkipped, ReasonOwnerSkip
		}
		if err := r.saveOccurrence(ctx, tx, o); err != nil {
			return false, err
		}
		if err := r.touchTemplateByID(ctx, tx, o); err != nil {
			return false, err
		}
		out, err = getOccurrence(ctx, tx, id)
		return true, err
	})
	return out, err
}

// ReadyOccurrences lists the authorized runs still waiting for their child
// and assignment, oldest first.
func (r *Repo) ReadyOccurrences(ctx context.Context) ([]Occurrence, error) {
	rd, err := r.reader()
	if err != nil || rd == nil {
		return nil, err
	}
	return queryOccurrences(ctx, rd, "state = 'ready' ORDER BY due_at, id")
}

// Occurrence returns one run.
func (r *Repo) Occurrence(ctx context.Context, id int64) (Occurrence, error) {
	rd, err := r.reader()
	if err != nil {
		return Occurrence{}, err
	}
	if rd == nil {
		return Occurrence{}, fmt.Errorf("run #%d: %w", id, ErrOccurrenceNotFound)
	}
	return getOccurrence(ctx, rd, id)
}

// OccurrenceForNotice returns the run whose current assignment is noticeID.
// The dispatcher uses it to apply the run's frozen delivery policy (busy
// wait). A superseded notice of a rerouted run maps to nothing.
func (r *Repo) OccurrenceForNotice(ctx context.Context, noticeID string) (Occurrence, bool, error) {
	rd, err := r.reader()
	if err != nil || rd == nil {
		return Occurrence{}, false, err
	}
	os, err := queryOccurrences(ctx, rd, "notice_id = ?", noticeID)
	if err != nil || len(os) == 0 {
		return Occurrence{}, false, err
	}
	return os[0], true, nil
}

// LateRuns returns every run of a template waiting for the owner's answer,
// oldest first, whatever page of Runs they fall on.
func (r *Repo) LateRuns(ctx context.Context, taskID int64) ([]Occurrence, error) {
	rd, err := r.reader()
	if err != nil || rd == nil {
		return nil, err
	}
	return queryOccurrences(ctx, rd, "schedule_task_id = ? AND state = 'late' ORDER BY due_at, id", taskID)
}

// Runs returns a template's runs newest first, before beforeID when it is not 0.
func (r *Repo) Runs(ctx context.Context, taskID, beforeID int64, limit int) ([]Occurrence, error) {
	rd, err := r.reader()
	if err != nil || rd == nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 20
	}
	if beforeID > 0 {
		return queryOccurrences(ctx, rd, "schedule_task_id = ? AND id < ? ORDER BY id DESC LIMIT ?", taskID, beforeID, limit)
	}
	return queryOccurrences(ctx, rd, "schedule_task_id = ? ORDER BY id DESC LIMIT ?", taskID, limit)
}

// AssignOccurrence is the scheduler's T1: for a ready run, the child task on
// dest's checklist, its one assignment notice and the links commit together.
// An already assigned or finished run is returned as it is, so a retry after
// a lost response creates nothing. A snapshotted dependency that no longer
// exists fails the run (template_invalid) instead of being dropped.
func (r *Repo) AssignOccurrence(ctx context.Context, id int64, dest Destination) (Occurrence, error) {
	if dest.SessionID == "" {
		return Occurrence{}, invalid("a run needs a session")
	}
	var out Occurrence
	err := r.write(ctx, func(tx *sql.Tx) (bool, error) {
		o, err := getOccurrence(ctx, tx, id)
		if err != nil {
			return false, err
		}
		switch o.State {
		case OccAssigned, OccDone:
			out = o
			return false, nil
		case OccReady:
		default:
			return false, &OccurrenceConflictError{Current: o}
		}
		for _, w := range o.Spec.WaitsFor {
			var one int
			err := tx.QueryRowContext(ctx, "SELECT 1 FROM tasks WHERE id = ?", w).Scan(&one)
			if errors.Is(err, sql.ErrNoRows) {
				o.State, o.Reason, o.Note = OccFailed, ReasonTemplateInvalid, fmt.Sprintf("task #%d it waits for no longer exists", w)
				if err := r.saveOccurrence(ctx, tx, o); err != nil {
					return false, err
				}
				if err := r.touchTemplateByID(ctx, tx, o); err != nil {
					return false, err
				}
				out, err = getOccurrence(ctx, tx, id)
				return true, err
			}
			if err != nil {
				return false, err
			}
		}
		if err := r.deliverOccurrence(ctx, tx, &o, dest); err != nil {
			return false, err
		}
		out, err = getOccurrence(ctx, tx, id)
		return true, err
	})
	return out, err
}

// deliverOccurrence gives o a child on dest (reusing an existing one) and a
// new current assignment notice, and saves it as assigned.
func (r *Repo) deliverOccurrence(ctx context.Context, tx *sql.Tx, o *Occurrence, dest Destination) error {
	key := projectKeyFor(dest.ProjectKey, dest.ProjectCWD)
	if o.ChildTaskID == 0 {
		child := Record{Title: o.Spec.Title, Description: o.Spec.Description, Status: StatusPending, Place: PlaceAgent,
			ProjectKey: key, ProjectCWD: dest.ProjectCWD, AssigneeSessionID: dest.SessionID}
		subs := make([]SubtaskInput, 0, len(o.Spec.Subtasks))
		for _, s := range o.Spec.Subtasks {
			subs = append(subs, SubtaskInput{Title: s.Title})
		}
		id, err := r.insertTask(ctx, tx, child, subs, o.Spec.WaitsFor)
		if err != nil {
			return err
		}
		o.ChildTaskID = id
	} else {
		res, err := tx.ExecContext(ctx, `UPDATE tasks SET assignee_session_id = ?, project_key = ?, project_cwd = ?,
			updated_at = ?, revision = revision + 1 WHERE id = ? AND place = 'agent'`,
			dest.SessionID, nullStr(key), nullStr(dest.ProjectCWD), r.now().UnixMilli(), o.ChildTaskID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return invalid("run #%d lost its task #%d", o.ID, o.ChildTaskID)
		}
	}
	child, err := getRecord(ctx, tx, o.ChildTaskID)
	if err != nil {
		return err
	}
	own := o.Spec.CreatedBySessionID != "" && o.Spec.CreatedBySessionID == dest.SessionID
	noticeID, err := r.insertNotice(ctx, tx, child.ID, NoticeAssigned, dest.SessionID, o.Spec.Delivery.Saved,
		fmt.Sprintf("Scheduled task #%d", child.ID), scheduledText(*o, child, own))
	if err != nil {
		return err
	}
	o.State, o.Reason, o.Note = OccAssigned, "", ""
	o.NoticeID, o.SessionID = noticeID, dest.SessionID
	if err := r.saveOccurrence(ctx, tx, *o); err != nil {
		return err
	}
	return r.touchTemplateByID(ctx, tx, *o)
}

// scheduledText is the assignment an agent reads for a run. The owner's text
// is quoted as data, like every notice. It names what the session can do
// with the schedule: stop it when it scheduled it itself (own), or tell the
// user, who is the only one who can.
func scheduledText(o Occurrence, child Record, own bool) string {
	var b strings.Builder
	due := time.UnixMilli(o.DueAt).UTC()
	if loc, err := LoadZone(o.Spec.TZ); err == nil {
		due = due.In(loc)
	}
	fmt.Fprintf(&b, "Scheduled task #%d %q is due (%s, %s). It is on your checklist as task #%d.\n",
		o.ScheduleTaskID, oneLine(child.Title), due.Format("2006-01-02 15:04"), o.Spec.TZ, child.ID)
	writeSnapshot(&b, child)
	fmt.Fprintf(&b, "When you finish, mark this run done with the tasks tool (action \"done\", id %d). Task #%d is the schedule, not this run: do not mark it done.", child.ID, o.ScheduleTaskID)
	if o.Spec.When.Kind == WhenRepeat {
		if own {
			fmt.Fprintf(&b, " If it should stop repeating, pause or delete it (action \"pause\" or \"delete\", id %d).", o.ScheduleTaskID)
		} else {
			b.WriteString(" Only the user can pause or delete the schedule: if it should stop, say so.")
		}
	}
	return b.String()
}

// FailOccurrence marks a ready run as not sent: its target could not be
// resolved or provisioned. The owner decides what happens next.
func (r *Repo) FailOccurrence(ctx context.Context, id int64, reason, note string) (Occurrence, error) {
	if reason == "" {
		return Occurrence{}, invalid("a failure needs a reason")
	}
	var out Occurrence
	err := r.write(ctx, func(tx *sql.Tx) (bool, error) {
		o, err := getOccurrence(ctx, tx, id)
		if err != nil {
			return false, err
		}
		if o.State != OccReady {
			return false, &OccurrenceConflictError{Current: o}
		}
		o.State, o.Reason, o.Note = OccFailed, reason, note
		if err := r.saveOccurrence(ctx, tx, o); err != nil {
			return false, err
		}
		if err := r.touchTemplateByID(ctx, tx, o); err != nil {
			return false, err
		}
		out, err = getOccurrence(ctx, tx, id)
		return true, err
	})
	return out, err
}

// RerouteOccurrence sends a failed, never admitted run to another existing
// session: the same child moves there and gets one new assignment notice.
// The old notice stays failed and is no longer the run's. Only the latest run
// of its template can be sent: a newer one already stands for the recurrence,
// which has one pending candidate.
func (r *Repo) RerouteOccurrence(ctx context.Context, id, revision int64, dest Destination) (Occurrence, error) {
	if dest.SessionID == "" {
		return Occurrence{}, invalid("choose a session")
	}
	var out Occurrence
	err := r.write(ctx, func(tx *sql.Tx) (bool, error) {
		o, err := getOccurrence(ctx, tx, id)
		if err != nil {
			return false, err
		}
		if o.Revision != revision || o.State != OccFailed || o.AdmittedAt != 0 {
			return false, &OccurrenceConflictError{Current: o}
		}
		var newer bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_occurrences
			WHERE schedule_task_id = ? AND id > ?)`, o.ScheduleTaskID, o.ID).Scan(&newer); err != nil {
			return false, err
		}
		if newer {
			return false, &OccurrenceConflictError{Current: o, Msg: "A newer run replaced this one"}
		}
		if o.NoticeID != "" {
			var state string
			if err := tx.QueryRowContext(ctx, "SELECT state FROM task_notifications WHERE id = ?", o.NoticeID).Scan(&state); err != nil {
				return false, err
			}
			if state != NoticeFailed {
				return false, &OccurrenceConflictError{Current: o}
			}
		}
		// The owner chose this session: it is the run's target from now on,
		// so a gate that withdraws the assignment sends Run back here, not
		// to the original target (nor a session reserved for it).
		o.Spec.Target = Target{Kind: TargetSession, ID: dest.SessionID}
		if _, err := tx.ExecContext(ctx, "UPDATE task_occurrences SET spec_json = ? WHERE id = ?", mustJSON(o.Spec), o.ID); err != nil {
			return false, err
		}
		if err := r.deliverOccurrence(ctx, tx, &o, dest); err != nil {
			return false, err
		}
		out, err = getOccurrence(ctx, tx, id)
		return true, err
	})
	return out, err
}

// settleChildStatus keeps a run in step with its child task inside the same
// transaction as the child's status write: completing the child completes
// the run (and a once template); reopening it reopens them, with no new
// assignment. A completion also withdraws an assignment notice that was
// never reserved, so finished work never wakes a session.
func (r *Repo) settleChildStatus(ctx context.Context, tx *sql.Tx, child Record) error {
	o, err := getOccurrence(ctx, tx, child.OccurrenceID)
	if err != nil {
		return err
	}
	if child.Status == StatusDone {
		if o.State == OccDone {
			if o.Note == child.CompletionNote {
				return nil
			}
			o.Note = child.CompletionNote
			return r.saveOccurrence(ctx, tx, o)
		}
		if o.State == OccLate {
			return nil
		}
		o.State, o.Reason, o.Note, o.CompletedAt = OccDone, "", child.CompletionNote, child.CompletedAt
		if o.NoticeID != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE task_notifications SET state = 'failed', reason = ?, updated_at = ?
				WHERE id = ? AND state IN ('pending','held')`, ReasonChildDone, r.now().UnixMilli(), o.NoticeID); err != nil {
				return err
			}
		}
	} else {
		if o.State != OccDone {
			return nil
		}
		o.State, o.Note, o.CompletedAt = OccAssigned, "", 0
	}
	if err := r.saveOccurrence(ctx, tx, o); err != nil {
		return err
	}
	return r.touchTemplateByID(ctx, tx, o)
}

// assignmentWithdrawn reports whether a run's current assignment was
// withdrawn by its completion before any reservation.
func assignmentWithdrawn(ctx context.Context, q querier, occurrenceID int64) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_occurrences o JOIN task_notifications n ON n.id = o.notice_id
		WHERE o.id = ? AND n.state = 'failed' AND n.reason = ?`, occurrenceID, ReasonChildDone).Scan(&n)
	return n > 0, err
}

// settleRemovedChild records that a run's child task is being deleted: the
// run is skipped (removed; after delivery its outcome is unknown) and its
// assignment can no longer be delivered. A finished run keeps its history.
// It reports whether the session may have received the assignment: a
// deletion is only worth telling a session that could have seen the task.
func (r *Repo) settleRemovedChild(ctx context.Context, tx *sql.Tx, occurrenceID int64) (bool, error) {
	o, err := getOccurrence(ctx, tx, occurrenceID)
	if err != nil {
		return false, err
	}
	if o.State == OccDone || o.State == OccSkipped {
		return true, nil
	}
	delivered := o.AdmittedAt != 0
	if o.NoticeID != "" {
		var state string
		if err := tx.QueryRowContext(ctx, "SELECT state FROM task_notifications WHERE id = ?", o.NoticeID).Scan(&state); err != nil {
			return false, err
		}
		delivered = delivered || state == NoticeSent || state == NoticeDelivered
		if _, err := tx.ExecContext(ctx, `UPDATE task_notifications SET state = 'failed', reason = ?, updated_at = ?
			WHERE id = ? AND state IN ('pending','held','sent')`, ReasonChildRemoved, r.now().UnixMilli(), o.NoticeID); err != nil {
			return false, err
		}
	}
	o.State, o.Reason = OccSkipped, ReasonChildRemoved
	o.Note = "Removed before delivery"
	if delivered {
		o.Note = "Removed after delivery; outcome unknown"
	}
	if err := r.saveOccurrence(ctx, tx, o); err != nil {
		return false, err
	}
	return delivered, r.touchTemplateByID(ctx, tx, o)
}

// settleDeletedTemplate settles the late decisions of a template being
// deleted: nobody can answer them any more. Authorized runs continue.
func (r *Repo) settleDeletedTemplate(ctx context.Context, tx *sql.Tx, taskID int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE task_occurrences SET state = 'skipped', reason = ?, updated_at = ?, revision = revision + 1
		WHERE schedule_task_id = ? AND state = 'late'`, ReasonScheduleDeleted, r.now().UnixMilli(), taskID)
	return err
}

// settleNotice keeps a run in step with a transition of its current notice,
// in the notice's transaction. Delivered means admitted. A failure before
// any reservation is "not sent"; one after a reservation or admission is a
// removal whose outcome is unknown, never "not sent".
func (r *Repo) settleNotice(ctx context.Context, tx *sql.Tx, noticeID, prevState string, c NoticeChange) error {
	os, err := queryOccurrences(ctx, tx, "notice_id = ?", noticeID)
	if err != nil || len(os) == 0 {
		return err
	}
	o := os[0]
	now := r.now().UnixMilli()
	switch {
	case c.State == NoticeDelivered || c.Admitted:
		if o.AdmittedAt != 0 {
			return nil
		}
		o.AdmittedAt = now
	case c.State == NoticeFailed && o.State == OccAssigned:
		deleted := c.Reason == ReasonSessionDeleted
		switch {
		case o.AdmittedAt != 0 || prevState == NoticeDelivered:
			o.State, o.Reason, o.Note = OccSkipped, c.Reason, "Failed after delivery; outcome unknown"
			if deleted {
				o.Reason, o.Note = ReasonDeletedAfterDeliver, "Removed after delivery; outcome unknown"
			}
		case prevState == NoticeSent:
			o.State, o.Reason, o.Note = OccSkipped, c.Reason, "Failed during delivery; outcome unknown"
			if deleted {
				o.Reason, o.Note = ReasonDeletedDuringDeliver, "Removed during delivery; outcome unknown"
			}
		default:
			o.State, o.Reason = OccFailed, c.Reason
		}
	default:
		return nil
	}
	if err := r.saveOccurrence(ctx, tx, o); err != nil {
		return err
	}
	return r.touchTemplateByID(ctx, tx, o)
}

// RegateOnRestart re-applies the late policy, at startup recovery, to runs
// that were authorized on time but never reached their session and whose due
// time is now ten minutes or more ago. ask returns them to late (their
// undelivered child and notice are withdrawn, so Run goes through T1 again),
// skip settles them, run lets them continue. Runs the owner confirmed or ran
// by hand, and runs already reserved or admitted, are never re-gated.
func (r *Repo) RegateOnRestart(ctx context.Context) (int, error) {
	var n int
	err := r.write(ctx, func(tx *sql.Tx) (bool, error) {
		n = 0
		now := r.now().UnixMilli()
		// A decision whose template is gone cannot be answered by anyone
		// (left by an earlier binary): settle it like the template's delete.
		res, err := tx.ExecContext(ctx, `UPDATE task_occurrences SET state = 'skipped', reason = ?, updated_at = ?, revision = revision + 1
			WHERE state = 'late' AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.id = schedule_task_id)`, ReasonScheduleDeleted, now)
		if err != nil {
			return false, err
		}
		orphans, _ := res.RowsAffected()
		n += int(orphans)
		// A run whose session's delete is still unsettled is left for that
		// settlement: re-gating it would hide it from the discard.
		cands, err := queryOccurrences(ctx, tx, `state IN ('ready','assigned') AND admitted_at IS NULL AND confirmed_at IS NULL
			AND trigger <> 'run_now' AND due_at <= ?
			AND NOT EXISTS (SELECT 1 FROM session_discards d WHERE `+boundToSession("d.session_id")+`)
			ORDER BY id`, now-LateAfter.Milliseconds())
		if err != nil {
			return false, err
		}
		for _, o := range cands {
			if o.Spec.Delivery.Late == LateRun {
				continue
			}
			var parent int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM tasks WHERE id = ?", o.ScheduleTaskID).Scan(&parent); err != nil {
				return false, err
			}
			if o.NoticeID != "" {
				var state string
				if err := tx.QueryRowContext(ctx, "SELECT state FROM task_notifications WHERE id = ?", o.NoticeID).Scan(&state); err != nil {
					return false, err
				}
				if state != NoticePending && state != NoticeHeld {
					continue
				}
				if _, err := tx.ExecContext(ctx, `UPDATE task_notifications SET state = 'failed', reason = ?, updated_at = ?
					WHERE id = ?`, ReasonRegated, now, o.NoticeID); err != nil {
					return false, err
				}
			}
			if o.ChildTaskID != 0 {
				if _, err := tx.ExecContext(ctx, "DELETE FROM tasks WHERE id = ?", o.ChildTaskID); err != nil {
					return false, err
				}
			}
			o.ChildTaskID, o.NoticeID, o.SessionID = 0, "", ""
			switch {
			case parent == 0:
				// Its template was deleted: nobody could answer the
				// question, and it must not run without the owner's OK.
				o.State, o.Reason = OccSkipped, ReasonScheduleDeleted
			case o.Spec.Delivery.Late == LateSkip:
				o.State, o.Reason = OccSkipped, ReasonLateSkip
			default:
				o.State, o.Reason = OccLate, ReasonRegated
			}
			if err := r.saveOccurrence(ctx, tx, o); err != nil {
				return false, err
			}
			if err := r.touchTemplateByID(ctx, tx, o); err != nil {
				return false, err
			}
			n++
		}
		return n > 0, nil
	})
	return n, err
}

// ReserveSession records the ID a ready run for a new session creates its
// session with, before the session exists: candidate the first time, the
// recorded one ever after, whatever happens to the run. Invisible to
// readers: it does not change the revision.
func (r *Repo) ReserveSession(ctx context.Context, id int64, candidate string) (string, error) {
	var out string
	err := r.write(ctx, func(tx *sql.Tx) (bool, error) {
		o, err := getOccurrence(ctx, tx, id)
		if err != nil {
			return false, err
		}
		if o.ReservedSessionID != "" {
			out = o.ReservedSessionID
			return false, nil
		}
		if o.State != OccReady || o.Spec.Target.Kind != TargetNew {
			return false, &OccurrenceConflictError{Current: o}
		}
		if candidate == "" {
			return false, invalid("a reservation needs a session ID")
		}
		if _, err := tx.ExecContext(ctx, "UPDATE task_occurrences SET reserved_session_id = ? WHERE id = ? AND reserved_session_id IS NULL",
			candidate, id); err != nil {
			return false, err
		}
		out = candidate
		return false, nil
	})
	return out, err
}

// MarkDeliveryUncertain settles a scheduled assignment that was reserved
// for delivery (sent) but whose admission was never recorded, once no
// attempt is in flight: it may or may not have reached its session, so it is
// never sent again on its own, whatever its transcript says. Its run becomes
// the owner's decision (late, delivery_uncertain): Run sends it again, which
// may duplicate the work; Skip settles it. Like a re-gated run, it gives up
// its child and assignment, so Run goes through T1 again. A run whose
// template is gone cannot be answered and is skipped. It reports whether the
// notice was settled.
func (r *Repo) MarkDeliveryUncertain(ctx context.Context, noticeID string) (bool, error) {
	var marked bool
	err := r.write(ctx, func(tx *sql.Tx) (bool, error) {
		marked = false
		os, err := queryOccurrences(ctx, tx, "notice_id = ? AND state = 'assigned' AND admitted_at IS NULL", noticeID)
		if err != nil || len(os) == 0 {
			return false, err
		}
		res, err := tx.ExecContext(ctx, `UPDATE task_notifications SET state = 'failed', reason = ?, updated_at = ?
			WHERE id = ? AND state = 'sent'`, ReasonUncertain, r.now().UnixMilli(), noticeID)
		if err != nil {
			return false, err
		}
		if k, _ := res.RowsAffected(); k != 1 {
			return false, nil
		}
		o := os[0]
		var parent int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM tasks WHERE id = ?", o.ScheduleTaskID).Scan(&parent); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM tasks WHERE id = ? AND status = ?", o.ChildTaskID, StatusPending); err != nil {
			return false, err
		}
		o.ChildTaskID, o.NoticeID, o.SessionID, o.ConfirmedAt = 0, "", "", 0
		o.State, o.Reason, o.Note = OccLate, ReasonUncertain, "It may already have been delivered"
		if parent == 0 {
			o.State = OccSkipped
		}
		if err := r.saveOccurrence(ctx, tx, o); err != nil {
			return false, err
		}
		marked = true
		return true, r.touchTemplateByID(ctx, tx, o)
	})
	return marked, err
}

// boundToSession is the SQL condition of a task_occurrences row whose
// session is the one named by the SQL expression id: the session it is
// delivered to now or, while it has none, the existing session its snapshot
// targets or, for a new session, the one reserved for it. A reroute makes its
// session the snapshot's target, so a rerouted run no longer belongs to its
// reserved session.
func boundToSession(id string) string {
	return `(task_occurrences.resolved_session_id = ` + id + `
		OR (COALESCE(task_occurrences.resolved_session_id, '') = '' AND CASE json_extract(task_occurrences.spec_json, '$.target.kind')
			WHEN 'session' THEN json_extract(task_occurrences.spec_json, '$.target.id') = ` + id + `
			WHEN 'new' THEN task_occurrences.reserved_session_id = ` + id + `
			ELSE 0 END))`
}

// SettleSessionDeleted settles every unfinished run bound to a deleted
// session (see boundToSession), whatever gate it waits at, and clears the
// session's discard intent.
// Undelivered work fails (session_deleted) and can be sent elsewhere; work
// reserved or admitted is skipped with an unknown outcome. Finished history
// is unchanged. The session's execution links are removed too.
func (r *Repo) SettleSessionDeleted(ctx context.Context, sessionID string) (int, error) {
	var n int
	err := r.write(ctx, func(tx *sql.Tx) (bool, error) {
		n = 0
		now := r.now().UnixMilli()
		os, err := queryOccurrences(ctx, tx, boundToSession("?1")+` AND state IN ('ready','assigned','late') ORDER BY id`,
			sessionID)
		if err != nil {
			return false, err
		}
		for _, o := range os {
			state := ""
			if o.NoticeID != "" {
				if err := tx.QueryRowContext(ctx, "SELECT state FROM task_notifications WHERE id = ?", o.NoticeID).Scan(&state); err != nil {
					return false, err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE task_notifications SET state = 'failed', reason = ?, updated_at = ?
					WHERE id = ? AND state IN ('pending','held','sent')`, ReasonSessionDeleted, now, o.NoticeID); err != nil {
					return false, err
				}
			}
			switch {
			case o.AdmittedAt != 0 || state == NoticeDelivered:
				o.State, o.Reason, o.Note = OccSkipped, ReasonDeletedAfterDeliver, "Removed after delivery; outcome unknown"
			case state == NoticeSent || (o.State == OccLate && o.Reason == ReasonUncertain):
				o.State, o.Reason, o.Note = OccSkipped, ReasonDeletedDuringDeliver, "Removed during delivery; outcome unknown"
			default:
				o.State, o.Reason = OccFailed, ReasonSessionDeleted
			}
			if err := r.saveOccurrence(ctx, tx, o); err != nil {
				return false, err
			}
			if err := r.touchTemplateByID(ctx, tx, o); err != nil {
				return false, err
			}
			n++
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM session_discards WHERE session_id = ?", sessionID); err != nil {
			return false, err
		}
		questions, err := r.settleDeletedQuestions(ctx, tx, sessionID, now)
		if err != nil {
			return false, err
		}
		// The deleted session executes nothing any more: its tasks stay on
		// the owner's checklist, without an executor.
		res, err := tx.ExecContext(ctx, "DELETE FROM task_execution_links WHERE session_id = ?", sessionID)
		if err != nil {
			return false, err
		}
		links, _ := res.RowsAffected()
		return n > 0 || questions || links > 0, nil
	})
	return n, err
}

// MarkSessionDiscarding records, before a saved session's file is unlinked,
// that its delete is under way: the runs bound to it are neither given it
// again nor re-gated while the intent stands. Invisible to readers: it does
// not change the revision.
func (r *Repo) MarkSessionDiscarding(ctx context.Context, sessionID string) error {
	return r.write(ctx, func(tx *sql.Tx) (bool, error) {
		_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO session_discards (session_id, created_at) VALUES (?, ?)`,
			sessionID, r.now().UnixMilli())
		return false, err
	})
}

// ClearSessionDiscard withdraws the intent of a delete whose file was not
// unlinked: the session and its work stay as they were.
func (r *Repo) ClearSessionDiscard(ctx context.Context, sessionID string) error {
	return r.write(ctx, func(tx *sql.Tx) (bool, error) {
		_, err := tx.ExecContext(ctx, "DELETE FROM session_discards WHERE session_id = ?", sessionID)
		return false, err
	})
}

// SessionDiscards lists the sessions whose delete a start must finish or undo.
func (r *Repo) SessionDiscards(ctx context.Context) ([]string, error) {
	rd, err := r.reader()
	if err != nil || rd == nil {
		return nil, err
	}
	rows, err := rd.QueryContext(ctx, "SELECT session_id FROM session_discards ORDER BY session_id")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// SessionDiscarding reports whether a session's delete is under way: a run
// must not be given it meanwhile.
func (r *Repo) SessionDiscarding(ctx context.Context, sessionID string) (bool, error) {
	rd, err := r.reader()
	if err != nil || rd == nil {
		return false, err
	}
	var found bool
	err = rd.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM session_discards WHERE session_id = ?)", sessionID).Scan(&found)
	return found, err
}

// LegacySchedule is one pending record of the old schedules.json.
type LegacySchedule struct {
	ID        string
	SessionID string
	Text      string
	DueAt     int64 // Unix ms
	TZ        string
	CreatedAt int64 // Unix ms, 0 for now
	// Delivered: the old scheduler's prompt for it is already in the
	// session's transcript. It is imported as settled, never offered again.
	Delivered bool
}

// ImportLegacySchedules turns every pending legacy record into a once
// template for its session, all in one transaction with the installation's
// import flag. A record already due becomes a late run straight away,
// however little it is overdue, so a prompt the old scheduler may have been
// sending when it stopped is never re-sent without the owner's OK; one whose
// prompt is known to be in its session (Delivered) is imported as a skipped
// run of a finished template. It returns false when the import had already
// happened.
func (r *Repo) ImportLegacySchedules(ctx context.Context, items []LegacySchedule) (bool, error) {
	var imported bool
	err := r.write(ctx, func(tx *sql.Tx) (bool, error) {
		imported = false
		var done int
		if err := tx.QueryRowContext(ctx, "SELECT legacy_schedules_imported FROM tasks_meta WHERE id = 1").Scan(&done); err != nil {
			return false, err
		}
		if done == 1 {
			return false, nil
		}
		now := r.now()
		for _, it := range items {
			if it.SessionID == "" || strings.TrimSpace(it.Text) == "" || it.DueAt <= 0 || it.DueAt > maxInstant {
				return false, invalid("legacy schedule %q is incomplete", it.ID)
			}
			tz := it.TZ
			if _, err := LoadZone(tz); err != nil {
				tz = "UTC"
			}
			def := ScheduleDef{When: When{Kind: WhenOnce, At: it.DueAt}, TZ: tz, Target: Target{Kind: TargetSession, ID: it.SessionID}}
			if _, err := def.normalize(now, true); err != nil {
				return false, err
			}
			rec := Record{Title: legacyTitle(it.Text), Description: it.Text, Status: StatusPending, Place: PlaceYou}
			id, err := r.insertTask(ctx, tx, rec, nil, nil)
			if err != nil {
				return false, err
			}
			if it.CreatedAt > 0 {
				if _, err := tx.ExecContext(ctx, "UPDATE tasks SET created_at = ? WHERE id = ?", it.CreatedAt, id); err != nil {
					return false, err
				}
			}
			next := it.DueAt
			if it.DueAt <= now.UnixMilli() || it.Delivered {
				next = 0
			}
			if err := r.createSchedule(ctx, tx, id, def, next); err != nil {
				return false, err
			}
			if next == 0 {
				cur, err := getRecord(ctx, tx, id)
				if err != nil {
					return false, err
				}
				o := Occurrence{ScheduleTaskID: id, DueAt: it.DueAt, DefinitionRevision: cur.Revision, Spec: specOf(cur, def),
					Trigger: TriggerLegacy, ObservedAt: now.UnixMilli(), State: OccLate, Note: "Imported from /schedule " + it.ID}
				if it.Delivered {
					o.State, o.Reason, o.Note = OccSkipped, ReasonLegacyDelivered, "Already sent before migration"
				}
				if o.ID, err = r.insertOccurrence(ctx, tx, o); err != nil {
					return false, err
				}
				if it.Delivered {
					if err := r.touchTemplate(ctx, tx, cur, o); err != nil {
						return false, err
					}
				}
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks_meta SET legacy_schedules_imported = 1 WHERE id = 1"); err != nil {
			return false, err
		}
		imported = true
		return true, nil
	})
	return imported, err
}

// LegacySchedulesImported reports whether the one-time import has happened.
func (r *Repo) LegacySchedulesImported(ctx context.Context) (bool, error) {
	rd, err := r.reader()
	if err != nil || rd == nil {
		return false, err
	}
	var done int
	err = rd.QueryRowContext(ctx, "SELECT legacy_schedules_imported FROM tasks_meta WHERE id = 1").Scan(&done)
	return done == 1, err
}

func legacyTitle(text string) string {
	line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(text), "\n", 2)[0])
	if r := []rune(line); len(r) > 90 {
		line = strings.TrimSpace(string(r[:89])) + "…"
	}
	return line
}

// ScheduledInProject lists every template filed under a project, whichever
// session scheduled it: what an owner's Tasks show besides its own.
func (r *Repo) ScheduledInProject(ctx context.Context, projectKey string) ([]Record, error) {
	if projectKey == "" {
		return nil, nil
	}
	r.archiveDue(ctx, nil)
	rd, err := r.reader()
	if err != nil || rd == nil {
		return nil, err
	}
	return loadRecords(ctx, rd, `place = 'you' AND archived_at IS NULL AND project_key = ?
		AND id IN (SELECT task_id FROM task_schedules)`, projectKey)
}

// ScheduledFor lists the templates that concern a session: the ones that
// target it, the ones it scheduled for itself, and the ones aimed at an owner
// whose conversation it is (ownerIDs). They are not on its checklist; each
// run arrives there as its own task.
func (r *Repo) ScheduledFor(ctx context.Context, sessionID string, ownerIDs []string) ([]Record, error) {
	if sessionID == "" {
		return nil, nil
	}
	r.archiveDue(ctx, nil)
	rd, err := r.reader()
	if err != nil || rd == nil {
		return nil, err
	}
	args := []any{sessionID, sessionID}
	owners := ""
	if len(ownerIDs) > 0 {
		owners = " OR (json_extract(target_json, '$.kind') = 'owner' AND json_extract(target_json, '$.id') IN (" + placeholders(len(ownerIDs)) + "))"
		for _, id := range ownerIDs {
			args = append(args, id)
		}
	}
	return loadRecords(ctx, rd, `archived_at IS NULL AND id IN (SELECT task_id FROM task_schedules
		WHERE created_by_session_id = ? OR (json_extract(target_json, '$.kind') = 'session' AND json_extract(target_json, '$.id') = ?)`+owners+`)`, args...)
}
