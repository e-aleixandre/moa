package anthropic

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestWebSearchTool_OnlyWhenAsked(t *testing.T) {
	req := core.Request{
		Model:    core.Model{ID: "claude-haiku-5-5", Provider: "anthropic"},
		Messages: []core.Message{core.NewUserMessage("q")},
		Tools:    []core.ToolSpec{{Name: "read", Parameters: json.RawMessage(`{"type":"object"}`)}},
	}
	body, err := buildRequestBody(req, true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "web_search") {
		t.Fatalf("session request carries the server tool: %s", body)
	}

	req.Options.WebSearch = &core.NativeWebSearch{MaxUses: 2}
	body, err = buildRequestBody(req, true)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Tools []map[string]any `json:"tools"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	last := got.Tools[len(got.Tools)-1]
	if last["type"] != "web_search_20250305" || last["name"] != "web_search" || last["max_uses"] != float64(2) || last["cache_control"] != nil {
		t.Fatalf("server tool = %v", last)
	}
}

func TestWebSearch_ResultsAndCitationsReported(t *testing.T) {
	var got []core.WebSource
	a := New("test-key")
	state := &streamState{onWebSource: func(s core.WebSource) { got = append(got, s) }}
	for _, ev := range [][2]string{
		{"content_block_start", `{"index":0,"content_block":{"type":"server_tool_use","id":"s1","name":"web_search"}}`},
		{"content_block_stop", `{"index":0}`},
		{"content_block_start", `{"index":1,"content_block":{"type":"web_search_tool_result","tool_use_id":"s1","content":[{"type":"web_search_result","title":"T","url":"https://a.example","encrypted_content":"E","page_age":"May 1"}]}}`},
		{"content_block_stop", `{"index":1}`},
		{"content_block_start", `{"index":2,"content_block":{"type":"web_search_tool_result","tool_use_id":"s2","content":{"type":"web_search_tool_result_error","error_code":"too_many_requests"}}}`},
		{"content_block_stop", `{"index":2}`},
		{"content_block_start", `{"index":3,"content_block":{"type":"text","text":""}}`},
		{"content_block_delta", `{"index":3,"delta":{"type":"citations_delta","citation":{"type":"web_search_result_location","url":"https://a.example","title":"T","cited_text":"fact"}}}`},
		{"content_block_delta", `{"index":3,"delta":{"type":"text_delta","text":"answer"}}`},
		{"content_block_stop", `{"index":3}`},
	} {
		a.mapEvent(ev[0], ev[1], state)
	}
	want := []core.WebSource{{Title: "T", URL: "https://a.example", Age: "May 1"}, {Title: "T", URL: "https://a.example", Snippet: "fact"}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("sources = %+v", got)
	}
	// The encrypted result blocks stay out of the message's content.
	for _, c := range state.message.Content {
		if c.Text != "" && c.Text != "answer" || c.Thinking != "" || c.ThinkingSignature != "" {
			t.Fatalf("content = %+v", state.message.Content)
		}
	}
	if text := state.message.Content[3].Text; text != "answer" {
		t.Fatalf("text = %q", text)
	}
}
