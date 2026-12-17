package responses

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestWebSearchTool_GatedByDialect(t *testing.T) {
	req := core.Request{Model: core.Model{ID: "m"}, Messages: []core.Message{core.NewUserMessage("q")}}
	body, _ := BuildRequestBody(req, Dialect{SupportsWebSearch: true})
	if strings.Contains(string(body), "web_search") {
		t.Fatalf("unasked request carries web_search: %s", body)
	}
	req.Options.WebSearch = &core.NativeWebSearch{}
	if body, _ := BuildRequestBody(req, Dialect{}); strings.Contains(string(body), "web_search") {
		t.Fatalf("a dialect without web search got it: %s", body)
	}
	body, _ = BuildRequestBody(req, Dialect{SupportsWebSearch: true})
	if s := string(body); !strings.Contains(s, `"tools":[{"type":"web_search"}]`) || !strings.Contains(s, `"tool_choice":"auto"`) || strings.Contains(s, "action.sources") {
		t.Fatalf("body = %s", s)
	}
	body, _ = BuildRequestBody(req, Dialect{SupportsWebSearch: true, WebSearchSources: true})
	if s := string(body); !strings.Contains(s, `"include":["reasoning.encrypted_content","web_search_call.action.sources"]`) {
		t.Fatalf("body = %s", s)
	}
}

func TestWebSearch_SourcesAndCitationsReported(t *testing.T) {
	text := "Intro line\n- Go 1.27.5 is out ([go.dev](https://go.dev/r?utm_source=openai)). See [docs](https://go.dev/doc)."
	start := len([]rune("Intro line\n- Go 1.27.5 is out "))
	sse := strings.Join([]string{
		`data: {"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","id":"ws","status":"completed","action":{"type":"search","sources":[{"type":"url","url":"https://go.dev/dl/"}]}}}`,
		`data: {"type":"response.output_item.added","output_index":1,"item":{"type":"message","id":"m","content":[]}}`,
		`data: {"type":"response.output_item.done","output_index":1,"item":{"type":"message","id":"m","content":[{"type":"output_text","text":` + quote(text) + `,"annotations":[{"type":"url_citation","url":"https://go.dev/r?utm_source=openai","title":"R","start_index":` + strconv.Itoa(start) + `,"end_index":0},{"type":"file_citation","url":"x"}]}]}}`,
		`data: {"type":"response.completed","response":{"id":"r","status":"completed"}}`,
	}, "\n\n") + "\n\n"
	var got []core.WebSource
	ch := make(chan core.AssistantEvent, 32)
	Consume(context.Background(), strings.NewReader(sse), ch, StreamConfig{Provider: "openai", Model: "m",
		WebSearch: &core.NativeWebSearch{OnSource: func(s core.WebSource) { got = append(got, s) }}})
	close(ch)
	want := []core.WebSource{{URL: "https://go.dev/dl/"}, {Title: "R", URL: "https://go.dev/r?utm_source=openai", Snippet: "Go 1.27.5 is out. See docs."}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("sources = %+v", got)
	}
}

func quote(s string) string { return `"` + strings.NewReplacer(`"`, `\"`, "\n", `\n`).Replace(s) + `"` }
