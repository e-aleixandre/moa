package session

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// nowFunc is the clock used for timestamps. Tests can override it.
var nowFunc = time.Now

// Compile-time check: FileStore implements SessionStore.
var _ SessionStore = (*FileStore)(nil)

// FileStore manages session persistence on disk.
// Sessions are stored as individual JSON files in a directory.
// Writes are atomic (temp file + rename) to prevent corruption.
type FileStore struct {
	dir string
	mu  sync.Mutex
}

// ValidateID accepts the opaque identifier generated for persisted sessions.
// Keeping IDs filename-safe prevents external API inputs from escaping a store.
func ValidateID(id string) error {
	if len(id) != 24 {
		return fmt.Errorf("invalid session ID")
	}
	if _, err := hex.DecodeString(id); err != nil {
		return fmt.Errorf("invalid session ID")
	}
	return nil
}

// NewFileStore creates a FileStore for sessions scoped to the given CWD.
// baseDir is the root sessions directory (empty = ~/.config/moa/sessions/).
// cwd determines the project subdirectory. Empty cwd uses baseDir directly (legacy/tests).
func NewFileStore(baseDir, cwd string) (*FileStore, error) {
	if baseDir == "" {
		var err error
		baseDir, err = defaultBaseDir()
		if err != nil {
			return nil, fmt.Errorf("session: cannot resolve home directory: %w", err)
		}
	}
	dir := baseDir
	if cwd != "" {
		dir = filepath.Join(baseDir, scopeKey(cwd))
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("session: cannot create directory %s: %w", dir, err)
	}
	return &FileStore{dir: dir}, nil
}

// Dir returns the session storage directory.
func (s *FileStore) Dir() string {
	return s.dir
}

// Create creates a new empty session with a unique ID (v2 format).
func (s *FileStore) Create() *Session {
	return &Session{
		ID:       newID(),
		Version:  SessionVersion,
		Created:  nowFunc(),
		Updated:  nowFunc(),
		Metadata: make(map[string]any),
	}
}

// Save writes a session to disk atomically.
// Updates the session's Updated timestamp before writing.
func (s *FileStore) Save(sess *Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked(sess)
}

func (s *FileStore) saveLocked(sess *Session) error {
	sess.Updated = nowFunc()
	return s.writeLocked(sess)
}

// SaveNew is a session's first save when its ID was chosen before it was
// created: it never replaces a file already at the session's path, and
// reports one with an error wrapping fs.ErrExist. Later saves use Save.
func (s *FileStore) SaveNew(sess *Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess.Updated = nowFunc()
	return s.publishLocked(sess, false)
}

// Exists reports whether anything occupies the session's path, without
// reading it: a damaged file, a directory or a dangling link is there too.
// An error is neither answer.
func (s *FileStore) Exists(id string) (bool, error) {
	if err := ValidateID(id); err != nil {
		return false, err
	}
	if _, err := os.Lstat(s.path(id)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("session %s: %w", id, err)
	}
	return true, nil
}

// writeLocked validates and atomically writes sess to disk WITHOUT touching
// Updated. Callers that want normal save semantics (bump Updated) should use
// saveLocked; callers that need to persist a change without reordering
// session lists (e.g. SetArchived) call writeLocked directly.
func (s *FileStore) writeLocked(sess *Session) error {
	return s.publishLocked(sess, true)
}

// publishLocked writes sess to a synced temporary file and then moves it
// to its path in one step: a rename, or with replace false a link, which
// fails if the path is taken.
func (s *FileStore) publishLocked(sess *Session, replace bool) error {
	if err := ValidateID(sess.ID); err != nil {
		return err
	}
	// Validate v2 entries before persisting
	if sess.Version >= SessionVersion && len(sess.Entries) > 0 {
		if err := ValidateEntries(sess.Entries, sess.LeafID); err != nil {
			return fmt.Errorf("session: validation error: %w", err)
		}
	}

	path := s.path(sess.ID)

	// Atomic write: temp file in same directory, then rename.
	// Same directory ensures same filesystem for atomic rename.
	tmp, err := os.CreateTemp(s.dir, ".session-*.tmp")
	if err != nil {
		return fmt.Errorf("session: create temp: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("session: chmod temp: %w", err)
	}
	if err := encodeSession(tmp, sess); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("session: marshal error: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("session: sync error: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("session: close temp: %w", err)
	}
	if !replace {
		if err := os.Link(tmpName, path); err != nil {
			return fmt.Errorf("session: publish %s: %w", sess.ID, err)
		}
	} else if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("session: rename error: %w", err)
	}
	// A power loss after rename can otherwise lose the directory entry even
	// though the temporary file itself was synced.
	dir, err := os.Open(s.dir)
	if err != nil {
		return fmt.Errorf("session: open directory for sync: %w", err)
	}
	defer func() { _ = dir.Close() }()
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("session: sync directory: %w", err)
	}
	return nil
}

// sessionHead and sessionTail are Session's fields before and after its
// conversation (entries, then the v1 messages), with the same names, options
// and order, so encodeSession writes exactly the bytes json.Marshal(sess)
// would. A field added to Session must be added here too, in its place
// (TestEncodeSessionKnowsEverySessionField fails until it is).
type sessionHead struct {
	ID          string         `json:"id"`
	Version     int            `json:"version"`
	Created     time.Time      `json:"created"`
	Updated     time.Time      `json:"updated"`
	Title       string         `json:"title"`
	TitleSource string         `json:"title_source,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
	LeafID      string         `json:"leaf_id,omitempty"`
}

type sessionTail struct {
	CompactionEpoch int            `json:"compaction_epoch,omitempty"`
	PromptContext   *PromptContext `json:"prompt_context,omitempty"`
}

// encodeSession writes sess as compact JSON one entry at a time. Every save
// rewrites the whole history, and json.Encoder would first build the entire
// document in one in-memory buffer: over 400 MB of heap for a 190 MB
// transcript. Here memory is bounded by the largest entry and the write
// buffer. The output is byte-identical to json.Marshal(sess).
func encodeSession(w io.Writer, sess *Session) error {
	buf := bufio.NewWriterSize(w, 256<<10)
	head, err := json.Marshal(&sessionHead{
		ID: sess.ID, Version: sess.Version, Created: sess.Created, Updated: sess.Updated,
		Title: sess.Title, TitleSource: sess.TitleSource, Metadata: sess.Metadata, LeafID: sess.LeafID,
	})
	if err != nil {
		return err
	}
	// The head always holds "id", so it is a non-empty object: drop its "}"
	// and keep appending fields.
	_, _ = buf.Write(head[:len(head)-1])
	if len(sess.Entries) > 0 {
		_, _ = buf.WriteString(`,"entries":[`)
		for i := range sess.Entries {
			if err := writeArrayElement(buf, i, &sess.Entries[i]); err != nil {
				return err
			}
		}
		_ = buf.WriteByte(']')
	}
	if len(sess.Messages) > 0 {
		_, _ = buf.WriteString(`,"messages":[`)
		for i := range sess.Messages {
			if err := writeArrayElement(buf, i, &sess.Messages[i]); err != nil {
				return err
			}
		}
		_ = buf.WriteByte(']')
	}
	tail, err := json.Marshal(&sessionTail{CompactionEpoch: sess.CompactionEpoch, PromptContext: sess.PromptContext})
	if err != nil {
		return err
	}
	if len(tail) > len("{}") {
		_ = buf.WriteByte(',')
		_, _ = buf.Write(tail[1 : len(tail)-1])
	}
	_ = buf.WriteByte('}')
	// bufio keeps the first write error, so the writes above that ignore
	// theirs are reported here.
	return buf.Flush()
}

// writeArrayElement writes one element of a JSON array. v is a pointer to the
// slice element, so the element is addressable exactly as it is when the
// encoder walks the slice itself (pointer-receiver marshalers apply alike).
func writeArrayElement(buf *bufio.Writer, i int, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if i > 0 {
		_ = buf.WriteByte(',')
	}
	// A failed write (a full disk) stops the save here instead of encoding
	// the rest of the history for nothing; bufio keeps the error.
	_, err = buf.Write(b)
	return err
}

// encodeCompactJSON writes value as compact JSON without Encoder's trailing
// newline, avoiding the CPU cost of indentation. It does not stream:
// json.Encoder builds the whole document in one buffer before writing it, so
// it suits small documents. Session files use encodeSession.
func encodeCompactJSON(w io.Writer, value any) error {
	buf := bufio.NewWriter(w)
	withoutFinalNewline := trimFinalNewlineWriter{w: buf}
	enc := json.NewEncoder(&withoutFinalNewline)
	if err := enc.Encode(value); err != nil {
		return err
	}
	if err := withoutFinalNewline.Flush(); err != nil {
		return err
	}
	return buf.Flush()
}

// trimFinalNewlineWriter delays one byte so an Encoder's final newline can be
// discarded without buffering the preceding JSON document.
type trimFinalNewlineWriter struct {
	w       io.Writer
	pending byte
	hasByte bool
}

func (w *trimFinalNewlineWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if w.hasByte {
		if err := writeJSONByte(w.w, w.pending); err != nil {
			return 0, err
		}
	}
	if len(p) > 1 {
		n, err := w.w.Write(p[:len(p)-1])
		if err != nil {
			return n, err
		}
		if n != len(p)-1 {
			return n, io.ErrShortWrite
		}
	}
	w.pending = p[len(p)-1]
	w.hasByte = true
	return len(p), nil
}

func (w *trimFinalNewlineWriter) Flush() error {
	if !w.hasByte || w.pending == '\n' {
		return nil
	}
	return writeJSONByte(w.w, w.pending)
}

func writeJSONByte(w io.Writer, b byte) error {
	n, err := w.Write([]byte{b})
	if err != nil {
		return err
	}
	if n != 1 {
		return io.ErrShortWrite
	}
	return nil
}

// Load reads a session by ID.
// Returns ErrNotFound (wrapped) if the session does not exist.
func (s *FileStore) Load(id string) (*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked(id)
}

// LoadReadOnly reads a session without performing the legacy v1 migration.
// Consumers which promise a read-only operation (for example transcript
// export) must use this method: Load may write a migrated copy to disk.
func (s *FileStore) LoadReadOnly(id string) (*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadReadOnlyLocked(id)
}

func (s *FileStore) loadReadOnlyLocked(id string) (*Session, error) {
	if err := ValidateID(id); err != nil {
		return nil, fmt.Errorf("session %s: %w", id, ErrNotFound)
	}
	data, err := os.ReadFile(s.path(id))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("session %s: %w", id, ErrNotFound)
		}
		return nil, fmt.Errorf("session: read error: %w", err)
	}
	var sess Session
	if err := json.Unmarshal(data, &sess); err != nil {
		return nil, fmt.Errorf("session: unmarshal error: %w", err)
	}
	if sess.ID != id {
		return nil, fmt.Errorf("session: ID does not match filename")
	}
	return &sess, nil
}

func (s *FileStore) loadLocked(id string) (*Session, error) {
	return s.loadValidatedLocked(id, nil)
}

func (s *FileStore) loadValidated(id string, validate func(*Session) error) (*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadValidatedLocked(id, validate)
}

func (s *FileStore) loadValidatedLocked(id string, validate func(*Session) error) (*Session, error) {
	if err := ValidateID(id); err != nil {
		return nil, fmt.Errorf("session %s: %w", id, ErrNotFound)
	}
	path := s.path(id)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("session %s: %w", id, ErrNotFound)
		}
		return nil, fmt.Errorf("session: read error: %w", err)
	}
	var sess Session
	if err := json.Unmarshal(data, &sess); err != nil {
		return nil, fmt.Errorf("session: unmarshal error: %w", err)
	}
	if sess.ID != id {
		return nil, fmt.Errorf("session: ID does not match filename")
	}
	if validate != nil {
		if err := validate(&sess); err != nil {
			return nil, err
		}
	}

	// Auto-migrate v1 → v2
	if sess.Version < SessionVersion && len(sess.Messages) > 0 {
		if err := MigrateV1ToV2(&sess); err != nil {
			return nil, fmt.Errorf("session: migration error: %w", err)
		}
		// Validate migrated tree
		if err := ValidateEntries(sess.Entries, sess.LeafID); err != nil {
			return nil, fmt.Errorf("session: post-migration validation error: %w", err)
		}
		// Back up original before writing migrated version
		backup := path + ".v1.bak"
		if err := os.WriteFile(backup, data, 0600); err != nil {
			return nil, fmt.Errorf("session: write migration backup: %w", err)
		}
		// Persist migrated session
		if err := s.saveLocked(&sess); err != nil {
			return nil, fmt.Errorf("session: persist migration: %w", err)
		}
	} else if sess.Version == 0 {
		// Empty v1 session — just stamp version
		sess.Version = SessionVersion
		if err := s.saveLocked(&sess); err != nil {
			return nil, fmt.Errorf("session: persist migration: %w", err)
		}
	}

	return &sess, nil
}

// Latest returns the most recently updated session.
// Returns nil, nil if no sessions exist.
func (s *FileStore) Latest() (*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	summaries, err := s.listLocked()
	if err != nil {
		return nil, err
	}
	if len(summaries) == 0 {
		return nil, nil
	}
	return s.loadLocked(summaries[0].ID)
}

// List returns summaries of all sessions, sorted by Updated descending (newest first).
// Uses a streaming json.Decoder that stops as soon as it reaches the
// entries/messages field, so it never reads (or allocates) the — potentially
// multi-megabyte — conversation history just to show a session list.
func (s *FileStore) List() ([]Summary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listLocked()
}

func (s *FileStore) listLocked() ([]Summary, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("session: list error: %w", err)
	}

	var summaries []Summary
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		sum, err := readSummary(filepath.Join(s.dir, e.Name()))
		if err != nil || sum.ID == "" {
			continue
		}
		summaries = append(summaries, sum)
	}

	sort.Slice(summaries, func(i, j int) bool {
		return summaries[i].Updated.After(summaries[j].Updated)
	})

	return summaries, nil
}

// heavySessionFields are the Session keys that hold the (potentially huge)
// conversation history. readSummary stops decoding as soon as it sees one of
// these keys, so their values are never read off disk.
var heavySessionFields = map[string]bool{
	"entries":        true,
	"messages":       true,
	"prompt_context": true,
}

// readSummary reads only the header fields from a session file using a
// streaming json.Decoder: it walks the top-level object key by key and stops
// as soon as it reaches "entries" or "messages" (the conversation history),
// which in a well-formed Session always comes after the summary fields (see
// the field-ordering comment on Session). This avoids reading the
// potentially multi-megabyte tail of the file at all, regardless of how
// large the leading metadata happens to be — unlike a fixed byte-prefix
// read, it never truncates mid-value.
//
// If anything about the file doesn't match the expected shape (unusual
// metadata that fails to decode into map[string]any, non-object top level,
// etc.), it falls back to a full read + json.Unmarshal into Summary.
func readSummary(path string) (Summary, error) {
	f, err := os.Open(path)
	if err != nil {
		return Summary{}, err
	}
	defer f.Close() //nolint:errcheck

	sum, ok := decodeSummaryPrefix(f)
	if ok {
		return sum, nil
	}

	// Fall back to a full read + Unmarshal. This covers malformed/unusual
	// files (e.g. metadata containing a type our streaming path doesn't
	// expect) that the fast path couldn't handle.
	full, err := os.ReadFile(path)
	if err != nil {
		return Summary{}, err
	}
	var fullSum Summary
	if err := json.Unmarshal(full, &fullSum); err != nil {
		return Summary{}, err
	}
	return fullSum, nil
}

// decodeSummaryPrefix streams the leading summary fields of a session object
// out of r, stopping before any heavySessionFields key. The second return
// value reports whether the streaming decode succeeded; on false, the caller
// should fall back to a full read.
func decodeSummaryPrefix(r io.Reader) (Summary, bool) {
	dec := json.NewDecoder(r)

	tok, err := dec.Token()
	if err != nil {
		return Summary{}, false
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return Summary{}, false
	}

	var sum Summary
	sawID := false
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return Summary{}, false
		}
		key, ok := keyTok.(string)
		if !ok {
			return Summary{}, false
		}
		if heavySessionFields[key] {
			// Everything we need comes before the conversation history —
			// stop here without touching it.
			break
		}
		switch key {
		case "id":
			if err := dec.Decode(&sum.ID); err != nil {
				return Summary{}, false
			}
			sawID = true
		case "created":
			if err := dec.Decode(&sum.Created); err != nil {
				return Summary{}, false
			}
		case "updated":
			if err := dec.Decode(&sum.Updated); err != nil {
				return Summary{}, false
			}
		case "title":
			if err := dec.Decode(&sum.Title); err != nil {
				return Summary{}, false
			}
		case "title_source":
			if err := dec.Decode(&sum.TitleSource); err != nil {
				return Summary{}, false
			}
		case "metadata":
			meta, ok := decodeSummaryMetadata(dec)
			if !ok {
				return Summary{}, false
			}
			sum.Metadata = meta
		default:
			// Unknown/uninteresting field (version, leaf_id,
			// compaction_epoch, ...): decode-and-discard to advance past
			// its value without caring about its shape.
			var discard json.RawMessage
			if err := dec.Decode(&discard); err != nil {
				return Summary{}, false
			}
		}
	}

	if !sawID || sum.ID == "" {
		return Summary{}, false
	}
	return sum, true
}

// decodeSummaryMetadata decodes a session's metadata object for Summary while
// discarding heavy keys (mcp_tools) that session listings never read. Full
// Load/LoadReadOnly still decode the complete metadata map.
func decodeSummaryMetadata(dec *json.Decoder) (map[string]any, bool) {
	tok, err := dec.Token()
	if err != nil {
		return nil, false
	}
	if tok == nil {
		return nil, true
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, false
	}
	meta := make(map[string]any)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, false
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, false
		}
		if key == MetaMCPTools {
			var discard json.RawMessage
			if err := dec.Decode(&discard); err != nil {
				return nil, false
			}
			continue
		}
		var val any
		if err := dec.Decode(&val); err != nil {
			return nil, false
		}
		meta[key] = val
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, false
	}
	if d, ok := endTok.(json.Delim); !ok || d != '}' {
		return nil, false
	}
	return meta, true
}

// Delete removes a session by ID.
func (s *FileStore) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateID(id); err != nil {
		if strings.ContainsAny(id, `/\\`) || strings.Contains(id, "..") {
			return err
		}
		// Delete has historically been idempotent, including for unknown IDs.
		return nil
	}
	path := s.path(id)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("session: delete error: %w", err)
	}
	return nil
}

// path returns the filesystem path for a session ID.
func (s *FileStore) path(id string) string {
	return filepath.Join(s.dir, id+".json")
}

// NewID returns a fresh session ID for a caller that records it before the
// session exists. Unlike newID it has no fallback: it fails instead.
func NewID() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("session: generate ID: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// OpenFileStoreReadOnly returns the store of cwd under baseDir as
// NewFileStore would, without creating its directory.
func OpenFileStoreReadOnly(baseDir, cwd string) (*FileStore, error) {
	if baseDir == "" {
		var err error
		if baseDir, err = defaultBaseDir(); err != nil {
			return nil, err
		}
	}
	if cwd == "" {
		return &FileStore{dir: baseDir}, nil
	}
	return &FileStore{dir: filepath.Join(baseDir, scopeKey(cwd))}, nil
}

// ExistsByID reports whether a session file named id is in any store under
// baseDir, without reading it. Unlike the finders, a directory that cannot
// be read is an error, never absence.
func ExistsByID(baseDir, id string) (bool, error) {
	if err := ValidateID(id); err != nil {
		return false, err
	}
	root, err := OpenFileStoreReadOnly(baseDir, "")
	if err != nil {
		return false, err
	}
	entries, err := os.ReadDir(root.dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("session %s: list stores: %w", id, err)
	}
	stores := []*FileStore{root}
	for _, e := range entries {
		if e.IsDir() {
			stores = append(stores, &FileStore{dir: filepath.Join(root.dir, e.Name())})
		}
	}
	for _, s := range stores {
		if ok, err := s.Exists(id); ok || err != nil {
			return ok, err
		}
	}
	return false, nil
}

// newID generates a unique session ID.
// Format: 24-char hex string from 12 random bytes.
func newID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		// Fallback to timestamp if crypto/rand fails (shouldn't happen)
		return fmt.Sprintf("%d", nowFunc().UnixNano())
	}
	return hex.EncodeToString(b)
}

// scopeKey returns a directory name for a CWD: <basename>_<hash12>.
// Uses SHA-256 of the cleaned path for uniqueness and the last path
// component for human readability.
func scopeKey(cwd string) string {
	clean := filepath.Clean(cwd)
	base := filepath.Base(clean)
	// Sanitize: strip separators, fall back for root/empty paths.
	base = strings.ReplaceAll(base, string(filepath.Separator), "")
	base = strings.ReplaceAll(base, ":", "") // Windows drive letters
	if base == "" || base == "." {
		base = "root"
	}
	h := sha256.Sum256([]byte(clean))
	return base + "_" + hex.EncodeToString(h[:6]) // 12 hex chars
}

// defaultBaseDir returns the default sessions root directory.
func defaultBaseDir() (string, error) {
	dir := core.ConfigSubdir("sessions")
	if dir == "" {
		return "", errors.New("cannot resolve config directory")
	}
	return dir, nil
}

// ListAll returns summaries from all project-scoped stores under baseDir.
// If baseDir is empty, uses the default. Returns partial results on errors.
func ListAll(baseDir string) ([]Summary, error) {
	if baseDir == "" {
		var err error
		baseDir, err = defaultBaseDir()
		if err != nil {
			return nil, err
		}
	}
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var all []Summary
	var errs []error
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		store := &FileStore{dir: filepath.Join(baseDir, e.Name())}
		sums, err := store.List()
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", e.Name(), err))
			continue
		}
		all = append(all, sums...)
	}

	sort.Slice(all, func(i, j int) bool {
		return all[i].Updated.After(all[j].Updated)
	})
	return all, errors.Join(errs...)
}

// CWDScan is what ScanCWDs could learn about where sessions ran.
type CWDScan struct {
	// CWDs holds the distinct working directories, newest session first.
	CWDs []string
	// Unreadable counts the session files that could not be decoded at all:
	// truncated or corrupt JSON, a shape the header decoder does not
	// recognize, a file that would not open. It is kept apart from NoCWD
	// because it is the only half that can change: such a file may decode on
	// the next run, so a caller that needs the full picture has a reason to
	// look again.
	Unreadable int
	// NoCWD counts the sessions that decoded fine and simply never recorded a
	// working directory — written by a moa old enough not to store one.
	// Re-reading them produces the same answer forever, so a caller deciding
	// whether to retry must not mistake this for evidence it could recover.
	NoCWD int
}

// Unmappable is the number of sessions that could not say which directory they
// ran in, for either reason.
func (s CWDScan) Unmappable() int { return s.Unreadable + s.NoCWD }

// ScanCWDs reports the working directories recorded across every
// project-scoped store under baseDir, reading only each session's header.
//
// It exists next to ListAll rather than on top of it because it must never
// fall back to a full read: ListAll's readSummary retries a file it could not
// stream by loading all of it, which for a damaged multi-megabyte transcript
// means reading the whole thing to answer a question about its first hundred
// bytes. A caller that only wants the header treats such a file as unreadable
// and says so — that is what Unreadable is for. ListAll keeps its fallback,
// since a session list that silently dropped recoverable sessions would be a
// regression for every other caller.
func ScanCWDs(baseDir string) (CWDScan, error) {
	if baseDir == "" {
		var err error
		baseDir, err = defaultBaseDir()
		if err != nil {
			return CWDScan{}, err
		}
	}
	dirs, err := os.ReadDir(baseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return CWDScan{}, nil
		}
		return CWDScan{}, err
	}

	type dated struct {
		cwd     string
		updated time.Time
	}
	var found []dated
	var scan CWDScan
	var errs []error
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		storeDir := filepath.Join(baseDir, d.Name())
		files, err := os.ReadDir(storeDir)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", d.Name(), err))
			continue
		}
		for _, e := range files {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			path := filepath.Join(storeDir, e.Name())
			f, err := os.Open(path)
			if err != nil {
				scan.Unreadable++
				errs = append(errs, fmt.Errorf("%s: %w", path, err))
				continue
			}
			sum, ok := decodeSummaryPrefix(f)
			_ = f.Close()
			if !ok {
				scan.Unreadable++
				continue
			}
			cwd, _ := sum.Metadata[MetaCWD].(string)
			if cwd == "" {
				scan.NoCWD++
				continue
			}
			found = append(found, dated{cwd: cwd, updated: sum.Updated})
		}
	}

	sort.SliceStable(found, func(i, j int) bool { return found[i].updated.After(found[j].updated) })
	seen := make(map[string]bool, len(found))
	for _, f := range found {
		if seen[f.cwd] {
			continue
		}
		seen[f.cwd] = true
		scan.CWDs = append(scan.CWDs, f.cwd)
	}
	return scan, errors.Join(errs...)
}

// FindSession searches all project stores under baseDir for a session by ID.
// Returns the session, the store it was found in, and any error.
func FindSession(baseDir, id string) (*Session, *FileStore, error) {
	return findSession(baseDir, id, func(store *FileStore, id string) (*Session, error) {
		return store.Load(id)
	})
}

// FindSessionValidated searches all project stores and validates each decoded
// candidate before Load may migrate or write it. A rejected duplicate does not
// prevent a later authorized candidate from being selected. validate must not
// mutate the session.
func FindSessionValidated(baseDir, id string, validate func(*Session) error) (*Session, *FileStore, error) {
	return findSession(baseDir, id, func(store *FileStore, id string) (*Session, error) {
		return store.loadValidated(id, validate)
	})
}

// FindSessionReadOnly searches all project stores without migrating or writing
// the matching session. It is the read-only counterpart to FindSession.
func FindSessionReadOnly(baseDir, id string) (*Session, *FileStore, error) {
	return findSession(baseDir, id, func(store *FileStore, id string) (*Session, error) {
		return store.LoadReadOnly(id)
	})
}

func findSession(baseDir, id string, load func(*FileStore, string) (*Session, error)) (*Session, *FileStore, error) {
	if err := ValidateID(id); err != nil {
		return nil, nil, fmt.Errorf("session %s: %w", id, ErrNotFound)
	}
	if baseDir == "" {
		var err error
		baseDir, err = defaultBaseDir()
		if err != nil {
			return nil, nil, fmt.Errorf("session %s: resolve store: %w", id, err)
		}
	}
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, fmt.Errorf("session %s: %w", id, ErrNotFound)
		}
		return nil, nil, fmt.Errorf("session %s: list stores: %w", id, err)
	}
	var loadErrs []error
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		store := &FileStore{dir: filepath.Join(baseDir, e.Name())}
		sess, err := load(store, id)
		if err == nil {
			return sess, store, nil
		}
		if !errors.Is(err, ErrNotFound) {
			loadErrs = append(loadErrs, fmt.Errorf("load from %s: %w", store.Dir(), err))
		}
	}
	if err := errors.Join(loadErrs...); err != nil {
		return nil, nil, fmt.Errorf("session %s: %w", id, err)
	}
	return nil, nil, fmt.Errorf("session %s: %w", id, ErrNotFound)
}

// FindSessionStoreReadOnly locates the project store owning a session without
// loading its transcript. It opens only the exact "<id>.json" candidate and
// decodes the header prefix, so a handler that just needs the session's
// directory (artifact catalog, sidecars) does not pay for the whole
// conversation history on every request — unlike FindSessionReadOnly, which
// calls LoadReadOnly.
//
// A missing session returns ErrNotFound; a candidate that exists but cannot be
// read or whose header does not identify it is a real error, so callers can
// answer 404 and 500 differently.
func FindSessionStoreReadOnly(baseDir, id string) (*FileStore, error) {
	_, store, err := FindSessionSummaryReadOnly(baseDir, id)
	return store, err
}

// FindSessionSummaryReadOnly locates the project store owning a session and
// returns its decoded header Summary without reading its conversation history.
// Callers that only inspect header fields (title, updated, metadata) avoid
// loading multi-megabyte transcripts off disk.
func FindSessionSummaryReadOnly(baseDir, id string) (Summary, *FileStore, error) {
	if err := ValidateID(id); err != nil {
		return Summary{}, nil, fmt.Errorf("session %s: %w", id, ErrNotFound)
	}
	if baseDir == "" {
		var err error
		baseDir, err = defaultBaseDir()
		if err != nil {
			return Summary{}, nil, fmt.Errorf("session %s: resolve store: %w", id, err)
		}
	}
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return Summary{}, nil, fmt.Errorf("session %s: %w", id, ErrNotFound)
		}
		return Summary{}, nil, fmt.Errorf("session %s: list stores: %w", id, err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(baseDir, e.Name())
		store := &FileStore{dir: dir}
		f, err := os.Open(store.path(id))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return Summary{}, nil, fmt.Errorf("session %s: open: %w", id, err)
		}
		sum, ok := decodeSummaryPrefix(f)
		_ = f.Close()
		if !ok {
			return Summary{}, nil, fmt.Errorf("session %s: unreadable header", id)
		}
		if sum.ID != id {
			return Summary{}, nil, fmt.Errorf("session %s: header identifies %q", id, sum.ID)
		}
		return sum, store, nil
	}
	return Summary{}, nil, fmt.Errorf("session %s: %w", id, ErrNotFound)
}

// DeleteByID searches all project stores under baseDir and deletes the session.
func DeleteByID(baseDir, id string) error {
	dir, err := UnlinkByID(baseDir, id)
	if err != nil {
		return err
	}
	return RemoveSideFiles(dir, id)
}

// UnlinkByID removes only a saved session's transcript file and returns the
// store directory it was in. The session is gone once it returns nil; its
// side files are then removed with RemoveSideFiles.
func UnlinkByID(baseDir, id string) (string, error) {
	if err := ValidateID(id); err != nil {
		return "", fmt.Errorf("session %s: %w", id, ErrNotFound)
	}
	if baseDir == "" {
		var err error
		baseDir, err = defaultBaseDir()
		if err != nil {
			return "", fmt.Errorf("session %s: %w", id, ErrNotFound)
		}
	}
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return "", fmt.Errorf("session %s: %w", id, ErrNotFound)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(baseDir, e.Name())
		store := &FileStore{dir: dir}
		// Delete is idempotent, so an absent file does not identify its owner.
		if _, err := os.Lstat(store.path(id)); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return "", fmt.Errorf("session %s: stat: %w", id, err)
		}
		if err := store.Delete(id); err != nil {
			return "", err
		}
		return dir, nil
	}
	return "", fmt.Errorf("session %s: %w", id, ErrNotFound)
}

// RemoveSideFiles removes what a deleted session left next to its transcript
// in dir: subagent transcripts, voice call journals, snapshots and artifacts.
func RemoveSideFiles(dir, id string) error {
	_ = os.RemoveAll(filepath.Join(dir, id+".subagents"))
	_ = os.RemoveAll(filepath.Join(dir, id+".voice-calls"))
	_ = RemoveTranscriptSnapshots(dir, id)
	return RemoveArtifacts(dir, id)
}
