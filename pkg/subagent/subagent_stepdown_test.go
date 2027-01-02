package subagent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestSubagentStepDown_FlagshipModels(t *testing.T) {
	cases := []struct {
		name     string
		parent   core.Model
		wantID   string
		wantProv string
	}{
		{
			name:     "claude-opus-5-6 steps down to claude-sonnet-5-6",
			parent:   core.Model{ID: "claude-opus-5-6", Provider: "anthropic"},
			wantID:   "claude-sonnet-5-6",
			wantProv: "anthropic",
		},
		{
			name:     "claude-opus-5-5 steps down to claude-sonnet-5-5",
			parent:   core.Model{ID: "claude-opus-5-5", Provider: "anthropic"},
			wantID:   "claude-sonnet-5-5",
			wantProv: "anthropic",
		},
		{
			name:     "claude-fable-5-2 steps down to claude-sonnet-5-6",
			parent:   core.Model{ID: "claude-fable-5-2", Provider: "anthropic"},
			wantID:   "claude-sonnet-5-6",
			wantProv: "anthropic",
		},
		{
			name:     "gpt-6.3-astra steps down to gpt-6.2-sol",
			parent:   core.Model{ID: "gpt-6.3-astra", Provider: "openai"},
			wantID:   "gpt-6.2-sol",
			wantProv: "openai",
		},
		{
			name:     "gpt-6.2-astra steps down to gpt-6.2-sol",
			parent:   core.Model{ID: "gpt-6.2-astra", Provider: "openai"},
			wantID:   "gpt-6.2-sol",
			wantProv: "openai",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotModel core.Model
			provider := newMockProvider(textResponse("done"))
			sub, _, _ := newSubagentTools(t, Config{
				DefaultModel: tc.parent,
				ProviderFactory: func(m core.Model) (core.Provider, error) {
					gotModel = m
					return provider, nil
				},
			})

			res, err := sub.Execute(context.Background(), map[string]any{"task": "check"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if res.IsError {
				t.Fatalf("unexpected error: %s", textOf(res))
			}
			if gotModel.ID != tc.wantID || gotModel.Provider != tc.wantProv {
				t.Fatalf("child model = %s/%s, want %s/%s", gotModel.Provider, gotModel.ID, tc.wantProv, tc.wantID)
			}
		})
	}
}

func TestSubagentStepDown_GeminiAndAntigravity(t *testing.T) {
	core.RegisterProviderModels("antigravity", []core.Model{
		{ID: "agy.gemini-4-carbon", Provider: "antigravity", Pricing: &core.Pricing{}},
		{ID: "agy.gemini-4-neon", Provider: "antigravity", Pricing: &core.Pricing{}},
		{ID: "agy.claude-opus-5-6", Provider: "antigravity", Pricing: &core.Pricing{}},
		{ID: "agy.claude-sonnet-5-6", Provider: "antigravity", Pricing: &core.Pricing{}},
	}, nil)
	t.Cleanup(func() { core.RegisterProviderModels("antigravity", nil, nil) })

	for _, tc := range []struct {
		parent core.Model
		wantID string
	}{
		{core.Model{ID: "agy.gemini-4-carbon", Provider: "antigravity"}, "agy.gemini-4-neon"},
		{core.Model{ID: "agy.claude-opus-5-6", Provider: "antigravity"}, "agy.claude-sonnet-5-6"},
	} {
		got, ok := core.SubagentStepDown(tc.parent)
		if !ok || got.ID != tc.wantID || got.Provider != "antigravity" {
			t.Fatalf("core.SubagentStepDown(%s) = %+v, %v; want antigravity/%s", tc.parent.ID, got, ok, tc.wantID)
		}
		def, _ := defaultModel(Config{DefaultModel: tc.parent}, ResumedTranscript{}, false, nil)
		if def.ID != tc.wantID {
			t.Fatalf("defaultModel(%s) = %s, want %s", tc.parent.ID, def.ID, tc.wantID)
		}
	}

	// Non-ACP provider with carbon/neon executes end-to-end.
	core.RegisterProviderModels("google", []core.Model{
		{ID: "gemini-4-carbon", Provider: "google"},
		{ID: "gemini-4-neon", Provider: "google"},
	}, nil)
	t.Cleanup(func() { core.RegisterProviderModels("google", nil, nil) })

	var gotModel core.Model
	provider := newMockProvider(textResponse("done"))
	sub, _, _ := newSubagentTools(t, Config{
		DefaultModel: core.Model{ID: "gemini-4-carbon", Provider: "google"},
		ProviderFactory: func(m core.Model) (core.Provider, error) {
			gotModel = m
			return provider, nil
		},
	})
	res, err := sub.Execute(context.Background(), map[string]any{"task": "check"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("unexpected error: %s", textOf(res))
	}
	if gotModel.ID != "gemini-4-neon" || gotModel.Provider != "google" {
		t.Fatalf("child model = %s/%s, want google/gemini-4-neon", gotModel.Provider, gotModel.ID)
	}
}

func TestSubagentStepDown_ExplicitModelRespected(t *testing.T) {
	var gotModel core.Model
	provider := newMockProvider(textResponse("done"))
	sub, _, _ := newSubagentTools(t, Config{
		DefaultModel: core.Model{ID: "gpt-6.3-astra", Provider: "openai"},
		ProviderFactory: func(m core.Model) (core.Provider, error) {
			gotModel = m
			return provider, nil
		},
	})

	res, err := sub.Execute(context.Background(), map[string]any{
		"task":  "hard task",
		"model": "gpt-6.3-astra",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("unexpected error: %s", textOf(res))
	}
	if gotModel.ID != "gpt-6.3-astra" {
		t.Fatalf("explicit flagship model was stepped down to %q", gotModel.ID)
	}
}

func TestSubagentStepDown_ResumeKeepsOwnModel(t *testing.T) {
	var gotModel core.Model
	provider := newMockProvider(textResponse("continued"))
	sub, _, _ := newSubagentTools(t, Config{
		DefaultModel:         core.Model{ID: "claude-opus-5-6", Provider: "anthropic"},
		DefaultSubagentModel: "gpt-6.2-sol",
		ProviderFactory: func(m core.Model) (core.Provider, error) {
			gotModel = m
			return provider, nil
		},
		TranscriptLoader: func(jobID string) (ResumedTranscript, error) {
			return ResumedTranscript{
				Model: "claude-opus-5-6",
				Messages: []core.AgentMessage{
					core.WrapMessage(core.NewUserMessage("first")),
					core.WrapMessage(core.Message{Role: "assistant", Content: []core.Content{core.TextContent("ok")}}),
				},
			}, nil
		},
	})

	res, err := sub.Execute(context.Background(), map[string]any{
		"task":   "continue",
		"resume": "job-1",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("unexpected error: %s", textOf(res))
	}
	if gotModel.ID != "claude-opus-5-6" {
		t.Fatalf("resumed subagent model = %q, want claude-opus-5-6", gotModel.ID)
	}
}

func TestSubagentDefaultModel_ConfigAndFallbacks(t *testing.T) {
	t.Run("uses configured subagent_default_model over step-down", func(t *testing.T) {
		var gotModel core.Model
		provider := newMockProvider(textResponse("done"))
		sub, _, _ := newSubagentTools(t, Config{
			DefaultModel:         core.Model{ID: "claude-opus-5-6", Provider: "anthropic"},
			DefaultSubagentModel: "gpt-6.2-sol",
			ProviderFactory: func(m core.Model) (core.Provider, error) {
				gotModel = m
				return provider, nil
			},
		})

		res, err := sub.Execute(context.Background(), map[string]any{"task": "check"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError {
			t.Fatalf("unexpected error: %s", textOf(res))
		}
		if gotModel.ID != "gpt-6.2-sol" {
			t.Fatalf("child model = %q, want gpt-6.2-sol", gotModel.ID)
		}
	})

	t.Run("respects subagent_allowed_models and falls back to step-down", func(t *testing.T) {
		var gotModel core.Model
		provider := newMockProvider(textResponse("done"))
		sub, _, _ := newSubagentTools(t, Config{
			DefaultModel:         core.Model{ID: "claude-opus-5-6", Provider: "anthropic"},
			DefaultSubagentModel: "gpt-6.2-sol",
			AllowedModels:        []string{"claude-sonnet-5-6"},
			ProviderFactory: func(m core.Model) (core.Provider, error) {
				gotModel = m
				return provider, nil
			},
		})

		res, err := sub.Execute(context.Background(), map[string]any{"task": "check"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError {
			t.Fatalf("unexpected error: %s", textOf(res))
		}
		if gotModel.ID != "claude-sonnet-5-6" {
			t.Fatalf("child model = %q, want claude-sonnet-5-6", gotModel.ID)
		}
	})

	t.Run("falls back to step-down when default model provider is unavailable", func(t *testing.T) {
		var gotModel core.Model
		provider := newMockProvider(textResponse("done"))
		sub, _, _ := newSubagentTools(t, Config{
			DefaultModel:         core.Model{ID: "claude-opus-5-6", Provider: "anthropic"},
			DefaultSubagentModel: "gpt-6.2-sol",
			ProviderFactory: func(m core.Model) (core.Provider, error) {
				if m.Provider == "openai" {
					return nil, errors.New("openai not authenticated")
				}
				gotModel = m
				return provider, nil
			},
		})

		res, err := sub.Execute(context.Background(), map[string]any{"task": "check"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError {
			t.Fatalf("unexpected error: %s", textOf(res))
		}
		if gotModel.ID != "claude-sonnet-5-6" {
			t.Fatalf("child model = %q, want claude-sonnet-5-6", gotModel.ID)
		}
	})

	t.Run("falls back to parent when step-down is disallowed or unavailable", func(t *testing.T) {
		var gotModel core.Model
		provider := newMockProvider(textResponse("done"))
		sub, _, _ := newSubagentTools(t, Config{
			DefaultModel:  core.Model{ID: "claude-opus-5-6", Provider: "anthropic"},
			AllowedModels: []string{"claude-opus-5-6"},
			ProviderFactory: func(m core.Model) (core.Provider, error) {
				gotModel = m
				return provider, nil
			},
		})

		res, err := sub.Execute(context.Background(), map[string]any{"task": "check"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError {
			t.Fatalf("unexpected error: %s", textOf(res))
		}
		if gotModel.ID != "claude-opus-5-6" {
			t.Fatalf("child model = %q, want claude-opus-5-6", gotModel.ID)
		}
	})

	t.Run("live reload updates default model without recreating tool", func(t *testing.T) {
		defaultSpec := "gpt-6.2-sol"
		var gotModel core.Model
		provider := newMockProvider(textResponse("first"), textResponse("second"))
		sub, _, _ := newSubagentTools(t, Config{
			DefaultModel:             core.Model{ID: "claude-opus-5-6", Provider: "anthropic"},
			LoadDefaultSubagentModel: func() string { return defaultSpec },
			ProviderFactory: func(m core.Model) (core.Provider, error) {
				gotModel = m
				return provider, nil
			},
		})

		if _, err := sub.Execute(context.Background(), map[string]any{"task": "one"}, nil); err != nil {
			t.Fatal(err)
		}
		if gotModel.ID != "gpt-6.2-sol" {
			t.Fatalf("first child model = %q, want gpt-6.2-sol", gotModel.ID)
		}

		defaultSpec = "claude-haiku-5-5"
		if _, err := sub.Execute(context.Background(), map[string]any{"task": "two"}, nil); err != nil {
			t.Fatal(err)
		}
		if gotModel.ID != "claude-haiku-5-5" {
			t.Fatalf("second child model = %q, want claude-haiku-5-5", gotModel.ID)
		}
	})
}

func TestSubagentStepDown_MidAndFastModelsUnchanged(t *testing.T) {
	for _, parent := range []core.Model{
		{ID: "claude-sonnet-5-6", Provider: "anthropic"},
		{ID: "claude-haiku-5-5", Provider: "anthropic"},
		{ID: "gpt-6.2-sol", Provider: "openai"},
		{ID: "gpt-6.1-terra", Provider: "openai"},
		{ID: "grok-4.7", Provider: "xai"},
	} {
		t.Run(parent.ID, func(t *testing.T) {
			var gotModel core.Model
			provider := newMockProvider(textResponse("done"))
			sub, _, _ := newSubagentTools(t, Config{
				DefaultModel: parent,
				ProviderFactory: func(m core.Model) (core.Provider, error) {
					gotModel = m
					return provider, nil
				},
			})

			res, err := sub.Execute(context.Background(), map[string]any{"task": "check"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if res.IsError {
				t.Fatalf("unexpected error: %s", textOf(res))
			}
			if gotModel.ID != parent.ID {
				t.Fatalf("child model = %q, want %q", gotModel.ID, parent.ID)
			}
		})
	}
}

func TestSubagentStepDown_ThinkingCompatibility(t *testing.T) {
	// Parent on Muse with "minimal" thinking and default subagent model gpt-6.2-sol
	// (which rejects "minimal") must fall back cleanly instead of failing.
	provider := newMockProvider(textResponse("done"))
	sub, _, _ := newSubagentTools(t, Config{
		DefaultModel:         core.Model{ID: "muse-spark-1.3", Provider: "meta"},
		CurrentThinkingLevel: func() string { return "minimal" },
		DefaultSubagentModel: "gpt-6.2-sol",
		ProviderFactory:      func(m core.Model) (core.Provider, error) { return provider, nil },
	})

	res, err := sub.Execute(context.Background(), map[string]any{"task": "check"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("incompatible parent thinking broke subagent launch: %s", textOf(res))
	}
}

func TestModelParamDescription_GenericStepDownBehavior(t *testing.T) {
	var desc string
	if err := json.Unmarshal([]byte(modelParamDescription(nil)), &desc); err != nil {
		t.Fatalf("invalid JSON from modelParamDescription: %v", err)
	}
	for _, want := range []string{"configured default", "steps down a tier", "resume"} {
		if !strings.Contains(desc, want) {
			t.Errorf("modelParamDescription missing %q: %s", want, desc)
		}
	}
	// After the dynamically generated alias list, the prose must stay
	// model-agnostic (no hardcoded model names or routing rules).
	idx := strings.Index(desc, "When omitted")
	if idx < 0 {
		t.Fatalf("missing behavior clause in description: %s", desc)
	}
	tail := strings.ToLower(desc[idx:])
	for _, forbidden := range []string{"haiku", "sonnet", "opus", "fable", "astra", "sol", "terra", "luna", "carbon", "neon", "helium"} {
		if strings.Contains(tail, forbidden) {
			t.Errorf("modelParamDescription behavior clause hardcodes model name %q: %s", forbidden, tail)
		}
	}
}
