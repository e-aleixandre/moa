package serve

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// webhookSink is an https receiver on loopback that records what it gets.
type webhookSink struct {
	srv    *httptest.Server
	mu     sync.Mutex
	got    []sinkDelivery
	status atomic.Int32 // answer; 0 = 200
	block  atomic.Pointer[chan struct{}]
	hits   atomic.Int32
	// cancelled counts requests to /gone whose context ended: they never
	// answer otherwise.
	cancelled atomic.Int32
}

type sinkDelivery struct {
	header http.Header
	body   []byte
}

func newWebhookSink(t *testing.T) *webhookSink {
	t.Helper()
	s := &webhookSink{}
	s.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		// Read first: the server notices a client that went away only once
		// the body is consumed.
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/gone" {
			<-r.Context().Done()
			s.cancelled.Add(1)
			return
		}
		if block := s.block.Load(); block != nil {
			select {
			case <-*block:
			case <-r.Context().Done():
				return
			}
		}
		s.mu.Lock()
		s.got = append(s.got, sinkDelivery{header: r.Header.Clone(), body: body})
		s.mu.Unlock()
		if code := s.status.Load(); code != 0 {
			w.WriteHeader(int(code))
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// hold makes the receiver wait until release.
func (s *webhookSink) hold() (release func()) {
	ch := make(chan struct{})
	s.block.Store(&ch)
	return func() { s.block.Store(nil); close(ch) }
}

func (s *webhookSink) deliveries() []sinkDelivery {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sinkDelivery(nil), s.got...)
}

// trustLoopback lets the engine deliver to sink: the test-only override of
// the private-address block and the sink's self-signed certificate.
func trustLoopback(w *remoteWatches, sink *webhookSink) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.allowPrivate = true
	w.client = newRemoteWebhookClient(true, sink.srv.Client().Transport.(*http.Transport).TLSClientConfig)
}

func fastWebhookRetries(t *testing.T) {
	orig := remoteWebhookBackoff
	remoteWebhookBackoff = []time.Duration{5 * time.Millisecond, 10 * time.Millisecond}
	t.Cleanup(func() { remoteWebhookBackoff = orig })
}

func newWatchEnv(t *testing.T, provider core.Provider) (*remoteMCPEnv, *webhookSink) {
	t.Helper()
	env := newRemoteMCPEnv(t, provider)
	sink := newWebhookSink(t)
	trustLoopback(env.rm.watches, sink)
	return env, sink
}

func decodeTool[T any](t *testing.T, text string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("decode %q: %v", text, err)
	}
	return v
}

func verifySignature(t *testing.T, secret string, d sinkDelivery) {
	t.Helper()
	ts := d.header.Get("X-Moa-Timestamp")
	if ts == "" {
		t.Fatal("no X-Moa-Timestamp")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "."))
	mac.Write(d.body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if got := d.header.Get("X-Moa-Signature"); !hmac.Equal([]byte(got), []byte(want)) {
		t.Fatalf("signature %q, want %q", got, want)
	}
}

func TestRemoteWebhookURLValidationRefusesNonPublicTargets(t *testing.T) {
	bad := []string{
		"http://example.com/hook", "ftp://example.com", "https://user:pw@example.com/",
		"https://127.0.0.1/x", "https://10.1.2.3/x", "https://172.16.0.1/", "https://192.168.1.1/",
		"https://169.254.169.254/latest/meta-data", "https://100.100.100.100/", "https://[::1]/",
		"https://[::ffff:10.0.0.1]/", "https://[fd00:ec2::254]/", "https://[fe80::1]/", "https://0.0.0.0/",
		"https://localhost/", "https://api.localhost/", "/relative",
	}
	for _, u := range bad {
		if err := validateRemoteWebhookURL(u, false); err == nil {
			t.Errorf("%s accepted", u)
		}
	}
	for _, u := range []string{"https://example.com/hook?k=v", "https://8.8.8.8/x", "https://[2606:4700::1111]/"} {
		if err := validateRemoteWebhookURL(u, false); err != nil {
			t.Errorf("%s refused: %v", u, err)
		}
	}
	for _, a := range []string{"127.0.0.1", "10.0.0.1", "169.254.169.254", "100.64.0.1", "::1", "::ffff:192.168.0.1", "64:ff9b::a00:1", "2002:a00:1::1", "fc00::1"} {
		if remoteWebhookAddrAllowed(netip.MustParseAddr(a)) {
			t.Errorf("%s allowed", a)
		}
	}
}

// The dial check runs after DNS on every connection: a loopback receiver is
// never reached, whether named by address or by a name that resolves to it,
// and private or metadata addresses are refused before connecting.
func TestRemoteWebhookDialBlocksPrivateDestinations(t *testing.T) {
	sink := newWebhookSink(t)
	client := newRemoteWebhookClient(false, sink.srv.Client().Transport.(*http.Transport).TLSClientConfig)
	port := sink.srv.Listener.Addr().(interface{ String() string }).String()
	_, p, _ := strings.Cut(port, ":")
	targets := []string{
		sink.srv.URL,                       // https://127.0.0.1:port
		"https://localhost:" + p + "/hook", // a name resolving to loopback
		"https://10.255.255.1/hook",
		"https://169.254.169.254/latest/meta-data",
		"https://[::1]:" + p + "/",
	}
	for _, u := range targets {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, retryable, err := deliverRemoteWebhookOnce(ctx, client, remoteWebhookTarget{URL: u}, "test", "evt_x", []byte(`{}`))
		cancel()
		if !errors.Is(err, errRemoteWebhookBlocked) || retryable {
			t.Errorf("%s: err %v retryable %v, want a final blocked error", u, err, retryable)
		}
	}
	if n := sink.hits.Load(); n != 0 {
		t.Fatalf("the loopback receiver was reached %d times", n)
	}
}

// A redirect is never followed, so it cannot lead a signed alert to a
// private address the destination check did not see.
func TestRemoteWebhookRedirectToPrivateIsRefused(t *testing.T) {
	private := newWebhookSink(t)
	redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, private.srv.URL+"/internal", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirector.Close)
	// Loopback allowed for the redirector itself: only the redirect is under test.
	client := newRemoteWebhookClient(true, redirector.Client().Transport.(*http.Transport).TLSClientConfig)
	_, retryable, err := deliverRemoteWebhookOnce(context.Background(), client, remoteWebhookTarget{URL: redirector.URL}, "test", "evt_x", []byte(`{}`))
	if !errors.Is(err, errRemoteWebhookRedirect) || retryable {
		t.Fatalf("err %v retryable %v, want a final redirect refusal", err, retryable)
	}
	if strings.Contains(err.Error(), "/internal") {
		t.Fatalf("the error leaks the redirect target path: %v", err)
	}
	if private.hits.Load() != 0 {
		t.Fatal("the redirect was followed")
	}
	// And the production client behaves the same way.
	if newRemoteWebhookClient(false, nil).CheckRedirect(nil, nil) == nil {
		t.Fatal("production client follows redirects")
	}
}

func TestRemoteWebhookSettingsRefusesPrivateURLAndHidesSecrets(t *testing.T) {
	env := newRemoteMCPEnv(t, newMockProvider(simpleResponseHandler("ok")))
	for _, u := range []string{"https://127.0.0.1/x", "https://169.254.169.254/", "http://example.com/"} {
		if status, body := env.ownerAPI(t, "POST", "/api/remote-mcp/webhooks", map[string]any{"url": u}); status != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", u, status, body)
		}
	}
	status, body := env.ownerAPI(t, "POST", "/api/remote-mcp/webhooks", map[string]any{
		"name": "Routine", "url": "https://hooks.example.com/routines/r-123/trigger?key=querysecret",
		"secret": "hmacsecret", "headers": map[string]string{"Authorization": "Bearer headersecret"},
	})
	if status != http.StatusCreated {
		t.Fatalf("add: %d %s", status, body)
	}
	if status, body := env.ownerAPI(t, "POST", "/api/remote-mcp/webhooks", map[string]any{
		"url": "https://hooks.example.com/", "headers": map[string]string{"X-Moa-Signature": "x"},
	}); status != http.StatusBadRequest {
		t.Fatalf("a reserved header was accepted: %d %s", status, body)
	}
	_, list := env.ownerAPI(t, "GET", "/api/remote-mcp", nil)
	for _, secret := range []string{"hmacsecret", "headersecret", "querysecret", "r-123"} {
		if strings.Contains(string(list)+string(body), secret) {
			t.Fatalf("%q leaked in a listing: %s", secret, list)
		}
	}
	st := decodeTool[remoteMCPStatus](t, string(list))
	if len(st.Webhooks) != 1 || st.Webhooks[0].Host != "hooks.example.com" || !st.Webhooks[0].Signed ||
		!st.Webhooks[0].Default || st.Webhooks[0].HeaderNames[0] != "Authorization" || st.Webhooks[0].CreatedBy != "You" {
		t.Fatalf("webhooks: %+v", st.Webhooks)
	}
	fi, err := os.Stat(filepath.Join(env.dir, remoteWatchFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("watch file: %v %v", fi, err)
	}
}

// The full loop over the real hub: a client registers a signed webhook,
// watches a session once, the session finishes twice, and exactly one
// verifiable alert arrives. Rules and destinations survive a restart.
func TestRemoteWatchSessionDoneOnceSignedAndPersisted(t *testing.T) {
	env, sink := newWatchEnv(t, newMockProvider(simpleResponseHandler("all green")))
	_, token := env.createToken(t, "Grok Bot")
	cs := env.client(t, token)
	sess, err := env.mgr.CreateSession(CreateOpts{CWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if text, isErr := callTool(t, cs, "watch", map[string]any{"action": "create", "events": []any{"session.done"}}); !isErr || !strings.Contains(text, "add one first") {
		t.Fatalf("create without a webhook: %s", text)
	}
	hook := decodeTool[remoteWebhookView](t, mustTool(t, cs, "watch", map[string]any{
		"action": "add_webhook", "name": "Grok routine", "url": sink.srv.URL + "/trigger", "secret": "s3cret",
		"headers": map[string]any{"Authorization": "Bearer routine-key"},
	}))
	w := decodeTool[remoteWatchView](t, mustTool(t, cs, "watch", map[string]any{
		"action": "create", "events": []any{"session.done"}, "session_id": sess.ID, "once": true, "note": "review finished",
	}))
	if w.WebhookID != hook.ID || w.State != "active" || w.Client != "Grok Bot" {
		t.Fatalf("watch: %+v", w)
	}

	for i := range 2 {
		mustTool(t, cs, "session_act", map[string]any{"action": "send", "session_id": sess.ID, "text": fmt.Sprintf("run %d", i)})
		pollUntil(t, 5*time.Second, "the run settles", func() bool { return sess.runtime.Context().ActiveRunContext() == nil })
		if i == 0 {
			pollUntil(t, 5*time.Second, "the alert arrives", func() bool { return len(sink.deliveries()) == 1 })
		}
	}
	time.Sleep(200 * time.Millisecond)
	got := sink.deliveries()
	if len(got) != 1 {
		t.Fatalf("%d deliveries, want exactly 1", len(got))
	}
	d := got[0]
	verifySignature(t, "s3cret", d)
	if d.header.Get("X-Moa-Event") != "session.done" || d.header.Get("Authorization") != "Bearer routine-key" {
		t.Fatalf("headers: %v", d.header)
	}
	var p remoteWebhookPayload
	if err := json.Unmarshal(d.body, &p); err != nil {
		t.Fatal(err)
	}
	if p.Event != "session.done" || p.SessionID != sess.ID || p.WatchID != w.ID || p.Note != "review finished" ||
		p.ID != d.header.Get("X-Moa-Delivery") || p.Summary != "all green" {
		t.Fatalf("payload: %s", d.body)
	}
	list := decodeTool[struct {
		Watches []remoteWatchView `json:"watches"`
	}](t, mustTool(t, cs, "watch", map[string]any{"action": "list"}))
	pollUntil(t, 2*time.Second, "delivery recorded", func() bool {
		_, ws := env.rm.watches.views()
		return len(ws) == 1 && ws[0].LastStatus == remoteDeliveryDelivered
	})
	if len(list.Watches) != 1 || list.Watches[0].State != "fired" || list.Watches[0].Fires != 1 || list.Watches[0].LastFiredAt == nil {
		t.Fatalf("list: %+v", list.Watches)
	}

	reopened, err := NewRemoteMCP(&core.RemoteMCPConfig{Enabled: true}, env.dir)
	if err != nil {
		t.Fatal(err)
	}
	hooks, watches := reopened.watches.views()
	if len(hooks) != 1 || len(watches) != 1 || watches[0].State != "fired" || watches[0].LastStatus != remoteDeliveryDelivered {
		t.Fatalf("after reopen: %+v %+v", hooks, watches)
	}
	// A fired once rule stays fired after a restart.
	reopened.watches.publish(remoteEvent{Event: remoteEventSessionDone, SessionID: sess.ID})
	if n := len(reopened.watches.queue); n != 0 {
		t.Fatalf("a fired once watch fired again after reopening: %d queued", n)
	}
}

// Many concurrent matches of a once rule: exactly one is sent.
func TestRemoteWatchOnceFiresExactlyOnceUnderConcurrency(t *testing.T) {
	env, sink := newWatchEnv(t, newMockProvider(simpleResponseHandler("ok")))
	id, _ := env.createToken(t, "Script")
	ident := remoteIdentity{ClientID: id, Name: "Script"}
	w := env.rm.watches
	if _, err := w.addWebhook(remoteWebhookInput{URL: sink.srv.URL}, ident); err != nil {
		t.Fatal(err)
	}
	if _, err := w.createWatch(remoteWatchInput{Events: []string{remoteEventTaskDone}, Once: true}, ident); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.publish(remoteEvent{Event: remoteEventTaskDone, TaskID: 7})
		}()
	}
	wg.Wait()
	pollUntil(t, 3*time.Second, "one delivery", func() bool { return len(sink.deliveries()) >= 1 })
	time.Sleep(100 * time.Millisecond)
	if n := len(sink.deliveries()); n != 1 {
		t.Fatalf("%d deliveries, want 1", n)
	}
}

// A once rule whose firing cannot be saved is not sent: a restart would
// otherwise find it unfired and send it again.
func TestRemoteWatchOnceFailsClosedWhenItCannotBeSaved(t *testing.T) {
	dir := t.TempDir()
	w, err := openRemoteWatches(filepath.Join(dir, remoteWatchFile), func(string) bool { return true }, func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	w.allowPrivate = true
	ident := remoteIdentity{ClientID: "rc_1", Name: "Script"}
	if _, err := w.addWebhook(remoteWebhookInput{URL: "https://127.0.0.1/"}, ident); err != nil {
		t.Fatal(err)
	}
	if _, err := w.createWatch(remoteWatchInput{Events: []string{remoteEventTaskDone}, Once: true}, ident); err != nil {
		t.Fatal(err)
	}
	readOnlyStoreDir(t, dir)
	w.publish(remoteEvent{Event: remoteEventTaskDone, TaskID: 1})
	if n := len(w.queue); n != 0 {
		t.Fatalf("sent although its firing was not saved: %d queued", n)
	}
	_, ws := w.views()
	if ws[0].State != "active" || ws[0].Fires != 0 || ws[0].LastStatus != remoteDeliveryFailed {
		t.Fatalf("after a failed save: %+v", ws[0])
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	w.publish(remoteEvent{Event: remoteEventTaskDone, TaskID: 1})
	if n := len(w.queue); n != 1 {
		t.Fatalf("not sent once the save works: %d queued", n)
	}
}

// for_you.waiting fires when a session raises a question for the user.
func TestRemoteWatchForYouWaitingFiresOnAQuestion(t *testing.T) {
	pinAsyncAskUser(t)
	env, sink := newWatchEnv(t, f1bisTapProvider{})
	_, token := env.createToken(t, "Grok Bot")
	cs := env.client(t, token)
	sess, err := env.mgr.CreateSession(CreateOpts{CWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	mustTool(t, cs, "watch", map[string]any{"action": "add_webhook", "url": sink.srv.URL})
	mustTool(t, cs, "watch", map[string]any{"action": "create", "events": "for_you.waiting"})
	pollUntil(t, 2*time.Second, "the scanner sets its baseline", func() bool {
		env.rm.watches.wake()
		return true
	})
	mustTool(t, cs, "session_act", map[string]any{"action": "send", "session_id": sess.ID, "text": "ask me"})
	ask := waitPendingAsk(t, sess)
	var p remoteWebhookPayload
	pollUntil(t, 5*time.Second, "the for_you alert", func() bool {
		for _, d := range sink.deliveries() {
			if json.Unmarshal(d.body, &p) == nil && p.Event == remoteEventForYouWaiting && p.ItemID == ask.ID {
				return true
			}
		}
		return false
	})
	if p.Kind != "question" || p.SessionID != sess.ID || p.Title == "" {
		t.Fatalf("payload: %+v", p)
	}
	time.Sleep(200 * time.Millisecond)
	n := 0
	for _, d := range sink.deliveries() {
		if json.Unmarshal(d.body, &p) == nil && p.Event == remoteEventForYouWaiting {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("the same waiting item was announced %d times", n)
	}
}

// Revoking a client deletes its watches and cuts a delivery in flight;
// switching remote control off pauses every watch and cuts deliveries, and
// switching it on resumes them.
func TestRemoteWatchRevocationAndSwitchOffStopDeliveries(t *testing.T) {
	env, sink := newWatchEnv(t, newMockProvider(simpleResponseHandler("ok")))
	fastWebhookRetries(t)
	w := env.rm.watches
	keepID, _ := env.createToken(t, "Keep")
	goneID, _ := env.createToken(t, "Gone")
	keep, gone := remoteIdentity{ClientID: keepID, Name: "Keep"}, remoteIdentity{ClientID: goneID, Name: "Gone"}
	if _, err := w.addWebhook(remoteWebhookInput{URL: sink.srv.URL}, remoteIdentity{}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.addWebhook(remoteWebhookInput{URL: sink.srv.URL + "/gone"}, gone); err != nil {
		t.Fatal(err)
	}
	if _, err := w.createWatch(remoteWatchInput{Events: []string{remoteEventTaskComment}}, keep); err != nil {
		t.Fatal(err)
	}
	hooks, _ := w.views()
	goneHook := ""
	for _, h := range hooks {
		if h.CreatedBy == "Gone" {
			goneHook = h.ID
		}
	}
	if _, err := w.createWatch(remoteWatchInput{Events: []string{remoteEventTaskComment}, WebhookID: goneHook}, gone); err != nil {
		t.Fatal(err)
	}

	// A delivery of Gone's is in flight when Gone is revoked.
	release := sink.hold()
	w.publish(remoteEvent{Event: remoteEventTaskComment, TaskID: 1})
	pollUntil(t, 3*time.Second, "both deliveries in flight", func() bool { return sink.hits.Load() == 2 })
	if status, _ := env.ownerAPI(t, "POST", "/api/remote-mcp/clients/"+goneID+"/revoke", nil); status != http.StatusNoContent {
		t.Fatalf("revoke: %d", status)
	}
	pollUntil(t, time.Second, "Gone's delivery cancelled", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		for _, r := range w.state.Watches {
			if r.ClientID == goneID {
				return false
			}
		}
		return true
	})
	hooks, watches := w.views()
	if len(watches) != 1 || watches[0].ClientID != keepID || len(hooks) != 1 || hooks[0].CreatedBy != "You" {
		t.Fatalf("after revoke: hooks %+v watches %+v", hooks, watches)
	}
	pollUntil(t, time.Second, "the receiver sees Gone's request cancelled", func() bool { return sink.cancelled.Load() == 1 })
	release()
	pollUntil(t, 3*time.Second, "Keep's delivery completes", func() bool { return len(sink.deliveries()) == 1 })
	pollUntil(t, 2*time.Second, "Keep's result recorded", func() bool {
		_, ws := w.views()
		return ws[0].LastStatus == remoteDeliveryDelivered
	})

	// Off: nothing fires, an in-flight delivery is cut, the watch shows paused.
	release = sink.hold()
	w.publish(remoteEvent{Event: remoteEventTaskComment, TaskID: 2})
	pollUntil(t, 3*time.Second, "a delivery in flight", func() bool { return sink.hits.Load() == 3 })
	if status, _ := env.ownerAPI(t, "PATCH", "/api/remote-mcp", map[string]any{"enabled": false}); status != http.StatusOK {
		t.Fatal("switch off")
	}
	pollUntil(t, time.Second, "the delivery is cancelled", func() bool {
		_, ws := w.views()
		return ws[0].LastStatus == remoteDeliveryFailed && strings.Contains(ws[0].LastError, "cancelled")
	})
	release()
	if _, ws := w.views(); ws[0].State != "paused" {
		t.Fatalf("state while off: %s", ws[0].State)
	}
	w.publish(remoteEvent{Event: remoteEventTaskComment, TaskID: 3})
	time.Sleep(100 * time.Millisecond)
	if n := sink.hits.Load(); n != 3 {
		t.Fatalf("a watch fired while remote control was off: %d hits", n)
	}
	env.ownerAPI(t, "PATCH", "/api/remote-mcp", map[string]any{"enabled": true})
	w.publish(remoteEvent{Event: remoteEventTaskComment, TaskID: 4})
	pollUntil(t, 3*time.Second, "fires again once back on", func() bool { return len(sink.deliveries()) == 2 })
}

// Retries 5xx with backoff, stops on a final 4xx, and records each result.
func TestRemoteWatchDeliveryRetriesAndRecordsResult(t *testing.T) {
	env, sink := newWatchEnv(t, newMockProvider(simpleResponseHandler("ok")))
	fastWebhookRetries(t)
	id, _ := env.createToken(t, "Script")
	ident := remoteIdentity{ClientID: id, Name: "Script"}
	w := env.rm.watches
	if _, err := w.addWebhook(remoteWebhookInput{URL: sink.srv.URL}, ident); err != nil {
		t.Fatal(err)
	}
	if _, err := w.createWatch(remoteWatchInput{Events: []string{remoteEventForYouNews}}, ident); err != nil {
		t.Fatal(err)
	}
	sink.status.Store(http.StatusBadGateway)
	w.publish(remoteEvent{Event: remoteEventForYouNews, ItemID: "n1"})
	pollUntil(t, 3*time.Second, "three attempts then failed", func() bool {
		_, ws := w.views()
		return ws[0].LastStatus == remoteDeliveryFailed
	})
	if n := sink.hits.Load(); n != 3 {
		t.Fatalf("%d attempts on 502, want 3", n)
	}
	hooks, _ := w.views()
	if hooks[0].LastCode != http.StatusBadGateway || !strings.Contains(hooks[0].LastError, "502") {
		t.Fatalf("webhook result: %+v", hooks[0])
	}
	sink.status.Store(http.StatusForbidden)
	w.publish(remoteEvent{Event: remoteEventForYouNews, ItemID: "n2"})
	pollUntil(t, 3*time.Second, "a 403 is final", func() bool { return sink.hits.Load() == 4 })
	time.Sleep(50 * time.Millisecond)
	if n := sink.hits.Load(); n != 4 {
		t.Fatalf("a 403 was retried: %d hits", n)
	}
	sink.status.Store(0)
	res, err := w.test(context.Background(), "", hooks[0].ID, "")
	if err != nil || !res.OK || res.Status != http.StatusOK {
		t.Fatalf("test: %+v %v", res, err)
	}
	var p remoteWebhookPayload
	got := sink.deliveries()
	if err := json.Unmarshal(got[len(got)-1].body, &p); err != nil || !p.Test || p.Event != remoteEventTest {
		t.Fatalf("test payload: %s", got[len(got)-1].body)
	}
}

// A rule with a ttl stops firing once past it; filters narrow what matches.
func TestRemoteWatchFiltersAndTTL(t *testing.T) {
	w, err := openRemoteWatches(filepath.Join(t.TempDir(), remoteWatchFile), func(string) bool { return true }, func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	w.now = func() time.Time { return now }
	w.allowPrivate = true
	ident := remoteIdentity{ClientID: "rc_1", Name: "Script"}
	if _, err := w.addWebhook(remoteWebhookInput{URL: "https://127.0.0.1/"}, ident); err != nil {
		t.Fatal(err)
	}
	if _, err := w.createWatch(remoteWatchInput{Events: []string{remoteEventTaskDone}, SessionID: "s1"}, ident); err == nil {
		t.Fatal("session_id accepted on a task watch")
	}
	if _, err := w.createWatch(remoteWatchInput{Events: []string{"session.exploded"}}, ident); err == nil {
		t.Fatal("unknown event accepted")
	}
	if _, err := w.createWatch(remoteWatchInput{Events: []string{remoteEventSessionDone}, OwnerID: "o1", TTL: time.Hour}, ident); err != nil {
		t.Fatal(err)
	}
	w.publish(remoteEvent{Event: remoteEventSessionDone, SessionID: "s1", OwnerID: "o2"})
	w.publish(remoteEvent{Event: remoteEventSessionFailed, SessionID: "s1", OwnerID: "o1"})
	if n := len(w.queue); n != 0 {
		t.Fatalf("non-matching events queued: %d", n)
	}
	w.publish(remoteEvent{Event: remoteEventSessionDone, SessionID: "s1", OwnerID: "o1"})
	if n := len(w.queue); n != 1 {
		t.Fatalf("matching event queued %d", n)
	}
	// Something that appeared before the rule never fires it.
	w.publish(remoteEvent{Event: remoteEventSessionDone, OwnerID: "o1", since: now.Add(-time.Minute)})
	if n := len(w.queue); n != 1 {
		t.Fatalf("an older item fired the rule: %d", n)
	}
	now = now.Add(2 * time.Hour)
	w.publish(remoteEvent{Event: remoteEventSessionDone, SessionID: "s1", OwnerID: "o1"})
	if n := len(w.queue); n != 1 {
		t.Fatalf("an expired watch fired: %d", n)
	}
	if _, ws := w.views(); ws[0].State != "expired" {
		t.Fatalf("state: %s", ws[0].State)
	}
	for _, tc := range []struct {
		in string
		ok bool
	}{{"30m", true}, {"7d", true}, {"3600", true}, {"10s", false}, {"365d", false}, {"soon", false}} {
		if _, err := parseWatchTTL(tc.in); (err == nil) != tc.ok {
			t.Errorf("ttl %q: %v", tc.in, err)
		}
	}
}

func TestRemoteAuditRotatesBySize(t *testing.T) {
	orig := remoteAuditMaxBytes
	remoteAuditMaxBytes = 2 << 10
	t.Cleanup(func() { remoteAuditMaxBytes = orig })
	path := filepath.Join(t.TempDir(), remoteMCPAuditFile)
	a := openRemoteAudit(path, time.Now())
	for i := range 200 {
		a.record(remoteAuditEntry{At: time.Now(), ClientID: "rc_1", Client: "Script", Tool: "tasks", Action: "list", Target: fmt.Sprintf("task_id=%d", i), OK: true})
	}
	cur, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.Stat(path + ".1")
	if err != nil {
		t.Fatalf("no rotated copy: %v", err)
	}
	if cur.Size() > remoteAuditMaxBytes || old.Size() > remoteAuditMaxBytes {
		t.Fatalf("sizes %d and %d exceed the %d cap", cur.Size(), old.Size(), remoteAuditMaxBytes)
	}
	if cur.Mode().Perm() != 0o600 || old.Mode().Perm() != 0o600 {
		t.Fatalf("modes %v %v", cur.Mode(), old.Mode())
	}
	// The newest entry is in the live file and Settings still lists it.
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "task_id=199") || a.latest()[0].Target != "task_id=199" {
		t.Fatal("the newest entry is missing")
	}
	// Reopening reads the bounded live file and keeps appending to it.
	b := openRemoteAudit(path, time.Now())
	b.record(remoteAuditEntry{At: time.Now(), Tool: "overview", OK: true})
	if fi, _ := os.Stat(path); fi.Size() > remoteAuditMaxBytes {
		t.Fatalf("after reopen: %d", fi.Size())
	}
}
