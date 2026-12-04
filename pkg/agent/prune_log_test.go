package agent

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// The decision line names the session it belongs to, through the agent's
// logger: production prunes could not be told apart from the log alone.
func TestPrune_LogNamesTheSession(t *testing.T) {
	var buf syncBuffer
	logger := slog.New(slog.NewTextHandler(&buf, nil)).With("session", "s-123", "subagent", "sa-9")
	f := newPFWith(t, true, &pfProvider{normal: pfGrow, prune: pfValidApply}, func(c *AgentConfig) { c.Logger = logger })
	if err := f.send(t); err != nil {
		t.Fatal(err)
	}
	var line string
	for _, l := range strings.Split(buf.String(), "\n") {
		if strings.Contains(l, `msg="context prune"`) {
			line = l
		}
	}
	if !strings.Contains(line, "session=s-123") || !strings.Contains(line, "subagent=sa-9") || !strings.Contains(line, "outcome=applied") {
		t.Fatalf("context prune line %q", line)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// The trim decision and its outcome go through the same logger.
func TestTrim_LogNamesTheSession(t *testing.T) {
	var buf syncBuffer
	settings := trimSettings()
	ag, err := New(AgentConfig{
		Provider:   NewMockProvider(textResponseWithUsage("carrying on", &core.Usage{Input: 6000, Output: 10})),
		Model:      core.Model{ID: "test", MaxInput: trimTestWindow},
		Compaction: &settings, Tools: core.NewRegistry(), MaxTurns: 10, MaxToolCallsPerTurn: 5, MaxRunDuration: 30 * time.Second,
		Logger: slog.New(slog.NewTextHandler(&buf, nil)).With("session", "s-7"),
	})
	if err != nil {
		t.Fatal(err)
	}
	seedTrimmableHistory(ag, 30, 16_000)
	if _, err := ag.Send(context.Background(), "continue"); err != nil {
		t.Fatal(err)
	}
	ag.Drain(5 * time.Second)
	for _, msg := range []string{`msg="context trim"`, `msg="context trim outcome"`} {
		found := false
		for _, l := range strings.Split(buf.String(), "\n") {
			if strings.Contains(l, msg+" ") && strings.Contains(l, "session=s-7") {
				found = true
			}
		}
		if !found {
			t.Errorf("no %s line with the session in:\n%s", msg, buf.String())
		}
	}
}
