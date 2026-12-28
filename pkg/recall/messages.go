package recall

import (
	"context"
	"database/sql"
	"os"
	"sort"
	"strings"
	"sync"
)

// Bounds of SearchMessages.
const (
	defaultMessageLimit = 20
	maxMessageLimit     = 40
	// messageSlack over-fetches per shard: rows of sessions that fail
	// revalidation are dropped, and HasMore needs one valid row past the limit.
	messageSlack = 10
	// shardParallelism bounds the shards queried at once.
	shardParallelism = 8
	// commonMatches is the match count above which a shard is searched by
	// walking its time index rather than sorting its matches.
	commonMatches = 2000
)

// MessageQuery is a search over the conversation messages of the archive, for
// the person using the web UI.
type MessageQuery struct {
	Text string
	// Keys are the projects to search; nil searches every shard present.
	Keys  []string
	Limit int
	// Readable searches conversation text only, by relevance then recency.
	Readable bool
}

// MessageHit is one message found; MessageID is what the session's own
// history search and the UI address it by.
type MessageHit struct {
	SessionID, SessionTitle, MessageID, Role string
	Kind                                     string // the session's kind, e.g. "owner"
	Timestamp                                int64
	Snippet                                  string
	CWD                                      string // only for readable results
	score                                    float64
}

// MessageResult holds the top hits across the searched projects.
type MessageResult struct {
	Hits    []MessageHit
	HasMore bool
}

// SearchMessages returns user, assistant and ask_user messages holding every
// word of q.Text, newest first by default. Unlike the tool it is not scoped to a
// session's visibility: the caller is the person who owns every session, owner
// conversations and detached ones included. It still drops hits whose session
// no longer exists or no longer belongs to the project it was indexed in. A
// shard that cannot be read is skipped, never failing the search.
func (s *Service) SearchMessages(ctx context.Context, q MessageQuery) (MessageResult, error) {
	text := strings.TrimSpace(q.Text)
	if len(text) > maxQueryBytes {
		return MessageResult{}, uerr("query is longer than %d bytes", maxQueryBytes)
	}
	match, terms := compileQuery(text)
	if match == "" {
		return MessageResult{}, uerr("query has no searchable words")
	}
	limit := q.Limit
	if limit <= 0 {
		limit = defaultMessageLimit
	}
	limit = min(limit, maxMessageLimit)
	keys := q.Keys
	if keys == nil {
		keys = s.shardKeys()
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.QueryTimeout)
	defer cancel()

	var (
		mu   sync.Mutex
		hits []MessageHit
		wg   sync.WaitGroup
		gate = make(chan struct{}, shardParallelism)
	)
	for _, key := range keys {
		wg.Add(1)
		gate <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-gate }()
			got, err := s.searchShard(ctx, key, match, terms, limit+1, q.Readable)
			if err != nil {
				if isCorrupt(err) {
					s.markCorrupt(key)
				}
				return
			}
			mu.Lock()
			hits = append(hits, got...)
			mu.Unlock()
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return MessageResult{}, err
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score < hits[j].score // FTS5 bm25: lower is better.
		}
		if hits[i].Timestamp != hits[j].Timestamp {
			return hits[i].Timestamp > hits[j].Timestamp
		}
		return hits[i].MessageID < hits[j].MessageID
	})
	res := MessageResult{HasMore: len(hits) > limit}
	res.Hits = hits[:min(len(hits), limit)]
	return res, nil
}

// shardKeys lists the projects that have a shard on disk.
func (s *Service) shardKeys() []string {
	entries, err := os.ReadDir(s.cfg.CodebasesDir)
	if err != nil {
		return nil
	}
	var keys []string
	for _, e := range entries {
		if e.IsDir() {
			keys = append(keys, e.Name())
		}
	}
	return keys
}

type messageRow struct {
	id                                  int64
	sessionID, docID, role, title, kind string
	ts                                  int64
	score                               float64
}

// searchShard returns up to n of the shard's top valid hits. Ranking reads
// no text: the bodies are fetched only for the rows kept, as the tool does.
func (s *Service) searchShard(ctx context.Context, key, match string, terms []string, n int, readable bool) ([]MessageHit, error) {
	db, err := s.reader(key)
	if err != nil || db == nil {
		return nil, err
	}
	from := `docs_fts JOIN docs d ON d.id = docs_fts.rowid`
	where := `docs_fts MATCH ?`
	score, order := `0`, `d.ts DESC, d.id DESC`
	if readable {
		// Restrict the whole expression to body: a turn can contain both
		// prose and tool calls, whose names and arguments live in scent.
		match = `body : (` + match + `)`
		// authorOf distinguishes actual user input from events and agent
		// prompts stored with the user role. Never infer this from prose.
		where += ` AND (d.role != 'user' OR d.author = 'user' OR d.author GLOB 'user (via *'
			OR d.author = 'user, asking about an open question')
			AND d.author != 'ask_user answer, answered by an automation'`
		score, order = `bm25(docs_fts)`, `score, d.ts DESC, d.doc_id`
	} else {
		// For a rare query drive from the matches; for a common one walk
		// the time index newest-first and stop at the first n that match.
		var matches int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM docs_fts WHERE docs_fts MATCH ?`, match).Scan(&matches); err != nil {
			return nil, err
		}
		if matches > commonMatches {
			from = `docs d INDEXED BY docs_ts`
			where = `d.id IN (SELECT rowid FROM docs_fts WHERE docs_fts MATCH ?)`
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT d.id, d.session_id, d.doc_id, d.role, d.ts, s.title, s.kind, `+score+` AS score
		FROM `+from+` JOIN sessions s ON s.session_id = d.session_id
		WHERE `+where+` AND d.job_id = '' AND d.role IN ('user','assistant','ask_user')
		ORDER BY `+order+` LIMIT ?`, match, n+messageSlack)
	if err != nil {
		return nil, err
	}
	var cands []messageRow
	for rows.Next() {
		var r messageRow
		if err := rows.Scan(&r.id, &r.sessionID, &r.docID, &r.role, &r.ts, &r.title, &r.kind, &r.score); err != nil {
			_ = rows.Close()
			return nil, err
		}
		cands = append(cands, r)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// A caller that is the session itself always sees it, so checkSession here
	// revalidates only existence and project membership.
	valid := map[string]Header{}
	checked := map[string]bool{}
	var kept []messageRow
	for _, r := range cands {
		if !checked[r.sessionID] {
			checked[r.sessionID] = true
			if _, h, ok := s.checkSession(ctx, Caller{SessionID: r.sessionID, CodebaseKey: key}, db, r.sessionID); ok {
				valid[r.sessionID] = h
			}
		}
		if _, ok := valid[r.sessionID]; ok {
			if kept = append(kept, r); len(kept) == n {
				break
			}
		}
	}
	if len(kept) == 0 {
		return nil, nil
	}
	bodies, err := fetchBodies(ctx, db, kept)
	if err != nil {
		return nil, err
	}
	out := make([]MessageHit, 0, len(kept))
	for _, r := range kept {
		b := bodies[r.id]
		title := valid[r.sessionID].Title
		if title == "" {
			title = r.title
		}
		hit := MessageHit{
			SessionID:    r.sessionID,
			SessionTitle: RedactArchiveText(collapse(title)),
			MessageID:    r.docID,
			Role:         r.role,
			Kind:         r.kind,
			Timestamp:    r.ts,
			score:        r.score,
		}
		if readable {
			hit.CWD = valid[r.sessionID].CWD
			b[1] = "" // Never fall back to a tool call for the snippet.
		}
		hit.Snippet = RedactArchiveText(makeSnippet(b[0], b[1], terms))
		out = append(out, hit)
	}
	return out, nil
}

func fetchBodies(ctx context.Context, db *sql.DB, rows []messageRow) (map[int64][2]string, error) {
	marks := strings.TrimSuffix(strings.Repeat("?,", len(rows)), ",")
	args := make([]any, len(rows))
	for i, r := range rows {
		args[i] = r.id
	}
	got, err := db.QueryContext(ctx, `SELECT id, body, scent FROM docs WHERE id IN (`+marks+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = got.Close() }()
	out := make(map[int64][2]string, len(rows))
	for got.Next() {
		var id int64
		var b [2]string
		if err := got.Scan(&id, &b[0], &b[1]); err != nil {
			return nil, err
		}
		out[id] = b
	}
	return out, got.Err()
}
