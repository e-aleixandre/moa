package owner

import (
	"strings"
	"testing"
)

func TestRolePromptForbidsReaskingSessionQuestions(t *testing.T) {
	p := strings.Join(strings.Fields(RolePrompt("Winerim", "master", "")), " ")
	for _, want := range []string{
		"asking it again with ask_user would ask them twice",
		"when the book or your instructions let you decide it",
		"leave it open for the user",
		"citing the session id",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	if strings.Contains(p, "NEVER") || strings.Contains(p, "do NOT") {
		t.Error("the prompt still shouts in capitals")
	}
}

func TestBookSectionDefersDecisionsToInstructions(t *testing.T) {
	p := BookSection("Winerim", "")
	for _, want := range []string{"Decide what your instructions", "ask the rest with ask_user"} {
		if !strings.Contains(p, want) {
			t.Errorf("book section lacks %q", want)
		}
	}
	if strings.Contains(p, "If a product decision is missing") {
		t.Error("the book section still forbids deciding")
	}
}

func TestRolePromptSaysTheBookIsWrittenOnlyWithItsTool(t *testing.T) {
	p := strings.Join(strings.Fields(RolePrompt("Winerim", "master", "")), " ")
	for _, want := range []string{"written only with the book tool", "never through bash", "book-tidy"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	if strings.Contains(p, "the book tool warns") {
		t.Error("the prompt still talks about warnings")
	}
}

// The owner applies Book deltas; it does not emit them. Its own book section
// carries the index only, without the instructions meant for its sessions.
func TestOwnerBookSectionIsTheIndexOnly(t *testing.T) {
	p := OwnerBookSection("# Project\nstate\n")
	if !strings.HasPrefix(p, "## Project book\n\n# Project\nstate\n") {
		t.Fatalf("owner book section = %q", p)
	}
	for _, child := range []string{"## Book delta", "Project owner:", "ask_user"} {
		if strings.Contains(p, child) {
			t.Errorf("owner book section carries the sessions' instruction %q", child)
		}
	}
	if got := OwnerBookSection(""); !strings.Contains(got, "The book has no index yet.") {
		t.Errorf("empty index = %q", got)
	}
}

// The call criterion travels in request_call's description; the role prompt
// only points at it instead of paying for it twice.
func TestRolePromptPointsAtTheCallCriterion(t *testing.T) {
	p := RolePrompt("Winerim", "master", "")
	if strings.Contains(p, CallCriterion) || strings.Contains(p, "Call when:") {
		t.Fatal("the role prompt repeats the call criterion")
	}
	if !strings.Contains(p, "request_call") || !strings.Contains(p, "A call never authorizes anything") {
		t.Fatalf("the role prompt lost its pointer to request_call")
	}
}
