package serve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/e-aleixandre/moa/pkg/book"
	"github.com/e-aleixandre/moa/pkg/bus"
)

// remoteMaxResult bounds one tool result: it lands in the remote agent's
// context, and a page parameter is always there to get more.
const remoteMaxResult = 120 << 10

// remoteCall is one tool call by one remote client. Every action goes
// through do, which runs the Serve route the web UI uses, in process.
type remoteCall struct {
	rm  *RemoteMCP
	id  remoteIdentity
	ctx context.Context
}

type remoteArgs map[string]any

func (a remoteArgs) str(k string) string {
	switch v := a[k].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

func (a remoteArgs) need(k string) (string, error) {
	if v := a.str(k); v != "" {
		return v, nil
	}
	return "", fmt.Errorf("%s is required", k)
}

// text is a required free-text argument, kept exactly as given.
func (a remoteArgs) text(k string) (string, error) {
	if v, ok := a[k].(string); ok && strings.TrimSpace(v) != "" {
		return v, nil
	}
	return "", fmt.Errorf("%s is required", k)
}

// remoteStatusError is a Serve route's refusal, passed back as it was said.
type remoteStatusError struct {
	status int
	body   string
}

func (e *remoteStatusError) Error() string {
	msg := strings.TrimSpace(e.body)
	if msg == "" {
		msg = http.StatusText(e.status)
	}
	return fmt.Sprintf("%d %s: %s", e.status, http.StatusText(e.status), msg)
}

// bufferedResponse captures a Serve handler's answer in memory.
type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header { return b.header }
func (b *bufferedResponse) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}
func (b *bufferedResponse) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.body.Write(p)
}

// pathOf builds a route path with each dynamic segment escaped, so an id
// can never name another route.
func pathOf(segments ...string) string {
	var b strings.Builder
	for _, s := range segments {
		b.WriteByte('/')
		b.WriteString(url.PathEscape(s))
	}
	return b.String()
}

// do runs one Serve route as the user, through this client. The identity
// is what the route records: an answer to ask_user is "user via mcp:<name>".
func (c *remoteCall) do(method, path string, query url.Values, body any) (json.RawMessage, error) {
	// Handlers do not watch the request context: stop between the steps of
	// a multi-step action once the client is revoked.
	if err := c.ctx.Err(); err != nil {
		return nil, errors.New("cancelled: remote access was revoked or the request ended")
	}
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(c.ctx, method, target, reader)
	if err != nil {
		return nil, err
	}
	req.RemoteAddr = "127.0.0.1:0"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Moa-Request", "1")
	req = withAuthIdentity(req, authIdentity{Kind: "mcp", DeviceID: c.id.ClientID, Client: c.id.Name})
	res := &bufferedResponse{header: http.Header{}}
	c.rm.api.ServeHTTP(res, req)
	if res.status == 0 {
		res.status = http.StatusOK
	}
	if res.status >= 300 {
		return nil, &remoteStatusError{status: res.status, body: truncateRunes(res.body.String(), 600)}
	}
	out := bytes.TrimSpace(res.body.Bytes())
	if len(out) == 0 || !json.Valid(out) {
		out, _ = json.Marshal(map[string]any{"ok": true, "status": res.status})
	}
	return out, nil
}

func (c *remoteCall) get(path string, query url.Values) (json.RawMessage, error) {
	return c.do(http.MethodGet, path, query, nil)
}

func (c *remoteCall) post(path string, body any) (json.RawMessage, error) {
	if body == nil {
		body = map[string]any{}
	}
	return c.do(http.MethodPost, path, nil, body)
}

// pick copies the named arguments that were given into a request body, so
// strict decoders see only fields they know.
func pick(a remoteArgs, keys ...string) map[string]any {
	out := map[string]any{}
	for _, k := range keys {
		if v, ok := a[k]; ok && v != nil {
			out[k] = v
		}
	}
	return out
}

func queryOf(a remoteArgs, keys ...string) url.Values {
	q := url.Values{}
	for _, k := range keys {
		if v := a.str(k); v != "" {
			q.Set(k, v)
		}
	}
	return q
}

type remoteAction func(c *remoteCall, a remoteArgs) (any, error)

type remoteToolSpec struct {
	name        string
	title       string
	description string
	readOnly    bool
	destructive bool
	props       string // JSON object members besides "action"
	actions     map[string]remoteAction
	// defaultAction applies when the caller leaves action out.
	defaultAction string
}

func (t remoteToolSpec) schema() json.RawMessage {
	names := make([]string, 0, len(t.actions))
	for n := range t.actions {
		names = append(names, n)
	}
	sort.Strings(names)
	enum, _ := json.Marshal(names)
	props := `"action": {"type": "string", "enum": ` + string(enum) + `}`
	if t.props != "" {
		props += ",\n" + t.props
	}
	required := `["action"]`
	if t.defaultAction != "" {
		required = `[]`
	}
	return json.RawMessage(`{"type": "object", "properties": {` + props + `}, "required": ` + required + `}`)
}

// auditTarget names what a call acted on, never its content.
func auditTarget(a remoteArgs) string {
	var parts []string
	for _, k := range []string{"session_id", "owner_id", "thread_id", "task_id", "question_id", "permission_id", "request_id", "job_id", "watch_id", "webhook_id", "path", "cwd"} {
		if v := a.str(k); v != "" {
			parts = append(parts, k+"="+v)
		}
	}
	return strings.Join(parts, " ")
}

func textResult(text string, isErr bool) *sdkmcp.CallToolResult {
	return &sdkmcp.CallToolResult{IsError: isErr, Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: text}}}
}

func (rm *RemoteMCP) buildServer(id remoteIdentity, reqCtx context.Context) *sdkmcp.Server {
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "moa", Title: "moa", Version: "1"}, &sdkmcp.ServerOptions{
		Instructions: remoteInstructions,
	})
	for _, spec := range remoteTools() {
		t := spec
		destructive := t.destructive
		server.AddTool(&sdkmcp.Tool{
			Name:        t.name,
			Title:       t.title,
			Description: t.description,
			InputSchema: t.schema(),
			Annotations: &sdkmcp.ToolAnnotations{Title: t.title, ReadOnlyHint: t.readOnly, DestructiveHint: &destructive},
		}, func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			args := remoteArgs{}
			if req != nil && req.Params != nil {
				if raw := bytes.TrimSpace(req.Params.Arguments); len(raw) > 0 && string(raw) != "null" {
					if err := json.Unmarshal(raw, &args); err != nil {
						return textResult("invalid arguments: "+err.Error(), true), nil
					}
				}
			}
			// The stateless handler detaches the request context: tie the
			// call to it so a revocation or a dropped client unwinds it.
			callCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			stop := context.AfterFunc(reqCtx, cancel)
			defer stop()

			action := args.str("action")
			if action == "" {
				action = t.defaultAction
			}
			entry := remoteAuditEntry{At: time.Now().UTC(), ClientID: id.ClientID, Client: id.Name, Tool: t.name, Action: action, Target: auditTarget(args)}
			run, ok := t.actions[action]
			if !ok {
				entry.Error = "unknown action"
				rm.audit.record(entry)
				return textResult(fmt.Sprintf("unknown action %q for %s", action, t.name), true), nil
			}
			rm.store.touch(id.ClientID, strings.TrimSpace(t.name+" "+action))
			out, err := run(&remoteCall{rm: rm, id: id, ctx: callCtx}, args)
			entry.OK = err == nil
			var se *remoteStatusError
			switch {
			case errors.As(err, &se):
				// A route's body can carry content (a task in a 409): the
				// audit keeps only the status.
				entry.Error = fmt.Sprintf("%d %s", se.status, http.StatusText(se.status))
			case err != nil:
				entry.Error = err.Error()
			}
			rm.audit.record(entry)
			if err != nil {
				return textResult(err.Error(), true), nil
			}
			return textResult(renderRemoteResult(out), false), nil
		})
	}
	return server
}

func renderRemoteResult(out any) string {
	var raw []byte
	switch v := out.(type) {
	case json.RawMessage:
		raw = v
	case string:
		return v
	default:
		raw, _ = json.Marshal(v)
	}
	if len(raw) > remoteMaxResult {
		return strings.ToValidUTF8(string(raw[:remoteMaxResult]), "") + "\n…[truncated: ask for a smaller page with limit, cursor or a narrower query]"
	}
	return string(raw)
}

const remoteInstructions = "moa runs coding-agent sessions and project owners for its user. " +
	"You act as that user: every write here is recorded as the user's, via this connection. " +
	"Start with overview or for_you. Ids come from list results (session_id, owner_id, task_id, question id). " +
	"Sending to a busy session queues the message by default; redirect interrupts the current step. " +
	"To be told when something happens while you are not connected, use watch."

// compactSessions keeps what a remote agent needs to pick a session.
func compactSessions(raw json.RawMessage) any {
	var list []map[string]any
	if err := json.Unmarshal(raw, &list); err != nil {
		return raw
	}
	keep := []string{"id", "title", "state", "kind", "owner_name", "cwd", "model", "thinking", "updated", "pending_id", "error", "unseen"}
	out := make([]map[string]any, 0, len(list))
	for _, s := range list {
		m := map[string]any{}
		for _, k := range keep {
			if v, ok := s[k]; ok && v != "" && v != nil && v != false {
				m[k] = v
			}
		}
		out = append(out, m)
	}
	return out
}

func listSessions(c *remoteCall) (any, error) {
	raw, err := c.get("/api/sessions", url.Values{"include": {"owners"}})
	if err != nil {
		return nil, err
	}
	return compactSessions(raw), nil
}

func overview(c *remoteCall, _ remoteArgs) (any, error) {
	sessions, err := listSessions(c)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"sessions": sessions}
	if raw, err := c.get("/api/for-you", nil); err == nil {
		var fy struct {
			Items []struct {
				Kind     string `json:"kind"`
				Blocking bool   `json:"blocking"`
			} `json:"items"`
			News []json.RawMessage `json:"news"`
		}
		if json.Unmarshal(raw, &fy) == nil {
			byKind := map[string]int{}
			blocking := 0
			for _, it := range fy.Items {
				byKind[it.Kind]++
				if it.Blocking {
					blocking++
				}
			}
			out["for_you"] = map[string]any{"waiting": len(fy.Items), "blocking": blocking, "by_kind": byKind, "news": len(fy.News)}
		}
	}
	if raw, err := c.get("/api/owners", nil); err == nil {
		var owners []map[string]any
		if json.Unmarshal(raw, &owners) == nil {
			compact := make([]map[string]any, 0, len(owners))
			for _, o := range owners {
				compact = append(compact, map[string]any{"id": o["id"], "name": o["name"], "session_id": o["session_id"], "session_state": o["session_state"]})
			}
			out["owners"] = compact
		}
	}
	if raw, err := c.get("/api/usage", nil); err == nil {
		out["usage"] = raw
	}
	return out, nil
}

func sessionPath(a remoteArgs, rest ...string) (string, error) {
	id, err := a.need("session_id")
	if err != nil {
		return "", err
	}
	return pathOf(append([]string{"api", "sessions", id}, rest...)...), nil
}

func send(c *remoteCall, a remoteArgs, redirect bool) (any, error) {
	p, err := sessionPath(a, "send")
	if err != nil {
		return nil, err
	}
	text, err := a.text("text")
	if err != nil {
		return nil, err
	}
	return c.post(p, map[string]any{"text": text, "redirect": redirect})
}

func sessionPost(rest string, keys ...string) remoteAction {
	return func(c *remoteCall, a remoteArgs) (any, error) {
		p, err := sessionPath(a, rest)
		if err != nil {
			return nil, err
		}
		return c.post(p, pick(a, keys...))
	}
}

func ownerSession(c *remoteCall, ownerID string) (string, error) {
	raw, err := c.get(pathOf("api", "owners", ownerID), nil)
	if err != nil {
		return "", err
	}
	var o struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(raw, &o) != nil || o.SessionID == "" {
		return "", errors.New("this owner has no conversation open")
	}
	return o.SessionID, nil
}

func taskPath(a remoteArgs, rest ...string) (string, error) {
	id, err := a.need("task_id")
	if err != nil {
		return "", err
	}
	return pathOf(append([]string{"api", "tasks", id}, rest...)...), nil
}

// taskRevision is the caller's revision or, when left out, the task's
// current one: the remote agent reads before it writes like the UI does.
func taskRevision(c *remoteCall, a remoteArgs) (int64, error) {
	if v, ok := a["revision"].(float64); ok {
		return int64(v), nil
	}
	p, err := taskPath(a)
	if err != nil {
		return 0, err
	}
	raw, err := c.get(p, nil)
	if err != nil {
		return 0, err
	}
	var t struct {
		Revision int64 `json:"revision"`
	}
	if err := json.Unmarshal(raw, &t); err != nil {
		return 0, err
	}
	return t.Revision, nil
}

func patchTask(c *remoteCall, a remoteArgs, body map[string]any) (any, error) {
	p, err := taskPath(a)
	if err != nil {
		return nil, err
	}
	rev, err := taskRevision(c, a)
	if err != nil {
		return nil, err
	}
	body["revision"] = rev
	return c.do(http.MethodPatch, p, nil, body)
}

func taskRevisionPost(rest string) remoteAction {
	return func(c *remoteCall, a remoteArgs) (any, error) {
		p, err := taskPath(a, rest)
		if err != nil {
			return nil, err
		}
		rev, err := taskRevision(c, a)
		if err != nil {
			return nil, err
		}
		body := map[string]any{"revision": rev}
		if v := a.str("handoff_action"); v != "" {
			body["action"] = v
		}
		return c.post(p, body)
	}
}

// runNow runs a scheduled task's next occurrence, as the UI's Run now does.
func runNow(c *remoteCall, a remoteArgs) (any, error) {
	p, err := taskPath(a)
	if err != nil {
		return nil, err
	}
	raw, err := c.get(p, nil)
	if err != nil {
		return nil, err
	}
	var t struct {
		Revision int64 `json:"revision"`
		Next     int64 `json:"next"`
	}
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, err
	}
	if t.Next == 0 {
		return nil, errors.New("this task has no next run: it is not scheduled")
	}
	if v, ok := a["revision"].(float64); ok {
		t.Revision = int64(v)
	}
	return c.post(p+"/run-now", map[string]any{"revision": t.Revision, "due_at": t.Next})
}

func bookRead(c *remoteCall, a remoteArgs) (any, error) {
	p, err := bookFilePath(a)
	if err != nil {
		return nil, err
	}
	raw, err := c.get(p, nil)
	if err != nil {
		return nil, err
	}
	// Keep the original, unpaged GET response for existing clients.
	if a.str("action") == "read" && a["start_line"] == nil && a["end_line"] == nil && a["offset"] == nil {
		return raw, nil
	}
	var file bookFileBody
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, err
	}
	// Like ACP, return pages as text: wrapping them in JSON can expand
	// escaped content beyond the remote limit and cut it mid-string.
	return book.ReadPage(file.Path, file.Content, a)
}

func bookFilePath(a remoteArgs) (string, error) {
	id, err := a.need("owner_id")
	if err != nil {
		return "", err
	}
	file, err := a.need("path")
	if err != nil {
		return "", err
	}
	segs := []string{"api", "owners", id, "book"}
	for _, s := range strings.Split(file, "/") {
		if s == "" || s == "." || s == ".." {
			return "", errors.New("invalid book path")
		}
		segs = append(segs, s)
	}
	return pathOf(segs...), nil
}

func threadPath(a remoteArgs, rest ...string) (string, error) {
	id, err := a.need("thread_id")
	if err != nil {
		return "", err
	}
	return pathOf(append([]string{"api", "owner-conversations", id}, rest...)...), nil
}

func remoteTools() []remoteToolSpec {
	return []remoteToolSpec{
		{
			name: "overview", title: "Overview", readOnly: true, defaultAction: "get",
			description: "Snapshot of moa: every session and owner conversation with its state, what waits for the user (counts by kind) and plan usage.",
			actions:     map[string]remoteAction{"get": overview},
		},
		{
			name: "for_you", title: "For you", defaultAction: "list",
			description: "What waits for the user: open questions (kind question, answer with answer_question), tool permissions and passwords (resolve_permission), task requests (tasks), plus news. mark_read marks news read: items [{id, revision}] from the list.",
			props:       `"items": {"type": "array", "items": {"type": "object", "properties": {"id": {"type": "string"}, "revision": {"type": "integer"}}, "required": ["id", "revision"]}, "description": "mark_read: news items to mark read"}`,
			actions: map[string]remoteAction{
				"list": func(c *remoteCall, _ remoteArgs) (any, error) { return c.get("/api/for-you", nil) },
				"mark_read": func(c *remoteCall, a remoteArgs) (any, error) {
					return c.post("/api/for-you/news/read", map[string]any{"items": a["items"]})
				},
			},
		},
		{
			name: "session_read", title: "Read sessions", readOnly: true,
			description: "Read sessions. list: all sessions and owner conversations. get: one session. messages: newest-first page of a conversation (limit, cursor from next_cursor). unread_summary: a short summary of what is unread (after_msg_id optional). search: messages matching q, in one session with session_id or across all (cwd narrows to a project). subagents: a session's subagents, or one subagent's conversation with job_id. files: files a session sent.",
			props: `"session_id": {"type": "string"},
"limit": {"type": "integer", "description": "messages/files: page size"},
"cursor": {"type": "string", "description": "messages: next_cursor of the previous page"},
"after_msg_id": {"type": "string", "description": "unread_summary: summarize after this message"},
"q": {"type": "string", "description": "search: text to find; files: name filter"},
"cwd": {"type": "string", "description": "search across sessions: only this project directory"},
"job_id": {"type": "string", "description": "subagents: one subagent's conversation"}`,
			actions: map[string]remoteAction{
				"list": func(c *remoteCall, _ remoteArgs) (any, error) { return listSessions(c) },
				"get": func(c *remoteCall, a remoteArgs) (any, error) {
					p, err := sessionPath(a)
					if err != nil {
						return nil, err
					}
					return c.get(p, nil)
				},
				"messages": func(c *remoteCall, a remoteArgs) (any, error) {
					p, err := sessionPath(a, "messages")
					if err != nil {
						return nil, err
					}
					return c.get(p, queryOf(a, "limit", "cursor"))
				},
				"unread_summary": sessionPost("unread-summary", "after_msg_id"),
				"search": func(c *remoteCall, a remoteArgs) (any, error) {
					if _, err := a.need("q"); err != nil {
						return nil, err
					}
					if a.str("session_id") != "" {
						p, _ := sessionPath(a, "search")
						return c.get(p, queryOf(a, "q"))
					}
					return c.get("/api/search/messages", queryOf(a, "q", "cwd"))
				},
				"subagents": func(c *remoteCall, a remoteArgs) (any, error) {
					rest := []string{"subagents"}
					if job := a.str("job_id"); job != "" {
						rest = append(rest, job)
					}
					p, err := sessionPath(a, rest...)
					if err != nil {
						return nil, err
					}
					return c.get(p, queryOf(a, "limit", "cursor"))
				},
				"files": func(c *remoteCall, a remoteArgs) (any, error) {
					p, err := sessionPath(a, "files")
					if err != nil {
						return nil, err
					}
					return c.get(p, queryOf(a, "q", "limit"))
				},
			},
		},
		{
			name: "session_act", title: "Act on sessions", destructive: true,
			description: "Act on a session as the user. create: new session in cwd (model, thinking, permission_mode, title optional; text sends a first message). send: write to the session (queued if it is busy). redirect: write and make the busy session read it before its next step. stop: stop the current run. close: close the session. resume: reopen a closed session. configure: change model, thinking, permission_mode or fast. command: run a slash command (e.g. /goal ...). cancel_subagent: stop subagent job_id.",
			props: `"session_id": {"type": "string"},
"text": {"type": "string", "description": "create/send/redirect: the message"},
"cwd": {"type": "string", "description": "create: project directory"},
"title": {"type": "string"},
"model": {"type": "string"},
"thinking": {"type": "string"},
"permission_mode": {"type": "string"},
"fast": {"type": "boolean", "description": "configure: fast mode on or off"},
"command": {"type": "string", "description": "command: the slash command line"},
"job_id": {"type": "string", "description": "cancel_subagent: the subagent job"}`,
			actions: map[string]remoteAction{
				"create": func(c *remoteCall, a remoteArgs) (any, error) {
					if _, err := a.need("cwd"); err != nil {
						return nil, err
					}
					raw, err := c.post("/api/sessions", pick(a, "cwd", "title", "model", "thinking", "permission_mode"))
					if err != nil || a.str("text") == "" {
						return raw, err
					}
					var created struct {
						ID string `json:"id"`
					}
					if err := json.Unmarshal(raw, &created); err != nil || created.ID == "" {
						return raw, err
					}
					a["session_id"] = created.ID
					sent, err := send(c, a, false)
					if err != nil {
						return nil, fmt.Errorf("session %s created, first message not sent: %w", created.ID, err)
					}
					return map[string]any{"session": raw, "send": sent}, nil
				},
				"send":     func(c *remoteCall, a remoteArgs) (any, error) { return send(c, a, false) },
				"redirect": func(c *remoteCall, a remoteArgs) (any, error) { return send(c, a, true) },
				"stop":     sessionPost("cancel"),
				"close":    sessionPost("close"),
				"resume":   sessionPost("resume"),
				"configure": func(c *remoteCall, a remoteArgs) (any, error) {
					var out = map[string]any{}
					if cfg := pick(a, "model", "thinking", "permission_mode"); len(cfg) > 0 {
						p, err := sessionPath(a, "config")
						if err != nil {
							return nil, err
						}
						raw, err := c.do(http.MethodPatch, p, nil, cfg)
						if err != nil {
							return nil, err
						}
						out["config"] = raw
					}
					if fast, ok := a["fast"].(bool); ok {
						p, err := sessionPath(a, "fast")
						if err != nil {
							return nil, err
						}
						raw, err := c.do(http.MethodPatch, p, nil, map[string]any{"fast": fast})
						if err != nil {
							return nil, err
						}
						out["fast"] = raw
					}
					if len(out) == 0 {
						return nil, errors.New("nothing to change: pass model, thinking, permission_mode or fast")
					}
					return out, nil
				},
				"command": sessionPost("command", "command"),
				"cancel_subagent": func(c *remoteCall, a remoteArgs) (any, error) {
					job, err := a.need("job_id")
					if err != nil {
						return nil, err
					}
					p, err := sessionPath(a, "subagents", job, "cancel")
					if err != nil {
						return nil, err
					}
					return c.post(p, nil)
				},
			},
		},
		{
			name: "owners", title: "Owners", destructive: true,
			description: "Project owners (agents that look after a project). list, get. create: root (project directory), name, model, thinking. update: name, can_send_tasks_to. close: remove the owner and its conversation (its book stays). talk: write to the owner's conversation, like send.",
			props: `"owner_id": {"type": "string"},
"root": {"type": "string", "description": "create: the project directory"},
"name": {"type": "string"},
"model": {"type": "string"},
"thinking": {"type": "string"},
"can_send_tasks_to": {"type": "array", "items": {"type": "string"}, "description": "update: owner ids this owner may send tasks to"},
"text": {"type": "string", "description": "talk: the message"},
"redirect": {"type": "boolean", "description": "talk: read before its next step if busy"}`,
			actions: map[string]remoteAction{
				"list": func(c *remoteCall, _ remoteArgs) (any, error) { return c.get("/api/owners", nil) },
				"get": func(c *remoteCall, a remoteArgs) (any, error) {
					id, err := a.need("owner_id")
					if err != nil {
						return nil, err
					}
					return c.get(pathOf("api", "owners", id), nil)
				},
				"create": func(c *remoteCall, a remoteArgs) (any, error) {
					if _, err := a.need("root"); err != nil {
						return nil, err
					}
					return c.post("/api/owners", pick(a, "root", "name", "model", "thinking"))
				},
				"update": func(c *remoteCall, a remoteArgs) (any, error) {
					id, err := a.need("owner_id")
					if err != nil {
						return nil, err
					}
					return c.do(http.MethodPatch, pathOf("api", "owners", id), nil, pick(a, "name", "can_send_tasks_to"))
				},
				"close": func(c *remoteCall, a remoteArgs) (any, error) {
					id, err := a.need("owner_id")
					if err != nil {
						return nil, err
					}
					return c.do(http.MethodDelete, pathOf("api", "owners", id), nil, nil)
				},
				"talk": func(c *remoteCall, a remoteArgs) (any, error) {
					id, err := a.need("owner_id")
					if err != nil {
						return nil, err
					}
					sid, err := ownerSession(c, id)
					if err != nil {
						return nil, err
					}
					a["session_id"] = sid
					redirect, _ := a["redirect"].(bool)
					return send(c, a, redirect)
				},
			},
		},
		{
			name: "owner_threads", title: "Conversations between owners", destructive: true,
			description: "Conversations between owners (owners write to each other; the user reads, stops or lets them continue). list: an owner's conversations (owner_id). read: one conversation (thread_id). stop: stop it. continue: let a paused or stopped conversation go on. To start one, ask an owner with owners talk.",
			props: `"owner_id": {"type": "string"},
"thread_id": {"type": "integer"}`,
			actions: map[string]remoteAction{
				"list": func(c *remoteCall, a remoteArgs) (any, error) {
					id, err := a.need("owner_id")
					if err != nil {
						return nil, err
					}
					return c.get(pathOf("api", "owners", id, "conversations"), nil)
				},
				"read": func(c *remoteCall, a remoteArgs) (any, error) {
					p, err := threadPath(a)
					if err != nil {
						return nil, err
					}
					q := url.Values{}
					if o := a.str("owner_id"); o != "" {
						q.Set("owner", o)
					}
					return c.get(p, q)
				},
				"stop": func(c *remoteCall, a remoteArgs) (any, error) {
					p, err := threadPath(a, "stop")
					if err != nil {
						return nil, err
					}
					return c.post(p, nil)
				},
				"continue": func(c *remoteCall, a remoteArgs) (any, error) {
					p, err := threadPath(a, "continue")
					if err != nil {
						return nil, err
					}
					return c.post(p, nil)
				},
			},
		},
		{
			name: "answer_question", title: "Answer a question", destructive: true, defaultAction: "answer",
			description: "Answer a session's ask_user question as the user, including questions that require a tap (deploys, merges, releases): the answer is recorded as the user's, via this connection. answers: one string per question, in order. dismiss closes the question without an answer. Ids come from for_you (kind question: id and session_id).",
			props: `"session_id": {"type": "string"},
"question_id": {"type": "string"},
"answers": {"type": "array", "items": {"type": "string"}}`,
			actions: map[string]remoteAction{
				"answer": func(c *remoteCall, a remoteArgs) (any, error) {
					qid, err := a.need("question_id")
					if err != nil {
						return nil, err
					}
					p, err := sessionPath(a, "ask")
					if err != nil {
						return nil, err
					}
					answers, ok := a["answers"].([]any)
					if !ok || len(answers) == 0 {
						return nil, errors.New("answers is required: one string per question")
					}
					return c.post(p, map[string]any{"id": qid, "answers": answers})
				},
				"dismiss": func(c *remoteCall, a remoteArgs) (any, error) {
					qid, err := a.need("question_id")
					if err != nil {
						return nil, err
					}
					p, err := sessionPath(a, "questions", qid, "dismiss")
					if err != nil {
						return nil, err
					}
					return c.post(p, nil)
				},
			},
		},
		{
			name: "resolve_permission", title: "Resolve a permission", destructive: true,
			description: "Decide a session's pending tool permission (for_you kind permission: id and session_id). allow: this once. allow_always: allow and remember the rule the session proposed. deny: refuse (feedback tells the agent why). cancel_secret: refuse a password request (for_you kind secret); passwords are typed in moa itself, never sent here.",
			props: `"session_id": {"type": "string"},
"permission_id": {"type": "string", "description": "allow/allow_always/deny: the permission id"},
"request_id": {"type": "string", "description": "cancel_secret: the password request id"},
"feedback": {"type": "string", "description": "deny: why"}`,
			actions: map[string]remoteAction{
				"allow":        func(c *remoteCall, a remoteArgs) (any, error) { return decidePermission(c, a, true, false) },
				"allow_always": func(c *remoteCall, a remoteArgs) (any, error) { return decidePermission(c, a, true, true) },
				"deny":         func(c *remoteCall, a remoteArgs) (any, error) { return decidePermission(c, a, false, false) },
				"cancel_secret": func(c *remoteCall, a remoteArgs) (any, error) {
					rid, err := a.need("request_id")
					if err != nil {
						return nil, err
					}
					p, err := sessionPath(a, "secret-requests", rid)
					if err != nil {
						return nil, err
					}
					return c.post(p, map[string]any{"action": "deny"})
				},
			},
		},
		{
			name: "tasks", title: "Tasks", destructive: true,
			description: "The user's tasks. list (project, include_archived), get, comments. create: title, description, place (you: a private note | backlog | agent: a session's checklist), project_key/project_cwd, assignee_session_id (a session or an owner's conversation: that sends the task to it), deliver (wake | hold). update: title, description, status, place, assignee_session_id. assign: assignee_session_id. comment: body. done: completion_note, outcome. pause, resume, run_now: for a scheduled task. resolve_handoff: handoff_action. revision is optional: the current one is used when left out.",
			props: `"task_id": {"type": "integer"},
"revision": {"type": "integer"},
"project": {"type": "string", "description": "list: project key"},
"include_archived": {"type": "boolean"},
"title": {"type": "string"},
"description": {"type": "string"},
"status": {"type": "string"},
"place": {"type": "string"},
"project_key": {"type": "string"},
"project_cwd": {"type": "string"},
"assignee_session_id": {"type": "string"},
"deliver": {"type": "string"},
"body": {"type": "string", "description": "comment: the text"},
"completion_note": {"type": "string"},
"outcome": {"type": "string", "description": "done between owners: done | cant_do"},
"handoff_action": {"type": "string", "enum": ["send", "allow", "decline"], "description": "resolve_handoff: send this once, allow (send, and from now on without asking) or decline"}`,
			actions: map[string]remoteAction{
				"list": func(c *remoteCall, a remoteArgs) (any, error) {
					q := queryOf(a, "project")
					if v, _ := a["include_archived"].(bool); v {
						q.Set("include_archived", "1")
					}
					return c.get("/api/tasks", q)
				},
				"get": func(c *remoteCall, a remoteArgs) (any, error) {
					p, err := taskPath(a)
					if err != nil {
						return nil, err
					}
					return c.get(p, nil)
				},
				"comments": func(c *remoteCall, a remoteArgs) (any, error) {
					p, err := taskPath(a, "comments")
					if err != nil {
						return nil, err
					}
					return c.get(p, nil)
				},
				"create": func(c *remoteCall, a remoteArgs) (any, error) {
					if _, err := a.need("title"); err != nil {
						return nil, err
					}
					return c.post("/api/tasks", pick(a, "title", "description", "place", "status", "project_key", "project_cwd", "assignee_session_id", "deliver"))
				},
				"update": func(c *remoteCall, a remoteArgs) (any, error) {
					return patchTask(c, a, pick(a, "title", "description", "status", "place", "assignee_session_id", "deliver"))
				},
				"assign": func(c *remoteCall, a remoteArgs) (any, error) {
					if _, err := a.need("assignee_session_id"); err != nil {
						return nil, err
					}
					return patchTask(c, a, pick(a, "assignee_session_id", "deliver"))
				},
				"done": func(c *remoteCall, a remoteArgs) (any, error) {
					body := pick(a, "completion_note", "outcome")
					body["status"] = "done"
					return patchTask(c, a, body)
				},
				"comment": func(c *remoteCall, a remoteArgs) (any, error) {
					p, err := taskPath(a, "comments")
					if err != nil {
						return nil, err
					}
					body, err := a.text("body")
					if err != nil {
						return nil, err
					}
					return c.post(p, map[string]any{"body": body})
				},
				"pause":           taskRevisionPost("pause"),
				"resume":          taskRevisionPost("resume"),
				"run_now":         runNow,
				"resolve_handoff": taskRevisionPost("handoff"),
			},
		},
		{
			name: "book", title: "Owner books", destructive: true,
			description: "An owner's book (its curated project knowledge). list: files. outline: heading ranges (path). read: file (path); pages and line ranges return text. search: ranked search (query, limit). write: replace a file with content. append: add content to the end of a file. Writes follow moa's rules: only PROJECT.md is editable by the user.",
			props: `"owner_id": {"type": "string"},
"path": {"type": "string", "description": "file path inside the book, e.g. PROJECT.md"},
"offset": {"type": "integer", "description": "read/outline: byte offset instead of lines"},
"start_line": {"type": "integer", "minimum": 1, "description": "read: first line (1-based, default 1)"},
"end_line": {"type": "integer", "minimum": 1, "description": "read: last line (inclusive, default EOF)"},
"query": {"type": "string"},
"limit": {"type": "integer"},
"content": {"type": "string"}`,
			actions: map[string]remoteAction{
				"list": func(c *remoteCall, a remoteArgs) (any, error) {
					id, err := a.need("owner_id")
					if err != nil {
						return nil, err
					}
					return c.get(pathOf("api", "owners", id, "book"), nil)
				},
				"read":    bookRead,
				"outline": bookRead,
				"search":  bookSearch,
				"write": func(c *remoteCall, a remoteArgs) (any, error) {
					p, err := bookFilePath(a)
					if err != nil {
						return nil, err
					}
					content, ok := a["content"].(string)
					if !ok {
						return nil, errors.New("content is required")
					}
					return c.do(http.MethodPut, p, nil, map[string]any{"content": content})
				},
				"append": func(c *remoteCall, a remoteArgs) (any, error) {
					p, err := bookFilePath(a)
					if err != nil {
						return nil, err
					}
					content, err := a.text("content")
					if err != nil {
						return nil, err
					}
					raw, err := c.get(p, nil)
					if err != nil {
						return nil, err
					}
					var cur struct {
						Content string `json:"content"`
					}
					if err := json.Unmarshal(raw, &cur); err != nil {
						return nil, err
					}
					next := cur.Content
					if next != "" && !strings.HasSuffix(next, "\n") {
						next += "\n"
					}
					return c.do(http.MethodPut, p, nil, map[string]any{"content": next + content + "\n"})
				},
			},
		},
		watchTool(),
	}
}

func decidePermission(c *remoteCall, a remoteArgs, approved, always bool) (any, error) {
	pid, err := a.need("permission_id")
	if err != nil {
		return nil, err
	}
	p, err := sessionPath(a, "permission")
	if err != nil {
		return nil, err
	}
	body := map[string]any{"id": pid, "approved": approved}
	if fb := a.str("feedback"); fb != "" && !approved {
		body["feedback"] = fb
	}
	if always {
		// The rule the session proposed, exactly as the UI's "Always allow"
		// sends it; never one the remote agent invents.
		sess, ok := c.rm.mgr.Get(a.str("session_id"))
		if !ok {
			return nil, errors.New("session not found")
		}
		waiting := sess.runtime.Context().Approvals.PendingInfo().Permissions
		i := slices.IndexFunc(waiting, func(p bus.PendingPermissionInfo) bool { return p.ID == pid })
		if i < 0 {
			return nil, bus.ErrPermissionNotPending
		}
		if waiting[i].AllowPattern == "" {
			return nil, errors.New("this permission offers no rule to remember; use allow")
		}
		body["allow"] = waiting[i].AllowPattern
	}
	return c.post(p, body)
}

// bookSearch is the one action with no Serve route behind it: it runs the
// same ranked search the owners' book tool and voice use.
func bookSearch(c *remoteCall, a remoteArgs) (any, error) {
	id, err := a.need("owner_id")
	if err != nil {
		return nil, err
	}
	query, err := a.need("query")
	if err != nil {
		return nil, err
	}
	limit := 10
	if n, ok := a["limit"].(float64); ok && n >= 1 && n <= 25 {
		limit = int(n)
	}
	_, dir, err := c.rm.mgr.ownerBookDir(id)
	if err != nil {
		return nil, err
	}
	hits, total, err := book.SearchBook(dir, query, limit)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(hits))
	for _, h := range hits {
		out = append(out, map[string]any{"path": h.Path, "title": h.Title, "area": h.Area, "snippet": h.Snippet})
	}
	return map[string]any{"query": query, "total": total, "hits": out}, nil
}
