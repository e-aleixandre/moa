package subagent

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/tasks"
	"github.com/e-aleixandre/moa/pkg/toolsearch"
)

type deferringTestProvider struct {
	*mockProvider
	defers bool
}

func (p *deferringTestProvider) SupportsDeferredTools(string) bool { return p.defers }

func newStubTool(name, desc string, calls *atomic.Int32) core.Tool {
	return core.Tool{
		Name:        name,
		Description: desc,
		Parameters:  json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`),
		Execute: func(context.Context, map[string]any, func(core.Result)) (core.Result, error) {
			if calls != nil {
				calls.Add(1)
			}
			return core.TextResult("ok:" + name), nil
		},
	}
}

func TestBuildChildRegistryDefersLowFrequencyBuiltinsOnly(t *testing.T) {
	parent := core.NewRegistry()
	ownerTasks := tasks.NewTool(tasks.NewScope(nil, "s1", t.TempDir()).WithOwners(nil, true))

	mustRegister := func(tl core.Tool) {
		t.Helper()
		if err := parent.Register(tl); err != nil {
			t.Fatal(err)
		}
	}
	mustRegister(ownerTasks)
	for _, name := range []string{
		"run_with_secret", "send_file", "moa_docs",
		"book", "read", "write", "edit", "multiedit", "apply_patch",
		"bash", "grep", "find", "ls", "verify", "load_skill",
	} {
		mustRegister(newStubTool(name, "stub "+name, nil))
	}
	parentWithCheckpoint, err := parent.WithInternalTools(newStubTool("checkpoint", "stub checkpoint", nil))
	if err != nil {
		t.Fatal(err)
	}

	child, errRes := buildChildRegistry(parentWithCheckpoint, map[string]any{})
	if errRes != nil {
		t.Fatalf("buildChildRegistry: %+v", errRes)
	}

	wantDeferred := []string{"tasks", "run_with_secret", "send_file", "moa_docs"}
	for _, name := range wantDeferred {
		got, ok := child.Get(name)
		if !ok {
			t.Fatalf("child missing %s", name)
		}
		if !got.Deferrable {
			t.Errorf("child %s Deferrable = false, want true", name)
		}
		// Parent registry must remain untouched.
		pTool, ok := parent.Get(name)
		if !ok || pTool.Deferrable {
			t.Errorf("parent %s Deferrable = %v, want false", name, pTool.Deferrable)
		}
	}

	// Owner tasks must still be downgraded to the child variant while deferred.
	if childTasks, _ := child.Get("tasks"); strings.Contains(string(childTasks.Parameters), `"send"`) {
		t.Error("child tasks tool retained owner-only send action")
	}

	wantDirect := []string{
		"book", "read", "write", "edit", "multiedit", "apply_patch",
		"bash", "grep", "find", "ls", "verify", "load_skill",
	}
	for _, name := range wantDirect {
		got, ok := child.Get(name)
		if !ok {
			t.Fatalf("child missing %s", name)
		}
		if got.Deferrable {
			t.Errorf("child %s Deferrable = true, want false", name)
		}
	}

	if _, ok := child.Get("checkpoint"); ok {
		t.Error("checkpoint must remain excluded from child registry")
	}
}

func TestSubagentDefersBuiltinsOnDeferringProvider(t *testing.T) {
	var docsCalls atomic.Int32
	parent := core.NewRegistry()
	for _, tl := range []core.Tool{
		newStubTool("read", "Read a file", nil),
		newStubTool("edit", "Edit a file", nil),
		newStubTool("bash", "Run bash", nil),
		newStubTool("book", "Read project book", nil),
		newStubTool("tasks", "Manage tasks", nil),
		newStubTool("run_with_secret", "Run command with secret", nil),
		newStubTool("send_file", "Deliver a file to the user", nil),
		newStubTool("moa_docs", "Read moa documentation", &docsCalls),
	} {
		if err := parent.Register(tl); err != nil {
			t.Fatal(err)
		}
	}

	var firstReq core.Request
	prov := &deferringTestProvider{
		defers: true,
		mockProvider: newMockProvider(
			func(_ context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
				firstReq = req
				return toolCallStream("c1", toolsearch.Name, map[string]any{"query": "select:moa_docs"}), nil
			},
			func(_ context.Context, _ core.Request) (<-chan core.AssistantEvent, error) {
				return toolCallStream("c2", "moa_docs", map[string]any{"q": "cli"}), nil
			},
			textResponse("done"),
		),
	}

	if _, err := RegisterAll(parent, Config{
		DefaultModel: core.Model{ID: "claude-sonnet-4-6", Provider: "anthropic"},
		ProviderFactory: func(core.Model) (core.Provider, error) {
			return prov, nil
		},
		ParentTools:   parent,
		AppCtx:        context.Background(),
		WorkspaceRoot: t.TempDir(),
	}); err != nil {
		t.Fatal(err)
	}

	subTool, ok := parent.Get("subagent")
	if !ok {
		t.Fatal("subagent tool not registered")
	}
	res, err := subTool.Execute(context.Background(), map[string]any{"task": "check docs"}, nil)
	if err != nil || res.IsError {
		t.Fatalf("subagent failed: err=%v res=%+v", err, res)
	}

	byName := make(map[string]core.ToolSpec, len(firstReq.Tools))
	for _, s := range firstReq.Tools {
		byName[s.Name] = s
	}

	for _, name := range []string{"tasks", "run_with_secret", "send_file", "moa_docs"} {
		s, ok := byName[name]
		if !ok {
			t.Fatalf("request missing %s", name)
		}
		if !s.Deferred {
			t.Errorf("%s Deferred = false, want true", name)
		}
	}
	for _, name := range []string{"read", "edit", "bash", "book"} {
		s, ok := byName[name]
		if !ok {
			t.Fatalf("request missing %s", name)
		}
		if s.Deferred {
			t.Errorf("%s Deferred = true, want false", name)
		}
	}
	ts, ok := byName[toolsearch.Name]
	if !ok {
		t.Fatal("request missing tool_search")
	}
	if ts.Deferred {
		t.Error("tool_search itself must not be deferred")
	}
	if !strings.Contains(ts.Description, "Available tools: moa_docs, run_with_secret, send_file, tasks") {
		t.Errorf("unexpected tool_search description:\n%s", ts.Description)
	}
	if docsCalls.Load() != 1 {
		t.Errorf("moa_docs calls = %d, want 1 after tool_search load", docsCalls.Load())
	}
}

func TestSubagentKeepsDirectBuiltinsOnNonDeferringProvider(t *testing.T) {
	var docsCalls atomic.Int32
	parent := core.NewRegistry()
	for _, tl := range []core.Tool{
		newStubTool("read", "Read a file", nil),
		newStubTool("book", "Read project book", nil),
		newStubTool("tasks", "Manage tasks", nil),
		newStubTool("moa_docs", "Read moa documentation", &docsCalls),
	} {
		if err := parent.Register(tl); err != nil {
			t.Fatal(err)
		}
	}

	var firstReq core.Request
	prov := &deferringTestProvider{
		defers: false,
		mockProvider: newMockProvider(
			func(_ context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
				firstReq = req
				return toolCallStream("c1", "moa_docs", map[string]any{"q": "cli"}), nil
			},
			textResponse("done"),
		),
	}

	if _, err := RegisterAll(parent, Config{
		DefaultModel: core.Model{ID: "plain-model", Provider: "openai"},
		ProviderFactory: func(core.Model) (core.Provider, error) {
			return prov, nil
		},
		ParentTools:   parent,
		AppCtx:        context.Background(),
		WorkspaceRoot: t.TempDir(),
	}); err != nil {
		t.Fatal(err)
	}

	subTool, _ := parent.Get("subagent")
	res, err := subTool.Execute(context.Background(), map[string]any{"task": "check docs"}, nil)
	if err != nil || res.IsError {
		t.Fatalf("subagent failed: err=%v res=%+v", err, res)
	}

	for _, s := range firstReq.Tools {
		if s.Deferred || s.Name == toolsearch.Name {
			t.Errorf("non-deferring provider received deferred/tool_search spec: %+v", s)
		}
	}
	if docsCalls.Load() != 1 {
		t.Errorf("moa_docs calls = %d, want 1 direct call", docsCalls.Load())
	}
}

func toolCallStream(id, name string, args map[string]any) <-chan core.AssistantEvent {
	ch := make(chan core.AssistantEvent, 2)
	msg := core.Message{
		Role:       "assistant",
		Content:    []core.Content{core.ToolCallContent(id, name, args)},
		StopReason: "tool_use",
	}
	ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: &msg}
	close(ch)
	return ch
}
