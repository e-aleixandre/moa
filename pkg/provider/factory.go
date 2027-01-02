package provider

import (
	"context"
	"fmt"
	"net/http"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/provider/anthropic"
	"github.com/e-aleixandre/moa/pkg/provider/compat"
	"github.com/e-aleixandre/moa/pkg/provider/meta"
	"github.com/e-aleixandre/moa/pkg/provider/openai"
	"github.com/e-aleixandre/moa/pkg/provider/xai"
	xaiunified "github.com/e-aleixandre/moa/pkg/provider/xai/unified"
)

// Config holds credentials needed to create a provider.
type Config struct {
	APIKey    string // API key or OAuth access token
	IsOAuth   bool   // Whether APIKey is an OAuth token
	AccountID string // OpenAI OAuth account ID (required when IsOAuth=true for OpenAI)
	AuthKind  AuthKind
	// Backend selects an alternate OAuth backend for a provider (e.g. "xai-unified").
	Backend string
	// TeamID is an optional team ID for unified xAI sessions.
	TeamID int64
	// RefreshOAuth is called only by consumer transports after a rejected OAuth
	// access token. API-key transports never invoke it.
	RefreshOAuth func(ctx context.Context, rejectedToken string) (string, error)
	// HTTPClient, when set, carries the requests to the provider's fixed
	// endpoint. Server-side Go seam for tests; never user configuration.
	HTTPClient *http.Client
	// Custom pins the external provider's settings (endpoint, API style) as
	// they were when the credential was resolved. When nil, New reads the
	// current configuration, so a caller that resolved the key earlier should
	// pass it to keep that key from reaching an endpoint edited since.
	Custom *core.CustomProvider
}

type AuthKind string

const (
	AuthKindAPIKey AuthKind = "api_key"
	AuthKindOAuth  AuthKind = "oauth"
)

// New creates a Provider for the given model.
//
// The model's Provider field determines which implementation to use:
//   - "anthropic": Anthropic API (Claude models)
//   - "openai": OpenAI API (GPT/o-series models). Uses OAuth constructor when IsOAuth=true.
//
// Returns error for unsupported or empty provider names.
func New(model core.Model, cfg Config) (core.Provider, error) {
	p, err := newProvider(model, cfg)
	if err != nil || cfg.HTTPClient == nil {
		return p, err
	}
	switch c := p.(type) {
	case *anthropic.Anthropic:
		c.WithHTTPClient(cfg.HTTPClient)
	case *openai.OpenAI:
		c.WithHTTPClient(cfg.HTTPClient)
	case *xai.XAI:
		c.WithHTTPClient(cfg.HTTPClient)
	case *xaiunified.Unified:
		c.WithHTTPClient(cfg.HTTPClient)
	case *meta.Meta:
		c.WithHTTPClient(cfg.HTTPClient)
	case *compat.Provider:
		c.WithHTTPClient(cfg.HTTPClient)
	}
	return p, nil
}

func newProvider(model core.Model, cfg Config) (core.Provider, error) {
	switch model.Provider {
	case "anthropic":
		return anthropic.NewWithKind(cfg.APIKey, cfg.IsOAuth), nil
	case "openai":
		if cfg.IsOAuth {
			return openai.NewOAuth(cfg.APIKey, cfg.AccountID, cfg.RefreshOAuth), nil
		}
		return openai.New(cfg.APIKey), nil
	case "xai":
		switch cfg.AuthKind {
		case AuthKindOAuth:
			if cfg.Backend == "xai-unified" {
				return xai.NewUnifiedOAuth(cfg.APIKey, cfg.TeamID, cfg.RefreshOAuth), nil
			}
			return xai.NewOAuth(cfg.APIKey, cfg.RefreshOAuth), nil
		case AuthKindAPIKey:
			return xai.New(cfg.APIKey), nil
		default:
			return nil, fmt.Errorf("xai requires an explicit credential kind")
		}
	case "meta":
		switch cfg.AuthKind {
		case AuthKindOAuth:
			return meta.NewOAuth(cfg.APIKey, cfg.RefreshOAuth), nil
		case AuthKindAPIKey:
			return meta.New(cfg.APIKey), nil
		default:
			return nil, fmt.Errorf("meta requires an explicit credential kind")
		}
	default:
		cp, ok := cfg.custom(model.Provider)
		if !ok {
			return nil, fmt.Errorf("unsupported provider: %q (model: %s)", model.Provider, model.ID)
		}
		if cfg.IsOAuth || cfg.AuthKind == AuthKindOAuth {
			return nil, fmt.Errorf("%s: external providers take an API key, not OAuth", cp.ID)
		}
		return compat.New(cp, cfg.APIKey)
	}
}

func (c Config) custom(id string) (core.CustomProvider, bool) {
	if c.Custom != nil {
		return *c.Custom, c.Custom.ID == id
	}
	return core.CustomProviderFor(id)
}
