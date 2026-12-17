package main

import (
	"net/http"

	"github.com/e-aleixandre/moa/pkg/auth"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/tool"
)

// planSearchModels are the plans web_search can search through, in fallback
// order, each with the cheap model that runs the search.
var planSearchModels = []struct{ provider, model string }{
	{"openai", "luna"},
	{"anthropic", "claude-haiku-5-5"},
	{"xai", "grok"},
}

// newPlanSearchers lists the plan sign-ins connected right now. Each searcher
// is pinned to its stored OAuth sign-in like a plan voice call: it never
// selects an environment or stored API key, which would bill every search.
func newPlanSearchers(authStore *auth.Store, httpClient *http.Client) func() []tool.PlanSearcher {
	return func() []tool.PlanSearcher {
		var out []tool.PlanSearcher
		for _, pm := range planSearchModels {
			plan, err := authStore.PeekSnapshot(pm.provider, auth.SelectPlanOAuth)
			if err != nil || plan.Kind != "oauth" || plan.Source != core.CredentialSourceStore {
				continue
			}
			model, ok := core.ResolveModel(pm.model)
			if !ok || model.Provider != pm.provider {
				continue
			}
			out = append(out, tool.PlanSearcher{
				Provider: pm.provider,
				Model:    model,
				Client:   &snapshotProvider{model: model, authStore: authStore, httpClient: httpClient, plan: &plan},
			})
		}
		return out
	}
}
