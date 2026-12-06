// Package recall is a derived, per-project full-text index over the session
// transcripts, and the read-only `recall` tool that searches it.
//
// The transcripts under sessions/ stay the only source of truth. Each project
// (core.CodebaseKey) gets its own codebases/<key>/archive.sqlite, kept up to
// date by one background goroutine that polls the session files: nothing on
// the path of a turn calls into this package or waits on its locks. Deleting a
// shard loses nothing; the next pass rebuilds it from the transcripts.
package recall

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

const (
	defaultPoll = 20 * time.Second
	// defaultQueryTimeout keeps a broad query from holding a turn (I5).
	defaultQueryTimeout = 5 * time.Second
	// A transcript larger than bigFile is reindexed at most every bigFileGap:
	// the largest owner conversations are rewritten on every turn, and
	// decoding them each poll would cost CPU for no reader.
	bigFile    = 32 << 20
	bigFileGap = 2 * time.Minute
	resolveTTL = 10 * time.Minute
	// minFreeDisk is the share of the disk the index never eats into: below
	// it nothing new is indexed (removals still are) until space comes back.
	// The index is derived; the sessions it would crowd out are not.
	minFreeDisk = 0.05
)

// Config configures a Service.
type Config struct {
	// SessionsDir is the session store root (~/.config/moa/sessions).
	SessionsDir string
	// CodebasesDir holds one directory per CodebaseKey (~/.config/moa/codebases).
	CodebasesDir string
	// Source overrides the transcript store; nil reads SessionsDir.
	Source TranscriptSource
	// Poll is the interval between incremental passes; zero is 20 s.
	Poll time.Duration
	// QueryTimeout bounds one recall call, waiting for a connection
	// included; zero is 5 s.
	QueryTimeout time.Duration
}

// Caller is who a recall tool answers for, fixed by the server when the tool
// is built. The model supplies neither identity nor scope.
type Caller struct {
	SessionID   string
	Owner       bool
	CodebaseKey string
}

// Service owns the shards and the indexing loop.
type Service struct {
	cfg    Config
	source TranscriptSource
	now    func() time.Time

	// syncMu serializes passes; the writers belong to whoever holds it.
	syncMu  sync.Mutex
	writers map[string]*sql.DB
	// known is what each indexed transcript was indexed from, by locator.
	known  map[string]knownSource
	loaded bool

	mu          sync.Mutex
	readers     map[string]*sql.DB
	readerEpoch map[string]uint64
	keys        map[string]resolved
	// corrupt are the shards found unreadable since the last pass, which
	// rebuilds them.
	corrupt map[string]bool
	closed  bool

	cancel context.CancelFunc
	done   chan struct{}

	// freeSpace reports the available share of the disk holding a
	// directory; diskLow remembers the last verdict, to log only changes.
	freeSpace func(dir string) (float64, error)
	diskLow   bool
}

type knownSource struct {
	ref     Ref
	key     string
	indexed time.Time
}

type resolved struct {
	key string
	ok  bool
	at  time.Time
}

// New returns a Service. It does nothing until Start or Sync.
func New(cfg Config) *Service {
	if cfg.Poll <= 0 {
		cfg.Poll = defaultPoll
	}
	if cfg.QueryTimeout <= 0 {
		cfg.QueryTimeout = defaultQueryTimeout
	}
	src := cfg.Source
	if src == nil {
		src = NewFileSource(cfg.SessionsDir)
	}
	return &Service{
		cfg:         cfg,
		source:      src,
		now:         time.Now,
		freeSpace:   freeFraction,
		writers:     map[string]*sql.DB{},
		known:       map[string]knownSource{},
		readers:     map[string]*sql.DB{},
		readerEpoch: map[string]uint64{},
		keys:        map[string]resolved{},
		corrupt:     map[string]bool{},
	}
}

// Start runs the indexing loop until ctx ends or Close: a first pass that
// backfills every project at a moderate pace, then a pass every Poll.
func (s *Service) Start(ctx context.Context) {
	s.mu.Lock()
	if s.closed || s.cancel != nil {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.done = make(chan struct{})
	s.mu.Unlock()
	go func() {
		defer close(s.done)
		start := time.Now()
		stats, err := s.sync(ctx, true)
		if err != nil && ctx.Err() == nil {
			slog.Warn("recall: first pass failed", "error", err)
		} else if ctx.Err() == nil {
			slog.Info("recall: index up to date", "indexed", stats.indexed, "dropped", stats.dropped, "skipped", stats.skipped, "elapsed", time.Since(start).Round(time.Millisecond))
		}
		ticker := time.NewTicker(s.cfg.Poll)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := s.sync(ctx, false); err != nil && ctx.Err() == nil {
					slog.Warn("recall: pass failed", "error", err)
				}
			}
		}
	}()
}

// Close stops the loop and closes every shard. It is idempotent.
func (s *Service) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	cancel, done := s.cancel, s.done
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	s.syncMu.Lock()
	for k, db := range s.writers {
		_ = db.Close()
		delete(s.writers, k)
	}
	s.syncMu.Unlock()
	s.mu.Lock()
	readersToClose := make([]*sql.DB, 0, len(s.readers))
	for k, db := range s.readers {
		readersToClose = append(readersToClose, db)
		delete(s.readers, k)
	}
	s.mu.Unlock()
	for _, db := range readersToClose {
		_ = db.Close()
	}
}

// Sync runs one full incremental pass now.
func (s *Service) Sync(ctx context.Context) error {
	_, err := s.sync(ctx, false)
	return err
}

func (s *Service) shardPath(key string) string {
	return filepath.Join(s.cfg.CodebasesDir, key, archiveName)
}

// Project names the project of a session from the key recorded when it was
// created (recordedKey, "" when none) and its directory, by the rule the
// index files sessions with, so the server gives each session the same. ok
// is false when nothing names it: the directory is gone and was not a
// worktree of a bare-repository checkout.
func (s *Service) Project(recordedKey, cwd string) (string, bool) {
	return s.project(Header{CodebaseKey: recordedKey, CWD: cwd})
}

// project names the project a session belongs to:
//   - the key recorded at creation, when there is one;
//   - else the repository of its directory (worktrees of one repository
//     share it);
//   - else, for a directory outside any repository, the directory itself,
//     even if repositories live below it (none is merged with another);
//   - else, if the directory is gone, the repository of the nearest
//     directory left above it, only when that one holds a bare repository
//     and its worktrees (a removed worktree of such a checkout).
//
// The indexer and the read-time checks both go through here, so they always
// agree.
func (s *Service) project(h Header) (string, bool) {
	if h.CodebaseKey != "" {
		return h.CodebaseKey, true
	}
	return s.resolve(h.CWD)
}

// resolve maps a session's working directory to its project, as described
// on project.
func (s *Service) resolve(cwd string) (string, bool) {
	if cwd == "" || !filepath.IsAbs(cwd) {
		return "", false
	}
	s.mu.Lock()
	r, ok := s.keys[cwd]
	s.mu.Unlock()
	if ok && s.now().Sub(r.at) < resolveTTL {
		return r.key, r.ok
	}
	r = resolved{at: s.now()}
	if info, err := os.Stat(cwd); err == nil && info.IsDir() {
		r.key, r.ok = resolveDir(cwd), true
	} else if errors.Is(err, os.ErrNotExist) {
		r.key, r.ok = resolveGone(cwd)
	}
	s.mu.Lock()
	s.keys[cwd] = r
	s.mu.Unlock()
	return r.key, r.ok
}

// resolveDir is core.CodebaseKey: the repository's key, or for a directory
// outside any repository, the key of that directory alone.
func resolveDir(cwd string) string {
	canonical, err := core.CanonicalizePath(cwd)
	if err != nil {
		canonical = filepath.Clean(cwd)
	}
	return core.CodebaseKey(canonical)
}

// resolveGone answers for a directory that no longer exists. Nothing but a
// bare-repository container is trusted: any other guess could put a session
// in a project it never belonged to.
func resolveGone(cwd string) (string, bool) {
	for dir := filepath.Dir(filepath.Clean(cwd)); ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if err == nil {
			if !info.IsDir() {
				return "", false
			}
			canonical, err := core.CanonicalizePath(dir)
			if err != nil {
				canonical = dir
			}
			return core.BareContainerCodebaseKey(canonical)
		}
		if !errors.Is(err, os.ErrNotExist) || dir == filepath.Dir(dir) {
			return "", false
		}
	}
}

// gone reports a working directory that no longer exists.
func gone(cwd string) bool {
	_, err := os.Stat(cwd)
	return errors.Is(err, os.ErrNotExist)
}

type passStats struct{ indexed, dropped, skipped int }

func (s *Service) writer(key string) (*sql.DB, error) {
	if db := s.writers[key]; db != nil {
		return db, nil
	}
	// Opening may rebuild a stale shard; a reader of the old file must go.
	// Detach under s.mu and close outside the lock so in-flight queries do
	// not stall concurrent readers across all projects.
	s.mu.Lock()
	s.readerEpoch[key]++
	oldReader := s.readers[key]
	if oldReader != nil {
		delete(s.readers, key)
	}
	s.mu.Unlock()
	if oldReader != nil {
		_ = oldReader.Close()
	}
	db, err := openWriter(s.shardPath(key), key)
	if err != nil {
		return nil, s.checkCorrupt(key, err)
	}
	s.writers[key] = db
	return db, nil
}

// markCorrupt flags a shard for the next pass to delete and rebuild.
func (s *Service) markCorrupt(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.corrupt[key] {
		slog.Warn("recall: shard is corrupt, rebuilding it on the next pass", "codebase", key)
	}
	s.corrupt[key] = true
}

// checkCorrupt flags the shard of key when err says it is corrupt, and
// returns err unchanged.
func (s *Service) checkCorrupt(key string, err error) error {
	if err != nil && isCorrupt(err) {
		s.markCorrupt(key)
	}
	return err
}

// rebuildCorrupt deletes the shards flagged corrupt and forgets what they
// held, so this pass indexes those sessions again from their transcripts.
// Called with syncMu held.
func (s *Service) rebuildCorrupt() {
	s.mu.Lock()
	keys := make([]string, 0, len(s.corrupt))
	readersToClose := make([]*sql.DB, 0, len(s.corrupt))
	for key := range s.corrupt {
		keys = append(keys, key)
		s.readerEpoch[key]++
		if r := s.readers[key]; r != nil {
			readersToClose = append(readersToClose, r)
			delete(s.readers, key)
		}
	}
	s.mu.Unlock()
	for _, r := range readersToClose {
		_ = r.Close()
	}
	for _, key := range keys {
		if w := s.writers[key]; w != nil {
			_ = w.Close()
			delete(s.writers, key)
		}
		if err := removeShard(s.shardPath(key)); err != nil {
			slog.Warn("recall: cannot remove corrupt shard", "codebase", key, "error", err)
			continue
		}
		for loc, k := range s.known {
			if k.key == key {
				delete(s.known, loc)
			}
		}
		s.mu.Lock()
		s.readerEpoch[key]++
		delete(s.corrupt, key)
		s.mu.Unlock()
	}
}

// loadKnown reads, once, what every existing shard was built from, so the
// first pass after a restart only reindexes what changed meanwhile.
func (s *Service) loadKnown(ctx context.Context) {
	s.loaded = true
	dirs, err := os.ReadDir(s.cfg.CodebasesDir)
	if err != nil {
		return
	}
	for _, d := range dirs {
		key := d.Name()
		if !d.IsDir() {
			continue
		}
		if _, err := os.Stat(s.shardPath(key)); err != nil {
			continue
		}
		db, err := s.writer(key)
		if err != nil {
			slog.Warn("recall: shard unavailable", "codebase", key, "error", err)
			continue
		}
		rows, err := db.QueryContext(ctx, `SELECT session_id, job_id, locator, sig FROM sources`)
		if err != nil {
			_ = s.checkCorrupt(key, err)
			continue
		}
		for rows.Next() {
			var r Ref
			if rows.Scan(&r.SessionID, &r.JobID, &r.Locator, &r.Sig) == nil {
				s.known[r.Locator] = knownSource{ref: r, key: key}
			}
		}
		_ = rows.Close()
	}
}

func (s *Service) sync(ctx context.Context, pace bool) (passStats, error) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	var st passStats
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return st, errors.New("recall: closed")
	}
	if !s.loaded {
		s.loadKnown(ctx)
	}
	s.rebuildCorrupt()
	refs, err := s.source.List(ctx)
	if err != nil {
		return st, err
	}
	present := make(map[string]bool, len(refs))
	var sessions, subagents []Ref
	for _, r := range refs {
		present[r.Locator] = true
		if r.JobID == "" {
			sessions = append(sessions, r)
		} else {
			subagents = append(subagents, r)
		}
	}
	var errs []error
	// Transcripts that are gone leave the index first.
	for loc, k := range s.known {
		if present[loc] {
			continue
		}
		if err := s.drop(ctx, k); err != nil {
			errs = append(errs, err)
			continue
		}
		st.dropped++
	}
	// sessionKey is where each session is indexed after this pass; its
	// subagents follow it.
	sessionKey := map[string]string{}
	for _, r := range sessions {
		if err := ctx.Err(); err != nil {
			return st, err
		}
		key, err := s.syncSession(ctx, r, pace, &st)
		if err != nil {
			errs = append(errs, err)
		}
		if key != "" {
			sessionKey[r.SessionID] = key
		}
	}
	for _, r := range subagents {
		if err := ctx.Err(); err != nil {
			return st, err
		}
		if err := s.syncSubagent(ctx, r, sessionKey[r.SessionID], pace, &st); err != nil {
			errs = append(errs, err)
		}
	}
	return st, errors.Join(errs...)
}

func (s *Service) drop(ctx context.Context, k knownSource) error {
	db, err := s.writer(k.key)
	if err != nil {
		return err
	}
	if err := dropSource(ctx, db, k.ref.SessionID, k.ref.JobID); err != nil {
		return s.checkCorrupt(k.key, err)
	}
	delete(s.known, k.ref.Locator)
	return nil
}

// syncSession brings one session up to date and returns the project it is
// indexed in ("" when none).
func (s *Service) syncSession(ctx context.Context, r Ref, pace bool, st *passStats) (string, error) {
	k, had := s.known[r.Locator]
	if had && k.ref.Sig == r.Sig {
		return k.key, nil
	}
	if had && s.throttled(r, k) {
		st.skipped++
		return k.key, nil
	}
	if s.lowOnDisk() {
		st.skipped++
		return keyIf(had, k), nil
	}
	h, err := s.source.Header(ctx, r)
	if err != nil {
		st.skipped++
		return keyIf(had, k), nil
	}
	key, ok := s.project(h)
	if !ok && had && gone(h.CWD) {
		// Its directory is gone and nothing names its project now: the
		// session stays in the project it was indexed in.
		key, ok = k.key, true
	}
	if had && key != k.key {
		if err := s.drop(ctx, k); err != nil {
			return "", err
		}
	}
	if !ok {
		st.skipped++
		return "", nil
	}
	start := time.Now()
	t, err := s.source.Session(ctx, r)
	if err != nil {
		st.skipped++
		return keyIf(had && key == k.key, k), nil
	}
	db, err := s.writer(key)
	if err != nil {
		return "", err
	}
	if err := replaceDocs(ctx, db, r.SessionID, "", r.Locator, r.Sig, &t.Header, sessionDocs(t)); err != nil {
		return "", s.checkCorrupt(key, err)
	}
	s.known[r.Locator] = knownSource{ref: r, key: key, indexed: s.now()}
	st.indexed++
	s.rest(ctx, pace, start)
	return key, nil
}

func keyIf(cond bool, k knownSource) string {
	if cond {
		return k.key
	}
	return ""
}

func (s *Service) syncSubagent(ctx context.Context, r Ref, key string, pace bool, st *passStats) error {
	k, had := s.known[r.Locator]
	if had && k.key != key {
		if err := s.drop(ctx, k); err != nil {
			return err
		}
		had = false
	}
	if key == "" {
		return nil
	}
	if had && k.ref.Sig == r.Sig {
		return nil
	}
	if s.lowOnDisk() {
		st.skipped++
		return nil
	}
	start := time.Now()
	run, err := s.source.Subagent(ctx, r)
	if err != nil {
		st.skipped++
		return nil
	}
	db, err := s.writer(key)
	if err != nil {
		return err
	}
	if err := replaceDocs(ctx, db, r.SessionID, r.JobID, r.Locator, r.Sig, nil, []doc{subagentDoc(run)}); err != nil {
		return s.checkCorrupt(key, err)
	}
	s.known[r.Locator] = knownSource{ref: r, key: key, indexed: s.now()}
	st.indexed++
	s.rest(ctx, pace, start)
	return nil
}

// lowOnDisk reports that the disk holding the index has less than
// minFreeDisk available, logging when that starts and ends. An unknown
// answer does not stop indexing. Called with syncMu held.
func (s *Service) lowOnDisk() bool {
	dir := s.cfg.CodebasesDir
	for {
		if _, err := os.Stat(dir); err == nil || dir == filepath.Dir(dir) {
			break
		}
		dir = filepath.Dir(dir)
	}
	free, err := s.freeSpace(dir)
	low := err == nil && free < minFreeDisk
	if low != s.diskLow {
		if low {
			slog.Warn("recall: disk almost full, indexing paused", "free_pct", fmt.Sprintf("%.1f", free*100), "min_pct", minFreeDisk*100, "dir", dir)
		} else {
			slog.Info("recall: disk space back, indexing resumed", "dir", dir)
		}
		s.diskLow = low
	}
	return low
}

// throttled reports a big transcript indexed too recently to decode again.
func (s *Service) throttled(r Ref, k knownSource) bool {
	if k.indexed.IsZero() || s.now().Sub(k.indexed) >= bigFileGap {
		return false
	}
	info, err := os.Stat(r.Locator)
	return err == nil && info.Size() > bigFile
}

// rest paces the backfill at about half a core: it sleeps as long as the
// last transcript took, so a first pass over months of sessions never
// competes with live sessions for the whole CPU.
func (s *Service) rest(ctx context.Context, pace bool, start time.Time) {
	if !pace {
		return
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Since(start)):
	}
}

// reader returns the query handle of a shard, or nil when it does not exist.
func (s *Service) reader(key string) (*sql.DB, error) {
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return nil, errors.New("recall: closed")
		}
		if s.corrupt[key] {
			s.mu.Unlock()
			return nil, nil
		}
		if db := s.readers[key]; db != nil {
			s.mu.Unlock()
			return db, nil
		}
		epoch := s.readerEpoch[key]
		s.mu.Unlock()

		// Open outside s.mu: openReader stats the file and runs checkMeta with
		// SQLite's busy_timeout, which must not stall other shards or resolve().
		db, err := openReader(s.shardPath(key), key)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, nil
			}
			if isCorrupt(err) {
				s.markCorrupt(key)
			}
			return nil, err
		}

		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = db.Close()
			return nil, errors.New("recall: closed")
		}
		if s.corrupt[key] {
			s.mu.Unlock()
			_ = db.Close()
			return nil, nil
		}
		if s.readerEpoch[key] != epoch {
			// writer() or rebuildCorrupt() invalidated/rebuilt the shard while
			// openReader was running; discard the stale handle and retry.
			s.mu.Unlock()
			_ = db.Close()
			continue
		}
		if existing := s.readers[key]; existing != nil {
			s.mu.Unlock()
			_ = db.Close()
			return existing, nil
		}
		s.readers[key] = db
		s.mu.Unlock()
		return db, nil
	}
}
