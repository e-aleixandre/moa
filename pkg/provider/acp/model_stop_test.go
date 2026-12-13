package acp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestCancelDuringModelRepair(t *testing.T) {
	for _, tc := range []string{"before Stop callback", "after Stop with next message"} {
		t.Run(tc, func(t *testing.T) {
			p, wire := startFake(t)
			p.agent.StaleModelError = func(msg string) bool { return strings.Contains(msg, "MODEL_PLACEHOLDER_") }
			gates := t.TempDir()
			t.Setenv("FAKE_GATE_DIR", gates)
			t.Setenv("FAKE_AGY_MODE", "stale-gate")
			// Avoid discovery setting Neon and repairing the fake before the prompt.
			if err := os.WriteFile(modelsPath(), []byte(`{"levels":{"agy.carbon":[],"agy.orchestrator":[]}}`), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			a, b := core.NewUserMessage("A"), core.NewUserMessage("B")
			req := request("repair", a)
			req.Model.ID, req.Options.ThinkingLevel = "agy.neon", "high"
			var ch <-chan core.AssistantEvent
			var err error
			if tc == "before Stop callback" {
				// Run the same turn owner without Stream's asynchronous Stop
				// callbacks: the context is cancelled but dropGen is still zero.
				s, err := p.open(ctx, "repair", false, false, SessionConfig{})
				if err != nil {
					t.Fatal(err)
				}
				s.mu.Lock()
				s.startPrompt(prompt{ctx: ctx, blocks: promptBlocks(a), mark: messageKey(a), model: "neon", thinking: "high"})
				s.mu.Unlock()
			} else {
				ch, err = p.Stream(ctx, req)
				if err != nil {
					t.Fatal(err)
				}
			}
			s := p.existing("repair")
			waitFor(t, "thinking restore", func() bool { return strings.Contains(readWire(wire), `"configId":"thought"`) })
			release := func() {
				if err := os.WriteFile(filepath.Join(gates, "release"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			cancel()
			if tc == "before Stop callback" {
				release()
				waitFor(t, "turn to finish", func() bool { return !s.turnRunning() })
			} else {
				for range ch {
				}
				req.Messages = append(req.Messages, b)
				req.Options.ThinkingLevel = "medium"
				ch, err = p.Stream(context.Background(), req)
				if err != nil {
					t.Fatal(err)
				}
				release()
				if _, text := drain(t, ch); text != "reply" || countPrompts(readWire(wire), "B") != 1 ||
					!strings.Contains(readWire(wire), `{"state":{"level":"medium","model":"neon"}}`) {
					t.Fatalf("next turn got %q:\n%s", text, readWire(wire))
				}
			}
			if countPrompts(readWire(wire), "A") != 1 {
				t.Fatalf("replayed cancelled prompt:\n%s", readWire(wire))
			}
		})
	}
}

// Cancellation can reach the relay just after the RPC owner queued its error.
func TestStopDropsUnconsumedErrorOnlyForItsOwnRun(t *testing.T) {
	s := &agentSession{runSeq: 1, gen: 1, signal: make(chan struct{}, 1)}
	s.push(turnEvent{kind: "done", err: context.Canceled})
	s.stop(1)
	s.runSeq++
	s.gen++
	s.push(turnEvent{kind: "text", text: "new"})
	s.stop(1) // delayed callback from the previous run
	if len(s.queue) != 1 || s.queue[0].text != "new" {
		t.Fatalf("next run inherited old output or lost its own: %+v", s.queue)
	}
}
