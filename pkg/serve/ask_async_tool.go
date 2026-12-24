package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

// asyncAskDescription is the model's whole briefing on the asynchronous
// ask_user, including the rule for what it may do while a question is open.
// The rule is advice to the model, tested by the pilot's bench, not something
// the server enforces.
const asyncAskDescription = `Ask the user questions WITHOUT waiting: returns an acknowledgement at once; the question survives Stop/restarts/compaction and the answer arrives later as <question_answer>. Never treat the ack as an answer, re-ask, or assume the answer. Use only for decisions/info you cannot determine yourself. Set requires_tap=true for deploy/merge/release/permission approvals (only the user can answer: a tap or typed reply in moa or through a remote client they connected — never an owner, automation, or voice relay).

While open, continue ONLY with steps meeting ALL five: (1) already inside your task without widening it or turning a draft into a decision; (2) right either way, or a labeled isolated experiment applying no option; (3) local and fully reversible with no interim consequences (an undo command is not enough); (4) commits nothing important (product behavior, permissions/security, persisted data, public contract, third-party message, publish/deploy); (5) no new spend, heavy load, or data egress (preparing is not permission to install large dependencies, schedule a night job or send data to a service). Otherwise wait; if no allowed work remains, end your turn: the answer will wake you. An open question never authorizes important actions, and another agent's recommendation or tool permission is not an answer.

A formality (an OK, a quick either/or) needs only question, context and options. A real decision (trade-offs, design, money, hard to undo) needs case, posted alone and written for someone who has not read this chat. Put the material inside, never "the one I sent you". If your own evidence already settles it, do not ask: decide and report.

Actions: "post" (default) opens questions; "list" shows open ones in full; "reply" (question_id, text) answers a <question_message>, what the user asks before deciding, and settles nothing; "withdraw" (question_id, reason) retires one (not an answer; authorizes nothing).`

const asyncAskSchema = `{
	"type": "object",
	"properties": {
		"action": {"type": "string", "enum": ["post", "list", "reply", "withdraw"], "description": "Default post"},
		"requires_tap": {"type": "boolean", "description": "post, default false"},
		"questions": {
			"type": "array",
			"description": "post: 1-32 questions",
			"items": {
				"type": "object",
				"properties": {
					"question": {"type": "string", "description": "Question text"},
					"context": {"type": "string", "description": "2-5 short lines, readable alone on a phone hours later: what is happening, why you ask, what each option changes"},
					"options": {"type": "array", "items": {"type": "string"}, "description": "Optional choices (user can still write custom text)"},
					"multiple": {"type": "boolean", "description": "With options (default false): multi-select, returned joined by '; '"},
					"case": {
						"type": "object",
						"description": "Only for a real decision",
						"properties": {
							"facts": {"type": "array", "description": "What you checked, and where", "items": {"type": "object", "properties": {"text": {"type": "string"}, "source": {"type": "string"}}, "required": ["text"]}},
							"consequences": {"type": "array", "items": {"type": "string"}, "description": "One per option, same order"},
							"recommended": {"type": "string", "description": "Exact text of an option"},
							"why": {"type": "string", "description": "Why that one"},
							"if_no_answer": {"type": "string", "description": "What happens then"},
							"material": {"type": "array", "description": "Files are copied now", "items": {"type": "object", "properties": {
								"kind": {"type": "string", "enum": ["images", "page", "comparison"]},
								"title": {"type": "string"},
								"images": {"type": "array", "items": {"type": "object", "properties": {"path": {"type": "string"}, "name": {"type": "string"}, "caption": {"type": "string"}}, "required": ["path"]}},
								"path": {"type": "string", "description": "page: self-contained HTML file"},
								"columns": {"type": "array", "items": {"type": "string"}, "description": "comparison: 2-3"},
								"rows": {"type": "array", "items": {"type": "object", "properties": {"label": {"type": "string"}, "values": {"type": "array", "items": {"type": "string"}, "description": "One per column"}, "better": {"type": "string", "description": "Exact text of the better column"}}, "required": ["label", "values"]}},
								"note": {"type": "string"}
							}, "required": ["kind", "title"]}}
						}
					}
				},
				"required": ["question"]
			}
		},
		"replaces": {"type": "string", "description": "post: open question ID this is a new version of (facts changed)"},
		"question_id": {"type": "string", "description": "reply/withdraw: open question ID"},
		"text": {"type": "string", "description": "reply: short and plain"},
		"reason": {"type": "string", "description": "withdraw: why it is no longer needed"}
	}
}`

// asyncAskCallNote and asyncAskCallProperty add call_after_minutes to an
// owner's ask_user.
const asyncAskCallNote = `

call_after_minutes (post only, real urgency blocking important work — never default): call the user once if still unanswered after N minutes (respects call hours/level). Alerts only; authorizes nothing and requires_tap still needs a tap.`

const asyncAskCallProperty = `"call_after_minutes": {"type": "integer", "minimum": 5, "maximum": 240, "description": "post, urgent only: call if unanswered after N min (5-240)"},`

// raiseNote and raiseProperty add for_question to an owner's ask_user.
const raiseNote = `

You may have up to 5 questions open, each about a different matter. for_question (post only) takes a session's question to the user in YOUR words: write it for someone who has not read the brief, without its jargon. Their answer reaches you and that session at once, and closes both: do not relay it. Until then you cannot answer either; withdraw yours if the user need not decide.`

const raiseProperty = `"for_question": {"type": "string", "description": "post: ID of your session's question this one takes to the user"},`

// newAsyncAskTool is ask_user for a session that posts durable questions. The
// session is looked up when the tool runs: the tool is registered before it
// exists.
//
// An owner's own conversation also gets call_after_minutes: only owners call.
// Other sessions keep the tool exactly as it was.
func (m *Manager) newAsyncAskTool(sessionID string, session func() *ManagedSession, ownerSession bool) core.Tool {
	description, schema := asyncAskDescription, asyncAskSchema
	if ownerSession {
		description += raiseNote + asyncAskCallNote
		schema = strings.Replace(schema, `"question_id": {`, raiseProperty+`
		`+asyncAskCallProperty+`
		"question_id": {`, 1)
	}
	return core.Tool{
		Name:        "ask_user",
		Description: description,
		Parameters:  json.RawMessage(schema),
		Effect:      core.EffectInteractive,
		Execute: func(ctx context.Context, params map[string]any, _ func(core.Result)) (core.Result, error) {
			sess := session()
			if sess == nil || m.questions == nil {
				return core.ErrorResult(errQuestionsUnavailable.Error()), nil
			}
			action, _ := params["action"].(string)
			switch action {
			case "", "post":
				return m.questions.post(ctx, sess, params, ownerSession), nil
			case "list":
				return m.questions.list(ctx, sess), nil
			case "reply":
				return m.questions.reply(ctx, sess, params), nil
			case "withdraw":
				return m.questions.withdraw(ctx, sess, params), nil
			}
			return core.ErrorResult(fmt.Sprintf("unknown action %q: use post, list, reply or withdraw", action)), nil
		},
	}
}

// post commits a question and acknowledges it. The order is the contract:
// the origin (the assistant message holding this call) is saved first, so a
// question never exists without the call that posted it; then the question
// commits with the acknowledgement it will return; only then is it announced.
// A crash anywhere leaves either nothing, or a question whose acknowledgement
// the next load reproduces from the row.
func (q *questionService) post(ctx context.Context, sess *ManagedSession, params map[string]any, ownerSession bool) core.Result {
	questions, err := askuser.ParseCases(params)
	if err != nil {
		return core.ErrorResult(err.Error())
	}
	requiresTap, _ := params["requires_tap"].(bool)
	var callDue int64
	if ownerSession {
		after, err := parseCallAfterMinutes(params)
		if err != nil {
			return core.ErrorResult(err.Error())
		}
		callDue = q.m.questionCallDue(sess.ID, requiresTap, after)
	}
	post := questionPost{questions: questions, requiresTap: requiresTap, tool: tasks.OriginAskUser, callDue: callDue, ack: openAck}
	post.replaces, _ = params["replaces"].(string)
	if ownerSession {
		post.maxOpen = maxOwnerQuestions
		post.raises, _ = params["for_question"].(string)
	}
	return q.postQuestions(ctx, sess, post)
}

// questionPost is one durable post: tool names its origin and ack builds what
// the call returns, stored with the row so a recovered call returns the same
// thing. callDue, when not zero, is when the question escalates to a call if
// it is still open then (question_calls.go). replaces, when set, is the
// session's open question this one is a new version of, and raises the
// question of one of the owner's sessions that it takes to the user.
type questionPost struct {
	questions        []askuser.Question
	replaces, raises string
	requiresTap      bool
	tool             string
	callDue          int64
	maxOpen          int
	ack              func(id string) tasks.QuestionAck
}

// postQuestions is the durable post shared by ask_user and request_call's
// written fallback.
func (q *questionService) postQuestions(ctx context.Context, sess *ManagedSession, post questionPost) core.Result {
	questions, replaces := post.questions, post.replaces
	callID := core.ToolCallIDFromContext(ctx)
	if callID == "" {
		callID = newInvocationID()
	}
	msgID := core.ToolCallMessageIDFromContext(ctx)

	// A new version of a question that raises another raises it too.
	raises := post.raises
	if raises == "" && replaces != "" {
		if old, err := q.repo.GetQuestion(ctx, replaces); err == nil && old.SessionID == sess.ID {
			raises = old.Raises
		}
	}
	original, err := tasks.Question{}, error(nil)
	if raises != "" {
		if original, err = q.repo.GetQuestion(ctx, raises); err != nil {
			res, _ := raiseError(raises, tasks.ErrQuestionNotFound)
			return res
		}
	}
	unlock := q.lockBoth(sess.ID, original.SessionID)
	defer unlock()

	// A retry of the same invocation gets the same acknowledgement.
	if prior, ok, err := q.repo.QuestionByInvocation(ctx, sess.ID, msgID, callID); err != nil {
		return core.ErrorResult("could not read the session's questions: " + err.Error())
	} else if ok {
		return ackResult(prior.Ack)
	}
	if err := sess.runtime.CheckpointAcknowledged(ctx); err != nil {
		return core.ErrorResult("The conversation could not be saved, so the question was not posted: " + err.Error())
	}
	if q.hooks.afterCheckpoint != nil {
		q.hooks.afterCheckpoint()
	}
	// Delete settles the session's questions a last time under this same lock
	// (questionService.deleted): a post after that must not leave a question
	// nobody can ever answer, and one before it is settled by it.
	if _, gone := q.gone.Load(sess.ID); gone {
		return core.ErrorResult("The session was deleted, so the question was not posted.")
	}
	// Under the lock a detach takes, so it cannot come between this and the post.
	var raisedBy string
	if raises != "" {
		own, err := q.m.callingOwner(sess.ID)
		if err == nil {
			err = q.m.ownerHandles(own, original.SessionID)
		}
		if err != nil {
			return core.ErrorResult(fmt.Sprintf("Not posted: question %s is not yours to take to the user (%v).", raises, err))
		}
		raisedBy = own.ID
	}
	// What cannot be posted copies nothing. The insert below decides for real.
	if open, err := q.Open(ctx, sess.ID); err == nil && len(open) >= max(post.maxOpen, 1) &&
		!slices.ContainsFunc(open, func(o tasks.Question) bool { return o.ID == replaces }) {
		return q.tooManyOpen(open)
	}
	discard, err := q.m.copyCaseMaterial(sess, questions)
	if err != nil {
		return core.ErrorResult("The question was not posted: " + err.Error())
	}
	id := tasks.NewQuestionID()
	question := tasks.Question{
		ID: id, SessionID: sess.ID, OriginMsgID: msgID, OriginToolCallID: callID, OriginTool: post.tool,
		Questions: questions, RequiresTap: post.requiresTap, Ack: post.ack(id), CallDueAt: post.callDue,
	}
	opts := tasks.PostOptions{Replaces: replaces, Raises: raises, OwnerID: raisedBy, MaxOpen: post.maxOpen}
	if own, ok := q.m.questionHandler(sess); ok {
		question.OwnerID, question.OwnerState = own.ID, tasks.OwnerHeld
	}
	stored, existed, err := q.repo.PostQuestion(ctx, question, opts)
	if err != nil || existed {
		discard()
	}
	if err != nil && post.raises != "" && replaces == "" {
		if res, ok := raiseError(post.raises, err); ok {
			return res
		}
	}
	var open *tasks.ErrQuestionOpen
	var conflict *tasks.ErrQuestionConflict
	switch {
	case errors.As(err, &open):
		all, err := q.Open(ctx, sess.ID)
		if err != nil || len(all) == 0 {
			all = []tasks.Question{{ID: open.ID, AskedAt: q.m.clock.Now().UnixMilli()}}
		}
		return q.tooManyOpen(all)
	case replaces != "" && errors.Is(err, tasks.ErrQuestionNotFound):
		return core.ErrorResult(fmt.Sprintf("This session has no question %s to replace.", replaces))
	case errors.As(err, &conflict) && conflict.State == tasks.QuestionAnswered:
		return core.ErrorResult(fmt.Sprintf("Question %s is already answered, so nothing was posted; its answer arrives as a question_answer event.", replaces))
	case errors.As(err, &conflict):
		return core.ErrorResult(fmt.Sprintf("Question %s is already %s, so nothing was posted. If you still need to ask, post without replaces.", replaces, conflict.State))
	case err != nil:
		return core.ErrorResult("The question could not be saved, so it was not posted: " + err.Error())
	}
	if q.hooks.afterCommit != nil {
		q.hooks.afterCommit()
	}
	if !existed {
		if replaces != "" {
			// Its call, if ringing, is about a version nobody can answer now.
			if old, err := q.repo.GetQuestion(ctx, replaces); err == nil {
				q.m.withdrawQuestionCall(old)
			}
			q.retire(sess.ID, replaces)
		}
		q.project(sess, stored, true)
		// It announces the question, shows the other half of a pair and sleeps
		// no longer than this one may wait.
		q.m.planner.nudge()
	}
	return ackResult(stored.Ack)
}

// tooManyOpen refuses a post from a session at its bound, with what it has
// open and since when: one of them goes first.
func (q *questionService) tooManyOpen(open []tasks.Question) core.Result {
	if len(open) == 1 {
		return core.ErrorResult(fmt.Sprintf("This session already has an open question (%s). Wait for its answer, put a new version in its place with replaces, or withdraw it with action \"withdraw\" if you no longer need it; do not post another meanwhile.", open[0].ID))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Not posted: you already have %d questions open, the most the user is asked at once. Withdraw one that no longer matters, or put this one in its place with replaces:", len(open))
	for _, question := range open {
		age := q.m.clock.Now().Sub(time.UnixMilli(question.AskedAt)).Round(time.Minute)
		fmt.Fprintf(&b, "\n- %s (open for %s): %s", question.ID, ageText(age), cutText(oneLineTitle(strings.Join(questionTexts(question), " ")), 400))
	}
	return core.ErrorResult(b.String())
}

// ageText is an age rounded to the minute, in words.
func ageText(age time.Duration) string {
	if age < time.Minute {
		return "less than a minute"
	}
	return strings.TrimSuffix(age.String(), "0s")
}

func ackResult(ack tasks.QuestionAck) core.Result {
	res := core.TextResult(ack.Text)
	if len(ack.Custom) > 0 {
		res.Custom = make(map[string]any, len(ack.Custom))
		for k, v := range ack.Custom {
			res.Custom[k] = v
		}
	}
	return res
}

func (q *questionService) list(ctx context.Context, sess *ManagedSession) core.Result {
	open, err := q.Open(ctx, sess.ID)
	if err != nil {
		return core.ErrorResult("could not read the session's questions: " + err.Error())
	}
	if len(open) == 0 {
		res := core.TextResult("No open questions.")
		res.Custom = map[string]any{"questions": []any{}}
		return res
	}
	var b strings.Builder
	items := make([]any, 0, len(open))
	fmt.Fprintf(&b, "Open questions (%d):", len(open))
	for _, question := range open {
		asked := time.UnixMilli(question.AskedAt).UTC().Format(time.RFC3339)
		tap := ""
		if question.RequiresTap {
			tap = ", requires the user's own tap"
		}
		tap += askedAge(q.m.clock.Now().Sub(time.UnixMilli(question.AskedAt)))
		if question.Raises != "" {
			tap += ", for a session's question " + question.Raises
		}
		fmt.Fprintf(&b, "\n- %s (asked %s%s)", question.ID, asked, tap)
		texts := make([]any, len(question.Questions))
		for i, item := range question.Questions {
			texts[i] = item.Text
		}
		thread, err := q.repo.QuestionThread(ctx, question.ID)
		if err != nil {
			return core.ErrorResult("could not read what was said about a question: " + err.Error())
		}
		b.WriteString(cutText(questionDetail(question), maxListedQuestionBytes))
		tail, omitted := threadTail(thread, maxThreadListedBytes)
		if omitted > 0 {
			fmt.Fprintf(&b, "\n  (%d earlier messages about it are in this conversation)", omitted)
		}
		for _, msg := range tail {
			who := "You replied"
			if msg.Role == tasks.QuestionRoleUser {
				who = "The user asked"
			}
			fmt.Fprintf(&b, "\n  %s: %s", who, oneLineTitle(msg.Body))
		}
		items = append(items, map[string]any{"id": question.ID, "requires_tap": question.RequiresTap, "asked_at": asked, "questions": texts})
	}
	res := core.TextResult(b.String())
	res.Custom = map[string]any{"questions": items}
	return res
}

// maxListedQuestionBytes bounds what list says of one invocation's questions.
const maxListedQuestionBytes = 24 << 10

// questionDetail is a question as list gives it back: all the user sees, so
// the agent can talk about it after its own call was compacted away.
func questionDetail(question tasks.Question) string {
	var b strings.Builder
	for _, item := range question.Questions {
		fmt.Fprintf(&b, "\n  Q: %s", oneLineTitle(item.Text))
		if item.Context != "" {
			fmt.Fprintf(&b, "\n  Context: %s", oneLineTitle(item.Context))
		}
		for _, option := range item.Options {
			fmt.Fprintf(&b, "\n  Option: %s", oneLineTitle(option))
		}
		if item.Case != nil {
			enc := json.NewEncoder(&b)
			enc.SetEscapeHTML(false)
			b.WriteString("\n  Case: ")
			_ = enc.Encode(item.Case) // a strings.Builder does not fail
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// cutText is s, or as much of it as fits in max bytes and a note.
func cutText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return strings.ToValidUTF8(s[:max], "") + " …(cut: too long to list)"
}

func (q *questionService) withdraw(ctx context.Context, sess *ManagedSession, params map[string]any) core.Result {
	id, _ := params["question_id"].(string)
	if id == "" {
		return core.ErrorResult("withdraw needs question_id")
	}
	reason, _ := params["reason"].(string)
	question, err := q.Withdraw(ctx, sess.ID, id, reason)
	var conflict *tasks.ErrQuestionConflict
	switch {
	case err == nil:
		text := fmt.Sprintf("Question %s withdrawn. It is not an answer and authorizes nothing.", id)
		if question.Raises != "" {
			if original, err := q.repo.GetQuestion(ctx, question.Raises); err == nil && original.State == tasks.QuestionOpen {
				text += fmt.Sprintf(" Question %s of session %s, which it was for, is still open", original.ID, original.SessionID)
				if original.OwnerState == tasks.OwnerHeld {
					text += " and yours again: answer it or take it to the user before " + clockTime(original.OwnerAt) + ", when it goes to them as written."
				} else {
					text += " and is now with the user as written."
				}
			}
		}
		return core.TextResult(text)
	case errors.Is(err, tasks.ErrQuestionNotFound):
		return core.ErrorResult(fmt.Sprintf("This session has no question %s.", id))
	case errors.As(err, &conflict) && conflict.State == tasks.QuestionAnswered:
		return core.TextResult(fmt.Sprintf("Question %s is already answered; its answer arrives as a question_answer event.", id))
	case errors.As(err, &conflict):
		return core.TextResult(fmt.Sprintf("Question %s is already %s.", id, conflict.State))
	}
	return core.ErrorResult("could not withdraw the question: " + err.Error())
}
