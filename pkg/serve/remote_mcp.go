package serve

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/e-aleixandre/moa/pkg/core"
)

// The remote MCP control server lets an external agent the user connected
// (Grok, Claude, a script) act in moa as the user. It runs on a listener of
// its own that mounts ONLY /mcp, /oauth/* and /.well-known/*: the web UI and
// /api are never reachable through it, whatever a proxy in front forwards.
// Every tool runs the same Serve handler the UI calls, in process, with a
// "mcp" identity, so there is no second copy of any business rule.

const (
	remoteMCPScope        = "moa"
	remoteAuthPendingTTL  = 10 * time.Minute
	remoteAuthCodeTTL     = 2 * time.Minute
	remoteMaxPending      = 16
	remoteMaxRedirectURIs = 5
	remoteMaxRegisterBody = 64 << 10
	remoteMaxFormBody     = 16 << 10
	remoteCodeAlphabet    = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
)

// RemoteMCP is the remote control server. A nil *RemoteMCP means it is off.
type RemoteMCP struct {
	listen    string
	publicURL string
	store     *remoteStore
	audit     *remoteAudit
	watches   *remoteWatches

	mgr *Manager
	api http.Handler // Serve's own routes, dispatched in process

	mu      sync.Mutex
	pending map[string]*remoteAuthRequest // by request id
	codes   map[string]*remoteAuthCode    // by code hash
	calls   map[*remoteInflight]struct{}
	srv     *http.Server
	now     func() time.Time
}

type remoteAuthRequest struct {
	ID            string
	Code          string // shown to the user to match
	ClientID      string
	ClientName    string
	RedirectURI   string
	State         string
	CodeChallenge string
	CreatedAt     time.Time
	ExpiresAt     time.Time
	Status        string // pending | approved
	issued        bool
}

type remoteAuthCode struct {
	ClientID      string
	RedirectURI   string
	CodeChallenge string
	ExpiresAt     time.Time
}

type remoteInflight struct {
	clientID string
	cancel   context.CancelFunc
}

// NewRemoteMCP returns the remote control server for the global config, or
// nil when it is not turned on. dir holds its credential store and audit log.
func NewRemoteMCP(cfg *core.RemoteMCPConfig, dir string) (*RemoteMCP, error) {
	listen := cfg.RemoteMCPListenAddr()
	if listen == "" {
		return nil, nil
	}
	if dir == "" {
		return nil, errors.New("remote mcp: config directory unavailable")
	}
	publicURL := strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/")
	if publicURL != "" {
		u, err := url.Parse(publicURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.Path != "" {
			return nil, fmt.Errorf("remote mcp: public_url must be an origin like https://example.com")
		}
	}
	store, err := openRemoteStore(filepath.Join(dir, remoteMCPStoreFile))
	if err != nil {
		return nil, err
	}
	watches, err := openRemoteWatches(remoteWatchPath(dir), store.clientLive, store.clientExists)
	if err != nil {
		return nil, err
	}
	rm := &RemoteMCP{
		listen:    listen,
		publicURL: publicURL,
		store:     store,
		watches:   watches,
		audit:     openRemoteAudit(filepath.Join(dir, remoteMCPAuditFile), time.Now()),
		pending:   map[string]*remoteAuthRequest{},
		codes:     map[string]*remoteAuthCode{},
		calls:     map[*remoteInflight]struct{}{},
		now:       time.Now,
	}
	store.onRevoke = rm.cancelCalls
	return rm, nil
}

// WithRemoteMCP wires the remote control server to this Serve: its tools
// dispatch to Serve's routes, and Settings administers its clients.
func WithRemoteMCP(rm *RemoteMCP) ServerOption {
	return func(o *serverOptions) { o.remoteMCP = rm }
}

func (rm *RemoteMCP) attach(m *Manager, api http.Handler) {
	if rm == nil {
		return
	}
	rm.mgr = m
	// Normally given to NewManager already (ManagerConfig.RemoteMCP), so the
	// sessions resumed at startup are watched too; this covers an embedder
	// that only passed WithRemoteMCP.
	m.remoteWatches.CompareAndSwap(nil, rm.watches)
	rm.watches.start(m)
	// Route authorization stays in the path: an "mcp" identity is refused by
	// every owner-admin route (credentials, devices, providers) even if a
	// tool ever named one.
	rm.api = routeAuthorizationMiddleware(api)
}

// watchEngine is the watch engine, nil when remote control is off.
func (rm *RemoteMCP) watchEngine() *remoteWatches {
	if rm == nil {
		return nil
	}
	return rm.watches
}

// Close stops the watch deliveries. ListenAndServe calls it on shutdown.
func (rm *RemoteMCP) Close() {
	if rm == nil {
		return
	}
	rm.cancelCalls("")
	rm.watches.close()
}

// Addr is the address the listener binds.
func (rm *RemoteMCP) Addr() string { return rm.listen }

// ListenAndServe runs the dedicated listener until ctx ends.
func (rm *RemoteMCP) ListenAndServe(ctx context.Context) error {
	ln, err := net.Listen("tcp", rm.listen)
	if err != nil {
		return fmt.Errorf("remote mcp: listen %s: %w", rm.listen, err)
	}
	srv := &http.Server{Handler: rm.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second}
	rm.mu.Lock()
	rm.srv = srv
	rm.mu.Unlock()
	go func() {
		<-ctx.Done()
		rm.Close()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Handler is everything the dedicated listener serves. Anything not listed
// here is a 404: there is no fallback to the UI or the API.
func (rm *RemoteMCP) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", rm.handleResourceMetadata)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", rm.handleResourceMetadata)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", rm.handleAuthServerMetadata)
	mux.HandleFunc("POST /oauth/register", rm.handleRegister)
	mux.HandleFunc("GET /oauth/authorize", rm.handleAuthorize)
	mux.HandleFunc("GET /oauth/authorize/wait", rm.handleAuthorizeWait)
	mux.HandleFunc("POST /oauth/token", rm.handleToken)
	mux.HandleFunc("POST /oauth/revoke", rm.handleRevoke)
	mux.Handle("/mcp", rm.requireToken(rm.mcpHandler()))
	mux.HandleFunc("/", http.NotFound)
	return noStore(mux)
}

func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// baseURL is the origin clients reach this listener through: the configured
// public_url, or the request's own host behind a TLS-terminating proxy.
func (rm *RemoteMCP) baseURL(r *http.Request) string {
	if rm.publicURL != "" {
		return rm.publicURL
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// MCPURL is the URL to paste into a remote client, "" when it is not known
// without a request (no public_url configured).
func (rm *RemoteMCP) MCPURL() string {
	if rm.publicURL != "" {
		return rm.publicURL + "/mcp"
	}
	return ""
}

func writeOAuthJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func oauthError(w http.ResponseWriter, status int, code, desc string) {
	writeOAuthJSON(w, status, map[string]string{"error": code, "error_description": desc})
}

func (rm *RemoteMCP) handleResourceMetadata(w http.ResponseWriter, r *http.Request) {
	base := rm.baseURL(r)
	w.Header().Set("Access-Control-Allow-Origin", "*")
	writeOAuthJSON(w, http.StatusOK, &oauthex.ProtectedResourceMetadata{
		Resource:               base + "/mcp",
		AuthorizationServers:   []string{base},
		ScopesSupported:        []string{remoteMCPScope},
		BearerMethodsSupported: []string{"header"},
		ResourceName:           "moa",
	})
}

func (rm *RemoteMCP) handleAuthServerMetadata(w http.ResponseWriter, r *http.Request) {
	base := rm.baseURL(r)
	w.Header().Set("Access-Control-Allow-Origin", "*")
	writeOAuthJSON(w, http.StatusOK, &oauthex.AuthServerMeta{
		Issuer:                            base,
		AuthorizationEndpoint:             base + "/oauth/authorize",
		TokenEndpoint:                     base + "/oauth/token",
		RegistrationEndpoint:              base + "/oauth/register",
		RevocationEndpoint:                base + "/oauth/revoke",
		ScopesSupported:                   []string{remoteMCPScope},
		ResponseTypesSupported:            []string{"code"},
		GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
		TokenEndpointAuthMethodsSupported: []string{"none"},
		CodeChallengeMethodsSupported:     []string{"S256"},
	})
}

// validRedirectURI accepts https, or http only to a loopback host (native
// and CLI clients), with no fragment.
func validRedirectURI(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Fragment != "" || u.User != nil {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		host := u.Hostname()
		if host == "localhost" {
			return true
		}
		ip := net.ParseIP(host)
		return ip != nil && ip.IsLoopback()
	}
	return false
}

// handleRegister is dynamic client registration (RFC 7591) for public
// clients. Registering grants nothing: a client acts only after the user
// approves it in moa.
func (rm *RemoteMCP) handleRegister(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, remoteMaxRegisterBody)
	var body struct {
		RedirectURIs []string `json:"redirect_uris"`
		ClientName   string   `json:"client_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "invalid JSON")
		return
	}
	if len(body.RedirectURIs) == 0 || len(body.RedirectURIs) > remoteMaxRedirectURIs {
		oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", fmt.Sprintf("1 to %d redirect_uris are required", remoteMaxRedirectURIs))
		return
	}
	for _, u := range body.RedirectURIs {
		if len(u) > 2048 || !validRedirectURI(u) {
			oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect_uris must be https, or http to a loopback host")
			return
		}
	}
	name := cleanRemoteName(body.ClientName)
	if name == "" {
		name = "Remote client"
	}
	c, err := rm.store.registerOAuth(name, body.RedirectURIs)
	if errors.Is(err, errRemoteStoreFull) {
		oauthError(w, http.StatusTooManyRequests, "temporarily_unavailable", "too many pending registrations; try again later")
		return
	}
	if err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", "registration could not be saved")
		return
	}
	writeOAuthJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  c.ID,
		"client_id_issued_at":        c.CreatedAt.Unix(),
		"client_name":                c.Name,
		"redirect_uris":              c.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
}

func userCode(name string) string {
	prefix := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' {
			return r - 'a' + 'A'
		}
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, name)
	if len(prefix) > 4 {
		prefix = prefix[:4]
	}
	if prefix == "" {
		prefix = "MOA"
	}
	var raw [4]byte
	_, _ = rand.Read(raw[:])
	suffix := make([]byte, 4)
	for i, b := range raw {
		suffix[i] = remoteCodeAlphabet[int(b)%len(remoteCodeAlphabet)]
	}
	return prefix + "-" + string(suffix)
}

func (rm *RemoteMCP) pruneAuthLocked() {
	now := rm.now()
	for id, p := range rm.pending {
		if now.After(p.ExpiresAt) {
			delete(rm.pending, id)
		}
	}
	for h, c := range rm.codes {
		if now.After(c.ExpiresAt) {
			delete(rm.codes, h)
		}
	}
}

func redirectWith(w http.ResponseWriter, r *http.Request, redirectURI string, params url.Values) {
	u, err := url.Parse(redirectURI)
	if err != nil {
		http.Error(w, "invalid redirect_uri", http.StatusBadRequest)
		return
	}
	q := u.Query()
	for k, vs := range params {
		for _, v := range vs {
			if v != "" {
				q.Set(k, v)
			}
		}
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// handleAuthorize starts an authorization: it never asks for a password.
// It shows a short code, and the user approves the request by typing that
// code in moa's Settings, where they are already signed in.
func (rm *RemoteMCP) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	client, ok := rm.store.oauthClient(q.Get("client_id"))
	redirectURI := q.Get("redirect_uri")
	registered := false
	if ok {
		for _, u := range client.RedirectURIs {
			if u == redirectURI {
				registered = true
			}
		}
	}
	// Without a known client and one of its own redirect URIs there is no
	// safe place to send an error: say it here (RFC 6749 §4.1.2.1).
	if !ok || !registered {
		rm.renderAuthPage(w, http.StatusBadRequest, authPage{Title: "This connection link is not valid", Body: "Start the connection again from your app."})
		return
	}
	state := q.Get("state")
	// Errors before the user consented are shown here, not sent to the
	// redirect URI: whoever registered it could otherwise use moa's origin
	// as an open redirect.
	fail := func(_, desc string) {
		rm.renderAuthPage(w, http.StatusBadRequest, authPage{Title: "This connection request is not valid", Body: desc + ". Start the connection again from your app."})
	}
	if q.Get("response_type") != "code" {
		fail("unsupported_response_type", "only response_type=code is supported")
		return
	}
	challenge := q.Get("code_challenge")
	if q.Get("code_challenge_method") != "S256" || len(challenge) != 43 {
		fail("invalid_request", "PKCE with code_challenge_method=S256 is required")
		return
	}
	if res := q.Get("resource"); res != "" && !sameResource(res, rm.baseURL(r)+"/mcp") {
		fail("invalid_target", "unknown resource")
		return
	}
	now := rm.now()
	req := &remoteAuthRequest{
		ID: newRemoteSecret(""), Code: userCode(client.Name), ClientID: client.ID, ClientName: client.Name,
		RedirectURI: redirectURI, State: state, CodeChallenge: challenge,
		CreatedAt: now, ExpiresAt: now.Add(remoteAuthPendingTTL), Status: "pending",
	}
	rm.mu.Lock()
	rm.pruneAuthLocked()
	full := len(rm.pending) >= remoteMaxPending
	if !full {
		for rm.codeInUseLocked(req.Code) {
			req.Code = userCode(client.Name)
		}
		rm.pending[req.ID] = req
	}
	rm.mu.Unlock()
	if full {
		// Refuse rather than evict: a flood must not push out the request
		// the user is approving.
		rm.renderAuthPage(w, http.StatusTooManyRequests, authPage{Title: "Too many connection requests", Body: "Wait a few minutes and start the connection again from your app."})
		return
	}
	rm.renderWaiting(w, req)
}

// handleAuthorizeWait is where the waiting page refreshes to: once the user
// has decided in moa it sends the browser back to the client.
func (rm *RemoteMCP) handleAuthorizeWait(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("request")
	rm.mu.Lock()
	rm.pruneAuthLocked()
	req := rm.pending[id]
	var code string
	var snapshot remoteAuthRequest
	if req != nil {
		snapshot = *req
		switch {
		case req.Status == "approved" && !req.issued:
			code = newRemoteSecret("")
			rm.codes[hashRemoteToken(code)] = &remoteAuthCode{
				ClientID: req.ClientID, RedirectURI: req.RedirectURI, CodeChallenge: req.CodeChallenge,
				ExpiresAt: rm.now().Add(remoteAuthCodeTTL),
			}
			req.issued = true
			delete(rm.pending, id)
		}
	}
	rm.mu.Unlock()
	switch {
	case req == nil:
		rm.renderAuthPage(w, http.StatusNotFound, authPage{Title: "This request expired", Body: "Start the connection again from your app."})
	case code != "":
		redirectWith(w, r, snapshot.RedirectURI, url.Values{"code": {code}, "state": {snapshot.State}, "iss": {rm.baseURL(r)}})
	default:
		rm.renderWaiting(w, &snapshot)
	}
}

type authPage struct {
	Title   string
	Body    string
	Code    string
	Refresh string
}

var authPageTmpl = template.Must(template.New("auth").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
{{if .Refresh}}<meta http-equiv="refresh" content="3;url={{.Refresh}}">{{end}}
<title>{{.Title}} · moa</title>
<style>
body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;font:16px/1.5 system-ui,-apple-system,sans-serif;background:#0f1115;color:#e6e8eb}
main{max-width:26rem;padding:2rem 1.5rem;text-align:center}
h1{font-size:1.25rem;font-weight:600;margin:0 0 .75rem}
p{margin:0 0 1rem;color:#a9b0bb}
code{display:inline-block;margin:.5rem 0 1.25rem;padding:.6rem 1rem;border-radius:.5rem;background:#1b1f27;font:600 1.6rem/1 ui-monospace,monospace;letter-spacing:.08em;color:#fff}
</style></head><body><main>
<h1>{{.Title}}</h1>
{{if .Code}}<code>{{.Code}}</code>{{end}}
<p>{{.Body}}</p>
</main></body></html>`))

func (rm *RemoteMCP) renderAuthPage(w http.ResponseWriter, status int, page authPage) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	_ = authPageTmpl.Execute(w, page)
}

func (rm *RemoteMCP) renderWaiting(w http.ResponseWriter, req *remoteAuthRequest) {
	rm.renderAuthPage(w, http.StatusOK, authPage{
		Title:   "Approve " + req.ClientName + " in moa",
		Code:    req.Code,
		Body:    "Open moa, go to Settings › Voice & Devices › Remote MCP and enter this code. Only continue if you started this from " + redirectHost(req.RedirectURI) + ". This page continues on its own.",
		Refresh: "/oauth/authorize/wait?request=" + url.QueryEscape(req.ID),
	})
}

// normalizeUserCode makes typing forgiving: case, spaces and dashes do not
// matter.
func normalizeUserCode(code string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		}
		return -1
	}, code)
}

func (rm *RemoteMCP) codeInUseLocked(code string) bool {
	for _, p := range rm.pending {
		if normalizeUserCode(p.Code) == normalizeUserCode(code) {
			return true
		}
	}
	return false
}

// findByCodeLocked is the one pending request with the code the user typed.
func (rm *RemoteMCP) findByCodeLocked(code string) *remoteAuthRequest {
	want := normalizeUserCode(code)
	if want == "" {
		return nil
	}
	var found *remoteAuthRequest
	for _, req := range rm.pending {
		if req.Status == "pending" && subtle.ConstantTimeCompare([]byte(normalizeUserCode(req.Code)), []byte(want)) == 1 {
			if found != nil {
				return nil // ambiguous: approve nothing
			}
			found = req
		}
	}
	return found
}

// authorizationByCode is step one of the user's approval in Settings: they
// type the code their own browser shows and see who asks and where it
// returns, before anything is approved. A stranger's request is never
// offered to them unprompted.
func (rm *RemoteMCP) authorizationByCode(code string, approve bool) (remoteAuthRequest, bool) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.pruneAuthLocked()
	req := rm.findByCodeLocked(code)
	if req == nil {
		return remoteAuthRequest{}, false
	}
	if approve {
		req.Status = "approved"
	}
	return *req, true
}

func redirectHost(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return u.Host
	}
	return ""
}

// sameResource compares a requested resource with this server's, ignoring
// the scheme a TLS-terminating proxy may hide from us.
func sameResource(requested, ours string) bool {
	a, errA := url.Parse(requested)
	b, errB := url.Parse(ours)
	return errA == nil && errB == nil && strings.EqualFold(a.Host, b.Host) && strings.TrimRight(a.Path, "/") == b.Path
}

func pkceS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func validPKCEVerifier(v string) bool {
	if len(v) < 43 || len(v) > 128 {
		return false
	}
	for _, c := range v {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '.', c == '_', c == '~':
		default:
			return false
		}
	}
	return true
}

// handleToken exchanges an authorization code (with its PKCE verifier) or
// rotates a refresh token.
func (rm *RemoteMCP) handleToken(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, remoteMaxFormBody)
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "invalid form body")
		return
	}
	clientID := r.PostForm.Get("client_id")
	if id, _, ok := r.BasicAuth(); ok && clientID == "" {
		clientID = id
	}
	var spent string
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		code := r.PostForm.Get("code")
		rm.mu.Lock()
		rm.pruneAuthLocked()
		grant := rm.codes[hashRemoteToken(code)]
		// Single use: a code is spent by its first exchange, right or wrong.
		delete(rm.codes, hashRemoteToken(code))
		rm.mu.Unlock()
		verifier := r.PostForm.Get("code_verifier")
		if grant == nil || grant.ClientID != clientID || grant.RedirectURI != r.PostForm.Get("redirect_uri") ||
			!validPKCEVerifier(verifier) ||
			subtle.ConstantTimeCompare([]byte(pkceS256(verifier)), []byte(grant.CodeChallenge)) != 1 {
			oauthError(w, http.StatusBadRequest, "invalid_grant", "the code, redirect_uri or code_verifier does not match")
			return
		}
	case "refresh_token":
		spent = r.PostForm.Get("refresh_token")
		if spent == "" {
			oauthError(w, http.StatusBadRequest, "invalid_grant", "refresh token is not valid")
			return
		}
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "use authorization_code or refresh_token")
		return
	}
	access, refresh, err := rm.store.issueOAuthTokens(clientID, spent)
	switch {
	case errors.Is(err, errRemoteClientNotFound), errors.Is(err, errRemoteRefreshReplay), errors.Is(err, errRemoteStoreClosed):
		oauthError(w, http.StatusBadRequest, "invalid_grant", "this grant is not valid or the client is no longer connected")
		return
	case err != nil:
		oauthError(w, http.StatusInternalServerError, "server_error", "the tokens could not be saved; try again")
		return
	}
	writeOAuthJSON(w, http.StatusOK, map[string]any{
		"access_token":  access,
		"token_type":    "Bearer",
		"expires_in":    int(remoteAccessTTL.Seconds()),
		"refresh_token": refresh,
		"scope":         remoteMCPScope,
	})
}

// handleRevoke is RFC 7009: the answer is 200 whether or not the token was
// known.
func (rm *RemoteMCP) handleRevoke(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, remoteMaxFormBody)
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "invalid form body")
		return
	}
	if tok := r.PostForm.Get("token"); tok != "" {
		if err := rm.store.revokeToken(tok); err != nil {
			slog.Warn("remote mcp: token revocation not saved", "error", err)
		}
	}
	w.WriteHeader(http.StatusOK)
}

type remoteIdentityKey struct{}

// requireToken admits a live access or personal token while the global
// switch is on, and ties the request to the client so revoking it (or
// switching remote control off) cancels the call in flight.
func (rm *RemoteMCP) requireToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, tok, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		id, ok := remoteIdentity{}, false
		if strings.EqualFold(scheme, "Bearer") {
			id, ok = rm.store.verify(strings.TrimSpace(tok))
		}
		if !ok {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf("Bearer resource_metadata=%q, scope=%q",
				rm.baseURL(r)+"/.well-known/oauth-protected-resource/mcp", remoteMCPScope))
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		call := &remoteInflight{clientID: id.ClientID, cancel: cancel}
		rm.mu.Lock()
		rm.calls[call] = struct{}{}
		rm.mu.Unlock()
		defer func() {
			rm.mu.Lock()
			delete(rm.calls, call)
			rm.mu.Unlock()
		}()
		// A revocation that landed between verify and registration must
		// still win.
		if _, still := rm.store.verify(strings.TrimSpace(tok)); !still {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, remoteIdentityKey{}, id)))
	})
}

// cancelCalls cuts the in-flight calls of one client, or of all with "",
// and the webhook deliveries of every client that may no longer act.
func (rm *RemoteMCP) cancelCalls(clientID string) {
	if rm.watches != nil {
		defer rm.watches.cut(clientID)
	}
	rm.mu.Lock()
	var cancels []context.CancelFunc
	for c := range rm.calls {
		if clientID == "" || c.clientID == clientID {
			cancels = append(cancels, c.cancel)
		}
	}
	rm.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func (rm *RemoteMCP) mcpHandler() http.Handler {
	return sdkmcp.NewStreamableHTTPHandler(func(r *http.Request) *sdkmcp.Server {
		id, ok := r.Context().Value(remoteIdentityKey{}).(remoteIdentity)
		if !ok {
			return nil
		}
		return rm.buildServer(id, r.Context())
	}, &sdkmcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
		// The listener is loopback behind a TLS proxy, so requests carry the
		// public Host; the SDK's localhost check would refuse them all. DNS
		// rebinding gains nothing here: every request needs a bearer token a
		// browser page cannot attach.
		DisableLocalhostProtection: true,
	})
}
