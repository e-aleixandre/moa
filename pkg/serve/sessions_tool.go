package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/book"
	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/owner"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

// SessionsToolName is the owner's handle on the sessions of its codebase.
const SessionsToolName = "sessions"

const (
	// maxSessionsListed bounds the roster an owner reads in one call.
	maxSessionsListed = 40
	// maxStraySessionsListed bounds the sessions of other codebases named at
	// the end of that roster: it is a warning, not a second roster.
	maxStraySessionsListed = 5
	// defaultSessionReadLimit / maxSessionReadLimit bound `read`: an owner
	// works from reports, and pulling a whole transcript into its context is
	// exactly what reports exist to avoid.
	defaultSessionReadLimit = 20
	maxSessionReadLimit     = 60
	// readMessageHead / readMessageTail abridge each message of a `read`:
	// the beginning says what it is about, the end what it concluded. The
	// middle is replaced by a notice saying how much is missing and how to
	// read it (message_id).
	readMessageHead = 1000
	readMessageTail = 500
	// readToolHead / readToolTail abridge a tool call's arguments and result
	// when read asks for tools.
	readToolHead = 200
	readToolTail = 200
	// readChunkChars is how much of one message a message_id read returns at
	// a time. It holds a long final report whole; beyond it, offset pages.
	readChunkChars = 20000
	// lastMessageID names the session's latest assistant message, the one a
	// report quotes.
	lastMessageID = "last"
)

// newSessionsTool builds the owner's sessions tool over a live Manager. It
// lives in pkg/serve rather than a tool package because it needs the Manager
// itself (the precedent is send_file, built with the session's stores).
//
// Every action is scoped to the owner's codebase: a target whose cwd resolves
// to another key is refused rather than silently ignored, so an owner can
// never reach into a project that is not its own.
func newSessionsTool(mgr *Manager, codebaseKey string, asyncQuestions bool) core.Tool {
	// The owner is re-read on every call rather than captured: its session ID
	// is written just after this session is built, and answer_asks can be
	// turned off while the conversation is open. A captured copy would answer
	// with the state the process started with.
	load := func() (owner.Owner, error) {
		store, err := mgr.ownerStore()
		if err != nil {
			return owner.Owner{}, err
		}
		own, found, err := store.FindByCodebase(codebaseKey)
		if err != nil {
			return owner.Owner{}, err
		}
		if !found {
			return owner.Owner{}, owner.ErrNotFound
		}
		return own, nil
	}
	// What send does about a question depends on the session's contract: only
	// a session whose own ask_user is asynchronous has questions that send
	// leaves alone, and only it is told so.
	actionHelp := "send skips a pending question in owner sessions and is refused in user sessions; use answer."
	if asyncQuestions {
		actionHelp = "send skips a blocking question in owner sessions and is refused in user sessions (asynchronous questions stay open); use answer."
	}
	actionHelpJSON, _ := json.Marshal(actionHelp)
	return core.Tool{
		Name:  SessionsToolName,
		Label: "Sessions",
		Description: "Inspect and direct this project's moa sessions. list: active/waiting roster. read: abridged recent messages (message_id reads one whole; tools=true adds tool calls). " +
			"send: message/steer a session (with task links it as executor); when a session's cache is cold and its context large (over 60k tokens), prefer new with a short handoff unless it needs the full history. new: start a session in a project dir (requires task ID or \"none\" for questions/exploration). " +
			"stop: halt current work (prefer over sending 'stop'). close: close session. answer: answer a session's question when the book or your instructions let you decide it; otherwise take it to the user (ask_user with for_question). You cannot approve permissions. " +
			"models: list exact specs and thinking levels by provider for new. " +
			"quotas: live plan usage per provider (5h/weekly %, reset times, account state); list and new also end with a compact Quotas: line when readings exist.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["list", "read", "send", "new", "stop", "close", "answer", "quotas", "models"], "description": ` + string(actionHelpJSON) + `},
				"session_id": {"type": "string", "description": "Target session (read/send/stop/close/answer)"},
				"text": {"type": "string", "description": "Message (send) or prompt (new)"},
				"redirect": {"type": "boolean", "description": "send to working session (default false): true only if current work is wrong (withdraws pending tool calls; reads message first)"},
				"limit": {"type": "integer", "description": "read: recent messages (default 20, max 60)"},
				"message_id": {"type": "string", "description": "read: one message/tool call whole (\"last\" = latest assistant message)"},
				"offset": {"type": "integer", "description": "read+message_id: char offset for paging"},
				"tools": {"type": "boolean", "description": "read: include abridged tool calls (default false)"},
				"cwd": {"type": "string", "description": "new: working directory inside this project"},
				"title": {"type": "string", "description": "new: explicit title"},
				"task": {"type": ["integer", "string"], "description": "new (required) / send (optional): checklist task ID to link (create first), or \"none\" for new if not a commitment"},
				"provider": {"type": "string", "description": "models: provider ID"},
				"query": {"type": "string", "description": "models: substring of spec, name or provider (case-insensitive)"},
				"model": {"type": "string", "description": "new: exact spec from models, alias or unique model words (\"daybreak\" = GPT-6 Sol Daybreak if on user's OpenAI plan; an ACP agent's model is \"<agent>/<model-id>\", split at the first /)"},
				"thinking": {"type": "string", "description": "new: thinking level"},
				"ask_id": {"type": "string", "description": "answer: reported question ID"},
				"answers": {"type": "array", "items": {"type": "string"}, "description": "answer: one per question in order (join multi-select with '; ')"}
			},
			"required": ["action"]
		}`),
		Effect: core.EffectShell,
		Execute: func(ctx context.Context, params map[string]any, _ func(core.Result)) (core.Result, error) {
			own, err := load()
			if err != nil {
				return core.ErrorResult(fmt.Sprintf("cannot read this project's owner: %v", err)), nil
			}
			switch action, _ := params["action"].(string); action {
			case "list":
				return withQuotas(mgr, mgr.ownerListSessions(own)), nil
			case "models":
				return mgr.ownerModels(getStr(params, "provider"), getStr(params, "query")), nil
			case "quotas":
				return mgr.ownerQuotas(ctx), nil
			case "read":
				return mgr.ownerReadSession(own, getStr(params, "session_id"), sessionReadOptions{
					limit:     getNum(params, "limit"),
					messageID: getStr(params, "message_id"),
					offset:    getNum(params, "offset"),
					tools:     params["tools"] == true,
				}), nil
			case "send":
				return mgr.ownerSendWithTask(ctx, own, params), nil
			case "new":
				return withQuotas(mgr, mgr.ownerNewSession(ctx, own, params)), nil
			case "stop":
				return mgr.ownerStopSession(own, getStr(params, "session_id")), nil
			case "close":
				return mgr.ownerCloseSession(own, getStr(params, "session_id")), nil
			case "answer":
				return mgr.ownerAnswerAsk(own, getStr(params, "session_id"), getStr(params, "ask_id"), getStrings(params, "answers")), nil
			default:
				return core.ErrorResult(fmt.Sprintf("unknown action %q", getStr(params, "action"))), nil
			}
		},
	}
}

func getStr(params map[string]any, key string) string {
	s, _ := params[key].(string)
	return strings.TrimSpace(s)
}

func getNum(params map[string]any, key string) int {
	switch v := params[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

func getStrings(params map[string]any, key string) []string {
	raw, ok := params[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		s, _ := item.(string)
		out = append(out, s)
	}
	return out
}

// inCodebase reports whether a session (or, with no recorded key, a
// directory) belongs to the owner's codebase. It is the single authorization
// check of this tool.
func inCodebase(own owner.Owner, recordedKey, cwd string) bool {
	key := core.SessionCodebaseKey(recordedKey, cwd)
	return key != "" && key == own.CodebaseKey
}

// ownerSession resolves a target session and verifies it belongs to the
// owner's codebase and is not the owner's own conversation.
func (m *Manager) ownerSession(own owner.Owner, id string) (SessionInfo, error) {
	if id == "" {
		return SessionInfo{}, errors.New("session_id is required")
	}
	if id == own.SessionID {
		return SessionInfo{}, errors.New("that is your own conversation")
	}
	for _, info := range m.ListWith(ListOptions{IncludeOwners: true}) {
		if info.ID != id {
			continue
		}
		if err := ownerTargetError(own, info.ID, info.Kind, info.codebaseKey, info.CWD, info.ownerDetached); err != nil {
			return SessionInfo{}, err
		}
		return info, nil
	}
	return SessionInfo{}, fmt.Errorf("session %s not found", id)
}

func ownerTargetError(own owner.Owner, id, kind, recordedKey, cwd string, detached bool) error {
	if id == own.SessionID {
		return errors.New("that is your own conversation")
	}
	if kind == session.KindOwner || !inCodebase(own, recordedKey, cwd) {
		return fmt.Errorf("session %s does not belong to this project", id)
	}
	if detached {
		return fmt.Errorf("the user detached session %s from you: you cannot read, direct or answer it", id)
	}
	return nil
}

// rosterState is the state word of a roster line. A turn that ended with async
// subagents or background jobs alive is idle, which reads as stopped; naming the
// jobs says it still works. Without jobs the text is the bare state.
func rosterState(info SessionInfo) string {
	switch n := info.BackgroundJobs; {
	case n == 1:
		return string(info.State) + " · 1 background job"
	case n > 1:
		return fmt.Sprintf("%s · %d background jobs", info.State, n)
	}
	return string(info.State)
}

// ownerListSessions is the roster the owner's balance is built on, so it
// prints the times that balance is asked for: how long ago each session moved,
// and — when one is blocked — how long it has been waiting. A truncated list
// says so: "nothing else is open" and "the other 60 are not shown" are
// different states of the project.
func (m *Manager) ownerListSessions(own owner.Owner) core.Result {
	var mine, strays []SessionInfo
	for _, info := range m.List() {
		if inCodebase(own, info.codebaseKey, info.CWD) {
			mine = append(mine, info)
			continue
		}
		// A session with no cwd has no codebase to warn about, and a saved
		// one is not running: the warning is about work happening now that
		// reports to nobody. A detached one has an owner; the user chose to
		// keep it apart, so it is nobody's business to flag.
		if info.CWD != "" && info.State != StateSaved && info.OwnerID == "" && info.DetachedOwnerID == "" {
			strays = append(strays, info)
		}
	}
	now := time.Now()
	if len(mine) == 0 {
		return core.TextResult("No sessions are open on this project." + strayNotice(strays, now))
	}
	sort.Slice(mine, func(i, j int) bool { return mine[i].Updated.After(mine[j].Updated) })
	total := len(mine)
	if len(mine) > maxSessionsListed {
		mine = mine[:maxSessionsListed]
	}
	var sb strings.Builder
	if total > len(mine) {
		fmt.Fprintf(&sb, "Showing %d of %d sessions, most recently updated first.\n", len(mine), total)
	}
	linked := m.linkedTasksBySession(own)
	for _, info := range mine {
		// That it exists is all a detached session tells its owner: no title,
		// state, brief or pending question, which are its content.
		if info.ownerDetached {
			fmt.Fprintf(&sb, "- %s detached by the user\n", info.ID)
			continue
		}
		fmt.Fprintf(&sb, "- %s [%s] %s", info.ID, rosterState(info), info.Title)
		if info.CWD != own.Root {
			fmt.Fprintf(&sb, " (%s)", info.CWD)
		}
		if !info.Updated.IsZero() {
			fmt.Fprintf(&sb, " — updated %s", book.RelativeAge(now.Sub(info.Updated)))
		}
		if note := info.contextNote(now); note != "" {
			fmt.Fprintf(&sb, " · %s", note)
		}
		sb.WriteString("\n")
		for _, t := range linked[info.ID] {
			fmt.Fprintf(&sb, "    task: #%d %s\n", t.ID, t.Title)
		}
		if info.BriefAttempting != "" {
			fmt.Fprintf(&sb, "    attempting: %s\n", info.BriefAttempting)
		}
		if info.BriefProgress != "" {
			fmt.Fprintf(&sb, "    progress: %s\n", info.BriefProgress)
		}
		pending := m.ownerPendingLine(info.ID)
		if pending == "" && info.State == StateSaved {
			pending = m.savedQuestionLine(info.ID)
		}
		if pending != "" {
			fmt.Fprintf(&sb, "    %s", pending)
			if !info.PendingSince.IsZero() {
				fmt.Fprintf(&sb, " — waiting since %s", book.RelativeAge(now.Sub(info.PendingSince)))
			}
			sb.WriteString("\n")
		}
	}
	sb.WriteString(strayNotice(strays, now))
	return core.TextResult(sb.String())
}

// strayNotice names live sessions of other codebases that no owner is
// watching. A user's project can span several repositories — a backend, a web
// client, an agent service — while an owner is one git repository, so a
// session started in one of the others reports to nobody and disappears in
// silence. There is no notion of sibling repository in the code and none is
// invented here: the roster only reports what it sees, and whether a stray
// belongs to this project is the owner's judgement from its cwd. Sessions
// another owner already watches are not strays.
func strayNotice(strays []SessionInfo, now time.Time) string {
	if len(strays) == 0 {
		return ""
	}
	sort.Slice(strays, func(i, j int) bool { return strays[i].Updated.After(strays[j].Updated) })
	total := len(strays)
	if len(strays) > maxStraySessionsListed {
		strays = strays[:maxStraySessionsListed]
	}
	var sb strings.Builder
	sb.WriteString("\nOpen elsewhere, in codebases with no owner")
	if total > len(strays) {
		fmt.Fprintf(&sb, " (%d of %d)", len(strays), total)
	}
	sb.WriteString(":\n")
	for _, info := range strays {
		// The directory, not the title: the cwd is what the owner judges
		// with, and a title is another project's content.
		fmt.Fprintf(&sb, "- %s [%s] %s", info.ID, info.State, info.CWD)
		if !info.Updated.IsZero() {
			fmt.Fprintf(&sb, " — updated %s", book.RelativeAge(now.Sub(info.Updated)))
		}
		sb.WriteString("\n")
	}
	sb.WriteString("These are not yours: you cannot read them, direct them or answer them. " +
		"If one of them looks like work on this project in another repository, say so to " +
		"the user in your balance.\n")
	return sb.String()
}

// ownerPendingLine describes what a live session is blocked on. A permission
// is reported but never actionable here: the owner has to know a session is
// stuck without being able to unstick it in the user's name.
func (m *Manager) ownerPendingLine(id string) string {
	sess, ok := m.Get(id)
	if !ok {
		return ""
	}
	pending, _ := bus.QueryTyped[bus.GetPendingApproval, bus.PendingApprovalInfo](sess.runtime.Bus, bus.GetPendingApproval{})
	var lines []string
	if ask := pending.Ask; ask != nil {
		questions := make([]string, 0, len(ask.Questions))
		for _, q := range ask.Questions {
			questions = append(questions, q.Describe())
		}
		if !ask.Async {
			// A blocking ask holds the session: it alone is what it waits for.
			return fmt.Sprintf("asking (ask_id %s): %s", ask.ID, strings.Join(questions, " | "))
		}
		// An asynchronous question does not hold the session: it may be idle or
		// working, and the answer is what it waits for.
		lines = append(lines, fmt.Sprintf("open question%s (ask_id %s): %s", questionPlace(ask.AskOwner), ask.ID, strings.Join(questions, " | ")))
	}
	if pending.Permission != nil {
		lines = append(lines, fmt.Sprintf("waiting for the user to approve %s", pending.Permission.ToolName))
	}
	return strings.Join(lines, "; ")
}

// savedQuestionLine is the open question a saved session holds in the store.
// A saved session cannot be blocked, but the owner can still answer its
// question, so the roster names it.
func (m *Manager) savedQuestionLine(id string) string {
	if !m.questions.engaged() {
		return ""
	}
	open, err := m.questions.Open(m.baseCtx, id)
	if err != nil || len(open) == 0 {
		return ""
	}
	q := open[0]
	questions := make([]string, 0, len(q.Questions))
	for _, item := range busQuestions(q.Questions) {
		questions = append(questions, item.Describe())
	}
	return fmt.Sprintf("open question%s (ask_id %s): %s", questionPlace(m.questions.askInfo(q).AskOwner), q.ID, strings.Join(questions, " | "))
}

// questionPlace says who a session's open question waits for.
func questionPlace(at bus.AskOwner) string {
	switch {
	case at.Raised:
		return " you took to the user"
	case at.OwnerDue > 0:
		return " for you to handle until " + clockTime(at.OwnerDue)
	}
	return " with the user"
}

func (m *Manager) ownerSendToSession(own owner.Owner, id, text string, redirect bool) core.Result {
	return m.ownerSendCustom(own, id, text, ownerPromptCustom(own), redirect)
}

// ownerSendCustom is ownerSendToSession for a message with the given
// provenance (ownerPromptCustom, perhaps with a task). Like the user's send, a
// message to a busy session waits for its current tool batch unless redirect
// asks it to withdraw the calls not yet started.
func (m *Manager) ownerSendCustom(own owner.Owner, id, text string, custom map[string]any, redirect bool) core.Result {
	if text == "" {
		return core.ErrorResult("text is required")
	}
	if _, err := m.ownerSession(own, id); err != nil {
		return core.ErrorResult(err.Error())
	}
	if _, ok := m.Get(id); !ok {
		if _, err := m.resumeSessionValidated(id, 0, func(saved *session.Session) error {
			_, cwd, _, _ := saved.RuntimeMeta()
			if cwd == "" {
				cwd = m.workspaceRoot
			}
			return ownerTargetError(own, saved.ID, saved.Kind(), session.CodebaseKeyIn(saved.Metadata), cwd, saved.OwnerDetached())
		}); err != nil {
			// A concurrent resume may have completed between Get and
			// resumeSessionValidated. In that case the target is ready despite
			// ErrBusy and sendValidated rechecks that exact runtime below.
			if _, loaded := m.Get(id); !errors.Is(err, ErrBusy) || !loaded {
				return core.ErrorResult(fmt.Sprintf("cannot reopen session %s: %v", id, err))
			}
		}
	}
	// A session blocked on ask_user reads no steer until the question is
	// resolved, so send skips it exactly as the user's Skip does: the same
	// ResolveAskUser the UI posts (POST /api/sessions/{id}/ask), every answer
	// the '(skipped)' sentinel. Checked after the resume above: pending asks
	// live only in memory, so a just-reopened session has none.
	//
	// The message is queued before the skip: the run steps again as soon as
	// the ask resolves, so a steer queued after it could miss that step, while
	// one queued before is drained right after the skipped answer. Target
	// validation runs inside the send, so a refused send skips nothing.
	//
	// An asynchronous question blocks nothing: the session reads the message
	// and the question stays open for whoever may answer it, so send neither
	// skips nor refuses for it.
	var ask *bus.PendingAskInfo
	sess, loaded := m.Get(id)
	if afterSendSnapshot != nil {
		afterSendSnapshot(id, loaded)
	}
	if loaded {
		pending, _ := bus.QueryTyped[bus.GetPendingApproval, bus.PendingApprovalInfo](sess.runtime.Bus, bus.GetPendingApproval{})
		if pending.Ask != nil && !pending.Ask.Async {
			ask = pending.Ask
		}
	}
	// In the user's sessions the owner may not answer for them (the same
	// Origin gate as answer), so skipping is refused too, before anything is
	// queued: a message would sit unread until the user answers.
	if ask != nil && sess.Origin != "owner" {
		questions := make([]string, len(ask.Questions))
		for i, q := range ask.Questions {
			questions[i] = q.Text
		}
		return core.ErrorResult(fmt.Sprintf("session %s was started by the user and is waiting on their question (ask_id %s): %q. It already reached the user: do not ask it again with ask_user; a send would sit unread until they answer it.", id, ask.ID, strings.Join(questions, " / ")))
	}
	// A question that requires a tap can only be resolved by the human, so the
	// skip below would fail and the message would sit queued behind a session
	// that stays blocked. Refuse before queueing anything.
	if ask != nil && ask.RequiresTap {
		return core.ErrorResult(tapQuestionMessage(id, ask))
	}
	action, msgID, _, err := m.sendValidated(id, text, nil, "", "", custom, redirect, func(sess *ManagedSession) error {
		if err := ownerTargetError(own, sess.ID, sess.Kind, sess.codebaseKey, sess.CWD, sess.ownerDetached.Load()); err != nil {
			return err
		}
		if _, linking := liveTaskOf(custom); linking {
			// The task follows the reports of the runtime that accepts it to
			// the owner, whoever started it before the project had one.
			m.ensureOwnerObserver(sess)
		}
		return nil
	})
	if err != nil {
		return core.ErrorResult(fmt.Sprintf("cannot send to %s: %v", id, err))
	}
	if ask != nil {
		skip := make([]string, len(ask.Questions))
		for i := range skip {
			skip[i] = "(skipped)"
		}
		if err := sess.runtime.Bus.Execute(bus.ResolveAskUser{AskID: ask.ID, Answers: skip, Responder: ownerResponder(own)}); err != nil {
			// Only a question already resolved or withdrawn fails here; the
			// session is then moving on its own and reads the message anyway.
			return core.ErrorResult(fmt.Sprintf("cannot skip the pending question (ask_id %s) of %s: %v (it may already have been answered); your message is queued and it will read it at its next step", ask.ID, id, err))
		}
		return core.TextResult(fmt.Sprintf("Skipped the pending question (ask_id %s) and queued your message for %s.", ask.ID, id))
	}
	if action == "steer" && redirect {
		return core.TextResult(fmt.Sprintf("Queued for %s (it is working; its pending steps are withdrawn and it reads this first).", id))
	}
	if action == "steer" {
		return core.TextResult(fmt.Sprintf("Queued for %s (it is working; it will read this after its current step).", id))
	}
	return core.TextResult(fmt.Sprintf("Sent to %s (%s).", id, msgID))
}

// tapQuestionMessage tells the owner that a question needs the user's own tap
// or typed confirmation, so it asks the user instead of resending.
func tapQuestionMessage(id string, ask *bus.PendingAskInfo) string {
	questions := make([]string, len(ask.Questions))
	for i, q := range ask.Questions {
		questions[i] = q.Text
	}
	return fmt.Sprintf("session %s is waiting on a confirmation (ask_id %s) that only the user can give by tap or typed confirmation: %q. You cannot answer or skip it, and nothing was queued. It already reached the user, who answers it in that session (do not ask it again with ask_user; in their chat, or with request_call if it is urgent: a call only reaches the user, it never authorizes anything); do not resend.", id, ask.ID, strings.Join(questions, " / "))
}

// askQuestionsSuffix quotes the literal pending question of sess, if any.
func askQuestionsSuffix(sess *ManagedSession) string {
	p, _ := bus.QueryTyped[bus.GetPendingApproval, bus.PendingApprovalInfo](sess.runtime.Bus, bus.GetPendingApproval{})
	if p.Ask == nil {
		return ""
	}
	questions := make([]string, len(p.Ask.Questions))
	for i, q := range p.Ask.Questions {
		questions[i] = q.Text
	}
	return fmt.Sprintf(": %q", strings.Join(questions, " / "))
}

func (m *Manager) ownerModels(provider, query string) core.Result {
	// Match /api/models: include the latest custom overlay and live ACP catalog.
	core.LoadGlobalConfig()
	query = strings.ToLower(query)
	groups := make(map[string][]string)
	var order []string
	for _, entry := range core.ListModels() {
		model := entry.Model
		if provider != "" && !strings.EqualFold(provider, model.Provider) {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(entry.Spec()+" "+model.Name+" "+model.Provider+" "+entry.Alias), query) {
			continue
		}
		if groups[model.Provider] == nil {
			order = append(order, model.Provider)
		}
		groups[model.Provider] = append(groups[model.Provider], entry.Description())
	}
	if len(order) == 0 {
		return core.TextResult("No matching models.")
	}
	var sections []string
	for _, id := range order {
		status := "connection unknown"
		switch {
		case core.IsAgentProvider(id):
			status = "ACP, login not checked"
		case m.providerCredentialAvailable != nil:
			status = "not connected"
			if m.providerCredentialAvailable(id) {
				status = "connected"
			}
		}
		sections = append(sections, fmt.Sprintf("%s (%s):\n%s", id, status, strings.Join(groups[id], "\n")))
	}
	return core.TextResult(strings.Join(sections, "\n\n"))
}

func (m *Manager) ownerNewSession(ctx context.Context, own owner.Owner, params map[string]any) core.Result {
	cwd := getStr(params, "cwd")
	if cwd == "" {
		cwd = own.Root
	}
	if !inCodebase(own, "", cwd) {
		return core.ErrorResult(fmt.Sprintf("%s does not belong to this project", cwd))
	}
	prompt := getStr(params, "text")
	if prompt == "" {
		return core.ErrorResult("text is required: a new session needs its first instruction")
	}
	// Delegated work leaves the turn as a task that follows its session; the
	// escape is explicit, so forgetting is not an option.
	taskID, none, given, err := executionTaskParam(params)
	if err != nil {
		return core.ErrorResult(err.Error())
	}
	if !given {
		return core.ErrorResult("task is required for new: the id of the task of your checklist this session works on " +
			"(create it with tasks create first), or \"none\" if it is a question or an exploration, not a commitment")
	}
	if !none {
		if err := m.checkExecutionLink(ctx, own, taskID); err != nil {
			return core.ErrorResult(linkErrorText(taskID, err))
		}
	}
	spec := getStr(params, "model")
	if spec != "" {
		core.LoadGlobalConfig()
	}
	if err := m.daybreakUnavailable(spec); err != nil {
		return core.ErrorResult("Daybreak is not available: " + err.Error())
	}
	sess, err := m.CreateSession(CreateOpts{
		CWD:      cwd,
		Title:    getStr(params, "title"),
		Model:    spec,
		Thinking: getStr(params, "thinking"),
		Origin:   "owner",
	})
	if errors.Is(err, ErrInvalidModel) {
		return core.ErrorResult(fmt.Sprintf(`cannot create the session: %v. Use sessions with action="models" for exact specs.`, err))
	}
	if err != nil {
		return core.ErrorResult(fmt.Sprintf("cannot create the session: %v", err))
	}
	linked, custom := "", ownerPromptCustom(own)
	if !none {
		// The prompt carries the task: accepting it links the task.
		custom = withLiveTask(custom, own, taskID)
		linked = fmt.Sprintf(" It works on task #%d.", taskID)
	}
	if _, _, _, err := m.send(sess.ID, prompt, nil, "", "", custom); err != nil {
		if !none {
			return core.ErrorResult(fmt.Sprintf("session %s was created but the prompt was refused: %s", sess.ID, linkErrorText(taskID, err)))
		}
		return core.ErrorResult(fmt.Sprintf("session %s was created but the prompt was refused: %v", sess.ID, err))
	}
	return core.TextResult(fmt.Sprintf("Started session %s in %s.%s", sess.ID, cwd, linked))
}

// daybreakUnavailable explains why a Daybreak spec cannot be honoured, using
// the availability the UI reads (GET /api/sessions/{id}/daybreak): a session
// created anyway would run without the program. Non-Daybreak specs and a
// catalog not read yet pass, as in the UI.
func (m *Manager) daybreakUnavailable(spec string) error {
	if !core.DaybreakSpec(spec) {
		return nil
	}
	model, _, ok := core.ResolveModelDaybreak(spec)
	if !ok {
		return errors.New("its model is unknown to this moa")
	}
	var availability core.DaybreakAvailability
	if m.daybreakCatalog != nil {
		availability = m.daybreakCatalog()
	}
	if !availability.Transport {
		return errors.New("it needs the user's OpenAI plan login (ChatGPT), which is not the selected credential. Nothing was created; start the session with another model or tell the user")
	}
	if !availability.Sendable(model) {
		return fmt.Errorf("this account's catalog does not offer it for %s. Nothing was created; start the session with another model or tell the user", model.Name)
	}
	return nil
}

// ownerStopSession is the UI's Stop (Manager.Cancel, the path behind
// POST /api/sessions/{id}/cancel) for a session the owner started: it ends the
// current turn and leaves the session open, so a later send resumes it. Like
// close, the user's own sessions are not the owner's to direct.
func (m *Manager) ownerStopSession(own owner.Owner, id string) core.Result {
	info, err := m.ownerSession(own, id)
	if err != nil {
		return core.ErrorResult(err.Error())
	}
	if info.Origin != "owner" {
		return core.ErrorResult(fmt.Sprintf("session %s belongs to the user: you cannot stop it. Ask the user to stop it", id))
	}
	discarded, err := m.CancelWithDiscardedSteers(id, "")
	switch {
	case err == nil, errors.Is(err, errFenceNotSaved):
		msg := fmt.Sprintf("Stopped session %s: its current turn was ended. It stays open; send resumes it.", id)
		if lost := recallableSteers(discarded); len(lost) > 0 {
			msg += fmt.Sprintf(" Discarded %d queued message(s), not delivered:", len(lost))
			for _, steer := range lost {
				msg += fmt.Sprintf(" «%s»", steer.Text)
			}
			msg += "; send them again if they still apply."
		}
		if err != nil {
			msg += " Warning: " + err.Error()
		}
		return core.TextResult(msg)
	// The session is saved but not loaded: nothing is running in it.
	case errors.Is(err, errNotRunning), errors.Is(err, ErrNotFound), errors.Is(err, session.ErrNotFound):
		return core.TextResult(fmt.Sprintf("Session %s is already idle: nothing to stop.", id))
	}
	return core.ErrorResult(fmt.Sprintf("cannot stop %s: %v", id, err))
}

// ownerCloseSession is the UI's close (Manager.CloseSession) for a session the
// owner started: it unloads the session and leaves it saved. The owner directs
// only its own sessions, and CloseSession itself refuses one that is working.
func (m *Manager) ownerCloseSession(own owner.Owner, id string) core.Result {
	info, err := m.ownerSession(own, id)
	if err != nil {
		return core.ErrorResult(err.Error())
	}
	if info.Origin != "owner" {
		return core.ErrorResult(fmt.Sprintf("session %s is the user's: you cannot close it. Only sessions you started can be closed", id))
	}
	// Read before closing: the roster and the link are what the owner needs
	// to know about, and closing changes neither.
	linked := m.linkedTasksBySession(own)[id]
	if err := m.CloseSession(id); err != nil {
		switch {
		case errors.Is(err, ErrBusy):
			return core.ErrorResult(fmt.Sprintf("session %s is working (or has background work or a pending permission): it was not closed. Close it once it has stopped", id))
		case errors.Is(err, ErrNotFound), errors.Is(err, session.ErrNotFound):
			return core.ErrorResult(fmt.Sprintf("session %s not found", id))
		}
		return core.ErrorResult(fmt.Sprintf("cannot close %s: %v", id, err))
	}
	msg := fmt.Sprintf("Closed session %s. It stays saved; the user can reopen it.", id)
	for _, t := range linked {
		msg += fmt.Sprintf(" Task #%d was its work and nobody is working on it now: send it to another session with task=%d.", t.ID, t.ID)
	}
	return core.TextResult(msg)
}

// ownerSendWithTask is send, plus — when task is given — making the target
// the task's executor as it accepts the message: the link and the message are
// accepted together, or neither is.
func (m *Manager) ownerSendWithTask(ctx context.Context, own owner.Owner, params map[string]any) core.Result {
	id, text := getStr(params, "session_id"), getStr(params, "text")
	redirect := params["redirect"] == true
	taskID, none, given, err := executionTaskParam(params)
	if err != nil {
		return core.ErrorResult(err.Error())
	}
	if !given || none {
		return m.ownerSendToSession(own, id, text, redirect)
	}
	if text == "" {
		return core.ErrorResult("text is required")
	}
	if _, err := m.ownerSession(own, id); err != nil {
		return core.ErrorResult(err.Error())
	}
	if err := m.checkExecutionLink(ctx, own, taskID); err != nil {
		return core.ErrorResult(linkErrorText(taskID, err))
	}
	res := m.ownerSendCustom(own, id, text, withLiveTask(ownerPromptCustom(own), own, taskID), redirect)
	note := fmt.Sprintf(" It works on task #%d.", taskID)
	if res.IsError {
		note = fmt.Sprintf(" Task #%d was not linked to %s.", taskID, id)
	}
	if n := len(res.Content); n > 0 {
		res.Content[n-1].Text += note
	}
	return res
}

// afterSendSnapshot is a test seam right after the sessions tool's send reads
// whether its target is loaded. Nil in production.
var afterSendSnapshot func(id string, loaded bool)

// ensureOwnerObserver gives a loaded child that predates its project's owner
// the observer that reports its turns, so the owner hears of a task it hands
// to it (a saved child gets one when it is resumed). Idempotent. The caller
// holds sess.lifecycle for reading: taking it again here could deadlock
// behind a waiting writer.
func (m *Manager) ensureOwnerObserver(sess *ManagedSession) {
	if sess.closing.Load() || sess.Kind == session.KindOwner {
		return
	}
	m.ownerObserverInstall.Lock()
	defer m.ownerObserverInstall.Unlock()
	sess.mu.Lock()
	installed := sess.ownerObserver != nil
	sess.mu.Unlock()
	if !installed {
		m.subscribeOwnerReports(sess, false)
	}
}

// linkErrorText says why a task cannot follow a session and how to fix it.
func linkErrorText(id int64, err error) string {
	if errors.Is(err, tasks.ErrNotFound) {
		return fmt.Sprintf("task #%d is not on your checklist: pass the id of one of your open tasks (tasks list), create it with tasks create, or pass task=\"none\" if this is not a commitment", id)
	}
	return strings.TrimPrefix(err.Error(), tasks.ErrInvalid.Error()+": ")
}

func ownerResponder(own owner.Owner) askuser.Responder {
	return askuser.Responder{Kind: askuser.ResponderOwner, ID: own.ID, Name: own.Name}
}

func ownerPromptCustom(own owner.Owner) map[string]any {
	return map[string]any{"source": "owner", "owner_id": own.ID, "owner_name": own.Name}
}

// ownerAnsweredText is what answering returns. A report the session wrote
// before the answer (its turn ended "waiting on" the question) can still
// arrive after this; owners read it as news and sent the answer again.
func ownerAnsweredText(askID, id string) string {
	return fmt.Sprintf("Answered %s in session %s. It has the answer now and continues on its own. "+
		"A report it wrote before this answer may still arrive: do not resend the answer.", askID, id)
}

// ownerHandles says whether the questions of session id are own's to answer or
// to take to the user: it started the session, still follows it, and may
// answer on this project.
func (m *Manager) ownerHandles(own owner.Owner, id string) error {
	if !own.AnswerAsks {
		return errors.New("you are not allowed to answer questions for the user on this project")
	}
	info, err := m.ownerSession(own, id)
	if err != nil {
		return err
	}
	if info.Origin != "owner" {
		return errors.New("This session is the user's: do not answer for them, and do not ask it again with ask_user: it already reached the user. At most, say in your message what you would answer, citing the session id.") //nolint:staticcheck,revive // it is a message to the model
	}
	return nil
}

// ownerAnswerAsk answers a child's ask_user. It is gated on the owner's
// answer_asks flag, and never touches permissions: answering a question the
// book already answers is delegation, approving an action is not.
func (m *Manager) ownerAnswerAsk(own owner.Owner, id, askID string, answers []string) core.Result {
	if askID == "" {
		return core.ErrorResult("ask_id is required")
	}
	if err := m.ownerHandles(own, id); err != nil {
		return core.ErrorResult(err.Error())
	}
	sess, ok := m.Get(id)
	if !ok {
		// A saved session cannot be blocked, but it can hold a durable question:
		// the store accepts the answer and the session is woken from there.
		if !m.questions.engaged() {
			return core.ErrorResult(fmt.Sprintf("session %s is not loaded; it cannot be waiting on a question", id))
		}
		if err := m.questions.Answer(m.baseCtx, id, askID, answers, ownerResponder(own)); err != nil {
			if errors.Is(err, tasks.ErrQuestionNotFound) {
				return core.ErrorResult(fmt.Sprintf("session %s is not loaded and has no question %s", id, askID))
			}
			if errors.Is(err, tasks.ErrRaisedToUser) {
				return core.ErrorResult(fmt.Sprintf("cannot answer %s: %v", askID, err))
			}
			if errors.Is(err, errFenceBarred) {
				return core.ErrorResult(fmt.Sprintf("cannot answer %s yet: the last Stop of session %s is not saved; try again in a moment", askID, id))
			}
			return core.ErrorResult(fmt.Sprintf("cannot answer %s: %v (it may already have been answered)", askID, err))
		}
		return core.TextResult(ownerAnsweredText(askID, id))
	}
	if err := sess.runtime.Bus.Execute(bus.ResolveAskUser{AskID: askID, Answers: answers, Responder: ownerResponder(own)}); err != nil {
		if errors.Is(err, errFenceBarred) {
			return core.ErrorResult(fmt.Sprintf("cannot answer %s yet: the last Stop of session %s is not saved; try again in a moment", askID, id))
		}
		if errors.Is(err, tasks.ErrRaisedToUser) {
			return core.ErrorResult(fmt.Sprintf("cannot answer %s: %v", askID, err))
		}
		if errors.Is(err, askuser.ErrRequiresTap) {
			return core.ErrorResult(fmt.Sprintf("cannot answer %s: it needs a confirmation that only the user can give by tap or typed confirmation%s. It already reached the user, who answers it in session %s (do not ask it again with ask_user; in their chat, or with request_call if it is urgent: a call only reaches the user, it never authorizes anything); do not resend.", askID, askQuestionsSuffix(sess), id))
		}
		// The user may have answered it in the UI first; the approval manager
		// forgets a resolved ask, so this is the same error as an unknown one.
		return core.ErrorResult(fmt.Sprintf("cannot answer %s: %v (it may already have been answered)", askID, err))
	}
	return core.TextResult(ownerAnsweredText(askID, id))
}

// withQuotas appends the cached quota line to a successful result. It reads
// memory only, so it can never delay list or new.
func withQuotas(m *Manager, res core.Result) core.Result {
	if res.IsError {
		return res
	}
	for i, c := range res.Content {
		if c.Type == "text" {
			res.Content[i].Text = m.withQuotasLine(c.Text)
			break
		}
	}
	return res
}
