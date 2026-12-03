package serve

import (
	"net/http"
	"path/filepath"
	"testing"

	"github.com/e-aleixandre/moa/pkg/tasks"
)

func TestPolledEndpointsETag(t *testing.T) {
	srv, mgr, cancel := newTestServer(t)
	defer cancel()
	if mgr.tasks == nil {
		repo := tasks.New(filepath.Join(t.TempDir(), "tasks.sqlite"))
		t.Cleanup(func() { _ = repo.Close() })
		mgr.tasks = repo
	}

	sess, err := mgr.CreateSession(CreateOpts{Title: "etag-probe"})
	if err != nil {
		t.Fatal(err)
	}

	paths := []string{
		"/api/for-you",
		"/api/tasks?include_owners=1",
		"/api/sessions/" + sess.ID + "/tasks",
		"/api/events",
		"/api/owners",
		"/api/sessions/" + sess.ID + "/artifacts",
	}

	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			first := getWithETag(t, srv, path, "", "gzip")
			body := readMaybeGzipBody(t, first)
			etag := first.Header.Get("ETag")
			cc := first.Header.Get("Cache-Control")
			if first.StatusCode != http.StatusOK || etag == "" || body == "" {
				t.Fatalf("first %s: status=%d etag=%q body=%d bytes", path, first.StatusCode, etag, len(body))
			}
			if cc != "no-cache" {
				t.Fatalf("first %s: Cache-Control=%q, want no-cache", path, cc)
			}

			for _, enc := range []string{"", "gzip"} {
				resp := getWithETag(t, srv, path, etag, enc)
				condBody := readMaybeGzipBody(t, resp)
				if resp.StatusCode != http.StatusNotModified || condBody != "" {
					t.Fatalf("conditional %s (enc=%q): status=%d body=%q, want 304 empty", path, enc, resp.StatusCode, condBody)
				}
				if resp.Header.Get("ETag") != etag {
					t.Fatalf("conditional %s (enc=%q): ETag=%q, want %q", path, enc, resp.Header.Get("ETag"), etag)
				}
			}
		})
	}
}
