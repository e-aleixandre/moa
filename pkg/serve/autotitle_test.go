package serve

import "testing"

func TestTitlesSession_DoomLoopNudgeDoesNotTitle(t *testing.T) {
	if titlesSession(map[string]any{"source": "doom_loop_nudge", "internal": true}) {
		t.Fatal("a system reminder must not title the session")
	}
	if titlesSession(map[string]any{"source": "system"}) {
		t.Fatal("source system must not title the session")
	}
}
