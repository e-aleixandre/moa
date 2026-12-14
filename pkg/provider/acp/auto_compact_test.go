package acp

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/agent"
	"github.com/e-aleixandre/moa/pkg/core"
)

// autoCompactAgent runs a moa agent on the generic fake ACP agent, with the
// session's compact_at and the global one, the way a session on opencode or
// agy runs. The fake reports usedTokens after every turn.
func autoCompactAgent(t *testing.T, usedTokens string, sessionAt, globalAt int) (*agent.Agent, *Provider, string) {
	t.Helper()
	t.Setenv("FAKE_AGY_MODE", "plain")
	t.Setenv("FAKE_ACP_NO_PERMISSION", "1")
	t.Setenv("FAKE_ACP_USED", usedTokens)
	t.Setenv("FAKE_ACP_SIZE", "1000000")
	t.Setenv("FAKE_ACP_COMPACT_USED", "40000")
	p, wire := startGeneric(t)
	m, ok := core.ResolveModel("fakeagent/vendor/neon")
	if !ok {
		t.Fatal("model does not resolve")
	}
	settings := core.CompactionWithDefault(globalAt)
	settings.CompactAt = sessionAt
	a, err := agent.New(agent.AgentConfig{
		Provider:       p,
		Model:          m,
		Tools:          core.NewRegistry(),
		Compaction:     settings,
		PromptCacheKey: core.PromptCacheKey("auto1"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, s := range p.sessions {
			s.close()
		}
	})
	return a, p, wire
}

func promptTexts(wire string) []string {
	var out []string
	for _, call := range wireCalls(wire, "session/prompt") {
		s := string(call)
		i := strings.Index(s, `"text":"`)
		if i < 0 {
			continue
		}
		s = s[i+len(`"text":"`):]
		out = append(out, s[:strings.Index(s, `"`)])
	}
	return out
}

// The owner's compact_at reaches an ACP agent: once it reports usage over
// it, moa has it run its own /compact before the next prompt.
func TestACPAutoCompactAtCompactAt(t *testing.T) {
	for _, tc := range []struct {
		name                string
		sessionAt, globalAt int
	}{
		{"session", 350000, 0},
		{"global", 0, 350000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, p, wire := autoCompactAgent(t, "400000", tc.sessionAt, tc.globalAt)
			ctx := context.Background()
			if _, err := a.Send(ctx, "first"); err != nil {
				t.Fatal(err)
			}
			if _, err := a.Send(ctx, "second"); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(promptTexts(wire), ","); !strings.HasPrefix(got, "first") || !strings.HasSuffix(got, "/compact,second") {
				t.Fatalf("prompts = %s, want /compact sent before second", got)
			}
			if used, _, _ := p.ContextUsage(core.PromptCacheKey("auto1")); used != 400000 {
				t.Fatalf("usage after second turn = %d", used)
			}
			msgs := a.Messages()
			if msgs[0].Role != "compaction_summary" || !strings.Contains(msgs[0].Content[0].Text, "compacted its own context (/compact).") {
				t.Fatalf("context starts with %+v", msgs[0])
			}
		})
	}
}

func TestACPNoAutoCompactWithoutCompactAt(t *testing.T) {
	a, _, wire := autoCompactAgent(t, "734000", 0, 0)
	for _, text := range []string{"first", "second"} {
		if _, err := a.Send(context.Background(), text); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(promptTexts(wire), ","); strings.Contains(got, "/compact") {
		t.Fatalf("prompts = %s, want no /compact", got)
	}
}

// An agent that cannot compact (no command advertised, or /compact failing)
// does not cost the owner the turn, and is not asked again every turn.
func TestACPAutoCompactFailureKeepsTheTurn(t *testing.T) {
	for _, tc := range []struct{ name, env, value string }{
		{"no compact command", "FAKE_ACP_NO_COMMANDS", "1"},
		{"compact fails", "FAKE_ACP_COMPACT", "fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(tc.env, tc.value)
			a, _, wire := autoCompactAgent(t, "400000", 350000, 0)
			for _, text := range []string{"first", "second", "third"} {
				if _, err := a.Send(context.Background(), text); err != nil {
					t.Fatalf("%s: %v", text, err)
				}
			}
			got := promptTexts(wire)
			var user []string
			compacts := 0
			for _, text := range got {
				if text == "/compact" {
					compacts++
				} else {
					user = append(user, text)
				}
			}
			if strings.Join(user, ",") != "first,second,third" {
				t.Fatalf("prompts = %q", got)
			}
			if want := map[string]int{"FAKE_ACP_NO_COMMANDS": 0, "FAKE_ACP_COMPACT": 1}[tc.env]; compacts != want {
				t.Fatalf("/compact sent %d times, want %d", compacts, want)
			}
		})
	}
}

// Stop during the agent's /compact cancels it on the agent and ends the run.
func TestACPAutoCompactCancelled(t *testing.T) {
	t.Setenv("FAKE_ACP_COMPACT", "hang")
	a, _, wire := autoCompactAgent(t, "400000", 350000, 0)
	if _, err := a.Send(context.Background(), "first"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := a.Send(ctx, "second")
		done <- err
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(readWire(wire), `"text":"/compact"`) {
		if time.Now().After(deadline) {
			t.Fatal("/compact never sent")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the run hung on a cancelled /compact")
	}
	if a.IsRunning() {
		t.Fatal("agent still running")
	}
	for !strings.Contains(readWire(wire), `"session/cancel"`) {
		if time.Now().After(deadline) {
			t.Fatalf("the agent was not told to cancel:\n%s", readWire(wire))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if strings.Contains(strings.Join(promptTexts(wire), ","), "second") {
		t.Fatal("the prompt was sent after the cancelled compaction")
	}
	if a.Messages()[0].Role == "compaction_summary" {
		t.Fatal("a cancelled compaction was recorded")
	}
}
