package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/tool"
)

// The plan backend of web_search runs on the real auth.Store, the real
// snapshotProvider and the real transports; only the network is local.

const (
	searchPage  = "https://go.dev/doc/devel/release"
	searchOther = "https://go.dev/dl/"

	claudePlanAccess = "offline-claude-plan-access"
	grokPlanAccess   = "offline-grok-plan-access"
)

func writeAnthropicSearch(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	for _, ev := range [][2]string{
		{"message_start", `{"type":"message_start","message":{"id":"m1","model":"claude-haiku-5-5","usage":{"input_tokens":1,"output_tokens":0}}}`},
		{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{}}}`},
		{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"query\":\"go release\"}"}}`},
		{"content_block_stop", `{"type":"content_block_stop","index":0}`},
		{"content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[` +
			`{"type":"web_search_result","title":"Downloads","url":"` + searchOther + `","encrypted_content":"ENC-A","page_age":null},` +
			`{"type":"web_search_result","title":"Release History","url":"` + searchPage + `","encrypted_content":"ENC-B","page_age":"December 8, 2026"}]}}`},
		{"content_block_stop", `{"type":"content_block_stop","index":1}`},
		{"content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`},
		{"content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"citations_delta","citation":{"type":"web_search_result_location","url":"` + searchPage + `","title":"Release History","cited_text":"go1.27.5 (released 2026-12-08)","encrypted_index":"EI"}}}`},
		{"content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"Go 1.27.5 is the latest."}}`},
		{"content_block_stop", `{"type":"content_block_stop","index":2}`},
		{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":9}}`},
		{"message_stop", `{"type":"message_stop"}`},
	} {
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev[0], ev[1])
	}
}

func writeResponsesSearch(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	text := "- Go 1.27.5 is the latest stable release ([go.dev](" + searchPage + "?utm_source=openai))."
	start := strings.Index(text, "([go.dev]")
	for _, data := range []string{
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"web_search_call","id":"ws_1","status":"in_progress"}}`,
		`{"type":"response.web_search_call.completed","output_index":0,"item_id":"ws_1"}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","id":"ws_1","status":"completed","action":{"type":"search","query":"go release","sources":[{"type":"url","url":"` + searchOther + `"}]}}}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"type":"message","id":"msg_1","role":"assistant","content":[],"status":"in_progress"}}`,
		fmt.Sprintf(`{"type":"response.output_text.delta","output_index":1,"delta":%q}`, text),
		fmt.Sprintf(`{"type":"response.output_item.done","output_index":1,"item":{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":%q,"annotations":[{"type":"url_citation","url":"%s?utm_source=openai","title":"Release History - go.dev","start_index":%d,"end_index":%d}]}]}}`, text, searchPage, start, len(text)-1),
		`{"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	} {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
	}
}

func planSearch(t *testing.T, f *runtimeFixture, session string) tool.SearchBackend {
	t.Helper()
	b := tool.NewPlanSearch(tool.PlanSearchConfig{
		Plans:           newPlanSearchers(f.store, f.u.client()),
		SessionProvider: func() string { return session },
	})
	if b == nil {
		t.Fatal("no plan backend with plans connected")
	}
	return b
}

// setPaidKeys puts an API key for every plan provider in the environment:
// a plan search must still never use one.
func setPaidKeys(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "offline-paid-anthropic-key-0123456789")
	t.Setenv("OPENAI_API_KEY", "offline-paid-openai-key-0123456789")
	t.Setenv("XAI_API_KEY", "offline-paid-xai-key-0123456789")
}

func (u *fakeUpstream) body(n int) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.bodies[n]
}

// Only stored plan sign-ins search. A stored or environment API key, which
// would bill each search, never makes a plan available.
func TestPlanSearchers_OnlyPlanSignIns(t *testing.T) {
	f := newRuntimeFixture(t)
	f.commit(t, f.store, "openai", oauthCred(openaiAccess("acct", "PLAN"), "offline-refresh", "acct"))
	f.commit(t, f.store, "anthropic", apiKeyCred("offline-stored-anthropic-key-0123456789"))
	f.commit(t, f.store, "xai", oauthCred(grokPlanAccess, "offline-grok-refresh", ""))
	setPaidKeys(t)

	var got []string
	for _, p := range newPlanSearchers(f.store, f.u.client())() {
		got = append(got, p.Provider+"/"+p.Model.ID)
	}
	if strings.Join(got, ",") != "openai/gpt-6-luna,xai/grok-4.7" {
		t.Fatalf("plans = %v, want openai and xai only", got)
	}

	g := newRuntimeFixture(t)
	g.commit(t, g.store, "anthropic", apiKeyCred("offline-stored-anthropic-key-0123456789"))
	setPaidKeys(t)
	if b := tool.NewPlanSearch(tool.PlanSearchConfig{Plans: newPlanSearchers(g.store, g.u.client())}); b != nil {
		t.Fatalf("plan backend with only API keys: %v", b.Name())
	}
}

// Claude plan: the session's own plan goes first, over OAuth with the
// web_search_20250305 server tool, even with paid keys in the environment;
// results come from web_search_tool_result and citations.
func TestPlanSearch_ClaudePlanRequestAndResults(t *testing.T) {
	f := newRuntimeFixture(t)
	f.commit(t, f.store, "openai", oauthCred(openaiAccess("acct", "PLAN"), "offline-refresh", "acct"))
	f.commit(t, f.store, "anthropic", oauthCred(claudePlanAccess, "offline-refresh", ""))
	setPaidKeys(t)
	f.u.inference = func(w http.ResponseWriter, c upstreamCall, n int) { writeAnthropicSearch(w) }

	res, err := planSearch(t, f, "anthropic").Search(context.Background(), "latest go release", 5)
	if err != nil {
		t.Fatal(err)
	}
	calls, _ := f.u.snapshot()
	if len(calls) != 1 || calls[0].Origin != "api.anthropic.com" || calls[0].Bearer != claudePlanAccess || calls[0].APIKey != "" {
		t.Fatalf("calls = %+v, want one Claude plan request", calls)
	}
	body := f.u.body(0)
	for _, want := range []string{`"model":"claude-haiku-5-5"`, `"type":"web_search_20250305"`, `"max_uses":2`, "latest go release"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %s: %s", want, body)
		}
	}
	if strings.Contains(body, "web_search_2026") {
		t.Errorf("body asks for the filtered search plans are refused: %s", body)
	}
	if len(res) != 2 || res[0].URL != searchPage || res[0].Snippet != "go1.27.5 (released 2026-12-08)" || res[0].Age != "December 8, 2026" ||
		res[1].URL != searchOther || res[1].Title != "Downloads" || res[1].Snippet != "" {
		t.Fatalf("results = %+v", res)
	}
}

// ChatGPT plan at its quota: the cascade moves on to the next plan.
func TestPlanSearch_QuotaFallsToNextPlan(t *testing.T) {
	f := newRuntimeFixture(t)
	access := openaiAccess("acct", "PLAN")
	f.commit(t, f.store, "openai", oauthCred(access, "offline-refresh", "acct"))
	f.commit(t, f.store, "anthropic", oauthCred(claudePlanAccess, "offline-refresh", ""))
	setPaidKeys(t)
	f.u.inference = func(w http.ResponseWriter, c upstreamCall, n int) {
		if c.Origin == "chatgpt.com" {
			writeStatus(w, http.StatusTooManyRequests, `{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached"}}`)
			return
		}
		writeAnthropicSearch(w)
	}

	res, err := planSearch(t, f, "openai").Search(context.Background(), "q", 5)
	if err != nil {
		t.Fatal(err)
	}
	calls, _ := f.u.snapshot()
	if len(calls) != 2 || calls[0].Origin != "chatgpt.com" || calls[0].Bearer != access || calls[1].Origin != "api.anthropic.com" || calls[1].Bearer != claudePlanAccess {
		t.Fatalf("calls = %+v, want ChatGPT then Claude", calls)
	}
	if len(res) == 0 || res[0].URL != searchPage {
		t.Fatalf("results = %+v", res)
	}
}

// ChatGPT plan: live web_search with the consulted sources, on the Codex
// transport; url_citation gives title and snippet.
func TestPlanSearch_ChatGPTPlanRequestAndResults(t *testing.T) {
	f := newRuntimeFixture(t)
	access := openaiAccess("acct", "PLAN")
	f.commit(t, f.store, "openai", oauthCred(access, "offline-refresh", "acct"))
	setPaidKeys(t)
	f.u.inference = func(w http.ResponseWriter, c upstreamCall, n int) { writeResponsesSearch(w) }

	res, err := planSearch(t, f, "").Search(context.Background(), "latest go release", 5)
	if err != nil {
		t.Fatal(err)
	}
	calls, _ := f.u.snapshot()
	if len(calls) != 1 || calls[0].Origin != "chatgpt.com" || calls[0].Bearer != access || calls[0].Account != "acct" {
		t.Fatalf("calls = %+v, want one ChatGPT plan request", calls)
	}
	body := f.u.body(0)
	for _, want := range []string{`"model":"gpt-6-luna"`, `{"type":"web_search"}`, `"web_search_call.action.sources"`} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %s: %s", want, body)
		}
	}
	if strings.Contains(body, "external_web_access") {
		t.Errorf("body pins the cached index: %s", body)
	}
	if len(res) != 2 || res[0].URL != searchPage || res[0].Title != "Release History - go.dev" ||
		res[0].Snippet != "Go 1.27.5 is the latest stable release." || res[1].URL != searchOther || res[1].Title != "go.dev" {
		t.Fatalf("results = %+v", res)
	}
}

// SuperGrok plan: the consumer transport with web_search.
func TestPlanSearch_GrokPlanRequestAndResults(t *testing.T) {
	f := newRuntimeFixture(t)
	f.commit(t, f.store, "xai", oauthCred(grokPlanAccess, "offline-grok-refresh", ""))
	setPaidKeys(t)
	f.u.inference = func(w http.ResponseWriter, c upstreamCall, n int) { writeResponsesSearch(w) }

	res, err := planSearch(t, f, "xai").Search(context.Background(), "q", 5)
	if err != nil {
		t.Fatal(err)
	}
	calls, _ := f.u.snapshot()
	if len(calls) != 1 || calls[0].Origin != "cli-chat-proxy.grok.com" || calls[0].Bearer != grokPlanAccess {
		t.Fatalf("calls = %+v, want one Grok plan request", calls)
	}
	if body := f.u.body(0); !strings.Contains(body, `{"type":"web_search"}`) || !strings.Contains(body, `"model":"grok-4.7"`) {
		t.Errorf("body = %s", body)
	}
	if len(res) != 2 || res[0].URL != searchPage {
		t.Fatalf("results = %+v", res)
	}
}
