package serve

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func reviewVoiceInstructions(t *testing.T, f *vpFixture) string {
	t.Helper()
	requests, _, _ := f.up.snapshot()
	for _, req := range requests {
		if req.origin == "chatgpt.com" && strings.HasSuffix(req.path, "/realtime/calls") {
			var body struct {
				Session struct {
					Instructions string `json:"instructions"`
				} `json:"session"`
			}
			if err := json.Unmarshal(req.body, &body); err != nil {
				t.Fatal(err)
			}
			return body.Session.Instructions
		}
	}
	t.Fatal("missing ChatGPT POST body")
	return ""
}

func TestReviewVoice_ChatGPTIncomingInstructionsWaitWithoutSilenceRule(t *testing.T) {
	f := rcNewFixture(t, "chatgpt-plan", "ring")
	f.ask()
	req := f.awaitRequest("ringing")
	var created vpCreated
	_ = json.Unmarshal(f.mustRequest(http.MethodPost, "/api/voice/calls", map[string]any{"session_id": f.osess.ID, "call_request_id": req.ID}, f.owner(), http.StatusCreated), &created)
	f.created = true
	call := f.dial(created, f.owner(), true)
	instructions := reviewVoiceInstructions(t, f.vpFixture)
	call.hangup()
	if strings.Contains(instructions, "If they say nothing for about two seconds, speak anyway") {
		t.Fatal("RED: final ChatGPT incoming instructions tell it to speak after two seconds of silence, contrary to 17/10 wait-for-hello exception")
	}
}

func TestReviewVoice_FirstOutgoingGreetingAudioMustReachFirstClient(t *testing.T) {
	limits := vpDefaultLimits()
	limits.grace = 3 * time.Second
	f := vpNewFixtureWithLimits(t, "grok-plan", limits, vpBriefHandlers()...)
	created := f.create()
	p := f.up.peer(t, f.provider)
	p.await(t, "server requested outgoing greeting before client attaches", openingTrigger)
	initial := vpPCM()
	p.audio(t, initial)
	// Read-only tool output is a FIFO barrier proving that the controller
	// processed the preceding greeting audio, before the client attaches.
	p.tool(t, "pre-attach-barrier", "read_session", map[string]any{"session_id": f.sess.ID})
	_ = p.result(t, "pre-attach-barrier")
	call := f.dial(created, f.owner(), true)
	call.await("listening", func(v map[string]any) bool { return v["type"] == "state" && v["state"] == "listening" })
	later := append([]byte(nil), initial...)
	later[0] ^= 1
	p.audio(t, later)
	pollUntil(t, vpDeadline, "positive control audio after attach", func() bool {
		for _, frame := range call.snapshot() {
			if frame.kind == websocket.MessageBinary && bytes.Equal(frame.data, later) {
				return true
			}
		}
		return false
	})
	call.hangup()
	for _, frame := range call.snapshot() {
		if frame.kind == websocket.MessageBinary && bytes.Equal(frame.data, initial) {
			return
		}
	}
	t.Fatal("RED: greeting generated on response.create before first client attach was discarded; post-attach audio reached client")
}
