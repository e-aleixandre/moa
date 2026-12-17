package tool

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// fakePlan is a provider that answers a plan search with fixed sources (or
// an error), recording each request.
type fakePlan struct {
	name    string
	sources []core.WebSource
	err     error         // returned before the stream
	evErr   error         // sent as the stream's error event
	block   bool          // wait for the context instead of answering
	started chan struct{} // closed when a blocking call starts (optional)

	mu   sync.Mutex
	reqs []core.Request
}

func (f *fakePlan) Stream(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	ch := make(chan core.AssistantEvent, 4)
	go func() {
		defer close(ch)
		if f.block {
			if f.started != nil {
				close(f.started)
			}
			<-ctx.Done()
			ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: ctx.Err()}
			return
		}
		for _, s := range f.sources {
			req.Options.WebSearch.OnSource(s)
		}
		if f.evErr != nil {
			ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: f.evErr}
			return
		}
		ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: &core.Message{Role: "assistant"}}
	}()
	return ch, nil
}

func (f *fakePlan) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

func plansOf(fakes ...*fakePlan) func() []PlanSearcher {
	return func() []PlanSearcher {
		out := make([]PlanSearcher, len(fakes))
		for i, f := range fakes {
			out[i] = PlanSearcher{Provider: f.name, Model: core.Model{ID: f.name + "-model", Provider: f.name}, Client: f}
		}
		return out
	}
}

func hit(name string) []core.WebSource {
	return []core.WebSource{{Title: name, URL: "https://" + name + ".example/page", Snippet: "from " + name}}
}

func newPlan(t *testing.T, session string, fakes ...*fakePlan) SearchBackend {
	t.Helper()
	b := NewPlanSearch(PlanSearchConfig{Plans: plansOf(fakes...), SessionProvider: func() string { return session }})
	if b == nil {
		t.Fatal("nil plan backend")
	}
	return b
}

func TestPlanSearch_NilWithoutPlans(t *testing.T) {
	if b := NewPlanSearch(PlanSearchConfig{}); b != nil {
		t.Error("nil Plans must give no backend")
	}
	none := NewPlanSearch(PlanSearchConfig{Plans: plansOf()})
	if registered(t, ToolConfig{PlanSearch: none}) {
		t.Error("auto with no plan and no API must not register")
	}
	if registered(t, ToolConfig{PlanSearch: none, WebSearch: &core.WebSearchConfig{Provider: "plan"}}) {
		t.Error("plan with no plan connected must not register")
	}
}

// A session built before any plan sign-in, with an API configured, still
// tries a plan signed in later before the API.
func TestPlanSearch_PlanSignedInLaterIsUsed(t *testing.T) {
	var plans []*fakePlan
	b := resolveSearchBackend(ToolConfig{
		PlanSearch:  NewPlanSearch(PlanSearchConfig{Plans: func() []PlanSearcher { return plansOf(plans...)() }}),
		BraveAPIKey: "k",
	})
	fb, ok := b.(fallbackBackend)
	if !ok {
		t.Fatalf("auto = %#v", b)
	}
	apiCalls := 0
	srv := serve(t, func(w http.ResponseWriter, r *http.Request) {
		apiCalls++
		writeJSON(t, w, map[string]any{"web": map[string]any{"results": []map[string]string{{"title": "FromAPI", "url": "https://api.example"}}}})
	})
	fb.fallback = braveBackend{key: "k", endpoint: srv.URL}
	if text := runSearch(t, fb, map[string]any{"query": "q"}).Content[0].Text; !strings.Contains(text, "FromAPI") {
		t.Fatalf("no plan yet: %q", text)
	}
	plans = []*fakePlan{{name: "anthropic", sources: hit("later")}}
	if text := runSearch(t, fb, map[string]any{"query": "q"}).Content[0].Text; !strings.Contains(text, "later") || apiCalls != 1 {
		t.Fatalf("after sign-in: %q (api calls %d)", text, apiCalls)
	}
}

func TestFallback_BothErrorsReported(t *testing.T) {
	_, err := fallbackBackend{primary: &fakeBackend{name: "plan", err: errors.New("quota")}, fallback: &fakeBackend{name: "exa", err: errors.New("HTTP 401")}}.Search(context.Background(), "q", 1)
	if err == nil || err.Error() != "plan: quota; exa: HTTP 401" {
		t.Fatalf("err = %v", err)
	}
}

// The isolated request: one user message, the search option, no session
// tools, no cache write, and the thinking each provider accepts with search.
func TestPlanSearch_RequestShape(t *testing.T) {
	claude := &fakePlan{name: "anthropic", sources: hit("a")}
	b := newPlan(t, "anthropic", claude)
	if _, err := b.Search(context.Background(), "go release", 3); err != nil {
		t.Fatal(err)
	}
	req := claude.reqs[0]
	if len(req.Messages) != 1 || len(req.Tools) != 0 || req.Options.WebSearch == nil || req.Options.WebSearch.MaxUses != planMaxSearches ||
		req.Options.CacheRetention != core.CacheOff || req.Options.ThinkingLevel != "off" || *req.Options.MaxTokens != planMaxTokens {
		t.Fatalf("request = %+v", req)
	}
	if text := req.Messages[0].Content[0].Text; !strings.Contains(text, "<query>\ngo release\n</query>") || !strings.Contains(text, "up to 3 sources") {
		t.Errorf("prompt = %q", text)
	}

	codex := &fakePlan{name: "openai", sources: hit("o")}
	if _, err := newPlan(t, "", codex).Search(context.Background(), "q", 3); err != nil {
		t.Fatal(err)
	}
	if lvl := codex.reqs[0].Options.ThinkingLevel; lvl != "low" {
		t.Errorf("responses thinking = %q, want low", lvl)
	}
}

func TestPlanSearch_SessionPlanFirst(t *testing.T) {
	codex := &fakePlan{name: "openai", sources: hit("openai")}
	claude := &fakePlan{name: "anthropic", sources: hit("anthropic")}
	grok := &fakePlan{name: "xai", sources: hit("xai")}

	res, err := newPlan(t, "xai", codex, claude, grok).Search(context.Background(), "q", 5)
	if err != nil || res[0].Title != "xai" || grok.calls() != 1 || codex.calls() != 0 || claude.calls() != 0 {
		t.Fatalf("res=%+v err=%v calls=%d/%d/%d", res, err, codex.calls(), claude.calls(), grok.calls())
	}
	// A session on a provider with no plan (custom, local) keeps the order.
	res, err = newPlan(t, "nanogpt", codex, claude, grok).Search(context.Background(), "q", 5)
	if err != nil || res[0].Title != "openai" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestPlanSearch_FailureFallsToNextPlan(t *testing.T) {
	quota := &core.QuotaExceededError{Provider: "openai", Window: "weekly"}
	for name, codex := range map[string]*fakePlan{
		"quota 429":      {name: "openai", err: quota},
		"stream error":   {name: "openai", evErr: errors.New("token expired")},
		"no sources":     {name: "openai"},
		"attempt stalls": {name: "openai", block: true},
	} {
		t.Run(name, func(t *testing.T) {
			old := planAttemptTimeout
			planAttemptTimeout = 50 * time.Millisecond
			t.Cleanup(func() { planAttemptTimeout = old })
			claude := &fakePlan{name: "anthropic", sources: hit("anthropic")}
			res, err := newPlan(t, "openai", codex, claude).Search(context.Background(), "q", 5)
			if err != nil || len(res) != 1 || res[0].Title != "anthropic" || codex.calls() != 1 {
				t.Fatalf("res=%+v err=%v", res, err)
			}
		})
	}
}

func TestPlanSearch_AllPlansFail(t *testing.T) {
	codex := &fakePlan{name: "openai", err: errors.New("HTTP 429")}
	claude := &fakePlan{name: "anthropic", evErr: errors.New("overloaded")}
	_, err := newPlan(t, "", codex, claude).Search(context.Background(), "q", 5)
	if err == nil || !strings.Contains(err.Error(), "openai: HTTP 429") || !strings.Contains(err.Error(), "anthropic: overloaded") {
		t.Fatalf("err = %v", err)
	}
}

// A cancelled caller stops the cascade at once: no other plan is asked.
func TestPlanSearch_CancelStopsCascade(t *testing.T) {
	started := make(chan struct{})
	codex := &fakePlan{name: "openai", block: true, started: started}
	claude := &fakePlan{name: "anthropic", sources: hit("anthropic")}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-started; cancel() }()
	_, err := newPlan(t, "openai", codex, claude).Search(ctx, "q", 5)
	if !errors.Is(err, context.Canceled) || claude.calls() != 0 {
		t.Fatalf("err=%v claude calls=%d", err, claude.calls())
	}

	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	if _, err := newPlan(t, "", claude).Search(ctx, "q", 5); !errors.Is(err, context.Canceled) || claude.calls() != 0 {
		t.Fatalf("pre-cancelled: err=%v calls=%d", err, claude.calls())
	}
}

// Partial results survive a stream that broke after the search.
func TestPlanSearch_SourcesBeforeErrorAreKept(t *testing.T) {
	claude := &fakePlan{name: "anthropic", sources: hit("a"), evErr: errors.New("cut")}
	other := &fakePlan{name: "openai", sources: hit("o")}
	res, err := newPlan(t, "anthropic", claude, other).Search(context.Background(), "q", 5)
	if err != nil || res[0].Title != "a" || other.calls() != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

// auto: every plan failed, so the configured API answers. plan: no API.
func TestPlanSearch_AutoFallsBackToAPIAndPlanDoesNot(t *testing.T) {
	apiCalls := 0
	srv := serve(t, func(w http.ResponseWriter, r *http.Request) {
		apiCalls++
		writeJSON(t, w, map[string]any{"web": map[string]any{"results": []map[string]string{{"title": "FromAPI", "url": "https://api.example"}}}})
	})
	failing := NewPlanSearch(PlanSearchConfig{Plans: plansOf(&fakePlan{name: "openai", err: errors.New("429")}, &fakePlan{name: "anthropic", err: errors.New("401")})})

	b := resolveSearchBackend(ToolConfig{PlanSearch: failing, BraveAPIKey: "k"})
	fb, ok := b.(fallbackBackend)
	if !ok {
		t.Fatalf("auto = %#v", b)
	}
	fb.fallback = braveBackend{key: "k", endpoint: srv.URL}
	if text := runSearch(t, fb, map[string]any{"query": "q"}).Content[0].Text; !strings.Contains(text, "FromAPI") || apiCalls != 1 {
		t.Fatalf("auto fallback: %q (api calls %d)", text, apiCalls)
	}

	only := resolveSearchBackend(ToolConfig{PlanSearch: failing, BraveAPIKey: "k", WebSearch: &core.WebSearchConfig{Provider: "plan"}})
	res := runSearch(t, only, map[string]any{"query": "q"})
	if !res.IsError || !strings.Contains(res.Content[0].Text, "no connected plan could search") || apiCalls != 1 {
		t.Fatalf("plan only: %+v (api calls %d)", res, apiCalls)
	}
}

func TestPlanSearch_Timeouts(t *testing.T) {
	plan := NewPlanSearch(PlanSearchConfig{Plans: plansOf(&fakePlan{name: "openai"})})
	if got := searchTimeout(plan); got != planSearchTimeout {
		t.Errorf("plan timeout = %v", got)
	}
	if got := searchTimeout(braveBackend{}); got != apiSearchTimeout {
		t.Errorf("api timeout = %v", got)
	}
	if got := searchTimeout(fallbackBackend{primary: plan, fallback: braveBackend{}}); got != planSearchTimeout+apiSearchTimeout {
		t.Errorf("fallback timeout = %v", got)
	}
}

func TestMergeSources(t *testing.T) {
	got := mergeSources([]core.WebSource{
		{Title: "Downloads", URL: "https://go.dev/dl/"},
		{URL: "https://go.dev/doc/devel/release", Age: "Dec 8"},
		{URL: "ftp://bad"},
		{URL: "https://www.other.example/x"},
		{Title: "Release History", URL: "https://go.dev/doc/devel/release?utm_source=openai", Snippet: "go1.27.5"},
		{URL: "https://go.dev/doc/devel/release", Snippet: "go1.27.5"},
		{URL: "https://go.dev/doc/devel/release", Snippet: "released 2026-12-08"},
	}, 3)
	want := []SearchResult{
		{Title: "Release History", URL: "https://go.dev/doc/devel/release", Snippet: "go1.27.5 released 2026-12-08", Age: "Dec 8"},
		{Title: "Downloads", URL: "https://go.dev/dl/"},
		{Title: "other.example", URL: "https://www.other.example/x"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	for in, want := range map[string]string{
		"https://pkg.go.dev/golang.org/dl@v0.0.0/go1.27.5?utm_source=openai": "https://pkg.go.dev/golang.org/dl@v0.0.0/go1.27.5",
		"https://a.example/p?x=1&utm_source=openai#top":                      "https://a.example/p?x=1#top",
		"https://a.example/p?b=2&a=1":                                        "https://a.example/p?b=2&a=1",
	} {
		if got := cleanSourceURL(in); got != want {
			t.Errorf("cleanSourceURL(%q) = %q, want %q", in, got, want)
		}
	}
	if got := mergeSources(hit("a"), 0); len(got) != 0 {
		t.Errorf("count 0 = %+v", got)
	}
}
