package serve

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/core"
)

type remoteMCPEnv struct {
	mgr    *Manager
	rm     *RemoteMCP
	api    *httptest.Server // the main Serve listener (UI + /api)
	remote *httptest.Server // the dedicated remote MCP listener
	dir    string
}

func newRemoteMCPEnv(t *testing.T, provider core.Provider) *remoteMCPEnv {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	mgr := newTestManager(t, ctx, provider)
	dir := t.TempDir()
	rm, err := NewRemoteMCP(&core.RemoteMCPConfig{Enabled: true, Listen: "127.0.0.1:0"}, dir)
	if err != nil || rm == nil {
		t.Fatalf("NewRemoteMCP: %v %v", rm, err)
	}
	api := httptest.NewServer(NewServer(mgr, WithRemoteMCP(rm)))
	t.Cleanup(api.Close)
	remote := httptest.NewServer(rm.Handler())
	t.Cleanup(remote.Close)
	t.Cleanup(rm.Close)
	return &remoteMCPEnv{mgr: mgr, rm: rm, api: api, remote: remote, dir: dir}
}

// ownerAPI calls the main listener as the user's browser does.
func (e *remoteMCPEnv) ownerAPI(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		r = strings.NewReader(string(raw))
	}
	req, _ := http.NewRequest(method, e.api.URL+path, r)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Moa-Request", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func (e *remoteMCPEnv) createToken(t *testing.T, name string) (string, string) {
	t.Helper()
	status, body := e.ownerAPI(t, http.MethodPost, "/api/remote-mcp/tokens", map[string]any{"name": name})
	if status != http.StatusCreated {
		t.Fatalf("create token: %d %s", status, body)
	}
	var out struct {
		Client remoteClientView `json:"client"`
		Token  string           `json:"token"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Token == "" {
		t.Fatalf("create token body: %s", body)
	}
	return out.Client.ID, out.Token
}

func (e *remoteMCPEnv) client(t *testing.T, token string) *sdkmcp.ClientSession {
	t.Helper()
	c := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test-remote", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cs, err := c.Connect(ctx, &sdkmcp.StreamableClientTransport{
		Endpoint:             e.remote.URL + "/mcp",
		HTTPClient:           &http.Client{Transport: bearerTransport{token: token}},
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func callTool(t *testing.T, cs *sdkmcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*sdkmcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String(), res.IsError
}

func mustTool(t *testing.T, cs *sdkmcp.ClientSession, name string, args map[string]any) string {
	t.Helper()
	text, isErr := callTool(t, cs, name, args)
	if isErr {
		t.Fatalf("%s %v failed: %s", name, args, text)
	}
	return text
}

func rawStatus(t *testing.T, method, url, token string, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

const mcpInitBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"x","version":"1"}}}`

// The dedicated listener is not a second door into moa: the UI, the API and
// the WebSocket answer 404 there, with or without a valid token.
func TestRemoteMCPListenerServesOnlyMCPAndOAuth(t *testing.T) {
	env := newRemoteMCPEnv(t, newMockProvider(simpleResponseHandler("ok")))
	_, token := env.createToken(t, "Script")
	for _, tc := range []struct{ method, path string }{
		{"GET", "/"}, {"GET", "/index.html"}, {"GET", "/api/sessions"}, {"GET", "/api/settings"},
		{"POST", "/api/sessions"}, {"GET", "/api/sessions/x/ws"}, {"GET", "/api/remote-mcp"},
		{"POST", "/api/remote-mcp/tokens"}, {"GET", "/api/tasks"}, {"POST", "/hooks/a/b"},
		{"POST", "/api/automation/runs"}, {"GET", "/mcp/extra"}, {"GET", "/.well-known/openid-configuration"},
	} {
		for _, tok := range []string{"", token} {
			if resp := rawStatus(t, tc.method, env.remote.URL+tc.path, tok, "{}"); resp.StatusCode != http.StatusNotFound {
				t.Errorf("%s %s (token=%v) = %d, want 404", tc.method, tc.path, tok != "", resp.StatusCode)
			}
		}
	}
	for _, p := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-authorization-server"} {
		if resp := rawStatus(t, "GET", env.remote.URL+p, "", ""); resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", p, resp.StatusCode)
		}
	}
}

func TestRemoteMCPRequiresAToken(t *testing.T) {
	env := newRemoteMCPEnv(t, newMockProvider(simpleResponseHandler("ok")))
	resp := rawStatus(t, "POST", env.remote.URL+"/mcp", "", mcpInitBody)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: %d, want 401", resp.StatusCode)
	}
	if h := resp.Header.Get("WWW-Authenticate"); !strings.Contains(h, `resource_metadata="`+env.remote.URL+`/.well-known/oauth-protected-resource/mcp"`) {
		t.Fatalf("WWW-Authenticate = %q", h)
	}
	if resp := rawStatus(t, "POST", env.remote.URL+"/mcp", "moa_pat_forged", mcpInitBody); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("forged token: %d, want 401", resp.StatusCode)
	}
	_, token := env.createToken(t, "Script")
	if resp := rawStatus(t, "POST", env.remote.URL+"/mcp", token, mcpInitBody); resp.StatusCode != http.StatusOK {
		t.Fatalf("valid token: %d, want 200", resp.StatusCode)
	}
}

// Revoking a client, or switching remote control off, refuses its very next
// request; the switch leaves personal tokens intact for when it comes back on.
func TestRemoteMCPRevocationCutsTheNextRequest(t *testing.T) {
	env := newRemoteMCPEnv(t, newMockProvider(simpleResponseHandler("ok")))
	id, token := env.createToken(t, "Script")
	_, other := env.createToken(t, "Other")
	ok := func(tok string) int {
		return rawStatus(t, "POST", env.remote.URL+"/mcp", tok, mcpInitBody).StatusCode
	}
	if got := ok(token); got != http.StatusOK {
		t.Fatalf("before: %d", got)
	}
	if status, body := env.ownerAPI(t, "PATCH", "/api/remote-mcp", map[string]any{"enabled": false}); status != http.StatusOK {
		t.Fatalf("switch off: %d %s", status, body)
	}
	if got := ok(token); got != http.StatusUnauthorized {
		t.Fatalf("switch off: %d, want 401", got)
	}
	env.ownerAPI(t, "PATCH", "/api/remote-mcp", map[string]any{"enabled": true})
	if got := ok(token); got != http.StatusOK {
		t.Fatalf("switch back on: %d", got)
	}
	if status, _ := env.ownerAPI(t, "POST", "/api/remote-mcp/clients/"+id+"/revoke", nil); status != http.StatusNoContent {
		t.Fatalf("revoke: %d", status)
	}
	if got := ok(token); got != http.StatusUnauthorized {
		t.Fatalf("after revoke: %d, want 401", got)
	}
	if got := ok(other); got != http.StatusOK {
		t.Fatalf("revoking one client cut another: %d", got)
	}
	// And it holds across a restart: the store is reread from disk.
	reopened, err := NewRemoteMCP(&core.RemoteMCPConfig{Enabled: true}, env.dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, valid := reopened.store.verify(token); valid {
		t.Fatal("a revoked token came back after reopening the store")
	}
	if _, valid := reopened.store.verify(other); !valid {
		t.Fatal("a live token was lost after reopening the store")
	}
}

// A call already in flight is cancelled the moment its client is revoked.
func TestRemoteMCPRevocationCancelsInFlightCalls(t *testing.T) {
	env := newRemoteMCPEnv(t, newMockProvider(simpleResponseHandler("ok")))
	id, token := env.createToken(t, "Script")
	started := make(chan struct{})
	done := make(chan error, 1)
	h := env.rm.requireToken(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		done <- r.Context().Err()
	}))
	go func() {
		req := httptest.NewRequest("POST", "/mcp", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		h.ServeHTTP(httptest.NewRecorder(), req)
	}()
	<-started
	if err := env.rm.store.revoke(id); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("in-flight call not cancelled")
		}
	case <-time.After(time.Second):
		t.Fatal("in-flight call still running 1s after revocation")
	}
}

// Only hashes reach the disk, in a file only the user can read.
func TestRemoteMCPStoreKeepsOnlyHashes(t *testing.T) {
	env := newRemoteMCPEnv(t, newMockProvider(simpleResponseHandler("ok")))
	_, token := env.createToken(t, "Script")
	path := filepath.Join(env.dir, remoteMCPStoreFile)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("store mode = %v, want 0600", info.Mode().Perm())
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), token) || !strings.Contains(string(data), hashRemoteToken(token)) {
		t.Fatal("the store holds the raw token, or not its hash")
	}
}

type oauthClient struct {
	id, redirect, verifier, challenge string
}

func registerOAuth(t *testing.T, env *remoteMCPEnv, name string) oauthClient {
	t.Helper()
	resp := rawStatus(t, "POST", env.remote.URL+"/oauth/register", "",
		`{"client_name":"`+name+`","redirect_uris":["https://client.example/callback"]}`)
	if resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("register: %d %s", resp.StatusCode, body)
	}
	var reg struct {
		ClientID string `json:"client_id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&reg)
	verifier := strings.Repeat("v", 50)
	return oauthClient{id: reg.ClientID, redirect: "https://client.example/callback", verifier: verifier, challenge: pkceS256(verifier)}
}

func (c oauthClient) authorizeURL(base string, extra url.Values) string {
	q := url.Values{
		"response_type": {"code"}, "client_id": {c.id}, "redirect_uri": {c.redirect},
		"code_challenge": {c.challenge}, "code_challenge_method": {"S256"}, "state": {"st8"},
	}
	for k, v := range extra {
		q[k] = v
	}
	return base + "/oauth/authorize?" + q.Encode()
}

// authorizeAndApprove runs the browser leg: the page shows a code, the user
// types it in Settings, and the waiting page sends back a code.
func authorizeAndApprove(t *testing.T, env *remoteMCPEnv, c oauthClient) string {
	t.Helper()
	resp := rawStatus(t, "GET", c.authorizeURL(env.remote.URL, nil), "", "")
	page, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authorize: %d %s", resp.StatusCode, page)
	}
	code := regexp.MustCompile(`<code>([^<]+)</code>`).FindStringSubmatch(string(page))
	reqID := regexp.MustCompile(`request=([^"&]+)`).FindStringSubmatch(string(page))
	if code == nil || reqID == nil {
		t.Fatalf("page without code or request: %s", page)
	}
	// Settings never lists requests: there is nothing a stranger can get
	// the user to tap.
	if _, body := env.ownerAPI(t, "GET", "/api/remote-mcp", nil); strings.Contains(string(body), code[1]) {
		t.Fatalf("status exposes the pending code: %s", body)
	}
	// Step one shows who asks and where it returns, and approves nothing.
	if status, body := env.ownerAPI(t, "POST", "/api/remote-mcp/authorizations/approve", map[string]any{"code": strings.ToLower(code[1])}); status != http.StatusOK || !strings.Contains(string(body), `"redirect_host":"client.example"`) || !strings.Contains(string(body), `"approved":false`) {
		t.Fatalf("lookup: %d %s", status, body)
	}
	id, _ := url.QueryUnescape(reqID[1])
	if resp := rawStatus(t, "GET", env.remote.URL+"/oauth/authorize/wait?request="+url.QueryEscape(id), "", ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("a lookup approved the request: %d", resp.StatusCode)
	}
	if status, body := env.ownerAPI(t, "POST", "/api/remote-mcp/authorizations/approve", map[string]any{"code": code[1], "confirm": true}); status != http.StatusOK {
		t.Fatalf("approve: %d %s", status, body)
	}
	wait := rawStatus(t, "GET", env.remote.URL+"/oauth/authorize/wait?request="+url.QueryEscape(id), "", "")
	if wait.StatusCode != http.StatusFound {
		t.Fatalf("wait after approval: %d", wait.StatusCode)
	}
	loc, _ := url.Parse(wait.Header.Get("Location"))
	if loc.Host != "client.example" || loc.Query().Get("state") != "st8" || loc.Query().Get("code") == "" {
		t.Fatalf("redirect = %s", loc)
	}
	return loc.Query().Get("code")
}

func tokenRequest(t *testing.T, env *remoteMCPEnv, form url.Values) (int, map[string]any) {
	t.Helper()
	resp, err := http.PostForm(env.remote.URL+"/oauth/token", form)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestRemoteMCPOAuthFlowWithRefreshRotation(t *testing.T) {
	env := newRemoteMCPEnv(t, newMockProvider(simpleResponseHandler("ok")))
	c := registerOAuth(t, env, "Grok Bot")
	// Registration alone grants nothing and lists nothing.
	if clients := env.rm.store.approvedClients(); len(clients) != 0 {
		t.Fatalf("an unapproved registration is listed: %+v", clients)
	}
	code := authorizeAndApprove(t, env, c)
	status, tok := tokenRequest(t, env, url.Values{"grant_type": {"authorization_code"}, "code": {code},
		"redirect_uri": {c.redirect}, "client_id": {c.id}, "code_verifier": {c.verifier}})
	if status != 200 {
		t.Fatalf("token: %d %v", status, tok)
	}
	access, refresh := tok["access_token"].(string), tok["refresh_token"].(string)
	if rawStatus(t, "POST", env.remote.URL+"/mcp", access, mcpInitBody).StatusCode != http.StatusOK {
		t.Fatal("access token refused")
	}
	if rawStatus(t, "POST", env.remote.URL+"/mcp", refresh, mcpInitBody).StatusCode != http.StatusUnauthorized {
		t.Fatal("a refresh token was accepted as an access token")
	}
	// The code was single use.
	if status, _ := tokenRequest(t, env, url.Values{"grant_type": {"authorization_code"}, "code": {code},
		"redirect_uri": {c.redirect}, "client_id": {c.id}, "code_verifier": {c.verifier}}); status != http.StatusBadRequest {
		t.Fatalf("code reuse: %d", status)
	}
	status, rotated := tokenRequest(t, env, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {c.id}})
	if status != 200 || rotated["refresh_token"] == refresh {
		t.Fatalf("refresh: %d %v", status, rotated)
	}
	newAccess := rotated["access_token"].(string)
	if rawStatus(t, "POST", env.remote.URL+"/mcp", newAccess, mcpInitBody).StatusCode != http.StatusOK {
		t.Fatal("rotated access token refused")
	}
	// Replaying the spent refresh token means a copy leaked: the client goes.
	if status, _ := tokenRequest(t, env, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {c.id}}); status != http.StatusBadRequest {
		t.Fatalf("refresh replay: %d", status)
	}
	if rawStatus(t, "POST", env.remote.URL+"/mcp", newAccess, mcpInitBody).StatusCode != http.StatusUnauthorized {
		t.Fatal("a refresh replay did not revoke the client")
	}
}

func TestRemoteMCPPKCEIsEnforced(t *testing.T) {
	env := newRemoteMCPEnv(t, newMockProvider(simpleResponseHandler("ok")))
	c := registerOAuth(t, env, "Claude")
	for name, extra := range map[string]url.Values{
		"missing challenge": {"code_challenge": {""}},
		"plain method":      {"code_challenge_method": {"plain"}},
	} {
		// Refused on moa's page, never redirected before consent.
		resp := rawStatus(t, "GET", c.authorizeURL(env.remote.URL, extra), "", "")
		if resp.StatusCode != http.StatusBadRequest || resp.Header.Get("Location") != "" || len(env.rm.pending) != 0 {
			t.Errorf("%s: %d %q, want a 400 page and no pending request", name, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	// An unregistered redirect URI is refused on the page, never redirected to.
	resp := rawStatus(t, "GET", c.authorizeURL(env.remote.URL, url.Values{"redirect_uri": {"https://evil.example/cb"}}), "", "")
	if resp.StatusCode != http.StatusBadRequest || resp.Header.Get("Location") != "" {
		t.Fatalf("foreign redirect_uri: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	code := authorizeAndApprove(t, env, c)
	if status, out := tokenRequest(t, env, url.Values{"grant_type": {"authorization_code"}, "code": {code},
		"redirect_uri": {c.redirect}, "client_id": {c.id}, "code_verifier": {strings.Repeat("w", 50)}}); status != http.StatusBadRequest || out["error"] != "invalid_grant" {
		t.Fatalf("wrong verifier: %d %v", status, out)
	}
	// The failed attempt burned the code: the right verifier is now too late.
	if status, _ := tokenRequest(t, env, url.Values{"grant_type": {"authorization_code"}, "code": {code},
		"redirect_uri": {c.redirect}, "client_id": {c.id}, "code_verifier": {c.verifier}}); status != http.StatusBadRequest {
		t.Fatalf("code after a failed exchange: %d", status)
	}
}

// Only the code shown on the user's own page approves: a wrong code
// approves nothing, and the waiting page keeps waiting.
func TestRemoteMCPWrongCodeApprovesNothing(t *testing.T) {
	env := newRemoteMCPEnv(t, newMockProvider(simpleResponseHandler("ok")))
	c := registerOAuth(t, env, "Stranger")
	page, _ := io.ReadAll(rawStatus(t, "GET", c.authorizeURL(env.remote.URL, nil), "", "").Body)
	if status, _ := env.ownerAPI(t, "POST", "/api/remote-mcp/authorizations/approve", map[string]any{"code": "STRA-ZZZZ", "confirm": true}); status != http.StatusNotFound {
		t.Fatalf("wrong code: %d, want 404", status)
	}
	reqID := regexp.MustCompile(`request=([^"&]+)`).FindStringSubmatch(string(page))
	id, _ := url.QueryUnescape(reqID[1])
	if resp := rawStatus(t, "GET", env.remote.URL+"/oauth/authorize/wait?request="+url.QueryEscape(id), "", ""); resp.StatusCode != http.StatusOK || resp.Header.Get("Location") != "" {
		t.Fatalf("wait after a wrong code: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

// A tool can never reach the owner-admin routes (credentials, devices,
// providers, remote MCP itself), even though it dispatches in process.
func TestRemoteMCPIdentityCannotReachOwnerAdminRoutes(t *testing.T) {
	env := newRemoteMCPEnv(t, newMockProvider(simpleResponseHandler("ok")))
	call := &remoteCall{rm: env.rm, id: remoteIdentity{ClientID: "rc_x", Name: "Grok Bot"}, ctx: context.Background()}
	for _, p := range []string{"/api/remote-mcp/tokens", "/api/pulse/pairings"} {
		_, err := call.post(p, map[string]any{"name": "escalate"})
		if se, ok := err.(*remoteStatusError); !ok || se.status != http.StatusForbidden {
			t.Errorf("POST %s via mcp: %v, want 403", p, err)
		}
	}
	if len(env.rm.store.approvedClients()) != 0 {
		t.Fatal("a remote identity minted a token")
	}
}

// End to end over Streamable HTTP: the remote agent finds a requires_tap
// question in For you and answers it; the session records the user as the
// answerer, via this client.
func TestRemoteMCPAnswersRequiresTapAsUserViaClient(t *testing.T) {
	pinAsyncAskUser(t)
	env := newRemoteMCPEnv(t, f1bisTapProvider{})
	sess, err := env.mgr.CreateSession(CreateOpts{CWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, token := env.createToken(t, "Grok Bot")
	cs := env.client(t, token)
	mustTool(t, cs, "session_act", map[string]any{"action": "send", "session_id": sess.ID, "text": "ask me"})
	ask := waitPendingAsk(t, sess)
	if !ask.RequiresTap {
		t.Fatal("fixture question lost requires_tap")
	}
	var fy struct {
		Items []ForYouItem `json:"items"`
	}
	pollUntil(t, 5*time.Second, "question in For you", func() bool {
		_ = json.Unmarshal([]byte(mustTool(t, cs, "for_you", map[string]any{})), &fy)
		for _, it := range fy.Items {
			if it.Kind == "question" && it.ID == ask.ID && it.RequiresTap {
				return true
			}
		}
		return false
	})
	mustTool(t, cs, "answer_question", map[string]any{"session_id": sess.ID, "question_id": ask.ID, "answers": []any{"Yes, deploy"}})
	got := f1bisRecordedReply(t, sess, ask.ID)
	want := askuser.Responder{Kind: askuser.ResponderUser, Via: "mcp:Grok Bot"}
	if got.responder != want || !reflect.DeepEqual(got.answers, []string{"Yes, deploy"}) {
		t.Fatalf("recorded %+v, want %+v answering %q", got, want, "Yes, deploy")
	}
	// The audit names the client and the question, never the answer.
	data, _ := os.ReadFile(filepath.Join(env.dir, remoteMCPAuditFile))
	if !strings.Contains(string(data), `"tool":"answer_question"`) || !strings.Contains(string(data), "question_id="+ask.ID) ||
		!strings.Contains(string(data), `"client":"Grok Bot"`) || strings.Contains(string(data), "Yes, deploy") || strings.Contains(string(data), "ask me") {
		t.Fatalf("audit log:\n%s", data)
	}
}

func TestRemoteMCPToolsEndToEnd(t *testing.T) {
	env := newRemoteMCPEnv(t, newMockProvider(simpleResponseHandler("done")))
	root := t.TempDir()
	ownerInfo, _ := ownerWithSession(t, env.mgr, root, "Acme")
	_, token := env.createToken(t, "Claude")
	cs := env.client(t, token)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	list, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range list.Tools {
		if tool.Name == "book" {
			raw, err := json.Marshal(tool.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
			var schema antigravityMCPSchema
			if err := json.Unmarshal(raw, &schema); err != nil {
				t.Fatal(err)
			}
			checkBookSchema(t, schema)
		}
		names = append(names, tool.Name)
		if tool.Annotations == nil || tool.Annotations.DestructiveHint == nil {
			t.Errorf("%s has no annotations", tool.Name)
		}
	}
	sort.Strings(names)
	want := []string{"answer_question", "book", "for_you", "overview", "owner_threads", "owners", "resolve_permission", "session_act", "session_read", "tasks", "watch"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("tools = %v, want %v", names, want)
	}

	ov := mustTool(t, cs, "overview", nil)
	if !strings.Contains(ov, ownerInfo.SessionID) || !strings.Contains(ov, `"for_you"`) {
		t.Fatalf("overview misses the owner conversation or For you: %s", ov)
	}

	created := mustTool(t, cs, "session_act", map[string]any{"action": "create", "cwd": root, "text": "hello from remote"})
	var c struct {
		Session struct {
			ID string `json:"id"`
		} `json:"session"`
	}
	if err := json.Unmarshal([]byte(created), &c); err != nil || c.Session.ID == "" {
		t.Fatalf("create: %s", created)
	}
	sess, _ := env.mgr.Get(c.Session.ID)
	pollUntil(t, 5*time.Second, "the run settles", func() bool { return sess.runtime.Context().ActiveRunContext() == nil })
	msgs := mustTool(t, cs, "session_read", map[string]any{"action": "messages", "session_id": c.Session.ID, "limit": 20})
	if !strings.Contains(msgs, "hello from remote") {
		t.Fatalf("messages: %s", msgs)
	}
	// Cross-session search needs the recall index this test server lacks;
	// search inside one session runs on its transcript.
	if text := mustTool(t, cs, "session_read", map[string]any{"action": "search", "session_id": c.Session.ID, "q": "hello"}); !strings.Contains(text, "hello") {
		t.Fatalf("search: %s", text)
	}
	mustTool(t, cs, "session_act", map[string]any{"action": "configure", "session_id": c.Session.ID, "thinking": "low"})
	if info, _ := env.mgr.Get(c.Session.ID); env.mgr.sessionInfo(info).Thinking != "low" {
		t.Fatal("configure did not change thinking")
	}

	task := mustTool(t, cs, "tasks", map[string]any{"action": "create", "title": "Check the release notes", "place": "agent", "assignee_session_id": c.Session.ID})
	var rec struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal([]byte(task), &rec); err != nil || rec.ID == 0 {
		t.Fatalf("task create: %s", task)
	}
	mustTool(t, cs, "tasks", map[string]any{"action": "comment", "task_id": rec.ID, "body": "on it"})
	mustTool(t, cs, "tasks", map[string]any{"action": "done", "task_id": rec.ID, "completion_note": "read"})
	got, err := env.mgr.tasks.Get(context.Background(), rec.ID)
	if err != nil || got.Status != "done" {
		t.Fatalf("task after done: %+v %v", got, err)
	}

	mustTool(t, cs, "owners", map[string]any{"action": "list"})
	mustTool(t, cs, "owner_threads", map[string]any{"action": "list", "owner_id": ownerInfo.ID})
	mustTool(t, cs, "book", map[string]any{"action": "write", "owner_id": ownerInfo.ID, "path": "PROJECT.md", "content": "# Acme\n\nRelease on Fridays."})
	mustTool(t, cs, "book", map[string]any{"action": "append", "owner_id": ownerInfo.ID, "path": "PROJECT.md", "content": "Deploy needs a tap."})
	if read := mustTool(t, cs, "book", map[string]any{"action": "read", "owner_id": ownerInfo.ID, "path": "PROJECT.md"}); !strings.Contains(read, "Fridays") || !strings.Contains(read, "Deploy needs a tap.") {
		t.Fatalf("book read: %s", read)
	}
	if hits := mustTool(t, cs, "book", map[string]any{"action": "search", "owner_id": ownerInfo.ID, "query": "fridays"}); !strings.Contains(hits, "PROJECT.md") {
		t.Fatalf("book search: %s", hits)
	}
	if out := mustTool(t, cs, "book", map[string]any{"action": "outline", "owner_id": ownerInfo.ID, "path": "PROJECT.md"}); !strings.Contains(out, "L1-L4 # Acme") {
		t.Fatalf("book outline: %s", out)
	}
	ranged := mustTool(t, cs, "book", map[string]any{"action": "read", "owner_id": ownerInfo.ID, "path": "PROJECT.md", "start_line": 3, "end_line": 3})
	if ranged != "Release on Fridays.\n" {
		t.Fatalf("book range read: %q", ranged)
	}
	// JSON-escaping this line would exceed the generic remote result limit.
	large := strings.Repeat("&", 64<<10)
	mustTool(t, cs, "book", map[string]any{"action": "write", "owner_id": ownerInfo.ID, "path": "PROJECT.md", "content": large})
	if got := mustTool(t, cs, "book", map[string]any{"action": "read", "owner_id": ownerInfo.ID, "path": "PROJECT.md", "end_line": 1}); got != large {
		t.Fatalf("remote range lost or expanded content: got %d bytes", len(got))
	}
	if text, isErr := callTool(t, cs, "book", map[string]any{"action": "read", "owner_id": ownerInfo.ID, "path": "PROJECT.md", "offset": 5, "start_line": 1}); !isErr {
		t.Fatalf("offset with start_line should conflict: %s", text)
	}
	// moa's own rules still apply: the rest of the book is the owner's record.
	if text, isErr := callTool(t, cs, "book", map[string]any{"action": "write", "owner_id": ownerInfo.ID, "path": "areas/x.md", "content": "x"}); !isErr {
		t.Fatalf("a non-PROJECT.md write succeeded: %s", text)
	}
	if text, isErr := callTool(t, cs, "session_act", map[string]any{"action": "explode"}); !isErr || !strings.Contains(text, "unknown action") {
		t.Fatalf("unknown action: %s", text)
	}

	st := env.rm.status()
	if len(st.Clients) != 1 || st.Clients[0].LastUsedAt == nil || st.Clients[0].LastAction == "" {
		t.Fatalf("last use not recorded: %+v", st.Clients)
	}
	if len(st.Activity) == 0 || st.Activity[0].Client != "Claude" {
		t.Fatalf("activity: %+v", st.Activity)
	}
}

// Two concurrent uses of one refresh token: exactly one rotates it.
func TestRemoteMCPRefreshRotationIsAtomic(t *testing.T) {
	dir := t.TempDir()
	store, err := openRemoteStore(filepath.Join(dir, remoteMCPStoreFile))
	if err != nil {
		t.Fatal(err)
	}
	c, err := store.registerOAuth("Client", []string{"https://c.example/cb"})
	if err != nil {
		t.Fatal(err)
	}
	_, refresh, err := store.issueOAuthTokens(c.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 8)
	for range 8 {
		go func() { _, _, err := store.issueOAuthTokens(c.ID, refresh); results <- err }()
	}
	ok := 0
	for range 8 {
		if <-results == nil {
			ok++
		}
	}
	if ok != 1 {
		t.Fatalf("%d concurrent refreshes succeeded, want exactly 1", ok)
	}
	// The losers replayed a spent token: by design that revokes the client.
	if _, found := store.oauthClient(c.ID); found {
		t.Fatal("a refresh replay did not revoke the client")
	}
}

// Unauthenticated registration is capped by refusal, not eviction.
func TestRemoteMCPRegistrationFloodIsRefused(t *testing.T) {
	env := newRemoteMCPEnv(t, newMockProvider(simpleResponseHandler("ok")))
	first := registerOAuth(t, env, "Mine")
	for range remoteMaxUnapproved - 1 {
		registerOAuth(t, env, "Flood")
	}
	resp := rawStatus(t, "POST", env.remote.URL+"/oauth/register", "", `{"client_name":"x","redirect_uris":["https://x.example/cb"]}`)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("registration past the cap: %d, want 429", resp.StatusCode)
	}
	if _, ok := env.rm.store.oauthClient(first.id); !ok {
		t.Fatal("the flood evicted a registration inside its approval window")
	}
	// Past the approval window the oldest makes room: a flood blocks new
	// connections for minutes, not a day.
	env.rm.store.now = func() time.Time { return time.Now().Add(remoteAuthPendingTTL + time.Minute) }
	if resp := rawStatus(t, "POST", env.remote.URL+"/oauth/register", "", `{"client_name":"y","redirect_uris":["https://y.example/cb"]}`); resp.StatusCode != http.StatusCreated {
		t.Fatalf("registration after the window: %d, want 201", resp.StatusCode)
	}
}

// A failed save leaves memory as the file is: a rotated refresh token is
// not burned by a write that did not happen.
func TestRemoteMCPFailedSaveKeepsState(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	store, err := openRemoteStore(filepath.Join(dir, remoteMCPStoreFile))
	if err != nil {
		t.Fatal(err)
	}
	c, _ := store.registerOAuth("Client", []string{"https://c.example/cb"})
	_, refresh, err := store.issueOAuthTokens(c.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.issueOAuthTokens(c.ID, refresh); err == nil {
		t.Fatal("rotation reported success without saving")
	}
	_ = os.Chmod(dir, 0o700)
	if _, _, err := store.issueOAuthTokens(c.ID, refresh); err != nil {
		t.Fatalf("the refresh token was burned by a failed save: %v", err)
	}
}

// readOnlyStoreDir makes the store's directory unwritable, so the atomic
// save (temp file + rename) fails while the file itself stays writable.
func readOnlyStoreDir(t *testing.T, dir string) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

// A revocation or switch-off whose save fails must not come back after a
// restart: the old file is cleared and moa reopens with remote control off.
func TestRemoteMCPFailedCutDoesNotResurrect(t *testing.T) {
	for _, tc := range []struct {
		name string
		cut  func(s *remoteStore, clientID, token string) error
	}{
		{"revoke", func(s *remoteStore, id, _ string) error { return s.revoke(id) }},
		{"revokeToken", func(s *remoteStore, _, tok string) error { return s.revokeToken(tok) }},
		{"switch off", func(s *remoteStore, _, _ string) error { return s.setEnabled(false) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, remoteMCPStoreFile)
			store, err := openRemoteStore(path)
			if err != nil {
				t.Fatal(err)
			}
			cancelled := make(chan string, 4)
			store.onRevoke = func(id string) { cancelled <- id }
			client, token, err := store.createBearer("Script")
			if err != nil {
				t.Fatal(err)
			}
			_, other, _ := store.createBearer("Other")
			readOnlyStoreDir(t, dir)

			if err := tc.cut(store, client.ID, token); !errors.Is(err, errRemoteCutWiped) {
				t.Fatalf("cut with an unwritable directory: %v, want errRemoteCutWiped", err)
			}
			if got := <-cancelled; got != "" {
				t.Fatalf("a cleared store cancelled only %q, want every call", got)
			}
			// Memory follows the disk: what Settings shows is what holds.
			for _, tok := range []string{token, other} {
				if _, ok := store.verify(tok); ok {
					t.Fatal("a token still works after the store was cleared")
				}
			}
			if store.enabled() {
				t.Fatal("Settings would show Remote control on after a cleared store")
			}

			reopened, err := openRemoteStore(path)
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			if _, ok := reopened.verify(token); ok {
				t.Fatal("the revoked token came back after a restart")
			}
			if reopened.enabled() {
				t.Fatal("remote control came back on after a restart")
			}
		})
	}
}

// When even clearing the file fails, the cut holds in memory and the error
// says plainly that a restart would undo it.
func TestRemoteMCPCutThatCannotBeSavedSaysSo(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, remoteMCPStoreFile)
	store, _ := openRemoteStore(path)
	client, token, _ := store.createBearer("Script")
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	readOnlyStoreDir(t, dir)
	err := store.revoke(client.ID)
	if !errors.Is(err, errRemoteCutNotSaved) || !strings.Contains(err.Error(), "until moa restarts") {
		t.Fatalf("revoke: %v, want errRemoteCutNotSaved", err)
	}
	if _, ok := store.verify(token); ok {
		t.Fatal("the cut does not hold in memory")
	}
}

// Settings gets the truth when the switch-off cannot be saved: 200, the
// switch off, and a warning, never a revert to on.
func TestRemoteMCPSwitchOffWarningShowsOff(t *testing.T) {
	env := newRemoteMCPEnv(t, newMockProvider(simpleResponseHandler("ok")))
	env.createToken(t, "Script")
	readOnlyStoreDir(t, env.dir)
	status, body := env.ownerAPI(t, "PATCH", "/api/remote-mcp", map[string]any{"enabled": false})
	var got struct {
		Enabled bool   `json:"enabled"`
		Warning string `json:"warning"`
	}
	if err := json.Unmarshal(body, &got); err != nil || status != http.StatusOK || got.Enabled || got.Warning == "" {
		t.Fatalf("switch off with a failed save: %d %s", status, body)
	}
}

// RFC 7009: revoking a refresh token also kills the client's access tokens
// and its calls in flight.
func TestRemoteMCPRevokeEndpointKillsAccessTokens(t *testing.T) {
	env := newRemoteMCPEnv(t, newMockProvider(simpleResponseHandler("ok")))
	c := registerOAuth(t, env, "Claude")
	code := authorizeAndApprove(t, env, c)
	_, tok := tokenRequest(t, env, url.Values{"grant_type": {"authorization_code"}, "code": {code},
		"redirect_uri": {c.redirect}, "client_id": {c.id}, "code_verifier": {c.verifier}})
	access, refresh := tok["access_token"].(string), tok["refresh_token"].(string)

	started := make(chan struct{})
	done := make(chan error, 1)
	h := env.rm.requireToken(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		done <- r.Context().Err()
	}))
	go func() {
		req := httptest.NewRequest("POST", "/mcp", nil)
		req.Header.Set("Authorization", "Bearer "+access)
		h.ServeHTTP(httptest.NewRecorder(), req)
	}()
	<-started

	resp, err := http.PostForm(env.remote.URL+"/oauth/revoke", url.Values{"token": {refresh}})
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke: %v %v", resp, err)
	}
	_ = resp.Body.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the client's call in flight survived revoking its refresh token")
	}
	if rawStatus(t, "POST", env.remote.URL+"/mcp", access, mcpInitBody).StatusCode != http.StatusUnauthorized {
		t.Fatal("the access token still works after its refresh token was revoked")
	}
}
