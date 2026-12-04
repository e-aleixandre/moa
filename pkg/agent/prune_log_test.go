package agent

import (
	"log/slog"
	"strings"
	"sync"
	"testing"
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
