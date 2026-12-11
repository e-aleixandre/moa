package serve

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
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
	"unicode"
)

// Remote MCP credentials. Only SHA-256 hashes of tokens reach the disk; the
// raw value exists in memory for the one response that hands it out.
const (
	remoteAccessTTL  = time.Hour
	remoteRefreshTTL = 30 * 24 * time.Hour
	// remoteUnapprovedTTL bounds how long a registration nobody approved is
	// kept: dynamic registration is unauthenticated, so it must not pile up.
	remoteUnapprovedTTL = 24 * time.Hour
	remoteMaxUnapproved = 32
	// remoteSpentRefresh is how many rotated refresh tokens a client keeps
	// to recognise a replay, which revokes the client.
	remoteSpentRefresh   = 16
	remoteMaxClientName  = 64
	remoteKindOAuth      = "oauth"
	remoteKindBearer     = "bearer"
	remoteTokenAccess    = "access"
	remoteTokenRefresh   = "refresh"
	remoteTokenPersonal  = "personal"
	remoteMCPStoreFile   = "remote_mcp.json"
	remoteMCPAuditFile   = "remote_mcp_audit.jsonl"
	remoteAuditRetention = 90 * 24 * time.Hour
)

var (
	errRemoteClientNotFound = errors.New("remote client not found")
	errRemoteStoreClosed    = errors.New("remote MCP store unavailable")
	errRemoteStoreFull      = errors.New("too many pending registrations")
	// errRemoteCutWiped: a revocation or switch-off could not be written, so
	// the old file was cleared instead. Every client is disconnected and
	// remote control is off, now and after a restart.
	errRemoteCutWiped = errors.New("could not save the change, so remote access was cleared: every app is disconnected and Remote control is off")
	// errRemoteCutNotSaved: neither the change nor the clearing could be
	// written. The cut holds until moa restarts, then the old file returns.
	errRemoteCutNotSaved = errors.New("could not save the change: it holds until moa restarts, then the revoked access comes back. Fix the permissions of the remote MCP store and repeat it")
)

type remoteToken struct {
	Hash      string    `json:"hash"`
	Kind      string    `json:"kind"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

type remoteClient struct {
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	Kind         string        `json:"kind"`
	RedirectURIs []string      `json:"redirect_uris,omitempty"`
	CreatedAt    time.Time     `json:"created_at"`
	ApprovedAt   time.Time     `json:"approved_at,omitzero"`
	LastUsedAt   time.Time     `json:"last_used_at,omitzero"`
	LastAction   string        `json:"last_action,omitempty"`
	Tokens       []remoteToken `json:"tokens,omitempty"`
	SpentRefresh []string      `json:"spent_refresh,omitempty"`
}

type remoteState struct {
	// Disabled is the global "Remote control" switch, off = every call 401.
	Disabled bool            `json:"disabled,omitempty"`
	Clients  []*remoteClient `json:"clients"`
}

// remoteIdentity is who a verified token belongs to.
type remoteIdentity struct {
	ClientID  string
	Name      string
	ExpiresAt time.Time
}

// remoteStore persists remote clients and their token hashes in a 0600 JSON
// file. Every check reads memory under one mutex, so a revocation is seen by
// the very next request.
type remoteStore struct {
	mu    sync.Mutex
	path  string
	state remoteState
	now   func() time.Time
	// onRevoke runs (outside mu) after a client loses its access, to cut its
	// in-flight calls.
	onRevoke func(clientID string)
}

func openRemoteStore(path string) (*remoteStore, error) {
	if path == "" {
		return nil, errors.New("remote MCP storage path unavailable")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create remote MCP directory: %w", err)
	}
	s := &remoteStore{path: path, now: time.Now}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("read remote MCP store: %w", err)
	case len(data) == 0:
		// Cleared by a revocation that could not be saved: start closed.
		s.state = remoteState{Disabled: true}
	default:
		if err := json.Unmarshal(data, &s.state); err != nil {
			return nil, fmt.Errorf("parse remote MCP store: %w", err)
		}
	}
	return s, nil
}

func hashRemoteToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

func newRemoteSecret(prefix string) string {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic(fmt.Sprintf("crypto/rand: %v", err))
	}
	return prefix + base64.RawURLEncoding.EncodeToString(raw[:])
}

func newRemoteID(prefix string) string {
	var raw [9]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic(fmt.Sprintf("crypto/rand: %v", err))
	}
	return prefix + base64.RawURLEncoding.EncodeToString(raw[:])
}

// cleanRemoteName keeps a client name to one short printable line: it is
// shown in Settings and recorded as the "via" of every answer.
func cleanRemoteName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '"' || r == '[' || r == ']' || r == '\\' {
			return -1
		}
		return r
	}, strings.TrimSpace(name))
	name = strings.Join(strings.Fields(name), " ")
	if len([]rune(name)) > remoteMaxClientName {
		name = string([]rune(name)[:remoteMaxClientName])
	}
	return name
}

// commitLocked saves the state, or puts back the state as it was before the
// caller changed it: memory never runs ahead of the file.
func (s *remoteStore) commitLocked(before []byte) error {
	if err := s.saveLocked(); err != nil {
		var restored remoteState
		if json.Unmarshal(before, &restored) == nil {
			s.state = restored
		}
		return err
	}
	return nil
}

func (s *remoteStore) snapshotLocked() []byte {
	data, _ := json.Marshal(s.state)
	return data
}

func (s *remoteStore) saveLocked() error {
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	return writeRemoteFileAtomic(s.path, data)
}

func writeRemoteFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".remote-mcp-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) //nolint:errcheck // gone after a successful rename
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func (s *remoteStore) clientLocked(id string) (*remoteClient, int) {
	for i, c := range s.state.Clients {
		if c.ID == id {
			return c, i
		}
	}
	return nil, -1
}

// pruneLocked drops expired tokens and stale unapproved registrations.
func (s *remoteStore) pruneLocked() {
	now := s.now()
	kept := s.state.Clients[:0]
	for _, c := range s.state.Clients {
		if c.ApprovedAt.IsZero() && c.Kind == remoteKindOAuth && now.Sub(c.CreatedAt) > remoteUnapprovedTTL {
			continue
		}
		toks := c.Tokens[:0]
		for _, t := range c.Tokens {
			if t.ExpiresAt.IsZero() || now.Before(t.ExpiresAt) {
				toks = append(toks, t)
			}
		}
		c.Tokens = toks
		kept = append(kept, c)
	}
	s.state.Clients = kept
}

// registerOAuth records a dynamically registered client. It has no access
// until the user approves an authorization for it.
func (s *remoteStore) registerOAuth(name string, redirectURIs []string) (*remoteClient, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	before := s.snapshotLocked()
	s.pruneLocked()
	unapproved := 0
	for _, c := range s.state.Clients {
		if c.ApprovedAt.IsZero() && c.Kind == remoteKindOAuth {
			unapproved++
		}
	}
	// Registration is unauthenticated: when full, make room by dropping the
	// oldest registration past the approval window (a real client opens its
	// sign-in page within seconds), never one that may be mid-approval.
	if unapproved >= remoteMaxUnapproved {
		oldest := -1
		for i, c := range s.state.Clients {
			if c.ApprovedAt.IsZero() && c.Kind == remoteKindOAuth && s.now().Sub(c.CreatedAt) > remoteAuthPendingTTL &&
				(oldest < 0 || c.CreatedAt.Before(s.state.Clients[oldest].CreatedAt)) {
				oldest = i
			}
		}
		if oldest < 0 {
			return nil, errRemoteStoreFull
		}
		s.state.Clients = append(s.state.Clients[:oldest:oldest], s.state.Clients[oldest+1:]...)
	}
	c := &remoteClient{
		ID: newRemoteID("rc_"), Name: name, Kind: remoteKindOAuth,
		RedirectURIs: redirectURIs, CreatedAt: s.now(),
	}
	s.state.Clients = append(s.state.Clients, c)
	if err := s.commitLocked(before); err != nil {
		return nil, err
	}
	cp := *c
	return &cp, nil
}

// oauthClient returns a registered OAuth client by id.
func (s *remoteStore) oauthClient(id string) (remoteClient, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, _ := s.clientLocked(id)
	if c == nil || c.Kind != remoteKindOAuth {
		return remoteClient{}, false
	}
	return *c, true
}

// createBearer mints a personal token for a named client. The raw token is
// returned once and never stored.
func (s *remoteStore) createBearer(name string) (remoteClient, string, error) {
	tok := newRemoteSecret("moa_pat_")
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	c := &remoteClient{
		ID: newRemoteID("rc_"), Name: name, Kind: remoteKindBearer, CreatedAt: now, ApprovedAt: now,
		Tokens: []remoteToken{{Hash: hashRemoteToken(tok), Kind: remoteTokenPersonal}},
	}
	s.state.Clients = append(s.state.Clients, c)
	if err := s.saveLocked(); err != nil {
		s.state.Clients = s.state.Clients[:len(s.state.Clients)-1]
		return remoteClient{}, "", err
	}
	return *c, tok, nil
}

// errRemoteRefreshReplay: a refresh token that was already rotated came
// back. Someone holds a copy, so the client is revoked.
var errRemoteRefreshReplay = errors.New("refresh token reused")

// issueOAuthTokens mints an access/refresh pair for a client. With spent
// set it is a refresh: spent must be the client's live refresh token, and
// checking and rotating it happen under one lock, so two concurrent uses of
// the same token cannot both succeed. A spent token that comes back is a
// replay and revokes the client.
func (s *remoteStore) issueOAuthTokens(clientID, spent string) (access, refresh string, err error) {
	access, refresh = newRemoteSecret("moa_at_"), newRemoteSecret("moa_rt_")
	s.mu.Lock()
	if s.state.Disabled {
		s.mu.Unlock()
		return "", "", errRemoteStoreClosed
	}
	c, _ := s.clientLocked(clientID)
	if c == nil {
		s.mu.Unlock()
		return "", "", errRemoteClientNotFound
	}
	now := s.now()
	before := s.snapshotLocked()
	if spent != "" {
		h := hashRemoteToken(spent)
		live := -1
		for i, t := range c.Tokens {
			if t.Kind == remoteTokenRefresh && t.Hash == h && now.Before(t.ExpiresAt) {
				live = i
			}
		}
		if live < 0 {
			replay := false
			for _, old := range c.SpentRefresh {
				replay = replay || old == h
			}
			s.mu.Unlock()
			if replay {
				_ = s.revoke(clientID)
				return "", "", errRemoteRefreshReplay
			}
			return "", "", errRemoteClientNotFound
		}
		c.Tokens = append(c.Tokens[:live:live], c.Tokens[live+1:]...)
		c.SpentRefresh = append(c.SpentRefresh, h)
		if n := len(c.SpentRefresh); n > remoteSpentRefresh {
			c.SpentRefresh = c.SpentRefresh[n-remoteSpentRefresh:]
		}
	}
	if c.ApprovedAt.IsZero() {
		c.ApprovedAt = now
	}
	c.Tokens = append(c.Tokens,
		remoteToken{Hash: hashRemoteToken(access), Kind: remoteTokenAccess, ExpiresAt: now.Add(remoteAccessTTL)},
		remoteToken{Hash: hashRemoteToken(refresh), Kind: remoteTokenRefresh, ExpiresAt: now.Add(remoteRefreshTTL)},
	)
	s.pruneLocked()
	err = s.commitLocked(before)
	s.mu.Unlock()
	if err != nil {
		return "", "", err
	}
	return access, refresh, nil
}

// verify maps a bearer token (access or personal) to its client. Refresh
// tokens are not accepted here.
func (s *remoteStore) verify(tok string) (remoteIdentity, bool) {
	if tok == "" {
		return remoteIdentity{}, false
	}
	h := hashRemoteToken(tok)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Disabled {
		return remoteIdentity{}, false
	}
	now := s.now()
	for _, c := range s.state.Clients {
		for _, t := range c.Tokens {
			if t.Hash != h || t.Kind == remoteTokenRefresh {
				continue
			}
			if !t.ExpiresAt.IsZero() && !now.Before(t.ExpiresAt) {
				return remoteIdentity{}, false
			}
			exp := t.ExpiresAt
			if exp.IsZero() {
				// Personal tokens never expire; the SDK middleware wants a time.
				exp = now.Add(24 * time.Hour)
			}
			return remoteIdentity{ClientID: c.ID, Name: c.Name, ExpiresAt: exp}, true
		}
	}
	return remoteIdentity{}, false
}

// saveCutLocked saves a revocation or a switch-off, failing closed: if the
// new state cannot be written, the old file must not survive either, or the
// next start would bring the cut access back. It is truncated (removed if
// that fails), which reopens as remote control off with no clients, and
// memory follows it so what Settings shows is what holds.
func (s *remoteStore) saveCutLocked() error {
	err := s.saveLocked()
	if err == nil {
		return nil
	}
	cleared := false
	if terr := os.Truncate(s.path, 0); terr == nil || errors.Is(terr, os.ErrNotExist) {
		cleared = true
	} else if rerr := os.Remove(s.path); rerr == nil || errors.Is(rerr, os.ErrNotExist) {
		cleared = true
	}
	if !cleared {
		return fmt.Errorf("%w (%v)", errRemoteCutNotSaved, err)
	}
	s.state = remoteState{Disabled: true}
	return fmt.Errorf("%w (%v)", errRemoteCutWiped, err)
}

// cutDone runs after a cut, outside mu: it cancels the calls of clientID
// (all calls when the cut cleared everything or clientID is "").
func (s *remoteStore) cutDone(cb func(string), clientID string, err error) error {
	if cb != nil {
		if errors.Is(err, errRemoteCutWiped) {
			clientID = ""
		}
		cb(clientID)
	}
	return err
}

// revokeToken is RFC 7009: it drops the token and, with it, every access
// token of the same client, and cuts the client's calls in flight. Unknown
// tokens are not an error.
func (s *remoteStore) revokeToken(tok string) error {
	h := hashRemoteToken(tok)
	s.mu.Lock()
	for _, c := range s.state.Clients {
		for _, t := range c.Tokens {
			if t.Hash != h {
				continue
			}
			kept := []remoteToken{}
			for _, other := range c.Tokens {
				if other.Hash != h && other.Kind != remoteTokenAccess {
					kept = append(kept, other)
				}
			}
			c.Tokens = kept
			err := s.saveCutLocked()
			cb, id := s.onRevoke, c.ID
			s.mu.Unlock()
			return s.cutDone(cb, id, err)
		}
	}
	s.mu.Unlock()
	return nil
}

// revoke deletes a client with every token it holds and cuts its calls.
func (s *remoteStore) revoke(clientID string) error {
	s.mu.Lock()
	c, i := s.clientLocked(clientID)
	if c == nil {
		s.mu.Unlock()
		return errRemoteClientNotFound
	}
	s.state.Clients = append(s.state.Clients[:i:i], s.state.Clients[i+1:]...)
	err := s.saveCutLocked()
	cb := s.onRevoke
	s.mu.Unlock()
	return s.cutDone(cb, clientID, err)
}

func (s *remoteStore) setEnabled(enabled bool) error {
	s.mu.Lock()
	s.state.Disabled = !enabled
	var err error
	if enabled {
		// A failed save leaves the file off: safe, so plainly an error.
		if err = s.saveLocked(); err != nil {
			s.state.Disabled = true
		}
		s.mu.Unlock()
		return err
	}
	err = s.saveCutLocked()
	cb := s.onRevoke
	s.mu.Unlock()
	return s.cutDone(cb, "", err)
}

// clientLive reports whether a client may act now: it exists, the user
// approved it, and remote control is on.
func (s *remoteStore) clientLive(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Disabled {
		return false
	}
	c, _ := s.clientLocked(id)
	return c != nil && !c.ApprovedAt.IsZero()
}

// clientExists reports whether a client is still registered, whatever the
// switch says.
func (s *remoteStore) clientExists(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, _ := s.clientLocked(id)
	return c != nil
}

func (s *remoteStore) enabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.state.Disabled
}

// touch records a client's last call. Only memory: the audit log is the
// durable record, and a write per call would be wasted I/O.
func (s *remoteStore) touch(clientID, action string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, _ := s.clientLocked(clientID); c != nil {
		c.LastUsedAt = s.now()
		c.LastAction = action
	}
}

// remoteClientView is a client as Settings lists it.
type remoteClientView struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Kind       string     `json:"kind"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	LastAction string     `json:"last_action"`
}

func (c remoteClient) view() remoteClientView {
	v := remoteClientView{ID: c.ID, Name: c.Name, Kind: c.Kind, CreatedAt: c.CreatedAt, LastAction: c.LastAction}
	if !c.LastUsedAt.IsZero() {
		t := c.LastUsedAt
		v.LastUsedAt = &t
	}
	return v
}

// approvedClients lists the clients the user connected, newest first.
func (s *remoteStore) approvedClients() []remoteClientView {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []remoteClientView{}
	for _, c := range s.state.Clients {
		if !c.ApprovedAt.IsZero() {
			out = append(out, c.view())
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}
