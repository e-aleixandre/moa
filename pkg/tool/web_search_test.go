package tool

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func runSearch(t *testing.T, b SearchBackend, params map[string]any) core.Result {
	t.Helper()
	res, err := newWebSearchTool(b).Execute(context.Background(), params, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return res
}

func serve(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func writeJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("encode: %v", err)
	}
}

func TestWebSearch_Brave(t *testing.T) {
	srv := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-Subscription-Token"); got != "test-key" {
			t.Errorf("token = %q", got)
		}
		if r.URL.Query().Get("q") != "golang testing" || r.URL.Query().Get("count") != "3" {
			t.Errorf("query = %q", r.URL.RawQuery)
		}
		writeJSON(t, w, map[string]any{"web": map[string]any{"results": []map[string]string{
			{"title": "Go Testing", "url": "https://go.dev/doc/testing", "description": "How to test in Go", "age": "1 day ago"},
			{"title": "Testing Package", "url": "https://pkg.go.dev/testing", "description": "Reference"},
		}}})
	})
	res := runSearch(t, braveBackend{key: "test-key", endpoint: srv.URL}, map[string]any{"query": "golang testing", "count": float64(3)})
	if res.IsError {
		t.Fatal(res.Content[0].Text)
	}
	want := "1. Go Testing\n   URL: https://go.dev/doc/testing\n   Age: 1 day ago\n   How to test in Go\n\n2. Testing Package\n   URL: https://pkg.go.dev/testing\n   Reference\n"
	if got := res.Content[0].Text; got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestWebSearch_Exa(t *testing.T) {
	srv := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("x-api-key") != "exa-key" {
			t.Errorf("method %s key %q", r.Method, r.Header.Get("x-api-key"))
		}
		var body struct {
			Query      string `json:"query"`
			NumResults int    `json:"numResults"`
			Contents   struct {
				Highlights map[string]any `json:"highlights"`
			} `json:"contents"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Query != "q" || body.NumResults != 2 || body.Contents.Highlights == nil {
			t.Errorf("body = %+v", body)
		}
		writeJSON(t, w, map[string]any{"results": []map[string]any{
			{"title": "A", "url": "https://a.test", "publishedDate": "2026-01-02T00:00:00.000Z", "highlights": []string{"first  part", "second\npart"}},
		}})
	})
	res := runSearch(t, exaBackend{key: "exa-key", endpoint: srv.URL}, map[string]any{"query": "q", "count": float64(2)})
	want := "1. A\n   URL: https://a.test\n   Age: 2026-01-02\n   first part second part\n"
	if got := res.Content[0].Text; got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestWebSearch_Tavily(t *testing.T) {
	srv := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tv-key" {
			t.Errorf("auth = %q", r.Header.Get("Authorization"))
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body["query"] != "q" || body["max_results"] != float64(4) {
			t.Errorf("body = %v", body)
		}
		writeJSON(t, w, map[string]any{"results": []map[string]any{{"title": "T", "url": "https://t.test", "content": "body text", "score": 0.9}}})
	})
	res := runSearch(t, tavilyBackend{key: "tv-key", endpoint: srv.URL}, map[string]any{"query": "q", "count": float64(4)})
	want := "1. T\n   URL: https://t.test\n   body text\n"
	if got := res.Content[0].Text; got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestWebSearch_SearxngTruncatesToCount(t *testing.T) {
	srv := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" || r.URL.Query().Get("format") != "json" || r.URL.Query().Get("q") != "a b" {
			t.Errorf("request = %s", r.URL)
		}
		var rs []map[string]string
		for _, n := range []string{"1", "2", "3", "4"} {
			rs = append(rs, map[string]string{"title": "T" + n, "url": "https://x/" + n, "content": "c" + n})
		}
		writeJSON(t, w, map[string]any{"results": rs})
	})
	res := runSearch(t, searxngBackend{base: srv.URL + "/"}, map[string]any{"query": "a b", "count": float64(2)})
	text := res.Content[0].Text
	if !strings.Contains(text, "T2") || strings.Contains(text, "T3") {
		t.Errorf("count not respected: %q", text)
	}
}

func TestWebSearch_EmptyResults(t *testing.T) {
	srv := serve(t, func(w http.ResponseWriter, r *http.Request) { writeJSON(t, w, map[string]any{}) })
	res := runSearch(t, braveBackend{key: "k", endpoint: srv.URL}, map[string]any{"query": "nothing"})
	if res.IsError || !strings.Contains(res.Content[0].Text, "No results found") {
		t.Errorf("got %+v", res)
	}
}

func TestWebSearch_HTTPErrorEachBackend(t *testing.T) {
	srv := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, "rate limited")
	})
	for _, b := range []SearchBackend{
		braveBackend{key: "secret-key", endpoint: srv.URL},
		exaBackend{key: "secret-key", endpoint: srv.URL},
		tavilyBackend{key: "secret-key", endpoint: srv.URL},
		searxngBackend{base: srv.URL},
	} {
		res := runSearch(t, b, map[string]any{"query": "test"})
		if !res.IsError || !strings.Contains(res.Content[0].Text, "429") {
			t.Errorf("%s: got %+v", b.Name(), res)
		}
		if strings.Contains(res.Content[0].Text, "secret-key") {
			t.Errorf("%s leaks key", b.Name())
		}
	}
}

func TestWebSearch_ConnectionErrorHidesURL(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	res := runSearch(t, braveBackend{key: "k", endpoint: url}, map[string]any{"query": "secretquery"})
	if !res.IsError || strings.Contains(res.Content[0].Text, "secretquery") {
		t.Errorf("got %+v", res)
	}
}

func TestWebSearch_MissingQuery(t *testing.T) {
	res := runSearch(t, braveBackend{}, map[string]any{})
	if !res.IsError {
		t.Fatal("expected error result")
	}
}

func TestWebSearch_CountClamp(t *testing.T) {
	var got []string
	srv := serve(t, func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Query().Get("count"))
		writeJSON(t, w, map[string]any{})
	})
	b := braveBackend{key: "k", endpoint: srv.URL}
	runSearch(t, b, map[string]any{"query": "t", "count": float64(50)})
	runSearch(t, b, map[string]any{"query": "t", "count": float64(0)})
	runSearch(t, b, map[string]any{"query": "t"})
	if strings.Join(got, ",") != "20,1,5" {
		t.Errorf("counts = %v", got)
	}
}

func TestWebSearch_ContextCancel(t *testing.T) {
	srv := serve(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := newWebSearchTool(braveBackend{key: "k", endpoint: srv.URL}).Execute(ctx, map[string]any{"query": "t"}, nil)
	if err == nil {
		t.Fatal("expected cancellation error")
	}
}

type fakeBackend struct {
	name  string
	res   []SearchResult
	err   error
	calls int
}

func (f *fakeBackend) Name() string { return f.name }
func (f *fakeBackend) Search(context.Context, string, int) ([]SearchResult, error) {
	f.calls++
	return f.res, f.err
}

func registered(t *testing.T, cfg ToolConfig) bool {
	t.Helper()
	reg := core.NewRegistry()
	if err := RegisterWebSearch(reg, cfg); err != nil {
		t.Fatal(err)
	}
	_, ok := reg.Get("web_search")
	return ok
}

func TestResolve_NothingConfiguredRegistersNothing(t *testing.T) {
	t.Setenv("EXA_API_KEY", "x")
	t.Setenv("BRAVE_API_KEY", "x")
	t.Setenv("TAVILY_API_KEY", "x")
	if registered(t, ToolConfig{}) {
		t.Error("the environment alone must not enable web_search")
	}
	if registered(t, ToolConfig{WebSearch: &core.WebSearchConfig{Provider: "auto"}}) {
		t.Error("auto without plan or API must not register")
	}
}

func TestResolve_LegacyBraveKey(t *testing.T) {
	b := resolveSearchBackend(ToolConfig{BraveAPIKey: "legacy"})
	if bb, ok := b.(braveBackend); !ok || bb.key != "legacy" || bb.endpoint != braveSearchURL {
		t.Errorf("got %#v", b)
	}
	b = resolveSearchBackend(ToolConfig{BraveAPIKey: "legacy", WebSearch: &core.WebSearchConfig{Provider: "brave"}})
	if bb, ok := b.(braveBackend); !ok || bb.key != "legacy" {
		t.Errorf("explicit brave should reuse brave_api_key, got %#v", b)
	}
}

func TestResolve_ExplicitProviders(t *testing.T) {
	t.Setenv("EXA_API_KEY", "from-env")
	t.Setenv("MY_TAVILY", "tv-env")
	t.Setenv("BRAVE_API_KEY", "brave-env")
	cases := []struct {
		name string
		ws   core.WebSearchConfig
		want string
	}{
		{"exa env default", core.WebSearchConfig{Provider: "exa"}, "exa"},
		{"tavily custom env", core.WebSearchConfig{Provider: "tavily", APIKeyEnv: "MY_TAVILY"}, "tavily"},
		{"brave env", core.WebSearchConfig{Provider: "brave"}, "brave"},
		{"searxng", core.WebSearchConfig{Provider: "searxng", URL: "http://localhost:8080"}, "searxng"},
	}
	for _, c := range cases {
		b := resolveSearchBackend(ToolConfig{WebSearch: &c.ws})
		if b == nil || b.Name() != c.want {
			t.Errorf("%s: got %v", c.name, b)
		}
	}
	if b := resolveSearchBackend(ToolConfig{WebSearch: &core.WebSearchConfig{Provider: "tavily"}}); b != nil {
		t.Errorf("tavily without key must not resolve, got %v", b)
	}
	if b := resolveSearchBackend(ToolConfig{WebSearch: &core.WebSearchConfig{Provider: "searxng"}}); b != nil {
		t.Errorf("searxng without url must not resolve, got %v", b)
	}
	if b := resolveSearchBackend(ToolConfig{WebSearch: &core.WebSearchConfig{Provider: "exa", APIKey: "inline"}}); b.(exaBackend).key != "inline" {
		t.Error("api_key should win over env")
	}
}

func TestResolve_ExplicitIgnoresPlan(t *testing.T) {
	plan := &fakeBackend{name: "plan"}
	b := resolveSearchBackend(ToolConfig{PlanSearch: plan, WebSearch: &core.WebSearchConfig{Provider: "exa", APIKey: "k"}})
	if b.Name() != "exa" {
		t.Errorf("got %s", b.Name())
	}
}

func TestResolve_Off(t *testing.T) {
	cfg := ToolConfig{BraveAPIKey: "k", PlanSearch: &fakeBackend{name: "plan"}, WebSearch: &core.WebSearchConfig{Provider: "off"}}
	if registered(t, cfg) {
		t.Error("off must not register web_search")
	}
}

func TestResolve_PlanOnly(t *testing.T) {
	ws := &core.WebSearchConfig{Provider: "plan"}
	if registered(t, ToolConfig{BraveAPIKey: "k", WebSearch: ws}) {
		t.Error("plan without PlanSearch must not register")
	}
	plan := &fakeBackend{name: "plan"}
	if b := resolveSearchBackend(ToolConfig{BraveAPIKey: "k", PlanSearch: plan, WebSearch: ws}); b != SearchBackend(plan) {
		t.Errorf("got %v", b)
	}
}

func TestResolve_AutoPlanThenAPI(t *testing.T) {
	srv := serve(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, map[string]any{"web": map[string]any{"results": []map[string]string{{"title": "FromAPI", "url": "u"}}}})
	})
	plan := &fakeBackend{name: "plan", res: []SearchResult{{Title: "FromPlan", URL: "p"}}}
	b := fallbackBackend{primary: plan, fallback: braveBackend{key: "k", endpoint: srv.URL}}
	if text := runSearch(t, b, map[string]any{"query": "q"}).Content[0].Text; !strings.Contains(text, "FromPlan") {
		t.Errorf("plan first: %q", text)
	}
	plan.err = errors.New("no quota")
	if text := runSearch(t, b, map[string]any{"query": "q"}).Content[0].Text; !strings.Contains(text, "FromAPI") {
		t.Errorf("fallback: %q", text)
	}

	cfg := ToolConfig{PlanSearch: plan, BraveAPIKey: "k"}
	if _, ok := resolveSearchBackend(cfg).(fallbackBackend); !ok {
		t.Error("auto with plan and API should chain them")
	}
	cfg = ToolConfig{PlanSearch: plan, WebSearch: &core.WebSearchConfig{API: "exa", APIKey: "k"}}
	if fb, ok := resolveSearchBackend(cfg).(fallbackBackend); !ok || fb.fallback.Name() != "exa" {
		t.Errorf("api field should pick the fallback, got %#v", resolveSearchBackend(cfg))
	}
	if b := resolveSearchBackend(ToolConfig{PlanSearch: plan}); b != SearchBackend(plan) {
		t.Error("auto with only a plan uses the plan")
	}
}

func TestFallback_NoRetryOnCancel(t *testing.T) {
	api := &fakeBackend{name: "api"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := fallbackBackend{primary: &fakeBackend{name: "plan", err: context.Canceled}, fallback: api}.Search(ctx, "q", 1)
	if err == nil || api.calls != 0 {
		t.Errorf("err=%v calls=%d", err, api.calls)
	}
}

func TestSnippetCap(t *testing.T) {
	if got := snippet(strings.Repeat("é", 700)); len([]rune(got)) != maxSnippetChars+1 {
		t.Errorf("len = %d", len([]rune(got)))
	}
}
