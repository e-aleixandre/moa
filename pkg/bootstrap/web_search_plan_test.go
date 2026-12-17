package bootstrap

import (
	"context"
	"sync"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/tool"
)

// searchPlanProvider answers a plan search with one source named after it.
type searchPlanProvider struct {
	name  string
	mu    sync.Mutex
	calls int
}

func (p *searchPlanProvider) Stream(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	ch := make(chan core.AssistantEvent, 1)
	if ws := req.Options.WebSearch; ws != nil {
		ws.OnSource(core.WebSource{Title: p.name, URL: "https://" + p.name + ".example/"})
	}
	ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: &core.Message{Role: "assistant"}}
	close(ch)
	return ch, nil
}

func (p *searchPlanProvider) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func buildForSearch(t *testing.T, model core.Model, plans func() []tool.PlanSearcher) *Session {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	prov := &searchPlanProvider{name: "session"}
	sess, err := BuildSession(SessionConfig{
		CWD: t.TempDir(), Model: model, Provider: prov,
		ProviderFactory: func(core.Model) (core.Provider, error) { return prov, nil },
		PlanSearchers:   plans, Ctx: ctx, MoaCfg: &core.MoaConfig{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return sess
}

// A connected plan registers web_search, and the search starts with the plan
// of the session's current model, read when the search runs.
func TestBuildSession_PlanSearchFollowsSessionModel(t *testing.T) {
	codex := &searchPlanProvider{name: "openai"}
	grok := &searchPlanProvider{name: "xai"}
	plans := func() []tool.PlanSearcher {
		return []tool.PlanSearcher{
			{Provider: "openai", Model: core.Model{ID: "luna", Provider: "openai"}, Client: codex},
			{Provider: "xai", Model: core.Model{ID: "grok", Provider: "xai"}, Client: grok},
		}
	}
	sess := buildForSearch(t, core.Model{ID: "grok-4.7", Provider: "xai"}, plans)
	ws, ok := sess.ToolReg.Get("web_search")
	if !ok {
		t.Fatal("web_search not registered with a plan connected")
	}
	if _, err := ws.Execute(context.Background(), map[string]any{"query": "q"}, nil); err != nil {
		t.Fatal(err)
	}
	if grok.count() != 1 || codex.count() != 0 {
		t.Fatalf("calls openai=%d xai=%d, want the session's xai plan", codex.count(), grok.count())
	}

	if err := sess.Agent.SetModel(&searchPlanProvider{name: "session"}, core.Model{ID: "gpt-6-luna", Provider: "openai"}); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Execute(context.Background(), map[string]any{"query": "q"}, nil); err != nil {
		t.Fatal(err)
	}
	if codex.count() != 1 || grok.count() != 1 {
		t.Fatalf("after switching model: openai=%d xai=%d", codex.count(), grok.count())
	}
}

func TestBuildSession_NoPlanNoAPINoWebSearch(t *testing.T) {
	t.Setenv("BRAVE_API_KEY", "")
	sess := buildForSearch(t, core.Model{ID: "m", Provider: "anthropic"}, func() []tool.PlanSearcher { return nil })
	if _, ok := sess.ToolReg.Get("web_search"); ok {
		t.Fatal("web_search registered with no plan and no API")
	}
}
