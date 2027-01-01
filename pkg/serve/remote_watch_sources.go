package serve

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

// Where watch events come from. Session outcomes reuse the observer the
// automation callback and owner reports share (outcomes.go), so "done" means
// the same thing everywhere. For you, news and tasks have no single event
// on a bus: a scanner diffs what the user would see, woken by the task
// database's change signal and by every question or permission a session
// raises, with a slow tick as the floor.

const (
	remoteWatchScanEvery   = 30 * time.Second
	remoteWatchScanTimeout = 15 * time.Second
)

// subscribeRemoteWatches wires one session into the watch engine. A no-op
// when remote MCP is off.
func (m *Manager) subscribeRemoteWatches(sess *ManagedSession) {
	w := m.remoteWatches.Load()
	if w == nil {
		return
	}
	subscribeRunOutcomes(sess, func(out runOutcome) {
		event := ""
		switch out.Status {
		case callbackStatusDone:
			event = remoteEventSessionDone
		case callbackStatusFailed:
			event = remoteEventSessionFailed
		case callbackStatusNeedsInput:
			event = remoteEventSessionNeedsInput
		default:
			return
		}
		if !w.wants(event) {
			return
		}
		ev := remoteEvent{
			Event: event, SessionID: sess.ID, OwnerID: m.remoteOwnerOf(sess.ID),
			Title: sess.title(), Error: out.Err, URL: sessionWebURL(sess.ID),
		}
		if out.Pending != nil {
			ev.Kind, ev.ItemID = out.Pending.Kind, out.Pending.ID
		}
		if event == remoteEventSessionDone {
			ev.Summary = callbackSummary(sess, out.FinalText)
		}
		w.publish(ev)
	})
	// A question or permission is new For you content: look now rather than
	// at the next tick.
	wake := func() {
		if w.wants(remoteEventForYouWaiting) {
			w.wake()
		}
	}
	sess.pushUnsubs = append(sess.pushUnsubs,
		sess.runtime.Bus.Subscribe(func(bus.AskUserRequested) { wake() }),
		sess.runtime.Bus.Subscribe(func(bus.PermissionRequested) { wake() }),
	)
}

// remoteOwnerOf is the owner a session belongs to: the owner whose
// conversation it is, or the owner of its project. "" when none.
func (m *Manager) remoteOwnerOf(sessionID string) string {
	if sessionID == "" {
		return ""
	}
	if s, ok := m.Get(sessionID); ok {
		if s.Kind == session.KindOwner {
			if store, err := m.ownerStore(); err == nil {
				if owners, err := store.List(); err == nil {
					for _, own := range owners {
						if own.SessionID == sessionID {
							return own.ID
						}
					}
				}
			}
			return ""
		}
		return m.withOwnerRef(s.info()).OwnerID
	}
	if key, cwd, known := m.sessionProject(sessionID); known {
		return m.ownerRefFor(key, cwd).id
	}
	return ""
}

// remoteTasksChanged is the task database's change signal.
func (m *Manager) remoteTasksChanged() {
	w := m.remoteWatches.Load()
	if w != nil && (w.wants(remoteEventForYouWaiting) || w.wants(remoteEventForYouNews) ||
		w.wants(remoteEventTaskDone) || w.wants(remoteEventTaskComment)) {
		w.wake()
	}
}

func (w *remoteWatches) wake() {
	select {
	case w.nudge <- struct{}{}:
	default:
	}
}

func (w *remoteWatches) scanner() {
	defer w.wg.Done()
	ticker := time.NewTicker(remoteWatchScanEvery)
	defer ticker.Stop()
	for {
		select {
		case <-w.root.Done():
			return
		case <-w.nudge:
		case <-ticker.C:
		}
		w.scanOnce()
	}
}

// scanOnce diffs each source somebody watches. A source nobody watches is
// forgotten, so a later rule starts from what is there when it is created.
func (w *remoteWatches) scanOnce() {
	ctx, cancel := context.WithTimeout(w.root, remoteWatchScanTimeout)
	defer cancel()
	m := w.src
	if w.wants(remoteEventForYouWaiting) {
		w.scanForYou(ctx, m)
	} else {
		w.seenForYou = nil
	}
	if w.wants(remoteEventForYouNews) {
		w.scanNews(ctx, m)
	} else {
		w.seenNews = nil
	}
	if m.tasks != nil && (w.wants(remoteEventTaskDone) || w.wants(remoteEventTaskComment)) {
		w.scanTasks(ctx, m)
	} else {
		w.seenTasks = nil
	}
}

// fresh is whether an item first seen by a scan is new enough to announce.
// After a restart the first scan cannot tell what the previous process
// already sent, so only what appeared since this process started counts;
// matches() then keeps each rule to what appeared after it was created.
func (w *remoteWatches) fresh(seeding bool, since time.Time) bool {
	return !seeding || !since.Before(w.bootAt)
}

func (w *remoteWatches) scanForYou(ctx context.Context, m *Manager) {
	items := m.ForYou(ctx)
	seeding := w.seenForYou == nil
	next := make(map[string]bool, len(items))
	for _, it := range items {
		key := it.Kind + ":" + it.ID
		next[key] = true
		if w.seenForYou[key] || !w.fresh(seeding, it.Since) {
			continue
		}
		title := it.Title
		if title == "" && len(it.Questions) > 0 {
			title = it.Questions[0].Text
		}
		if title == "" && it.Tool != "" {
			title = "Permission for " + it.Tool
		}
		if title == "" && it.Label != "" {
			title = "Password for " + it.Label
		}
		ev := remoteEvent{
			Event: remoteEventForYouWaiting, SessionID: it.SessionID, OwnerID: m.remoteOwnerOf(it.SessionID),
			TaskID: it.TaskID, ItemID: it.ID, Kind: it.Kind, Title: title, since: it.Since,
		}
		if it.SessionID != "" {
			ev.URL = sessionWebURL(it.SessionID)
		}
		w.publish(ev)
	}
	w.seenForYou = next
}

func (w *remoteWatches) scanNews(ctx context.Context, m *Manager) {
	news, err := m.listNews(ctx)
	if err != nil {
		slog.Warn("remote mcp: reading news for watches failed", "error", err)
		return
	}
	seeding := w.seenNews == nil
	next := make(map[string]time.Time, len(news))
	for _, n := range news {
		next[n.ID] = n.Updated
		prev, known := w.seenNews[n.ID]
		// New, or updated in place through its key, and still unread.
		if n.ReadAt != nil || (known && !n.Updated.After(prev)) || !w.fresh(seeding, n.Updated) {
			continue
		}
		ev := remoteEvent{
			Event: remoteEventForYouNews, SessionID: n.SessionID, OwnerID: m.remoteOwnerOf(n.SessionID),
			ItemID: n.ID, Kind: n.Kind, Title: n.Title, Summary: n.Body, since: n.Updated,
		}
		if n.SessionID != "" {
			ev.URL = sessionWebURL(n.SessionID)
		}
		w.publish(ev)
	}
	w.seenNews = next
}

func (w *remoteWatches) scanTasks(ctx context.Context, m *Manager) {
	m.tasks.ArchiveStaleOnce(ctx, m.runningTaskSessions())
	res, err := m.tasks.List(ctx, tasks.Filter{IncludeAgents: true})
	if err != nil {
		slog.Warn("remote mcp: reading tasks for watches failed", "error", err)
		return
	}
	// A task's past is unknown on the first scan: it only sets the baseline.
	seeding := w.seenTasks == nil
	next := make(map[int64]remoteTaskSeen, len(res.Tasks))
	for _, t := range res.Tasks {
		next[t.ID] = remoteTaskSeen{status: t.Status, comments: t.CommentCount}
		prev, known := w.seenTasks[t.ID]
		if seeding || !known {
			continue
		}
		base := remoteEvent{TaskID: t.ID, Title: t.Title, SessionID: t.AssigneeSessionID}
		if t.Status == tasks.StatusDone && prev.status != tasks.StatusDone {
			ev := base
			ev.Event, ev.Kind, ev.Summary = remoteEventTaskDone, t.Status, t.CompletionNote
			ev.since = time.UnixMilli(t.UpdatedAt)
			w.publish(ev)
		}
		if t.CommentCount > prev.comments {
			ev := base
			ev.Event, ev.Kind, ev.Summary = remoteEventTaskComment, "comment", t.LastComment
			ev.ItemID = "task:" + strconv.FormatInt(t.ID, 10)
			ev.since = time.UnixMilli(t.UpdatedAt)
			w.publish(ev)
		}
	}
	w.seenTasks = next
}
