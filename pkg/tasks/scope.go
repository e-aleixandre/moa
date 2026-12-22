package tasks

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// Scope binds the shared repository to one session. The session's identity is
// fixed at construction by bootstrap; nothing the model says can change it.
type Scope struct {
	repo      *Repo
	sessionID string
	cwd       string
	tz        string
	// recordedKey is the project recorded in the session, "" for none.
	recordedKey string

	owners       OwnerDirectory
	ownerSession bool
	// sessionTitle names an executor session in the owner's list; nil
	// outside serve, where sessions have no roster.
	sessionTitle func(id string) string

	keyOnce sync.Once
	key     string
}

// NewScope binds repo to a session and its working directory.
func NewScope(repo *Repo, sessionID, cwd string) *Scope {
	return &Scope{repo: repo, sessionID: sessionID, cwd: cwd}
}

// WithProjectKey sets the project recorded in the session, which wins over its
// directory (core.SessionCodebaseKey).
func (s *Scope) WithProjectKey(key string) *Scope {
	s.recordedKey = key
	return s
}

// WithTZ records the IANA zone of the device that created the session ("" when
// unknown). Set once at construction, before the scope is shared.
func (s *Scope) WithTZ(tz string) *Scope {
	s.tz = tz
	return s
}

// WithOwners gives the scope the owner directory, and says whether the
// session was built as a project owner's conversation: only then is send
// offered, and it is still checked against the directory on every call.
func (s *Scope) WithOwners(dir OwnerDirectory, ownerSession bool) *Scope {
	s.owners, s.ownerSession = dir, ownerSession
	return s
}

// WithSessionTitles gives the scope a way to name the session executing a
// task, for the owner's list. Set once at construction.
func (s *Scope) WithSessionTitles(title func(id string) string) *Scope {
	s.sessionTitle = title
	return s
}

func (s *Scope) titler() func(string) string {
	if s == nil {
		return nil
	}
	return s.sessionTitle
}

// Repo is the shared repository.
func (s *Scope) Repo() *Repo { return s.repo }

// SessionID is the identity the scope acts as.
func (s *Scope) SessionID() string { return s.sessionID }

// Actor is the identity used for authorization. The project key is resolved
// lazily: it runs git, and most sessions never touch tasks.
func (s *Scope) Actor() Actor {
	s.keyOnce.Do(func() {
		s.key = core.SessionCodebaseKey(s.recordedKey, s.cwd)
	})
	return Actor{SessionID: s.sessionID, ProjectKey: s.key, ProjectCWD: s.cwd, TZ: s.tz}
}

func opCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 10*time.Second)
}

// Checklist is the session's flat checklist projection.
func (s *Scope) Checklist() []Task {
	ctx, cancel := opCtx()
	defer cancel()
	list, err := s.repo.Checklist(ctx, s.sessionID)
	if err != nil {
		slog.Warn("tasks: read checklist", "session", s.sessionID, "error", err)
		return nil
	}
	return list
}

// Requests is the session's flat list of requests to the owner.
func (s *Scope) Requests() []Task {
	ctx, cancel := opCtx()
	defer cancel()
	list, err := s.repo.Requests(ctx, s.sessionID)
	if err != nil {
		slog.Warn("tasks: read requests", "session", s.sessionID, "error", err)
		return nil
	}
	return list
}

// MarkDone completes a task of this session (checklist or its own request),
// for /tasks done. It reaches nothing outside the session.
func (s *Scope) MarkDone(id int) error {
	ctx, cancel := opCtx()
	defer cancel()
	return s.repo.CompleteForSession(ctx, s.sessionID, int64(id))
}

// ResetChecklist clears this session's checklist only.
func (s *Scope) ResetChecklist() error {
	ctx, cancel := opCtx()
	defer cancel()
	return s.repo.ResetChecklist(ctx, s.sessionID)
}
