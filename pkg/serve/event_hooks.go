package serve

// Administration of the Events hooks (events.sources) from the web UI: list,
// create, edit, delete, copy the URL and replace the secret. Ingress and
// routing live in inbox.go; every event re-reads the config, so a change here
// applies to the next one without a restart.
//
// The secret is the credential of /hooks/<name>/<secret>. It leaves the server
// only through handleEventHookURL; no listing, error or log carries it.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/owner"
)

const eventHooksPath = "/api/event-hooks"

// Why a hook cannot deliver right now. Stable API tokens.
const (
	hookProblemOwnerMissing   = "owner_missing"
	hookProblemOwnerAmbiguous = "owner_ambiguous"
	hookProblemSessionMissing = "session_missing"
	hookProblemSessionClosed  = "session_closed"
	hookProblemProjectMissing = "project_missing"
	hookProblemInvalid        = "invalid"
)

var (
	errEventHookNotFound = errors.New("this hook no longer exists")
	errEventHookExists   = errors.New("a hook with that name already exists")
	errEventHookChanged  = errors.New("this hook changed somewhere else; check it and try again")

	errEventHooksNameOwner = errors.New("this name is used by event hooks that moa could not update")
)

// eventHookInputError is a request the user can correct.
type eventHookInputError struct{ error }

type eventHookTarget struct {
	Kind string `json:"kind"`
	// ID is the owner or session. An owner written by name in the file is
	// listed with its ID when the name still resolves.
	ID   string `json:"id,omitempty"`
	Path string `json:"path,omitempty"`
	Name string `json:"name,omitempty"`
}

type eventHookInfo struct {
	Name string `json:"name"`
	// Revision identifies the settings the client is looking at. Every change
	// sends it back, so an edit made over newer ones is refused, not merged.
	Revision    string                 `json:"revision"`
	Target      eventHookTarget        `json:"target"`
	Problem     string                 `json:"problem,omitempty"`
	Autorun     bool                   `json:"autorun"`
	WhenNone    string                 `json:"when_none"`
	WhenMany    string                 `json:"when_many"`
	Create      core.EventCreateConfig `json:"create"`
	Rate        int                    `json:"rate"`
	LastEventAt *time.Time             `json:"last_event_at,omitempty"`
}

type eventHooksResponse struct {
	PublicURL string          `json:"public_url"`
	Hooks     []eventHookInfo `json:"hooks"`
}

// eventHookPatch carries the settings a request changes; absent means keep.
type eventHookPatch struct {
	Target   *eventHookTarget        `json:"target"`
	Autorun  *bool                   `json:"autorun"`
	WhenNone *string                 `json:"when_none"`
	WhenMany *string                 `json:"when_many"`
	Create   *core.EventCreateConfig `json:"create"`
	Rate     *int                    `json:"rate"`
}

// eventHookRevisionKey keys the revisions. A bare hash of the settings would
// let whoever reads the list test guesses of a weak secret offline. It lives
// as long as the process: after a restart an open form reloads once.
var eventHookRevisionKey = sync.OnceValue(func() []byte {
	key := make([]byte, 32)
	_, _ = rand.Read(key) // never fails: crypto/rand aborts the process instead
	return key
})

func eventHookRevision(src core.EventSourceConfig) string {
	data, _ := json.Marshal(src)
	mac := hmac.New(sha256.New, eventHookRevisionKey())
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil)[:12])
}

// eventSourcesOnDisk reads the sources without dropping the invalid ones, so
// the list can show a hook the ingress refuses.
func eventSourcesOnDisk() (core.EventsConfig, error) {
	path := core.ConfigSubdir("config.json")
	if path == "" {
		return core.EventsConfig{}, errors.New("config directory unavailable")
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return core.EventsConfig{}, nil
	}
	if err != nil {
		return core.EventsConfig{}, err
	}
	var cfg struct {
		Events core.EventsConfig `json:"events"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return core.EventsConfig{}, err
	}
	return cfg.Events, nil
}

func (m *Manager) eventHooks() (eventHooksResponse, error) {
	cfg, err := eventSourcesOnDisk()
	if err != nil {
		return eventHooksResponse{}, err
	}
	out := eventHooksResponse{PublicURL: cfg.PublicURL, Hooks: []eventHookInfo{}}
	if len(cfg.Sources) == 0 {
		return out, nil
	}
	owners, err := m.eventHookOwners()
	if err != nil {
		return eventHooksResponse{}, err
	}
	sessions := m.List()
	last := map[string]time.Time{}
	if m.events != nil {
		for _, ev := range m.events.List("") {
			if ev.Created.After(last[ev.Source]) {
				last[ev.Source] = ev.Created
			}
		}
	}
	for name, src := range cfg.Sources {
		info := describeEventHook(name, src, owners, sessions)
		if at, ok := last[name]; ok {
			info.LastEventAt = &at
		}
		out.Hooks = append(out.Hooks, info)
	}
	sort.Slice(out.Hooks, func(i, j int) bool {
		a, b := strings.ToLower(out.Hooks[i].Name), strings.ToLower(out.Hooks[j].Name)
		if a != b {
			return a < b
		}
		return out.Hooks[i].Name < out.Hooks[j].Name
	})
	return out, nil
}

func (m *Manager) eventHookOwners() ([]owner.Owner, error) {
	store, err := m.ownerStore()
	if err != nil {
		return nil, err
	}
	return store.List()
}

func describeEventHook(name string, src core.EventSourceConfig, owners []owner.Owner, sessions []SessionInfo) eventHookInfo {
	info := eventHookInfo{
		Name:     name,
		Revision: eventHookRevision(src),
		Target:   eventHookTarget{Kind: src.TargetKind()},
		Autorun:  src.AutorunEnabled(),
		WhenNone: src.WhenNoneOrDefault(),
		WhenMany: src.WhenManyOrDefault(),
		Create:   src.Create,
		Rate:     src.RateOrDefault(),
	}
	switch src.TargetKind() {
	case core.EventTargetOwner:
		own, err := owner.Match(owners, src.Target.Owner)
		switch {
		case errors.Is(err, owner.ErrAmbiguousName):
			info.Target.Name, info.Problem = src.Target.Owner, hookProblemOwnerAmbiguous
		case err != nil:
			info.Target.Name, info.Problem = src.Target.Owner, hookProblemOwnerMissing
		default:
			info.Target.ID, info.Target.Name = own.ID, own.Name
			if own.SessionID == "" {
				info.Problem = hookProblemOwnerMissing
			}
		}
	case core.EventTargetSession:
		info.Target.ID = src.Target.Session
		sess, ok := sessionInfoByID(sessions, src.Target.Session)
		info.Target.Name = sess.Title
		switch {
		case !ok:
			info.Problem = hookProblemSessionMissing
		case sess.State == StateSaved:
			info.Problem = hookProblemSessionClosed
		}
	case core.EventTargetProject:
		info.Target.Path = src.Target.Project
		if stat, err := os.Stat(src.Target.Project); err != nil || !stat.IsDir() {
			info.Problem = hookProblemProjectMissing
		}
	}
	if src.Validate(name) != nil {
		info.Problem = hookProblemInvalid
	}
	return info
}

// resolveEventHookTarget turns a requested destination into the stored one. It
// must exist now, and an owner is always stored by ID: a name stops matching
// when the owner is renamed.
func (m *Manager) resolveEventHookTarget(t eventHookTarget) (core.EventTarget, error) {
	fail := func(msg string) (core.EventTarget, error) {
		return core.EventTarget{}, eventHookInputError{errors.New(msg)}
	}
	switch t.Kind {
	case core.EventTargetInbox:
		return core.EventTarget{Kind: core.EventTargetInbox}, nil
	case core.EventTargetOwner:
		owners, err := m.eventHookOwners()
		if err != nil {
			return core.EventTarget{}, err
		}
		own, err := owner.Match(owners, t.ID)
		if err != nil || own.ID != t.ID {
			return fail("that owner no longer exists; choose another")
		}
		return core.EventTarget{Kind: core.EventTargetOwner, Owner: own.ID}, nil
	case core.EventTargetSession:
		if _, ok := sessionInfoByID(m.List(), t.ID); !ok {
			return fail("that session no longer exists; choose another")
		}
		return core.EventTarget{Kind: core.EventTargetSession, Session: t.ID}, nil
	case core.EventTargetProject:
		path := strings.TrimSpace(t.Path)
		if !filepath.IsAbs(path) {
			return fail("write the folder's full path, starting with /")
		}
		if stat, err := os.Stat(path); err != nil || !stat.IsDir() {
			return fail("that folder does not exist on this server")
		}
		return core.EventTarget{Kind: core.EventTargetProject, Project: filepath.Clean(path)}, nil
	}
	return fail("choose a destination")
}

func (m *Manager) applyEventHookPatch(patch eventHookPatch) (func(*core.EventSourceConfig), error) {
	var target *core.EventTarget
	if patch.Target != nil {
		resolved, err := m.resolveEventHookTarget(*patch.Target)
		if err != nil {
			return nil, err
		}
		target = &resolved
	}
	return func(src *core.EventSourceConfig) {
		if target != nil {
			src.Target = *target
		}
		if patch.Autorun != nil {
			on := *patch.Autorun
			src.Autorun = &on
		}
		if patch.WhenNone != nil {
			src.WhenNone = *patch.WhenNone
		}
		if patch.WhenMany != nil {
			src.WhenMany = *patch.WhenMany
		}
		if patch.Create != nil {
			src.Create = *patch.Create
		}
		if patch.Rate != nil {
			src.Rate = *patch.Rate
		}
	}, nil
}

// saveEventSources runs change over the stored sources under the config lock,
// which other processes (moa hooks) take too. A refused change writes nothing.
func (m *Manager) saveEventSources(change func(*core.EventsConfig) error) error {
	m.configMutationMu.Lock()
	defer m.configMutationMu.Unlock()
	var refused error
	err := core.SaveGlobalConfig(func(cfg *core.MoaConfig) {
		events := core.EventsConfig{Sources: map[string]core.EventSourceConfig{}}
		if cfg.Events != nil {
			events.PublicURL = cfg.Events.PublicURL
			for name, src := range cfg.Events.Sources {
				events.Sources[name] = src
			}
		}
		if refused = change(&events); refused == nil {
			cfg.Events = &events
		}
	})
	if refused != nil {
		return refused
	}
	return err
}

func (m *Manager) createEventHook(name string, patch eventHookPatch) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return eventHookInputError{errors.New("write a name")}
	}
	if core.ValidateEventSourceName(name) != nil {
		return eventHookInputError{errors.New("use up to 64 letters, numbers, dots, dashes or underscores, starting with a letter or a number")}
	}
	if patch.Target == nil {
		return eventHookInputError{errors.New("choose a destination")}
	}
	apply, err := m.applyEventHookPatch(patch)
	if err != nil {
		return err
	}
	secret, err := core.NewEventSecret()
	if err != nil {
		return err
	}
	return m.saveEventSources(func(events *core.EventsConfig) error {
		if _, exists := events.Sources[name]; exists {
			return errEventHookExists
		}
		src := core.EventSourceConfig{Secret: secret}
		apply(&src)
		if err := src.Validate(name); err != nil {
			return eventHookInputError{err}
		}
		events.Sources[name] = src
		return nil
	})
}

// changeEventHook edits one hook if it still is the one the client saw.
func (m *Manager) changeEventHook(name, revision string, change func(*core.EventSourceConfig)) error {
	return m.saveEventSources(func(events *core.EventsConfig) error {
		src, ok := events.Sources[name]
		if !ok {
			return errEventHookNotFound
		}
		if eventHookRevision(src) != revision {
			return errEventHookChanged
		}
		change(&src)
		if err := src.Validate(name); err != nil {
			return eventHookInputError{err}
		}
		events.Sources[name] = src
		return nil
	})
}

func (m *Manager) deleteEventHook(name, revision string) error {
	return m.saveEventSources(func(events *core.EventsConfig) error {
		src, ok := events.Sources[name]
		if !ok {
			return errEventHookNotFound
		}
		if eventHookRevision(src) != revision {
			return errEventHookChanged
		}
		delete(events.Sources, name)
		return nil
	})
}

// eventHookOwnerRefs reads which owner each hook names, and nothing else: a
// mistake elsewhere in the file, or in another hook, must not hide them.
func eventHookOwnerRefs() (map[string]string, error) {
	data, err := os.ReadFile(core.ConfigSubdir("config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !json.Valid(data) {
		return nil, errors.New("config.json is not valid JSON")
	}
	var cfg struct {
		Events struct {
			Sources map[string]struct {
				Target json.RawMessage `json:"target"`
			} `json:"sources"`
		} `json:"events"`
	}
	_ = json.Unmarshal(data, &cfg) // decodes every hook it can
	refs := map[string]string{}
	for name, src := range cfg.Events.Sources {
		var target core.EventTarget
		if json.Unmarshal(src.Target, &target) == nil && target.Kind == core.EventTargetOwner {
			refs[name] = target.Owner
		}
	}
	return refs, nil
}

// pinEventHookOwners rewrites to IDs the hooks whose owner name stops working
// when the owner id takes newName: those that name it today, and those that
// name another owner newName would make ambiguous. An empty id is an owner
// about to be created. Other hooks and files keep working as written. If the
// write fails the caller must not go on: the hook would break in silence.
func (m *Manager) pinEventHookOwners(store *owner.Store, id, newName string) error {
	refs, err := eventHookOwnerRefs()
	if err != nil {
		// Nobody can tell which hooks name an owner, and none works meanwhile.
		slog.Warn("events: cannot check which hooks name an owner", "error", err)
		return nil
	}
	if len(refs) == 0 {
		return nil
	}
	owners, err := store.List()
	if err != nil {
		return err
	}
	pin := func(ref string) (string, bool) {
		own, err := owner.Match(owners, ref)
		if err != nil || own.ID == ref {
			return "", false
		}
		return own.ID, own.ID == id || strings.EqualFold(strings.TrimSpace(ref), strings.TrimSpace(newName))
	}
	var affected []string
	for name, ref := range refs {
		if _, ok := pin(ref); ok {
			affected = append(affected, name)
		}
	}
	if len(affected) == 0 {
		return nil
	}
	if err := m.saveEventSources(func(events *core.EventsConfig) error {
		for name, src := range events.Sources {
			if src.TargetKind() != core.EventTargetOwner {
				continue
			}
			if id, ok := pin(src.Target.Owner); ok {
				src.Target.Owner = id
				events.Sources[name] = src
			}
		}
		return nil
	}); err != nil {
		sort.Strings(affected)
		return fmt.Errorf("%w (%s): fix config.json and try again: %w", errEventHooksNameOwner, strings.Join(affected, ", "), err)
	}
	return nil
}

func writeEventHookError(w http.ResponseWriter, err error) {
	var input eventHookInputError
	switch {
	case errors.Is(err, errEventHookNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, errEventHookExists), errors.Is(err, errEventHookChanged):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.As(err, &input):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		slog.Error("events: hook settings", "error", err)
		http.Error(w, "could not read or save moa's settings", http.StatusInternalServerError)
	}
}

// writeEventHooks answers every read and change with the whole list, so the
// client never has to guess what a change left behind.
func writeEventHooks(w http.ResponseWriter, mgr *Manager, status int) {
	list, err := mgr.eventHooks()
	if err != nil {
		writeEventHookError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, list)
}

func decodeEventHookBody(w http.ResponseWriter, r *http.Request, into any) bool {
	limitBody(w, r, maxJSONBodySize)
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return false
	}
	return true
}

func handleListEventHooks(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeEventHooks(w, mgr, http.StatusOK)
	}
}

func handleCreateEventHook(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name string `json:"name"`
			eventHookPatch
		}
		if !decodeEventHookBody(w, r, &req) {
			return
		}
		if err := mgr.createEventHook(req.Name, req.eventHookPatch); err != nil {
			writeEventHookError(w, err)
			return
		}
		writeEventHooks(w, mgr, http.StatusCreated)
	}
}

func handlePatchEventHook(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Revision string `json:"revision"`
			eventHookPatch
		}
		if !decodeEventHookBody(w, r, &req) {
			return
		}
		apply, err := mgr.applyEventHookPatch(req.eventHookPatch)
		if err == nil {
			err = mgr.changeEventHook(r.PathValue("name"), req.Revision, apply)
		}
		if err != nil {
			writeEventHookError(w, err)
			return
		}
		writeEventHooks(w, mgr, http.StatusOK)
	}
}

func handleDeleteEventHook(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := mgr.deleteEventHook(r.PathValue("name"), r.URL.Query().Get("revision")); err != nil {
			writeEventHookError(w, err)
			return
		}
		writeEventHooks(w, mgr, http.StatusOK)
	}
}

// handleRotateEventHook replaces the secret. The new one is not in the answer:
// the client asks for the URL when the user copies it.
func handleRotateEventHook(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Revision string `json:"revision"`
		}
		if !decodeEventHookBody(w, r, &req) {
			return
		}
		secret, err := core.NewEventSecret()
		if err == nil {
			err = mgr.changeEventHook(r.PathValue("name"), req.Revision, func(src *core.EventSourceConfig) {
				src.Secret = secret
			})
		}
		if err != nil {
			writeEventHookError(w, err)
			return
		}
		writeEventHooks(w, mgr, http.StatusOK)
	}
}

// handleEventHookURL hands out the path with the secret. It is a POST so that
// it needs the CSRF header and no GET, prefetch or cache can hold it.
func handleEventHookURL(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		cfg, err := eventSourcesOnDisk()
		if err != nil {
			writeEventHookError(w, err)
			return
		}
		name := r.PathValue("name")
		src, ok := cfg.Sources[name]
		if !ok {
			writeEventHookError(w, errEventHookNotFound)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"path": hookPathPrefix + url.PathEscape(name) + "/" + url.PathEscape(src.Secret),
		})
	}
}

func handleEventHooksAddress(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			PublicURL string `json:"public_url"`
		}
		if !decodeEventHookBody(w, r, &req) {
			return
		}
		address, err := core.NormalizeEventPublicURL(req.PublicURL)
		if err != nil {
			err = eventHookInputError{err}
		} else {
			err = mgr.saveEventSources(func(events *core.EventsConfig) error {
				events.PublicURL = address
				return nil
			})
		}
		if err != nil {
			writeEventHookError(w, err)
			return
		}
		writeEventHooks(w, mgr, http.StatusOK)
	}
}
