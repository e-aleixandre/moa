package recall

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

// Output and argument bounds.
const (
	MaxOutputBytes = 16 << 10
	maxQueryBytes  = 1 << 10
	readPageBytes  = 12 << 10
	snippetBytes   = 240
	idBytes        = 64
	titleBytes     = 80
	windowItemMax  = 600
	defaultLimit   = 10
	maxLimit       = 40
	defaultList    = 20
	maxList        = 50
	defaultWindow  = 5
	maxWindow      = 20
	// recentAnchor is how many newest matches a relevance search adds when
	// they are not among its hits, so a later correction is never hidden
	// behind an older, wordier discussion.
	recentAnchor = 2
)

const toolName = "recall"

var roles = map[string]bool{"all": true, "user": true, "assistant": true, "ask_user": true, "compaction": true, "subagent": true}

// Tool builds the recall tool for one caller.
func (s *Service) Tool(c Caller) core.Tool {
	return core.Tool{
		Name:  toolName,
		Label: "Recall",
		Description: "Search everything said in this project's past sessions and subagents, not only this one: what the user asked or decided, " +
			"what was answered, compaction summaries, ask_user answers (with who answered) and what each subagent was asked and found. " +
			"search ranks by relevance (words must all appear; \"quoted phrase\"; prefix*), filters by role, session or date, and gives a citation sess:<id>#<msg_id> per hit. " +
			"sessions lists the project's sessions. read returns one message or subagent (ref from a hit); around shows the messages before and after it. " +
			"Use it when the user refers to earlier work or you need why something was decided; check the date and whether a later message changed it. " +
			"Raw tool output is not searchable but read shows it. Zero matches does not prove absence: try other words.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["search", "sessions", "read", "around"]},
				"query": {"type": "string", "description": "search: words that must all appear; \"quoted phrase\"; word* for a prefix. sessions: words of the title."},
				"role": {"type": "string", "enum": ["all", "user", "assistant", "ask_user", "compaction", "subagent"], "description": "search: only this kind (default all)"},
				"session": {"type": "string", "description": "search: only this session id (without it, search skips the current session). read/around: the session of id"},
				"from": {"type": "string", "description": "search/sessions: on or after this date (YYYY-MM-DD)"},
				"to": {"type": "string", "description": "search/sessions: before this date (YYYY-MM-DD)"},
				"order": {"type": "string", "enum": ["relevance", "newest"], "description": "search: default relevance"},
				"limit": {"type": "integer", "description": "search: 1-40 (default 10); sessions: 1-50 (default 20)"},
				"offset": {"type": "integer", "description": "search/sessions: skip this many results. read: byte offset to continue a long message"},
				"ref": {"type": "string", "description": "read/around: a citation, sess:<id>#<msg_id>, or sess:<id>:<job> for a subagent"},
				"id": {"type": "string", "description": "read/around: message id, with session"},
				"before": {"type": "integer", "description": "around: messages before (0-20, default 5)"},
				"after": {"type": "integer", "description": "around: messages after (0-20, default 5)"}
			},
			"required": ["action"]
		}`),
		Effect: core.EffectReadOnly,
		Execute: func(parent context.Context, params map[string]any, _ func(core.Result)) (core.Result, error) {
			if err := parent.Err(); err != nil {
				return core.Result{}, err
			}
			// The action runs aside so the deadline holds even for work that
			// does not watch ctx (decoding a large transcript); SQLite
			// statements are interrupted by ctx and stop on their own.
			ctx, cancel := context.WithTimeout(parent, s.cfg.QueryTimeout)
			defer cancel()
			type answer struct {
				out string
				err error
			}
			done := make(chan answer, 1)
			go func() {
				var a answer
				switch str(params, "action") {
				case "search":
					a.out, a.err = s.search(ctx, c, params)
				case "sessions":
					a.out, a.err = s.listSessions(ctx, c, params)
				case "read":
					a.out, a.err = s.read(ctx, c, params)
				case "around":
					a.out, a.err = s.around(ctx, c, params)
				default:
					a.err = errors.New("action must be search, sessions, read or around")
				}
				done <- a
			}()
			var a answer
			select {
			case a = <-done:
			case <-ctx.Done():
			}
			if cerr := parent.Err(); cerr != nil {
				return core.Result{}, cerr
			}
			if ctx.Err() != nil {
				return core.ErrorResult("recall took too long: add words to the query, or narrow it with session, role, from or to"), nil
			}
			out, err := a.out, a.err
			if err != nil {
				if isCorrupt(err) {
					s.markCorrupt(c.CodebaseKey)
				}
				return core.ErrorResult(capOutput(RedactArchiveText(err.Error()))), nil
			}
			return core.TextResult(capOutput(RedactArchiveText(out))), nil
		},
	}
}

// userError is an error whose text is meant for the model. Anything else is
// reported without its detail, so a driver message never reaches the output.
type userError struct {
	msg string
	// cause is kept for the server (a corrupt shard is rebuilt), never shown.
	cause error
}

func (e userError) Error() string { return e.msg }

func (e userError) Unwrap() error { return e.cause }

func uerr(format string, a ...any) error { return userError{msg: fmt.Sprintf(format, a...)} }

func internal(err error) error {
	var ue userError
	if errors.As(err, &ue) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return userError{msg: "the project index is busy or unavailable right now; try again shortly", cause: err}
}

// ---------------------------------------------------------------------------
// Visibility
// ---------------------------------------------------------------------------

// visible applies the visibility rules to a session's current header. The
// caller always sees itself; nobody else sees a session detached from the
// owner; only the owner sees the owner's conversation.
func visible(c Caller, h Header) bool {
	if h.ID == c.SessionID {
		return true
	}
	if h.Detached {
		return false
	}
	return c.Owner || h.Kind != session.KindOwner
}

// checkSession revalidates a session against the transcript itself, not the
// index: it must exist, belong to the caller's project and be visible now.
func (s *Service) checkSession(ctx context.Context, c Caller, db *sql.DB, sessionID string) (Ref, Header, bool) {
	ref, ok := locate(ctx, db, sessionID, "")
	if !ok {
		return Ref{}, Header{}, false
	}
	h, err := s.source.Header(ctx, ref)
	if err != nil || h.ID != sessionID {
		return Ref{}, Header{}, false
	}
	if !s.stillIn(h, c.CodebaseKey) {
		return Ref{}, Header{}, false
	}
	return ref, h, visible(c, h)
}

// stillIn tells whether a session found in the shard of project key still
// belongs to it. A session whose directory is gone and whose project can no
// longer be named keeps the one it was indexed in, as the indexer does; one
// that now resolves elsewhere, or to no project, does not.
func (s *Service) stillIn(h Header, key string) bool {
	k, ok := s.project(h)
	if !ok {
		return h.CodebaseKey == "" && gone(h.CWD)
	}
	return k == key
}

func locate(ctx context.Context, db *sql.DB, sessionID, jobID string) (Ref, bool) {
	r := Ref{SessionID: sessionID, JobID: jobID}
	err := db.QueryRowContext(ctx, `SELECT locator, sig FROM sources WHERE session_id = ? AND job_id = ?`, sessionID, jobID).Scan(&r.Locator, &r.Sig)
	return r, err == nil
}

// shard opens the caller's project index, the only one this caller reaches.
func (s *Service) shard(c Caller) (*sql.DB, error) {
	if c.CodebaseKey == "" {
		return nil, uerr("this session has no project")
	}
	db, err := s.reader(c.CodebaseKey)
	if err != nil {
		return nil, internal(err)
	}
	if db == nil {
		return nil, uerr("this project has no index yet; it is built in the background, try again in a few minutes")
	}
	return db, nil
}

// ---------------------------------------------------------------------------
// search
// ---------------------------------------------------------------------------

type hit struct {
	id                      int64
	sessionID, jobID, docID string
	ts                      int64
	role, author, title     string
	body, scent             string
	snippet, sessTitle      string
}

func (s *Service) search(ctx context.Context, c Caller, params map[string]any) (string, error) {
	query := str(params, "query")
	if len(query) > maxQueryBytes {
		return "", uerr("query is longer than %d bytes", maxQueryBytes)
	}
	role := str(params, "role")
	if role == "" {
		role = "all"
	}
	if !roles[role] {
		return "", uerr("role must be all, user, assistant, ask_user, compaction or subagent")
	}
	match, terms := compileQuery(query)
	if match == "" && (role == "all" && str(params, "session") == "") {
		return "", uerr("query has no searchable words (or set role or session to list messages)")
	}
	order := str(params, "order")
	if order == "" {
		order = "relevance"
	}
	if order != "relevance" && order != "newest" {
		return "", uerr("order must be relevance or newest")
	}
	from, to, err := dateRange(params)
	if err != nil {
		return "", err
	}
	limit := num(params, "limit", defaultLimit, 1, maxLimit)
	offset := num(params, "offset", 0, 0, 10000)
	db, err := s.shard(c)
	if err != nil {
		return "", err
	}

	where := []string{"(s.session_id = ? OR (s.detached = 0 AND (? OR s.kind != 'owner')))"}
	args := []any{c.SessionID, c.Owner}
	if role != "all" {
		where = append(where, "d.role = ?")
		args = append(args, role)
	}
	if sid := str(params, "session"); sid != "" {
		where = append(where, "d.session_id = ?")
		args = append(args, sid)
	} else {
		// The caller's own conversation would mostly echo the question back
		// and push older answers off the page; it has history, and naming it
		// with session still searches it.
		where = append(where, "d.session_id != ?")
		args = append(args, c.SessionID)
	}
	if !from.IsZero() {
		where = append(where, "d.ts >= ?")
		args = append(args, from.Unix())
	}
	if !to.IsZero() {
		where = append(where, "d.ts < ?")
		args = append(args, to.Unix())
	}
	var base string
	if match != "" {
		base = `FROM docs_fts JOIN docs d ON d.id = docs_fts.rowid JOIN sessions s ON s.session_id = d.session_id WHERE docs_fts MATCH ? AND ` + strings.Join(where, " AND ")
		args = append([]any{match}, args...)
	} else {
		base = `FROM docs d JOIN sessions s ON s.session_id = d.session_id WHERE ` + strings.Join(where, " AND ")
	}
	var total int
	if err := db.QueryRowContext(ctx, `SELECT count(*) `+base, args...).Scan(&total); err != nil {
		return "", internal(err)
	}
	// Rank first and build snippets only for the rows kept: snippet() over
	// every match of a common word would cost as much as the matches.
	rank := `d.ts DESC, d.id`
	if match != "" && order == "relevance" {
		rank = `bm25(docs_fts, 5.0, 2.0, 1.0), d.id`
	}
	pick := func(order string, n, skip int) ([]hit, error) {
		ids, err := queryIDs(ctx, db, `SELECT d.id `+base+` ORDER BY `+order+` LIMIT ? OFFSET ?`, append(append([]any(nil), args...), n, skip)...)
		if err != nil || len(ids) == 0 {
			return nil, err
		}
		marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		// The snippet is cut here rather than by FTS5's snippet(), whose cost
		// grows with the square of a document's matches.
		q := `SELECT d.id, d.session_id, d.job_id, d.doc_id, d.ts, d.role, d.author, d.title, d.body, d.scent, s.title
			FROM docs d JOIN sessions s ON s.session_id = d.session_id WHERE d.id IN (` + marks + `)`
		var a []any
		for _, id := range ids {
			a = append(a, id)
		}
		got, err := queryHits(ctx, db, q, a...)
		if err != nil {
			return nil, err
		}
		byID := make(map[int64]hit, len(got))
		for _, h := range got {
			h.snippet = makeSnippet(h.body, h.scent, terms)
			h.body, h.scent = "", ""
			byID[h.id] = h
		}
		out := make([]hit, 0, len(ids))
		for _, id := range ids {
			if h, ok := byID[id]; ok {
				out = append(out, h)
			}
		}
		return out, nil
	}
	// Over-fetch a little: hits of sessions that fail revalidation are dropped.
	hits, err := pick(rank, limit+10, offset)
	if err != nil {
		return "", internal(err)
	}
	var recent []hit
	if match != "" && order == "relevance" && offset == 0 {
		if recent, err = pick(`d.ts DESC, d.id`, recentAnchor+len(hits), 0); err != nil {
			return "", internal(err)
		}
	}
	allowed := s.revalidate(ctx, c, db, append(append([]hit(nil), hits...), recent...))
	hits = keep(hits, allowed, limit)

	what := fmt.Sprintf("%q", short(query, 200))
	if match == "" {
		what = "role " + role
	} else if role != "all" {
		what += " in role " + role
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%d matches for %s in this project, %s first.", total, what, map[string]string{"relevance": "most relevant", "newest": "newest"}[order])
	if total == 0 {
		sb.WriteString(" Zero matches does not prove absence: try other words.")
	}
	sb.WriteString("\n")
	budget := MaxOutputBytes - sb.Len() - 600
	shown := 0
	inList := map[string]bool{}
	for _, h := range hits {
		line := s.hitLine(h)
		if len(line)+1 > budget {
			break
		}
		budget -= len(line) + 1
		sb.WriteString(line)
		sb.WriteString("\n")
		shown++
		inList[cite(h)] = true
	}
	var anchors []string
	for _, h := range keep(recent, allowed, len(recent)) {
		if inList[cite(h)] || len(anchors) == recentAnchor {
			continue
		}
		line := s.hitLine(h)
		if len(line)+1 > budget {
			break
		}
		budget -= len(line) + 1
		anchors = append(anchors, line)
	}
	if len(anchors) > 0 && len(hits) > 0 {
		sb.WriteString("Most recent matches (check whether they change the above):\n")
		for _, l := range anchors {
			sb.WriteString(l)
			sb.WriteString("\n")
		}
	}
	if offset+shown < total {
		fmt.Fprintf(&sb, "Showing %d from offset %d. Continue with offset=%d. read or around a citation for the full text.\n", shown, offset, offset+shown)
	}
	return sb.String(), nil
}

func queryIDs(ctx context.Context, db *sql.DB, q string, args ...any) ([]int64, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func queryHits(ctx context.Context, db *sql.DB, q string, args ...any) ([]hit, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []hit
	for rows.Next() {
		var h hit
		if err := rows.Scan(&h.id, &h.sessionID, &h.jobID, &h.docID, &h.ts, &h.role, &h.author, &h.title, &h.body, &h.scent, &h.sessTitle); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// revalidate checks every session behind a set of hits against its
// transcript now, so a detach or a delete the index has not seen yet already
// counts.
func (s *Service) revalidate(ctx context.Context, c Caller, db *sql.DB, hits []hit) map[string]bool {
	allowed := map[string]bool{}
	checked := map[string]bool{}
	for _, h := range hits {
		if checked[h.sessionID] {
			continue
		}
		checked[h.sessionID] = true
		if _, _, ok := s.checkSession(ctx, c, db, h.sessionID); ok {
			allowed[h.sessionID] = true
		}
	}
	return allowed
}

func keep(hits []hit, allowed map[string]bool, n int) []hit {
	var out []hit
	for _, h := range hits {
		if allowed[h.sessionID] && len(out) < n {
			out = append(out, h)
		}
	}
	return out
}

func cite(h hit) string {
	if h.jobID != "" {
		return "sess:" + h.sessionID + ":" + h.jobID
	}
	return "sess:" + h.sessionID + "#" + h.docID
}

func (s *Service) hitLine(h hit) string {
	label := h.author
	if h.role == "compaction" || h.role == "subagent" {
		label = h.role + ": " + label
	}
	title := h.sessTitle
	if h.jobID != "" && h.title != "" {
		title = h.title
	}
	return fmt.Sprintf("[%s · %s · %q · %s] %s", s.stamp(h.ts), short(cite(h), 2*idBytes), short(collapse(title), titleBytes), label, clip(h.snippet, snippetBytes))
}

func (s *Service) stamp(ts int64) string {
	if ts <= 0 {
		return "date unknown"
	}
	t := time.Unix(ts, 0)
	days := int(s.now().Sub(t).Hours() / 24)
	ago := "today"
	switch {
	case days == 1:
		ago = "1 day ago"
	case days > 1:
		ago = fmt.Sprintf("%d days ago", days)
	}
	return t.Format("2006-01-02 15:04") + " · " + ago
}

// compileQuery turns the model's query into an FTS5 expression it cannot
// escape: every word and phrase is a quoted string (so column filters,
// NEAR, operators and stray quotes are just text), word* keeps a prefix, and
// -word excludes. "" means no searchable words.
func compileQuery(q string) (string, []string) {
	var pos, neg, terms []string
	add := func(term string, phrase bool) {
		exclude := false
		prefix := false
		if !phrase {
			if strings.HasPrefix(term, "-") && len(term) > 1 {
				exclude, term = true, term[1:]
			}
			if strings.HasSuffix(term, "*") {
				prefix = true
				term = strings.TrimRight(term, "*")
			}
		}
		if !hasWord(term) {
			return
		}
		expr := `"` + strings.ReplaceAll(term, `"`, `""`) + `"`
		if prefix {
			expr += "*"
		}
		if exclude {
			neg = append(neg, expr)
		} else {
			pos = append(pos, expr)
			terms = append(terms, term)
		}
	}
	for {
		start := strings.IndexByte(q, '"')
		if start < 0 {
			break
		}
		end := strings.IndexByte(q[start+1:], '"')
		if end < 0 {
			break
		}
		add(strings.Join(strings.Fields(q[start+1:start+1+end]), " "), true)
		q = q[:start] + " " + q[start+2+end:]
	}
	for _, w := range strings.Fields(strings.ReplaceAll(q, `"`, " ")) {
		add(w, false)
	}
	if len(pos) == 0 {
		return "", nil
	}
	expr := strings.Join(pos, " ")
	if len(neg) > 0 {
		expr = "(" + expr + ") NOT " + strings.Join(neg, " NOT ")
	}
	return expr, terms
}

func hasWord(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

func dateRange(params map[string]any) (from, to time.Time, err error) {
	parse := func(key string) (time.Time, error) {
		v := str(params, key)
		if v == "" {
			return time.Time{}, nil
		}
		t, err := time.ParseInLocation("2006-01-02", v, time.Local)
		if err != nil {
			return time.Time{}, uerr("%s must be a date like 2026-11-30", key)
		}
		return t, nil
	}
	if from, err = parse("from"); err != nil {
		return
	}
	to, err = parse("to")
	return
}

// ---------------------------------------------------------------------------
// sessions
// ---------------------------------------------------------------------------

func (s *Service) listSessions(ctx context.Context, c Caller, params map[string]any) (string, error) {
	db, err := s.shard(c)
	if err != nil {
		return "", err
	}
	from, to, err := dateRange(params)
	if err != nil {
		return "", err
	}
	limit := num(params, "limit", defaultList, 1, maxList)
	offset := num(params, "offset", 0, 0, 100000)
	where := []string{"(s.session_id = ? OR (s.detached = 0 AND (? OR s.kind != 'owner')))"}
	args := []any{c.SessionID, c.Owner}
	for _, w := range strings.Fields(str(params, "query")) {
		where = append(where, "s.title LIKE ? ESCAPE '\\'")
		args = append(args, "%"+likeEscape(w)+"%")
	}
	if !from.IsZero() {
		where = append(where, "s.updated >= ?")
		args = append(args, from.Unix())
	}
	if !to.IsZero() {
		where = append(where, "s.created < ?")
		args = append(args, to.Unix())
	}
	cond := strings.Join(where, " AND ")
	var total int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sessions s WHERE `+cond, args...).Scan(&total); err != nil {
		return "", internal(err)
	}
	rows, err := db.QueryContext(ctx, `SELECT s.session_id, s.title, s.kind, s.created, s.updated,
		(SELECT count(*) FROM docs d WHERE d.session_id = s.session_id AND d.job_id = ''),
		(SELECT count(*) FROM docs d WHERE d.session_id = s.session_id AND d.job_id != '')
		FROM sessions s WHERE `+cond+` ORDER BY s.updated DESC, s.session_id LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return "", internal(err)
	}
	type row struct {
		id, title, kind  string
		created, updated int64
		msgs, subs       int
	}
	var list []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.title, &r.kind, &r.created, &r.updated, &r.msgs, &r.subs); err != nil {
			_ = rows.Close()
			return "", internal(err)
		}
		list = append(list, r)
	}
	_ = rows.Close()
	var sb strings.Builder
	fmt.Fprintf(&sb, "%d sessions in this project, most recently updated first.\n", total)
	shown := 0
	for _, r := range list {
		if _, _, ok := s.checkSession(ctx, c, db, r.id); !ok {
			continue
		}
		kind := ""
		if r.kind == session.KindOwner {
			kind = " · owner conversation"
		}
		line := fmt.Sprintf("sess:%s · %q · created %s · updated %s · %d messages, %d subagents%s\n",
			r.id, short(collapse(r.title), titleBytes), s.stamp(r.created), s.stamp(r.updated), r.msgs, r.subs, kind)
		if sb.Len()+len(line) > MaxOutputBytes-200 {
			break
		}
		sb.WriteString(line)
		shown++
	}
	if offset+len(list) < total {
		fmt.Fprintf(&sb, "Continue with offset=%d.\n", offset+len(list))
	}
	return sb.String(), nil
}

func likeEscape(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// ---------------------------------------------------------------------------
// read and around
// ---------------------------------------------------------------------------

// target parses ref, or session and id: a message of a session, or a
// subagent.
func target(params map[string]any) (sessionID, msgID, jobID string, err error) {
	ref := str(params, "ref")
	if ref == "" {
		sessionID, msgID = str(params, "session"), str(params, "id")
		if sid, job, ok := strings.Cut(sessionID, ":"); ok {
			sessionID, jobID = sid, job
		}
	} else {
		ref = strings.TrimPrefix(ref, "sess:")
		if sid, m, ok := strings.Cut(ref, "#"); ok {
			sessionID, msgID = sid, m
		} else if sid, job, ok := strings.Cut(ref, ":"); ok {
			sessionID, jobID = sid, job
		} else {
			sessionID = ref
		}
	}
	if session.ValidateID(sessionID) != nil {
		return "", "", "", uerr("ref must be sess:<id>#<msg_id> or sess:<id>:<job> (or session and id)")
	}
	if jobID == "" && msgID == "" {
		return "", "", "", uerr("which message? give ref sess:<id>#<msg_id>, or session and id")
	}
	return sessionID, msgID, jobID, nil
}

func notFound(sessionID, msgID string) error {
	if msgID == "" {
		return uerr("no session or subagent %q in this project", short(sessionID, 2*idBytes))
	}
	return uerr("no message %q in session %q of this project", short(msgID, idBytes), short(sessionID, idBytes))
}

// openSession loads a visible session of the caller's project.
func (s *Service) openSession(ctx context.Context, c Caller, sessionID string) (*Transcript, error) {
	db, err := s.shard(c)
	if err != nil {
		return nil, err
	}
	ref, _, ok := s.checkSession(ctx, c, db, sessionID)
	if !ok {
		return nil, notFound(sessionID, "")
	}
	t, err := s.source.Session(ctx, ref)
	if err != nil {
		return nil, notFound(sessionID, "")
	}
	// The object read is checked again: the file could have changed since
	// its header was.
	if t.ID != sessionID || !s.stillIn(t.Header, c.CodebaseKey) || !visible(c, t.Header) {
		return nil, notFound(sessionID, "")
	}
	return t, nil
}

func findMessage(t *Transcript, id string) int {
	for i := range t.Messages {
		m := &t.Messages[i]
		if (m.ID == id || m.EntryID == id) && readable(m) {
			return i
		}
	}
	return -1
}

func (s *Service) read(ctx context.Context, c Caller, params map[string]any) (string, error) {
	sessionID, msgID, jobID, err := target(params)
	if err != nil {
		return "", err
	}
	var head, body string
	if jobID != "" {
		head, body, err = s.readSubagent(ctx, c, sessionID, jobID)
	} else {
		var t *Transcript
		if t, err = s.openSession(ctx, c, sessionID); err == nil {
			i := findMessage(t, msgID)
			if i < 0 {
				return "", notFound(sessionID, msgID)
			}
			m := &t.Messages[i]
			head = s.messageHeader(sessionID, t.Title, m)
			body = messageText(m)
		}
	}
	if err != nil {
		return "", err
	}
	body = RedactArchiveText(body)
	offset := runeStart(body, num(params, "offset", 0, 0, len(body)))
	end := runeStart(body, min(len(body), offset+readPageBytes))
	var sb strings.Builder
	sb.WriteString(head)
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

func (s *Service) readSubagent(ctx context.Context, c Caller, sessionID, jobID string) (string, string, error) {
	db, err := s.shard(c)
	if err != nil {
		return "", "", err
	}
	if _, _, ok := s.checkSession(ctx, c, db, sessionID); !ok {
		return "", "", notFound(sessionID+":"+jobID, "")
	}
	ref, ok := locate(ctx, db, sessionID, jobID)
	if !ok {
		return "", "", notFound(sessionID+":"+jobID, "")
	}
	run, err := s.source.Subagent(ctx, ref)
	if err != nil {
		return "", "", notFound(sessionID+":"+jobID, "")
	}
	ts := run.Finished
	if ts.IsZero() {
		ts = run.Started
	}
	head := fmt.Sprintf("[%s · sess:%s:%s · subagent %q · %s]", s.stamp(ts.Unix()), sessionID, short(jobID, idBytes), short(collapse(run.Title), titleBytes), short(run.Status, idBytes))
	var b strings.Builder
	b.WriteString("Task:\n")
	b.WriteString(run.Task)
	if run.Result != "" {
		b.WriteString("\n\nResult:\n")
		b.WriteString(run.Result)
	}
	if run.Error != "" {
		b.WriteString("\n\nError:\n")
		b.WriteString(run.Error)
	}
	if len(run.Messages) > 0 {
		b.WriteString("\n\nTranscript:\n")
		for i := range run.Messages {
			m := &run.Messages[i]
			fmt.Fprintf(&b, "\n— %s: %s\n", roleLabel(m), clip(messageText(m), windowItemMax*2))
		}
	}
	return head, b.String(), nil
}

func (s *Service) around(ctx context.Context, c Caller, params map[string]any) (string, error) {
	sessionID, msgID, jobID, err := target(params)
	if err != nil {
		return "", err
	}
	if jobID != "" {
		return "", uerr("around works on a session's messages; use read for a subagent")
	}
	before := num(params, "before", defaultWindow, 0, maxWindow)
	after := num(params, "after", defaultWindow, 0, maxWindow)
	t, err := s.openSession(ctx, c, sessionID)
	if err != nil {
		return "", err
	}
	at := findMessage(t, msgID)
	if at < 0 {
		return "", notFound(sessionID, msgID)
	}
	var window []int
	for i := at - 1; i >= 0 && len(window) < before; i-- {
		if readable(&t.Messages[i]) {
			window = append([]int{i}, window...)
		}
	}
	window = append(window, at)
	for i, n := at+1, 0; i < len(t.Messages) && n < after; i++ {
		if readable(&t.Messages[i]) {
			window = append(window, i)
			n++
		}
	}
	share := MaxOutputBytes/len(window) - 2 - len("…")
	var sb strings.Builder
	for _, i := range window {
		m := &t.Messages[i]
		line := "  "
		if i == at {
			line = "» "
		}
		line += s.messageHeader(sessionID, "", m) + " "
		line += clip(RedactArchiveText(messageText(m)), max(0, min(windowItemMax, share-len(line))))
		sb.WriteString(short(line, share))
		sb.WriteString("\n")
	}
	return sb.String(), nil
}

func (s *Service) messageHeader(sessionID, title string, m *Message) string {
	t := ""
	if title != "" {
		t = fmt.Sprintf(" · %q", short(collapse(title), titleBytes))
	}
	return fmt.Sprintf("[%s · sess:%s#%s%s · %s]", s.stamp(m.TS.Unix()), sessionID, short(m.ID, idBytes), t, roleLabel(m))
}

func roleLabel(m *Message) string {
	switch m.Role {
	case "compaction":
		return "compaction summary"
	case "assistant":
		return "assistant"
	case "tool_result":
		if m.ToolName == "ask_user" {
			return responderLabel(m.Custom)
		}
		return "tool " + short(m.ToolName, idBytes)
	case "user":
		if sourceOf(m) == "question_answer" {
			return responderLabel(m.Custom)
		}
		return authorOf(m)
	}
	return short(m.Role, idBytes)
}

// messageText is what read shows of a message: its text, the calls it made
// and placeholders for media.
func messageText(m *Message) string {
	parts := []string{}
	if m.Text != "" {
		parts = append(parts, m.Text)
	}
	for _, c := range m.Calls {
		args, _ := json.Marshal(redactValue(c.Args))
		parts = append(parts, "→ "+c.Name+" "+string(args))
	}
	parts = append(parts, m.Media...)
	if len(m.ModifiedFiles) > 0 {
		parts = append(parts, "Modified files: "+strings.Join(m.ModifiedFiles, ", "))
	}
	return strings.Join(parts, "\n")
}

// ---------------------------------------------------------------------------
// Small helpers
// ---------------------------------------------------------------------------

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

func capOutput(s string) string {
	if len(s) <= MaxOutputBytes {
		return s
	}
	const cut = "\n[output cut at the size limit]"
	return s[:runeStart(s, MaxOutputBytes-len(cut))] + cut
}

func short(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:runeStart(s, n)] + "…"
}

func runeStart(s string, i int) int {
	if i >= len(s) {
		return len(s)
	}
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

func collapse(s string) string { return strings.Join(strings.Fields(s), " ") }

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
