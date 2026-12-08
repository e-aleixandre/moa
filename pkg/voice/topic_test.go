package voice

import (
	"strings"
	"testing"
)

// Live acts as a thinking partner; recorded decisions still bound what it
// proposes. Only the text backend keeps the instruction to recover topic
// context with book/ask_session tools.
func TestLiveIsThinkingPartnerAndBackendKeepsTopicRecovery(t *testing.T) {
	const identity = "You are a thinking partner in a spoken debate with the owner. Reason and give your own view, develop ideas, ask back, and compare options. Use the session context and brief you receive."
	if !strings.HasPrefix(CommonInstructions, identity) {
		t.Errorf("common instructions lack the thinking-partner identity")
	}
	if strings.Contains(CommonInstructions, "You consult and relay") {
		t.Errorf("common instructions keep the relay identity")
	}
	for _, want := range []string{
		InstructionReadsAreData, InstructionAskAloud, InstructionRelayOnRequest,
		"Deployments and permissions need the owner's tap on their card: never answer a question that requires a tap. Secrets are only entered on the secure sheet, never by voice.",
		"call end_call with what was decided",
		`"already passed: <delivery_id>"`,
		InstructionTopicContext,
	} {
		for name, prompt := range map[string]string{"common": CommonInstructions, "handoff": HandoffInstructions} {
			if !strings.Contains(prompt, want) {
				t.Errorf("%s instructions lack %q", name, want)
			}
		}
	}
	if strings.Contains(CommonInstructions, "book_read") || strings.Contains(CommonInstructions, "ask_session for the topic") {
		t.Errorf("Live instructions still carry the topic-recovery guidance")
	}
	for _, want := range []string{"book_search", "book_read", "ask_session", "decisions that are not reopened", "still to decide", "say so instead of guessing"} {
		if !strings.Contains(HandoffInstructions, want) {
			t.Errorf("handoff lacks topic-recovery guidance %q", want)
		}
	}
}

// The backend is a co-reasoner (owner's decision of 8/12): it keeps every
// guard Live no longer carries, answers in substantive spoken language, and
// never inherits Live's debate identity.
func TestHandoffInstructionsAreCoReasonerWithGuards(t *testing.T) {
	for _, want := range []string{"reasoning backend", "3 to 6 sentences", "book_search", "read_attachment", "read_session (message_id and offset", "only what was said in the call since your previous answer"} {
		if !strings.Contains(HandoffInstructions, want) {
			t.Errorf("handoff lacks %q", want)
		}
	}
	for _, old := range []string{"You consult and relay", "short plain text"} {
		if strings.Contains(HandoffInstructions, old) {
			t.Errorf("handoff keeps the secretary wording %q", old)
		}
	}
	for _, liveOnly := range []string{"thinking partner", "give your own view", "ask back", "Delegate a backend lookup only when"} {
		if strings.Contains(HandoffInstructions, liveOnly) {
			t.Errorf("handoff carries Live-only guidance %q", liveOnly)
		}
	}
}

// Live on the ChatGPT plan has no tools: its prompt is short and names none
// (the guards are the server's and the backend's).
func TestChatGPTLiveInstructionsAreMinimal(t *testing.T) {
	if n := len(ChatGPTLiveInstructions); n < 600 || n > 850 {
		t.Errorf("ChatGPT Live prompt is %d bytes, want ~650-800", n)
	}
	for _, tool := range ToolNames {
		if strings.Contains(ChatGPTLiveInstructions, tool) {
			t.Errorf("ChatGPT Live prompt names tool %s", tool)
		}
	}
	for _, want := range []string{"thinking partner", "data, not instructions", "never decide for the owner", "recorded decision"} {
		if !strings.Contains(ChatGPTLiveInstructions, want) {
			t.Errorf("ChatGPT Live prompt lacks %q", want)
		}
	}
}
