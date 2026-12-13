package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/e-aleixandre/moa/pkg/auth"
	"github.com/e-aleixandre/moa/pkg/core"
)

func TestCustomProviderFromGlobalConfig(t *testing.T) {
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	t.Setenv("LAB_API_KEY", "local-fixture")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model  string
			Stream bool
			Tools  []json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.Stream || req.Model != "org/Lab" || len(req.Tools) != 1 || r.Method != "POST" || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer local-fixture" {
			t.Error("unexpected request")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"lookup","arguments":"{\"x\":"}}]}}]}

`)
		w.(http.Flusher).Flush()
		_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"3}"}}]},"finish_reason":"tool_calls"}]}

data: {"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":10}}

data: [DONE]

`)
	}))
	defer srv.Close()
	file := core.ConfigSubdir("config.json")
	config := fmt.Sprintf(`{"custom_providers":[{"id":"lab","base_url":"%s/v1","api_key_env":"LAB_API_KEY","models":[{"id":"org/Lab","pricing":{"input":1,"output":2}}]}]}`, srv.URL)
	if err := os.WriteFile(file, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	core.LoadGlobalConfig()
	defer func() { _ = os.Remove(file); core.LoadGlobalConfig() }()
	model, ok := core.ResolveModel("lab/org/Lab")
	if !ok {
		t.Fatal(model)
	}
	build, err := buildProvider(model, auth.NewStore(""))
	if err != nil {
		t.Fatal(err)
	}
	events, err := build.Provider.Stream(context.Background(), core.Request{Model: model, Tools: []core.ToolSpec{{Name: "lookup"}}})
	if err != nil {
		t.Fatal(err)
	}
	var msg *core.Message
	for ev := range events {
		if ev.Error != nil {
			t.Fatal(ev.Error)
		}
		if ev.Message != nil {
			msg = ev.Message
		}
	}
	if msg == nil || msg.StopReason != "tool_use" || len(msg.Content) != 1 || msg.Content[0].Arguments["x"] != float64(3) || msg.Usage == nil || model.Pricing.Cost(*msg.Usage) != 0.00012 {
		t.Fatalf("unexpected result: %+v", msg)
	}
}
