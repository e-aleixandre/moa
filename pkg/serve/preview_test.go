package serve

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newPreviewFor(t *testing.T, upstream string) *PreviewProxy {
	t.Helper()
	p := NewPreviewProxy("https://node.ts.net:7492", 7392, 7492)
	if err := p.SetTarget(upstream, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func TestPreviewRewritesInjectsAndPassesAppCookies(t *testing.T) {
	var upURL string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The app's own Authorization reaches it; Moa's credentials never do.
		if got := r.Header.Get("Authorization"); got != "Bearer app-token" {
			t.Errorf("Authorization upstream = %q", got)
		}
		if got := r.Header.Get("Cookie"); got != "app=y; csrftoken=t" {
			t.Errorf("cookies upstream = %q", got)
		}
		if r.Host != strings.TrimPrefix(upURL, "http://") {
			t.Errorf("Host upstream = %q, want the typed address", r.Host)
		}
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Location", upURL+"/login")
		w.Header().Add("Set-Cookie", "app=x; Domain=tailnet.ts.net; SameSite=Lax")
		w.Header().Add("Set-Cookie", "moa_auth=nope")
		w.Header().Add("Set-Cookie", "__Host-moa_device=nope; Path=/; Secure")
		w.Header().Set("X-Frame-Options", "DENY")
		_, _ = io.WriteString(w, `<head></head><meta http-equiv="Content-Security-Policy" content="default-src 'none'"><a href="`+upURL+`/a">x</a>`)
	}))
	defer up.Close()
	upURL = up.URL
	p := newPreviewFor(t, up.URL)
	r := httptest.NewRequest("GET", "http://node.ts.net:7492/", nil)
	r.Header.Set("Authorization", "Bearer app-token")
	r.Header.Set("Cookie", "app=y; moa_auth=x; __Host-moa_device=d; moa_preview_auth=s; moa_preview_target=i.t; csrftoken=t")
	w := httptest.NewRecorder()
	p.Handler().ServeHTTP(w, r)
	if got := w.Header().Get("Location"); got != "https://node.ts.net:7492/login" {
		t.Fatalf("Location=%q", got)
	}
	if w.Header().Get("X-Frame-Options") != "" {
		t.Fatal("frame options survived")
	}
	cookies := strings.Join(w.Header().Values("Set-Cookie"), ";")
	if !strings.HasPrefix(cookies, "app=x") || !strings.Contains(cookies, "SameSite=Lax") || !strings.Contains(cookies, "Secure") || strings.Contains(cookies, "Domain=") || strings.Contains(cookies, "moa_") {
		t.Fatalf("cookies=%s", cookies)
	}
	body := w.Body.String()
	if !strings.Contains(body, "/__moa/inspector.js") || !strings.Contains(body, "https://node.ts.net:7492/a") {
		t.Fatalf("body %q", body)
	}
	if strings.Contains(strings.ToLower(body), "content-security-policy") {
		t.Fatalf("meta CSP survived: %q", body)
	}

	// Moa's own device credential (the native app attaches it) is stripped.
	device := httptest.NewRequest("GET", "http://node.ts.net:7492/", nil)
	device.Header.Set("Authorization", deviceAuthorizationScheme+" id.secret")
	var leaked string
	up.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked = r.Header.Get("Authorization") })
	p.Handler().ServeHTTP(httptest.NewRecorder(), device)
	if leaked != "" {
		t.Fatalf("Moa device credential reached the app: %q", leaked)
	}
}

// openPreview drives the browser side of an activation: exchange the
// capability on the protected handler and keep the cookies a browser would.
type previewBrowser struct {
	t   *testing.T
	jar map[string]*http.Cookie
}

func newPreviewBrowser(t *testing.T) *previewBrowser {
	return &previewBrowser{t: t, jar: map[string]*http.Cookie{}}
}

func (b *previewBrowser) do(h http.Handler, rawURL string) *httptest.ResponseRecorder {
	b.t.Helper()
	req := httptest.NewRequest("GET", rawURL, nil)
	req.Host = "node.ts.net:7492"
	for _, c := range b.jar {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	for _, c := range w.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(b.jar, c.Name)
			continue
		}
		b.jar[c.Name] = c
	}
	return w
}

// Reopening the same app keeps its login; switching to another app must not
// hand it the first app's cookies or storage.
func TestPreviewCookiesSurviveTheSameOriginAndAreClearedForAnother(t *testing.T) {
	var receivedByA, receivedByB []string
	upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedByA = append(receivedByA, r.Header.Get("Cookie"))
		w.Header().Add("Set-Cookie", "session=app-a; Path=/; HttpOnly")
	}))
	defer upstreamA.Close()
	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedByB = append(receivedByB, r.Header.Get("Cookie"))
	}))
	defer upstreamB.Close()

	p := NewPreviewProxy("https://node.ts.net:7492", 7392, 7492)
	t.Cleanup(p.Close)
	h := p.ProtectedHandler([]string{"node.ts.net"})
	browser := newPreviewBrowser(t)
	open := func(upstream string) *httptest.ResponseRecorder {
		if err := p.SetTarget(upstream, nil); err != nil {
			t.Fatal(err)
		}
		grant := browser.do(h, p.PreviewURL())
		if grant.Code != http.StatusFound {
			t.Fatalf("exchange = %d", grant.Code)
		}
		if w := browser.do(h, "https://node.ts.net:7492/"); w.Code != http.StatusOK {
			t.Fatalf("page = %d %s", w.Code, w.Body)
		}
		return grant
	}

	first := open(upstreamA.URL)
	if first.Header().Get("Clear-Site-Data") == "" {
		t.Fatal("a first activation did not clear whatever the origin held before")
	}
	if browser.jar["session"] == nil {
		t.Fatal("app A's cookie did not reach the browser under its own name")
	}

	again := open(upstreamA.URL)
	if again.Header().Get("Clear-Site-Data") != "" {
		t.Fatal("reopening the same app cleared its storage")
	}
	if browser.jar["session"] == nil || receivedByA[len(receivedByA)-1] != "session=app-a" {
		t.Fatalf("reopening the same app lost its session: jar=%v received=%q", browser.jar, receivedByA)
	}

	other := open(upstreamB.URL)
	if got := other.Header().Get("Clear-Site-Data"); got != `"storage", "cache"` {
		t.Fatalf("switching apps: Clear-Site-Data = %q", got)
	}
	expired := false
	for _, c := range other.Result().Cookies() {
		if c.Name == "session" && c.MaxAge < 0 {
			expired = true
		}
	}
	if !expired {
		t.Fatalf("switching apps did not expire app A's cookie: %v", other.Header().Values("Set-Cookie"))
	}
	for _, got := range receivedByB {
		if strings.Contains(got, "session=") {
			t.Fatalf("app B received app A's cookie: %q", got)
		}
	}
}

func TestPreviewBlocksServiceWorkerRegistration(t *testing.T) {
	var reached atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Store(true)
	}))
	defer upstream.Close()
	proxy := newPreviewFor(t, upstream.URL)
	for _, path := range []string{"/sw.js", "/__moa/inspector.js"} {
		request := httptest.NewRequest(http.MethodGet, "https://preview.test"+path, nil)
		request.Header.Set("Service-Worker", "script")
		response := httptest.NewRecorder()
		proxy.Handler().ServeHTTP(response, request)
		if response.Code != http.StatusForbidden {
			t.Fatalf("service worker script request to %s = %d, want %d", path, response.Code, http.StatusForbidden)
		}
	}
	if reached.Load() {
		t.Fatal("service worker script request reached the upstream app")
	}
}

func TestPreviewCompressionAndInjectionIdempotence(t *testing.T) {
	var upURL string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/zip" {
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Encoding", "gzip")
			z := gzip.NewWriter(w)
			_, _ = z.Write([]byte("<head>" + upURL))
			_ = z.Close()
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<head><script src="/__moa/inspector.js"></script>`)
	}))
	defer up.Close()
	upURL = up.URL
	p := newPreviewFor(t, up.URL)
	for _, path := range []string{"/", "/zip"} {
		w := httptest.NewRecorder()
		p.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://x"+path, nil))
		if path == "/" && strings.Count(w.Body.String(), "/__moa/inspector.js") != 1 {
			t.Fatalf("not idempotent: %q", w.Body.String())
		}
		if path == "/zip" {
			if got := w.Header().Get("Content-Encoding"); got != "gzip" {
				t.Fatalf("encoding=%q", got)
			}
			z, err := gzip.NewReader(bytes.NewReader(w.Body.Bytes()))
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(z)
			_ = z.Close()
			if err != nil {
				t.Fatal(err)
			}
			if string(body) != "<head>"+upURL {
				t.Fatalf("gzip body changed: %q", body)
			}
		}
	}
}

func TestPreviewLargeHTMLStreamsWithInspectorAndRewritesTail(t *testing.T) {
	const largeSize = 9 << 20
	var upURL string
	body := []byte("<!doctype html><html><head></head><body>")
	body = append(body, bytes.Repeat([]byte("x"), largeSize-len(body))...)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("ETag", `"upstream"`)
		_, _ = w.Write(append(append([]byte(nil), body...), []byte(upURL+"/late</body></html>")...))
	}))
	defer up.Close()
	upURL = up.URL
	p := newPreviewFor(t, up.URL)
	w := httptest.NewRecorder()
	p.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://x/", nil))
	got := w.Body.String()
	if strings.Count(got, "/__moa/inspector.js") != 1 {
		t.Fatalf("large HTML inspector count = %d", strings.Count(got, "/__moa/inspector.js"))
	}
	if strings.Contains(got, upURL+"/late") || !strings.Contains(got, p.publicURL+"/late") {
		t.Fatal("origin near the end of large HTML was not rewritten")
	}
	if strings.Count(got, strings.Repeat("x", 1024)) != (largeSize-len("<!doctype html><html><head></head><body>"))/1024 {
		t.Fatal("large HTML payload was truncated")
	}
	if w.Header().Get("ETag") != "" || w.Header().Get("Content-Length") != "" {
		t.Fatalf("stale entity headers survived: %v", w.Header())
	}
}

func TestPreviewStreamingRewriteHandlesReadBoundaries(t *testing.T) {
	p := NewPreviewProxy("https://preview.test", 1, 2)
	t.Cleanup(p.Close)
	targetURL, _ := url.Parse("http://localhost:4323")
	target := &previewTarget{url: targetURL}
	input := "a http://localhost:4323/ok http://localhost:4323.example/no http://localhost:4323"
	reader := p.rewriteReader(&oneByteReader{r: strings.NewReader(input)}, target)
	got, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	want := p.rewrite(input, target)
	if string(got) != want {
		t.Fatalf("streamed rewrite = %q, want %q", got, want)
	}
}

type oneByteReader struct{ r io.Reader }

func (r *oneByteReader) Read(p []byte) (int, error) { return r.r.Read(p[:1]) }

func TestPreviewStreamsOtherTextualBodiesWithoutInjection(t *testing.T) {
	for _, contentType := range []string{"text/css", "application/javascript", "application/json"} {
		t.Run(contentType, func(t *testing.T) {
			p := NewPreviewProxy("https://preview.test", 1, 2)
			t.Cleanup(p.Close)
			targetURL, _ := url.Parse("http://localhost:4323")
			target := &previewTarget{url: targetURL}
			source := &closeTrackingBody{Reader: strings.NewReader(`{"url":"http://localhost:4323/late"}`)}
			resp := &http.Response{
				StatusCode:    http.StatusOK,
				Header:        http.Header{"Content-Type": []string{contentType}, "Content-Length": []string{"42"}, "ETag": []string{`"old"`}},
				Body:          source,
				ContentLength: 42,
				Request:       &http.Request{Method: http.MethodGet},
			}
			if err := p.rewriteResponse(resp, target); err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if err := resp.Body.Close(); err != nil {
				t.Fatal(err)
			}
			if string(got) != `{"url":"https://preview.test/late"}` || strings.Contains(string(got), "inspector.js") {
				t.Fatalf("body = %q", got)
			}
			if !source.closed || resp.ContentLength != -1 || resp.Header.Get("Content-Length") != "" || resp.Header.Get("ETag") != "" {
				t.Fatalf("stream metadata/close mismatch: closed=%v length=%d headers=%v", source.closed, resp.ContentLength, resp.Header)
			}
		})
	}
}

type closeTrackingBody struct {
	io.Reader
	closed bool
}

func (b *closeTrackingBody) Close() error {
	b.closed = true
	return nil
}

func TestPreviewAllowlistPinsDNSAndBlocksBypasses(t *testing.T) {
	p := NewPreviewProxy("https://p", 7392, 7492)
	p.resolve = func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("127.0.0.1")}, nil
	}
	for _, raw := range []string{"http://127.0.0.1:5173", "http://[::1]:5173"} {
		if err := p.SetTarget(raw, nil); err != nil {
			t.Errorf("%s: %v", raw, err)
		}
	}
	for _, raw := range []string{"http://127.0.0.1.nip.io:7392", "http://localhost.:7492", "http://127.0.0.1:07492", "http://[::ffff:127.0.0.1]:7392"} {
		if err := p.SetTarget(raw, nil); err == nil {
			t.Errorf("accepted loopback bypass %s", raw)
		}
	}
	for _, raw := range []string{"http://0.0.0.0:5173", "http://169.254.169.254", "http://[::ffff:127.0.0.1]:5173"} {
		if err := p.SetTarget(raw, nil); err == nil {
			t.Errorf("accepted forbidden IP %s", raw)
		}
	}
	// The dial plan contains the validated address. Changing resolution later
	// cannot redirect an already configured target to another host.
	var reached atomic.Bool
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached.Store(true) }))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	port, _ := strconv.Atoi(u.Port())
	p = NewPreviewProxy("https://p", 1, 2)
	p.resolve = func(string) ([]net.IP, error) { return []net.IP{net.ParseIP("127.0.0.1")}, nil }
	if err := p.SetTarget("http://rebind.test:"+strconv.Itoa(port), nil); err != nil {
		t.Fatal(err)
	}
	p.resolve = func(string) ([]net.IP, error) { return []net.IP{net.ParseIP("169.254.169.254")}, nil }
	w := httptest.NewRecorder()
	p.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://x/", nil))
	if !reached.Load() || w.Code != http.StatusOK {
		t.Fatalf("pinned target was not reached: code=%d", w.Code)
	}
	p.Close()
}

func TestPreviewRejectsLocalInterfaceOnMoaPort(t *testing.T) {
	p := NewPreviewProxy("https://preview.test", 7392, 7492)
	p.resolve = func(string) ([]net.IP, error) { return []net.IP{net.ParseIP("10.10.10.4")}, nil }
	p.localIPs = func() ([]net.IP, error) { return []net.IP{net.ParseIP("10.10.10.4")}, nil }
	if err := p.SetTarget("http://10.10.10.4:7392", nil); err == nil {
		t.Fatal("accepted an address assigned to this machine on moa's port")
	}
}

func TestPreviewRejectsRedirectOutsideValidatedTarget(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://169.254.169.254/latest")
		w.WriteHeader(http.StatusFound)
	}))
	defer up.Close()
	p := newPreviewFor(t, up.URL)
	w := httptest.NewRecorder()
	p.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://x/", nil))
	if w.Code != http.StatusBadGateway {
		t.Fatalf("redirect escaped target: %d", w.Code)
	}
	if body := w.Body.String(); !strings.Contains(body, "redirected outside the preview") || !strings.Contains(body, "169.254.169.254") {
		t.Fatalf("redirect page does not explain itself: %q", body)
	}
}

func TestPreviewProtectedHandlerRequiresCapability(t *testing.T) {
	p := NewPreviewProxy("https://preview.test", 1, 2)
	t.Cleanup(p.Close)
	if err := p.SetTarget("http://127.0.0.1:5173", nil); err != nil {
		t.Fatal(err)
	}
	protected := p.ProtectedHandler([]string{"preview.test"})
	denied := httptest.NewRecorder()
	protected.ServeHTTP(denied, httptest.NewRequest("GET", "https://preview.test/", nil))
	if denied.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d", denied.Code)
	}
	capabilityURL := p.PreviewURL()
	grant := httptest.NewRecorder()
	req := httptest.NewRequest("GET", capabilityURL, nil)
	req.Host = "preview.test"
	protected.ServeHTTP(grant, req)
	grantCookie := findCookie(grant.Result().Cookies(), previewAuthCookie)
	if grant.Code != http.StatusFound || grantCookie == nil || strings.Contains(grant.Header().Get("Location"), "preview_token") || grant.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("capability exchange failed: %d %q", grant.Code, grant.Header().Get("Location"))
	}
	replay := httptest.NewRecorder()
	req = httptest.NewRequest("GET", capabilityURL, nil)
	req.Host = "preview.test"
	protected.ServeHTTP(replay, req)
	if replay.Code != http.StatusUnauthorized {
		t.Fatalf("replayed capability = %d", replay.Code)
	}
	allowed := httptest.NewRecorder()
	req = httptest.NewRequest("GET", "https://preview.test/", nil)
	req.Host = "preview.test"
	req.AddCookie(grantCookie)
	protected.ServeHTTP(allowed, req)
	if allowed.Code == http.StatusUnauthorized {
		t.Fatal("capability cookie rejected")
	}
	clean := httptest.NewRecorder()
	req = httptest.NewRequest("GET", capabilityURL, nil)
	req.Host = "preview.test"
	req.AddCookie(grantCookie)
	protected.ServeHTTP(clean, req)
	if clean.Code != http.StatusFound || strings.Contains(clean.Header().Get("Location"), "preview_token") {
		t.Fatalf("authenticated bootstrap URL was not cleaned: %d %q", clean.Code, clean.Header().Get("Location"))
	}
}

func TestPreviewRotatesCapabilityWhenTargetChanges(t *testing.T) {
	p := NewPreviewProxy("https://preview.test", 7392, 7492)
	t.Cleanup(p.Close)
	if err := p.SetTarget("http://127.0.0.1:5173", nil); err != nil {
		t.Fatal(err)
	}
	oldURL := p.PreviewURL()
	protected := p.ProtectedHandler([]string{"preview.test"})
	grant := httptest.NewRecorder()
	request := httptest.NewRequest("GET", oldURL, nil)
	request.Host = "preview.test"
	protected.ServeHTTP(grant, request)
	oldCookie := findCookie(grant.Result().Cookies(), previewAuthCookie)
	if oldCookie == nil {
		t.Fatal("did not issue the original preview cookie")
	}
	if err := p.SetTarget("http://127.0.0.1:5174", nil); err != nil {
		t.Fatal(err)
	}
	newURL := p.PreviewURL()
	if newURL == oldURL {
		t.Fatal("target change did not create a new capability")
	}
	for _, request := range []*http.Request{
		httptest.NewRequest("GET", oldURL, nil),
		httptest.NewRequest("GET", "https://preview.test/", nil),
	} {
		request.Host = "preview.test"
		if request.URL.String() == "https://preview.test/" {
			request.AddCookie(oldCookie)
		}
		response := httptest.NewRecorder()
		protected.ServeHTTP(response, request)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("old target credential accepted: %d", response.Code)
		}
	}
	grant = httptest.NewRecorder()
	request = httptest.NewRequest("GET", newURL, nil)
	request.Host = "preview.test"
	protected.ServeHTTP(grant, request)
	if grant.Code != http.StatusFound {
		t.Fatalf("new capability = %d", grant.Code)
	}
}

func TestPreviewRejectsLateDialFromAReplacedTarget(t *testing.T) {
	p := NewPreviewProxy("https://preview.test", 7392, 7492)
	t.Cleanup(p.Close)
	if err := p.SetTarget("http://127.0.0.1:5173", nil); err != nil {
		t.Fatal(err)
	}
	old := p.latestTarget()
	client, peer := net.Pipe()
	defer func() { _ = peer.Close() }()
	p.dial = func(context.Context, string, string) (net.Conn, error) { return client, nil }
	if err := p.SetTarget("http://127.0.0.1:5174", nil); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), previewDialPlanKey{}, previewDialPlan{ips: old.ips, port: old.port, ctx: old.ctx})
	if conn, err := p.dialContext(ctx, "tcp", "ignored"); err == nil || conn != nil {
		t.Fatalf("late dial for a replaced target survived: conn=%v err=%v", conn, err)
	}
	_ = peer.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
	if _, err := peer.Write([]byte("x")); err == nil {
		t.Fatal("late dial connection remained open")
	}
}

type previewDeadlineWriter struct {
	header   http.Header
	deadline time.Time
}

func (w *previewDeadlineWriter) Header() http.Header         { return w.header }
func (w *previewDeadlineWriter) Write(b []byte) (int, error) { return len(b), nil }
func (w *previewDeadlineWriter) WriteHeader(int)             {}
func (w *previewDeadlineWriter) SetReadDeadline(t time.Time) error {
	w.deadline = t
	return nil
}

func TestBodyTimeoutRejectsFalseWebSocketUpgrade(t *testing.T) {
	handler := bodyTimeoutMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	falseUpgrade := httptest.NewRequest(http.MethodPost, "http://preview.test/", nil)
	falseUpgrade.Header.Set("Upgrade", "websocket")
	falseWriter := &previewDeadlineWriter{header: make(http.Header)}
	handler.ServeHTTP(falseWriter, falseUpgrade)
	if falseWriter.deadline.IsZero() {
		t.Fatal("false websocket upgrade bypassed the body deadline")
	}

	websocket := httptest.NewRequest(http.MethodGet, "http://preview.test/", nil)
	websocket.Header.Set("Upgrade", "websocket")
	websocket.Header.Set("Connection", "keep-alive, Upgrade")
	websocket.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	websocket.Header.Set("Sec-WebSocket-Version", "13")
	websocketWriter := &previewDeadlineWriter{header: make(http.Header)}
	handler.ServeHTTP(websocketWriter, websocket)
	if !websocketWriter.deadline.IsZero() {
		t.Fatal("valid websocket upgrade received a body deadline")
	}
}

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, cookie := range cookies {
		if cookie.Name == name {
			return cookie
		}
	}
	return nil
}

func TestPreviewReusesUpstreamConnections(t *testing.T) {
	var connections atomic.Int32
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok") }))
	up.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	up.Start()
	defer up.Close()
	p := newPreviewFor(t, up.URL)
	for i := 0; i < 40; i++ {
		w := httptest.NewRecorder()
		p.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://x/", nil))
		if w.Code != http.StatusOK {
			t.Fatal(w.Code)
		}
	}
	if got := connections.Load(); got > 2 {
		t.Fatalf("connections grew per request: %d", got)
	}
}

// A typed URL with a path is an origin plus a first page: the path must not be
// appended to every request (a file server answered /page.html/ with a 404).
func TestPreviewInitialPathComesOnlyFromTheTypedURL(t *testing.T) {
	var paths []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RequestURI())
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok")
	}))
	defer up.Close()

	cases := []struct {
		name, suffix, wantPath, wantQuery, wantFragment string
	}{
		{"no path", "", "", "", ""},
		{"root", "/", "/", "", ""},
		{"file path", "/VERDADES-DUDOSAS.html", "/VERDADES-DUDOSAS.html", "", ""},
		{"nested with query", "/docs/a%20b.html?lang=es&x=2", "/docs/a%20b.html", "lang=es&x=2", ""},
		{"fragment", "/page.html#section-2", "/page.html", "", "section-2"},
		{"query and fragment", "/app?tab=1#top", "/app", "tab=1", "top"},
		{"fragment only", "#frag", "", "", "frag"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			paths = nil
			p := newPreviewFor(t, up.URL+tc.suffix)
			u, err := url.Parse(p.PreviewURL())
			if err != nil {
				t.Fatal(err)
			}
			q := u.Query()
			if q.Get("preview_token") == "" {
				t.Fatalf("no capability in %s", u)
			}
			q.Del("preview_token")
			wantPath := tc.wantPath
			if wantPath == "" {
				wantPath = "/"
			}
			if u.EscapedPath() != wantPath && (tc.wantPath != "" || u.Path != "") {
				t.Fatalf("path=%q want %q (%s)", u.EscapedPath(), wantPath, u)
			}
			wantQ, _ := url.ParseQuery(tc.wantQuery)
			if q.Encode() != wantQ.Encode() {
				t.Fatalf("query=%q want %q", q.Encode(), wantQ.Encode())
			}
			if u.Fragment != tc.wantFragment {
				t.Fatalf("fragment=%q want %q", u.Fragment, tc.wantFragment)
			}

			// Through the protected handler: token exchange lands on the typed page,
			// and the upstream sees exactly that path, not path + "/".
			protected := p.ProtectedHandler([]string{"node.ts.net"})
			// Browsers never send the fragment to the server.
			sent, _ := url.Parse(p.PreviewURL())
			sent.Fragment, sent.RawFragment = "", ""
			req := httptest.NewRequest("GET", sent.String(), nil)
			req.Host = "node.ts.net:7492"
			grant := httptest.NewRecorder()
			protected.ServeHTTP(grant, req)
			loc := grant.Header().Get("Location")
			if grant.Code != http.StatusFound || strings.Contains(loc, "preview_token") {
				t.Fatalf("exchange: %d %q", grant.Code, loc)
			}
			next := httptest.NewRequest("GET", loc, nil)
			next.Host = "node.ts.net:7492"
			next.AddCookie(findCookie(grant.Result().Cookies(), previewAuthCookie))
			w := httptest.NewRecorder()
			protected.ServeHTTP(w, next)
			if w.Code != http.StatusOK || len(paths) != 1 {
				t.Fatalf("status=%d upstream=%v", w.Code, paths)
			}
			wantReq := wantPath
			if tc.wantQuery != "" {
				wantReq += "?" + tc.wantQuery
			}
			if paths[0] != wantReq {
				t.Fatalf("upstream got %q want %q", paths[0], wantReq)
			}
		})
	}
}

func TestPreviewInitialPathIsNotSetByRedirectsOrOtherRequests(t *testing.T) {
	var paths []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RequestURI())
		if r.URL.Path == "/redirect" {
			w.Header().Set("Location", "/elsewhere?x=1")
			w.WriteHeader(http.StatusFound)
		}
	}))
	defer up.Close()
	p := newPreviewFor(t, up.URL+"/start.html")
	before := p.PreviewURL()

	w := httptest.NewRecorder()
	p.Handler().ServeHTTP(w, httptest.NewRequest("GET", "https://node.ts.net:7492/redirect", nil))
	if got := w.Header().Get("Location"); got != "/elsewhere?x=1" {
		t.Fatalf("Location=%q", got)
	}
	if after := p.PreviewURL(); after != before {
		t.Fatalf("initial URL changed after a redirect: %q -> %q", before, after)
	}
	if paths[0] != "/redirect" {
		t.Fatalf("a request for /redirect reached upstream as %q", paths[0])
	}
}

func TestPreviewInitialPathKeepsTheSecurityChecks(t *testing.T) {
	p := NewPreviewProxy("https://node.ts.net:7492", 7392, 7492)
	defer p.Close()
	for _, raw := range []string{
		"http://user:pw@127.0.0.1:8481/page.html",
		"http://100.100.100.200/page.html",
		"http://127.0.0.1:7392/page.html",
		"http://127.0.0.1:7492/page.html?x=1",
		"http://8.8.8.8/page.html",
	} {
		if err := p.SetTarget(raw, nil); err == nil {
			t.Fatalf("%s was accepted", raw)
		}
	}
}

func TestPreviewTypedPreviewTokenIsNotTheCapability(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer up.Close()
	p := newPreviewFor(t, up.URL+"/a.html?preview_token=attacker&keep=1")
	u, _ := url.Parse(p.PreviewURL())
	if got := u.Query()["preview_token"]; len(got) != 1 || got[0] == "attacker" {
		t.Fatalf("preview_token values = %v", got)
	}
	if u.Query().Get("keep") != "1" {
		t.Fatalf("query lost: %s", u)
	}
}

func TestPreviewFirstPageNeverLeavesTheOrigin(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer up.Close()
	cases := []struct{ name, suffix string }{
		{"double slash", "//evil.example/x"},
		{"triple slash", "///evil.example/x"},
		{"backslash", `/\evil`},
		{"slash backslash slash", `/\/evil.example`},
		{"slash double backslash", `/\\evil.example`},
		{"encoded slashes", "/%2F%2Fevil.example/x"},
		{"encoded lowercase", "/%2f%2fevil.example/x"},
		{"encoded backslash", "/%5Cevil.example"},
		{"at sign", "/@evil.example"},
		{"dot segments", "/./..//evil.example"},
		{"slashes with query", "//evil.example/x?a=1&b=2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPreviewFor(t, up.URL+tc.suffix)
			protected := p.ProtectedHandler([]string{"node.ts.net"})
			req := httptest.NewRequest("GET", p.PreviewURL(), nil)
			req.Host = "node.ts.net:7492"
			grant := httptest.NewRecorder()
			protected.ServeHTTP(grant, req)
			assertOnOrigin(t, "exchange", grant)

			// Same guard for a browser that already holds the cookie.
			sep := "?"
			if strings.Contains(tc.suffix, "?") {
				sep = "&"
			}
			again := httptest.NewRequest("GET", "https://node.ts.net:7492"+tc.suffix+sep+"preview_token=junk", nil)
			again.Host = "node.ts.net:7492"
			again.AddCookie(findCookie(grant.Result().Cookies(), previewAuthCookie))
			cookie := httptest.NewRecorder()
			protected.ServeHTTP(cookie, again)
			assertOnOrigin(t, "cookie", cookie)
		})
	}
}

func assertOnOrigin(t *testing.T, what string, w *httptest.ResponseRecorder) {
	t.Helper()
	loc := w.Header().Get("Location")
	if w.Code != http.StatusFound {
		t.Fatalf("%s: status %d", what, w.Code)
	}
	if !strings.HasPrefix(loc, "/") || strings.HasPrefix(loc, "//") || strings.HasPrefix(loc, `/\`) {
		t.Fatalf("%s: Location %q can leave the origin", what, loc)
	}
	u, err := url.Parse(loc)
	if err != nil || u.Host != "" || u.Scheme != "" {
		t.Fatalf("%s: Location %q parses with host %q", what, loc, u.Host)
	}
}

func TestPreviewRedirectKeepsTheQueryAsTyped(t *testing.T) {
	w := httptest.NewRecorder()
	redirectWithoutPreviewToken(w, httptest.NewRequest("GET", "/p?b=1&preview_token=x&a=two%20words&%70review_token=y&c", nil))
	if got := w.Header().Get("Location"); got != "/p?b=1&a=two%20words&c" {
		t.Fatalf("Location=%q", got)
	}
}

func TestPreviewChangingTheURLResetsTheFirstPage(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer up.Close()
	p := newPreviewFor(t, up.URL+"/first.html?a=1#f")
	if got := p.PreviewURL(); !strings.Contains(got, "/first.html?a=1&preview_token=") || !strings.HasSuffix(got, "#f") {
		t.Fatalf("first: %q", got)
	}
	if err := p.SetTarget(up.URL, nil); err != nil {
		t.Fatal(err)
	}
	got := p.PreviewURL()
	if strings.Contains(got, "first.html") || strings.Contains(got, "a=1") || strings.Contains(got, "#") {
		t.Fatalf("first page leaked into the next target: %q", got)
	}
	if err := p.SetTarget(up.URL+"/second.html", nil); err != nil {
		t.Fatal(err)
	}
	if got := p.PreviewURL(); !strings.Contains(got, "/second.html?preview_token=") || strings.Contains(got, "first") {
		t.Fatalf("second: %q", got)
	}
}
