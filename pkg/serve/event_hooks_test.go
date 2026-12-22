package serve

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/events"
)

type hookAdmin struct {
	t    *testing.T
	srv  *httptest.Server
	mgr  *Manager
	seen lockedBuffer // every admin answer except the URL one, plus the logs
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// newHookAdmin runs the whole server over a real config directory.
func newHookAdmin(t *testing.T) *hookAdmin {
	t.Helper()
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	mgr := newTestManager(t, t.Context(), newMockProvider(simpleResponseHandler("ok")))
	mgr.configLoader = func(string) core.MoaConfig { return core.LoadGlobalConfig() }
	a := &hookAdmin{t: t, mgr: mgr}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&a.seen, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	a.srv = httptest.NewServer(NewServer(mgr))
	t.Cleanup(a.srv.Close)
	return a
}

func (a *hookAdmin) raw(method, path, body string) (int, string) {
	a.t.Helper()
	req, err := http.NewRequest(method, a.srv.URL+path, strings.NewReader(body))
	if err != nil {
		a.t.Fatal(err)
	}
	req.Header.Set("X-Moa-Request", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data)
}

func (a *hookAdmin) call(method, path, body string, want int) string {
	a.t.Helper()
	code, out := a.raw(method, path, body)
	_, _ = a.seen.Write([]byte(out))
	if code != want {
		a.t.Fatalf("%s %s = %d %s, want %d", method, path, code, out, want)
	}
	return out
}

func (a *hookAdmin) list() map[string]eventHookInfo {
	a.t.Helper()
	var resp eventHooksResponse
	if err := json.Unmarshal([]byte(a.call("GET", eventHooksPath, "", 200)), &resp); err != nil {
		a.t.Fatal(err)
	}
	out := map[string]eventHookInfo{}
	for _, hook := range resp.Hooks {
		out[hook.Name] = hook
	}
	return out
}

func (a *hookAdmin) url(name string) string {
	a.t.Helper()
	code, out := a.raw("POST", eventHooksPath+"/"+name+"/url", "")
	if code != 200 {
		a.t.Fatalf("url = %d %s", code, out)
	}
	var resp struct{ Path string }
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		a.t.Fatal(err)
	}
	return resp.Path
}

// post sends an event the way a provider does: no session, no CSRF header.
func (a *hookAdmin) post(path, body string) (int, events.Event) {
	a.t.Helper()
	resp, err := http.Post(a.srv.URL+path, "application/json", strings.NewReader(body))
	if err != nil {
		a.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		return resp.StatusCode, events.Event{}
	}
	var hook hookResponse
	if err := json.NewDecoder(resp.Body).Decode(&hook); err != nil {
		a.t.Fatal(err)
	}
	ev, _ := a.mgr.events.Get(hook.ID)
	return resp.StatusCode, ev
}

func (a *hookAdmin) owner(name string) OwnerInfo {
	a.t.Helper()
	info, err := a.mgr.CreateOwner(CreateOwnerOpts{Root: a.t.TempDir(), Name: name})
	if err != nil {
		a.t.Fatal(err)
	}
	return info
}

func (a *hookAdmin) writeConfig(content string) {
	a.t.Helper()
	if err := os.WriteFile(core.ConfigSubdir("config.json"), []byte(content), 0o600); err != nil {
		a.t.Fatal(err)
	}
}

func TestEventHookLifecycle(t *testing.T) {
	a := newHookAdmin(t)
	own := a.owner("Shop")
	other := a.owner("Billing")

	a.call("POST", eventHooksPath, fmt.Sprintf(`{"name":"orders","target":{"kind":"owner","id":%q}}`, own.ID), 201)
	first := a.url("orders")
	if code, ev := a.post(first, `{"id":"1","title":"one"}`); code != 200 || ev.RoutedTo != own.SessionID {
		t.Fatalf("first event = %d %+v", code, ev)
	}
	hook := a.list()["orders"]
	if hook.Target.Name != "Shop" || hook.LastEventAt == nil || hook.Problem != "" || hook.Autorun {
		t.Fatalf("listed hook = %+v", hook)
	}

	// Editing keeps the URL.
	a.call("PATCH", eventHooksPath+"/orders", fmt.Sprintf(`{"revision":%q,"target":{"kind":"owner","id":%q},"autorun":true}`, hook.Revision, other.ID), 200)
	if a.url("orders") != first {
		t.Fatal("editing changed the URL")
	}
	if code, ev := a.post(first, `{"id":"2","title":"two"}`); code != 200 || ev.RoutedTo != other.SessionID || !ev.Autorun {
		t.Fatalf("event after the edit = %d %+v", code, ev)
	}

	// A new secret retires the old URL at once.
	a.call("POST", eventHooksPath+"/orders/rotate", fmt.Sprintf(`{"revision":%q}`, a.list()["orders"].Revision), 200)
	second := a.url("orders")
	if code, _ := a.post(first, `{"id":"3"}`); code != 404 {
		t.Fatalf("old URL after a new secret = %d, want 404", code)
	}
	if code, ev := a.post(second, `{"id":"3"}`); code != 200 || ev.RoutedTo != other.SessionID {
		t.Fatalf("new URL = %d %+v", code, ev)
	}

	// Deleting rejects the URL and keeps what arrived.
	a.call("DELETE", eventHooksPath+"/orders?revision="+a.list()["orders"].Revision, "", 200)
	if code, _ := a.post(second, `{"id":"4"}`); code != 404 {
		t.Fatalf("URL of a deleted hook = %d, want 404", code)
	}
	if got := len(a.mgr.events.List("")); got != 3 {
		t.Fatalf("events kept = %d, want 3", got)
	}
	a.call("POST", eventHooksPath+"/orders/url", "", 404)

	for _, path := range []string{first, second} {
		secret := path[strings.LastIndex(path, "/")+1:]
		if len(secret) < 40 {
			t.Fatalf("unexpected secret in %q", path)
		}
		if strings.Contains(a.seen.String(), secret) {
			t.Fatal("an admin answer or a log carries the secret")
		}
		for _, ev := range a.mgr.events.List("") {
			if data, _ := json.Marshal(ev); bytes.Contains(data, []byte(secret)) {
				t.Fatal("an event carries the secret")
			}
		}
	}
}

func TestEventHookSurvivesOwnerRename(t *testing.T) {
	a := newHookAdmin(t)
	own := a.owner("Shop")
	a.writeConfig(`{"events":{"sources":{
		"orders":{"secret":"0123456789012345678901234567","target":{"owner":"shop"},"note":"keep me"},
		"other":{"secret":"0123456789012345678901234567","target":{"owner":"nobody"}}}}}`)
	const path = "/hooks/orders/0123456789012345678901234567"

	name := "Store"
	if _, err := a.mgr.UpdateOwner(own.ID, UpdateOwnerOpts{Name: &name}); err != nil {
		t.Fatal(err)
	}
	if code, ev := a.post(path, `{"id":"1"}`); code != 200 || ev.RoutedTo != own.SessionID {
		t.Fatalf("event after the rename = %d %+v", code, ev)
	}
	list := a.list()
	if list["orders"].Target.Name != "Store" || list["other"].Problem != hookProblemOwnerMissing || list["other"].Target.Name != "nobody" {
		t.Fatalf("list = %+v", list)
	}
	data, _ := os.ReadFile(core.ConfigSubdir("config.json"))
	if !strings.Contains(string(data), "keep me") {
		t.Fatalf("the rename dropped a field: %s", data)
	}
}

// A new owner taking the same name would make a hook by name ambiguous.
func TestEventHookSurvivesASecondOwnerWithTheSameName(t *testing.T) {
	a := newHookAdmin(t)
	own := a.owner("Shop")
	a.writeConfig(`{"events":{"sources":{"orders":{"secret":"s3cr3t","target":{"owner":"Shop"}}}}}`)
	a.owner("shop")
	if _, ev := a.post("/hooks/orders/s3cr3t", `{"id":"1"}`); ev.RoutedTo != own.SessionID {
		t.Fatalf("event = %+v, want it in %s", ev, own.SessionID)
	}
}

// If the hook cannot be kept pointing at the owner, the owner keeps its name.
func TestOwnerRenameIsRefusedWhenItsHooksCannotBeSaved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	a := newHookAdmin(t)
	own := a.owner("Shop")
	a.writeConfig(`{"events":{"sources":{"orders":{"secret":"s3cr3t","target":{"owner":"Shop"}}}}}`)
	dir := core.ConfigSubdir("")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	name := "Store"
	if _, err := a.mgr.UpdateOwner(own.ID, UpdateOwnerOpts{Name: &name}); err == nil {
		t.Fatal("rename succeeded without saving the hook")
	}
	if got, _ := a.mgr.GetOwner(own.ID); got.Name != "Shop" {
		t.Fatalf("name = %q", got.Name)
	}
}

// A mistake in another setting makes config.json impossible to save. It must
// not stop owners no hook names, nor break in silence a hook that names one.
func TestOwnerNamesWithAMistakeElsewhereInTheConfig(t *testing.T) {
	a := newHookAdmin(t)
	shop, bakery := a.owner("Shop"), a.owner("Bakery")
	for _, mistake := range []string{
		`"max_budget":"5","events":{"sources":{`,
		`"events":{"sources":{"other":{"secret":"s3cr3t","target":"inbox","rate":"many"},`,
	} {
		config := `{` + mistake + `"orders":{"secret":"s3cr3t","target":{"owner":"shop"}}}}}`
		a.writeConfig(config)
		rename := func(id, name string, want int) string {
			t.Helper()
			return a.call("PATCH", "/api/owners/"+id, fmt.Sprintf(`{"name":%q}`, name), want)
		}
		rename(bakery.ID, "Patisserie", 200)
		rename(bakery.ID, "Bakery", 200)
		rename(shop.ID, "SHOP", 200) // still the name the hook uses
		a.owner("Cellar")

		// The hook names this owner, or would stop telling two apart.
		if out := rename(shop.ID, "Store", 409); !strings.Contains(out, "orders") {
			t.Fatalf("the refusal does not name the hook: %s", out)
		}
		rename(bakery.ID, "Shop", 409)
		a.call("POST", "/api/owners", fmt.Sprintf(`{"root":%q,"name":"Shop"}`, t.TempDir()), 409)
		if got, _ := a.mgr.GetOwner(shop.ID); got.Name != "SHOP" {
			t.Fatalf("name = %q after a refused rename", got.Name)
		}
		if data, _ := os.ReadFile(core.ConfigSubdir("config.json")); string(data) != config {
			t.Fatalf("config rewritten: %s", data)
		}
	}
	if strings.Contains(a.seen.String(), "s3cr3t") {
		t.Fatal("an answer or a log carries the secret")
	}
}

// Without its key a revision would let whoever reads the list test guesses of
// a weak secret.
func TestEventHookRevisionDependsOnAPrivateKey(t *testing.T) {
	if key := eventHookRevisionKey(); len(key) < 32 || bytes.Equal(key, make([]byte, len(key))) {
		t.Fatal("the revision key is not random")
	}
	src := core.EventSourceConfig{Secret: "weak", Target: core.EventTarget{Kind: core.EventTargetInbox}}
	first := eventHookRevision(src)
	if first != eventHookRevision(src) {
		t.Fatal("the same hook has two revisions")
	}
	original := eventHookRevisionKey
	t.Cleanup(func() { eventHookRevisionKey = original })
	eventHookRevisionKey = func() []byte { return []byte("another key") }
	if eventHookRevision(src) == first {
		t.Fatal("the revision does not depend on the key")
	}
}

func TestEventHookEditsDoNotOverwriteEachOther(t *testing.T) {
	a := newHookAdmin(t)
	a.call("POST", eventHooksPath, `{"name":"ci","target":{"kind":"inbox"}}`, 201)
	before := a.list()["ci"].Revision
	url := a.url("ci")

	codes := make([]int, 8)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i], _ = a.raw("PATCH", eventHooksPath+"/ci", fmt.Sprintf(`{"revision":%q,"rate":%d}`, before, i+20))
		}()
	}
	wg.Wait()
	ok := 0
	for i, code := range codes {
		if code == 200 {
			ok++
			if got := a.list()["ci"].Rate; got != i+20 {
				t.Fatalf("rate = %d, but the accepted edit said %d", got, i+20)
			}
		} else if code != 409 {
			t.Fatalf("losing edit = %d, want 409", code)
		}
	}
	if ok != 1 {
		t.Fatalf("%d edits over the same revision were accepted, want 1", ok)
	}
	a.call("POST", eventHooksPath+"/ci/rotate", fmt.Sprintf(`{"revision":%q}`, before), 409)
	a.call("DELETE", eventHooksPath+"/ci?revision="+before, "", 409)
	a.call("POST", eventHooksPath, `{"name":"ci","target":{"kind":"inbox"}}`, 409)
	if a.url("ci") != url {
		t.Fatal("a refused change replaced the secret")
	}
}

func TestEventHookListNamesWhatIsBroken(t *testing.T) {
	a := newHookAdmin(t)
	a.owner("Twin")
	a.owner("twin")
	dir := t.TempDir()
	a.writeConfig(fmt.Sprintf(`{"events":{"sources":{
		"ambiguous":{"secret":"hush-hush","target":{"owner":"twin"}},
		"gone":{"secret":"hush-hush","target":{"owner":"own_gone"}},
		"session":{"secret":"hush-hush","target":{"session":"nope"}},
		"folder":{"secret":"hush-hush","target":{"project":%q}},
		"no-folder":{"secret":"hush-hush","target":{"project":"/no/such/folder"}},
		"invalid":{"secret":"hush-hush","target":"inbox","when_none":"hush-what"},
		"waits":{"secret":"hush-hush","target":"inbox"}}}}`, dir))
	list := a.list()
	for name, want := range map[string]string{
		"ambiguous": hookProblemOwnerAmbiguous, "gone": hookProblemOwnerMissing, "session": hookProblemSessionMissing,
		"folder": "", "no-folder": hookProblemProjectMissing, "invalid": hookProblemInvalid, "waits": "",
	} {
		if got := list[name].Problem; got != want {
			t.Errorf("%s: problem = %q, want %q", name, got, want)
		}
	}
	if strings.Contains(a.seen.String(), "hush-hush") {
		t.Fatal("the list or a log carries a secret")
	}
}

func TestEventHookRefusesWhatItCannotDeliver(t *testing.T) {
	a := newHookAdmin(t)
	for _, body := range []string{
		`{"name":"","target":{"kind":"inbox"}}`,
		`{"name":"a/b","target":{"kind":"inbox"}}`,
		`{"name":"ci"}`,
		`{"name":"ci","target":{"kind":"owner","id":"own_nope"}}`,
		`{"name":"ci","target":{"kind":"owner"}}`,
		`{"name":"ci","target":{"kind":"session","id":"nope"}}`,
		`{"name":"ci","target":{"kind":"project","path":"relative"}}`,
		`{"name":"ci","target":{"kind":"project","path":"/no/such/folder"}}`,
		`{"name":"ci","target":{"kind":"inbox"},"rate":-1}`,
		`{"name":"ci","target":{"kind":"inbox"},"when_none":"guess"}`,
	} {
		a.call("POST", eventHooksPath, body, 400)
	}
	if got := len(a.list()); got != 0 {
		t.Fatalf("%d hooks after refused requests", got)
	}
	a.call("PATCH", eventHooksPath, `{"public_url":"https://example.com/hooks"}`, 400)
	if out := a.call("PATCH", eventHooksPath, `{"public_url":"https://example.com/"}`, 200); !strings.Contains(out, `"public_url":"https://example.com"`) {
		t.Fatalf("address = %s", out)
	}
}

// A waiting event sent to an owner "from now on": the two calls the client makes.
func TestEventHookRepairedFromAWaitingEvent(t *testing.T) {
	a := newHookAdmin(t)
	own := a.owner("Store")
	a.writeConfig(`{"events":{"sources":{"orders":{"secret":"s3cr3t","target":{"owner":"Shop"}}}}}`)
	_, ev := a.post("/hooks/orders/s3cr3t", `{"id":"1"}`)
	if ev.State != events.StateNew || ev.PendingReason != events.PendingOwnerUnavailable {
		t.Fatalf("event = %+v", ev)
	}
	a.call("PATCH", eventHooksPath+"/orders", fmt.Sprintf(`{"revision":%q,"target":{"kind":"owner","id":%q}}`, a.list()["orders"].Revision, own.ID), 200)
	a.call("POST", "/api/events/"+ev.ID+"/route", fmt.Sprintf(`{"owner_id":%q}`, own.ID), 200)
	if _, next := a.post("/hooks/orders/s3cr3t", `{"id":"2"}`); next.State != events.StateRouted || next.RoutedTo != own.SessionID {
		// The first event started a turn: a hook without autorun waits for it.
		if next.PendingReason != events.PendingSessionBusy {
			t.Fatalf("next event = %+v", next)
		}
	}
}

func TestEventHookRoutesAreOwnerAdministration(t *testing.T) {
	a := newHookAdmin(t)
	a.call("POST", eventHooksPath, `{"name":"ci","target":{"kind":"inbox"}}`, 201)
	for _, path := range []string{eventHooksPath, eventHooksPath + "/ci", eventHooksPath + "/ci/url", eventHooksPath + "/ci/rotate"} {
		req := httptest.NewRequest("POST", path, nil)
		if got := serveRouteAccess(req); got != routeOwnerAdmin {
			t.Errorf("%s access = %v", path, got)
		}
	}
	// Without the CSRF header nothing changes and no URL is handed out.
	for method, path := range map[string]string{"POST": eventHooksPath + "/ci/url", "PATCH": eventHooksPath + "/ci", "DELETE": eventHooksPath + "/ci"} {
		req, _ := http.NewRequest(method, a.srv.URL+path, strings.NewReader("{}"))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s %s without the CSRF header = %d, want 403", method, path, resp.StatusCode)
		}
	}
	// No GET hands the URL out.
	if code, _ := a.raw("GET", eventHooksPath+"/ci/url", ""); code == 200 {
		t.Fatal("GET returned the URL")
	}
}
