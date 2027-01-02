package provider

import (
	"context"
	"net/http"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/provider/xai"
	xaiunified "github.com/e-aleixandre/moa/pkg/provider/xai/unified"
)

type captureHostTransport struct {
	host string
}

func (c *captureHostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	c.host = req.URL.Host
	return nil, context.Canceled
}

func TestFactoryXAIRoutingIsolation(t *testing.T) {
	model := core.Model{ID: "grok-5-beta", Provider: "xai"}

	// 1. API key MUST route exclusively to api.x.ai (never api2.cursor.sh).
	apiTransport := &captureHostTransport{}
	pAPI, err := New(model, Config{
		APIKey:     "xai-api-key-test",
		AuthKind:   AuthKindAPIKey,
		Backend:    "xai-unified", // even if somehow set, API key must stay on api.x.ai
		HTTPClient: &http.Client{Transport: apiTransport},
	})
	if err != nil {
		t.Fatalf("New api_key: %v", err)
	}
	if _, ok := pAPI.(*xai.XAI); !ok {
		t.Fatalf("api_key returned %T, want *xai.XAI", pAPI)
	}
	_, _ = pAPI.Stream(context.Background(), core.Request{
		Model:    model,
		Messages: []core.Message{{Role: "user", Content: []core.Content{core.TextContent("hi")}}},
	})
	if apiTransport.host != "api.x.ai" {
		t.Fatalf("api_key routed to %q, want api.x.ai", apiTransport.host)
	}

	// 2. Legacy OAuth routes to cli-chat-proxy.grok.com.
	legacyTransport := &captureHostTransport{}
	pLegacy, err := New(model, Config{
		APIKey:     "legacy-oauth-tok",
		IsOAuth:    true,
		AuthKind:   AuthKindOAuth,
		HTTPClient: &http.Client{Transport: legacyTransport},
	})
	if err != nil {
		t.Fatalf("New legacy oauth: %v", err)
	}
	if _, ok := pLegacy.(*xai.XAI); !ok {
		t.Fatalf("legacy oauth returned %T, want *xai.XAI", pLegacy)
	}
	_, _ = pLegacy.Stream(context.Background(), core.Request{
		Model:    model,
		Messages: []core.Message{{Role: "user", Content: []core.Content{core.TextContent("hi")}}},
	})
	if legacyTransport.host != "cli-chat-proxy.grok.com" {
		t.Fatalf("legacy oauth routed to %q, want cli-chat-proxy.grok.com", legacyTransport.host)
	}

	// 3. Unified OAuth routes to api2.cursor.sh via *unified.Unified.
	unifiedTransport := &captureHostTransport{}
	pUnified, err := New(model, Config{
		APIKey:     "unified-jwt",
		IsOAuth:    true,
		AuthKind:   AuthKindOAuth,
		Backend:    "xai-unified",
		HTTPClient: &http.Client{Transport: unifiedTransport},
	})
	if err != nil {
		t.Fatalf("New unified oauth: %v", err)
	}
	if _, ok := pUnified.(*xaiunified.Unified); !ok {
		t.Fatalf("unified oauth returned %T, want *unified.Unified", pUnified)
	}
	_, _ = pUnified.Stream(context.Background(), core.Request{
		Model:    model,
		Messages: []core.Message{{Role: "user", Content: []core.Content{core.TextContent("hi")}}},
	})
	if unifiedTransport.host != "api2.cursor.sh" {
		t.Fatalf("unified oauth routed to %q, want api2.cursor.sh", unifiedTransport.host)
	}
}
