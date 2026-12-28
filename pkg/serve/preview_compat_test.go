package serve

import (
	"bufio"
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// livePreview opens a real listener pointed at upstream and returns its base
// address and the cookies a browser holds after the capability exchange.
func livePreview(t *testing.T, upstream string) (*PreviewController, string, []*http.Cookie) {
	t.Helper()
	port := freePort(t)
	c := NewPreviewController(7401, nil, &memoryPreviewStore{})
	t.Cleanup(c.Close)
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	proxy, _, err := c.Activate(base, port)
	if err != nil {
		t.Fatal(err)
	}
	target, err := proxy.addTarget(previewTargetSpec{raw: upstream, parentOrigin: "http://moa.test", publicURL: base})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(proxy.previewURLFor(target))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("exchange = %d", resp.StatusCode)
	}
	return c, base, resp.Cookies()
}

func cookieHeader(cookies []*http.Cookie) http.Header {
	h := http.Header{}
	parts := make([]string, 0, len(cookies))
	for _, c := range cookies {
		parts = append(parts, c.Name+"="+c.Value)
	}
	h.Set("Cookie", strings.Join(parts, "; "))
	return h
}

// Vite and Next refuse HMR sockets from a foreign Origin. coder/websocket
// applies the same rule by default (Origin host must match Host), so this is
// the dev server's check, run for real through the listener.
func TestPreviewWebSocketHMRReachesAStrictOriginServer(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		ctx := r.Context()
		_, msg, err := conn.Read(ctx)
		if err != nil {
			return
		}
		_ = conn.Write(ctx, websocket.MessageText, append([]byte("echo:"), msg...))
	}))
	defer upstream.Close()
	_, base, cookies := livePreview(t, upstream.URL)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	header := cookieHeader(cookies)
	header.Set("Origin", base)
	conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/__vite_hmr", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("HMR socket through the proxy failed: status=%d err=%v", status, err)
	}
	defer func() { _ = conn.CloseNow() }()
	if err := conn.Write(ctx, websocket.MessageText, []byte("ping")); err != nil {
		t.Fatal(err)
	}
	_, got, err := conn.Read(ctx)
	if err != nil || string(got) != "echo:ping" {
		t.Fatalf("echo = %q, %v", got, err)
	}
}

// ws:// addresses an HMR client embeds point at the proxy too.
func TestPreviewRewritesWebSocketOrigins(t *testing.T) {
	p := NewPreviewProxy("https://node.ts.net:7492", 1, 2)
	t.Cleanup(p.Close)
	target := &previewTarget{url: mustURL(t, "http://localhost:5173")}
	got := p.rewrite(`new WebSocket("ws://localhost:5173/hmr"); fetch("http://127.0.0.1:5173/x")`, target)
	if got != `new WebSocket("wss://node.ts.net:7492/hmr"); fetch("https://node.ts.net:7492/x")` {
		t.Fatalf("rewrite = %q", got)
	}
}

// A streamed page (SSR that flushes its head first) must reach the browser
// as it is produced, with the inspector, instead of waiting for 64 KiB or the
// end of the response. The same holds for server-sent events.
func TestPreviewStreamsHTMLAndEventsWithoutWaiting(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/events" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: one\n\n")
		} else {
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<!doctype html><html><head><title>x</title>")
		}
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	defer close(release)
	_, base, cookies := livePreview(t, upstream.URL)

	for path, want := range map[string]string{"/": "/__moa/inspector.js", "/events": "data: one"} {
		req, _ := http.NewRequest("GET", base+path, nil)
		req.Header = cookieHeader(cookies)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		got := make(chan string, 1)
		go func() {
			reader := bufio.NewReader(resp.Body)
			var seen strings.Builder
			for !strings.Contains(seen.String(), want) {
				b, err := reader.ReadByte()
				if err != nil {
					break
				}
				seen.WriteByte(b)
			}
			got <- seen.String()
		}()
		select {
		case s := <-got:
			if !strings.Contains(s, want) {
				t.Fatalf("%s: stream ended without %q: %q", path, want, s)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: the first chunk was held back by the proxy", path)
		}
		_ = resp.Body.Close()
	}
}

func TestPreviewInjectsAcrossReadBoundaries(t *testing.T) {
	doc := `<!doctype html><html lang="en"><head data-x="1"><meta http-equiv="Content-Security-Policy" content="script-src 'none'"><title>t</title></head><body>hi</body></html>`
	got, err := io.ReadAll(newHTMLInjectReader(&oneByteReader{r: strings.NewReader(doc)}, "https://moa.test"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(got)
	if strings.Count(s, "/__moa/inspector.js") != 1 || !strings.HasPrefix(s, `<!doctype html><html lang="en"><head data-x="1"><script src="/__moa/inspector.js"`) {
		t.Fatalf("injected = %q", s)
	}
	if strings.Contains(strings.ToLower(s), "content-security-policy") || !strings.HasSuffix(s, "<title>t</title></head><body>hi</body></html>") {
		t.Fatalf("document = %q", s)
	}
	bare, _ := io.ReadAll(newHTMLInjectReader(strings.NewReader("<h1>hi</h1>"), "https://moa.test"))
	if !strings.HasPrefix(string(bare), "<h1>hi</h1>") || !strings.Contains(string(bare), "/__moa/inspector.js") {
		t.Fatalf("a document without head lost the inspector: %q", bare)
	}
}

// Failures are a page that says what happened and what to do, not "502".
func TestPreviewErrorPagesSayWhatToDo(t *testing.T) {
	refused := freePort(t)
	_, base, cookies := livePreview(t, "http://127.0.0.1:"+strconv.Itoa(refused))
	req, _ := http.NewRequest("GET", base+"/", nil)
	req.Header = cookieHeader(cookies)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("refused: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if !strings.Contains(string(body), "Nothing is answering at http://127.0.0.1:"+strconv.Itoa(refused)) || !strings.Contains(string(body), "Start your dev server") {
		t.Fatalf("refused page = %s", body)
	}

	target := &previewTarget{url: mustURL(t, "http://127.0.0.1:3000"), ctx: context.Background()}
	for _, tc := range []struct {
		err  error
		want string
		code int
	}{
		{context.DeadlineExceeded, "took too long", http.StatusGatewayTimeout},
		{&previewRedirectError{origin: "http://8.8.8.8"}, "redirected outside the preview", http.StatusBadGateway},
		{fmt.Errorf("tls: %w", x509.UnknownAuthorityError{}), "is not trusted", http.StatusBadGateway},
		{fmt.Errorf("boom"), "Live Preview could not reach", http.StatusBadGateway},
	} {
		problem, code := previewUpstreamProblem(tc.err, target)
		if code != tc.code || !strings.Contains(problem.Title, tc.want) {
			t.Errorf("%v → %d %q", tc.err, code, problem.Title)
		}
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// The address a session previews is kept by the server, so another device
// opening that session proposes the same app, also after a restart.
func TestPreviewSessionURLIsSharedAndSurvivesARestart(t *testing.T) {
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer upstream.Close()
	port := freePort(t)
	c := NewPreviewController(7401, nil, GlobalPreviewStore())
	handler := handlePreviewTarget(c)
	body := fmt.Sprintf(`{"url":%q,"public_url":"http://127.0.0.1:%d","parent_origin":"http://moa.test","session_id":"sess-42"}`, upstream.URL+"/app", port)
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest("PUT", "/api/preview/target", strings.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", w.Code, w.Body)
	}
	c.Close()

	restarted := NewPreviewController(7401, nil, GlobalPreviewStore())
	t.Cleanup(restarted.Close)
	got := httptest.NewRecorder()
	handlePreviewTarget(restarted)(got, httptest.NewRequest("GET", "/api/preview/target?session_id=sess-42", nil))
	var status map[string]any
	if err := json.Unmarshal(got.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status["session_url"] != upstream.URL+"/app" {
		t.Fatalf("session_url after restart = %v", status["session_url"])
	}
	other := httptest.NewRecorder()
	handlePreviewTarget(restarted)(other, httptest.NewRequest("GET", "/api/preview/target?session_id=sess-other", nil))
	if strings.Contains(other.Body.String(), "session_url") {
		t.Fatalf("another session got an address: %s", other.Body)
	}
	bad := httptest.NewRecorder()
	handlePreviewTarget(restarted)(bad, httptest.NewRequest("PUT", "/api/preview/target", strings.NewReader(`{"url":"http://127.0.0.1:1","session_id":"../x"}`)))
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("a bad session id = %d", bad.Code)
	}
}

func TestPreviewServersListsLocalListeners(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "net"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 127.0.0.1:5173, 0.0.0.0:3000, 8.8.8.8:4000 (not previewable), :22
	// (privileged), 127.0.0.1:8090 (moa), one ESTABLISHED, [::1]:4321 (moa's
	// own pid), tailscale serve on 100.106.132.1:8443 (tailscaled), another
	// process bound only to 100.106.132.1:8470, and tailscaled on *:8008.
	tcp := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:1435 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 111 1
   1: 00000000:0BB8 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 222 1
   2: 08080808:0FA0 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 333 1
   3: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 444 1
   4: 0100007F:1F9A 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 555 1
   5: 0100007F:2328 0100007F:1435 01 00000000:00000000 00:00000000 00000000  1000        0 666 1
   6: 0184A86A:20FB 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 999 1
   7: 0184A86A:2116 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 1010 1
   8: 00000000:1F48 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1111 1
`
	tcp6 := `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000001000000:10E1 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 777 1
   1: 00000000000000000000000000000000:0BB8 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 888 1
`
	write := func(path, content string) {
		if err := os.WriteFile(filepath.Join(root, path), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("net/tcp", tcp)
	write("net/tcp6", tcp6)
	for pid, proc := range map[string]struct {
		name  string
		inode string
	}{"100": {"node", "111"}, "200": {"next-server", "222"}, "300": {"moa", "777"}, "400": {"tailscaled", "999"}, "500": {"python3", "1010"}, "600": {"tailscaled", "1111"}} {
		if err := os.MkdirAll(filepath.Join(root, pid, "fd"), 0o755); err != nil {
			t.Fatal(err)
		}
		write(pid+"/comm", proc.name+"\n")
		if err := os.Symlink("socket:["+proc.inode+"]", filepath.Join(root, pid, "fd", "3")); err != nil {
			t.Fatal(err)
		}
	}

	got := listPreviewServers(root, 300, map[int]bool{8090: true})
	want := []previewServer{
		{Port: 3000, URL: "http://127.0.0.1:3000", Address: "0.0.0.0:3000", Process: "next-server", inode: "222"},
		{Port: 5173, URL: "http://127.0.0.1:5173", Address: "127.0.0.1:5173", Process: "node", inode: "111"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("servers = %+v\nwant      %+v", got, want)
	}

	// The real /proc answers fast enough to call when the panel opens.
	if _, err := os.Stat("/proc/net/tcp"); err == nil {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		port := ln.Addr().(*net.TCPAddr).Port
		start := time.Now()
		servers := listPreviewServers("/proc", -1, nil)
		elapsed := time.Since(start)
		found := false
		for _, s := range servers {
			if s.Port == port && s.URL == "http://127.0.0.1:"+strconv.Itoa(port) {
				found = true
			}
		}
		if !found {
			t.Fatalf("a real listener on %d is missing: %+v", port, servers)
		}
		t.Logf("listed %d servers from /proc in %s", len(servers), elapsed)
		if own := listPreviewServers("/proc", os.Getpid(), nil); containsPort(own, port) {
			t.Fatal("moa's own listener was offered as a dev server")
		}
	}
}

// Moa's public port is the one the browser asked on; behind tailscale serve
// it is not Moa's own listener, so it must be excluded by the request.
func TestPreviewServersExcludeTheRequestPort(t *testing.T) {
	c := NewPreviewController(8090, nil, &memoryPreviewStore{})
	t.Cleanup(c.Close)
	r := httptest.NewRequest("GET", "https://dev.example.ts.net:8443/api/preview/servers", nil)
	got := previewServersExcluded(r, c)
	for _, port := range []int{8443, 8090, 8091} {
		if !got[port] {
			t.Errorf("port %d not excluded: %v", port, got)
		}
	}
	noPort := httptest.NewRequest("GET", "/api/preview/servers", nil)
	noPort.Host = "dev.example.ts.net"
	if got := previewServersExcluded(noPort, nil); len(got) != 0 {
		t.Fatalf("a Host without port excluded %v", got)
	}
}

func containsPort(servers []previewServer, port int) bool {
	for _, s := range servers {
		if s.Port == port {
			return true
		}
	}
	return false
}

// Only the previewed page's own requests get the app's Origin. Another site
// on this host keeps its Origin, so the dev server can still refuse it
// (CVE-2025-24010: any page could otherwise open Vite's HMR socket).
func TestPreviewRewritesOnlyTheProxysOwnOrigin(t *testing.T) {
	var seen []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "" {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			_ = conn.CloseNow()
			return
		}
		seen = append(seen, r.Header.Get("Origin"))
	}))
	defer upstream.Close()
	_, base, cookies := livePreview(t, upstream.URL)

	for _, origin := range []string{base, "http://evil.test:5173", "null"} {
		req, _ := http.NewRequest("POST", base+"/form", strings.NewReader("x=1"))
		req.Header = cookieHeader(cookies)
		req.Header.Set("Origin", origin)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	want := []string{upstream.URL, "http://evil.test:5173", "null"}
	if fmt.Sprint(seen) != fmt.Sprint(want) {
		t.Fatalf("Origin upstream = %v, want %v", seen, want)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	header := cookieHeader(cookies)
	header.Set("Origin", "http://evil.test:5173")
	conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/hmr", &websocket.DialOptions{HTTPHeader: header})
	if err == nil {
		_ = conn.CloseNow()
		t.Fatal("a foreign origin opened the HMR socket through the proxy")
	}
	if resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign-origin upgrade: resp=%v err=%v", resp, err)
	}
}

// App A's cookies must not reach app B, whatever path A set them on. A real
// cookie jar applies path matching, which a map by name would hide.
func TestPreviewCookiesOnSubpathsDoNotReachTheNextApp(t *testing.T) {
	appA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/login":
			// No Path: the browser defaults it to /app.
			w.Header().Add("Set-Cookie", "session=a-secret; HttpOnly")
		case "/api/token":
			w.Header().Add("Set-Cookie", "csrftoken=a-csrf; Path=/api")
		}
	}))
	defer appA.Close()
	var receivedByB []string
	appB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedByB = append(receivedByB, r.URL.Path+" "+r.Header.Get("Cookie"))
	}))
	defer appB.Close()

	port := freePort(t)
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	c := NewPreviewController(7401, nil, &memoryPreviewStore{})
	t.Cleanup(c.Close)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	browser := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	baseURL := mustURL(t, base)
	handler := handlePreviewTarget(c)
	open := func(app string) {
		t.Helper()
		body := fmt.Sprintf(`{"url":%q,"public_url":%q,"parent_origin":"http://moa.test"}`, app, base)
		req := httptest.NewRequest("PUT", "/api/preview/target", strings.NewReader(body))
		for _, ck := range jar.Cookies(baseURL) {
			req.AddCookie(ck)
		}
		w := httptest.NewRecorder()
		handler(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("activate = %d %s", w.Code, w.Body)
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		get(t, browser, out["preview_url"].(string))
	}

	open(appA.URL)
	get(t, browser, base+"/app/login")
	get(t, browser, base+"/api/token")
	if app, api := cookieNames(jar.Cookies(mustURL(t, base+"/app/x"))), cookieNames(jar.Cookies(mustURL(t, base+"/api/x"))); !strings.Contains(app, "session") || !strings.Contains(api, "csrftoken") {
		t.Fatalf("app A's cookies were not stored: /app=%s /api=%s", app, api)
	}

	open(appB.URL)
	for _, path := range []string{"/", "/app/home", "/api/data"} {
		get(t, browser, base+path)
	}
	for _, got := range receivedByB {
		if strings.Contains(got, "a-secret") || strings.Contains(got, "a-csrf") {
			t.Fatalf("app B received app A's cookie: %q", got)
		}
	}
	if len(receivedByB) != 3 {
		t.Fatalf("app B saw %d requests: %v", len(receivedByB), receivedByB)
	}
}

func get(t *testing.T, client *http.Client, rawURL string) {
	t.Helper()
	resp, err := client.Get(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode >= 400 {
		t.Fatalf("GET %s = %d", rawURL, resp.StatusCode)
	}
}

func cookieNames(cookies []*http.Cookie) string {
	names := make([]string, 0, len(cookies))
	for _, c := range cookies {
		names = append(names, c.Name)
	}
	return strings.Join(names, ",")
}
