package serve

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The frontend's documented-tools check misses a tool left out of the docs, so
// this one starts from the live registries.
func TestRegisteredToolsHaveConversationFixtures(t *testing.T) {
	src, err := os.ReadFile("frontend/src/layout/Stream/tool-conversations.test.jsx")
	if err != nil {
		t.Fatal(err)
	}
	_, body, found := strings.Cut(string(src), "\nconst tools = {")
	body, _, closed := strings.Cut(body, "\n};")
	if !found || !closed {
		t.Fatal("const tools = {...} not found in the conversation fixtures")
	}
	// One tool per line in the fixtures, indented two spaces.
	fixtures := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^  (\w+):`).FindAllStringSubmatch(body, -1) {
		fixtures[m[1]] = true
	}

	mgr := newRecallTestManager(t, &converseProvider{}).mgr
	owner, err := mgr.CreateOwner(CreateOwnerOpts{Root: t.TempDir(), Name: "moa"})
	if err != nil {
		t.Fatal(err)
	}
	ownerSess, ok := mgr.Get(owner.SessionID)
	if !ok {
		t.Fatal("owner session not loaded")
	}
	child, err := mgr.CreateSession(CreateOpts{CWD: owner.Root})
	if err != nil {
		t.Fatal(err)
	}
	for _, sess := range []*ManagedSession{ownerSess, child} {
		for _, tool := range sess.infra.toolReg.All() {
			if !fixtures[tool.Name] {
				fixtures[tool.Name] = true // report each tool once
				t.Errorf("tool %q has no fixture in tool-conversations.test.jsx", tool.Name)
			}
		}
	}
}
