// Package history provides the read-only `history` tool: the agent searches
// the original messages of its own session — including those already
// summarised by a compaction, cut by a fresh start or elided by a trim — reads
// one by ID and looks at its neighbours.
//
// It reads; it never changes the model's context, the compaction or the
// session. What it returns is bounded so that a 50 MB transcript cannot be
// dumped into one tool result.
package history

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/core"
)

// Output and argument bounds.
const (
	MaxOutputBytes = 16 << 10
	MaxQueryBytes  = 1 << 10
	readPageBytes  = 12 << 10
	snippetBytes   = 240
	nameBytes      = 64
	foldChunk      = 64 << 10
	windowItemMax  = 600
	defaultLimit   = 20
	maxLimit       = 50
	defaultWindow  = 5
	maxWindow      = 20
)

const toolName = "history"

// Visitor calls fn with every message of the session transcript in
// chronological order (the current branch, markers included). fn must not
// retain the pointer.
type Visitor func(fn func(*core.AgentMessage)) error

// NewTool builds the history tool over a session's transcript.
func NewTool(visit Visitor) core.Tool {
	return core.Tool{
		Name:  toolName,
		Label: "History",
		Description: "Search this session's original transcript, including compacted/trimmed messages. " +
			"search: oldest-first match of all query words (case/accent-insensitive; \"phrase\"), returning id, author, snippet. " +
			"read: one message by id. around: messages before/after id. Zero matches ≠ absence.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["search", "read", "around"]},
				"query": {"type": "string", "description": "search: words/\"phrase\" (optional if role is set)"},
				"role": {"type": "string", "enum": ["all", "user", "assistant", "tool", "ask_user"], "description": "search filter (default all; ask_user = answers with who answered)"},
				"after": {"type": "string", "description": "search: only messages after this id"},
				"limit": {"type": "integer", "description": "search: max matches (1-50, def 20)"},
				"id": {"type": "string", "description": "read/around: message id"},
				"offset": {"type": "integer", "description": "read: byte offset"},
				"before": {"type": "integer", "description": "around: messages before (0-20, def 5)"},
				"after_count": {"type": "integer", "description": "around: messages after (0-20, def 5)"}
			},
			"required": ["action"]
		}`),
		Effect: core.EffectReadOnly,
		Execute: func(ctx context.Context, params map[string]any, _ func(core.Result)) (core.Result, error) {
			if err := ctx.Err(); err != nil {
				return core.Result{}, err
			}
			walk := interruptible(ctx, visit)
			var out string
			var err error
			switch str(params, "action") {
			case "search":
				out, err = search(ctx, walk, params)
			case "read":
				out, err = read(walk, params)
			case "around":
				out, err = around(walk, params)
			default:
				err = fmt.Errorf("action must be search, read or around")
			}
			if cerr := ctx.Err(); cerr != nil {
				return core.Result{}, cerr
			}
			if err != nil {
				return core.ErrorResult(capOutput(err.Error())), nil
			}
			return core.TextResult(capOutput(out)), nil
		},
	}
}

// interruptible wraps visit so a cancelled call stops doing work: once the
// context is done the remaining messages are skipped.
func interruptible(ctx context.Context, visit Visitor) Visitor {
	return func(fn func(*core.AgentMessage)) error {
		n := 0
		done := false
		err := visit(func(m *core.AgentMessage) {
			if done {
				return
			}
			if n++; n%128 == 0 && ctx.Err() != nil {
				done = true
				return
			}
			fn(m)
		})
		if err != nil {
			return err
		}
		return ctx.Err()
	}
}

// capOutput is the last guard on the promised bound; every action already
// budgets below it, so this only cuts what slipped through.
func capOutput(s string) string {
	if len(s) <= MaxOutputBytes {
		return s
	}
	const cut = "\n[output cut at the size limit]"
	return s[:runeStart(s, MaxOutputBytes-len(cut))] + cut
}

// short bounds a caller- or record-supplied string echoed in the output.
func short(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:runeStart(s, n)] + "…"
}

func str(params map[string]any, key string) string {
	s, _ := params[key].(string)
	return strings.TrimSpace(s)
}

func num(params map[string]any, key string, def, lo, hi int) int {
	v := def
	switch n := params[key].(type) {
	case float64:
		v = int(n)
	case int:
		v = n
	}
	return min(max(v, lo), hi)
}

// ---------------------------------------------------------------------------
// Message projection
// ---------------------------------------------------------------------------

func hidden(m *core.AgentMessage) bool {
	return m.Role == "user" && m.Custom != nil && m.Custom["source"] == "prepare_compact"
}

// text is the searchable, readable text of a message: its text blocks, the
// tool calls it makes, and placeholders for binary content. Thinking is the
// model's private reasoning, not something said, and is left out.
func text(m *core.AgentMessage) string {
	if len(m.Content) == 1 && m.Content[0].Type == "text" {
		return m.Content[0].Text
	}
	var sb strings.Builder
	for _, c := range m.Content {
		var part string
		switch c.Type {
		case "text":
			part = c.Text
		case "tool_call":
			var args bytes.Buffer
			enc := json.NewEncoder(&args)
			enc.SetEscapeHTML(false)
			_ = enc.Encode(c.Arguments)
			part = "→ " + c.ToolName + " " + strings.TrimSpace(args.String())
		case "image":
			part = "[image " + c.MimeType + "]"
		case "document":
			part = "[document " + c.Filename + "]"
		default:
			continue
		}
		if sb.Len() > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString(part)
	}
	return sb.String()
}

// ownCopy reports a result of this tool: a copy of other messages, which a
// search would otherwise echo back as new matches.
func ownCopy(m *core.AgentMessage) bool {
	return m.Role == "tool_result" && m.ToolName == toolName
}

// searchText is text without this tool's own calls, for the same reason.
func searchText(m *core.AgentMessage) string {
	for _, c := range m.Content {
		if c.Type == "tool_call" && c.ToolName == toolName {
			stripped := *m
			stripped.Content = nil
			for _, c := range m.Content {
				if c.Type != "tool_call" || c.ToolName != toolName {
					stripped.Content = append(stripped.Content, c)
				}
			}
			return text(&stripped)
		}
	}
	return text(m)
}

func kind(m *core.AgentMessage) string {
	if isQuestionAnswer(m) {
		return "ask_user"
	}
	switch m.Role {
	case "tool_result":
		return "tool"
	case "session_event":
		return "event"
	}
	return m.Role
}

// isQuestionAnswer: a human's answer to ask_user, either as the blocking
// tool result or as the later question_answer message of an async question.
func isQuestionAnswer(m *core.AgentMessage) bool {
	if m.Role == "user" {
		return m.Custom["source"] == "question_answer"
	}
	return m.Role == "tool_result" && m.ToolName == "ask_user"
}

// author labels who produced a message from what the session recorded. It
// never infers an identity the record does not hold.
func author(m *core.AgentMessage) string {
	if isQuestionAnswer(m) {
		return responderLabel(m)
	}
	switch m.Role {
	case "user":
		source, _ := m.Custom["source"].(string)
		switch source {
		case "":
			return "user"
		case "owner":
			name, _ := m.Custom["owner_name"].(string)
			return fmt.Sprintf("owner agent %q", short(name, nameBytes))
		case core.SourceRemoteMCP:
			name, _ := m.Custom["client_name"].(string)
			return fmt.Sprintf("user (via %s)", short(name, nameBytes))
		case "event":
			if m.Custom["kind"] == "question_message" {
				return "user, asking about an open question"
			}
		}
		return "user-role message from " + short(source, nameBytes)
	case "assistant":
		return "assistant"
	case "tool_result":
		return "tool " + m.ToolName
	case "session_event":
		return "session event"
	}
	return m.Role
}

func responderLabel(m *core.AgentMessage) string {
	r, ok := askuser.ResponderFromCustom(m.Custom[askuser.CustomKey])
	if !ok {
		return "ask_user answer, answered by: unknown"
	}
	switch r.Kind {
	case askuser.ResponderUser:
		if r.Via != "" {
			return "ask_user answer, answered by the user (via " + short(r.Via, nameBytes) + ")"
		}
		return "ask_user answer, answered by the user"
	case askuser.ResponderOwner:
		return fmt.Sprintf("ask_user answer, answered by the owner agent %q", short(r.Name, nameBytes))
	case askuser.ResponderAutomation:
		return "ask_user answer, answered by an automation"
	case askuser.ResponderRelayed:
		return "ask_user answer, answered by the user to the project owner's wording of it"
	case askuser.ResponderVoice:
		return "ask_user answer, answered by voice relay (not a tap or typed confirmation)"
	}
	return "ask_user answer, answered by " + short(r.Kind, nameBytes)
}

func header(pos int, m *core.AgentMessage) string {
	stamp := ""
	if m.Timestamp > 0 {
		stamp = " " + time.Unix(m.Timestamp, 0).Format("2006-01-02 15:04")
	}
	return fmt.Sprintf("[#%d id=%s%s %s]", pos, short(msgID(pos, m), nameBytes), stamp, author(m))
}

// msgID is the message's stable ID. A message without one (only possible in
// an in-flight legacy turn) is addressed by position.
func msgID(pos int, m *core.AgentMessage) string {
	if m.MsgID != "" {
		return m.MsgID
	}
	return fmt.Sprintf("#%d", pos)
}

// ---------------------------------------------------------------------------
// Matching
// ---------------------------------------------------------------------------

// fold lowercases and drops accents: each rune is decomposed (NFD) and its
// combining marks removed, so "Café", "Cafe\u0301" and "cafe" fold alike.
// Every rune folds on its own, which is what lets a folded offset map back to
// the original (see originalOffset).
func fold(s string) string { return string(foldInto(nil, s)) }

// foldInto is fold appending to dst, so one buffer serves a whole search
// instead of allocating a copy of every message.
func foldInto(dst []byte, s string) []byte {
	for i := 0; i < len(s); {
		if c := s[i]; c < utf8.RuneSelf {
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
			dst = append(dst, c)
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if dec := norm.NFD.PropertiesString(s[i : i+size]).Decomposition(); dec != nil {
			for _, d := range string(dec) {
				dst = appendFolded(dst, d)
			}
		} else {
			dst = appendFolded(dst, r)
		}
		i += size
	}
	return dst
}

func appendFolded(dst []byte, r rune) []byte {
	if unicode.Is(unicode.Mn, r) {
		return dst
	}
	return utf8.AppendRune(dst, unicode.ToLower(r))
}

// originalOffset maps a byte offset in fold(s) back to the start of the rune
// of s it came from.
func originalOffset(s string, foldedAt int) int {
	var tmp [32]byte
	folded := 0
	for i := 0; i < len(s); {
		if s[i] < utf8.RuneSelf {
			if folded++; folded > foldedAt {
				return i
			}
			i++
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		folded += len(foldInto(tmp[:0], s[i:i+size]))
		if folded > foldedAt {
			return i
		}
		i += size
	}
	return len(s)
}

type matcher struct{ terms []string }

func newMatcher(query string) matcher {
	var terms []string
	q := fold(query)
	for {
		start := strings.IndexByte(q, '"')
		if start < 0 {
			break
		}
		end := strings.IndexByte(q[start+1:], '"')
		if end < 0 {
			break
		}
		if phrase := strings.Join(strings.Fields(q[start+1:start+1+end]), " "); phrase != "" {
			terms = append(terms, phrase)
		}
		q = q[:start] + " " + q[start+2+end:]
	}
	terms = append(terms, strings.Fields(strings.ReplaceAll(q, `"`, " "))...)
	return matcher{terms: terms}
}

// match reports whether every term occurs in s and, if so, the byte offset
// in fold(s) where the first term first occurs (see originalOffset). It
// folds s a chunk at a time, keeping enough of the previous chunk for a term
// that spans the cut, so a huge message never costs a folded copy of itself. buf is scratch space,
// returned for reuse; found must hold one slot per term.
func (mt matcher) match(ctx context.Context, s string, buf []byte, found []bool) (int, []byte, error) {
	keepMax := 0
	for i, t := range mt.terms {
		keepMax = max(keepMax, len(t)-1)
		found[i] = false
	}
	first, left := -1, len(mt.terms)
	base := 0 // folded offset of buf[0]
	buf = buf[:0]
	for i := 0; i < len(s); {
		end := runeStart(s, min(len(s), i+foldChunk))
		if end <= i {
			end = len(s)
		}
		buf = foldInto(buf, s[i:end])
		for k, t := range mt.terms {
			if found[k] {
				continue
			}
			if j := bytes.Index(buf, []byte(t)); j >= 0 {
				found[k] = true
				left--
				if k == 0 {
					first = base + j
				}
			}
		}
		if left == 0 {
			return first, buf, nil
		}
		if i = end; i < len(s) {
			if err := ctx.Err(); err != nil {
				return -1, buf, err
			}
			keep := min(len(buf), keepMax)
			base += len(buf) - keep
			buf = buf[:copy(buf, buf[len(buf)-keep:])]
		}
	}
	return -1, buf, nil
}

// literalBreaks turns escaped line breaks that survived inside quoted JSON or
// tool output into spaces, so a snippet reads as one line.
var literalBreaks = strings.NewReplacer(`\r\n`, " ", `\n`, " ", `\r`, " ", `\t`, " ")

// internalNote reports harness-injected user messages (For you snapshots,
// system reminders, internal notes): they are not part of what was said.
func internalNote(m *core.AgentMessage, body string) bool {
	if m.Role != "user" {
		return false
	}
	if src, _ := m.Custom["source"].(string); src == core.SourceForYouSnapshot {
		return true
	}
	t := strings.TrimSpace(body)
	for _, p := range []string{"<foryou_snapshot>", "<system-reminder>", "[internal]"} {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}

// snippet cuts about snippetBytes of original around byte at.
func snippet(original string, at int) string {
	start := runeStart(original, max(0, at-snippetBytes/4))
	end := runeStart(original, min(len(original), start+snippetBytes))
	out := strings.Join(strings.Fields(original[start:end]), " ")
	if start > 0 {
		out = "…" + out
	}
	if end < len(original) {
		out += "…"
	}
	return out
}

// runeStart moves i back to the start of the rune it falls in.
func runeStart(s string, i int) int {
	if i >= len(s) {
		return len(s)
	}
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

// clip collapses whitespace and cuts to about n bytes, reading only as much
// of s as it keeps.
func clip(s string, n int) string {
	var sb strings.Builder
	space := false
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if unicode.IsSpace(r) {
			space = sb.Len() > 0
			i += size
			continue
		}
		need := size
		if space {
			need++
		}
		if sb.Len()+need > n {
			sb.WriteString("…")
			return sb.String()
		}
		if space {
			sb.WriteByte(' ')
			space = false
		}
		sb.WriteString(s[i : i+size])
		i += size
	}
	return sb.String()
}

// ---------------------------------------------------------------------------
// Actions
// ---------------------------------------------------------------------------

// scan is the matching loop shared by the tool's search and Search. It calls
// hit, in transcript order, for every visible message whose kind is accepted
// and whose text holds every term (every message when there are none), with
// pos the 1-based position among visible messages and at the folded offset of
// the first term. Messages at or before the one with ID after are skipped; it
// reports whether that message was seen (always true when after is empty).
func scan(ctx context.Context, visit Visitor, mt matcher, after string, accept func(kind string) bool, hit func(pos int, m *core.AgentMessage, body string, at int)) (bool, error) {
	var buf []byte
	found := make([]bool, len(mt.terms))
	var matchErr error
	afterSeen := after == ""
	pos := 0
	err := visit(func(m *core.AgentMessage) {
		if hidden(m) {
			return
		}
		pos++
		if !afterSeen {
			if msgID(pos, m) == after {
				afterSeen = true
			}
			return
		}
		k := kind(m)
		if k == "event" || !accept(k) || ownCopy(m) || matchErr != nil {
			return
		}
		body := searchText(m)
		at := 0
		if len(mt.terms) > 0 {
			at, buf, matchErr = mt.match(ctx, body, buf, found)
			if at < 0 {
				return
			}
		}
		hit(pos, m, body, at)
	})
	if err == nil {
		err = matchErr
	}
	return afterSeen, err
}

func search(ctx context.Context, visit Visitor, params map[string]any) (string, error) {
	query := str(params, "query")
	role := str(params, "role")
	if role == "" {
		role = "all"
	}
	switch role {
	case "all", "user", "assistant", "tool", "ask_user":
	default:
		return "", fmt.Errorf("role must be all, user, assistant, tool or ask_user")
	}
	if len(query) > MaxQueryBytes {
		return "", fmt.Errorf("query is longer than %d bytes", MaxQueryBytes)
	}
	mt := newMatcher(query)
	if len(mt.terms) == 0 && role == "all" {
		return "", fmt.Errorf("query is required (or set role to list messages of one kind)")
	}
	after := str(params, "after")
	limit := num(params, "limit", defaultLimit, 1, maxLimit)

	what := fmt.Sprintf("%q", short(query, 200))
	if len(mt.terms) == 0 {
		what = "role " + role
	} else if role != "all" {
		what += " in role " + role
	}
	scope := ""
	if after != "" {
		scope = " after " + short(after, nameBytes)
	}
	// The lines get what the header and the continuation line leave.
	budget := MaxOutputBytes - len(what) - len(scope) - 400

	var lines []string
	total, shown, size := 0, 0, 0
	lastShown := ""
	afterSeen, err := scan(ctx, visit, mt, after, func(k string) bool { return role == "all" || role == k }, func(pos int, m *core.AgentMessage, body string, at int) {
		total++
		if shown >= limit {
			return
		}
		var line string
		if len(mt.terms) == 0 {
			line = header(pos, m) + " " + clip(body, snippetBytes)
		} else {
			line = header(pos, m) + " " + snippet(body, originalOffset(body, at))
		}
		if size+len(line)+1 > budget {
			shown = limit // stop showing; keep counting
			return
		}
		lines = append(lines, line)
		size += len(line) + 1
		shown++
		lastShown = msgID(pos, m)
	})
	if err != nil {
		return "", err
	}
	if !afterSeen {
		return "", fmt.Errorf("no message with id %q in this session", short(after, nameBytes))
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%d matches for %s%s, oldest first.", total, what, scope)
	if total == 0 {
		sb.WriteString(" Zero matches does not prove absence: try other words.")
	}
	sb.WriteString("\n")
	for _, l := range lines {
		sb.WriteString(l)
		sb.WriteString("\n")
	}
	if len(lines) < total {
		fmt.Fprintf(&sb, "Showing %d of %d. Continue with after=%s. Use read or around with an id for the full text.\n", len(lines), total, lastShown)
	}
	return sb.String(), nil
}

// find locates one message by id and returns its position and a copy.
func find(visit Visitor, id string) (int, core.AgentMessage, error) {
	if id == "" {
		return 0, core.AgentMessage{}, fmt.Errorf("id is required")
	}
	var found core.AgentMessage
	at, pos := 0, 0
	err := visit(func(m *core.AgentMessage) {
		if hidden(m) {
			return
		}
		pos++
		if at == 0 && msgID(pos, m) == id {
			at = pos
			found = *m
		}
	})
	if err != nil {
		return 0, core.AgentMessage{}, err
	}
	if at == 0 {
		return 0, core.AgentMessage{}, fmt.Errorf("no message with id %q in this session", short(id, nameBytes))
	}
	return at, found, nil
}

func read(visit Visitor, params map[string]any) (string, error) {
	pos, m, err := find(visit, str(params, "id"))
	if err != nil {
		return "", err
	}
	body := text(&m)
	offset := num(params, "offset", 0, 0, len(body))
	offset = runeStart(body, offset)
	end := runeStart(body, min(len(body), offset+readPageBytes))
	var sb strings.Builder
	sb.WriteString(header(pos, &m))
	if offset > 0 {
		fmt.Fprintf(&sb, " (from byte %d)", offset)
	}
	sb.WriteString("\n")
	sb.WriteString(body[offset:end])
	if end < len(body) {
		fmt.Fprintf(&sb, "\n[%d of %d bytes shown; continue with offset=%d]", end-offset, len(body), end)
	}
	return sb.String(), nil
}

func around(visit Visitor, params map[string]any) (string, error) {
	id := str(params, "id")
	before := num(params, "before", defaultWindow, 0, maxWindow)
	after := num(params, "after_count", defaultWindow, 0, maxWindow)
	at, _, err := find(visit, id)
	if err != nil {
		return "", err
	}
	// Each item, header included, gets an equal share of the output budget,
	// so the widest window still fits.
	share := MaxOutputBytes/(before+after+1) - 1 - len("…")
	var sb strings.Builder
	pos := 0
	err = visit(func(m *core.AgentMessage) {
		if hidden(m) {
			return
		}
		pos++
		if pos < at-before || pos > at+after {
			return
		}
		line := "  "
		if pos == at {
			line = "» "
		}
		line += header(pos, m) + " "
		line += clip(text(m), max(0, min(windowItemMax, share-len(line)-len("…"))))
		sb.WriteString(short(line, share))
		sb.WriteString("\n")
	})
	if err != nil {
		return "", err
	}
	return sb.String(), nil
}

// ---------------------------------------------------------------------------
// Structured API (the web UI's message search)
// ---------------------------------------------------------------------------

// aroundItemBytes bounds the text of one context item.
const aroundItemBytes = 2000

// Match is one message found by Search.
type Match struct {
	ID            string
	Role          string // user, assistant or ask_user
	Timestamp     int64
	Snippet       string
	BeforeCompact bool
	Source        string // Custom["source"] of a user message, "" otherwise
	OwnerName     string // Custom["owner_name"] for "owner", Custom["client_name"] for "remote_mcp"
}

// Query is a Search request. CompactionID is the ID of the branch's latest
// compaction marker; messages before it are flagged BeforeCompact.
type Query struct {
	Text         string
	Limit        int
	CompactionID string
}

// Result holds the newest Limit matches, newest first, and the count of all.
type Result struct {
	Matches []Match
	Total   int
}

// Item is one message of an Around window.
type Item struct {
	ID, Role  string
	Timestamp int64
	Text      string
	Target    bool
	Source    string
	OwnerName string
}

// conversational reports the kinds a person reads as the conversation.
func conversational(k string) bool { return k == "user" || k == "assistant" || k == "ask_user" }

func origin(m *core.AgentMessage) (source, owner string) {
	if m.Role != "user" {
		return "", ""
	}
	source, _ = m.Custom["source"].(string)
	switch source {
	case "owner":
		owner, _ = m.Custom["owner_name"].(string)
	case core.SourceRemoteMCP:
		owner, _ = m.Custom["client_name"].(string)
	}
	return source, owner
}

// Search finds the messages of the conversation (user, assistant, ask_user
// answers) holding every word of q.Text, with the tool's folding and phrase
// rules. Matches are newest first; messages without an ID are skipped because
// nothing can address them.
func Search(ctx context.Context, visit Visitor, q Query) (Result, error) {
	text := strings.TrimSpace(q.Text)
	if len(text) > MaxQueryBytes {
		return Result{}, fmt.Errorf("query is longer than %d bytes", MaxQueryBytes)
	}
	mt := newMatcher(text)
	if len(mt.terms) == 0 {
		return Result{}, fmt.Errorf("query is required")
	}
	limit := q.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)

	// Scanning is oldest-first, so a ring holds the newest limit matches. seq
	// orders each against the compaction marker, which the spy sees go by.
	type kept struct {
		Match
		seq int
	}
	ring := make([]kept, 0, limit)
	next := 0
	res := Result{}
	markerSeq := -1
	spy := func(fn func(*core.AgentMessage)) error {
		return visit(func(m *core.AgentMessage) {
			if q.CompactionID != "" && markerSeq < 0 && m.Role == "session_event" && m.MsgID == q.CompactionID {
				markerSeq = res.Total
			}
			fn(m)
		})
	}
	var lastRole, lastSnippet string
	lastPos := -1
	_, err := scan(ctx, interruptible(ctx, spy), mt, "", conversational, func(pos int, m *core.AgentMessage, body string, at int) {
		if m.MsgID == "" || internalNote(m, body) {
			return
		}
		src, owner := origin(m)
		snip := literalBreaks.Replace(snippet(body, originalOffset(body, at)))
		snip = strings.Join(strings.Fields(snip), " ")
		// Back-to-back identical messages (a re-injected note, a repeated
		// paste) add nothing to the list; the same words later are a new message.
		if role := kind(m); pos == lastPos+1 && role == lastRole && snip == lastSnippet {
			lastPos = pos
			return
		}
		lastPos, lastRole, lastSnippet = pos, kind(m), snip
		k := kept{Match: Match{ID: m.MsgID, Role: kind(m), Timestamp: m.Timestamp, Snippet: snip, Source: src, OwnerName: owner}, seq: res.Total}
		res.Total++
		if len(ring) < limit {
			ring = append(ring, k)
		} else {
			ring[next] = k
			next = (next + 1) % limit
		}
	})
	if err != nil {
		return Result{}, err
	}
	res.Matches = make([]Match, 0, len(ring))
	for i := len(ring) - 1; i >= 0; i-- {
		k := ring[(next+i)%len(ring)]
		k.BeforeCompact = k.seq < markerSeq
		res.Matches = append(res.Matches, k.Match)
	}
	return res, nil
}

// Around returns the conversation messages around the one with ID id, the
// target flagged, before and after clamped to 0..maxWindow.
func Around(ctx context.Context, visit Visitor, id string, before, after int) ([]Item, error) {
	if id == "" {
		return nil, fmt.Errorf("id is required")
	}
	before = min(max(before, 0), maxWindow)
	after = min(max(after, 0), maxWindow)

	// Only the last `before` messages are held while looking for the target.
	var prev []core.AgentMessage
	var window []core.AgentMessage
	target := -1
	err := interruptible(ctx, visit)(func(m *core.AgentMessage) {
		if hidden(m) || m.MsgID == "" || !conversational(kind(m)) || ownCopy(m) {
			return
		}
		switch {
		case target >= 0:
			if len(window)-target <= after {
				window = append(window, *m)
			}
		case m.MsgID == id:
			window = append(append(window, prev...), *m)
			target = len(prev)
		default:
			if before == 0 {
				return
			}
			if len(prev) == before {
				copy(prev, prev[1:])
				prev = prev[:before-1]
			}
			prev = append(prev, *m)
		}
	})
	if err != nil {
		return nil, err
	}
	if target < 0 {
		return nil, fmt.Errorf("no message with id %q in this session", short(id, nameBytes))
	}
	items := make([]Item, len(window))
	for i := range window {
		m := &window[i]
		src, owner := origin(m)
		items[i] = Item{ID: m.MsgID, Role: kind(m), Timestamp: m.Timestamp, Text: clip(searchText(m), aroundItemBytes), Target: i == target, Source: src, OwnerName: owner}
	}
	return items, nil
}
