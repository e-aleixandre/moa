package serve

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed frontend/src/components/LivePreview/inspector.js
var previewInspector []byte

const (
	previewAuthCookie = "moa_preview_auth"
	// previewTargetCookie names the browser's target ("<id>.<origin tag>").
	// It is not a credential: the auth cookie is. Because cookies ignore
	// ports, Moa's own API on the same host also receives it, which is how a
	// browser's next activation replaces its own target and nobody else's.
	previewTargetCookie = "moa_preview_target"
	previewMaxTargets   = 32
	previewTargetIdle   = 24 * time.Hour
)

// previewTarget is one browser's preview: the upstream it points at and the
// credentials that reach it. A target is immutable once published except for
// capability and lastUsed, which the proxy guards; replacing a target swaps
// in a new value under the same id and cancels the old one.
type previewTarget struct {
	id string
	// url is the upstream origin only. Whatever path the user typed lives in
	// initial: joining it to every proxied request turned /page.html into
	// /page.html/ for upstreams that serve files.
	url          *url.URL
	initial      previewInitial
	aliases      []string
	ips          []net.IP
	port         string
	parentOrigin string
	// publicURL is how the browser that created the target reaches the
	// listener: each device derives its own from its own host.
	publicURL string
	secure    bool
	owner     string
	// deviceID is set when a paired device created the target: the target
	// lives only while that device is paired (SEC-06).
	deviceID   string
	authSecret string
	ctx        context.Context
	cancel     context.CancelFunc

	// Guarded by PreviewProxy.mu.
	capability string
	lastUsed   time.Time
}

// previewInitial is the first page the iframe opens, taken from the URL the
// user typed and from nothing else (never from an upstream redirect or request).
type previewInitial struct {
	path, query, fragment string
}

type previewDialPlanKey struct{}
type previewDialPlan struct {
	ips  []net.IP
	port string
	ctx  context.Context // the target's lifetime
}

type previewTargetContextKey struct{}

// PreviewProxy serves every browser's preview from one listener. It owns one
// bounded transport; targets are validated and pinned at dial time.
type PreviewProxy struct {
	publicURL  string // default for targets that do not bring their own
	moaPort    int
	listenPort int
	transport  *http.Transport
	resolve    func(string) ([]net.IP, error)
	localIPs   func() ([]net.IP, error)
	dial       func(context.Context, string, string) (net.Conn, error)
	// deviceActive answers whether a paired device is still paired. Without it
	// a device's target is refused: failing closed is the point of SEC-06.
	deviceActive func(string) bool
	now          func() time.Time
	// closeCtx is cancelled by Close. Dials in flight watch it, so shutting the
	// proxy down cannot leave a connection being opened to an old target.
	closeCtx    context.Context
	closeCancel context.CancelFunc

	mu      sync.Mutex
	targets map[string]*previewTarget
	latest  *previewTarget
	closed  bool
}

func NewPreviewProxy(publicURL string, moaPort, listenPort int) *PreviewProxy {
	closeCtx, closeCancel := context.WithCancel(context.Background())
	p := &PreviewProxy{
		publicURL: strings.TrimRight(publicURL, "/"), moaPort: moaPort, listenPort: listenPort,
		resolve: net.LookupIP, localIPs: localInterfaceIPs, now: time.Now,
		targets:  make(map[string]*previewTarget),
		closeCtx: closeCtx, closeCancel: closeCancel,
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil // Never let environment proxy settings bypass the validated dial.
	tr.DisableCompression = true
	tr.MaxIdleConns = 32
	tr.MaxIdleConnsPerHost = 8
	tr.MaxConnsPerHost = 64
	tr.IdleConnTimeout = 30 * time.Second
	tr.TLSHandshakeTimeout = 10 * time.Second
	tr.ResponseHeaderTimeout = 30 * time.Second
	tr.ExpectContinueTimeout = time.Second
	p.dial = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	tr.DialContext = p.dialContext
	p.transport = tr
	return p
}

func newPreviewSecret() (string, error) {
	secretBytes := make([]byte, 32)
	if _, err := rand.Read(secretBytes); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(secretBytes), nil
}

func (p *PreviewProxy) PublicURL() string { return p.publicURL }

// previewTargetSpec is one activation request.
type previewTargetSpec struct {
	raw          string
	aliases      []string
	parentOrigin string
	publicURL    string
	owner        string
	deviceID     string
	// replace is the id of the browser's previous target. It is honoured only
	// when that target belongs to the same owner.
	replace string
}

// SetTarget points the most recent owner target at raw (tests and the single-
// browser path); browsers go through addTarget with their own identity.
func (p *PreviewProxy) SetTarget(raw string, aliases []string) error {
	return p.setTarget(raw, aliases, p.publicURL)
}

func (p *PreviewProxy) setTarget(raw string, aliases []string, parentOrigin string) error {
	replace := ""
	if t := p.latestTarget(); t != nil {
		replace = t.id
	}
	_, err := p.addTarget(previewTargetSpec{raw: raw, aliases: aliases, parentOrigin: parentOrigin, owner: "owner", replace: replace})
	return err
}

func (p *PreviewProxy) addTarget(spec previewTargetSpec) (*previewTarget, error) {
	u, err := url.Parse(spec.raw)
	if err != nil || u.Scheme == "" || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return nil, errors.New("target must be an absolute http(s) URL")
	}
	parent, err := normalizedOrigin(spec.parentOrigin)
	if err != nil {
		return nil, errors.New("parent origin must be an absolute URL")
	}
	publicURL := spec.publicURL
	if publicURL == "" {
		publicURL = p.publicURL
	}
	public, err := normalizedOrigin(publicURL)
	if err != nil {
		return nil, errors.New("the preview address must be an absolute http(s) URL")
	}
	ips, port, err := p.validateTarget(u)
	if err != nil {
		return nil, err
	}
	capability, err := newPreviewSecret()
	if err != nil {
		return nil, fmt.Errorf("preview capability: %w", err)
	}
	authSecret, err := newPreviewSecret()
	if err != nil {
		return nil, fmt.Errorf("preview authentication: %w", err)
	}
	id, err := newPreviewSecret()
	if err != nil {
		return nil, fmt.Errorf("preview target: %w", err)
	}
	id = id[:22]
	clean := make([]string, 0, len(spec.aliases))
	for _, a := range spec.aliases {
		x, e := url.Parse(a)
		if e == nil && (x.Scheme == "http" || x.Scheme == "https") && x.Host != "" && x.User == nil {
			clean = append(clean, x.Scheme+"://"+x.Host)
		}
	}
	owner := spec.owner
	if owner == "" {
		owner = "owner"
	}
	ctx, cancel := context.WithCancel(p.closeCtx)
	t := &previewTarget{
		url:     &url.URL{Scheme: u.Scheme, Host: u.Host},
		initial: previewInitial{path: sameOriginPath(u.EscapedPath()), query: u.RawQuery, fragment: u.EscapedFragment()},
		aliases: clean, ips: ips, port: port, parentOrigin: parent,
		publicURL: public, secure: strings.HasPrefix(public, "https:"),
		owner: owner, deviceID: spec.deviceID,
		capability: capability, authSecret: authSecret,
		ctx: ctx, cancel: cancel,
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		cancel()
		return nil, errors.New("the preview proxy is no longer running")
	}
	now := p.now()
	t.lastUsed = now
	var dropped []*previewTarget
	if old := p.targets[spec.replace]; old != nil && old.owner == owner && old.deviceID == spec.deviceID {
		id = old.id
		dropped = append(dropped, old)
	}
	t.id = id
	p.targets[id] = t
	p.latest = t
	for key, other := range p.targets {
		if other != t && now.Sub(other.lastUsed) > previewTargetIdle {
			dropped = append(dropped, other)
			delete(p.targets, key)
		}
	}
	for len(p.targets) > previewMaxTargets {
		var oldest *previewTarget
		for _, other := range p.targets {
			if other != t && (oldest == nil || other.lastUsed.Before(oldest.lastUsed)) {
				oldest = other
			}
		}
		dropped = append(dropped, oldest)
		delete(p.targets, oldest.id)
	}
	p.mu.Unlock()
	for _, old := range dropped {
		old.cancel()
	}
	return t, nil
}

// latestTarget is the most recently activated live target, if any.
func (p *PreviewProxy) latestTarget() *previewTarget {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.latest != nil && p.targets[p.latest.id] == p.latest {
		return p.latest
	}
	return nil
}

// targetFor is the target a browser is looking at: the one its cookie names
// when that belongs to the same owner, else the owner's most recent one.
func (p *PreviewProxy) targetFor(owner, cookieID string) *previewTarget {
	p.mu.Lock()
	defer p.mu.Unlock()
	if t := p.targets[cookieID]; t != nil && t.owner == owner {
		return t
	}
	var best *previewTarget
	for _, t := range p.targets {
		if t.owner == owner && (best == nil || t.lastUsed.After(best.lastUsed)) {
			best = t
		}
	}
	return best
}

func (p *PreviewProxy) targetCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.targets)
}

// dropDevice ends every target a device created: the device was revoked or
// expired. Cancelling a target severs its requests and WebSockets in flight.
func (p *PreviewProxy) dropDevice(deviceID string) {
	if deviceID == "" {
		return
	}
	p.mu.Lock()
	var dropped []*previewTarget
	for key, t := range p.targets {
		if t.deviceID == deviceID {
			dropped = append(dropped, t)
			delete(p.targets, key)
		}
	}
	p.mu.Unlock()
	for _, t := range dropped {
		t.cancel()
	}
}

func (p *PreviewProxy) removeTarget(t *previewTarget) {
	p.mu.Lock()
	if p.targets[t.id] == t {
		delete(p.targets, t.id)
	}
	p.mu.Unlock()
	t.cancel()
}

// PreviewURL is the most recent target's capability URL.
func (p *PreviewProxy) PreviewURL() string {
	t := p.latestTarget()
	if t == nil {
		return p.publicURL
	}
	return p.previewURLFor(t)
}

// previewURLFor is a one-hop capability URL. The listener exchanges it for
// HttpOnly cookies and redirects to a clean URL, so the app never receives it.
// Once the capability is spent it is the plain first-page URL.
func (p *PreviewProxy) previewURLFor(t *previewTarget) string {
	p.mu.Lock()
	capability := t.capability
	p.mu.Unlock()
	u, err := url.Parse(t.publicURL)
	if err != nil {
		return t.publicURL
	}
	u.Path, u.RawPath = "", ""
	if t.initial.path != "" {
		u.RawPath = t.initial.path
		u.Path, _ = url.PathUnescape(t.initial.path)
	}
	u.RawQuery = t.initial.query
	u.RawFragment = t.initial.fragment
	u.Fragment, _ = url.PathUnescape(t.initial.fragment)
	// A preview_token the user typed must never stand in for the capability.
	u.RawQuery = withoutPreviewToken(u.RawQuery)
	if capability == "" {
		return u.String()
	}
	if u.RawQuery != "" {
		u.RawQuery += "&"
	}
	u.RawQuery += "preview_token=" + url.QueryEscape(t.id+"."+capability)
	return u.String()
}

// Close makes the proxy permanently unusable: every target is cancelled, dials
// in flight are abandoned, and a dial that completes after this point is closed
// instead of handed back.
func (p *PreviewProxy) Close() {
	p.mu.Lock()
	p.closed = true
	targets := p.targets
	p.targets = make(map[string]*previewTarget)
	p.latest = nil
	p.mu.Unlock()
	for _, t := range targets {
		t.cancel()
	}
	p.closeCancel()
	p.transport.CloseIdleConnections()
}

// reachable reports whether the dev server accepts a TCP connection right now.
// It dials the addresses the proxy already resolved and pinned for this target
// (never a re-resolution), so a probe cannot be steered anywhere the proxy
// itself would not go. A stopped dev server refuses at once; the timeout only
// bounds a filtered port.
func (t *previewTarget) reachable(ctx context.Context, timeout time.Duration) bool {
	dialer := net.Dialer{Timeout: timeout}
	for _, ip := range t.ips {
		conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), t.port))
		if err == nil {
			_ = conn.Close()
			return true
		}
	}
	return false
}

// typedURL is the address as the user typed it: origin plus first page.
func (t *previewTarget) typedURL() string {
	u := *t.url
	u.RawPath = t.initial.path
	u.Path, _ = url.PathUnescape(t.initial.path)
	u.RawQuery = t.initial.query
	u.RawFragment = t.initial.fragment
	u.Fragment, _ = url.PathUnescape(t.initial.fragment)
	return u.String()
}

func (t *previewTarget) origin() string { return t.url.Scheme + "://" + t.url.Host }

// originTag identifies the upstream origin in the target cookie without
// naming it: the next activation compares it to decide whether the app
// changed, which survives a Moa restart because it lives in the browser.
func (t *previewTarget) originTag() string {
	sum := sha256.Sum256([]byte(t.origin()))
	return base64.RawURLEncoding.EncodeToString(sum[:9])
}

// public is the address the browser uses for this target.
func (p *PreviewProxy) public(t *previewTarget) string {
	if t.publicURL != "" {
		return t.publicURL
	}
	return p.publicURL
}

func normalizedOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("invalid origin")
	}
	return u.Scheme + "://" + u.Host, nil
}

func (p *PreviewProxy) validateTarget(u *url.URL) ([]net.IP, string, error) {
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return nil, "", errors.New("target has an invalid port")
	}
	port = strconv.Itoa(portNumber)
	if ip := net.ParseIP(u.Hostname()); ip != nil && strings.Contains(u.Hostname(), ":") && ip.To4() != nil {
		return nil, "", errors.New("IPv4-mapped IPv6 targets are not allowed")
	}
	ips, err := p.resolve(u.Hostname())
	if err != nil || len(ips) == 0 {
		if err != nil {
			return nil, "", err
		}
		return nil, "", errors.New("target did not resolve")
	}
	var ownIPs []net.IP
	if portNumber == p.moaPort || portNumber == p.listenPort {
		ownIPs, err = p.localIPs()
		if err != nil {
			return nil, "", fmt.Errorf("list local interfaces: %w", err)
		}
	}
	for _, ip := range ips {
		if !allowedPreviewIP(ip) {
			return nil, "", errors.New("target must resolve to loopback, private, or tailnet address")
		}
		if (portNumber == p.moaPort || portNumber == p.listenPort) && isLocalIP(ip, ownIPs) {
			return nil, "", errors.New("target may not point at moa or the preview proxy")
		}
	}
	return ips, port, nil
}

func allowedPreviewIP(ip net.IP) bool {
	if ip == nil || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return false
	}
	// The Tailscale metadata service is inside CGNAT but must never be proxied.
	if ip.Equal(net.ParseIP("100.100.100.200")) {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || (ip.To4() != nil && ip.To4()[0] == 100 && ip.To4()[1]&0xc0 == 0x40)
}

func localInterfaceIPs() ([]net.IP, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, addr := range addrs {
		if network, ok := addr.(*net.IPNet); ok && network.IP != nil {
			ips = append(ips, network.IP)
		}
	}
	return ips, nil
}

func isLocalIP(ip net.IP, localIPs []net.IP) bool {
	if ip.IsLoopback() || ip.IsUnspecified() {
		return true
	}
	for _, local := range localIPs {
		if ip.Equal(local) {
			return true
		}
	}
	return false
}

func (p *PreviewProxy) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /__moa/inspector.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(previewInspector)
	})
	mux.HandleFunc("/", p.serve)
	return blockServiceWorkerScripts(mux)
}

func blockServiceWorkerScripts(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Service-Worker"), "script") {
			http.Error(w, "Service Worker scripts are disabled in live previews.", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ProtectedHandler authenticates every document, asset, request and upgrade.
// The capability is issued only by the authenticated main API (including
// paired devices), so publishing this port does not expose an anonymous pivot.
func (p *PreviewProxy) ProtectedHandler(allowedHosts []string) http.Handler {
	return previewReferrerPolicy(hostMiddleware(allowedHosts, p.requireCapability(bodyTimeoutMiddleware(p.Handler()))))
}

func previewReferrerPolicy(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// previewTargetCookieValue reads the browser's target cookie: its id and the
// tag of the origin it last opened.
func previewTargetCookieValue(r *http.Request) (id, tag string) {
	c, err := r.Cookie(previewTargetCookie)
	if err != nil {
		return "", ""
	}
	id, tag, _ = strings.Cut(c.Value, ".")
	return id, tag
}

func (p *PreviewProxy) requireCapability(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookieID, previousTag := previewTargetCookieValue(r)
		if token := r.URL.Query().Get("preview_token"); token != "" {
			if t, ok := p.exchangeCapability(token); ok {
				if !p.deviceAllowed(t) {
					p.removeTarget(t)
					writePreviewProblem(w, http.StatusForbidden, previewRevokedProblem())
					return
				}
				http.SetCookie(w, &http.Cookie{Name: previewAuthCookie, Value: t.authSecret, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: t.secure})
				http.SetCookie(w, &http.Cookie{Name: previewTargetCookie, Value: t.id + "." + t.originTag(), Path: "/", MaxAge: 30 * 24 * 3600, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: t.secure})
				// Reopening the same app keeps its session and storage. Another
				// app must not inherit them: it would receive the first app's
				// cookies and read its localStorage on the same proxy origin.
				if previousTag != t.originTag() {
					clearPreviousApp(w, r, t.secure)
				}
				redirectWithoutPreviewToken(w, r)
				return
			}
		}
		t, status := p.authenticate(r, cookieID)
		switch status {
		case http.StatusOK:
			if r.URL.Query().Has("preview_token") {
				redirectWithoutPreviewToken(w, r)
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), previewTargetContextKey{}, t)))
		case http.StatusForbidden:
			writePreviewProblem(w, http.StatusForbidden, previewRevokedProblem())
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	})
}

// clearPreviousApp expires every cookie the browser sent that is not Moa's
// and asks it to drop storage and cache for the proxy origin. Cookies are
// left out of Clear-Site-Data on purpose: they are shared by every port of
// this host, Moa's own login included.
func clearPreviousApp(w http.ResponseWriter, r *http.Request, secure bool) {
	w.Header().Set("Clear-Site-Data", `"storage", "cache"`)
	seen := map[string]bool{}
	for _, c := range r.Cookies() {
		// Older Moa stored app cookies as moa_preview_<namespace>_<name>; they
		// are dead weight now and go with the rest.
		legacy := strings.HasPrefix(c.Name, "moa_preview_") && c.Name != previewAuthCookie && c.Name != previewTargetCookie
		if (reservedPreviewCookie(c.Name) && !legacy) || seen[c.Name] {
			continue
		}
		seen[c.Name] = true
		http.SetCookie(w, &http.Cookie{Name: c.Name, Value: "", Path: "/", MaxAge: -1, Secure: secure})
	}
}

// reservedPreviewCookie names Moa's own cookies. Cookies ignore ports, so the
// browser sends Moa's login to the preview port as well: none of these may
// reach the previewed app, and the app may not set them.
func reservedPreviewCookie(name string) bool {
	n := strings.ToLower(name)
	return strings.HasPrefix(n, "moa_") || strings.HasPrefix(n, "__host-moa_") || strings.HasPrefix(n, "__secure-moa_")
}

// sameOriginPath makes a path safe to put after our own origin: a leading run
// of slashes or backslashes would otherwise read as a scheme-relative URL
// (//host/x) and send the browser to another host. Empty stays empty.
func sameOriginPath(p string) string {
	if p == "" {
		return ""
	}
	return "/" + strings.TrimLeft(p, `/\`)
}

// withoutPreviewToken drops the capability from a raw query textually, so the
// rest of the query reaches the app exactly as typed.
func withoutPreviewToken(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	kept := make([]string, 0, 4)
	for _, part := range strings.Split(rawQuery, "&") {
		key, _, _ := strings.Cut(part, "=")
		if k, err := url.QueryUnescape(key); err == nil && k == "preview_token" {
			continue
		}
		kept = append(kept, part)
	}
	return strings.Join(kept, "&")
}

// redirectWithoutPreviewToken always answers with a root-relative path and
// query, never a URL the client could read as another host.
func redirectWithoutPreviewToken(w http.ResponseWriter, r *http.Request) {
	target := sameOriginPath(r.URL.EscapedPath())
	if target == "" {
		target = "/"
	}
	if q := withoutPreviewToken(r.URL.RawQuery); q != "" {
		target += "?" + q
	}
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusFound)
}

// authenticate finds the target the auth cookie opens: the one the target
// cookie names, or — for a browser that has only the auth cookie — any target
// whose secret it matches.
func (p *PreviewProxy) authenticate(r *http.Request, cookieID string) (*previewTarget, int) {
	c, err := r.Cookie(previewAuthCookie)
	if err != nil || c.Value == "" {
		return nil, http.StatusUnauthorized
	}
	p.mu.Lock()
	var found *previewTarget
	if t := p.targets[cookieID]; t != nil && subtle.ConstantTimeCompare([]byte(c.Value), []byte(t.authSecret)) == 1 {
		found = t
	} else {
		for _, t := range p.targets {
			if subtle.ConstantTimeCompare([]byte(c.Value), []byte(t.authSecret)) == 1 {
				found = t
				break
			}
		}
	}
	if found != nil {
		found.lastUsed = p.now()
	}
	p.mu.Unlock()
	if found == nil {
		return nil, http.StatusUnauthorized
	}
	if !p.deviceAllowed(found) {
		p.removeTarget(found)
		return nil, http.StatusForbidden
	}
	return found, http.StatusOK
}

func (p *PreviewProxy) deviceAllowed(t *previewTarget) bool {
	if t.deviceID == "" {
		return true
	}
	return p.deviceActive != nil && p.deviceActive(t.deviceID)
}

// exchangeCapability spends a one-hop "<id>.<capability>" token.
func (p *PreviewProxy) exchangeCapability(token string) (*previewTarget, bool) {
	id, capability, ok := strings.Cut(token, ".")
	if !ok || capability == "" {
		return nil, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	t := p.targets[id]
	if t == nil || t.capability == "" || subtle.ConstantTimeCompare([]byte(capability), []byte(t.capability)) != 1 {
		return nil, false
	}
	t.capability = ""
	t.lastUsed = p.now()
	return t, true
}

func (p *PreviewProxy) serve(w http.ResponseWriter, r *http.Request) {
	target, _ := r.Context().Value(previewTargetContextKey{}).(*previewTarget)
	if target == nil {
		// Only the unauthenticated Handler (tests, embedding) gets here; the
		// protected handler always names the browser's own target.
		target = p.latestTarget()
	}
	if target == nil {
		writePreviewProblem(w, http.StatusBadGateway, previewProblem{
			Title:  "No preview is open",
			Detail: "Open Live Preview in moa and enter your app's address.",
		})
		return
	}
	// The request lives no longer than its target: replacing the target, a
	// revoked device or shutdown cancels it, WebSocket upgrades included.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(target.ctx, cancel)()
	r = r.WithContext(ctx)

	public := p.public(target)
	proxy := &httputil.ReverseProxy{Transport: p.transport, FlushInterval: -1}
	proxy.Rewrite = func(pr *httputil.ProxyRequest) {
		pr.SetURL(target.url)
		pr.Out = pr.Out.WithContext(context.WithValue(pr.Out.Context(), previewDialPlanKey{}, previewDialPlan{ips: target.ips, port: target.port, ctx: target.ctx}))
		// Dev servers check Host (Vite's allowedHosts, Next's origin checks):
		// they see the address the user typed, as if opened directly.
		pr.Out.Host = target.url.Host
		// Bodies are rewritten, so they must arrive uncompressed.
		pr.Out.Header.Del("Accept-Encoding")
		if moaAuthorization(pr.Out.Header.Get("Authorization")) {
			pr.Out.Header.Del("Authorization")
		}
		filterRequestCookies(pr.Out)
		if strings.HasPrefix(public, "https:") {
			pr.Out.Header.Set("X-Forwarded-Proto", "https")
		} else {
			pr.Out.Header.Set("X-Forwarded-Proto", "http")
		}
		pr.Out.Header.Set("X-Forwarded-Host", r.Host)
		// Dev servers refuse foreign origins (Vite/Next HMR sockets, CSRF
		// checks on POST in SvelteKit, Astro, Django). A request made by the
		// previewed page itself comes from the proxy's origin: present the
		// app's own. Any other origin passes unchanged so the app can still
		// refuse it — rewriting it would let another site on this host open
		// the HMR socket (CVE-2025-24010).
		if origin := pr.In.Header.Get("Origin"); origin != "" && strings.EqualFold(origin, public) {
			pr.Out.Header.Set("Origin", target.origin())
		}
	}
	proxy.ModifyResponse = func(resp *http.Response) error {
		return p.rewriteResponse(resp, target)
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		if r.Context().Err() != nil && target.ctx.Err() == nil {
			return // the browser went away; nobody is left to read a page
		}
		problem, status := previewUpstreamProblem(err, target)
		writePreviewProblem(w, status, problem)
	}
	proxy.ServeHTTP(w, r)
}

// moaAuthorization reports Moa's own device or voice credential. The native
// app may attach it to every request to this host; it must not reach the
// previewed app. Any other Authorization header is the app's own and passes.
func moaAuthorization(header string) bool {
	if _, ok := parseDeviceAuthorization(header); ok {
		return true
	}
	_, ok := parseVoiceAuthorization(header)
	return ok
}

func (p *PreviewProxy) dialContext(ctx context.Context, network, _ string) (net.Conn, error) {
	plan, ok := ctx.Value(previewDialPlanKey{}).(previewDialPlan)
	if !ok || len(plan.ips) == 0 {
		return nil, errors.New("preview target was not validated")
	}
	// A dial must not outlive its target or the proxy: a connection opened
	// after the target was replaced or shut down is closed, not handed back.
	dialCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(p.closeCtx, cancel)()
	if plan.ctx != nil {
		defer context.AfterFunc(plan.ctx, cancel)()
	}
	var last error
	for _, ip := range plan.ips {
		conn, err := p.dial(dialCtx, network, net.JoinHostPort(ip.String(), plan.port))
		if err == nil {
			if dialCtx.Err() != nil || p.closeCtx.Err() != nil || (plan.ctx != nil && plan.ctx.Err() != nil) {
				_ = conn.Close()
				return nil, errors.New("the preview target changed or was turned off while connecting")
			}
			return conn, nil
		}
		last = err
	}
	return nil, last
}

func filterRequestCookies(r *http.Request) {
	var keep []string
	for _, c := range r.Cookies() {
		if !reservedPreviewCookie(c.Name) {
			keep = append(keep, c.Name+"="+c.Value)
		}
	}
	r.Header.Del("Cookie")
	if len(keep) > 0 {
		r.Header.Set("Cookie", strings.Join(keep, "; "))
	}
}

func (p *PreviewProxy) rewriteResponse(resp *http.Response, target *previewTarget) error {
	resp.Header.Del("X-Frame-Options")
	resp.Header.Del("Content-Security-Policy")
	resp.Header.Del("Content-Security-Policy-Report-Only")
	if target.parentOrigin != "" {
		resp.Header.Set("Content-Security-Policy", "frame-ancestors "+target.parentOrigin)
	}
	if location := resp.Header.Get("Location"); location != "" {
		if err := p.validateRedirect(location, target); err != nil {
			return err
		}
	}
	for _, h := range []string{"Location", "Refresh", "Link"} {
		rewriteHeaderValues(resp.Header, h, func(v string) string { return p.rewrite(v, target) })
	}
	filterResponseCookies(resp.Header, target.secure || strings.HasPrefix(p.public(target), "https:"))
	if resp.Body == nil || resp.Header.Get("Content-Encoding") != "" || resp.Request.Method == http.MethodHead || resp.StatusCode == http.StatusSwitchingProtocols || resp.StatusCode == http.StatusPartialContent || resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotModified {
		return nil
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	textual := strings.HasPrefix(ct, "text/html") || strings.HasPrefix(ct, "text/css") || strings.Contains(ct, "javascript") || strings.HasPrefix(ct, "application/json")
	if !textual {
		return nil
	}

	// Everything streams: origins are replaced with a lookahead of one origin,
	// and HTML gets the inspector as soon as its <head> goes by, holding back
	// at most an unfinished tag. A streamed SSR page or a slow first chunk is
	// forwarded as it arrives instead of waiting for a prefix to fill.
	body := io.Reader(resp.Body)
	if strings.HasPrefix(ct, "text/html") {
		body = newHTMLInjectReader(body, target.parentOrigin)
	}
	resp.Body = &readerReadCloser{Reader: p.rewriteReader(body, target), Closer: resp.Body}
	resp.ContentLength = -1
	for _, h := range []string{"Content-Length", "ETag", "Content-MD5", "Digest", "Content-Range", "Accept-Ranges"} {
		resp.Header.Del(h)
	}
	return nil
}

type readerReadCloser struct {
	io.Reader
	io.Closer
}

// originReplaceReader applies one replaceOrigin pass without retaining the
// response. It holds only a read-sized output and an origin-sized suffix when
// a match or its continuation byte straddles two reads.
type originReplaceReader struct {
	r           io.Reader
	origin      []byte
	replacement []byte
	input       []byte
	output      []byte
	terminalErr error
	scratch     [4096]byte
}

func (r *originReplaceReader) Read(dst []byte) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}
	for {
		if len(r.output) > 0 {
			n := copy(dst, r.output)
			r.output = r.output[n:]
			return n, nil
		}
		if r.terminalErr != nil && len(r.input) == 0 {
			return 0, r.terminalErr
		}
		if r.terminalErr == nil {
			n, err := r.r.Read(r.scratch[:])
			if n > 0 {
				r.input = append(r.input, r.scratch[:n]...)
			}
			if err != nil {
				r.terminalErr = err
			}
			if n == 0 && err == nil {
				return 0, nil
			}
		}
		r.process(r.terminalErr != nil)
	}
}

func (r *originReplaceReader) process(final bool) {
	out := make([]byte, 0, len(r.input))
	i := 0
	for i < len(r.input) {
		remaining := r.input[i:]
		if len(remaining) < len(r.origin) {
			if !final && bytes.HasPrefix(r.origin, remaining) {
				break
			}
			out = append(out, remaining[0])
			i++
			continue
		}
		if bytes.HasPrefix(remaining, r.origin) {
			if len(remaining) == len(r.origin) && !final {
				break
			}
			end := len(r.origin)
			if len(remaining) == end || !isOriginContinuation(remaining[end]) {
				out = append(out, r.replacement...)
				i += end
				continue
			}
		}
		out = append(out, remaining[0])
		i++
	}
	r.input = r.input[i:]
	r.output = out
}

func rewriteHeaderValues(h http.Header, name string, rewrite func(string) string) {
	values := h.Values(name)
	if len(values) == 0 {
		return
	}
	h.Del(name)
	for _, v := range values {
		h.Add(name, rewrite(v))
	}
}

// previewRedirectError is an upstream redirect to an origin the target does
// not cover. It is refused rather than followed through the proxy.
type previewRedirectError struct{ origin string }

func (e *previewRedirectError) Error() string { return "preview redirect left the validated target" }

func (p *PreviewProxy) validateRedirect(location string, target *previewTarget) error {
	u, err := url.Parse(location)
	if err != nil || !u.IsAbs() {
		return nil
	}
	origin := u.Scheme + "://" + u.Host
	if origin == target.origin() {
		return nil
	}
	for _, alias := range target.aliases {
		if origin == alias {
			return nil
		}
	}
	return &previewRedirectError{origin: origin}
}

type originRewrite struct{ from, to string }

// rewriteRules maps every spelling of the upstream origin — including the
// ws:// and wss:// ones HMR clients embed — to the browser's proxy address.
func (p *PreviewProxy) rewriteRules(target *previewTarget) []originRewrite {
	public := p.public(target)
	origins := []string{target.origin()}
	if target.url.Port() != "" {
		origins = append(origins, "http://localhost:"+target.url.Port(), "http://127.0.0.1:"+target.url.Port(), "http://[::1]:"+target.url.Port())
	}
	origins = append(origins, target.aliases...)
	rules := make([]originRewrite, 0, 2*len(origins))
	seen := map[string]bool{}
	for _, o := range origins {
		for _, rule := range []originRewrite{{o, public}, {websocketOrigin(o), websocketOrigin(public)}} {
			if !seen[rule.from] {
				seen[rule.from] = true
				rules = append(rules, rule)
			}
		}
	}
	return rules
}

func websocketOrigin(origin string) string {
	if rest, ok := strings.CutPrefix(origin, "https://"); ok {
		return "wss://" + rest
	}
	if rest, ok := strings.CutPrefix(origin, "http://"); ok {
		return "ws://" + rest
	}
	return origin
}

func (p *PreviewProxy) rewrite(s string, target *previewTarget) string {
	for _, rule := range p.rewriteRules(target) {
		s = replaceOrigin(s, rule.from, rule.to)
	}
	return s
}

func (p *PreviewProxy) rewriteReader(r io.Reader, target *previewTarget) io.Reader {
	for _, rule := range p.rewriteRules(target) {
		r = &originReplaceReader{r: r, origin: []byte(rule.from), replacement: []byte(rule.to)}
	}
	return r
}

func replaceOrigin(s, origin, replacement string) string {
	var b strings.Builder
	for from := 0; ; {
		i := strings.Index(s[from:], origin)
		if i < 0 {
			b.WriteString(s[from:])
			return b.String()
		}
		i += from
		end := i + len(origin)
		if end < len(s) && isOriginContinuation(s[end]) {
			b.WriteString(s[from:end])
			from = end
			continue
		}
		b.WriteString(s[from:i])
		b.WriteString(replacement)
		from = end
	}
}

func isOriginContinuation(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_'
}

// filterResponseCookies passes the app's cookies under their own names, so
// document.cookie and CSRF double-submit see exactly what the app set. Only
// Moa's reserved names are dropped, and Domain goes because the proxy host is
// not the app's. Every cookie is pinned to Path=/: the browser never says
// which path a cookie has, so only a cookie at / can be expired when the
// preview switches to another app (clearPreviousApp). Cookies a page writes
// itself through document.cookie with a narrower path escape this; the
// Clear-Site-Data storage wipe does not cover cookies either.
func filterResponseCookies(h http.Header, secure bool) {
	out := []string{}
	for _, v := range h.Values("Set-Cookie") {
		parts := strings.Split(v, ";")
		name, _, ok := strings.Cut(strings.TrimSpace(parts[0]), "=")
		if !ok || reservedPreviewCookie(strings.TrimSpace(name)) {
			continue
		}
		kept := []string{strings.TrimSpace(parts[0])}
		for _, part := range parts[1:] {
			t := strings.TrimSpace(part)
			lower := strings.ToLower(t)
			if t == "" || strings.HasPrefix(lower, "domain=") || strings.HasPrefix(lower, "path=") {
				continue
			}
			kept = append(kept, t)
		}
		kept = append(kept, "Path=/")
		if secure && !containsAttr(kept, "secure") {
			kept = append(kept, "Secure")
		}
		out = append(out, strings.Join(kept, "; "))
	}
	h.Del("Set-Cookie")
	for _, v := range out {
		h.Add("Set-Cookie", v)
	}
}

func containsAttr(parts []string, want string) bool {
	for _, p := range parts {
		if strings.EqualFold(p, want) {
			return true
		}
	}
	return false
}
