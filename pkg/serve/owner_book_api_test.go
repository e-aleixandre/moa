package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/owner"
)

// The book over HTTP, as the web already open and the new one use it.
func TestOwnerBookAPI(t *testing.T) {
	mgr := newOwnerTestManager(t, context.Background())
	info, err := mgr.CreateOwner(CreateOwnerOpts{Root: t.TempDir(), Name: "Bistró"})
	if err != nil {
		t.Fatal(err)
	}
	store, err := owner.Default()
	if err != nil {
		t.Fatal(err)
	}
	dir := store.BookDir(info.CodebaseKey)
	write := func(rel, text string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 220 {
		write(fmt.Sprintf("decisions/d-%03d.md", i), fmt.Sprintf("# Decisión %d\n", i))
	}
	write("archivo/viejo.md", "# El toldo viejo\n")
	secret := filepath.Join(filepath.Dir(dir), "secret.md")
	if err := os.WriteFile(secret, []byte("credentials"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "decisions", "link.md")); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(NewServer(mgr))
	defer srv.Close()
	call := func(method, path, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+"/api/owners/"+info.ID+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Moa-Request", "1")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		data, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(data)
	}

	t.Run("lists every sheet with what each web reads", func(t *testing.T) {
		code, body := call("GET", "/book", "")
		var listing struct {
			Files []struct {
				Path, Title, Modified string
				Bytes                 int64
			}
		}
		if err := json.Unmarshal([]byte(body), &listing); err != nil || code != 200 {
			t.Fatalf("%d %v", code, err)
		}
		found := 0
		for _, f := range listing.Files {
			if strings.HasPrefix(f.Path, "decisions/d-") {
				found++
				if f.Title == "" || f.Bytes == 0 || f.Modified == "" {
					t.Fatalf("incomplete entry %+v", f)
				}
			}
			if f.Path == "decisions/link.md" {
				t.Error("a link out of the book is listed")
			}
		}
		if found != 220 {
			t.Fatalf("%d decisions listed, want 220", found)
		}
	})

	t.Run("search", func(t *testing.T) {
		for query, want := range map[string]string{
			"q=decision+219":    `"decisions/d-219.md"`,
			"q=toldo":           `{"hits":[],"total":0}`,
			"q=toldo&archive=1": `"archivo/viejo.md"`,
			"q=":                `{"hits":[],"total":0}`,
			"q=credentials":     `{"hits":[],"total":0}`,
		} {
			if code, body := call("GET", "/book-search?"+query, ""); code != 200 || !strings.Contains(body, want) {
				t.Errorf("%s = %d %s, want %s", query, code, body, want)
			}
		}
	})

	t.Run("never reads outside the book", func(t *testing.T) {
		for _, path := range []string{"..%2Fsecret.md", "decisions%2F..%2F..%2Fsecret.md", "%2Fetc%2Fpasswd", "decisions/link.md", "../secret.md", "..%2F..%2F..%2Fconfig.json"} {
			if code, body := call("GET", "/book/"+path, ""); code == 200 || strings.Contains(body, "credentials") {
				t.Errorf("%s = %d %q", path, code, body)
			}
		}
	})

	t.Run("a save never replaces what the owner wrote meanwhile", func(t *testing.T) {
		_, body := call("GET", "/book/PROJECT.md", "")
		var page bookFileBody
		if err := json.Unmarshal([]byte(body), &page); err != nil || page.Revision == "" {
			t.Fatalf("%q %v", body, err)
		}
		write("PROJECT.md", "the owner's")
		save := func(text, revision string) int {
			data, _ := json.Marshal(map[string]string{"path": "PROJECT.md", "content": text, "revision": revision})
			code, _ := call("PUT", "/book/PROJECT.md", string(data))
			return code
		}
		if code := save("mine", page.Revision); code != http.StatusConflict {
			t.Fatalf("stale save = %d, want 409", code)
		}
		if got := store.ProjectIndex(info.CodebaseKey); got != "the owner's" {
			t.Fatalf("PROJECT.md = %q", got)
		}
		_, body = call("GET", "/book/PROJECT.md", "")
		_ = json.Unmarshal([]byte(body), &page)
		if code := save("mine", page.Revision); code != 200 {
			t.Fatalf("save over the latest = %d", code)
		}
		// The web already open sends no revision and keeps saving as it did.
		if code, _ := call("PUT", "/book/PROJECT.md", `{"path":"PROJECT.md","content":"old web"}`); code != 200 || store.ProjectIndex(info.CodebaseKey) != "old web" {
			t.Fatalf("save without revision = %d, %q", code, store.ProjectIndex(info.CodebaseKey))
		}
	})
}

// The voice tool caps what it answers with, not what it looks through: a
// folder past the cap in the whole book is still listed.
func TestVoiceBookListLimitsAfterFiltering(t *testing.T) {
	f := vpNewFixture(t, "chatgpt-plan")
	vpSeedOwnerBook(t, f, "zeta/last.md", "# Last\n")
	cl := f.call()
	c := persistentCall(t, f, cl)
	ownerID, err := f.mgr.voiceBookOwner(c.sessionID)
	if err != nil {
		t.Fatal(err)
	}
	_, dir, err := f.mgr.ownerBookDir(ownerID)
	if err != nil {
		t.Fatal(err)
	}
	for i := range voiceBookListMax + 50 {
		full := filepath.Join(dir, "decisions", fmt.Sprintf("d-%03d.md", i))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("# D\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	list := func(args map[string]any) []any {
		out, isErr := vpExec(c, context.Background(), "book_list", args)
		if isErr {
			t.Fatal(out)
		}
		files, _ := out["files"].([]any)
		return files
	}
	if files := list(map[string]any{}); len(files) != voiceBookListMax {
		t.Fatalf("whole book = %d paths, want %d", len(files), voiceBookListMax)
	}
	if files := list(map[string]any{"path": "zeta"}); len(files) != 1 || files[0] != "zeta/last.md" {
		t.Fatalf("zeta = %v", files)
	}
	cl.hangup()
}
