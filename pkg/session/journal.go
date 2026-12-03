package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The journal (<id>.wal.jsonl) holds what a session gained since its .json
// was last published, so a save that must be on disk before the provider is
// called (an admitted prompt, a question's answer) appends a few entries
// instead of rewriting the whole transcript. The next full save publishes
// everything and retires it; loading merges it. At rest, after an orderly
// close, only the .json files remain.
//
// One record per line. A record continues the state it names (base_count
// entries ending in base_leaf) of the .json it was written over, identified
// by that file's size, modification time and inode: a journal left behind by a
// crash after a newer .json was published names the older file and is
// ignored, so no record is ever applied twice.
const journalVersion = 1

type journalRecord struct {
	V         int     `json:"v"`
	FileSize  int64   `json:"file_size"`
	FileMtime int64   `json:"file_mtime"`
	FileIno   uint64  `json:"file_ino,omitempty"`
	BaseCount int     `json:"base_count"`
	BaseLeaf  string  `json:"base_leaf"`
	Leaf      string  `json:"leaf"`
	Entries   []Entry `json:"entries"`
}

// ErrJournalBase reports an append whose base is not where the session's
// journal ends: the caller's idea of the disk is not the disk.
var ErrJournalBase = errors.New("session: the journal does not end at the given base")

// fileStamp identifies one published session file. Every publish creates a
// new file (a renamed temporary), so its inode differs from the file it
// replaced even when size and modification time coincide.
type fileStamp struct {
	size, mtime int64
	ino         uint64
}

func stampOf(info os.FileInfo) fileStamp {
	return fileStamp{size: info.Size(), mtime: info.ModTime().UnixNano(), ino: inodeOf(info)}
}

// inodeOf is fileIno; a test that restores crash states by copying files
// (new inodes, which a real crash does not produce) replaces it.
var inodeOf = fileIno

func (r *journalRecord) over(st fileStamp) bool {
	return r.FileSize == st.size && r.FileMtime == st.mtime && r.FileIno == st.ino
}

func (s *FileStore) journalPath(id string) string {
	return filepath.Join(s.dir, id+".wal.jsonl")
}

// journal is a parsed journal file: the records that decode, in order, up to
// the first line that does not; end is the byte offset just past the last of
// them. corrupt reports a complete line that did not decode, which is kept
// rather than discarded (see retireJournalLocked). An incomplete last line is
// a write that never finished its sync, so nobody acted on it: it is dropped.
type journal struct {
	records []journalRecord
	end     int64
	size    int64
	corrupt bool
}

func readJournal(path string) (journal, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return journal{}, err
	}
	j := journal{size: int64(len(data))}
	for off := 0; off < len(data); {
		nl := bytes.IndexByte(data[off:], '\n')
		if nl < 0 {
			break
		}
		var r journalRecord
		if err := json.Unmarshal(data[off:off+nl], &r); err != nil || r.V != journalVersion {
			j.corrupt = true
			break
		}
		j.records = append(j.records, r)
		off += nl + 1
		j.end = int64(off)
	}
	return j, nil
}

// HasJournal reports whether the session has a journal file, applied or not.
func (s *FileStore) HasJournal(id string) bool {
	if ValidateID(id) != nil {
		return false
	}
	_, err := os.Lstat(s.journalPath(id))
	return err == nil
}

// AppendJournal makes entries (the session's entries from baseCount on) and
// its new leaf durable without rewriting the session: it returns nil only once
// the record is synced, with the journal's directory entry when it creates
// one. base is the state on disk the caller saved or journaled last; an
// append whose base is not where the journal ends fails with ErrJournalBase
// and writes nothing.
func (s *FileStore) AppendJournal(id string, baseCount int, baseLeaf string, entries []Entry, leaf string) error {
	if err := ValidateID(id); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	info, err := os.Stat(s.path(id))
	if err != nil {
		return fmt.Errorf("session %s: journal base: %w", id, err)
	}
	st := stampOf(info)
	line, err := json.Marshal(journalRecord{
		V: journalVersion, FileSize: st.size, FileMtime: st.mtime, FileIno: st.ino,
		BaseCount: baseCount, BaseLeaf: baseLeaf, Leaf: leaf, Entries: entries,
	})
	if err != nil {
		return fmt.Errorf("session %s: journal record: %w", id, err)
	}
	line = append(line, '\n')

	path := s.journalPath(id)
	j, err := readJournal(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("session %s: read journal: %w", id, err)
	}
	live := len(j.records) > 0 && j.records[0].over(st)
	if !live {
		if j.corrupt {
			return fmt.Errorf("session %s: the journal has a damaged record", id)
		}
		// Nothing current to continue: start the journal over this file.
		// A stale one (its retirement failed) is not overwritten unread: it
		// may hold entries the file lacks, so it is kept aside.
		if len(j.records) > 0 {
			aside := path + ".unapplied-" + strconv.FormatInt(time.Now().UnixNano(), 10)
			if err := os.Rename(path, aside); err != nil {
				return fmt.Errorf("session %s: set the stale journal aside: %w", id, err)
			}
			slog.Warn("session: a stale journal was kept aside", "session", id, "path", aside)
		}
		return s.replaceJournalLocked(path, line)
	}
	if j.corrupt {
		return fmt.Errorf("session %s: the journal has a damaged record", id)
	}
	last := j.records[len(j.records)-1]
	if last.BaseCount+len(last.Entries) != baseCount || last.Leaf != baseLeaf {
		return fmt.Errorf("%w (session %s)", ErrJournalBase, id)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("session %s: open journal: %w", id, err)
	}
	defer func() { _ = f.Close() }()
	if j.end < j.size {
		// A write that never finished: drop it before continuing the chain.
		if err := f.Truncate(j.end); err != nil {
			return fmt.Errorf("session %s: trim journal: %w", id, err)
		}
	}
	if _, err := f.WriteAt(line, j.end); err != nil {
		return fmt.Errorf("session %s: append journal: %w", id, err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("session %s: sync journal: %w", id, err)
	}
	return nil
}

// replaceJournalLocked publishes a journal holding line alone, the way a
// session file is published: synced temporary file, rename, directory sync.
func (s *FileStore) replaceJournalLocked(path string, line []byte) error {
	tmp, err := os.CreateTemp(s.dir, ".wal-*.tmp")
	if err != nil {
		return fmt.Errorf("session: create journal: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("session: chmod journal: %w", err)
	}
	if _, err := tmp.Write(line); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("session: write journal: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("session: sync journal: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("session: close journal: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("session: publish journal: %w", err)
	}
	return syncDir(s.dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("session: open directory for sync: %w", err)
	}
	defer func() { _ = d.Close() }()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("session: sync directory: %w", err)
	}
	return nil
}

// applyJournalLocked merges into sess, read from a file stamped st, the
// journal records written over that file, in order. It stops at a record
// that does not continue the state reached so far, and keeps the file alone
// when the merged conversation would not validate. It never writes.
func (s *FileStore) applyJournalLocked(sess *Session, st fileStamp) {
	if sess.Version < SessionVersion {
		return
	}
	j, err := readJournal(s.journalPath(sess.ID))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("session: journal unreadable; loading the file alone", "session", sess.ID, "error", err)
		}
		return
	}
	entries, leaf := sess.Entries, sess.LeafID
	applied := 0
	for i := range j.records {
		r := &j.records[i]
		if !r.over(st) {
			break // written over an older file, which already holds it
		}
		if r.BaseCount != len(entries) || r.BaseLeaf != leaf {
			slog.Warn("session: journal record does not continue the file; later records ignored", "session", sess.ID, "record", i)
			break
		}
		entries = append(entries[:len(entries):len(entries)], r.Entries...)
		leaf = r.Leaf
		applied++
	}
	if j.corrupt {
		slog.Warn("session: journal has a damaged record; later records ignored", "session", sess.ID)
	}
	if applied == 0 {
		return
	}
	if err := ValidateEntries(entries, leaf); err != nil {
		slog.Warn("session: journal does not validate; loading the file alone", "session", sess.ID, "error", err)
		return
	}
	sess.Entries, sess.LeafID = entries, leaf
}

// retireJournalLocked runs once sess is published: its file now holds what
// the journal held, so the journal goes. A journal holding something the
// published file does not (a conversation cleared while it was open, a
// damaged or unchained record) is set aside as <id>.wal.jsonl.unapplied-<ns>
// instead: transcripts are never discarded. A failure leaves the journal in
// place, where it is stale (it names the previous file) and so ignored.
func (s *FileStore) retireJournalLocked(sess *Session) {
	path := s.journalPath(sess.ID)
	j, err := readJournal(path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err == nil && !j.corrupt && journalHeldBy(j.records, sess) {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("session: retiring the journal failed", "session", sess.ID, "error", err)
		}
		return
	}
	aside := path + ".unapplied-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if err := os.Rename(path, aside); err != nil {
		slog.Warn("session: setting the journal aside failed", "session", sess.ID, "error", err)
		return
	}
	slog.Warn("session: journal held entries the saved file does not; kept aside", "session", sess.ID, "path", aside)
}

func journalHeldBy(records []journalRecord, sess *Session) bool {
	n := 0
	for i := range records {
		n += len(records[i].Entries)
	}
	if n == 0 {
		return true
	}
	ids := make(map[string]struct{}, len(sess.Entries))
	for i := range sess.Entries {
		ids[sess.Entries[i].ID] = struct{}{}
	}
	for i := range records {
		for k := range records[i].Entries {
			if _, ok := ids[records[i].Entries[k].ID]; !ok {
				return false
			}
		}
	}
	return true
}

// readFileStamped reads path and the size and modification time of the very
// file it read.
func readFileStamped(path string) ([]byte, fileStamp, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fileStamp{}, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, fileStamp{}, err
	}
	data := make([]byte, 0, info.Size()+1)
	buf := bytes.NewBuffer(data)
	if _, err := io.Copy(buf, f); err != nil {
		return nil, fileStamp{}, err
	}
	return buf.Bytes(), stampOf(info), nil
}

// removeJournals removes a deleted session's journal and any set aside.
func removeJournals(dir, id string) {
	if ValidateID(id) != nil {
		return
	}
	matches, _ := filepath.Glob(filepath.Join(dir, id+".wal.jsonl*"))
	for _, m := range matches {
		_ = os.Remove(m)
	}
}

// FoldJournals writes every session journal under baseDir into its session
// file and retires it, so the disk holds only .json files: what a binary
// without journals reads. It runs at startup, before any session is served
// or loaded, so a rollback after a crash only needs the new binary started
// once and stopped in an orderly way.
//
// Each fold is a full publish (synced temporary file, rename, directory
// sync) that keeps the session's updated time, followed by the journal's
// retirement. A crash in between leaves a journal that names the previous
// file: the next fold finds nothing to apply and retires it. A journal with
// no session file, or one that cannot be folded, is left in place and
// reported. Journals set aside earlier (.unapplied-*) are reported too: they
// hold entries no session file has.
func FoldJournals(baseDir string) (folded int, err error) {
	if baseDir == "" {
		if baseDir, err = defaultBaseDir(); err != nil {
			return 0, err
		}
	}
	dirs, err := os.ReadDir(baseDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	var errs []error
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		dir := filepath.Join(baseDir, d.Name())
		files, err := os.ReadDir(dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		store := &FileStore{dir: dir}
		for _, f := range files {
			name := f.Name()
			if strings.Contains(name, ".wal.jsonl.unapplied-") {
				slog.Warn("session: a journal set aside holds entries no session file has", "path", filepath.Join(dir, name))
				continue
			}
			id, ok := strings.CutSuffix(name, ".wal.jsonl")
			if !ok || f.IsDir() {
				continue
			}
			done, err := store.foldJournal(id)
			if err != nil {
				errs = append(errs, fmt.Errorf("session %s: fold journal: %w", id, err))
				continue
			}
			if done {
				folded++
			}
		}
	}
	return folded, errors.Join(errs...)
}

// foldJournal folds one session's journal; done reports a journal retired.
func (s *FileStore) foldJournal(id string) (done bool, err error) {
	if err := ValidateID(id); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data, stamp, err := readFileStamped(s.path(id))
	if err != nil {
		return false, err
	}
	var sess Session
	if err := json.Unmarshal(data, &sess); err != nil {
		return false, err
	}
	if sess.ID != id {
		return false, fmt.Errorf("ID does not match filename")
	}
	before := len(sess.Entries)
	leaf := sess.LeafID
	s.applyJournalLocked(&sess, stamp)
	if len(sess.Entries) != before || sess.LeafID != leaf {
		// publishLocked retires the journal once the file is published.
		if err := s.writeLocked(&sess); err != nil {
			return false, err
		}
	} else {
		s.retireJournalLocked(&sess)
	}
	return !s.hasJournalLocked(id), nil
}

func (s *FileStore) hasJournalLocked(id string) bool {
	_, err := os.Lstat(s.journalPath(id))
	return err == nil
}
