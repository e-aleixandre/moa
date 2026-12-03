package recall

import (
	"database/sql"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func openRaw(t *testing.T, path string) *sql.DB {
	t.Helper()
	u := url.URL{Scheme: "file", Path: path}
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(2000)")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	return db
}

func setMeta(t *testing.T, path, key, value string) {
	t.Helper()
	db := openRaw(t, path)
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`UPDATE meta SET value = ? WHERE key = ?`, value, key); err != nil {
		t.Fatal(err)
	}
}

func getMeta(t *testing.T, path, key string) string {
	t.Helper()
	db := openRaw(t, path)
	defer func() { _ = db.Close() }()
	var v string
	if err := db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// lockExclusive takes the database in exclusive locking mode with a write
// pending, so no other connection can read or write it until unlock.
func lockExclusive(t *testing.T, path string) func() {
	t.Helper()
	db := openRaw(t, path)
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(t.Context(), `PRAGMA locking_mode=EXCLUSIVE`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(t.Context(), `BEGIN EXCLUSIVE`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(t.Context(), `UPDATE meta SET value = value WHERE key = 'schema_version'`); err != nil {
		t.Fatal(err)
	}
	return func() {
		_, _ = conn.ExecContext(t.Context(), `ROLLBACK`)
		_ = conn.Close()
		_ = db.Close()
	}
}

// dump is the logical content of one shard: every session and document by
// canonical key, without rowids, so two builds can be compared.
func (s *Service) dump(t *testing.T, key string) string {
	t.Helper()
	db := openRaw(t, s.shardPath(key))
	defer func() { _ = db.Close() }()
	var sb strings.Builder
	rows, err := db.Query(`SELECT session_id, title, kind, detached, created, updated FROM sessions ORDER BY session_id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, title, kind string
		var detached int
		var created, updated int64
		if err := rows.Scan(&id, &title, &kind, &detached, &created, &updated); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&sb, "S %s %q %s %d %d %d\n", id, title, kind, detached, created, updated)
	}
	_ = rows.Close()
	rows, err = db.Query(`SELECT session_id, job_id, doc_id, seq, ts, role, author, title, body, scent FROM docs ORDER BY session_id, job_id, doc_id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var sid, job, doc, role, author, title, body, scent string
		var seq, ts int64
		if err := rows.Scan(&sid, &job, &doc, &seq, &ts, &role, &author, &title, &body, &scent); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&sb, "D %s/%s/%s %d %d %s %q %q %q %q\n", sid, job, doc, seq, ts, role, author, title, body, scent)
	}
	_ = rows.Close()
	// The full-text index must agree with its content table.
	if _, err := db.Exec(`INSERT INTO docs_fts(docs_fts, rank) VALUES('integrity-check', 1)`); err != nil {
		t.Fatalf("fts integrity: %v", err)
	}
	return sb.String()
}
