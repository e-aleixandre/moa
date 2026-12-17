package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

const (
	braveSearchURL  = "https://api.search.brave.com/res/v1/web/search"
	exaSearchURL    = "https://api.exa.ai/search"
	tavilySearchURL = "https://api.tavily.com/search"

	maxSnippetChars = 600

	// apiSearchTimeout bounds one call to a search API.
	apiSearchTimeout = 30 * time.Second
)

// SearchResult is one hit, already reduced to what the model needs.
type SearchResult struct {
	Title   string
	URL     string
	Snippet string
	Age     string
}

// SearchBackend runs one web search. count is already clamped to 1..20.
// Implementations return ctx.Err() when the context is cancelled.
type SearchBackend interface {
	Name() string
	Search(ctx context.Context, query string, count int) ([]SearchResult, error)
}

// resolveSearchBackend picks the backend for cfg, or nil when web_search must
// not be registered. A search API is only used when the user named it (the
// web_search block or the legacy brave_api_key); the environment is read only
// for the key of an API already chosen.
func resolveSearchBackend(cfg ToolConfig) SearchBackend {
	ws := cfg.WebSearch
	if ws == nil {
		ws = &core.WebSearchConfig{}
	}
	switch ws.Provider {
	case core.WebSearchOff:
		return nil
	case core.WebSearchPlan:
		if !connected(cfg.PlanSearch) {
			return nil
		}
		return cfg.PlanSearch
	case "", core.WebSearchAuto:
		api := apiBackend(cfg, ws, ws.API)
		switch {
		case cfg.PlanSearch != nil && api != nil:
			// Chained even with no plan connected yet: a plan signed in
			// later is used by this session too.
			return fallbackBackend{primary: cfg.PlanSearch, fallback: api}
		case connected(cfg.PlanSearch):
			return cfg.PlanSearch
		}
		return api
	}
	return apiBackend(cfg, ws, ws.Provider)
}

// apiBackend builds the named API backend, or the legacy Brave one when name
// is empty and brave_api_key is set. nil when it is not ready to use.
func apiBackend(cfg ToolConfig, ws *core.WebSearchConfig, name string) SearchBackend {
	if name == "" {
		if cfg.BraveAPIKey == "" {
			return nil
		}
		return braveBackend{key: cfg.BraveAPIKey, endpoint: braveSearchURL}
	}
	key := ws.APIKey
	if key == "" && name == core.WebSearchBrave {
		key = cfg.BraveAPIKey
	}
	if key == "" && name != core.WebSearchSearxng {
		env := ws.APIKeyEnv
		if env == "" {
			env = core.DefaultAPIKeyEnv(name)
		}
		if env != "" {
			key = os.Getenv(env)
		}
	}
	switch name {
	case core.WebSearchBrave:
		if key != "" {
			return braveBackend{key: key, endpoint: braveSearchURL}
		}
	case core.WebSearchExa:
		if key != "" {
			return exaBackend{key: key, endpoint: exaSearchURL}
		}
	case core.WebSearchTavily:
		if key != "" {
			return tavilyBackend{key: key, endpoint: tavilySearchURL}
		}
	case core.WebSearchSearxng:
		if ws.URL != "" {
			return searxngBackend{base: ws.URL, key: ws.APIKey}
		}
	}
	return nil
}

// connected reports whether b can search now. A backend that depends on a
// sign-in (the plan backend) says so; any other non-nil backend can.
func connected(b SearchBackend) bool {
	if b == nil {
		return false
	}
	if c, ok := b.(interface{ Connected() bool }); ok {
		return c.Connected()
	}
	return true
}

// searchTimeout is how long web_search waits for b: a backend may declare
// its own (the plan cascade makes several requests), else apiSearchTimeout.
func searchTimeout(b SearchBackend) time.Duration {
	if t, ok := b.(interface{ Timeout() time.Duration }); ok {
		return t.Timeout()
	}
	return apiSearchTimeout
}

// fallbackBackend tries primary and, if it fails, the fallback API. A
// cancelled context is not a failure to retry.
type fallbackBackend struct{ primary, fallback SearchBackend }

func (f fallbackBackend) Name() string { return f.primary.Name() + "+" + f.fallback.Name() }

func (f fallbackBackend) Timeout() time.Duration {
	return searchTimeout(f.primary) + searchTimeout(f.fallback)
}

func (f fallbackBackend) Search(ctx context.Context, query string, count int) ([]SearchResult, error) {
	pctx, cancel := context.WithTimeout(ctx, searchTimeout(f.primary))
	res, err := f.primary.Search(pctx, query, count)
	cancel()
	if err == nil || ctx.Err() != nil {
		return res, err
	}
	res, ferr := f.fallback.Search(ctx, query, count)
	if ferr != nil && ctx.Err() == nil {
		return nil, fmt.Errorf("%s: %v; %s: %w", f.primary.Name(), err, f.fallback.Name(), ferr)
	}
	return res, ferr
}

// NewWebSearch creates the web_search tool for cfg. It returns the zero Tool
// when no backend is configured; RegisterWebSearch skips registration then.
func NewWebSearch(cfg ToolConfig) core.Tool {
	b := resolveSearchBackend(cfg)
	if b == nil {
		return core.Tool{}
	}
	return newWebSearchTool(b)
}

func newWebSearchTool(backend SearchBackend) core.Tool {
	return core.Tool{
		Name:        "web_search",
		Label:       "Web Search",
		Description: "Search the web. Returns ranked results with titles, URLs, and snippets.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"query": {
					"type": "string",
					"description": "Search query"
				},
				"count": {
					"type": "integer",
					"description": "Number of results (default: 5, max: 20)"
				}
			},
			"required": ["query"]
		}`),
		Effect: core.EffectReadOnly,
		Execute: func(ctx context.Context, params map[string]any, onUpdate func(core.Result)) (core.Result, error) {
			query := getString(params, "query", "")
			if query == "" {
				return core.ErrorResult("query is required"), nil
			}
			count := min(max(getInt(params, "count", 5), 1), 20)

			reqCtx, cancel := context.WithTimeout(ctx, searchTimeout(backend))
			defer cancel()

			results, err := backend.Search(reqCtx, query, count)
			if err != nil {
				if ctx.Err() != nil {
					return core.Result{}, ctx.Err()
				}
				return core.ErrorResult(fmt.Sprintf("web search failed: %v", err)), nil
			}
			if len(results) == 0 {
				return core.TextResult(fmt.Sprintf("No results found for: %s", query)), nil
			}
			if len(results) > count {
				results = results[:count]
			}
			return core.TextResult(formatSearchResults(results)), nil
		},
	}
}

func formatSearchResults(results []SearchResult) string {
	var b strings.Builder
	for i, r := range results {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "%d. %s\n", i+1, r.Title)
		fmt.Fprintf(&b, "   URL: %s\n", r.URL)
		if r.Age != "" {
			fmt.Fprintf(&b, "   Age: %s\n", r.Age)
		}
		if r.Snippet != "" {
			fmt.Fprintf(&b, "   %s\n", r.Snippet)
		}
	}
	return b.String()
}

// snippet collapses whitespace and caps the length so one verbose hit cannot
// flood the context.
func snippet(parts ...string) string {
	s := strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
	if r := []rune(s); len(r) > maxSnippetChars {
		s = string(r[:maxSnippetChars]) + "…"
	}
	return s
}

// searchHTTP sends req and decodes a 200 JSON body into out. Errors never
// include the request (and so never the key).
func searchHTTP(req *http.Request, out any) error {
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // drop the URL: it may carry the query or credentials
		}
		return err
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out); err != nil {
		return fmt.Errorf("parsing search results: %w", err)
	}
	return nil
}

func postJSON(ctx context.Context, endpoint string, header map[string]string, body any, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	return searchHTTP(req, out)
}

// --- Brave ---

type braveBackend struct{ key, endpoint string }

func (braveBackend) Name() string { return core.WebSearchBrave }

func (b braveBackend) Search(ctx context.Context, query string, count int) ([]SearchResult, error) {
	u := fmt.Sprintf("%s?q=%s&count=%d", b.endpoint, url.QueryEscape(query), count)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("X-Subscription-Token", b.key)
	var resp struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
				Age         string `json:"age"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := searchHTTP(req, &resp); err != nil {
		return nil, err
	}
	out := make([]SearchResult, 0, len(resp.Web.Results))
	for _, r := range resp.Web.Results {
		out = append(out, SearchResult{Title: r.Title, URL: r.URL, Snippet: snippet(r.Description), Age: r.Age})
	}
	return out, nil
}

// --- Exa ---

type exaBackend struct{ key, endpoint string }

func (exaBackend) Name() string { return core.WebSearchExa }

func (e exaBackend) Search(ctx context.Context, query string, count int) ([]SearchResult, error) {
	var resp struct {
		Results []struct {
			Title         string   `json:"title"`
			URL           string   `json:"url"`
			PublishedDate string   `json:"publishedDate"`
			Highlights    []string `json:"highlights"`
		} `json:"results"`
	}
	body := map[string]any{
		"query":      query,
		"numResults": count,
		"contents":   map[string]any{"highlights": map[string]any{"maxCharacters": maxSnippetChars}},
	}
	if err := postJSON(ctx, e.endpoint, map[string]string{"x-api-key": e.key}, body, &resp); err != nil {
		return nil, err
	}
	out := make([]SearchResult, 0, len(resp.Results))
	for _, r := range resp.Results {
		out = append(out, SearchResult{Title: r.Title, URL: r.URL, Snippet: snippet(r.Highlights...), Age: dateOnly(r.PublishedDate)})
	}
	return out, nil
}

func dateOnly(s string) string {
	if i := strings.IndexByte(s, 'T'); i > 0 {
		return s[:i]
	}
	return s
}

// --- Tavily ---

type tavilyBackend struct{ key, endpoint string }

func (tavilyBackend) Name() string { return core.WebSearchTavily }

func (t tavilyBackend) Search(ctx context.Context, query string, count int) ([]SearchResult, error) {
	var resp struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	body := map[string]any{"query": query, "max_results": count}
	if err := postJSON(ctx, t.endpoint, map[string]string{"Authorization": "Bearer " + t.key}, body, &resp); err != nil {
		return nil, err
	}
	out := make([]SearchResult, 0, len(resp.Results))
	for _, r := range resp.Results {
		out = append(out, SearchResult{Title: r.Title, URL: r.URL, Snippet: snippet(r.Content)})
	}
	return out, nil
}

// --- SearXNG ---

type searxngBackend struct{ base, key string }

func (searxngBackend) Name() string { return core.WebSearchSearxng }

func (s searxngBackend) Search(ctx context.Context, query string, count int) ([]SearchResult, error) {
	u := strings.TrimRight(s.base, "/") + "/search?format=json&q=" + url.QueryEscape(query)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("building request: %w", err)
	}
	if s.key != "" {
		req.Header.Set("Authorization", "Bearer "+s.key)
	}
	var resp struct {
		Results []struct {
			Title         string `json:"title"`
			URL           string `json:"url"`
			Content       string `json:"content"`
			PublishedDate string `json:"publishedDate"`
		} `json:"results"`
	}
	if err := searchHTTP(req, &resp); err != nil {
		return nil, err
	}
	out := make([]SearchResult, 0, count)
	for _, r := range resp.Results {
		if len(out) == count {
			break
		}
		out = append(out, SearchResult{Title: r.Title, URL: r.URL, Snippet: snippet(r.Content), Age: dateOnly(r.PublishedDate)})
	}
	return out, nil
}
