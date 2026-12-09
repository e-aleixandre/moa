package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/owner"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

// Direct conversations between owners (decisions/conversaciones-entre-owners).
// An owner writes to another with the converse tool; the message travels as a
// task notice to the other owner's conversation, and the user reads the
// thread between the two, read only, with Stop and Let them continue.

const converseToolName = "converse"

// ownerThreadLiveFor is how long after its last message a thread still reads
// as a conversation going on.
const ownerThreadLiveFor = 10 * time.Minute

const converseDescription = "Write directly to another project owner, for questions and quick coordination " +
	"(a formal request with a result is a task: tasks send). The user reads every conversation between owners. " +
	"The other owner answers in its own turn and you hear it as a message: end your turn if nothing else is pending. " +
	"An exchange pauses after 12 turns until the user lets you continue. Mark a closing message (thanks, acknowledgement, a final answer) with final: true: it takes no turn."

const converseSchema = `{
	"type": "object",
	"properties": {
		"to": {"type": "string", "description": "The other owner's name or ID"},
		"text": {"type": "string", "description": "Your message to that owner"},
		"final": {"type": "boolean", "description": "true for a closing message: it wakes them to act on it, asks for no reply and takes no turn from the 12-turn limit"},
		"task_id": {"type": "integer", "description": "Optional: the task between you two this message is about"}
	},
	"required": ["to", "text"]
}`

// newConverseTool is registered only in an owner's own conversation; who
// writes is still read from owner.json on every call, and a subagent of the
// owner never speaks for it.
func (m *Manager) newConverseTool(sessionID string) core.Tool {
	return core.Tool{
		Name:        converseToolName,
		Label:       "Converse",
		Description: converseDescription,
		Parameters:  json.RawMessage(converseSchema),
		Execute: func(ctx context.Context, params map[string]any, _ func(core.Result)) (core.Result, error) {
			return m.converse(ctx, sessionID, params), nil
		},
	}
}

func (m *Manager) converse(ctx context.Context, sessionID string, params map[string]any) core.Result {
	if core.AgentIDFromContext(ctx) != "" {
		return core.ErrorResult("a subagent cannot write to other owners: that is the owner's own conversation")
	}
	if m.tasks == nil {
		return core.ErrorResult("conversations between owners are unavailable")
	}
	store, err := m.ownerStore()
	if err != nil {
		return core.ErrorResult(err.Error())
	}
	owners, err := store.List()
	if err != nil {
		return core.ErrorResult(err.Error())
	}
	var from owner.Owner
	for _, o := range owners {
		if o.SessionID != "" && o.SessionID == sessionID {
			from = o
		}
	}
	if from.ID == "" {
		return core.ErrorResult("only a project owner's own conversation can write to another owner")
	}
	name, _ := params["to"].(string)
	to, err := findOwner(owners, name)
	if err != nil {
		return core.ErrorResult(err.Error())
	}
	if to.ID == from.ID {
		return core.ErrorResult("you cannot write to yourself")
	}
	if !from.MaySendTasksTo(to.ID) {
		// The one written to may answer, while the user still lets the other
		// write to it: the grant covers the conversation, not one direction.
		replying := false
		if to.MaySendTasksTo(from.ID) {
			replying, err = m.tasks.OwnerHasWritten(ctx, to.ID, from.ID)
		}
		if err != nil {
			return core.ErrorResult(err.Error())
		}
		if !replying {
			return core.ErrorResult(fmt.Sprintf("You may not write to %s: the user has not allowed it (Edit owner → Can write to). "+
				"Ask the user, or send a task instead (tasks send), which asks the user for you.", to.Name))
		}
	}
	text, _ := params["text"].(string)
	in := tasks.OwnerMessageInput{Body: text}
	in.Final, _ = params["final"].(bool)
	switch id := params["task_id"].(type) {
	case float64:
		in.TaskID = int64(id)
	case int:
		in.TaskID = int64(id)
	case int64:
		in.TaskID = id
	case json.Number:
		in.TaskID, _ = id.Int64()
	}
	res, err := m.tasks.SendOwnerMessage(ctx, ownerRefOf(from), ownerRefOf(to), in)
	if err != nil {
		return core.ErrorResult(err.Error())
	}
	m.notices.nudge()
	th, msg := res.Thread, res.Message
	var out string
	switch {
	case msg.Held && th.State == tasks.ThreadStopped:
		out = fmt.Sprintf("Not delivered: the user stopped your conversation with %s. Your message is kept and reaches %s if the user lets you continue.", to.Name, to.Name)
	case msg.Held:
		out = fmt.Sprintf("Not delivered: your conversation with %s is paused at its %d-turn limit. Your message is kept and reaches %s if the user lets you continue.",
			to.Name, tasks.OwnerTurnLimit, to.Name)
	case th.State == tasks.ThreadPausedLimit:
		out = fmt.Sprintf("Sent to %s. That was turn %d of %d: the conversation is now paused until the user lets you continue.", to.Name, msg.Turn, tasks.OwnerTurnLimit)
	case msg.Final:
		out = fmt.Sprintf("Sent to %s as a closing message: they will act on it and are asked not to reply.", to.Name)
	default:
		out = fmt.Sprintf("Sent to %s (turn %d of %d). Their answer arrives as a message.", to.Name, msg.Turn, tasks.OwnerTurnLimit)
	}
	return core.TextResult(out)
}

func findOwner(owners []owner.Owner, nameOrID string) (owner.Owner, error) {
	key := strings.TrimSpace(nameOrID)
	if key == "" {
		return owner.Owner{}, errors.New("to is required: the other owner's name")
	}
	var named []owner.Owner
	for _, o := range owners {
		if o.ID == key {
			return o, nil
		}
		if strings.EqualFold(strings.TrimSpace(o.Name), key) {
			named = append(named, o)
		}
	}
	switch len(named) {
	case 0:
		return owner.Owner{}, fmt.Errorf("there is no owner named %q", key)
	case 1:
		return named[0], nil
	}
	return owner.Owner{}, fmt.Errorf("several owners are named %q; ask the user to rename one", key)
}

func ownerRefOf(o owner.Owner) tasks.OwnerRef {
	return tasks.OwnerRef{ID: o.ID, Name: o.Name, SessionID: o.SessionID, ProjectKey: o.CodebaseKey, ProjectCWD: o.Root}
}

// ownerMessageCustom names, on a delivered owner message, who wrote it and
// in which thread: the recipient's chat shows "Message from" and opens it.
func (m *Manager) ownerMessageCustom(ctx context.Context, c map[string]any, n tasks.Notice) {
	msg, err := m.tasks.OwnerMessageByNotice(ctx, n.ID)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("owner conversations: reading a message for its notice failed", "notice", n.ID, "error", err)
		}
		return
	}
	c["owner_id"] = msg.FromOwnerID
	c["owner_name"] = msg.FromOwnerName
	c["thread_id"] = msg.ThreadID
}

// resetOwnerBursts gives the open threads of an owner the user just wrote to
// a fresh burst: the user is back in the loop.
func (m *Manager) resetOwnerBursts(sessionID string) {
	if m.tasks == nil || !m.isOwnerSession(sessionID) {
		return
	}
	store, err := m.ownerStore()
	if err != nil {
		return
	}
	owners, err := store.List()
	if err != nil {
		return
	}
	var own owner.Owner
	for _, o := range owners {
		if o.SessionID == sessionID {
			own = o
		}
	}
	if own.ID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.tasks.ResetOwnerBursts(ctx, own.ID); err != nil {
		slog.Warn("owner conversations: resetting bursts failed", "owner", own.ID, "error", err)
	}
}

// ownerThreadView is a thread as the user's surfaces read it.
type ownerThreadView struct {
	tasks.OwnerThread
	// OtherID and OtherName are the other owner, when listed for one owner.
	OtherID   string `json:"other_id,omitempty"`
	OtherName string `json:"other_name,omitempty"`
	// Live says the owners are talking now.
	Live bool `json:"live"`
}

type ownerThreadTask struct {
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

type ownerThreadDetail struct {
	Thread   *ownerThreadView          `json:"thread"`
	Messages []tasks.OwnerMessage      `json:"messages"`
	Tasks    map[int64]ownerThreadTask `json:"tasks,omitempty"`
}

func (m *Manager) threadView(t tasks.OwnerThread, viewer string) ownerThreadView {
	v := ownerThreadView{OwnerThread: t}
	switch viewer {
	case t.OwnerA:
		v.OtherID, v.OtherName = t.OwnerB, t.NameB
	case t.OwnerB:
		v.OtherID, v.OtherName = t.OwnerA, t.NameA
	}
	if last := t.Last; last != nil && t.State == tasks.ThreadOpen && t.Burst > 0 && !last.Final {
		v.Live = m.clock.Now().Sub(time.UnixMilli(last.CreatedAt)) < ownerThreadLiveFor
	}
	return v
}

func ownerThreadError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, tasks.ErrNotFound), errors.Is(err, owner.ErrNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// handleOwnerThreads lists an owner's conversations with other owners.
func handleOwnerThreads(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if mgr.tasks == nil {
			writeJSON(w, http.StatusOK, map[string]any{"threads": []ownerThreadView{}})
			return
		}
		list, err := mgr.tasks.OwnerThreads(r.Context(), id)
		if err != nil {
			ownerThreadError(w, err)
			return
		}
		out := make([]ownerThreadView, 0, len(list))
		for _, t := range list {
			out = append(out, mgr.threadView(t, id))
		}
		writeJSON(w, http.StatusOK, map[string]any{"threads": out})
	}
}

// handleOwnerThread reads the conversation between an owner and another, by
// the pair: a chat event names the other owner, not the thread. No thread
// yet is an empty conversation, not an error.
func handleOwnerThread(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, other := r.PathValue("id"), r.PathValue("other")
		out := ownerThreadDetail{Messages: []tasks.OwnerMessage{}}
		if mgr.tasks == nil {
			writeJSON(w, http.StatusOK, out)
			return
		}
		list, err := mgr.tasks.OwnerThreads(r.Context(), id)
		if err != nil {
			ownerThreadError(w, err)
			return
		}
		for _, t := range list {
			if t.OwnerA != other && t.OwnerB != other {
				continue
			}
			th, msgs, err := mgr.tasks.OwnerThread(r.Context(), t.ID)
			if err != nil {
				ownerThreadError(w, err)
				return
			}
			v := mgr.threadView(th, id)
			out.Thread, out.Messages = &v, msgs
			for _, msg := range msgs {
				if msg.TaskID == 0 {
					continue
				}
				if out.Tasks == nil {
					out.Tasks = map[int64]ownerThreadTask{}
				}
				if _, seen := out.Tasks[msg.TaskID]; seen {
					continue
				}
				if rec, err := mgr.tasks.Get(r.Context(), msg.TaskID); err == nil {
					out.Tasks[msg.TaskID] = ownerThreadTask{ID: rec.ID, Title: rec.Title, Status: rec.Status}
				}
			}
			break
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// handleOwnerThreadAction is the user's Stop and Let them continue.
func handleOwnerThreadAction(mgr *Manager, action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if mgr.tasks == nil {
			http.Error(w, "conversations between owners are unavailable", http.StatusServiceUnavailable)
			return
		}
		id, err := strconv.ParseInt(r.PathValue("tid"), 10, 64)
		if err != nil || id <= 0 {
			http.Error(w, "invalid conversation id", http.StatusBadRequest)
			return
		}
		switch action {
		case "stop":
			_, err = mgr.tasks.StopOwnerThread(r.Context(), id)
		default:
			_, err = mgr.tasks.ContinueOwnerThread(r.Context(), id, mgr.ownerSessionOf)
		}
		if err != nil {
			ownerThreadError(w, err)
			return
		}
		mgr.notices.nudge()
		// Read back with its last message: what the thread's views show.
		th, _, err := mgr.tasks.OwnerThread(r.Context(), id)
		if err != nil {
			ownerThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, mgr.threadView(th, ""))
	}
}

// ownerSessionOf is an owner's conversation now, "" when it has none.
func (m *Manager) ownerSessionOf(ownerID string) string {
	store, err := m.ownerStore()
	if err != nil {
		return ""
	}
	own, found, err := store.FindByID(ownerID)
	if err != nil || !found {
		return ""
	}
	return own.SessionID
}

// projectOwnerMessage keeps, on an event that is a message from another
// owner, who wrote it and its thread: what the chat's "Message from" shows.
func projectOwnerMessage(custom, projected map[string]any) {
	if custom["kind"] != string(tasks.NoticeOwnerMessage) {
		return
	}
	projected["kind"] = string(tasks.NoticeOwnerMessage)
	for _, key := range []string{"owner_id", "owner_name"} {
		if value, ok := custom[key].(string); ok {
			projected[key] = value
		}
	}
	switch value := custom["thread_id"].(type) {
	case int64, int, float64:
		projected["thread_id"] = value
	}
}
