package recall

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"

	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	archiveName   = "archive.sqlite"
	schemaVersion = 2
	// busyTimeoutMS bounds how long any statement waits for a lock. Nothing in
	// a turn waits on it; a tool call that hits it answers with an error.
	busyTimeoutMS = 3000
)

const schema = `
CREATE TABLE meta(key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE sources(
	session_id TEXT NOT NULL,
	job_id     TEXT NOT NULL,
	locator    TEXT NOT NULL,
	sig        TEXT NOT NULL,
	PRIMARY KEY(session_id, job_id)
);
CREATE TABLE sessions(
	session_id TEXT PRIMARY KEY,
	title      TEXT NOT NULL,
	kind       TEXT NOT NULL,
	detached   INTEGER NOT NULL,
	created    INTEGER NOT NULL,
	updated    INTEGER NOT NULL
);
CREATE TABLE docs(
	id         INTEGER PRIMARY KEY,
	session_id TEXT NOT NULL,
	job_id     TEXT NOT NULL,
	doc_id     TEXT NOT NULL,
	seq        INTEGER NOT NULL,
	ts         INTEGER NOT NULL,
	role       TEXT NOT NULL,
	author     TEXT NOT NULL,
	title      TEXT NOT NULL,
	body       TEXT NOT NULL,
	scent      TEXT NOT NULL,
	hash       TEXT NOT NULL,
	UNIQUE(session_id, job_id, doc_id)
);
CREATE INDEX docs_ts ON docs(ts);
CREATE VIRTUAL TABLE docs_fts USING fts5(
	title, body, scent,
	content='docs', content_rowid='id',
	tokenize='unicode61 remove_diacritics 2',
	prefix='3'
);
-- Without it, a deleted row's tokens stay in the FTS segments until a merge
-- rewrites them: deleting a session must take its text out of the file.
INSERT INTO docs_fts(docs_fts, rank) VALUES ('secure-delete', 1);
CREATE TRIGGER docs_ai AFTER INSERT ON docs BEGIN
	INSERT INTO docs_fts(rowid, title, body, scent) VALUES (new.id, new.title, new.body, new.scent);
END;
CREATE TRIGGER docs_ad AFTER DELETE ON docs BEGIN
	INSERT INTO docs_fts(docs_fts, rowid, title, body, scent) VALUES ('delete', old.id, old.title, old.body, old.scent);
END;
`

func dsn(path string, writer bool) string {
	u := url.URL{Scheme: "file", Path: path}
	q := url.Values{}
	q.Add("_pragma", "busy_timeout("+strconv.Itoa(busyTimeoutMS)+")")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	if writer {
		// Deleted rows are zeroed, so a deleted session does not linger in
		// free pages of the file.
		q.Add("_pragma", "secure_delete(1)")
		q.Set("_txlock", "immediate")
	} else {
		q.Add("_pragma", "query_only(1)")
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// shardFiles are the files that make up one shard on disk.
func shardFiles(path string) []string {
	return []string{path, path + "-wal", path + "-shm", path + "-journal"}
}

func removeShard(path string) error {
	var errs []error
	for _, f := range shardFiles(path) {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// openWriter opens a shard for writing, creating it if needed. A shard of
// another schema, redactor or codebase is deleted and created anew: it is
// derived data, and patching it in place could keep text the current rules
// would have redacted.
func openWriter(path, key string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, fresh, err := tryOpenWriter(path, key)
	if err == nil {
		if fresh {
			if err := initShard(db, key); err != nil {
				_ = db.Close()
				return nil, err
			}
		}
		return db, nil
	}
	if !errors.Is(err, errStale) {
		return nil, err
	}
	if err := removeShard(path); err != nil {
		return nil, err
	}
	db, _, err = tryOpenWriter(path, key)
	if err != nil {
		return nil, err
	}
	if err := initShard(db, key); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

var errStale = errors.New("recall: shard written by another schema or redactor")

func tryOpenWriter(path, key string) (db *sql.DB, fresh bool, err error) {
	if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, false, err
		}
		_ = f.Close()
		fresh = true
	}
	db, err = sql.Open("sqlite", dsn(path, true))
	if err != nil {
		return nil, false, err
	}
	db.SetMaxOpenConns(1)
	if fresh {
		return db, true, nil
	}
	if err := checkMeta(db, key); err != nil {
		_ = db.Close()
		return nil, false, err
	}
	return db, false, nil
}

func initShard(db *sql.DB, key string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(schema); err != nil {
		return err
	}
	for k, v := range map[string]string{
		"schema_version":   strconv.Itoa(schemaVersion),
		"redactor_version": strconv.Itoa(redactorVersion),
		"codebase_key":     key,
	} {
		if _, err := tx.Exec(`INSERT INTO meta(key, value) VALUES (?, ?)`, k, v); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// checkMeta verifies a shard belongs to key and was written by these rules.
func checkMeta(db *sql.DB, key string) error {
	rows, err := db.Query(`SELECT key, value FROM meta`)
	if err != nil {
		// A lock is not a reason to delete anything: only a shard that
		// answers, and answers wrong, is stale.
		if isBusy(err) {
			return err
		}
		return fmt.Errorf("%w: %w", errStale, err)
	}
	defer func() { _ = rows.Close() }()
	meta := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return err
		}
		meta[k] = v
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if meta["codebase_key"] != key {
		return fmt.Errorf("%w: codebase %q", errStale, meta["codebase_key"])
	}
	if meta["schema_version"] != strconv.Itoa(schemaVersion) || meta["redactor_version"] != strconv.Itoa(redactorVersion) {
		return errStale
	}
	return nil
}

// openReader opens a shard for queries. It never creates one.
func openReader(path, key string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn(path, false))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if err := checkMeta(db, key); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// doc is one searchable row.
type doc struct {
	JobID  string
	DocID  string
	Seq    int
	TS     int64
	Role   string
	Author string
	Title  string
	Body   string
	Scent  string
}

func (d *doc) hash() string {
	h := sha256.New()
	for _, s := range []string{d.JobID, d.DocID, strconv.Itoa(d.Seq), strconv.FormatInt(d.TS, 10), d.Role, d.Author, d.Title, d.Body, d.Scent} {
		h.Write([]byte(strconv.Itoa(len(s))))
		h.Write([]byte{0})
		h.Write([]byte(s))
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// replaceDocs makes the documents of (sessionID, jobID) exactly docs,
// touching only the rows that changed, and records the source signature.
func replaceDocs(ctx context.Context, db *sql.DB, sessionID, jobID, locator, sig string, sess *Header, docs []doc) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	existing := map[string]string{}
	rows, err := tx.QueryContext(ctx, `SELECT doc_id, hash FROM docs WHERE session_id = ? AND job_id = ?`, sessionID, jobID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, h string
		if err := rows.Scan(&id, &h); err != nil {
			_ = rows.Close()
			return err
		}
		existing[id] = h
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	want := make(map[string]bool, len(docs))
	for i := range docs {
		d := &docs[i]
		want[d.DocID] = true
		h := d.hash()
		if old, ok := existing[d.DocID]; ok {
			if old == h {
				continue
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM docs WHERE session_id = ? AND job_id = ? AND doc_id = ?`, sessionID, jobID, d.DocID); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO docs(session_id, job_id, doc_id, seq, ts, role, author, title, body, scent, hash) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
			sessionID, jobID, d.DocID, d.Seq, d.TS, d.Role, d.Author, d.Title, d.Body, d.Scent, h); err != nil {
			return err
		}
	}
	for id := range existing {
		if !want[id] {
			if _, err := tx.ExecContext(ctx, `DELETE FROM docs WHERE session_id = ? AND job_id = ? AND doc_id = ?`, sessionID, jobID, id); err != nil {
				return err
			}
		}
	}
	if sess != nil {
		detached := 0
		if sess.Detached {
			detached = 1
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO sessions(session_id, title, kind, detached, created, updated) VALUES (?,?,?,?,?,?)
			ON CONFLICT(session_id) DO UPDATE SET title=excluded.title, kind=excluded.kind, detached=excluded.detached, created=excluded.created, updated=excluded.updated`,
			sessionID, RedactArchiveText(sess.Title), sess.Kind, detached, sess.Created.Unix(), sess.Updated.Unix()); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sources(session_id, job_id, locator, sig) VALUES (?,?,?,?)
		ON CONFLICT(session_id, job_id) DO UPDATE SET locator=excluded.locator, sig=excluded.sig`, sessionID, jobID, locator, sig); err != nil {
		return err
	}
	return tx.Commit()
}

// dropSource removes a transcript from a shard; dropping a session (jobID "")
// removes its subagents with it.
func dropSource(ctx context.Context, db *sql.DB, sessionID, jobID string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if jobID == "" {
		for _, q := range []string{
			`DELETE FROM docs WHERE session_id = ?`,
			`DELETE FROM sources WHERE session_id = ?`,
			`DELETE FROM sessions WHERE session_id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, sessionID); err != nil {
				return err
			}
		}
	} else {
		for _, q := range []string{
			`DELETE FROM docs WHERE session_id = ? AND job_id = ?`,
			`DELETE FROM sources WHERE session_id = ? AND job_id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, sessionID, jobID); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func isBusy(err error) bool {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return false
	}
	switch se.Code() & 0xff {
	case sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED:
		return true
	}
	return false
}

// isCorrupt reports a shard SQLite cannot read as a database. It is derived
// data: such a shard is deleted and rebuilt, never repaired.
func isCorrupt(err error) bool {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return false
	}
	switch se.Code() & 0xff {
	case sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_NOTADB:
		return true
	}
	return false
}
