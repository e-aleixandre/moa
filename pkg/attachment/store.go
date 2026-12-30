// Package attachment provides durable, content-addressed blob storage for
// session attachments.
package attachment

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

const (
	defaultOrphanGrace = time.Hour
	stagingMaxAge      = 24 * time.Hour
)

var (
	attachmentIDPattern = regexp.MustCompile(`^att_[0-9a-f]{24}$`)
	sha256Pattern       = regexp.MustCompile(`^[0-9a-f]{64}$`)
	sessionIDPattern    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

// Store is a durable, content-addressed attachment blob store shared across
// sessions. Blobs are keyed by sha256 of their bytes and reference-counted by
// occurrence; a blob is deleted when no session references it.
type Store struct {
	baseDir string

	mu sync.Mutex

	// now and orphanGrace are configurable within this package so tests can
	// exercise garbage collection without waiting.
	now         func() time.Time
	orphanGrace time.Duration
}

// PutMeta contains caller-validated metadata for a blob occurrence.
type PutMeta struct {
	Name   string
	Mime   string
	Kind   string
	Width  int
	Height int
}

// Descriptor is the persisted, byte-free reference to a stored blob. It is
// what a message/session carries instead of base64.
type Descriptor struct {
	ID          string    `json:"id"`
	SHA256      string    `json:"sha256"`
	Name        string    `json:"name"`
	Mime        string    `json:"mime"`
	Size        int64     `json:"size"`
	Kind        string    `json:"kind"`
	Width       int       `json:"width,omitempty"`
	Height      int       `json:"height,omitempty"`
	ModelSHA256 string    `json:"model_sha256,omitempty"`
	ModelSize   int64     `json:"model_size,omitempty"`
	ModelMime   string    `json:"model_mime,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

type catalogEntry struct {
	Size     int64 `json:"size"`
	RefCount int64 `json:"refcount"`
}

type catalog map[string]catalogEntry

// New returns a Store rooted at baseDir, creating its directory tree if
// needed.
func New(baseDir string) (*Store, error) {
	if baseDir == "" {
		return nil, errors.New("attachment: empty base directory")
	}
	for _, dir := range []string{
		baseDir,
		filepath.Join(baseDir, "blobs", "sha256"),
		filepath.Join(baseDir, "sessions"),
		filepath.Join(baseDir, "views"),
		filepath.Join(baseDir, "staging"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("attachment: create directory %s: %w", dir, err)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return nil, fmt.Errorf("attachment: secure directory %s: %w", dir, err)
		}
	}
	return &Store{
		baseDir:     baseDir,
		now:         time.Now,
		orphanGrace: defaultOrphanGrace,
	}, nil
}

// DefaultBaseDir resolves the production attachments root. MOA_CONFIG_DIR is
// honored for container and custom deployments.
func DefaultBaseDir() (string, error) {
	dir := core.ConfigSubdir("attachments", "v1")
	if dir == "" {
		return "", errors.New("attachment: cannot resolve config directory")
	}
	return dir, nil
}

// Put stores raw bytes, deduplicating by their SHA-256 hash. It creates an
// occurrence descriptor but does not attach that occurrence to a session.
func (s *Store) Put(data []byte, meta PutMeta) (Descriptor, error) {
	return s.put(context.Background(), "", data, meta)
}

// PutRef publishes and references both original and model blobs atomically.
func (s *Store) PutRef(sessionID string, data []byte, meta PutMeta) (Descriptor, error) {
	return s.PutRefContext(context.Background(), sessionID, data, meta)
}

// PutRefContext allows the caller to cancel a queued resize.
func (s *Store) PutRefContext(ctx context.Context, sessionID string, data []byte, meta PutMeta) (Descriptor, error) {
	if err := validateSessionID(sessionID); err != nil {
		return Descriptor{}, err
	}
	return s.put(ctx, sessionID, data, meta)
}

func (s *Store) put(ctx context.Context, sessionID string, data []byte, meta PutMeta) (Descriptor, error) {
	stageName, d, err := s.stage(data, meta)
	if err != nil {
		return Descriptor{}, err
	}
	defer func() { _ = os.Remove(stageName) }()
	variantStage, err := s.stageVariant(ctx, data, meta, &d)
	if err != nil {
		return Descriptor{}, err
	}
	if variantStage != "" {
		defer func() { _ = os.Remove(variantStage) }()
	}
	if err := ctx.Err(); err != nil {
		return Descriptor{}, err
	}
	if err := s.withLock(func() error {
		if variantStage != "" {
			if err := s.publishLocked(variantStage, d.ModelSHA256); err != nil {
				return err
			}
		}
		if err := s.publishLocked(stageName, d.SHA256); err != nil {
			return err
		}
		if sessionID != "" {
			return s.addRefLocked(sessionID, d)
		}
		return nil
	}); err != nil {
		return Descriptor{}, err
	}
	return d, nil
}

func (s *Store) stageVariant(ctx context.Context, data []byte, meta PutMeta, d *Descriptor) (string, error) {
	if meta.Kind != "image" {
		return "", nil
	}
	variant, mime := core.ModelImageVariant(ctx, data)
	if variant == nil {
		return "", nil
	}
	stage, vd, err := s.stage(variant, PutMeta{Mime: mime, Kind: "image"})
	if err != nil {
		return "", err
	}
	d.ModelSHA256, d.ModelSize, d.ModelMime = vd.SHA256, vd.Size, mime
	return stage, nil
}

func (s *Store) stage(data []byte, meta PutMeta) (string, Descriptor, error) {
	stage, err := os.CreateTemp(s.stagingDir(), ".upload-*.upload")
	if err != nil {
		return "", Descriptor{}, fmt.Errorf("attachment: create staging file: %w", err)
	}
	stageName := stage.Name()
	if err := stage.Chmod(0o600); err != nil {
		_ = stage.Close()
		_ = os.Remove(stageName)
		return "", Descriptor{}, fmt.Errorf("attachment: secure staging file: %w", err)
	}

	hash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(stage, hash), bytes.NewReader(data)); err != nil {
		_ = stage.Close()
		_ = os.Remove(stageName)
		return "", Descriptor{}, fmt.Errorf("attachment: write staging file: %w", err)
	}
	if err := stage.Sync(); err != nil {
		_ = stage.Close()
		_ = os.Remove(stageName)
		return "", Descriptor{}, fmt.Errorf("attachment: sync staging file: %w", err)
	}
	if err := stage.Close(); err != nil {
		_ = os.Remove(stageName)
		return "", Descriptor{}, fmt.Errorf("attachment: close staging file: %w", err)
	}

	sha := hex.EncodeToString(hash.Sum(nil))
	id, err := newOccurrenceID()
	if err != nil {
		_ = os.Remove(stageName)
		return "", Descriptor{}, err
	}
	descriptor := Descriptor{
		ID:        id,
		SHA256:    sha,
		Name:      sanitizeName(meta.Name),
		Mime:      meta.Mime,
		Size:      int64(len(data)),
		Kind:      meta.Kind,
		Width:     meta.Width,
		Height:    meta.Height,
		CreatedAt: s.now(),
	}
	if err := validateDescriptor(descriptor); err != nil {
		_ = os.Remove(stageName)
		return "", Descriptor{}, err
	}
	return stageName, descriptor, nil
}

// publishLocked publishes a fully synced staging file. The caller must hold
// the store lock.
func (s *Store) publishLocked(stageName, sha string) error {
	if err := validateSHA256(sha); err != nil {
		return err
	}
	final := s.blobPath(sha)
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		return fmt.Errorf("attachment: create blob directory: %w", err)
	}
	if err := os.Chmod(filepath.Dir(final), 0o700); err != nil {
		return fmt.Errorf("attachment: secure blob directory: %w", err)
	}
	// Link is an atomic no-clobber publish on the same filesystem. Unlike
	// os.Rename, it cannot replace an already-published blob from another Put.
	if err := os.Link(stageName, final); err != nil {
		if errors.Is(err, fs.ErrExist) {
			// Confirm a prior publisher's blob entry is durable before referencing it.
			if err := syncDir(filepath.Dir(final)); err != nil {
				return fmt.Errorf("attachment: sync blob directory: %w", err)
			}
			return nil
		}
		return fmt.Errorf("attachment: publish blob: %w", err)
	}
	// Persist the blob entry before any session index can reference it after a power loss.
	if err := syncDir(filepath.Dir(final)); err != nil {
		return fmt.Errorf("attachment: sync blob directory: %w", err)
	}
	if err := os.Remove(stageName); err != nil {
		return fmt.Errorf("attachment: remove published staging file: %w", err)
	}
	return nil
}

// AddRef records one attachment occurrence in a session. It is idempotent for
// an existing (sessionID, descriptor ID) pair.
func (s *Store) AddRef(sessionID string, d Descriptor) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	if err := validateDescriptor(d); err != nil {
		return err
	}

	return s.withLock(func() error {
		return s.addRefLocked(sessionID, d)
	})
}

// addRefLocked records a reference to an already-published blob. The caller
// must hold the store lock.
func (s *Store) addRefLocked(sessionID string, d Descriptor) error {
	if err := s.verifyBlob(d); err != nil {
		return err
	}
	if err := s.verifyModelBlob(d); err != nil {
		return err
	}
	index, err := s.readSessionIndex(sessionID)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			index = make(map[string]Descriptor)
		} else {
			return err
		}
	}
	if old, ok := index[d.ID]; ok {
		if old.SHA256 != d.SHA256 || old.Size != d.Size {
			return fmt.Errorf("attachment: occurrence %s already belongs to another blob", d.ID)
		}
		return nil
	}
	index[d.ID] = d
	if err := s.writeSessionIndex(sessionID, index); err != nil {
		return err
	}
	return s.rebuildCatalogFromIndexes()
}

// Open returns a read-only handle to an attachment only when the requested
// session owns the occurrence.
func (s *Store) Open(sessionID, attID string) (io.ReadCloser, Descriptor, error) {
	return s.open(sessionID, attID, false)
}

func (s *Store) open(sessionID, attID string, model bool) (io.ReadCloser, Descriptor, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, Descriptor{}, err
	}
	if err := validateAttachmentID(attID); err != nil {
		return nil, Descriptor{}, err
	}

	var file *os.File
	var d Descriptor
	err := s.withLock(func() error {
		index, err := s.readSessionIndex(sessionID)
		if err != nil {
			return err
		}
		var ok bool
		d, ok = index[attID]
		if !ok {
			return notFound(attID)
		}
		if err := validateDescriptor(d); err != nil {
			return notFound(attID)
		}
		sha, size := d.SHA256, d.Size
		if model && d.ModelSHA256 != "" {
			sha, size = d.ModelSHA256, d.ModelSize
		}
		file, err = openBlobReadOnly(s.blobPath(sha))
		// An older binary can collect the optional variant as an orphan while
		// retaining the session index. Only the original is required to replay.
		if model && d.ModelSHA256 != "" && errors.Is(err, fs.ErrNotExist) {
			d.ModelSHA256, d.ModelSize, d.ModelMime = "", 0, ""
			size = d.Size
			file, err = openBlobReadOnly(s.blobPath(d.SHA256))
		}
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return notFound(attID)
			}
			return fmt.Errorf("attachment: open blob: %w", err)
		}
		info, err := file.Stat()
		if err != nil {
			_ = file.Close()
			return fmt.Errorf("attachment: stat blob: %w", err)
		}
		if !info.Mode().IsRegular() || info.Size() != size {
			_ = file.Close()
			return notFound(attID)
		}
		return nil
	})
	if err != nil {
		return nil, Descriptor{}, err
	}
	return file, d, nil
}

// Lookup returns the descriptor for a session-owned attachment occurrence.
func (s *Store) Lookup(sessionID, attID string) (Descriptor, bool) {
	if validateSessionID(sessionID) != nil || validateAttachmentID(attID) != nil {
		return Descriptor{}, false
	}
	var d Descriptor
	err := s.withLock(func() error {
		index, err := s.readSessionIndex(sessionID)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		var ok bool
		d, ok = index[attID]
		if !ok || validateDescriptor(d) != nil {
			d = Descriptor{}
		}
		return nil
	})
	return d, err == nil && d.ID != ""
}

// EnsureView returns a durable, session-scoped path for a session-owned
// attachment. Tool views are session-local read-only copies (0400), never
// hardlinks: the view is exposed to agent tools, and a hardlink would let a
// tool corrupt the shared immutable blob across sessions. A view duplicates
// its bytes on disk for integrity and is released with its session. An empty
// legacy descriptor name uses "file" plus a MIME-derived extension when
// available.
func (s *Store) EnsureView(sessionID, attID string) (string, error) {
	if err := validateSessionID(sessionID); err != nil {
		return "", err
	}
	if err := validateAttachmentID(attID); err != nil {
		return "", err
	}

	var viewPath string
	err := s.withLock(func() error {
		index, err := s.readSessionIndex(sessionID)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return notFound(attID)
			}
			return err
		}
		d, ok := index[attID]
		if !ok || validateDescriptor(d) != nil {
			return notFound(attID)
		}
		if err := s.verifyBlob(d); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return notFound(attID)
			}
			return err
		}

		viewPath, err = filepath.Abs(s.viewPath(sessionID, attID, viewFileName(d)))
		if err != nil {
			return fmt.Errorf("attachment: resolve view path: %w", err)
		}
		if err := s.createViewDirs(sessionID, attID); err != nil {
			return err
		}
		ready, err := viewMatchesDescriptor(viewPath, d)
		if err != nil {
			return err
		}
		if ready {
			return nil
		}

		return s.copyView(s.blobPath(d.SHA256), viewPath, d)
	})
	if err != nil {
		return "", err
	}
	return viewPath, nil
}

// EnsureSessionViewDir creates and returns the durable, session-scoped parent
// directory for attachment views. Callers may grant this directory to a tool
// path policy; it never exposes blobs or another session's views.
func (s *Store) EnsureSessionViewDir(sessionID string) (string, error) {
	if err := validateSessionID(sessionID); err != nil {
		return "", err
	}
	path, err := filepath.Abs(s.sessionViewsDir(sessionID))
	if err != nil {
		return "", fmt.Errorf("attachment: resolve session view directory: %w", err)
	}
	if err := s.withLock(func() error {
		return s.createSessionViewDir(sessionID)
	}); err != nil {
		return "", err
	}
	return path, nil
}

// ReleaseSession removes every occurrence owned by a session and unlinks blobs
// which are no longer referenced by any remaining session index.
func (s *Store) ReleaseSession(sessionID string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	return s.withLock(func() error {
		return s.releaseSessionLocked(sessionID)
	})
}

// RemoveRef removes one occurrence reference from a session. It is idempotent
// when the occurrence is not owned by the session.
func (s *Store) RemoveRef(sessionID, attID string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	if err := validateAttachmentID(attID); err != nil {
		return err
	}
	return s.withLock(func() error {
		index, err := s.readSessionIndex(sessionID)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		d, ok := index[attID]
		if !ok {
			return nil
		}
		delete(index, attID)
		if err := s.writeSessionIndex(sessionID, index); err != nil {
			return err
		}
		// Persist the rewritten index before removing an unreferenced blob.
		if err := syncDir(s.sessionsDir()); err != nil {
			return fmt.Errorf("attachment: sync session directory: %w", err)
		}
		refs, err := s.catalogFromIndexes()
		if err != nil {
			return err
		}
		if err := s.writeCatalog(refs); err != nil {
			return err
		}
		for _, sha := range descriptorHashes(d) {
			if _, referenced := refs[sha]; referenced {
				continue
			}
			if err := os.Remove(s.blobPath(sha)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("attachment: remove unreferenced blob: %w", err)
			}
			if err := syncDir(filepath.Dir(s.blobPath(sha))); err != nil {
				return fmt.Errorf("attachment: sync blob directory: %w", err)
			}
		}
		return nil
	})
}

// releaseSessionLocked removes a session index and any blobs no longer
// referenced by remaining indexes. The caller must hold the store lock.
func (s *Store) releaseSessionLocked(sessionID string) error {
	index, err := s.readSessionIndex(sessionID)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			s.removeSessionViews(sessionID)
			return nil
		}
		return err
	}
	if err := os.Remove(s.sessionPath(sessionID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("attachment: remove session index: %w", err)
	}
	// Persist index removal before unlinking blobs so a surviving index never points at a deleted blob after power loss.
	if err := syncDir(s.sessionsDir()); err != nil {
		return fmt.Errorf("attachment: sync session directory: %w", err)
	}
	// Views are derived session-local entries. Their removal is best-effort so
	// a filesystem cleanup failure cannot retain the session's blob references.
	s.removeSessionViews(sessionID)
	refs, err := s.catalogFromIndexes()
	if err != nil {
		return err
	}
	var first error
	if err := s.writeCatalog(refs); err != nil {
		first = err
	}
	removedDirs := make(map[string]struct{})
	for _, d := range index {
		for _, sha := range descriptorHashes(d) {
			if _, referenced := refs[sha]; referenced {
				continue
			}
			path := s.blobPath(sha)
			if err := os.Remove(path); err != nil {
				if !errors.Is(err, fs.ErrNotExist) && first == nil {
					first = fmt.Errorf("attachment: remove unreferenced blob: %w", err)
				}
				continue
			}
			removedDirs[filepath.Dir(path)] = struct{}{}
		}
	}
	// Persist blob unlinks only after the session index removal is durable.
	for dir := range removedDirs {
		if err := syncDir(dir); err != nil && first == nil {
			first = fmt.Errorf("attachment: sync blob directory: %w", err)
		}
	}
	return first
}

// Reconcile rewrites the session ownership indexes and catalog from live
// descriptors, removes indexes absent from live, and garbage-collects old
// unreferenced blobs and stale staging files. It MUST run at startup (or in a
// maintenance window) with no concurrent uploads, AddRef, or PutRef for
// sessions absent from live: live is a snapshot and is not safe for an
// actively uploading store.
func (s *Store) Reconcile(live map[string][]Descriptor) error {
	if err := validateLive(live); err != nil {
		return err
	}
	return s.withLock(func() error {
		for _, descriptors := range live {
			for _, d := range descriptors {
				if err := s.verifyBlob(d); err != nil {
					return err
				}
				if err := s.verifyModelBlob(d); err != nil {
					return err
				}
			}
		}

		for sessionID, descriptors := range live {
			index := make(map[string]Descriptor, len(descriptors))
			for _, d := range descriptors {
				index[d.ID] = d
			}
			if err := s.writeSessionIndex(sessionID, index); err != nil {
				return err
			}
		}
		entries, err := os.ReadDir(s.sessionsDir())
		if err != nil {
			return fmt.Errorf("attachment: list session indexes: %w", err)
		}
		removedIndex := false
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			sessionID := strings.TrimSuffix(entry.Name(), ".json")
			if validateSessionID(sessionID) != nil {
				continue
			}
			if _, keep := live[sessionID]; !keep {
				if err := os.Remove(s.sessionPath(sessionID)); err != nil {
					if !errors.Is(err, fs.ErrNotExist) {
						return fmt.Errorf("attachment: remove stale session index: %w", err)
					}
					continue
				}
				removedIndex = true
			}
		}
		if removedIndex {
			// Persist stale index removals before orphan GC can unlink their blobs.
			if err := syncDir(s.sessionsDir()); err != nil {
				return fmt.Errorf("attachment: sync session directory: %w", err)
			}
		}
		s.removeOrphanViews()

		return s.reconcileIndexesLocked()
	})
}

// ReconcileExisting is the lightweight startup reconcile path. It trusts the
// store's per-session indexes and is O(sessions-with-attachments), rather than
// walking conversation transcripts. Indexes for sessions absent from live are
// released, then the catalog, orphan blobs, and stale staging are reconciled.
func (s *Store) ReconcileExisting(liveSessionIDs map[string]bool) error {
	for sessionID := range liveSessionIDs {
		if err := validateSessionID(sessionID); err != nil {
			return err
		}
	}
	return s.withLock(func() error {
		entries, err := os.ReadDir(s.sessionsDir())
		if err != nil {
			return fmt.Errorf("attachment: list session indexes: %w", err)
		}
		// A missing sessions volume looks just like a fresh install. Never
		// discard existing attachments on the strength of an empty roster.
		if len(liveSessionIDs) == 0 {
			data, err := os.ReadFile(s.catalogPath())
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			var refs catalog
			if len(entries) != 0 || (err == nil && (json.Unmarshal(data, &refs) != nil || len(refs) != 0)) {
				return errors.New("attachment: empty session list with existing attachments; skipping cleanup")
			}
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			sessionID := strings.TrimSuffix(entry.Name(), ".json")
			if validateSessionID(sessionID) != nil || liveSessionIDs[sessionID] {
				continue
			}
			if err := s.releaseSessionLocked(sessionID); err != nil {
				return err
			}
		}
		s.removeOrphanViews()
		return s.reconcileIndexesLocked()
	})
}

// reconcileIndexesLocked rebuilds metadata and removes unowned on-disk state.
// The caller must hold the store lock.
func (s *Store) reconcileIndexesLocked() error {
	refs, err := s.catalogFromIndexes()
	if err != nil {
		return err
	}
	if err := s.writeCatalog(refs); err != nil {
		return err
	}
	if err := s.removeOrphanBlobs(refs); err != nil {
		return err
	}
	return s.removeStaleStaging()
}

func (s *Store) withLock(fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	lock, err := acquireStoreLock(s.lockPath())
	if err != nil {
		return err
	}
	defer lock.Close() //nolint:errcheck
	return fn()
}

func (s *Store) verifyBlob(d Descriptor) error {
	info, err := os.Lstat(s.blobPath(d.SHA256))
	if err != nil {
		return fmt.Errorf("attachment: blob %s: %w", d.SHA256, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() != d.Size {
		return fmt.Errorf("attachment: blob %s does not match descriptor", d.SHA256)
	}
	return nil
}

func (s *Store) verifyModelBlob(d Descriptor) error {
	if d.ModelSHA256 == "" {
		return nil
	}
	err := s.verifyBlob(Descriptor{SHA256: d.ModelSHA256, Size: d.ModelSize})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func descriptorHashes(d Descriptor) []string {
	if d.ModelSHA256 != "" && d.ModelSHA256 != d.SHA256 {
		return []string{d.SHA256, d.ModelSHA256}
	}
	return []string{d.SHA256}
}

func (s *Store) readSessionIndex(sessionID string) (map[string]Descriptor, error) {
	data, err := os.ReadFile(s.sessionPath(sessionID))
	if err != nil {
		return nil, err
	}
	index := make(map[string]Descriptor)
	if err := json.Unmarshal(data, &index); err != nil {
		return nil, fmt.Errorf("attachment: decode session index: %w", err)
	}
	for id, d := range index {
		if id != d.ID || validateDescriptor(d) != nil {
			return nil, errors.New("attachment: invalid session index")
		}
	}
	return index, nil
}

func (s *Store) writeSessionIndex(sessionID string, index map[string]Descriptor) error {
	data, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return fmt.Errorf("attachment: encode session index: %w", err)
	}
	return atomicWrite(s.sessionsDir(), s.sessionPath(sessionID), data)
}

func (s *Store) catalogFromIndexes() (catalog, error) {
	entries, err := os.ReadDir(s.sessionsDir())
	if err != nil {
		return nil, fmt.Errorf("attachment: list session indexes: %w", err)
	}
	refs := make(catalog)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		sessionID := strings.TrimSuffix(entry.Name(), ".json")
		if validateSessionID(sessionID) != nil {
			continue
		}
		index, err := s.readSessionIndex(sessionID)
		if err != nil {
			return nil, err
		}
		for _, d := range index {
			for _, sha := range descriptorHashes(d) {
				size := d.Size
				if sha == d.ModelSHA256 && sha != d.SHA256 {
					size = d.ModelSize
				}
				entry := refs[sha]
				if entry.RefCount != 0 && entry.Size != size {
					return nil, fmt.Errorf("attachment: inconsistent sizes for blob %s", sha)
				}
				entry.Size = size
				entry.RefCount++
				refs[sha] = entry
			}
		}
	}
	return refs, nil
}

func (s *Store) rebuildCatalogFromIndexes() error {
	refs, err := s.catalogFromIndexes()
	if err != nil {
		return err
	}
	return s.writeCatalog(refs)
}

func (s *Store) writeCatalog(refs catalog) error {
	data, err := json.MarshalIndent(refs, "", "  ")
	if err != nil {
		return fmt.Errorf("attachment: encode catalog: %w", err)
	}
	return atomicWrite(s.baseDir, s.catalogPath(), data)
}

func (s *Store) removeOrphanBlobs(refs catalog) error {
	root := filepath.Join(s.baseDir, "blobs", "sha256")
	entries, err := os.ReadDir(root)
	if err != nil {
		return fmt.Errorf("attachment: list blobs: %w", err)
	}
	var first error
	removedDirs := make(map[string]struct{})
	for _, firstDir := range entries {
		if !firstDir.IsDir() || !isLowerHex2(firstDir.Name()) {
			continue
		}
		secondEntries, err := os.ReadDir(filepath.Join(root, firstDir.Name()))
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		for _, secondDir := range secondEntries {
			if !secondDir.IsDir() || !isLowerHex2(secondDir.Name()) {
				continue
			}
			files, err := os.ReadDir(filepath.Join(root, firstDir.Name(), secondDir.Name()))
			if err != nil {
				if first == nil {
					first = err
				}
				continue
			}
			for _, file := range files {
				sha := file.Name()
				if validateSHA256(sha) != nil || sha[:2] != firstDir.Name() || sha[2:4] != secondDir.Name() {
					continue
				}
				if _, referenced := refs[sha]; referenced {
					continue
				}
				path := s.blobPath(sha)
				info, err := os.Lstat(path)
				if err != nil {
					if !errors.Is(err, fs.ErrNotExist) && first == nil {
						first = err
					}
					continue
				}
				if s.now().Sub(info.ModTime()) < s.orphanGrace {
					continue
				}
				if err := os.Remove(path); err != nil {
					if !errors.Is(err, fs.ErrNotExist) && first == nil {
						first = fmt.Errorf("attachment: remove orphan blob: %w", err)
					}
					continue
				}
				removedDirs[filepath.Dir(path)] = struct{}{}
			}
		}
	}
	// Persist orphan unlinks after their indexes have been durably removed.
	for dir := range removedDirs {
		if err := syncDir(dir); err != nil && first == nil {
			first = fmt.Errorf("attachment: sync blob directory: %w", err)
		}
	}
	return first
}

func isLowerHex2(s string) bool {
	return len(s) == 2 && isLowerHexByte(s[0]) && isLowerHexByte(s[1])
}

func isLowerHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f')
}

func (s *Store) removeStaleStaging() error {
	entries, err := os.ReadDir(s.stagingDir())
	if err != nil {
		return fmt.Errorf("attachment: list staging files: %w", err)
	}
	var first error
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".upload") {
			continue
		}
		path := filepath.Join(s.stagingDir(), entry.Name())
		info, err := os.Lstat(path)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) && first == nil {
				first = err
			}
			continue
		}
		if s.now().Sub(info.ModTime()) < stagingMaxAge {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) && first == nil {
			first = fmt.Errorf("attachment: remove stale staging file: %w", err)
		}
	}
	return first
}

func (s *Store) basePath(parts ...string) string {
	return filepath.Join(append([]string{s.baseDir}, parts...)...)
}

func (s *Store) sessionsDir() string { return s.basePath("sessions") }
func (s *Store) stagingDir() string  { return s.basePath("staging") }
func (s *Store) viewsDir() string    { return s.basePath("views") }
func (s *Store) catalogPath() string { return s.basePath("catalog.json") }
func (s *Store) lockPath() string    { return s.basePath("catalog.lock") }

func (s *Store) blobPath(sha string) string {
	return s.basePath("blobs", "sha256", sha[:2], sha[2:4], sha)
}

func (s *Store) sessionPath(sessionID string) string {
	return s.basePath("sessions", sessionID+".json")
}

func (s *Store) sessionViewsDir(sessionID string) string {
	return s.basePath("views", sessionID)
}

func (s *Store) viewPath(sessionID, attID, name string) string {
	return s.basePath("views", sessionID, attID, name)
}

func (s *Store) createViewDirs(sessionID, attID string) error {
	if err := s.createSessionViewDir(sessionID); err != nil {
		return err
	}
	for _, dir := range []string{filepath.Dir(s.viewPath(sessionID, attID, "file"))} {
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("attachment: create view directory: %w", err)
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("attachment: stat view directory: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("attachment: unsafe view directory")
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("attachment: secure view directory: %w", err)
		}
	}
	return nil
}

func (s *Store) createSessionViewDir(sessionID string) error {
	for _, dir := range []string{s.viewsDir(), s.sessionViewsDir(sessionID)} {
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("attachment: create view directory: %w", err)
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("attachment: stat view directory: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("attachment: unsafe view directory")
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("attachment: secure view directory: %w", err)
		}
	}
	return nil
}

// removeSessionViews deliberately ignores cleanup errors: views contain no
// ownership metadata and must not prevent durable reference release.
func (s *Store) removeSessionViews(sessionID string) {
	if err := os.RemoveAll(s.sessionViewsDir(sessionID)); err == nil {
		_ = syncDir(s.viewsDir())
	}
}

// removeOrphanViews examines only one level of the views tree, avoiding a
// walk of view files while collecting views whose session indexes are gone.
func (s *Store) removeOrphanViews() {
	entries, err := os.ReadDir(s.viewsDir())
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || validateSessionID(entry.Name()) != nil {
			continue
		}
		if _, err := os.Lstat(s.sessionPath(entry.Name())); errors.Is(err, fs.ErrNotExist) {
			s.removeSessionViews(entry.Name())
		}
	}
}

func viewFileName(d Descriptor) string {
	if strings.TrimSpace(d.Name) != "" {
		return sanitizeName(d.Name)
	}
	mediaType, _, _ := mime.ParseMediaType(d.Mime)
	if extensions, _ := mime.ExtensionsByType(mediaType); len(extensions) > 0 {
		return "file" + extensions[0]
	}
	return "file"
}

func viewMatchesDescriptor(path string, d Descriptor) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("attachment: stat view: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() != d.Size {
		return false, nil
	}
	return true, nil
}

func ensureExistingView(path string, d Descriptor) error {
	ready, err := viewMatchesDescriptor(path, d)
	if err != nil {
		return err
	}
	if !ready {
		return errors.New("attachment: existing view does not match descriptor")
	}
	return nil
}

func (s *Store) copyView(blobPath, viewPath string, d Descriptor) error {
	source, err := openBlobReadOnly(blobPath)
	if err != nil {
		return fmt.Errorf("attachment: open blob for view copy: %w", err)
	}
	defer source.Close() //nolint:errcheck

	tmp, err := os.CreateTemp(filepath.Dir(viewPath), ".view-*.tmp")
	if err != nil {
		return fmt.Errorf("attachment: create view staging file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("attachment: secure view staging file: %w", err)
	}
	if _, err := io.Copy(tmp, source); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("attachment: copy blob to view: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("attachment: sync view staging file: %w", err)
	}
	if err := tmp.Chmod(0o400); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("attachment: make view read-only: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("attachment: sync read-only view staging file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("attachment: close view staging file: %w", err)
	}
	if err := os.Rename(tmpName, viewPath); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return ensureExistingView(viewPath, d)
		}
		return fmt.Errorf("attachment: publish copied view: %w", err)
	}
	if err := syncDir(filepath.Dir(viewPath)); err != nil {
		return fmt.Errorf("attachment: sync view directory: %w", err)
	}
	return nil
}

func atomicWrite(dir, path string, data []byte) error {
	tmp, err := os.CreateTemp(dir, ".attachment-*.tmp")
	if err != nil {
		return fmt.Errorf("attachment: create temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("attachment: secure temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("attachment: write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("attachment: sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("attachment: close temp file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("attachment: rename temp file: %w", err)
	}
	// Persist the rename so index and catalog updates survive power loss.
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("attachment: sync directory: %w", err)
	}
	return nil
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		if errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EOPNOTSUPP) {
			return nil
		}
		return err
	}
	defer dir.Close() //nolint:errcheck // cannot affect the completed directory sync
	if err := dir.Sync(); err != nil {
		if errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EOPNOTSUPP) {
			return nil
		}
		return err
	}
	return nil
}

func validateLive(live map[string][]Descriptor) error {
	for sessionID, descriptors := range live {
		if err := validateSessionID(sessionID); err != nil {
			return err
		}
		seen := make(map[string]Descriptor, len(descriptors))
		for _, d := range descriptors {
			if err := validateDescriptor(d); err != nil {
				return err
			}
			if old, duplicate := seen[d.ID]; duplicate && old != d {
				return fmt.Errorf("attachment: conflicting duplicate occurrence %s", d.ID)
			}
			seen[d.ID] = d
		}
	}
	return nil
}

func validateDescriptor(d Descriptor) error {
	if err := validateAttachmentID(d.ID); err != nil {
		return err
	}
	if err := validateSHA256(d.SHA256); err != nil {
		return err
	}
	if d.ModelSHA256 != "" {
		if err := validateSHA256(d.ModelSHA256); err != nil {
			return err
		}
		if d.Kind != "image" || d.ModelSize <= 0 || (d.ModelMime != "image/png" && d.ModelMime != "image/jpeg") {
			return errors.New("attachment: invalid model variant")
		}
		if d.ModelSHA256 == d.SHA256 && d.ModelSize != d.Size {
			return errors.New("attachment: inconsistent model variant size")
		}
	} else if d.ModelSize != 0 || d.ModelMime != "" {
		return errors.New("attachment: incomplete model variant")
	}
	if d.Size < 0 || d.Width < 0 || d.Height < 0 {
		return errors.New("attachment: invalid descriptor dimensions or size")
	}
	if _, _, err := mime.ParseMediaType(d.Mime); err != nil {
		return fmt.Errorf("attachment: invalid MIME type: %w", err)
	}
	return nil
}

func validateAttachmentID(id string) error {
	if !attachmentIDPattern.MatchString(id) {
		return errors.New("attachment: invalid attachment ID")
	}
	return nil
}

func validateSHA256(sha string) error {
	if !sha256Pattern.MatchString(sha) {
		return errors.New("attachment: invalid SHA-256")
	}
	return nil
}

func validateSessionID(sessionID string) error {
	if !sessionIDPattern.MatchString(sessionID) {
		return errors.New("attachment: invalid session ID")
	}
	return nil
}

func newOccurrenceID() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("attachment: generate occurrence ID: %w", err)
	}
	return "att_" + hex.EncodeToString(b), nil
}

func sanitizeName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(filepath.Clean(name))
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == 0 || r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name))
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '/') {
		return "attachment"
	}
	return name
}

func notFound(attID string) error {
	return fmt.Errorf("attachment %s: %w", attID, fs.ErrNotExist)
}
