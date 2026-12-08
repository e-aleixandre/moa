package serve

import (
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/owner"
)

// The owner's criterion for calling (16/10) is what decides when an owner
// calls: it is in request_call's description, and the owner's own prompt only
// points at it (decisions/unhobbling-y-hooks.md, phase 2). The server still
// enforces level, hours and pause.
func TestRequestCall_CriterionInDescriptionOwnerPromptPointsAtIt(t *testing.T) {
	want := []string{
		"like a PM who directs developers and keeps the person in charge informed",
		"a deployment or a decision blocks work and the user has not answered in writing for a while",
		"something is broken in production",
		"an OK that cuts work in progress",
		"at the end of every turn",
		"or about what you already asked recently",
		"is work stopped or at risk until they answer",
		"urgent only for broken production or a real time window",
		"A call never authorizes anything",
		"whatever needs the user's authorization still needs their tap on screen",
	}
	desc := (&Manager{}).newRequestCallTool("s", nil, false).Description
	prompt := owner.RolePrompt("Infra", "main", "")
	for _, w := range want {
		if !strings.Contains(desc, w) {
			t.Errorf("request_call description lacks %q", w)
		}
		if w != "A call never authorizes anything" && strings.Contains(prompt, w) {
			t.Errorf("owner prompt repeats %q", w)
		}
	}
	if !strings.Contains(prompt, "request_call") || !strings.Contains(prompt, "A call never authorizes anything") {
		t.Error("owner prompt lost its pointer to request_call")
	}
	if strings.Contains(desc, "deployments and permissions still need") || strings.Contains(prompt, "deployments and permissions still need") {
		t.Error("the call criterion still names what needs authorization instead of deferring to the user")
	}
	if strings.Contains(desc, "Never for reports") {
		t.Error("the description still forbids calling about news")
	}
}
