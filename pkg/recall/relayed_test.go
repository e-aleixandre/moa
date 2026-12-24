package recall

import (
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/askuser"
)

func TestRelayedAnswerIsNotTheUsersOwn(t *testing.T) {
	got := responderLabel(map[string]any{askuser.CustomKey: map[string]any{"kind": "relayed", "id": "q_raised", "by": "voice"}})
	if strings.Contains(got, "answered by the user") || !strings.Contains(got, "nobody answered this question itself: a voice relay") || !strings.Contains(got, "q_raised") {
		t.Fatal(got)
	}
}
