package serve

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/history"
	"github.com/e-aleixandre/moa/pkg/session"
)

func searchGET(t *testing.T, h http.Handler, path string, params url.Values) (int, []byte) {
	t.Helper()
	target := path
	if len(params) > 0 {
		target += "?" + params.Encode()
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost"+target, nil))
	return rec.Code, rec.Body.Bytes()
}

func decodeSearch(t *testing.T, body []byte) searchResponse {
	t.Helper()
	var out searchResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return out
}

func matchSnippets(r searchResponse) string {
	var parts []string
	for _, m := range r.Matches {
		parts = append(parts, m.Snippet)
	}
	return strings.Join(parts, " | ")
}

// say sends text and waits for the reply, so each turn is two transcript
// messages (the user's and the assistant's fixed reply).
func say(t *testing.T, mgr *Manager, id, text string) {
	t.Helper()
	sess, _ := mgr.Get(id)
	before := len(sess.History())
	if _, _, _, err := mgr.Send(id, text, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 10*time.Second, "reply", func() bool {
		return sess.info().State == StateIdle && len(sess.History()) >= before+2
	})
}

func searchManager(t *testing.T, base string) *Manager {
	t.Helper()
	cfg := core.MoaConfig{DisableSandbox: true, AutoTitleModel: "off", SessionBriefModel: "off"}
	prov := &scriptedProvider{fn: func(core.Request) <-chan core.AssistantEvent {
		return simpleResponse("Noted, the tamarind plan is ready")
	}}
	return startTestManager(t, context.Background(), ManagerConfig{
		ProviderFactory: func(core.Model) (core.Provider, error) {
			return prov, nil
		},
		DefaultModel:   core.Model{ID: "claude-haiku-4-5-20251001", Provider: "anthropic"},
		WorkspaceRoot:  t.TempDir(),
		MoaCfg:         cfg,
		ConfigLoader:   isolatedTestConfigLoader(t, cfg),
		SessionBaseDir: base,
		SchedulePath:   filepath.Join(t.TempDir(), "schedules.json"),
	})
}

func TestSessionSearch_FoldsAccentsCaseAndPhrases(t *testing.T) {
	mgr := searchManager(t, t.TempDir())
	sess, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	say(t, mgr, sess.ID, "Quiero un Café bien cargado")
	say(t, mgr, sess.ID, "El CAFÉ de la oficina es malo")
	say(t, mgr, sess.ID, "mejor un té verde")
	h := NewServer(mgr)
	path := "/api/sessions/" + sess.ID + "/search"

	code, body := searchGET(t, h, path, url.Values{"q": {"cafe"}})
	res := decodeSearch(t, body)
	if code != 200 || res.Total != 2 || len(res.Matches) != 2 || res.HasMore {
		t.Fatalf("cafe: %d %s", code, body)
	}
	if !strings.Contains(res.Matches[0].Snippet, "CAFÉ") || !strings.Contains(res.Matches[1].Snippet, "Café") {
		t.Fatalf("not newest first: %s", matchSnippets(res))
	}
	for _, m := range res.Matches {
		if m.ID == "" || m.Role != "user" || m.Timestamp == 0 || m.BeforeCompact || m.Author != "" {
			t.Fatalf("unexpected match: %+v", m)
		}
	}

	_, body = searchGET(t, h, path, url.Values{"q": {`"cafe de la"`}})
	if res = decodeSearch(t, body); len(res.Matches) != 1 || res.Matches[0].Role != "user" {
		t.Fatalf("phrase: %s", body)
	}
	_, body = searchGET(t, h, path, url.Values{"q": {`"cafe cargado"`}})
	if res = decodeSearch(t, body); len(res.Matches) != 0 || !strings.Contains(string(body), `"matches":[]`) {
		t.Fatalf("non-contiguous phrase matched, or matches is not []: %s", body)
	}
	// The assistant's replies are searched too.
	_, body = searchGET(t, h, path, url.Values{"q": {"TAMARIND"}})
	if res = decodeSearch(t, body); res.Total != 3 || res.Matches[0].Role != "assistant" {
		t.Fatalf("assistant replies: %s", body)
	}
}

func TestSessionSearch_LimitTotalAndHasMore(t *testing.T) {
	mgr := searchManager(t, t.TempDir())
	sess, _ := mgr.CreateSession(CreateOpts{})
	for _, w := range []string{"one", "two", "three"} {
		say(t, mgr, sess.ID, "walnut "+w)
	}
	h := NewServer(mgr)
	_, body := searchGET(t, h, "/api/sessions/"+sess.ID+"/search", url.Values{"q": {"walnut"}, "limit": {"2"}})
	res := decodeSearch(t, body)
	if res.Total != 3 || len(res.Matches) != 2 || !res.HasMore {
		t.Fatalf("limit: %s", body)
	}
	if !strings.Contains(res.Matches[0].Snippet, "three") || !strings.Contains(res.Matches[1].Snippet, "two") {
		t.Fatalf("the newest two, newest first, expected: %s", matchSnippets(res))
	}
}

func TestSessionSearch_ValidationAndUnknownSession(t *testing.T) {
	mgr := searchManager(t, t.TempDir())
	sess, _ := mgr.CreateSession(CreateOpts{})
	h := NewServer(mgr)
	path := "/api/sessions/" + sess.ID + "/search"
	for name, tc := range map[string]struct {
		path   string
		params url.Values
		want   int
	}{
		"missing q":      {path, nil, 400},
		"blank q":        {path, url.Values{"q": {"   "}}, 400},
		"overlong q":     {path, url.Values{"q": {strings.Repeat("a", history.MaxQueryBytes+1)}}, 400},
		"limit zero":     {path, url.Values{"q": {"x"}, "limit": {"0"}}, 400},
		"limit too big":  {path, url.Values{"q": {"x"}, "limit": {"51"}}, 400},
		"limit not int":  {path, url.Values{"q": {"x"}, "limit": {"many"}}, 400},
		"unknown":        {"/api/sessions/nope/search", url.Values{"q": {"x"}}, 404},
		"around no id":   {path + "/around", nil, 400},
		"around unknown": {"/api/sessions/nope/search/around", url.Values{"id": {"m"}}, 404},
		"around bad msg": {path + "/around", url.Values{"id": {"nope"}}, 404},
		"around bad win": {path + "/around", url.Values{"id": {"nope"}, "before": {"-1"}}, 400},
	} {
		if code, body := searchGET(t, h, tc.path, tc.params); code != tc.want {
			t.Errorf("%s: %d %s, want %d", name, code, body, tc.want)
		}
	}
}

func TestSessionSearch_IsolatedBetweenSessions(t *testing.T) {
	mgr := searchManager(t, t.TempDir())
	a, _ := mgr.CreateSession(CreateOpts{})
	b, _ := mgr.CreateSession(CreateOpts{})
	say(t, mgr, a.ID, "alpha only mentions pomelo")
	say(t, mgr, b.ID, "beta only mentions quince")
	h := NewServer(mgr)
	_, body := searchGET(t, h, "/api/sessions/"+a.ID+"/search", url.Values{"q": {"quince"}})
	if res := decodeSearch(t, body); res.Total != 0 || len(res.Matches) != 0 {
		t.Fatalf("session B's text found in A: %s", body)
	}
	_, body = searchGET(t, h, "/api/sessions/"+b.ID+"/search", url.Values{"q": {"quince"}})
	if res := decodeSearch(t, body); res.Total != 1 {
		t.Fatalf("B cannot find its own text: %s", body)
	}
}

func TestSessionSearch_FlagsMessagesBeforeTheLatestCompaction(t *testing.T) {
	base := t.TempDir()
	mgr := searchManager(t, base)
	sess, _ := mgr.CreateSession(CreateOpts{})
	say(t, mgr, sess.ID, "persimmon before the cut")
	tree := sess.runtime.Context().Tree
	tree.Append(session.Entry{Type: session.EntryCompaction, Compaction: session.CompactionData{Summary: "summary", FirstKeptEntryID: tree.LeafID()}})
	say(t, mgr, sess.ID, "persimmon after the cut")

	check := func(h http.Handler, label string) {
		t.Helper()
		_, body := searchGET(t, h, "/api/sessions/"+sess.ID+"/search", url.Values{"q": {"persimmon"}})
		res := decodeSearch(t, body)
		if len(res.Matches) != 2 {
			t.Fatalf("%s: %s", label, body)
		}
		if res.Matches[0].BeforeCompact || !strings.Contains(res.Matches[0].Snippet, "after") {
			t.Errorf("%s: the newer message is flagged: %+v", label, res.Matches[0])
		}
		if !res.Matches[1].BeforeCompact || !strings.Contains(res.Matches[1].Snippet, "before") {
			t.Errorf("%s: the older message is not flagged: %+v", label, res.Matches[1])
		}
	}
	check(NewServer(mgr), "live")

	// Saved and not loaded: the same answer from the file.
	pollUntil(t, 10*time.Second, "saved", func() bool {
		saved, _, err := session.FindSessionReadOnly(base, sess.ID)
		return err == nil && len(saved.Entries) >= 4
	})
	mgr.Shutdown()
	check(NewServer(searchManager(t, base)), "saved")
}

func TestSessionSearchAround_FlagsTheTargetAndItsNeighbours(t *testing.T) {
	mgr := searchManager(t, t.TempDir())
	sess, _ := mgr.CreateSession(CreateOpts{})
	for _, w := range []string{"first", "second", "third"} {
		say(t, mgr, sess.ID, "medlar "+w)
	}
	h := NewServer(mgr)
	_, body := searchGET(t, h, "/api/sessions/"+sess.ID+"/search", url.Values{"q": {"medlar second"}})
	hit := decodeSearch(t, body).Matches[0]

	code, body := searchGET(t, h, "/api/sessions/"+sess.ID+"/search/around", url.Values{"id": {hit.ID}, "before": {"1"}, "after": {"2"}})
	var out struct {
		Messages []aroundMessage `json:"messages"`
	}
	if err := json.Unmarshal(body, &out); err != nil || code != 200 {
		t.Fatalf("%d %s: %v", code, body, err)
	}
	if len(out.Messages) != 4 {
		t.Fatalf("1 before + target + 2 after = 4 messages, got %s", body)
	}
	for i, m := range out.Messages {
		if m.Target != (i == 1) || (m.Target && m.ID != hit.ID) {
			t.Errorf("message %d: %+v", i, m)
		}
	}
	if !strings.Contains(out.Messages[0].Text, "tamarind") || !strings.Contains(out.Messages[1].Text, "second") {
		t.Fatalf("unexpected window: %s", body)
	}
}

func TestSessionSearch_RequiresAuthentication(t *testing.T) {
	mgr := searchManager(t, t.TempDir())
	sess, _ := mgr.CreateSession(CreateOpts{})
	h := NewServer(mgr, WithAuthToken("owner", false))
	for _, p := range []string{"/api/sessions/" + sess.ID + "/search?q=x", "/api/sessions/" + sess.ID + "/search/around?id=x", "/api/search/messages?q=xx"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost"+p, nil))
		if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden && rec.Code != http.StatusFound && rec.Code != http.StatusSeeOther {
			t.Errorf("%s without a token: %d", p, rec.Code)
		}
	}
}

func decodeGlobal(t *testing.T, body []byte) globalSearchResponse {
	t.Helper()
	var out globalSearchResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return out
}

func TestGlobalMessageSearch_AcrossProjectsWithOwnerLabels(t *testing.T) {
	env := newRecallTestManager(t, newMockProvider(simpleResponseHandler("noted")))
	mgr := env.mgr
	a, b := gitRepo(t, "alpha"), gitRepo(t, "beta")
	sa, err := mgr.CreateSession(CreateOpts{CWD: a})
	if err != nil {
		t.Fatal(err)
	}
	sb, err := mgr.CreateSession(CreateOpts{CWD: b})
	if err != nil {
		t.Fatal(err)
	}
	own, err := mgr.CreateOwner(CreateOwnerOpts{Root: gitRepo(t, "gamma"), Name: "Gamma"})
	if err != nil {
		t.Fatal(err)
	}
	recallSendAndWait(t, mgr, sa, "the Heron migration starts Monday")
	recallSendAndWait(t, mgr, sb, "heron notes for the other project")
	ownerSess, _ := mgr.Get(own.SessionID)
	recallSendAndWait(t, mgr, ownerSess, "heron directive for the owner")
	if err := env.svc.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	h := NewServer(mgr)

	code, body := searchGET(t, h, "/api/search/messages", url.Values{"q": {"HÉRON"}})
	res := decodeGlobal(t, body)
	if code != 200 || len(res.Matches) != 3 || res.HasMore {
		t.Fatalf("%d %s", code, body)
	}
	bySession := map[string]globalSearchMatch{}
	for _, m := range res.Matches {
		if m.MessageID == "" || m.Role != "user" || m.Timestamp == 0 || m.Snippet == "" {
			t.Errorf("incomplete match: %+v", m)
		}
		bySession[m.SessionID] = m
	}
	if m := bySession[ownerSess.ID]; m.OwnerID != own.ID || m.OwnerName != "Gamma" {
		t.Errorf("owner conversation unlabelled: %+v", m)
	}
	if m := bySession[sa.ID]; m.OwnerID != "" || m.OwnerName != "" {
		t.Errorf("ordinary session labelled as an owner's: %+v", m)
	}

	_, body = searchGET(t, h, "/api/search/messages", url.Values{"q": {"heron"}, "cwd": {b}})
	if res = decodeGlobal(t, body); len(res.Matches) != 1 || res.Matches[0].SessionID != sb.ID {
		t.Fatalf("cwd filter: %s", body)
	}
	_, body = searchGET(t, h, "/api/search/messages", url.Values{"q": {"heron"}, "limit": {"2"}})
	if res = decodeGlobal(t, body); len(res.Matches) != 2 || !res.HasMore {
		t.Fatalf("limit: %s", body)
	}
	_, body = searchGET(t, h, "/api/search/messages", url.Values{"q": {"heron"}, "cwd": {"/no/such/project"}})
	if res = decodeGlobal(t, body); len(res.Matches) != 0 || !strings.Contains(string(body), `"matches":[]`) {
		t.Fatalf("unknown cwd: %s", body)
	}
	_, body = searchGET(t, h, "/api/search/messages", url.Values{"q": {"h"}})
	if code, _ = searchGET(t, h, "/api/search/messages", url.Values{"q": {"h"}}); code != 200 || len(decodeGlobal(t, body).Matches) != 0 {
		t.Fatalf("one-character query: %d %s", code, body)
	}
}

func TestGlobalMessageSearch_Validation(t *testing.T) {
	env := newRecallTestManager(t, newMockProvider(simpleResponseHandler("ok")))
	h := NewServer(env.mgr)
	for name, params := range map[string]url.Values{
		"missing q":     nil,
		"blank q":       {"q": {"  "}},
		"limit zero":    {"q": {"heron"}, "limit": {"0"}},
		"limit too big": {"q": {"heron"}, "limit": {"41"}},
		"no words":      {"q": {"--"}},
	} {
		if code, body := searchGET(t, h, "/api/search/messages", params); code != 400 {
			t.Errorf("%s: %d %s, want 400", name, code, body)
		}
	}
}

func TestGlobalMessageSearch_WithoutRecallIsUnavailable(t *testing.T) {
	h := NewServer(searchManager(t, t.TempDir()))
	if code, body := searchGET(t, h, "/api/search/messages", url.Values{"q": {"heron"}}); code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s, want 503", code, body)
	}
}

func TestGlobalMessageSearch_ReadableFlag(t *testing.T) {
	prov := &scriptedProvider{fn: func(req core.Request) <-chan core.AssistantEvent {
		last := lastMessage(req)
		if last.Role == "user" && len(last.Content) > 0 && last.Content[0].Text == "run the check" {
			return toolCallResponse("tc-1", "missing_probe", map[string]any{"command": "grep godwit"})
		}
		return simpleResponse("check finished")
	}}
	env := newRecallTestManager(t, prov)
	mgr := env.mgr
	cwd := gitRepo(t, "alpha")
	sess, err := mgr.CreateSession(CreateOpts{CWD: cwd, Title: "Godwit work"})
	if err != nil {
		t.Fatal(err)
	}
	recallSendAndWait(t, mgr, sess, "run the check")
	// The run saves more than once; wait for the reply that follows the call.
	pollUntil(t, 10*time.Second, "reply saved", func() bool {
		saved, _, err := session.FindSessionReadOnly(filepath.Join(filepath.Dir(env.codebases), "sessions"), sess.ID)
		if err != nil {
			return false
		}
		raw, err := json.Marshal(saved)
		return err == nil && strings.Contains(string(raw), "check finished")
	})
	recallSendAndWait(t, mgr, sess, "the godwit is in the report")
	if err := env.svc.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	h := NewServer(mgr)
	search := func(extra url.Values) (globalSearchResponse, string) {
		t.Helper()
		params := url.Values{"q": {"godwit"}}
		for k, v := range extra {
			params[k] = v
		}
		code, body := searchGET(t, h, "/api/search/messages", params)
		if code != http.StatusOK {
			t.Fatalf("%d %s", code, body)
		}
		return decodeGlobal(t, body), string(body)
	}

	res, body := search(url.Values{"readable": {"1"}, "limit": {"1"}})
	if len(res.Matches) != 1 || res.HasMore {
		t.Fatalf("readable: %s", body)
	}
	if m := res.Matches[0]; m.SessionID != sess.ID || m.CWD != cwd || m.SessionTitle != "Godwit work" || m.MessageID == "" ||
		m.Role != "user" || m.Timestamp == 0 || !strings.Contains(m.Snippet, "in the report") {
		t.Fatalf("readable match: %+v", m)
	}

	res, body = search(nil)
	if len(res.Matches) != 2 || res.HasMore || strings.Contains(body, `"cwd"`) {
		t.Fatalf("legacy: %s", body)
	}
	// Both may share a second, so their relative order is not asserted here.
	if roles := res.Matches[0].Role + res.Matches[1].Role; roles != "userassistant" && roles != "assistantuser" {
		t.Fatalf("legacy lost the tool call: %s", body)
	}
}
