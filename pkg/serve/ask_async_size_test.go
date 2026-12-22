package serve

import (
	"strings"
	"testing"
)

// ask_user is in every session's context: what it costs is a decision.
func TestAskToolStaysSmall(t *testing.T) {
	if n := len(asyncAskDescription) + len(strings.Join(strings.Fields(asyncAskSchema), " ")); n > 4700 {
		t.Fatalf("ask_user takes %d bytes of every session", n)
	}
}
