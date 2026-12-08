package voice

import "testing"

// Gherkin 4 (8/12): the plan has no speech_started, so the user's first
// caption or their turn.created is the barge-in; one per user turn, and the
// assistant's own turn never counts.
func TestChatGPTSpeechStartedOncePerUserTurn(t *testing.T) {
	u := &chatGPTUpstream{}
	var started int
	feed := func(raw string) {
		for _, ev := range parseChatGPT([]byte(raw)) {
			if u.admitSpeech(ev) && ev.Kind == EventSpeechStarted {
				started++
			}
		}
	}
	feed(`{"type":"turn.created","turn":{"id":"a1","role":"assistant"}}`)
	feed(`{"type":"output_transcript.added","item":{"text":"Hola"}}`)
	if started != 0 {
		t.Fatalf("the assistant's turn started a barge-in")
	}
	feed(`{"type":"input_transcript.added","item":{"text":"Espera"}}`)
	if started != 1 {
		t.Fatalf("first user caption: %d barge-ins, want 1", started)
	}
	feed(`{"type":"turn.created","turn":{"id":"u1","role":"user"}}`)
	feed(`{"type":"input_transcript.added","item":{"text":" un momento"}}`)
	feed(`{"type":"turn.done","turn":{"id":"u1","role":"user","transcript":"Espera un momento"}}`)
	if started != 1 {
		t.Fatalf("one user turn produced %d barge-ins", started)
	}
	feed(`{"type":"turn.created","turn":{"id":"u2","role":"user"}}`)
	if started != 2 {
		t.Fatalf("the next user turn did not barge in")
	}
}

func TestChatGPTCaptionStillTranscribed(t *testing.T) {
	evs := parseChatGPT([]byte(`{"type":"input_transcript.added","item":{"text":"hola"}}`))
	if len(evs) != 2 || evs[0].Kind != EventSpeechStarted || evs[1].Kind != EventTranscript || evs[1].Text != "hola" || evs[1].Role != "user" {
		t.Fatalf("events = %+v", evs)
	}
}

// A user turn the plan never closes with turn.done must not switch barge-in
// off for the rest of the call: the assistant's next turn reopens it.
func TestChatGPTBargeInReopensOnAssistantTurn(t *testing.T) {
	u := &chatGPTUpstream{}
	var started int
	feed := func(raw string) {
		for _, ev := range parseChatGPT([]byte(raw)) {
			if u.admitSpeech(ev) && ev.Kind == EventSpeechStarted {
				started++
			}
		}
	}
	feed(`{"type":"turn.created","turn":{"id":"u1","role":"user"}}`)
	feed(`{"type":"turn.created","turn":{"id":"a1","role":"assistant"}}`)
	feed(`{"type":"input_transcript.added","item":{"text":"espera"}}`)
	if started != 2 {
		t.Fatalf("barge-ins = %d, want 2 (the unclosed turn must not block the next)", started)
	}
	for _, ev := range parseChatGPT([]byte(`{"type":"turn.created","turn":{"id":"a2","role":"assistant"}}`)) {
		if u.admitSpeech(ev) {
			t.Fatalf("the assistant's turn marker was emitted: %+v", ev)
		}
	}
}
