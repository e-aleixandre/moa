// Package owner persists the project owner of a codebase: the single agent
// that holds a project's criteria, reads reports from the ordinary sessions
// working on it, and keeps a curated book about it.
//
// An owner lives in the codebase directory the memory store already uses:
//
//	~/.config/moa/codebases/<key>/owner.json   the entity
//	~/.config/moa/codebases/<key>/book/        its curated notes
//
// where <key> is core.CodebaseKey(root), so every git worktree of one
// repository answers to the same owner — the same identity memory is scoped
// by. There is at most one owner per codebase; a session is a child of that
// owner when its cwd resolves to the same key, without any manual link.
package owner

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/e-aleixandre/moa/pkg/book"
	"github.com/e-aleixandre/moa/pkg/core"
)

var (
	// ErrExists is returned when a codebase already has an owner: the one
	// owner per codebase rule is what makes "the owner of this project"
	// answerable without asking which one.
	ErrExists = errors.New("this codebase already has an owner")
	// ErrNotFound reports that no owner.json exists for the requested key/id.
	ErrNotFound = errors.New("owner not found")
	// ErrNoConfigDir reports that the config directory could not be resolved,
	// which disables owners entirely rather than writing to a relative path.
	ErrNoConfigDir = errors.New("cannot resolve the moa config directory")
)

// ProjectFile is the only book file injected into a prompt: the index the
// owner is responsible for keeping accurate.
const ProjectFile = "PROJECT.md"

// MaxProjectBytes caps what PROJECT.md contributes to a session prompt. It is
// paid on every turn of every child, so the index is bounded even if the owner
// lets the file grow. The book tool refuses a write past the same size.
const MaxProjectBytes = book.MaxIndexBytes

// Owner is the persisted entity. Model and Thinking are the conversation's
// defaults at creation time; the session owns them afterwards, like any other.
type Owner struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	CodebaseKey string `json:"codebase_key"`
	Root        string `json:"root"`
	SessionID   string `json:"session_id,omitempty"`
	Model       string `json:"model,omitempty"`
	Thinking    string `json:"thinking,omitempty"`
	// AnswerAsks allows the owner to resolve a child's ask_user. Permissions
	// are never delegated: only questions.
	AnswerAsks bool `json:"answer_asks"`
	// CanonicalRef is the branch whose state areas/ describes (see git.go).
	// Detected once at creation and editable by hand; empty means the position
	// is unknown, which readers state explicitly instead of guessing. Additive:
	// an owner.json written before it existed simply has no canonical ref.
	CanonicalRef string `json:"canonical_ref,omitempty"`
	// Avatar is the identity mark (see avatar.go). Additive and optional: an
	// owner without one resolves to DefaultAvatar(CodebaseKey), so an owner.json
	// written before avatars existed needs no migration.
	Avatar Avatar `json:"avatar,omitzero"`
	// Heartbeat tunes the owner's own clock (see heartbeat.go). Additive and
	// optional: nil means the defaults.
	Heartbeat *Heartbeat `json:"heartbeat,omitempty"`
	// CanSendTasksTo lists the owner IDs this owner may send tasks to without
	// asking the user. One-way: B on A's list says nothing about B sending to
	// A. Additive: an owner.json without it allows nobody.
	CanSendTasksTo []string `json:"can_send_tasks_to,omitempty"`
	// CallLevel is how this owner may reach the user by voice (request_call):
	// CallNever, CallAskFirst or CallRing. Additive: empty reads as CallNever,
	// so every owner starts unable to call until the user turns it on.
	CallLevel string `json:"call_level,omitempty"`
	// CallCostAck records that the user accepted the per-minute cost of the
	// paid provider owner calls would use when no plan is signed in. It is
	// bound to that provider: a different paid provider needs a new one.
	CallCostAck *CallCostAck `json:"call_cost_ack,omitempty"`
	// ActionGate turns on the pre-action book check of the owner's own session:
	// its first sessions send/new or ask_user of a turn is refused once with
	// what the book says about it, unless the turn already read the book.
	// Additive: an owner.json without it leaves the gate off.
	ActionGate bool `json:"action_gate,omitempty"`
	// Dreaming turns on the nightly consolidation of the book (see
	// pkg/dreaming). Additive and optional: nil or enabled unset is off.
	Dreaming *Dreaming `json:"dreaming,omitempty"`
	Created  time.Time `json:"created"`
}

// Call levels of an owner.
const (
	CallNever    = "never"
	CallAskFirst = "ask_first"
	CallRing     = "ring"
)

// CallCostAck is the user's acceptance of a paid provider's cost.
type CallCostAck struct {
	Provider string    `json:"provider"`
	At       time.Time `json:"at"`
}

// ValidCallLevel reports whether s names a call level.
func ValidCallLevel(s string) bool {
	return s == CallNever || s == CallAskFirst || s == CallRing
}

// Calls is the owner's call level; an unset level is CallNever.
func (o Owner) Calls() string {
	if ValidCallLevel(o.CallLevel) {
		return o.CallLevel
	}
	return CallNever
}

// MaySendTasksTo reports whether o may send tasks to the owner id without
// asking the user.
func (o Owner) MaySendTasksTo(id string) bool {
	for _, to := range o.CanSendTasksTo {
		if to == id {
			return true
		}
	}
	return false
}

// Store reads and writes owners under a config directory.
type Store struct {
	configDir string
}

// createMu serializes Create across the process. owner.json is created with
// O_EXCL (the cross-process guard), but the entity is only half of the work:
// the caller also attaches a conversation, and two concurrent creations racing
// there would leave one of them owning a session nothing points at.
var createMu sync.Mutex

// NewStore builds a Store over a moa config root (~/.config/moa).
func NewStore(configDir string) *Store { return &Store{configDir: configDir} }

// Default builds a Store over the resolved config directory, or an error when
// there is none.
func Default() (*Store, error) {
	dir := core.ConfigDir()
	if dir == "" {
		return nil, ErrNoConfigDir
	}
	return NewStore(dir), nil
}

// CodebaseDir is ~/.config/moa/codebases/<key>.
func (s *Store) CodebaseDir(key string) string {
	return filepath.Join(s.configDir, "codebases", key)
}

// BookDir is the owner's book directory for a codebase.
func (s *Store) BookDir(key string) string {
	return filepath.Join(s.CodebaseDir(key), "book")
}

// ActionGateLogPath is where the action gate records what it showed and what
// the owner did next; it never leaves the host.
func (s *Store) ActionGateLogPath(key string) string {
	return filepath.Join(s.CodebaseDir(key), "action-gate.jsonl")
}

func (s *Store) ownerPath(key string) string {
	return filepath.Join(s.CodebaseDir(key), "owner.json")
}

// Create writes a new owner for the codebase containing root and seeds its
// book with a PROJECT.md template. root is canonicalized so the stored path is
// the one CodebaseKey was computed from.
//
// avatar is the chosen identity mark. A zero one takes the deterministic
// default of the codebase; a non-zero one that is not in the closed lists is
// refused rather than stored, so nothing on disk can be undrawable.
func (s *Store) Create(root, name, model, thinking string, answerAsks bool, avatar Avatar) (Owner, error) {
	createMu.Lock()
	defer createMu.Unlock()
	if strings.TrimSpace(name) == "" {
		return Owner{}, errors.New("owner name is required")
	}
	canonical, err := core.CanonicalizePath(root)
	if err != nil {
		return Owner{}, fmt.Errorf("owner root: %w", err)
	}
	info, err := os.Stat(canonical)
	if err != nil || !info.IsDir() {
		return Owner{}, fmt.Errorf("owner root: %s is not a directory", canonical)
	}
	key := core.CodebaseKey(canonical)
	if avatar.IsZero() {
		avatar = DefaultAvatar(key)
	} else if !avatar.Valid() {
		return Owner{}, fmt.Errorf("owner avatar: shape must be one of %v, colour one of %v and tone one of %v", AvatarShapes, AvatarColors, AvatarTones)
	}
	own := Owner{
		ID:          newOwnerID(),
		Name:        strings.TrimSpace(name),
		CodebaseKey: key,
		Root:        canonical,
		Model:       model,
		Thinking:    thinking,
		AnswerAsks:  answerAsks,
		Avatar:      avatar,
		// Asked once, here: the answer is a property of the repository, not of
		// the turn, and every report and prompt needs the same one.
		CanonicalRef: DetectCanonicalRef(canonical),
		Created:      time.Now().UTC(),
	}
	// Create exclusively rather than check-then-write: the check and the write
	// are what makes "one owner per codebase" true, and only the filesystem can
	// make them one step across processes.
	if err := s.createExclusive(own); err != nil {
		return Owner{}, err
	}
	if err := s.seedBook(own); err != nil {
		return Owner{}, err
	}
	return own, nil
}

// createExclusive writes owner.json only if it does not exist yet, reporting
// ErrExists otherwise.
func (s *Store) createExclusive(own Owner) error {
	data, err := json.MarshalIndent(own, "", "  ")
	if err != nil {
		return err
	}
	path := s.ownerPath(own.CodebaseKey)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create codebase dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return ErrExists
	}
	if err != nil {
		return fmt.Errorf("create owner %s: %w", own.CodebaseKey, err)
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		_ = f.Close()
		return fmt.Errorf("write owner %s: %w", own.CodebaseKey, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// Save writes owner.json atomically.
func (s *Store) Save(own Owner) error {
	if own.CodebaseKey == "" {
		return errors.New("owner has no codebase key")
	}
	data, err := json.MarshalIndent(own, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.ownerPath(own.CodebaseKey), append(data, '\n'), 0o600)
}

// FindByCodebase returns the owner of a codebase key, if any. A malformed
// owner.json is an error rather than "no owner": silently treating it as
// absent would let a second owner be created over the first.
func (s *Store) FindByCodebase(key string) (Owner, bool, error) {
	data, err := os.ReadFile(s.ownerPath(key))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return Owner{}, false, nil
	case err != nil:
		return Owner{}, false, fmt.Errorf("read owner %s: %w", key, err)
	}
	var own Owner
	if err := json.Unmarshal(data, &own); err != nil {
		return Owner{}, false, fmt.Errorf("parse owner %s: %w", key, err)
	}
	if own.CodebaseKey == "" {
		own.CodebaseKey = key
	}
	return own, true, nil
}

// FindByDir returns the owner responsible for a working directory.
func (s *Store) FindByDir(dir string) (Owner, bool, error) {
	if dir == "" {
		return Owner{}, false, nil
	}
	return s.FindByCodebase(core.CodebaseKey(dir))
}

// FindBySession returns the owner a session belongs to, from the key
// recorded in it and its directory (core.SessionCodebaseKey).
func (s *Store) FindBySession(recordedKey, dir string) (Owner, bool, error) {
	key := core.SessionCodebaseKey(recordedKey, dir)
	if key == "" {
		return Owner{}, false, nil
	}
	return s.FindByCodebase(key)
}

// FindByID scans the codebase directories for an owner with this ID. Owners
// are few (one per project), so a scan is cheaper than a second index that
// could disagree with the files.
func (s *Store) FindByID(id string) (Owner, bool, error) {
	if id == "" {
		return Owner{}, false, nil
	}
	owners, err := s.List()
	if err != nil {
		return Owner{}, false, err
	}
	for _, own := range owners {
		if own.ID == id {
			return own, true, nil
		}
	}
	return Owner{}, false, nil
}

// ErrAmbiguousName reports a name that more than one owner carries.
var ErrAmbiguousName = errors.New("several owners have that name")

// Match finds the owner a reference names: an exact ID, or else a
// case-insensitive name only one owner carries. It never guesses between two.
func Match(owners []Owner, ref string) (Owner, error) {
	ref = strings.TrimSpace(ref)
	var found Owner
	ambiguous := false
	for _, own := range owners {
		if own.ID == ref {
			return own, nil
		}
		if strings.EqualFold(strings.TrimSpace(own.Name), ref) {
			ambiguous = found.ID != ""
			found = own
		}
	}
	switch {
	case ambiguous:
		return Owner{}, ErrAmbiguousName
	case found.ID == "":
		return Owner{}, ErrNotFound
	}
	return found, nil
}

// List returns every owner on disk, sorted by name.
func (s *Store) List() ([]Owner, error) {
	entries, err := os.ReadDir(filepath.Join(s.configDir, "codebases"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []Owner
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		own, found, err := s.FindByCodebase(entry.Name())
		if err != nil {
			return nil, err
		}
		if found {
			out = append(out, own)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Delete removes owner.json. The book is deliberately kept: it is curated
// project knowledge that outlives the agent that wrote it, and a new owner for
// the same codebase picks it up.
func (s *Store) Delete(key string) error {
	err := os.Remove(s.ownerPath(key))
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	return err
}

// ProjectIndex returns PROJECT.md truncated to MaxProjectBytes, or "" when the
// book has none. A missing or unreadable file is not an error: the prompt
// simply carries no book section.
func (s *Store) ProjectIndex(key string) string {
	data, err := os.ReadFile(filepath.Join(s.BookDir(key), ProjectFile))
	if err != nil {
		return ""
	}
	return capProjectIndex(string(data))
}

// capProjectIndex bounds the index to MaxProjectBytes. A cut is never silent:
// the sessions must know the index goes on, or they act as if what they were
// given were the whole book. The mark's room is reserved inside the budget (its
// digits are at most those of the limit and of the original size), and N counts
// the index bytes actually kept. The mark does not promise that reading
// PROJECT.md recovers the rest: the read tool cuts at its own, larger limit.
func capProjectIndex(full string) string {
	if len(full) <= MaxProjectBytes {
		return full
	}
	reserved := len(indexCutMark(MaxProjectBytes, len(full)))
	kept := truncateUTF8(full, MaxProjectBytes-reserved)
	return kept + indexCutMark(len(kept), len(full))
}

func indexCutMark(kept, total int) string {
	return fmt.Sprintf("\n\n[Index cut: %d of %d bytes shown. Search the book for the topic and read its sheet before acting.]\n", kept, total)
}

// MaxOwnerPrefsBytes caps what OWNER.md contributes to the owner's prompt. It
// is the user's file and nobody trims it for them, so the prompt does.
const MaxOwnerPrefsBytes = 16 * 1024

// OwnerPrefs returns book/OWNER.md: the user's instructions for how this owner
// works, which govern over its built-in role. It is read through the same
// loader PROJECT.md uses, so editing it reaches a live conversation on
// /reload, and it is never written by the owner (pkg/book refuses it):
// instructions the agent can rewrite are not instructions.
func (s *Store) OwnerPrefs(key string) string {
	data, err := os.ReadFile(filepath.Join(s.BookDir(key), book.OwnerFile))
	if err != nil {
		return ""
	}
	return truncateUTF8(stripLegacyOwnerHeader(string(data)), MaxOwnerPrefsBytes)
}

// legacyOwnerHeaders are the headers books were seeded with before 19/11,
// when OWNER.md was "preferences" that "never override the owner's own
// rules". Every book seeded until then still starts with one, and it would
// contradict the prompt that now says the file governs. The header is dropped
// on read, never rewritten: the file is the user's.
var legacyOwnerHeaders = []string{
	"# The user's preferences for this project\n\n" +
		"Edit this file yourself. The owner reads it on every turn and cannot write it.\n" +
		"It carries preferences — how to brief sessions, what to escalate, tone,\n" +
		"conventions — not permissions: it never overrides the owner's own rules.\n",
	"# The user's preferences for this project\n\n" +
		"Edit this file yourself. The owner cannot write it; it rereads it when its\n" +
		"session starts, reloads or compacts, not on every turn.\n" +
		"It carries preferences — how to brief sessions, what to escalate, tone,\n" +
		"conventions — not permissions: it never overrides the owner's own rules.\n",
}

func stripLegacyOwnerHeader(s string) string {
	normalized := strings.ReplaceAll(s, "\r\n", "\n")
	for _, h := range legacyOwnerHeaders {
		if strings.HasPrefix(normalized, h) {
			return strings.TrimPrefix(normalized, h)
		}
	}
	return s
}

// truncateUTF8 caps s at limit bytes without splitting a rune.
func truncateUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut]
}

// seedBook creates the book directory and writes the template of the schema
// (pkg/book) for every file that is absent. An existing book is left untouched
// file by file: a new owner over an old book inherits what is there and only
// gains the parts of the shape that were missing.
//
// Each file is created with O_EXCL rather than checked and then written: the
// check and the write are what makes "never overwrite" true, and only the
// filesystem can make them one step. An unreadable or otherwise failing
// creation fails the seed — silently treating an error as "absent" is how a
// book gets overwritten by a template.
//
// The template is a shape with an explanation inside each file, never invented
// facts: an owner that cannot tell a placeholder from a verified fact is worse
// than an owner with an empty book.
func (s *Store) seedBook(own Owner) error {
	dir := s.BookDir(own.CodebaseKey)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create book dir: %w", err)
	}
	for rel, content := range book.Template() {
		path := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return fmt.Errorf("create book dir: %w", err)
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue // the user's file, or a previous owner's: kept
		}
		if err != nil {
			return fmt.Errorf("seed %s: %w", rel, err)
		}
		if _, err := f.WriteString(content); err != nil {
			_ = f.Close()
			return fmt.Errorf("seed %s: %w", rel, err)
		}
		if err := f.Close(); err != nil {
			return fmt.Errorf("seed %s: %w", rel, err)
		}
	}
	return nil
}

// newOwnerID mints an opaque identifier. The "own_" prefix keeps it
// recognizable in logs and URLs next to session IDs.
func newOwnerID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("own_%d", time.Now().UnixNano())
	}
	return "own_" + hex.EncodeToString(b)
}
