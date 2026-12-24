package agent

import (
	"context"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestLLMMessagesUsesInlineImageVariantWithoutScope(t *testing.T) {
	cfg := loopConfig{model: core.Model{Provider: "anthropic"}}
	c := core.Content{Type: "image", Data: "original", MimeType: "image/gif", ModelData: "variant", ModelMimeType: "image/png"}
	input := []core.AgentMessage{{Message: core.Message{Role: "user", Content: []core.Content{c}}}}
	out, err := cfg.llmMessages(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if out[0].Content[0].Data != "variant" || out[0].Content[0].MimeType != "image/png" || out[0].Content[0].ModelData != "" {
		t.Fatalf("wrong model block: %+v", out[0].Content[0])
	}
	cfg.model.Provider = "openai"
	original, err := cfg.llmMessages(t.Context(), input)
	if err != nil || original[0].Content[0].Data != "original" {
		t.Fatal("wrong image after provider switch")
	}
	if input[0].Content[0].Data != "original" || input[0].Content[0].ModelData != "variant" {
		t.Fatal("history mutated")
	}
}

func TestAgentInlineImageVariantReachesProvider(t *testing.T) {
	called := false
	provider := NewMockProvider(func(req core.Request) (<-chan core.AssistantEvent, error) {
		called = true
		if got := req.Messages[0].Content[0]; got.Data != "variant" || got.MimeType != "image/png" {
			t.Errorf("provider got %+v", got)
		}
		return simpleTextResponse("done")(req)
	})
	ag, err := New(AgentConfig{Provider: provider, Model: core.Model{ID: "test-model", Provider: "anthropic"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = ag.SendWithContent(context.Background(), []core.Content{{Type: "image", Data: "original", MimeType: "image/gif", ModelData: "variant", ModelMimeType: "image/png"}})
	if err != nil {
		t.Fatal(err)
	}
	if !called || ag.Messages()[0].Content[0].Data != "original" {
		t.Fatal("provider was not called or history was changed")
	}
}
