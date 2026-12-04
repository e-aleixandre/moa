package subagent

import (
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/prune"
)

// A child runs in its parent's context mode: in prune mode it carries the
// prune tool (and prunes where it would compact); in compact mode nothing
// changes.
func TestNewChildAgentContextMode(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want bool
	}{{core.ContextModePrune, true}, {core.ContextModeCompact, false}, {"", false}} {
		reg := core.NewRegistry()
		if _, _, err := newChildAgent(
			Config{ContextMode: tc.mode}, newMockProvider(textResponse("hi")), core.Model{ID: "m", Provider: "mock"},
			"medium", 0, "sys", reg, "job-test", "", nil,
		); err != nil {
			t.Fatal(err)
		}
		if _, got := reg.Get(prune.ToolName); got != tc.want {
			t.Errorf("mode %q: child has the prune tool = %v, want %v", tc.mode, got, tc.want)
		}
		if got := childCompactionSettings(0, tc.mode); got.Prune != tc.want || !got.TrimDisabled {
			t.Errorf("mode %q: settings %+v", tc.mode, got)
		}
	}
}
