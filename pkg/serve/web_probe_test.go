package serve

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOnlyWebServersKeepsPagesRedirectsAndSlowServers(t *testing.T) {
	serve := func(h http.HandlerFunc) string {
		s := httptest.NewServer(h)
		t.Cleanup(s.Close)
		return s.URL
	}
	page := serve(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	})
	redirect := serve(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/login", http.StatusFound) })
	api := serve(func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Content-Type", "application/json") })
	listen := func(handle func(net.Conn)) string {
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
				handle(c)
			}
		}()
		return "http://" + ln.Addr().String()
	}
	// A dev server still compiling accepts and says nothing yet.
	slow := listen(func(c net.Conn) { t.Cleanup(func() { _ = c.Close() }) })
	database := listen(func(c net.Conn) { _, _ = c.Write([]byte("-ERR unknown command\r\n")); _ = c.Close() })

	got := onlyWebServers(t.Context(), []previewServer{
		{URL: page}, {URL: database}, {URL: redirect}, {URL: api}, {URL: slow}, {URL: page, Process: "postgres"},
	})
	var urls []string
	for _, s := range got {
		urls = append(urls, s.URL)
	}
	if want := []string{page, redirect, slow}; strings.Join(urls, " ") != strings.Join(want, " ") {
		t.Fatalf("got %v, want %v", urls, want)
	}
}

func TestRefuseUnauthorizedShowsAPageOnlyToABrowser(t *testing.T) {
	for _, tc := range []struct {
		method, path, accept string
		stale, page          bool
	}{
		{"GET", "/", "text/html", false, true},
		{"GET", "/", "text/html", true, true},
		{"GET", "/", "*/*", false, false},
		{"GET", "/api/sessions", "text/html", false, false},
		{"POST", "/", "text/html", false, false},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Header.Set("Accept", tc.accept)
		w := httptest.NewRecorder()
		refuseUnauthorized(w, r, tc.stale)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%+v: status %d", tc, w.Code)
		}
		if tc.page != strings.Contains(w.Body.String(), "<h1>") {
			t.Errorf("%+v: body %q", tc, w.Body.String())
		}
		if !tc.page && w.Body.String() != "unauthorized\n" {
			t.Errorf("%+v: clients read the plain word, got %q", tc, w.Body.String())
		}
	}
}
