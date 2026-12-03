package recall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/e-aleixandre/moa/pkg/session"
)

// TranscriptSource is everything the index needs from the transcript store
// (L2). It is the only seam between recall and how sessions are persisted:
// the index keys everything by canonical IDs, and a Locator is opaque, so a
// different store only needs a different source.
type TranscriptSource interface {
	// List reports every transcript the store holds. Sig changes whenever a
	// transcript's content may have.
	List(ctx context.Context) ([]Ref, error)
	// Header reads a session's identity and visibility without its messages.
	Header(ctx context.Context, ref Ref) (Header, error)
	// Session reads a session's current branch.
	Session(ctx context.Context, ref Ref) (*Transcript, error)
	// Subagent reads one subagent's transcript.
	Subagent(ctx context.Context, ref Ref) (*SubagentRun, error)
}

// Ref names one transcript: a session (JobID empty) or one of its subagents.
type Ref struct {
	SessionID string
	JobID     string
	Locator   string
	Sig       string
}

// Header is what decides where a session is indexed and who may see it.
type Header struct {
	ID      string
	Title   string
	Created time.Time
	Updated time.Time
	CWD     string
	// CodebaseKey is the project recorded when the session was created; ""
	// for sessions older than that record.
	CodebaseKey string
	Kind        string
	Detached    bool
}

// Transcript is a session's current branch, root to leaf.
type Transcript struct {
	Header
	Messages []Message
}

// Message is one entry of the current branch as recall reads it. Thinking,
// signatures and binary payloads are never decoded.
type Message struct {
	// ID is the citation anchor: the message's msg_id, or its entry ID when it
	// has none (and for compactions).
	ID      string
	EntryID string
	// Role is user, assistant, tool_result, or compaction.
	Role     string
	TS       time.Time
	Text     string
	Calls    []ToolCall
	ToolName string
	IsError  bool
	Custom   map[string]any
	// Media are placeholders for images and documents ("[image image/png]").
	Media []string
	// ModifiedFiles is set on a compaction.
	ModifiedFiles []string
}

// ToolCall is a call an assistant message made, with its raw arguments.
type ToolCall struct {
	Name string
	Args map[string]any
}

// SubagentRun is one subagent's persisted record.
type SubagentRun struct {
	JobID    string
	Title    string
	Task     string
	Status   string
	Result   string
	Error    string
	Started  time.Time
	Finished time.Time
	Messages []Message
}

// ---------------------------------------------------------------------------
// FileSource: the JSON files under sessions/
// ---------------------------------------------------------------------------

// FileSource reads the session files FileStore and SubagentStore write. It
// never writes, locks or migrates them. It reads the published <id>.json
// only, not the <id>.wal.jsonl journal: what a running turn appended there
// (its admitted prompt) is indexed once the turn's full save publishes it.
type FileSource struct {
	Dir string

	mu sync.Mutex
	// dirs caches the listing of a directory by its modification time: every
	// session and subagent write is a rename into the directory, which moves
	// it. A directory modified within dirSettle is listed again next time, so
	// a rename in the same clock tick as the listing is never missed.
	dirs  map[string]dirListing
	sweep time.Time
}

type dirListing struct {
	mod  time.Time
	refs []Ref
	subs []string
}

const (
	dirSettle = 2 * time.Second
	// fullSweep bounds how long a cached listing is trusted at all.
	fullSweep = 10 * time.Minute
)

func NewFileSource(dir string) *FileSource {
	return &FileSource{Dir: dir, dirs: make(map[string]dirListing)}
}

func (s *FileSource) List(ctx context.Context) ([]Ref, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if now.Sub(s.sweep) > fullSweep {
		s.dirs = make(map[string]dirListing)
		s.sweep = now
	}
	scopes, err := os.ReadDir(s.Dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []Ref
	seen := make(map[string]bool)
	for _, scope := range scopes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !scope.IsDir() {
			continue
		}
		dir := filepath.Join(s.Dir, scope.Name())
		l, err := s.listDir(dir, now, "")
		if err != nil {
			continue
		}
		seen[dir] = true
		out = append(out, l.refs...)
		for _, sub := range l.subs {
			parent := strings.TrimSuffix(sub, ".subagents")
			sl, err := s.listDir(filepath.Join(dir, sub), now, parent)
			if err != nil {
				continue
			}
			seen[filepath.Join(dir, sub)] = true
			out = append(out, sl.refs...)
		}
	}
	for dir := range s.dirs {
		if !seen[dir] {
			delete(s.dirs, dir)
		}
	}
	return out, nil
}

// listDir lists one scope directory (parent == "") or one subagent directory.
func (s *FileSource) listDir(dir string, now time.Time, parent string) (dirListing, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return dirListing{}, err
	}
	mod := info.ModTime()
	if l, ok := s.dirs[dir]; ok && l.mod.Equal(mod) {
		return l, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return dirListing{}, err
	}
	var l dirListing
	l.mod = mod
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			if parent == "" && strings.HasSuffix(name, ".subagents") && session.ValidateID(strings.TrimSuffix(name, ".subagents")) == nil {
				l.subs = append(l.subs, name)
			}
			continue
		}
		id, ok := strings.CutSuffix(name, ".json")
		if !ok || strings.HasPrefix(name, ".") {
			continue
		}
		ref := Ref{SessionID: id, Locator: filepath.Join(dir, name)}
		if parent != "" {
			if !validJobID(id) {
				continue
			}
			ref = Ref{SessionID: parent, JobID: id, Locator: ref.Locator}
		} else if session.ValidateID(id) != nil {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		ref.Sig = fmt.Sprintf("%d:%d", fi.ModTime().UnixNano(), fi.Size())
		l.refs = append(l.refs, ref)
	}
	if now.Sub(mod) >= dirSettle {
		s.dirs[dir] = l
	} else {
		delete(s.dirs, dir)
	}
	return l, nil
}

func validJobID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

// --- decoding ---------------------------------------------------------------

// The file shapes, restricted to what recall reads. Fields left out
// (thinking, signatures, image data, usage, prompt_context, system_prompt)
// are skipped by the decoder without being kept.
type fileContent struct {
	Type      string         `json:"type"`
	Text      string         `json:"text"`
	ToolName  string         `json:"tool_name"`
	Arguments map[string]any `json:"arguments"`
	MimeType  string         `json:"mime_type"`
	Filename  string         `json:"filename"`
}

type fileMessage struct {
	MsgID     string         `json:"msg_id"`
	Role      string         `json:"role"`
	Content   []fileContent  `json:"content"`
	Timestamp int64          `json:"timestamp"`
	ToolName  string         `json:"tool_name"`
	IsError   bool           `json:"is_error"`
	Custom    map[string]any `json:"custom"`
}

type fileEntry struct {
	ID         string      `json:"id"`
	ParentID   string      `json:"parent_id"`
	Timestamp  time.Time   `json:"ts"`
	Type       string      `json:"type"`
	Message    fileMessage `json:"message"`
	Compaction struct {
		Summary       string   `json:"summary"`
		ModifiedFiles []string `json:"modified_files"`
	} `json:"compaction"`
}

type fileSession struct {
	ID       string                     `json:"id"`
	Created  time.Time                  `json:"created"`
	Updated  time.Time                  `json:"updated"`
	Title    string                     `json:"title"`
	Metadata map[string]json.RawMessage `json:"metadata"`
	LeafID   string                     `json:"leaf_id"`
	Entries  []fileEntry                `json:"entries"`
	Messages []fileMessage              `json:"messages"`
}

type fileSubagent struct {
	JobID      string        `json:"job_id"`
	Task       string        `json:"task"`
	Title      string        `json:"title"`
	Status     string        `json:"status"`
	Result     string        `json:"result"`
	Error      string        `json:"error"`
	StartedAt  time.Time     `json:"started_at"`
	FinishedAt time.Time     `json:"finished_at"`
	Messages   []fileMessage `json:"messages"`
}

func headerOf(fs *fileSession) Header {
	h := Header{ID: fs.ID, Title: fs.Title, Created: fs.Created, Updated: fs.Updated}
	str := func(k string) string {
		var v string
		_ = json.Unmarshal(fs.Metadata[k], &v)
		return v
	}
	h.CWD = str(session.MetaCWD)
	h.Kind = str(session.MetaKind)
	if key := str(session.MetaCodebaseKey); session.IsCodebaseKey(key) {
		h.CodebaseKey = key
	}
	var detached bool
	_ = json.Unmarshal(fs.Metadata[session.MetaOwnerDetached], &detached)
	h.Detached = detached
	return h
}

// Header decodes the session object only up to its messages: the header
// fields come first in the file (see session.Session's field order).
func (s *FileSource) Header(ctx context.Context, ref Ref) (Header, error) {
	f, err := os.Open(ref.Locator)
	if err != nil {
		return Header{}, err
	}
	defer func() { _ = f.Close() }()
	dec := json.NewDecoder(f)
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return Header{}, fmt.Errorf("recall: %s: not a session object", ref.SessionID)
	}
	var fs fileSession
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return Header{}, err
		}
		key, _ := tok.(string)
		var target any
		switch key {
		case "id":
			target = &fs.ID
		case "created":
			target = &fs.Created
		case "updated":
			target = &fs.Updated
		case "title":
			target = &fs.Title
		case "metadata":
			target = &fs.Metadata
		case "leaf_id", "entries", "messages", "prompt_context":
			// Past the header: the rest is the conversation.
			return finishHeader(&fs, ref)
		}
		if target == nil {
			var skip json.RawMessage
			err = dec.Decode(&skip)
		} else {
			err = dec.Decode(target)
		}
		if err != nil {
			return Header{}, err
		}
	}
	return finishHeader(&fs, ref)
}

func finishHeader(fs *fileSession, ref Ref) (Header, error) {
	if fs.ID != ref.SessionID {
		return Header{}, fmt.Errorf("recall: %s holds session %q", ref.Locator, fs.ID)
	}
	return headerOf(fs), nil
}

func decodeFile(path string, v any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return json.NewDecoder(f).Decode(v)
}

func (s *FileSource) Session(_ context.Context, ref Ref) (*Transcript, error) {
	var fs fileSession
	if err := decodeFile(ref.Locator, &fs); err != nil {
		return nil, err
	}
	if fs.ID != ref.SessionID {
		return nil, fmt.Errorf("recall: %s holds session %q", ref.Locator, fs.ID)
	}
	t := &Transcript{Header: headerOf(&fs)}
	if len(fs.Entries) == 0 {
		// A v1 session: a flat list is its only branch.
		for i := range fs.Messages {
			t.Messages = append(t.Messages, convert(&fs.Messages[i], "", time.Time{}))
		}
		return t, nil
	}
	for _, e := range activePath(fs.Entries, fs.LeafID) {
		switch e.Type {
		case string(session.EntryMessage):
			t.Messages = append(t.Messages, convert(&e.Message, e.ID, e.Timestamp))
		case string(session.EntryCompaction):
			t.Messages = append(t.Messages, Message{
				ID: e.ID, EntryID: e.ID, Role: "compaction", TS: e.Timestamp,
				Text: e.Compaction.Summary, ModifiedFiles: e.Compaction.ModifiedFiles,
			})
		}
	}
	return t, nil
}

func (s *FileSource) Subagent(_ context.Context, ref Ref) (*SubagentRun, error) {
	var fsub fileSubagent
	if err := decodeFile(ref.Locator, &fsub); err != nil {
		return nil, err
	}
	if fsub.JobID != ref.JobID {
		return nil, fmt.Errorf("recall: %s holds job %q", ref.Locator, fsub.JobID)
	}
	run := &SubagentRun{
		JobID: fsub.JobID, Title: fsub.Title, Task: fsub.Task, Status: fsub.Status,
		Result: fsub.Result, Error: fsub.Error, Started: fsub.StartedAt, Finished: fsub.FinishedAt,
	}
	for i := range fsub.Messages {
		run.Messages = append(run.Messages, convert(&fsub.Messages[i], "", time.Time{}))
	}
	return run, nil
}

// activePath returns the entries from the root to leaf. Entries on branches a
// rewind abandoned are not on it.
func activePath(entries []fileEntry, leaf string) []*fileEntry {
	if leaf == "" {
		leaf = entries[len(entries)-1].ID
	}
	index := make(map[string]int, len(entries))
	for i := range entries {
		index[entries[i].ID] = i
	}
	var path []*fileEntry
	seen := make(map[string]bool)
	for id := leaf; id != ""; {
		i, ok := index[id]
		if !ok || seen[id] {
			break
		}
		seen[id] = true
		path = append(path, &entries[i])
		id = entries[i].ParentID
	}
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	return path
}

func convert(m *fileMessage, entryID string, entryTS time.Time) Message {
	out := Message{
		ID: m.MsgID, EntryID: entryID, Role: m.Role, ToolName: m.ToolName,
		IsError: m.IsError, Custom: m.Custom,
	}
	if out.ID == "" {
		out.ID = entryID
	}
	switch {
	case m.Timestamp > 0:
		out.TS = time.Unix(m.Timestamp, 0).UTC()
	case !entryTS.IsZero():
		out.TS = entryTS.UTC()
	}
	var text []string
	for _, c := range m.Content {
		switch c.Type {
		case "text":
			text = append(text, c.Text)
		case "tool_call":
			out.Calls = append(out.Calls, ToolCall{Name: c.ToolName, Args: c.Arguments})
		case "image":
			out.Media = append(out.Media, "[image "+c.MimeType+"]")
		case "document":
			out.Media = append(out.Media, "[document "+c.Filename+"]")
		}
	}
	out.Text = strings.Join(text, "\n")
	return out
}
