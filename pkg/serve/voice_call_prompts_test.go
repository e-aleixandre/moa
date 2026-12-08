package serve

import (
	"strings"
	"testing"
)

// The Cellaria brief listed "el contacto del restaurante" as a pending
// decision although a recorded decision already excluded identities. The
// prepared brief and the topic-context answer give constraints as settled.
func TestVoiceSessionPromptsKeepConstraintsSettled(t *testing.T) {
	if !strings.Contains(voiceQuestionPrompt("x"), "never present something a decision already rules out as") {
		t.Errorf("question prompt does not keep constraints settled")
	}
	if !strings.Contains(voiceBriefDistillPrompt, "never present as open what a recorded decision closed") {
		t.Errorf("brief prompt does not keep constraints settled")
	}
	// The owner's decision of 8/12: answers are substantive, not 3 sentences.
	if strings.Contains(voiceQuestionPrompt("x"), "3 sentences") || !strings.Contains(voiceQuestionPrompt("x"), "800 words") {
		t.Errorf("question prompt still caps the answer at 3 sentences")
	}
	q := voiceQuestionPrompt("Topic context for Cellaria")
	for _, want := range []string{"goal", "not reopened", "data or documents", "still to decide"} {
		if !strings.Contains(q, want) {
			t.Errorf("question prompt lacks the topic-context format %q", want)
		}
	}
}
