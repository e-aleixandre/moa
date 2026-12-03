package subagent

import "testing"

// recall answers for the session it was built for; a child inheriting it
// would search with its parent's identity and visibility.
func TestRecallIsNotInheritedByChildren(t *testing.T) {
	if !excludedTools["recall"] {
		t.Fatal("subagents would inherit recall with their parent's identity")
	}
}
