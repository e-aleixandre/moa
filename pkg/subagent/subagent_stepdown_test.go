package subagent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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

func TestSubagentStepDown_NoStringHeuristicsForCustomOrACP(t *testing.T) {
	core.RegisterProviderModels("antigravity", []core.Model{
		{ID: "agy.gemini-4-carbon", Provider: "antigravity", Pricing: &core.Pricing{}},
		{ID: "agy.gemini-4-neon", Provider: "antigravity", Pricing: &core.Pricing{}},
		{ID: "agy.claude-opus-5-6", Provider: "antigravity", Pricing: &core.Pricing{}},
		{ID: "agy.claude-sonnet-5-6", Provider: "antigravity", Pricing: &core.Pricing{}},
	}, nil)
	t.Cleanup(func() { core.RegisterProviderModels("antigravity", nil, nil) })

	for _, parent := range []core.Model{
		{ID: "agy.gemini-4-carbon", Provider: "antigravity"},
		{ID: "agy.claude-opus-5-6", Provider: "antigravity"},
		{ID: "claude-opus-5-6", Provider: "opencode"},
		{ID: "claude-opus-5-6", Provider: "custom-proxy"},
		{ID: "gemini-4-carbon", Provider: "google"},
	} {
		if got, ok := core.SubagentStepDown(parent); ok {
			t.Fatalf("core.SubagentStepDown(%s/%s) = %+v, true; want false", parent.Provider, parent.ID, got)
		}
	}

	// Custom-provider model with a flagship-looking ID inherits itself unchanged.
	var gotModel core.Model
	provider := newMockProvider(textResponse("done"))
	sub, _, _ := newSubagentTools(t, Config{
		DefaultModel: core.Model{ID: "claude-opus-5-6", Provider: "custom-proxy"},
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
	if gotModel.ID != "claude-opus-5-6" || gotModel.Provider != "custom-proxy" {
		t.Fatalf("child model = %s/%s, want custom-proxy/claude-opus-5-6", gotModel.Provider, gotModel.ID)
	}
}

func TestSubagentStepDown_ExplicitModelRespected(t *testing.T) {
	var gotModel core.Model
	defaultLookups := 0
	credChecks := 0
	provider := newMockProvider(textResponse("done"))
	sub, _, _ := newSubagentTools(t, Config{
		DefaultModel: core.Model{ID: "gpt-6.3-astra", Provider: "openai"},
		LoadDefaultSubagentModel: func() string {
			defaultLookups++
			return "claude-sonnet-5-6"
		},
		ProviderCredentialAvailable: func(string) bool {
			credChecks++
			return true
		},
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
	if defaultLookups != 0 || credChecks != 0 {
		t.Fatalf("explicit model should skip implicit default resolution: defaultLookups=%d credChecks=%d", defaultLookups, credChecks)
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

	t.Run("falls back to step-down when default model provider has no credentials even if ProviderFactory succeeds", func(t *testing.T) {
		var factoryModels []core.Model
		provider := newMockProvider(textResponse("done"))
		sub, _, _ := newSubagentTools(t, Config{
			DefaultModel:         core.Model{ID: "claude-opus-5-6", Provider: "anthropic"},
			DefaultSubagentModel: "gpt-6.2-sol",
			ProviderCredentialAvailable: func(p string) bool {
				return p == "anthropic"
			},
			// Mirrors real buildProvider: constructs an openai provider lazily
			// without failing upfront for missing credentials.
			ProviderFactory: func(m core.Model) (core.Provider, error) {
				factoryModels = append(factoryModels, m)
				if m.Provider == "openai" {
					return newMockProvider(func(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
						return nil, errors.New("no openai credentials")
					}), nil
				}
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
		if len(factoryModels) != 1 || factoryModels[0].ID != "claude-sonnet-5-6" {
			t.Fatalf("ProviderFactory calls = %+v, want single call for claude-sonnet-5-6", factoryModels)
		}
	})

	t.Run("daybreak default under daybreak-only allowlist skips when transport cannot apply daybreak", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			catalog     core.DaybreakAvailability
			wantModel   string
			wantProgram string
		}{
			{
				name:        "api-key transport without oauth falls back to parent",
				catalog:     core.DaybreakAvailability{Transport: false, Known: false},
				wantModel:   "claude-opus-5-6",
				wantProgram: "",
			},
			{
				name:        "catalog rejects model falls back to parent",
				catalog:     core.DaybreakAvailability{Transport: true, Known: true, Models: map[string]bool{"gpt-6-sol": false}},
				wantModel:   "claude-opus-5-6",
				wantProgram: "",
			},
			{
				name:        "oauth transport supporting daybreak uses gpt-6-sol with daybreak",
				catalog:     core.DaybreakAvailability{Transport: true, Known: true, Models: map[string]bool{"gpt-6-sol": true}},
				wantModel:   "gpt-6-sol",
				wantProgram: core.DaybreakAccessProgram,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var gotReq core.Request
				catalogReads := 0
				sub, _, _ := newSubagentTools(t, Config{
					DefaultModel:         core.Model{ID: "claude-opus-5-6", Provider: "anthropic"},
					DefaultSubagentModel: "daybreak",
					AllowedModels:        []string{"daybreak"},
					DaybreakCatalog: func() core.DaybreakAvailability {
						catalogReads++
						return tc.catalog
					},
					ProviderFactory: func(m core.Model) (core.Provider, error) {
						return newMockProvider(func(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
							gotReq = req
							return textResponse("done")(ctx, req)
						}), nil
					},
				})

				res, err := sub.Execute(context.Background(), map[string]any{"task": "check"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				if res.IsError {
					t.Fatalf("unexpected error: %s", textOf(res))
				}
				if gotReq.Model.ID != tc.wantModel || gotReq.Options.AccessProgram != tc.wantProgram {
					t.Fatalf("request = (%s, program=%q), want (%s, program=%q)",
						gotReq.Model.ID, gotReq.Options.AccessProgram, tc.wantModel, tc.wantProgram)
				}
				if catalogReads != 1 {
					t.Fatalf("DaybreakCatalog called %d times, want 1", catalogReads)
				}
			})
		}
	})

	t.Run("daybreak default rejected by catalog keeps note when standard sol is allowed", func(t *testing.T) {
		var gotReq core.Request
		catalogReads := 0
		sub, _, _ := newSubagentTools(t, Config{
			DefaultModel:         core.Model{ID: "claude-opus-5-6", Provider: "anthropic"},
			DefaultSubagentModel: "daybreak",
			DaybreakCatalog: func() core.DaybreakAvailability {
				catalogReads++
				return core.DaybreakAvailability{Transport: true, Known: true, Models: map[string]bool{"gpt-6-sol": false}}
			},
			ProviderFactory: func(m core.Model) (core.Provider, error) {
				return newMockProvider(func(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
					gotReq = req
					return textResponse("done")(ctx, req)
				}), nil
			},
		})

		res, err := sub.Execute(context.Background(), map[string]any{"task": "check"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError {
			t.Fatalf("unexpected error: %s", textOf(res))
		}
		if gotReq.Model.ID != "gpt-6-sol" || gotReq.Options.AccessProgram != "" {
			t.Fatalf("request = (%s, program=%q), want standard gpt-6-sol", gotReq.Model.ID, gotReq.Options.AccessProgram)
		}
		if !strings.Contains(textOf(res), "Daybreak not applied:") {
			t.Fatalf("result %q missing Daybreak not applied note", textOf(res))
		}
		if catalogReads != 1 {
			t.Fatalf("DaybreakCatalog called %d times, want 1", catalogReads)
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
	// (which rejects "minimal") must step down to the lowest supported level ("low"
	// effective effort on Sol) rather than raising effort to "medium"/"high".
	var gotReq core.Request
	sub, _, _ := newSubagentTools(t, Config{
		DefaultModel:         core.Model{ID: "muse-spark-1.3", Provider: "meta"},
		CurrentThinkingLevel: func() string { return "minimal" },
		DefaultSubagentModel: "gpt-6.2-sol",
		ProviderFactory: func(m core.Model) (core.Provider, error) {
			return newMockProvider(func(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
				gotReq = req
				return textResponse("done")(ctx, req)
			}), nil
		},
	})

	res, err := sub.Execute(context.Background(), map[string]any{"task": "check"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("incompatible parent thinking broke subagent launch: %s", textOf(res))
	}
	if gotReq.Model.ID != "gpt-6.2-sol" {
		t.Fatalf("child request model = %q, want gpt-6.2-sol", gotReq.Model.ID)
	}
	if gotReq.Options.ThinkingLevel != "low" {
		t.Fatalf("child request thinking = %q, want low", gotReq.Options.ThinkingLevel)
	}

	// Custom child model with thinking=["off","high"] and parent on "low" must
	// step down to "off" instead of silently rounding up to "high".
	cfgDir := t.TempDir()
	t.Setenv("MOA_CONFIG_DIR", cfgDir)
	writeCfg := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		core.LoadGlobalConfig()
	}
	writeCfg(`{"custom_models":[{"id":"custom-off-high","provider":"openai","thinking":["off","high"]}]}`)
	t.Cleanup(func() { writeCfg(`{}`) })

	var customReq core.Request
	customSub, _, _ := newSubagentTools(t, Config{
		DefaultModel:         core.Model{ID: "claude-opus-5-6", Provider: "anthropic"},
		CurrentThinkingLevel: func() string { return "low" },
		DefaultSubagentModel: "openai/custom-off-high",
		ProviderFactory: func(m core.Model) (core.Provider, error) {
			return newMockProvider(func(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
				customReq = req
				return textResponse("done")(ctx, req)
			}), nil
		},
	})
	res, err = customSub.Execute(context.Background(), map[string]any{"task": "check"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("custom thinking model launch failed: %s", textOf(res))
	}
	if customReq.Model.ID != "custom-off-high" {
		t.Fatalf("custom child model = %q, want custom-off-high", customReq.Model.ID)
	}
	if customReq.Options.ThinkingLevel != "off" {
		t.Fatalf("custom child thinking = %q, want off (must not round up to high)", customReq.Options.ThinkingLevel)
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
