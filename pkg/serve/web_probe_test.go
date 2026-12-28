package serve

import (
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// rawListener accepts and hands every connection to handle.
func rawListener(t *testing.T, handle func(net.Conn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go handle(c)
		}
	}()
	return "http://" + ln.Addr().String()
}

func serverURLs(servers []previewServer) string {
	var urls []string
	for _, s := range servers {
		urls = append(urls, s.URL)
	}
	return strings.Join(urls, " ")
}

func TestPreviewProbeHidesOnlyWhatIsNotHTTP(t *testing.T) {
	serve := func(h http.HandlerFunc) string {
		s := httptest.NewServer(h)
		t.Cleanup(s.Close)
		return s.URL
	}
	page := serve(func(http.ResponseWriter, *http.Request) {})
	redirect := serve(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://example.com/", http.StatusFound)
	})
	api := serve(func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Content-Type", "application/json") })
	broken := serve(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	noHead := serve(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusMethodNotAllowed) })
	// A dev server still compiling accepts and says nothing yet.
	slow := rawListener(t, func(c net.Conn) { t.Cleanup(func() { _ = c.Close() }) })
	redis := rawListener(t, func(c net.Conn) { _, _ = c.Write([]byte("-ERR unknown command\r\n")); _ = c.Close() })
	hangsUp := rawListener(t, func(c net.Conn) { _, _ = c.Read(make([]byte, 512)); _ = c.Close() })
	var asked atomic.Int32
	named := rawListener(t, func(c net.Conn) { asked.Add(1); _ = c.Close() })

	var servers []previewServer
	for _, u := range []string{page, redis, redirect, api, broken, hangsUp, noHead, slow} {
		servers = append(servers, previewServer{URL: u, inode: u})
	}
	servers = append(servers, previewServer{URL: named, inode: named, Process: "postgres"})

	p := newPreviewProbe()
	if p.client.Timeout > time.Second {
		t.Fatalf("a silent listener would hold the list for %s", p.client.Timeout)
	}
	p.client.Timeout = 3 * time.Second // a loaded machine is not a silent listener
	got := serverURLs(p.filter(servers))
	if want := strings.Join([]string{page, redirect, api, broken, noHead, slow}, " "); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if asked.Load() != 0 {
		t.Fatal("a database known by its process was sent a request")
	}
}

func TestPreviewProbeAsksAllAtOnceAndOnlyOnce(t *testing.T) {
	const n = 3
	var asked atomic.Int32
	together := make(chan struct{})
	var servers []previewServer
	for range n {
		s := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodHead || r.URL.Path != "/" {
				t.Errorf("probe sent %s %s", r.Method, r.URL.Path)
			}
			if asked.Add(1) == n {
				close(together)
			}
			select {
			case <-together:
			case <-time.After(5 * time.Second):
				t.Error("the listeners were asked one after another")
			}
		}))
		t.Cleanup(s.Close)
		servers = append(servers, previewServer{URL: s.URL, inode: s.URL})
	}
	p := newPreviewProbe()
	p.client.Timeout = 10 * time.Second
	clock := time.Now()
	p.now = func() time.Time { return clock }
	for range 3 {
		if got := p.filter(servers); len(got) != n {
			t.Fatalf("got %v", got)
		}
		clock = clock.Add(24 * time.Hour)
	}
	if asked.Load() != n {
		t.Fatalf("%d listeners were asked %d times", n, asked.Load())
	}
	// A new socket on the same port is another server.
	servers[0].inode = "restarted"
	p.filter(servers)
	if asked.Load() != n+1 {
		t.Fatalf("asked %d times after a restart", asked.Load())
	}
}

func TestPreviewProbeAsksAgainWhatWasStillStarting(t *testing.T) {
	var up atomic.Bool
	var asked atomic.Int32
	u := rawListener(t, func(c net.Conn) {
		asked.Add(1)
		_, _ = c.Read(make([]byte, 512))
		if up.Load() {
			_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"))
		}
		_ = c.Close()
	})
	p := newPreviewProbe()
	p.client.Timeout = 10 * time.Second
	clock := time.Now()
	p.now = func() time.Time { return clock }
	servers := []previewServer{{URL: u, inode: "1"}}
	if got := p.filter(servers); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
	up.Store(true)
	before := asked.Load()
	if got := p.filter(servers); len(got) != 0 || asked.Load() != before {
		t.Fatalf("asked again on the next refresh: %v", got)
	}
	clock = clock.Add(previewProbeRetry)
	if got := p.filter(servers); len(got) != 1 {
		t.Fatal("a server that finished starting stays hidden")
	}
}

// Whoever opens moa in a browser without a session reads what to do. The API
// and the installed app's own requests receive exactly what they always did.
func TestNoSessionPageIsOnlyForABrowser(t *testing.T) {
	devices, err := openDeviceStore(filepath.Join(t.TempDir(), "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	h := authMiddleware("s3cr3t", false, devices, http.NotFoundHandler())
	const html = "text/html,application/xhtml+xml"
	for name, tc := range map[string]struct {
		method, path, accept, authorization, cookie string
		page                                        string
	}{
		"browser":              {method: "GET", path: "/", accept: html, page: "Sign in to moa"},
		"wrong token":          {method: "GET", path: "/?token=nope", accept: html, page: "Sign in to moa"},
		"revoked device":       {method: "GET", path: "/", accept: html, cookie: "gone", page: "no longer paired"},
		"no accept":            {method: "GET", path: "/"},
		"script":               {method: "GET", path: "/", accept: "*/*"},
		"api":                  {method: "GET", path: "/api/sessions", accept: "application/json"},
		"api in a tab":         {method: "GET", path: "/api/sessions", accept: html},
		"revoked device's api": {method: "GET", path: "/api/sessions", accept: html, cookie: "gone"},
		"app credential":       {method: "GET", path: "/", accept: html, authorization: "MoaDevice gone"},
		"post":                 {method: "POST", path: "/", accept: html},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, "https://moa.example.com"+tc.path, nil)
			for k, v := range map[string]string{"Accept": tc.accept, "Authorization": tc.authorization} {
				if v != "" {
					r.Header.Set(k, v)
				}
			}
			if tc.cookie != "" {
				r.AddCookie(&http.Cookie{Name: deviceSessionCookieName, Value: tc.cookie})
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("status %d", w.Code)
			}
			body, kind := w.Body.String(), w.Header().Get("Content-Type")
			if tc.page == "" {
				if body != "unauthorized\n" || kind != "text/plain; charset=utf-8" {
					t.Fatalf("got %s %q", kind, body)
				}
				return
			}
			if !strings.Contains(body, tc.page) || !strings.HasPrefix(kind, "text/html") || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("got %s %q", kind, body)
			}
			if strings.Contains(body, "s3cr3t") || strings.Contains(body, "nope") {
				t.Fatal("the page repeats a token")
			}
		})
	}
}
