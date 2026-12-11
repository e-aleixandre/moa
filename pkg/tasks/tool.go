package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/e-aleixandre/moa/pkg/core"
)

// NewTool returns the tasks tool for one session. Who is asking is the
// scope's identity, injected at bootstrap; the arguments cannot name another
// session or project. The one exception is send, offered only to an owner's
// conversation, which names another owner (never its session).
func NewTool(scope *Scope) core.Tool {
	return newTool(scope, scope.ownerSession, false)
}

// ChildVariant is the tasks tool as a subagent sees it: the owner's tool
// without send, whose schema and description are those of a plain session minus
// the actions only the top-level conversation may take. A
// child inherits its parent's tools but does not speak for the owner. It
// reports false for any tool that is not an owner's tasks tool. The refusal
// itself lives in Execute (see actsForOwner), so selecting the tool by name
// cannot bypass this.
func ChildVariant(t core.Tool) (core.Tool, bool) {
	if t.Name != "tasks" || t.Execute == nil || !strings.Contains(string(t.Parameters), `"send"`) {
		return core.Tool{}, false
	}
	plain := newTool(nil, false, true)
	t.Description, t.Parameters = plain.Description, plain.Parameters
	return t, true
}

// newTool lists only the actions the caller may take: claim is the owner's
// (the backlog), and a child cannot pause, resume, delete or withdraw.
func newTool(scope *Scope, ownerSession, child bool) core.Tool {
	actions := `"create", "ask", "list", "get", "update", "done", "comment"`
	idActions := "update/done/get/comment"
	description := toolDescription
	if !child {
		actions += `, "pause", "resume", "delete", "withdraw"`
		idActions += "/pause/resume/delete/withdraw"
		description += toolControlDescription
	}
	if ownerSession {
		actions += `, "claim", "send"`
		idActions += "/claim"
		description += toolOwnerDescription
	}
	return core.Tool{
		Name:        "tasks",
		Label:       "Tasks",
		Description: description,
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": [` + actions + `]},
				"id": {"type": "integer", "description": "Task ID (` + idActions + `)"},
				"title": {"type": "string", "description": "Title (required for create/ask; update: empty/omitted=unchanged)"},
				"description": {"type": "string", "description": "Description (update: empty/omitted=unchanged)"},
				"when": {"type": ["string", "null"], "description": "create only. Omit it, or leave it empty or null, unless the user asks to schedule. Plain text (\"in 20m\", \"tomorrow at 09:00\", \"every monday at 09:00\"), session TZ (UTC fallback)"},
				"target": {"type": ["string", "null"], "description": "Omit it, or leave it empty or null, unless the user asks to schedule (always this session)"},
				"body": {"type": "string", "description": "Comment text (comment)"},
				"outcome": {"type": "string", "enum": ["done", "cant_do"], "description": "For done on a task from another owner (default done)"},
				"note": {"type": "string", "description": "Required for withdraw (reason) and done (1-4 lines: what is true now, then verification/evidence; or result/reason for another owner's task)"},
				"search": {"type": "string", "description": "list: substring filter on title/description/subtasks/note (case/accent-insensitive; includes done/archived)"},
				"limit": {"type": "integer", "description": "list: max results (default 50, max 200)"},
				"archived": {"type": "boolean", "description": "list: include archived tasks >7d done (default false)"},` + toParam(ownerSession) + placeParam(ownerSession) + `
				"status": {"type": "string", "enum": ["pending", "in_progress", "open", "done", "all"], "description": "update: pending|in_progress (use done to complete). list: open|done|all (omitted: open + done in last 24h)"},
				"depends_on": {"type": "array", "items": {"type": "integer"}, "description": "Task IDs this waits for (create/update; replaces visible deps; empty/omitted on update=unchanged)"},
				"subtasks": {
					"type": "array",
					"items": {"type": "object", "properties": {"title": {"type": "string"}, "done": {"type": "boolean"}}, "required": ["title"]},
					"description": "One-level subtasks (create/ask/update; replaces list; empty/omitted on update=unchanged)"
				}
			},
			"required": ["action"]
		}`),
		Execute: func(ctx context.Context, params map[string]any, onUpdate func(core.Result)) (core.Result, error) {
			action, _ := params["action"].(string)
			repo, actor := scope.Repo(), scope.Actor()
			actor.Owner = scope.ownerSession && core.AgentIDFromContext(ctx) == ""
			// A nullable optional arrives as null from strict-schema models.
			for k, v := range params {
				if v == nil {
					delete(params, k)
				}
			}
			if err := checkScheduleParams(action, params); err != nil {
				return core.ErrorResult(toolErrorText(err)), nil
			}
			if err := actsForOwner(ctx, repo, actor, action, params); err != nil {
				return core.ErrorResult(toolErrorText(err)), nil
			}
			// Stopping a schedule and withdrawing a request are the top-level
			// conversation's: a subagent shares its SessionID but not this
			// authority.
			if isTopLevelAction(action) && core.AgentIDFromContext(ctx) != "" {
				return core.ErrorResult(fmt.Sprintf("a subagent cannot %s tasks: tell the conversation that started you", action)), nil
			}
			var (
				res core.Result
				err error
			)
			switch action {
			case "create", "ask":
				res, err = toolCreate(ctx, repo, actor, action == "ask", params)
			case "list":
				res, err = toolList(ctx, repo, actor, params, scope.titler())
			case "update":
				res, err = toolUpdate(ctx, repo, actor, params)
			case "done":
				res, err = toolDone(ctx, repo, actor, params)
			case "comment":
				res, err = toolComment(ctx, repo, actor, params)
			case "send":
				res, err = toolSend(ctx, scope, params)
			case "claim":
				res, err = toolClaim(ctx, repo, actor, params)
			case "get":
				res, err = toolGet(ctx, repo, actor, params)
			case "pause", "resume", "delete":
				res, err = toolScheduleControl(ctx, repo, actor, action, params)
			case "withdraw":
				res, err = toolWithdraw(ctx, scope, actor, params)
			default:
				return core.ErrorResult(fmt.Sprintf("unknown action: %s", action)), nil
			}
			if err != nil {
				return core.ErrorResult(toolErrorText(err)), nil
			}
			return res, nil
		},
	}
}

const toolDescription = "Your task checklist and requests to the owner (only your own tasks, requests, and schedules are visible). " +
	"create adds to checklist (list first to avoid duplicates); ask files a non-blocking owner request (use ask_user for user-only decisions). " +
	"create+when schedules in this session only when asked (use 09:00-style hours, never bare \"at 9\"); each run arrives as a new task. " +
	"list shows open + last-24h done (one line each); get reads one task in full. " +
	"done requires a 1-4 line note (what is true now + evidence); tasks from another owner also take outcome. " +
	"comment logs key milestones (decision, deploy, check), not every step."

const toolControlDescription = " pause/resume/delete act on schedules only (existing runs close with done). " +
	"withdraw closes an unneeded request (with note; stays in Done)."

const toolOwnerDescription = " send assigns a task to another owner (to, title, description, subtasks; waits for user permission if unapproved). " +
	"list also shows Sent tasks and project sessions' user requests (which you can withdraw). " +
	"place=backlog records/lists undecided ideas (only counted in default list); claim promotes one to checklist once decided. " +
	"Open checklist tasks show their linked session status (link via sessions tool's task)."

// placeParam is create's and list's place, offered only to an owner's
// conversation: the backlog holds the ideas only it reads.
func placeParam(owner bool) string {
	if !owner {
		return ""
	}
	return `
				"place": {"type": ["string", "null"], "description": "create/list: \"backlog\" for undecided ideas instead of checklist"},`
}

// actsForOwner refuses what a subagent (a context tagged with an agent id)
// would do in its owner's name: sending a task to another owner, and
// answering or closing a task another owner sent. The rest of the tool works
// for a child as it does for any session.
func actsForOwner(ctx context.Context, repo *Repo, actor Actor, action string, params map[string]any) error {
	if core.AgentIDFromContext(ctx) == "" {
		return nil
	}
	switch action {
	case "send":
		return invalid("a subagent cannot send tasks to another owner: that is the owner's own decision")
	case "comment", "done":
		id, ok := toInt(params["id"])
		if !ok {
			return nil
		}
		if t, err := repo.AgentGet(ctx, actor, int64(id)); err == nil && t.HandoffState != "" {
			return invalid("task #%d is between owners: only the owner's own conversation can answer or close it", id)
		}
	}
	return nil
}

func toParam(owner bool) string {
	if !owner {
		return ""
	}
	return `
				"to": {"type": "string", "description": "For send: the other owner's name or ID"},`
}

func toolErrorText(err error) string {
	switch {
	case errors.Is(err, ErrForbidden):
		return "that task is not yours to change"
	case errors.Is(err, ErrClaimed):
		return "that task was already claimed by another session"
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrInvalid), errors.Is(err, ErrSchemaTooNew):
		return err.Error()
	}
	return "tasks unavailable: " + err.Error()
}

func idParam(params map[string]any, action string) (int64, error) {
	id, ok := toInt(params["id"])
	if !ok {
		return 0, invalid("id is required for %s", action)
	}
	return int64(id), nil
}

func intList(v any) ([]int64, bool) {
	raw, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]int64, 0, len(raw))
	for _, d := range raw {
		if id, ok := toInt(d); ok {
			out = append(out, int64(id))
		}
	}
	return out, true
}

// parseSubtasks accepts objects {title, done} or bare strings. A subtask that
// carries anything else, in particular its own subtasks, is refused: the
// hierarchy is one level.
func parseSubtasks(v any) (*[]SubtaskInput, error) {
	raw, ok := v.([]any)
	if !ok {
		return nil, nil
	}
	out := make([]SubtaskInput, 0, len(raw))
	for _, item := range raw {
		switch it := item.(type) {
		case string:
			out = append(out, SubtaskInput{Title: it})
		case map[string]any:
			for k := range it {
				if k != "title" && k != "done" {
					return nil, invalid("a subtask has only title and done; subtasks cannot have subtasks")
				}
			}
			title, _ := it["title"].(string)
			done, _ := it["done"].(bool)
			out = append(out, SubtaskInput{Title: title, Done: done})
		default:
			return nil, invalid("a subtask is a title or {title, done}")
		}
	}
	return &out, nil
}

func toolCreate(ctx context.Context, repo *Repo, actor Actor, ask bool, params map[string]any) (core.Result, error) {
	title, _ := params["title"].(string)
	if strings.TrimSpace(title) == "" {
		return core.Result{}, invalid("title is required for create")
	}
	in := AgentInput{Title: title}
	in.Description, _ = params["description"].(string)
	in.DependsOn, _ = intList(params["depends_on"])
	if subs, err := parseSubtasks(params["subtasks"]); err != nil {
		return core.Result{}, err
	} else if subs != nil {
		in.Subtasks = *subs
	}
	place, _ := params["place"].(string)
	switch strings.TrimSpace(place) {
	case "":
	case string(PlaceBacklog):
		if ask {
			return core.Result{}, invalid("place applies to create, not ask")
		}
		if _, ok := params["when"].(string); ok {
			return core.Result{}, invalid("an idea in the backlog cannot be scheduled: promote it with claim once the user decides it")
		}
		in.Place = PlaceBacklog
		t, err := repo.AgentCreate(ctx, actor, in)
		if err != nil {
			return core.Result{}, err
		}
		return core.TextResult(fmt.Sprintf("Wrote idea #%d to the backlog: %s. It is not work: claim it once the user decides it.", t.ID, t.Title)), nil
	default:
		return core.Result{}, invalid("place must be %q or omitted", PlaceBacklog)
	}
	if text, ok := params["when"].(string); ok {
		return toolSchedule(ctx, repo, actor, in, text)
	}
	var (
		t   AgentTask
		err error
	)
	if ask {
		t, err = repo.AgentAsk(ctx, actor, in)
	} else {
		t, err = repo.AgentCreate(ctx, actor, in)
	}
	if err != nil {
		return core.Result{}, err
	}
	if ask {
		return core.TextResult(fmt.Sprintf("Asked the owner, request #%d: %s. Keep working; the answer arrives later.", t.ID, t.Title)), nil
	}
	msg := fmt.Sprintf("Created task #%d: %s", t.ID, t.Title)
	if view, err := repo.AgentList(ctx, actor); err == nil {
		for _, other := range view.Checklist {
			if other.ID != t.ID && other.Status != StatusDone && strings.EqualFold(strings.TrimSpace(other.Title), strings.TrimSpace(t.Title)) {
				msg += fmt.Sprintf("\nNote: open task #%d has the same title; use update on it instead of duplicating.", other.ID)
				break
			}
		}
	}
	return core.TextResult(msg), nil
}

func toolUpdate(ctx context.Context, repo *Repo, actor Actor, params map[string]any) (core.Result, error) {
	id, err := idParam(params, "update")
	if err != nil {
		return core.Result{}, err
	}
	var p AgentPatch
	if v, ok := params["title"].(string); ok && v != "" {
		p.Title = &v
	}
	if v, ok := params["description"].(string); ok && v != "" {
		p.Description = &v
	}
	if v, ok := params["status"].(string); ok && v != "" {
		p.Status = &v
	}
	if deps, ok := intList(params["depends_on"]); ok && len(deps) > 0 {
		p.DependsOn = &deps
	}
	if subs, err := parseSubtasks(params["subtasks"]); err != nil {
		return core.Result{}, err
	} else {
		if subs != nil && len(*subs) > 0 {
			p.Subtasks = subs
		}
	}
	t, err := repo.AgentUpdate(ctx, actor, id, p)
	if err != nil {
		return core.Result{}, err
	}
	return core.TextResult(fmt.Sprintf("Updated task #%d: %s", t.ID, t.Title)), nil
}

func toolDone(ctx context.Context, repo *Repo, actor Actor, params map[string]any) (core.Result, error) {
	id, err := idParam(params, "done")
	if err != nil {
		return core.Result{}, err
	}
	outcome, _ := params["outcome"].(string)
	note, _ := params["note"].(string)
	if _, err := repo.AgentClose(ctx, actor, id, outcome, note); err != nil {
		return core.Result{}, err
	}
	view, err := repo.AgentList(ctx, actor)
	if err != nil {
		return core.Result{}, err
	}
	done, total := progress(view.Checklist)
	msg := fmt.Sprintf("Marked task #%d as done (%d/%d complete)", id, done, total)
	if done == total && total > 0 {
		msg += "\n\nAll tasks complete!"
	}
	return core.TextResult(msg), nil
}

func isTopLevelAction(action string) bool {
	switch action {
	case "pause", "resume", "delete", "withdraw":
		return true
	}
	return false
}

// toolWithdraw closes a request to the user, signed by who withdrew it.
func toolWithdraw(ctx context.Context, scope *Scope, actor Actor, params map[string]any) (core.Result, error) {
	id, err := idParam(params, "withdraw")
	if err != nil {
		return core.Result{}, err
	}
	note, _ := params["note"].(string)
	by := ""
	if actor.Owner {
		// The owner's project authority is read fresh from the directory: a
		// conversation whose owner was removed or replaced keeps only what
		// it asked itself.
		actor.Owner = false
		if scope.owners != nil {
			o, ok, err := scope.owners.OwnerOf(actor.SessionID)
			if err != nil {
				return core.Result{}, err
			}
			if ok && o.ProjectKey == actor.ProjectKey {
				actor.Owner, by = true, o.Name
			}
		}
	}
	t, err := scope.Repo().AgentWithdraw(ctx, actor, by, id, note)
	if err != nil {
		return core.Result{}, err
	}
	return core.TextResult(fmt.Sprintf("Withdrew request #%d: %s. It is in the user's Done with your note.", t.ID, t.Title)), nil
}

func toolComment(ctx context.Context, repo *Repo, actor Actor, params map[string]any) (core.Result, error) {
	id, err := idParam(params, "comment")
	if err != nil {
		return core.Result{}, err
	}
	body, _ := params["body"].(string)
	if _, err := repo.AgentComment(ctx, actor, id, body); err != nil {
		return core.Result{}, err
	}
	return core.TextResult(fmt.Sprintf("Commented on task #%d. The other side hears it; you will hear their answer.", id)), nil
}

// toolSend is the only action that names another owner. Who sends is the
// scope's session, checked against the directory on every call: only an
// owner's own conversation sends, and the permission is read fresh.
func toolSend(ctx context.Context, scope *Scope, params map[string]any) (core.Result, error) {
	if !scope.ownerSession || scope.owners == nil {
		return core.Result{}, invalid("only a project owner can send tasks to another owner")
	}
	from, ok, err := scope.owners.OwnerOf(scope.sessionID)
	if err != nil {
		return core.Result{}, err
	}
	if !ok {
		return core.Result{}, invalid("only a project owner can send tasks to another owner")
	}
	name, _ := params["to"].(string)
	if strings.TrimSpace(name) == "" {
		return core.Result{}, invalid("to is required for send: the other owner's name")
	}
	to, ok, err := scope.owners.Find(strings.TrimSpace(name))
	if err != nil {
		return core.Result{}, err
	}
	if !ok {
		return core.Result{}, invalid("there is no owner named %q", name)
	}
	if to.ID == from.ID {
		return core.Result{}, invalid("an owner cannot send a task to itself")
	}
	allowed, err := scope.owners.CanSend(from.ID, to.ID)
	if err != nil {
		return core.Result{}, err
	}
	in := AgentInput{}
	in.Title, _ = params["title"].(string)
	in.Description, _ = params["description"].(string)
	if subs, err := parseSubtasks(params["subtasks"]); err != nil {
		return core.Result{}, err
	} else if subs != nil {
		in.Subtasks = *subs
	}
	rec, err := scope.repo.SendHandoff(ctx, from, to, allowed, in)
	if err != nil {
		return core.Result{}, err
	}
	if allowed {
		return core.TextResult(fmt.Sprintf("Sent task #%d to %s: %s. Its answer and its closing note arrive as notices; it is under Sent in list.",
			rec.ID, to.Name, rec.Title)), nil
	}
	return core.TextResult(fmt.Sprintf("You have no permission to send tasks to %s, so task #%d waits for the user: they send it, always allow it, or decline it. "+
		"Keep working; you will hear the answer.", to.Name, rec.ID)), nil
}

func toolClaim(ctx context.Context, repo *Repo, actor Actor, params map[string]any) (core.Result, error) {
	id, err := idParam(params, "claim")
	if err != nil {
		return core.Result{}, err
	}
	t, err := repo.AgentClaim(ctx, actor, id)
	if err != nil {
		return core.Result{}, err
	}
	return core.TextResult(fmt.Sprintf("Promoted idea #%d to your checklist: %s.", t.ID, t.Title)), nil
}

func progress(list []AgentTask) (done, total int) {
	for _, t := range list {
		total++
		if t.Status == StatusDone {
			done++
		}
	}
	return
}

func icon(status string) string {
	switch status {
	case StatusDone:
		return "☑"
	case StatusInProgress:
		return "▶"
	}
	return "☐"
}

func writeTask(sb *strings.Builder, t AgentTask) {
	fmt.Fprintf(sb, "\n%s #%d: %s", icon(t.Status), t.ID, t.Title)
	if t.Description != "" {
		fmt.Fprintf(sb, "\n    %s", t.Description)
	}
	for _, s := range t.Subtasks {
		box := "☐"
		if s.Done {
			box = "☑"
		}
		fmt.Fprintf(sb, "\n      %s %s", box, s.Title)
	}
	if len(t.WaitsFor) > 0 {
		fmt.Fprintf(sb, "\n    waits for: %s", joinIDs(t.WaitsFor))
	}
	if t.PrivateBlockers > 0 {
		sb.WriteString("\n    Blocked by a private task")
	}
	if t.CompletionNote != "" {
		fmt.Fprintf(sb, "\n    note: %s", t.CompletionNote)
	}
}

func joinIDs(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprintf("#%d", id)
	}
	return strings.Join(parts, ", ")
}

const (
	listDefaultLimit = 50
	listMaxLimit     = 200
	listOpenDescCut  = 200
	listNoteCut      = 110
	listRecent       = 24 * time.Hour
)

// listQuery is list's optional filters. The zero value is the default view:
// what is open plus what was done in the last 24 hours.
type listQuery struct {
	status   string // "", "open", "done" or "all"
	search   string // folded; also reaches archived tasks
	limit    int
	archived bool
	backlog  bool // only the project's ideas, in detail
}

func parseListQuery(params map[string]any) (listQuery, error) {
	q := listQuery{limit: listDefaultLimit}
	if v, _ := params["status"].(string); strings.TrimSpace(v) != "" {
		q.status = strings.ToLower(strings.TrimSpace(v))
		switch q.status {
		case "open", "done", "all":
		case "pending", "in_progress":
			// update's values, which a strict-schema model fills in for
			// every action: no filter.
			q.status = ""
		default:
			return q, invalid("status must be %q, %q or %q (or omitted: open tasks plus those done in the last 24 hours)", "open", "done", "all")
		}
	}
	if v, _ := params["search"].(string); strings.TrimSpace(v) != "" {
		q.search = fold(v)
	}
	if n, ok := toInt(params["limit"]); ok && n > 0 {
		q.limit = min(n, listMaxLimit)
	}
	q.archived, _ = params["archived"].(bool)
	switch place, _ := params["place"].(string); strings.TrimSpace(place) {
	case "":
	case string(PlaceBacklog):
		q.backlog = true
	default:
		return q, invalid("place must be %q or omitted", PlaceBacklog)
	}
	return q, nil
}

// fold lower-cases and strips accents, so "ALBARAN" finds "Albarán".
func fold(s string) string {
	var sb strings.Builder
	for _, r := range norm.NFD.String(strings.ToLower(s)) {
		if !unicode.Is(unicode.Mn, r) {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func (q listQuery) matches(t AgentTask) bool {
	if q.search == "" {
		return true
	}
	hay := []string{t.Title, t.Description, t.CompletionNote}
	for _, s := range t.Subtasks {
		hay = append(hay, s.Title)
	}
	return strings.Contains(fold(strings.Join(hay, "\n")), q.search)
}

// shows says whether a task of the checklist, requests or sent lists is in
// the view: now is the clock, for the 24-hour window of the default.
func (q listQuery) shows(t AgentTask, now time.Time) bool {
	open := t.Status != StatusDone
	if t.Archived && !q.archived && q.search == "" {
		return false
	}
	switch q.status {
	case "open":
		if !open {
			return false
		}
	case "done":
		if open {
			return false
		}
	case "":
		if q.search == "" && !open && now.UnixMilli()-t.CompletedAt > listRecent.Milliseconds() {
			return false
		}
	}
	return q.matches(t)
}

// cut shortens s to n runes with an ellipsis.
func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// noteSummary is the first line of a closing note, without markdown marks.
func noteSummary(note string) string {
	for _, l := range strings.Split(note, "\n") {
		l = strings.TrimSpace(strings.NewReplacer("**", "", "__", "", "`", "").Replace(l))
		l = strings.TrimLeft(l, "#> ")
		if l != "" {
			return cut(l, listNoteCut)
		}
	}
	return ""
}

// writeDoneLine is a done task in list: one line, whatever it holds.
func writeDoneLine(sb *strings.Builder, t AgentTask) {
	fmt.Fprintf(sb, "\n☑ #%d: %s", t.ID, t.Title)
	if t.Archived {
		sb.WriteString(" [archived]")
	}
	if sum := noteSummary(t.CompletionNote); sum != "" {
		fmt.Fprintf(sb, " — %s", sum)
	}
	switch t.CommentCount {
	case 0:
	case 1:
		sb.WriteString(" (1 comment)")
	default:
		fmt.Fprintf(sb, " (%d comments)", t.CommentCount)
	}
}

func writeListed(sb *strings.Builder, t AgentTask) {
	if t.Status == StatusDone {
		writeDoneLine(sb, t)
		return
	}
	t.Description = cut(t.Description, listOpenDescCut)
	t.CompletionNote = ""
	writeTask(sb, t)
	if t.CommentCount > 0 {
		fmt.Fprintf(sb, "\n    (%d comment%s)", t.CommentCount, map[bool]string{true: "", false: "s"}[t.CommentCount == 1])
	}
}

func toolList(ctx context.Context, repo *Repo, actor Actor, params map[string]any, title func(string) string) (core.Result, error) {
	q, err := parseListQuery(params)
	if err != nil {
		return core.Result{}, err
	}
	view, err := repo.agentList(ctx, actor, q.archived || q.search != "")
	if err != nil {
		return core.Result{}, err
	}
	if q.backlog {
		return listBacklog(view.Backlog, q), nil
	}
	if len(view.Checklist)+len(view.Requests)+len(view.Backlog)+len(view.Scheduled)+len(view.Sent)+len(view.ProjectRequests) == 0 {
		return core.TextResult("No tasks yet."), nil
	}
	now := repo.now()
	hiddenDone := 0
	pick := func(list []AgentTask) []AgentTask {
		var out []AgentTask
		var done []AgentTask
		for _, t := range list {
			if q.shows(t, now) {
				if t.Status == StatusDone {
					done = append(done, t)
				} else {
					out = append(out, t)
				}
			} else if t.Status == StatusDone && !t.Archived && q.status == "" && q.search == "" {
				hiddenDone++
			}
		}
		sort.SliceStable(done, func(i, j int) bool { return done[i].CompletedAt > done[j].CompletedAt })
		return append(out, done...)
	}
	// Backlog and templates are never done: they show unless the view is
	// only done tasks, and a search narrows them like the rest.
	rest := func(list []AgentTask) []AgentTask {
		if q.status == "done" {
			return nil
		}
		var out []AgentTask
		for _, t := range list {
			if q.matches(t) {
				out = append(out, t)
			}
		}
		return out
	}
	checklist, requests, sent, projectRequests := pick(view.Checklist), pick(view.Requests), pick(view.Sent), pick(view.ProjectRequests)
	backlog, scheduled := rest(view.Backlog), rest(view.Scheduled)

	var sb strings.Builder
	budget, over := q.limit, 0
	section := func(head string, list []AgentTask, write func(AgentTask)) {
		if len(list) == 0 {
			return
		}
		sb.WriteString(head)
		for _, t := range list {
			if budget == 0 {
				over++
				continue
			}
			budget--
			write(t)
		}
	}
	if len(checklist) > 0 {
		done, total := progress(view.Checklist)
		section(fmt.Sprintf("Tasks (%d/%d done):", done, total), checklist, func(t AgentTask) {
			writeListed(&sb, t)
			if actor.Owner && t.Status != StatusDone {
				fmt.Fprintf(&sb, "\n    %s", executionLine(t.Execution, title, now))
			}
		})
	}
	section("\n\nYour requests to the owner:", requests, func(t AgentTask) { writeListed(&sb, t) })
	section("\n\nRequests to the user from your project's sessions (withdraw the ones no longer needed):", projectRequests, func(t AgentTask) { writeListed(&sb, t) })
	section("\n\nSent to other owners:", sent, func(t AgentTask) {
		fmt.Fprintf(&sb, "\n- #%d → %s: %s — %s", t.ID, t.To, t.Title, handoffStatus(t))
	})
	section("\n\nYour scheduled tasks (each run arrives here as a new task):", scheduled, func(t AgentTask) {
		fmt.Fprintf(&sb, "\n- #%d: %s — %s", t.ID, t.Title, describeSchedule(t))
	})
	if len(backlog) > 0 {
		fmt.Fprintf(&sb, "\n\nBacklog: %s (list place=backlog)", plural(len(backlog), "idea"))
	}
	if over > 0 {
		fmt.Fprintf(&sb, "\n\n%d more — narrow with search or status (limit is %d, at most %d).", over, q.limit, listMaxLimit)
	}
	if hiddenDone > 0 {
		fmt.Fprintf(&sb, "\n\n%d older done task%s hidden — list with status \"done\" or search to see %s; get shows one in full.",
			hiddenDone, map[bool]string{true: "", false: "s"}[hiddenDone == 1], map[bool]string{true: "it", false: "them"}[hiddenDone == 1])
	}
	out := strings.TrimSpace(sb.String())
	if out == "" {
		out = "No tasks match."
	}
	return core.TextResult(out), nil
}

// listBacklog is list place=backlog: the project's ideas, in full, for the
// owner to decide on with the user. A search narrows them.
func listBacklog(ideas []AgentTask, q listQuery) core.Result {
	var sb strings.Builder
	n := 0
	for _, t := range ideas {
		if !q.matches(t) {
			continue
		}
		if n == q.limit {
			fmt.Fprintf(&sb, "\n\nMore ideas — narrow with search (limit is %d, at most %d).", q.limit, listMaxLimit)
			break
		}
		if n == 0 {
			sb.WriteString("Backlog — ideas nobody decided yet (claim one once the user decides it):")
		}
		n++
		writeTask(&sb, t)
	}
	if n == 0 {
		return core.TextResult("No ideas in the backlog.")
	}
	return core.TextResult(sb.String())
}

// executionLine says who does an owner's open task, from the link's facts:
// the owner decides what they mean.
func executionLine(ex *ExecutionLink, title func(string) string, now time.Time) string {
	if ex == nil {
		return "→ no executor"
	}
	// The whole id: it is what the sessions tool takes to read or continue it.
	who := ex.SessionID
	if title != nil {
		if t := strings.TrimSpace(title(ex.SessionID)); t != "" {
			who += " «" + t + "»"
		}
	}
	switch {
	case ex.StoppedAt != 0:
		return fmt.Sprintf("→ %s · stopped %s", who, shortAge(now.Sub(time.UnixMilli(ex.StoppedAt))))
	case ex.StartedAt != 0:
		return fmt.Sprintf("→ %s · working", who)
	}
	return fmt.Sprintf("→ %s · delegated, not started", who)
}

// shortAge is "now", "5m", "3h" or "2d".
func shortAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
	return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func handoffStatus(t AgentTask) string {
	switch {
	case t.HandoffState == HandoffAwaiting:
		return "waiting for the user's permission"
	case t.HandoffState == HandoffDeclined:
		return "declined by the user"
	case t.Status == StatusDone && t.Outcome == OutcomeCantDo:
		return "can't do"
	case t.Status == StatusDone:
		return "done"
	case t.Status == StatusInProgress:
		return "in progress"
	}
	return "open"
}

func toolGet(ctx context.Context, repo *Repo, actor Actor, params map[string]any) (core.Result, error) {
	id, err := idParam(params, "get")
	if err != nil {
		return core.Result{}, err
	}
	t, err := repo.AgentGet(ctx, actor, id)
	if err != nil {
		return core.Result{}, err
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Task #%d: %s\nStatus: %s\nPlace: %s", t.ID, t.Title, t.Status, t.Place)
	if t.From != "" {
		fmt.Fprintf(&sb, "\nFrom: %s, the owner of another project", t.From)
	}
	if t.To != "" {
		fmt.Fprintf(&sb, "\nSent to: %s (%s)", t.To, handoffStatus(t))
	}
	if t.Description != "" {
		fmt.Fprintf(&sb, "\nDescription: %s", t.Description)
	}
	if t.When != nil {
		fmt.Fprintf(&sb, "\nSchedule: %s", describeSchedule(t))
	}
	if len(t.WaitsFor) > 0 {
		fmt.Fprintf(&sb, "\nDepends on: %s", joinIDs(t.WaitsFor))
	}
	if t.PrivateBlockers > 0 {
		sb.WriteString("\nBlocked by a private task")
	}
	if len(t.Unblocks) > 0 {
		fmt.Fprintf(&sb, "\nUnblocks: %s", joinIDs(t.Unblocks))
	}
	for _, s := range t.Subtasks {
		box := "☐"
		if s.Done {
			box = "☑"
		}
		fmt.Fprintf(&sb, "\n  %s %s", box, s.Title)
	}
	if t.CompletionNote != "" {
		fmt.Fprintf(&sb, "\nNote: %s", t.CompletionNote)
	}
	if len(t.Thread) > 0 {
		sb.WriteString("\nThread:")
		for _, c := range t.Thread {
			fmt.Fprintf(&sb, "\n  %s: %s", c.Author, c.Body)
		}
	}
	return core.TextResult(sb.String()), nil
}

// toInt converts a JSON number (float64 or json.Number) to int.
func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case json.Number:
		i, err := n.Int64()
		return int(i), err == nil
	}
	return 0, false
}
