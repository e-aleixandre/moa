package recall

import "testing"

func TestStopHookSkippedFromRecall(t *testing.T) {
	msg := &Message{
		ID:     "m-stop-1",
		Role:   "user",
		Text:   "[Stop hook feedback]\nplease run verify",
		Custom: map[string]any{"source": "stop_hook", "internal": true},
	}
	if readable(msg) {
		t.Fatal("expected stop_hook message not to be readable as user speech")
	}
	if _, ok := messageDoc(msg); ok {
		t.Fatal("expected stop_hook message to be skipped from recall indexing")
	}
}
