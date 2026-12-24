package recall

import (
	"fmt"
	"sort"
	"strings"

	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/core"
)

// Bounds on what one document keeps.
const (
	scentValueMax   = 300
	scentMax        = 2 << 10
	subagentScent   = 4 << 10
	maxBodyBytes    = 64 << 10
	sourceNameBytes = 64
)

// skippedSources are user-role messages moa writes for itself: copies of
// state, compaction prompts, secret batches. None is something said.
var skippedSources = map[string]bool{
	"prepare_compact":         true,
	core.SourceForYouSnapshot: true,
	"secret_batch":            true,
	"doom_loop_nudge":         true,
	"compaction_notice":       true,
	"budget_notice":           true,
	"stop_hook":               true,
	"provider_wait":           true,
	"retry_after":             true,
}

// echoTools return copies of other text. Indexing their calls or results would
// make every search find the searches before it.
var echoTools = map[string]bool{
	"recall": true, "history": true, "read_session": true, "sessions": true,
	"book": true, "memory": true, "moa_docs": true,
}

// scentKeys are the arguments of a tool call that say what it touched.
var scentKeys = []string{"path", "file_path", "paths", "pattern", "glob", "query", "command", "url", "cwd"}

func sourceOf(m *Message) string {
	s, _ := m.Custom["source"].(string)
	return s
}

// readable reports whether read and around may show a message at all.
func readable(m *Message) bool {
	return m.Role != "user" || !skippedSources[sourceOf(m)]
}

// sessionDocs projects a session's current branch to its documents.
func sessionDocs(t *Transcript) []doc {
	var out []doc
	for i := range t.Messages {
		m := &t.Messages[i]
		d, ok := messageDoc(m)
		if !ok {
			continue
		}
		d.DocID = m.ID
		d.Seq = i + 1
		d.TS = m.TS.Unix()
		d.Body = clean(d.Body, maxBodyBytes)
		d.Scent = clean(d.Scent, scentMax)
		if d.Body == "" && d.Scent == "" {
			continue
		}
		out = append(out, d)
	}
	return out
}

func messageDoc(m *Message) (doc, bool) {
	if m.ID == "" {
		return doc{}, false
	}
	switch m.Role {
	case "compaction":
		return doc{Role: "compaction", Author: "compaction summary", Body: m.Text, Scent: strings.Join(m.ModifiedFiles, "\n")}, true
	case "user":
		src := sourceOf(m)
		if skippedSources[src] {
			return doc{}, false
		}
		if src == "question_answer" {
			return doc{Role: "ask_user", Author: responderLabel(m.Custom), Body: m.Text}, true
		}
		return doc{Role: "user", Author: authorOf(m), Body: withMedia(m)}, true
	case "assistant":
		var body []string
		if m.Text != "" {
			body = append(body, m.Text)
		}
		var scent []string
		for _, c := range m.Calls {
			if c.Name == "ask_user" {
				body = append(body, "ask_user: "+strings.Join(stringsIn(c.Args), " · "))
				continue
			}
			if echoTools[c.Name] {
				continue
			}
			scent = append(scent, callScent(c))
		}
		return doc{Role: "assistant", Author: "assistant", Body: strings.Join(body, "\n"), Scent: strings.Join(scent, "\n")}, true
	case "tool_result":
		if m.ToolName != "ask_user" {
			return doc{}, false
		}
		return doc{Role: "ask_user", Author: responderLabel(m.Custom), Body: m.Text}, true
	}
	return doc{}, false
}

func withMedia(m *Message) string {
	if len(m.Media) == 0 {
		return m.Text
	}
	return strings.TrimSpace(m.Text + "\n" + strings.Join(m.Media, " "))
}

// callScent is a call's tool name and the arguments that say what it touched.
func callScent(c ToolCall) string {
	parts := []string{c.Name}
	for _, k := range scentKeys {
		v, ok := c.Args[k]
		if !ok {
			continue
		}
		for _, s := range stringsIn(v) {
			parts = append(parts, clip(s, scentValueMax))
		}
	}
	return strings.Join(parts, " ")
}

// stringsIn collects the string values of a decoded JSON value, maps in key
// order so the result is deterministic.
func stringsIn(v any) []string {
	switch x := v.(type) {
	case string:
		if x == "" {
			return nil
		}
		return []string{x}
	case []any:
		var out []string
		for _, e := range x {
			out = append(out, stringsIn(e)...)
		}
		return out
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var out []string
		for _, k := range keys {
			out = append(out, stringsIn(x[k])...)
		}
		return out
	}
	return nil
}

// subagentDoc is the one document a subagent contributes: what it was asked,
// what it answered, and the scent of what it touched.
func subagentDoc(r *SubagentRun) doc {
	var body strings.Builder
	body.WriteString("Task: ")
	body.WriteString(r.Task)
	if r.Result != "" {
		body.WriteString("\n\nResult: ")
		body.WriteString(r.Result)
	}
	if r.Error != "" {
		body.WriteString("\n\nError: ")
		body.WriteString(r.Error)
	}
	seen := map[string]bool{}
	var scent []string
	size := 0
	for i := range r.Messages {
		for _, c := range r.Messages[i].Calls {
			if echoTools[c.Name] {
				continue
			}
			s := callScent(c)
			if seen[s] || size+len(s) > subagentScent {
				continue
			}
			seen[s] = true
			size += len(s) + 1
			scent = append(scent, s)
		}
	}
	ts := r.Finished
	if ts.IsZero() {
		ts = r.Started
	}
	return doc{
		JobID: r.JobID, DocID: r.JobID, Role: "subagent",
		Author: "subagent " + quoteName(r.Title),
		Title:  clean(r.Title, 512),
		Body:   clean(body.String(), maxBodyBytes),
		Scent:  clean(strings.Join(scent, "\n"), subagentScent),
		TS:     ts.Unix(),
	}
}

// clean redacts and bounds a text before it is stored.
func clean(s string, max int) string {
	s = RedactArchiveText(s)
	if len(s) > max {
		s = s[:runeStart(s, max)]
	}
	return s
}

func quoteName(s string) string {
	return fmt.Sprintf("%q", short(s, sourceNameBytes))
}

// authorOf labels a user-role message from what the session recorded, never
// inferring an identity the record does not hold.
func authorOf(m *Message) string {
	switch src := sourceOf(m); src {
	case "", "human":
		return "user"
	case "owner":
		name, _ := m.Custom["owner_name"].(string)
		return "owner agent " + quoteName(name)
	case core.SourceRemoteMCP:
		name, _ := m.Custom["client_name"].(string)
		return "user (via " + short(name, sourceNameBytes) + ")"
	case "event":
		// Another owner wrote it, in a direct conversation; the user did not.
		if m.Custom["kind"] == "owner_message" {
			name, _ := m.Custom["owner_name"].(string)
			return "message from the owner agent " + quoteName(name) + ", not the user"
		}
		if m.Custom["kind"] == "question_message" {
			return "user, asking about an open question"
		}
		return "user-role message from " + short(src, sourceNameBytes)
	default:
		return "user-role message from " + short(src, sourceNameBytes)
	}
}

func responderLabel(custom map[string]any) string {
	r, ok := askuser.ResponderFromCustom(custom[askuser.CustomKey])
	if !ok {
		return "ask_user answer, answered by: unknown"
	}
	switch r.Kind {
	case askuser.ResponderUser:
		return "ask_user answer, answered by the user"
	case askuser.ResponderOwner:
		return "ask_user answer, answered by the owner agent " + quoteName(r.Name)
	case askuser.ResponderAutomation:
		return "ask_user answer, answered by an automation"
	case askuser.ResponderRelayed:
		return "ask_user answer, answered by the user to the project owner's wording of it"
	case askuser.ResponderVoice:
		return "ask_user answer, answered by voice relay"
	}
	return "ask_user answer, answered by " + short(r.Kind, sourceNameBytes)
}
