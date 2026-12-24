package compat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/internal/testenv"
	"github.com/e-aleixandre/moa/pkg/core"
)

func TestMain(m *testing.M) { os.Exit(testenv.Run(m)) }

type captured struct {
	path, auth string
	body       map[string]any
}

func serve(t *testing.T, status int, sse string) (*httptest.Server, *captured) {
	t.Helper()
	got := &captured{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got.path, got.auth = r.URL.Path, r.Header.Get("Authorization")
		got.body = nil
		if err := json.Unmarshal(b, &got.body); err != nil {
			t.Error(err)
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, sse)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sse)
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

func run(t *testing.T, p *Provider, req core.Request) ([]core.AssistantEvent, error) {
	t.Helper()
	ch, err := p.Stream(context.Background(), req)
	if err != nil {
		return nil, err
	}
	var evs []core.AssistantEvent
	for e := range ch {
		evs = append(evs, e)
	}
	return evs, nil
}

func chatReq() core.Request {
	return core.Request{
		Model:    core.Model{ID: "m1", Provider: "local", MaxOutput: 4096},
		System:   "sys",
		Messages: []core.Message{{Role: "user", Content: []core.Content{core.TextContent("hi")}}},
	}
}

func last(evs []core.AssistantEvent) core.AssistantEvent { return evs[len(evs)-1] }

const chatText = `data: {"model":"m1","choices":[{"delta":{"content":"Hel"}}]}

data: {"choices":[{"delta":{"content":"lo"},"finish_reason":"stop"}]}

data: {"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":7,"total_tokens":107,"prompt_tokens_details":{"cached_tokens":40}}}

data: [DONE]

`

func TestChatTextUsageAndRequest(t *testing.T) {
	srv, got := serve(t, 200, chatText)
	p, err := New(core.CustomProvider{ID: "local", BaseURL: srv.URL + "/v1/"}, "sekret")
	if err != nil {
		t.Fatal(err)
	}
	evs, err := run(t, p, chatReq())
	if err != nil {
		t.Fatal(err)
	}
	if got.path != "/v1/chat/completions" || got.auth != "Bearer sekret" {
		t.Fatalf("path=%q auth=%q", got.path, got.auth)
	}
	if got.body["stream"] != true || got.body["max_tokens"] == nil {
		t.Fatalf("body %v", got.body)
	}
	if _, ok := got.body["reasoning_effort"]; ok {
		t.Fatal("reasoning sent for a model without thinking levels")
	}
	end := last(evs)
	if end.Type != core.ProviderEventDone {
		t.Fatalf("terminal %v", end)
	}
	m := end.Message
	if m.Content[0].Text != "Hello" || m.StopReason != "end_turn" || m.Provider != "local" {
		t.Fatalf("msg %+v", m)
	}
	if u := m.Usage; u.Input != 60 || u.CacheRead != 40 || u.Output != 7 || u.TotalTokens != 107 {
		t.Fatalf("usage %+v", u)
	}
}

func TestChatNoKeyNoAuthHeader(t *testing.T) {
	srv, got := serve(t, 200, chatText)
	p, _ := New(core.CustomProvider{ID: "local", BaseURL: srv.URL}, "")
	if _, err := run(t, p, chatReq()); err != nil {
		t.Fatal(err)
	}
	if got.auth != "" {
		t.Fatalf("auth header %q", got.auth)
	}
}

func TestChatToolCallsAndReplay(t *testing.T) {
	sse := `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"read","arguments":""}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"a.go\"}"}},{"index":1,"id":"c2","function":{"name":"ls","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`
	srv, got := serve(t, 200, sse)
	p, _ := New(core.CustomProvider{ID: "local", BaseURL: srv.URL}, "k")
	req := chatReq()
	req.Tools = []core.ToolSpec{{Name: "read", Description: "d", Parameters: json.RawMessage(`{"type":"object"}`)}}
	evs, err := run(t, p, req)
	if err != nil {
		t.Fatal(err)
	}
	m := last(evs).Message
	if m == nil || m.StopReason != "tool_use" || len(m.Content) != 2 {
		t.Fatalf("msg %+v", last(evs))
	}
	if m.Content[0].ToolCallID != "c1" || m.Content[0].Arguments["path"] != "a.go" || m.Content[1].ToolName != "ls" {
		t.Fatalf("calls %+v", m.Content)
	}
	if got.body["tools"] == nil {
		t.Fatal("tools missing")
	}

	// Replay: assistant tool calls followed by tool results (with an image).
	req.Messages = append(req.Messages, *m,
		core.Message{Role: "tool_result", ToolCallID: "c1", Content: []core.Content{core.TextContent("file"), core.ImageContent("iVBORw0KGgo=", "image/png")}},
		core.Message{Role: "tool_result", ToolCallID: "c2", Content: []core.Content{core.TextContent("ok")}})
	srv2, got2 := serve(t, 200, chatText)
	p2, _ := New(core.CustomProvider{ID: "local", BaseURL: srv2.URL}, "k")
	if _, err := run(t, p2, req); err != nil {
		t.Fatal(err)
	}
	msgs := got2.body["messages"].([]any)
	roles := []string{}
	for _, x := range msgs {
		roles = append(roles, x.(map[string]any)["role"].(string))
	}
	if strings.Join(roles, ",") != "system,user,assistant,tool,tool,user" {
		t.Fatalf("roles %v", roles)
	}
	a := msgs[2].(map[string]any)
	calls := a["tool_calls"].([]any)
	fn := calls[0].(map[string]any)["function"].(map[string]any)
	if fn["name"] != "read" || fn["arguments"] != `{"path":"a.go"}` {
		t.Fatalf("assistant %v", a)
	}
	tool := msgs[3].(map[string]any)
	if tool["tool_call_id"] != "c1" || tool["content"] != "file" {
		t.Fatalf("tool %v", tool)
	}
}

func TestChatThinkingOnlyWhenDeclared(t *testing.T) {
	core.RegisterProviderModels("local", []core.Model{{ID: "think", Provider: "local"}, {ID: "plain", Provider: "local"}},
		map[string][]string{"think": {"low", "high"}, "plain": {}})
	t.Cleanup(func() { core.RegisterProviderModels("local", nil, nil) })
	srv, got := serve(t, 200, chatText)
	p, _ := New(core.CustomProvider{ID: "local", BaseURL: srv.URL}, "")
	for id, want := range map[string]any{"think": "high", "plain": nil, "unknown": nil} {
		req := chatReq()
		req.Model.ID = id
		req.Options.ThinkingLevel = "high"
		if _, err := run(t, p, req); err != nil {
			t.Fatal(err)
		}
		if got.body["reasoning_effort"] != want {
			t.Fatalf("%s: reasoning_effort=%v want %v", id, got.body["reasoning_effort"], want)
		}
	}
}

func TestChatReasoningStreamedNotStored(t *testing.T) {
	sse := `data: {"choices":[{"delta":{"reasoning_content":"hmm"}}]}

data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}

`
	srv, _ := serve(t, 200, sse)
	p, _ := New(core.CustomProvider{ID: "local", BaseURL: srv.URL}, "")
	evs, _ := run(t, p, chatReq())
	var thinking string
	for _, e := range evs {
		if e.Type == core.ProviderEventThinkingDelta {
			thinking += e.Delta
		}
	}
	if thinking != "hmm" || len(last(evs).Message.Content) != 1 {
		t.Fatalf("thinking=%q evs=%+v", thinking, last(evs))
	}
}

func TestChatLengthDropsTruncatedCall(t *testing.T) {
	sse := `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"w","arguments":"{\"a\":"}}]},"finish_reason":"length"}]}

data: [DONE]

`
	srv, _ := serve(t, 200, sse)
	p, _ := New(core.CustomProvider{ID: "local", BaseURL: srv.URL}, "")
	evs, _ := run(t, p, chatReq())
	m := last(evs).Message
	if m == nil || m.StopReason != "max_tokens" || len(m.Content) != 0 {
		t.Fatalf("%+v", last(evs))
	}
}

func TestChatStreamFailures(t *testing.T) {
	cases := map[string]string{
		"midstream error":  "data: {\"error\":{\"message\":\"boom sekret-key\"}}\n\n",
		"truncated":        "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n",
		"malformed args":   "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c\",\"function\":{\"name\":\"w\",\"arguments\":\"{bad\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n",
		"empty completion": "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n",
	}
	for name, sse := range cases {
		t.Run(name, func(t *testing.T) {
			srv, _ := serve(t, 200, sse)
			p, _ := New(core.CustomProvider{ID: "local", BaseURL: srv.URL}, "sekret-key")
			evs, err := run(t, p, chatReq())
			if err != nil {
				t.Fatal(err)
			}
			e := last(evs)
			if e.Type != core.ProviderEventError || e.Error == nil {
				t.Fatalf("terminal %+v", e)
			}
			if strings.Contains(e.Error.Error(), "sekret-key") {
				t.Fatal("key leaked")
			}
			if name == "empty completion" {
				var er *core.EmptyResponseError
				if !errors.As(e.Error, &er) {
					t.Fatalf("%T", e.Error)
				}
			}
		})
	}
}

func TestHTTPErrors(t *testing.T) {
	srv, _ := serve(t, 401, `{"error":"bad key sekret-key"}`)
	p, _ := New(core.CustomProvider{ID: "local", BaseURL: srv.URL}, "sekret-key")
	_, err := run(t, p, chatReq())
	var ae *core.ProviderAuthError
	if !errors.As(err, &ae) || ae.Status != 401 || strings.Contains(err.Error(), "sekret-key") {
		t.Fatalf("err %v", err)
	}

	srv, _ = serve(t, 400, `{"error":"context too long, key sekret-key"}`)
	p, _ = New(core.CustomProvider{ID: "local", BaseURL: srv.URL}, "sekret-key")
	_, err = run(t, p, chatReq())
	if err == nil || !strings.Contains(err.Error(), "HTTP 400") || !strings.Contains(err.Error(), "context too long") || strings.Contains(err.Error(), "sekret-key") {
		t.Fatalf("err %v", err)
	}
}

func TestResponsesStyle(t *testing.T) {
	sse := "data: " + `{"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"m"}}` + "\n\n" +
		"data: " + `{"type":"response.output_text.delta","output_index":0,"delta":"yo"}` + "\n\n" +
		"data: " + `{"type":"response.completed","response":{"status":"completed","model":"m1","output":[],"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12,"input_tokens_details":{"cached_tokens":4}}}}` + "\n\n"
	srv, got := serve(t, 200, sse)
	p, err := New(core.CustomProvider{ID: "local", BaseURL: srv.URL + "/v1", APIStyle: "responses"}, "k")
	if err != nil {
		t.Fatal(err)
	}
	req := chatReq()
	req.Options.ThinkingLevel = "high"
	evs, err := run(t, p, req)
	if err != nil {
		t.Fatal(err)
	}
	if got.path != "/v1/responses" || got.auth != "Bearer k" {
		t.Fatalf("path=%q auth=%q", got.path, got.auth)
	}
	if _, ok := got.body["reasoning"]; ok {
		t.Fatal("reasoning sent for a model without thinking levels")
	}
	m := last(evs).Message
	if m == nil || m.Content[0].Text != "yo" || m.Provider != "local" || m.Usage.Input != 6 || m.Usage.CacheRead != 4 {
		t.Fatalf("%+v", last(evs))
	}
}

func TestNewValidation(t *testing.T) {
	for _, cp := range []core.CustomProvider{
		{ID: "x", BaseURL: "localhost:8080/v1"},
		{ID: "x", BaseURL: "ftp://h/v1"},
		{ID: "x", BaseURL: "http://h/v1", APIStyle: "bogus"},
	} {
		if _, err := New(cp, ""); err == nil {
			t.Fatalf("accepted %+v", cp)
		}
	}
}

func TestContextCancel(t *testing.T) {
	srv, _ := serve(t, 200, chatText)
	p, _ := New(core.CustomProvider{ID: "local", BaseURL: srv.URL}, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Stream(ctx, chatReq()); err == nil {
		t.Fatal("expected error")
	}
}

func TestChatParallelCallsWithoutIndex(t *testing.T) {
	srv, _ := serve(t, 200, `data: {"choices":[{"delta":{"tool_calls":[{"id":"a","function":{"name":"one","arguments":"{}"}},{"id":"b","function":{"name":"two","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`)
	p, err := New(core.CustomProvider{ID: "local", BaseURL: srv.URL}, "")
	if err != nil {
		t.Fatal(err)
	}
	events, err := run(t, p, chatReq())
	if err != nil {
		t.Fatal(err)
	}
	msg := last(events).Message
	if msg == nil || len(msg.Content) != 2 || msg.Content[1].ToolCallID != "b" {
		t.Fatal(last(events))
	}
}

// A damaged session may be reopened with an external Chat Completions
// model. Filter before extracting images, or an orphan can become a user row.
func TestChatBodyDropsUnpairedTools(t *testing.T) {
	req := core.Request{Messages: []core.Message{
		{Role: "tool_result", ToolCallID: "lost", Content: []core.Content{core.TextContent("unpaired"), core.ImageContent("QUJD", "image/png")}},
		{Role: "assistant", Content: []core.Content{core.ToolCallContent("live", "read", nil), core.ToolCallContent("late", "read", nil)}},
		{Role: "tool_result", ToolCallID: "live", Content: []core.Content{core.TextContent("kept")}},
		core.NewUserMessage("continue"),
		{Role: "tool_result", ToolCallID: "late", Content: []core.Content{core.TextContent("unpaired"), core.ImageContent("QUJD", "image/png")}},
	}}
	b, err := buildChatBody(req)
	if err != nil {
		t.Fatal(err)
	}
	body := string(b)
	if strings.Contains(body, "late") || strings.Contains(body, "unpaired") || strings.Contains(body, "image_url") || !strings.Contains(body, `"tool_call_id":"live"`) || !strings.Contains(body, "kept") {
		t.Fatalf("unexpected chat request: %s", body)
	}
	if len(req.Messages[1].Content) != 2 {
		t.Fatal("mutated history")
	}
}
