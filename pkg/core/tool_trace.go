package core

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
)

const (
	permissionDenied   = "Error: Permission denied: "
	permissionFeedback = "Permission feedback: "
	// The two secret prompts (command and browser) share this opening.
	secretDenied = "Error: The user denied the request;"
)

// toolTrace is the line that replaces an old call and its result. Questions
// (including legacy blocking answers), assignments and task writes may be the
// only copy of a constraint, or of the ID returned on creation, so those
// exchanges stay literal. So does what a person said at a permission prompt.
// Reads and listings are recoverable by ID.
func toolTrace(c Content, r Message) string {
	action, _ := c.Arguments["action"].(string)
	keep := false
	switch c.ToolName {
	case "ask_user", "request_call", "converse", "subagent", "subagent_steer":
		keep = true
	case "tasks":
		// tasks get returns the thread and completion note. Don't copy
		// every progress log back into the context.
		keep = action == "create" || action == "ask" || action == "send" || action == "update" || action == "claim"
	case "sessions":
		// The prompt itself is also a message in the child. Keep the
		// receipt: it names the new session, linked task, pending question
		// or refusal. A send is not evidence that the child received it.
		keep = action == "answer" || r.IsError
		if action == "send" && (len(r.Content) == 0 || !strings.HasPrefix(r.Content[0].Text, "Sent to ")) {
			// A queued steer may not have reached the child's transcript.
			keep = true
		}
	}
	media := resultMedia(r)
	if keep {
		// Optional tool parameters often arrive as empty placeholders. Keep
		// explicit booleans, numbers and nested values (e.g. answer options).
		argsMap := maps.Clone(c.Arguments)
		for k, v := range argsMap {
			if v == nil || v == "" {
				delete(argsMap, k)
			}
		}
		args, _ := json.Marshal(argsMap)
		text := c.ToolName + " " + string(args)
		for _, b := range r.Content {
			if b.Type == "text" {
				text += " → " + b.Text
			}
		}
		if r.IsError && !strings.HasPrefix(firstText(r), "Error: ") {
			text += " · ERROR"
		}
		return text + mediaNote(c, media)
	}
	var fields []string
	for _, key := range []string{"action", "path", "id", "job_id", "session_id", "title", "to", "query", "command", "url", "name"} {
		v := c.Arguments[key]
		if v == nil || v == "" {
			continue
		}
		if key == "path" && media != "" {
			// The path is the only way back to the image: not even its
			// whitespace may change.
			fields = append(fields, fmt.Sprint(v))
			continue
		}
		limit := 40
		if key == "command" || key == "title" {
			limit = 60
		}
		fields = append(fields, clipTrace(fmt.Sprint(v), limit))
	}
	trace := c.ToolName
	if len(fields) > 0 {
		trace += " " + strings.Join(fields, " ")
	}
	text := firstText(r)
	if deniedResult(c, r) {
		return trace + " → " + text + mediaNote(c, media)
	}
	if c.ToolName == "sessions" && (action == "new" || action == "send" || action == "close" || action == "stop") {
		for _, b := range r.Content {
			if b.Type == "text" {
				trace += " · " + b.Text
			}
		}
		return trace + mediaNote(c, media)
	}
	output, feedback := splitFeedback(text)
	if r.IsError {
		trace += " · ERROR"
	}
	if outcome := toolOutcome(c, output); outcome != "" {
		trace += " · " + outcome
	}
	trace += mediaNote(c, media)
	if feedback != "" {
		trace += " → " + feedback
	}
	return trace
}

// toolTraceHuman reports whether the exchange carries a person's decision or
// words, which no re-run can reproduce. Refusals by policy, by the evaluator
// or by a stopped run are not a person's answer.
func toolTraceHuman(c Content, r Message) bool {
	if c.ToolName == "ask_user" || c.ToolName == "request_call" {
		return true
	}
	text := firstText(r)
	if !deniedResult(c, r) {
		_, feedback := splitFeedback(text)
		return feedback != ""
	}
	reason, ok := strings.CutPrefix(text, permissionDenied)
	if !ok {
		return true
	}
	switch reason {
	case "denied by policy", "denied by AI evaluator", "cancelled",
		"not executed: the user stopped the session before approving it.",
		"denied: no interactive approval available (headless mode). Add to permissions.allow to auto-approve.":
		return false
	}
	return true
}

func deniedResult(c Content, r Message) bool {
	if !r.IsError {
		return false
	}
	text := firstText(r)
	if strings.HasPrefix(text, permissionDenied) || strings.HasPrefix(text, "Permission denied: ") {
		return true
	}
	return (c.ToolName == "run_with_secret" || c.ToolName == "browser_fill_secret") && strings.HasPrefix(text, secretDenied)
}

// splitFeedback separates the note a person left when approving a call. The
// agent appends it to the first text block, or as the only one.
func splitFeedback(text string) (output, feedback string) {
	if strings.HasPrefix(text, permissionFeedback) {
		return "", text
	}
	if i := strings.LastIndex(text, "\n\n"+permissionFeedback); i >= 0 {
		return text[:i], text[i+2:]
	}
	return text, ""
}

// toolOutcome is the part of an ordinary result that later turns depend on:
// the ID of a job that may still be running, its last known state, or a
// failing exit code (which bash does not report as an error).
func toolOutcome(c Content, output string) string {
	first, rest, _ := strings.Cut(output, "\n")
	switch c.ToolName {
	case "bash":
		if c.Arguments["async"] == true && strings.HasPrefix(first, "Job ID: ") {
			return first + " (started in background)"
		}
		last := output[strings.LastIndex(output, "\n")+1:]
		if strings.HasPrefix(last, "Exit code: ") {
			return clipTrace(last, 40)
		}
	case "load_skill":
		// A forked skill launches a subagent.
		if strings.HasPrefix(first, "Job ID: ") && strings.HasPrefix(rest, "Subagent ") {
			return first + " (started in background)"
		}
	case "bash_status", "bash_wait", "bash_cancel", "subagent_status", "subagent_wait", "subagent_cancel":
		return clipTrace(first, 120)
	}
	return ""
}

// resultMedia names the first binary block of a result, if any.
func resultMedia(r Message) string {
	for _, b := range r.Content {
		if b.Type == "image" || b.Type == "document" {
			return b.Type
		}
	}
	return ""
}

// mediaNote corrects the general "use history" instruction: history returns
// only a placeholder for binary content.
func mediaNote(c Content, media string) string {
	if media == "" {
		return ""
	}
	if path, _ := c.Arguments["path"].(string); path != "" {
		return " · " + media + " not in history: read the path again"
	}
	return " · " + media + " not in history"
}

func firstText(r Message) string {
	for _, b := range r.Content {
		if b.Type == "text" {
			return b.Text
		}
	}
	return ""
}

func clipTrace(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	if chars := []rune(s); len(chars) > limit {
		return string(chars[:limit-1]) + "…"
	}
	return s
}
