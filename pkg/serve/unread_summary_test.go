package serve

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func textMessage(role, id, text string) core.AgentMessage {
	return core.WrapMessage(core.Message{Role: role, MsgID: id, Content: []core.Content{core.TextContent(text)}})
}

func TestUnreadSummaryInputIsBoundedAndKeepsTheNewest(t *testing.T) {
	var messages []core.AgentMessage
	for i := range 300 {
		messages = append(messages, textMessage("assistant", fmt.Sprintf("a%03d", i), strings.Repeat("x", 5000)))
	}
	messages = append(messages,
		textMessage("user", "u-last", strings.Repeat("y", 5000)),
		core.WrapMessage(core.Message{Role: "tool_result", MsgID: "tool", Content: []core.Content{core.TextContent("tool output")}}),
	)
	in := buildUnreadSummaryInput(messages, 9)
	if len(in.prompt) > unreadSummaryMaxBytes+128 {
		t.Fatalf("prompt is %d bytes, over the %d budget", len(in.prompt), unreadSummaryMaxBytes)
	}
	if in.omitted == 0 || !strings.HasPrefix(in.prompt, fmt.Sprintf("(%d earlier unread messages left out)", in.omitted)) {
		t.Fatalf("omitted = %d; prompt head %q", in.omitted, in.prompt[:60])
	}
	if in.messages+in.omitted != 291 {
		t.Fatalf("messages %d + omitted %d, want the 290 unread replies and the user's message", in.messages, in.omitted)
	}
	last := "m" + fmt.Sprint(in.messages)
	if in.refs[last] != "u-last" {
		t.Fatalf("newest ref %s = %q, want u-last", last, in.refs[last])
	}
	if strings.Contains(in.prompt, "tool output") {
		t.Fatal("tool results reached the summary input")
	}
	if strings.Contains(in.prompt, strings.Repeat("y", unreadSummaryUserBytes+1)) {
		t.Fatal("the user's own message was not clipped")
	}
	for ref, id := range in.refs {
		if id <= "a008" && id != "u-last" {
			t.Fatalf("ref %s points at %q, which was already read", ref, id)
		}
	}
}

func TestParseUnreadSummaryKeepsOnlyRealMessages(t *testing.T) {
	refs := map[string]string{"m1": "id-1", "m2": "id-2"}
	raw := "Here you go:\n- [m2] Decided to ship on Friday\n* [m9] Invented\n1. [m1]: **Tests pass**\n- no reference at all\n"
	got := parseUnreadSummary(raw, refs)
	want := []unreadSummaryItem{{Text: "Decided to ship on Friday", MsgID: "id-2"}, {Text: "Tests pass", MsgID: "id-1"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("items = %+v, want %+v", got, want)
	}
	var many strings.Builder
	for range 20 {
		many.WriteString("- [m1] again\n")
	}
	if n := len(parseUnreadSummary(many.String(), refs)); n != unreadSummaryMaxItems {
		t.Fatalf("items = %d, want at most %d", n, unreadSummaryMaxItems)
	}
}

func TestUnreadSummaryEndpoint(t *testing.T) {
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	var mu sync.Mutex
	var seen core.Request
	summary := func(_ context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
		mu.Lock()
		seen = req
		mu.Unlock()
		return simpleResponse("- [m2] Second reply matters\n- [m7] Not a message\n- [m4] Third reply"), nil
	}
	prov := newMockProvider(simpleResponseHandler("one"), simpleResponseHandler("two"), simpleResponseHandler("three"), summary)
	mgr := newTestManager(t, context.Background(), prov)
	srv := httptest.NewServer(NewServer(mgr))
	t.Cleanup(srv.Close)
	sess, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	replies := assistantIDs(exchange(t, mgr, sess.ID, 3))

	// After the first reply: the second and third are unread.
	resp := apiReq(t, srv, http.MethodPost, "/api/sessions/"+sess.ID+"/unread-summary", `{"after_msg_id":"`+replies[0]+`"}`)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("summary = %d %s", resp.StatusCode, body)
	}
	for _, want := range []string{`"msg_id":"` + replies[2] + `"`, `"msg_id":"` + replies[1] + `"`, `"text":"Second reply matters"`} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("summary %s lacks %s", body, want)
		}
	}
	if strings.Contains(string(body), "Not a message") {
		t.Fatalf("a line pointing at no real message survived: %s", body)
	}
	mu.Lock()
	prompt := seen.Messages[0].Content[0].Text
	mu.Unlock()
	if strings.Contains(prompt, "one") || !strings.Contains(prompt, "three") {
		t.Fatalf("summary input = %q, want only what follows the cursor", prompt)
	}
	if !strings.Contains(seen.System, "same language") {
		t.Fatal("the summary prompt does not ask for the conversation's language")
	}
	// The read cursor is the user's, not the summary's: asking for one reads nothing.
	if got := readCursorOrFatal(t, mgr, sess.ID); got != "" {
		t.Fatalf("summarizing moved the cursor to %q", got)
	}

	resp = apiReq(t, srv, http.MethodPost, "/api/sessions/"+sess.ID+"/unread-summary", `{"after_msg_id":"`+replies[2]+`"}`)
	resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("nothing unread = %d, want 409", resp.StatusCode)
	}
	resp = apiReq(t, srv, http.MethodPost, "/api/sessions/"+sess.ID+"/unread-summary", `{"after_msg_id":"gone"}`)
	resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("off-branch anchor = %d, want 409", resp.StatusCode)
	}
}

func TestUnreadSummaryWithoutSummariesCredentialFailsCleanly(t *testing.T) {
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	var other string
	for _, e := range core.ListModels() {
		if e.Model.Provider != "" && e.Model.Provider != "anthropic" {
			other = e.Model.ID
			break
		}
	}
	if other == "" {
		t.Skip("the catalog has no second provider")
	}
	if err := core.SaveGlobalConfig(func(cfg *core.MoaConfig) { cfg.CompactModel = other }); err != nil {
		t.Fatal(err)
	}
	prov := newMockProvider(simpleResponseHandler("one"), simpleResponseHandler("two"))
	mgr := newTestManager(t, context.Background(), prov)
	mgr.providerCredentialAvailable = func(provider string) bool { return provider == "anthropic" }
	srv := httptest.NewServer(NewServer(mgr))
	t.Cleanup(srv.Close)
	sess, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	exchange(t, mgr, sess.ID, 2)
	before := prov.calls.Load()

	resp := apiReq(t, srv, http.MethodPost, "/api/sessions/"+sess.ID+"/unread-summary", `{"after_msg_id":""}`)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "Summaries model is not available") || !strings.Contains(string(body), other) {
		t.Fatalf("summary without credential = %d %q", resp.StatusCode, body)
	}
	if prov.calls.Load() != before {
		t.Fatal("a model was called although the Summaries model is unavailable")
	}
}

func TestSummaryModelFallsBackFromAnAgentSession(t *testing.T) {
	core.RegisterAgentProvider(core.AgentProvider{Name: "fakeagent", Label: "Fake Agent", ModelPrefix: "fakeagent/"})
	agent := core.Model{ID: "fakeagent/x", Provider: "fakeagent"}
	mgr := &Manager{providerFactory: func(core.Model) (core.Provider, error) { return newMockProvider(), nil }}

	mgr.providerCredentialAvailable = func(p string) bool { return p == "anthropic" }
	got, err := mgr.resolveSummaryModel("", agent)
	if err != nil || got.Provider != "anthropic" || core.IsAgentProvider(got.Provider) {
		t.Fatalf("no choice in an agent session = %+v, %v; want a direct anthropic model", got, err)
	}

	// An explicit choice wins and is not silently replaced.
	if got, err = mgr.resolveSummaryModel("claude-sonnet-5-5", agent); err != nil || got.ID == "" || core.IsAgentProvider(got.Provider) {
		t.Fatalf("explicit = %+v, %v", got, err)
	}

	mgr.providerCredentialAvailable = func(string) bool { return false }
	_, err = mgr.resolveSummaryModel("", agent)
	if !errors.Is(err, ErrSummaryModelUnavailable) || !strings.Contains(err.Error(), "Fake Agent") {
		t.Fatalf("no direct model connected = %v", err)
	}
}
