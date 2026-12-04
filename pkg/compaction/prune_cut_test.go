package compaction

import (
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

// A prune note is rebuilt from its entry and is not in the session tree, so a
// compaction whose first kept message is a note could never be committed.
func TestFindCutPoint_NeverCutsAtAPruneNote(t *testing.T) {
	note := core.PruneNoteMessage(core.PruneFold{NoteMsgID: "prune-p-f0", Text: strings.Repeat("folded work ", 200_000)})
	msgs := []core.AgentMessage{
		core.WrapMessage(core.NewUserMessage("go")),
		{Message: core.Message{Role: "assistant", Content: []core.Content{core.TextContent("ok")}}},
		note,
		{Message: core.Message{Role: "assistant", Content: []core.Content{core.TextContent("next step")}}},
	}
	cut := FindCutPoint(msgs, 700_000, 1_000_000, core.DefaultCompactionSettings)
	if core.IsPruneNote(msgs[cut]) {
		t.Fatalf("cut at %d is a prune note", cut)
	}
	if cut != 3 {
		t.Fatalf("cut = %d, want 3 (the first real message after the note)", cut)
	}
}
