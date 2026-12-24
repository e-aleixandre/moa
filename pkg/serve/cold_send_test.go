package serve

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/events"
	"github.com/e-aleixandre/moa/pkg/session"
)

// Coming back cold, what the human sends clears the old tool output, unless
// somebody kept it. Nothing but a human send does. These tests go through HTTP,
// as the composer does.

type coldSendEnv struct {
	*crEnv
	srv *httptest.Server
	// original is the model's context and shown the transcript before the send.
	original, shown []core.AgentMessage
}

// newColdSendEnv has a conversation worth clearing, with its cache expired.
func newColdSendEnv(t *testing.T) *coldSendEnv {
	t.Helper()
	e := &coldSendEnv{crEnv: newCREnv(t, "claude-opus-5-6")}
	e.srv = httptest.NewServer(NewServer(e.mgr, WithAutomationToken(testAutomationToken)))
	t.Cleanup(e.srv.Close)
	e.work(crFirstTurns()...)
	e.goCold()
	e.original, e.shown = e.context(), displayed(t, e.sess)
	return e
}

type coldKeep struct {
	CanDrop bool `json:"can_drop"`
	Keep    bool `json:"keep"`
}

// call is safe from any goroutine: it reports instead of failing the test.
func (e *coldSendEnv) call(method, path string, body any) (int, string, error) {
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, "", err
		}
		r = strings.NewReader(string(raw))
	}
	req, err := http.NewRequest(method, e.srv.URL+path, r)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Moa-Request", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close() //nolint:errcheck
	out, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out), err
}

func (e *coldSendEnv) mustCall(method, path string, body any) (int, string) {
	e.t.Helper()
	code, out, err := e.call(method, path, body)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	return code, out
}

func (e *coldSendEnv) path(suffix string) string { return "/api/sessions/" + e.sess.ID + suffix }

// state is what a device opening the conversation is told.
func (e *coldSendEnv) state() (int, coldKeep) {
	e.t.Helper()
	code, out := e.mustCall(http.MethodGet, e.path("/cold-return"), nil)
	var k coldKeep
	if code == http.StatusOK {
		if err := json.Unmarshal([]byte(out), &k); err != nil {
			e.t.Fatalf("cold-return: %v in %s", err, out)
		}
	}
	return code, k
}

func (e *coldSendEnv) wantState(when string, want coldKeep) {
	e.t.Helper()
	if code, got := e.state(); code != http.StatusOK || got != want {
		e.t.Fatalf("%s: cold-return = %d %+v, want 200 %+v", when, code, got, want)
	}
}

func (e *coldSendEnv) setKeep(keep bool) {
	e.t.Helper()
	if code, out := e.mustCall(http.MethodPost, e.path("/cold-return"), map[string]bool{"keep": keep}); code != http.StatusOK {
		e.t.Fatalf("keep %v: %d %s", keep, code, out)
	}
}

// rosterKeep is the flag every device gets in the session list.
func (e *coldSendEnv) rosterKeep() bool {
	e.t.Helper()
	code, out := e.mustCall(http.MethodGet, "/api/sessions", nil)
	var list []SessionInfo
	if err := json.Unmarshal([]byte(out), &list); code != http.StatusOK || err != nil {
		e.t.Fatalf("list: %d %v", code, err)
	}
	for _, info := range list {
		if info.ID == e.sess.ID {
			if live := e.sess.info().KeepToolWork; live != info.KeepToolWork {
				e.t.Fatalf("the list says keep %v, the session %v", info.KeepToolWork, live)
			}
			return info.KeepToolWork
		}
	}
	e.t.Fatal("session missing from the list")
	return false
}

// settle waits until the session is idle with more than before requests made.
func (e *coldSendEnv) settle(before int) {
	e.t.Helper()
	pollUntil(e.t, 10*time.Second, "run finished", func() bool {
		msgs := e.context()
		return e.requests() > before && sessState(e.sess) == StateIdle &&
			!e.sess.runtime.Context().Agent.IsRunning() && msgs[len(msgs)-1].Role == "assistant"
	})
	e.sess.runtime.Bus.Drain(2 * time.Second)
}

// send posts to /send, waits for the turn and returns its only request.
func (e *coldSendEnv) send(body map[string]any) core.Request {
	e.t.Helper()
	before := e.requests()
	code, out := e.mustCall(http.MethodPost, e.path("/send"), body)
	if code != http.StatusAccepted || coldAction(e.t, out) != "send" {
		e.t.Fatalf("send: %d %s", code, out)
	}
	e.settle(before)
	return e.since(before)[0]
}

func (e *coldSendEnv) say(text string) core.Request {
	e.t.Helper()
	return e.send(map[string]any{"text": text, "cold_return_visible": true})
}

func (e *coldSendEnv) since(before int) []core.Request {
	e.prov.mu.Lock()
	defer e.prov.mu.Unlock()
	return append([]core.Request(nil), e.prov.reqs[before:]...)
}

func coldAction(t *testing.T, body string) string {
	t.Helper()
	var out struct {
		Action string `json:"action"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("send response %q: %v", body, err)
	}
	return out.Action
}

// hold makes the model wait, so that runs stay in flight until release.
func (e *coldSendEnv) hold() (release func()) {
	gate := make(chan struct{})
	e.prov.mu.Lock()
	next := e.prov.fn
	e.prov.fn = func(req core.Request) <-chan core.AssistantEvent {
		<-gate
		return next(req)
	}
	e.prov.mu.Unlock()
	release = sync.OnceFunc(func() { close(gate) })
	e.t.Cleanup(release) // before the manager's shutdown, which waits for runs
	return release
}

func coldLastUser(req core.Request) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			return rsText(&core.AgentMessage{Message: req.Messages[i]})
		}
	}
	return ""
}

// checkTranscript: every message there was is still there, unchanged, and what
// the user just sent follows once.
func (e *coldSendEnv) checkTranscript(said string, markers int) {
	e.t.Helper()
	shown := displayed(e.t, e.sess)
	if len(shown) < len(e.shown) {
		e.t.Fatalf("transcript went from %d to %d messages", len(e.shown), len(shown))
	}
	if a, b := crJSON(e.t, e.shown), crJSON(e.t, shown[:len(e.shown)]); a != b {
		e.t.Fatalf("transcript changed: %s", crFirstDiff(a, b))
	}
	if n := crMarkers(shown); n != markers {
		e.t.Fatalf("%d markers, want %d", n, markers)
	}
	n := 0
	for _, m := range shown[len(e.shown):] {
		if m.Role == "user" && strings.Contains(rsText(&m), said) {
			n++
		}
	}
	if n != 1 {
		e.t.Fatalf("%q is %d times in the transcript, want 1", said, n)
	}
}

// checkCleared: the message went out without the old tool output, in the very
// request it started, and the change is on disk.
func (e *coldSendEnv) checkCleared(req core.Request, said string) {
	e.t.Helper()
	if !strings.Contains(coldLastUser(req), said) {
		e.t.Fatalf("the request ends with %q, want %q", coldLastUser(req), said)
	}
	projected := e.context()
	for i, m := range projected {
		if m.Role == "user" && strings.Contains(rsText(&m), said) {
			projected = projected[:i]
			break
		}
	}
	gone, whole := crCheckProjection(e.t, e.original, projected)
	if len(gone) < 4 || len(whole) == 0 {
		e.t.Fatalf("gone %v, whole %v: want the oldest work cleared and the latest kept", gone, whole)
	}
	crCheckRequest(e.t, req, gone, whole)
	e.checkTranscript(said, 1)
	pollUntil(e.t, 5*time.Second, "clear saved", func() bool { return crSavedDrops(e.saved()) == 1 })
}

// checkWhole: the request carries everything and nothing was recorded.
func (e *coldSendEnv) checkWhole(req core.Request, said string) {
	e.t.Helper()
	if !strings.Contains(coldLastUser(req), said) {
		e.t.Fatalf("the request ends with %q, want %q", coldLastUser(req), said)
	}
	crCheckRequest(e.t, req, nil, crFirstTurns())
	e.checkTranscript(said, 0)
	if n := crSavedDrops(e.sess.runtime.Context().Tree); n != 0 {
		e.t.Fatalf("%d clears recorded, want none", n)
	}
}

func TestColdSend_VisibleOfferClearsOldToolOutput(t *testing.T) {
	t.Run("text", func(t *testing.T) {
		e := newColdSendEnv(t)
		e.wantState("before sending", coldKeep{CanDrop: true})
		e.checkCleared(e.say("carry on"), "carry on")

		e.restart()
		e.checkTranscript("carry on", 1)
		// Little is left to clear: the next cold send does not cut again.
		e.goCold()
		e.say("and then")
		e.checkTranscript("and then", 1)
	})
	t.Run("attachment", func(t *testing.T) {
		e := newColdSendEnv(t)
		req := e.send(map[string]any{"text": "read this", "cold_return_visible": true, "attachments": []Attachment{coldNote()}})
		e.checkCleared(req, "read this")
		if !strings.Contains(crJSON(t, req.Messages[len(req.Messages)-1]), "notes.txt") {
			t.Fatal("the attachment did not reach the model")
		}
	})
	t.Run("voice", func(t *testing.T) {
		e := newColdSendEnv(t)
		e.mgr.transcriber = &voiceStub{result: "said out loud"}
		before := e.requests()
		if code, body := postVoice(t, e.srv, e.sess.ID, voiceForm{audio: []byte("voice"), fields: map[string]string{"cold_return_visible": "true"}}); code != http.StatusAccepted {
			t.Fatalf("voice: %d %s", code, body)
		}
		e.settle(before)
		e.checkCleared(e.since(before)[0], "said out loud")
	})
	t.Run("voice with attachment", func(t *testing.T) {
		e := newColdSendEnv(t)
		e.mgr.transcriber = &voiceStub{result: "said about a file"}
		atts, err := json.Marshal([]Attachment{coldNote()})
		if err != nil {
			t.Fatal(err)
		}
		before := e.requests()
		if code, body := postVoice(t, e.srv, e.sess.ID, voiceForm{audio: []byte("voice"), fields: map[string]string{"cold_return_visible": "true", "attachments": string(atts)}}); code != http.StatusAccepted {
			t.Fatalf("voice: %d %s", code, body)
		}
		e.settle(before)
		req := e.since(before)[0]
		e.checkCleared(req, "said about a file")
		if !strings.Contains(crJSON(t, req.Messages[len(req.Messages)-1]), "notes.txt") {
			t.Fatal("the attachment did not reach the model")
		}
	})
}

func coldNote() Attachment {
	return Attachment{Name: "notes.txt", Mime: "text/plain", Data: base64.StdEncoding.EncodeToString([]byte("a note"))}
}

// Scenario: keep it on one device, see it on another, restart, send. It holds
// for that send only.
func TestColdSend_KeepIsSharedPersistsAndLastsOneSend(t *testing.T) {
	e := newColdSendEnv(t)
	if e.rosterKeep() {
		t.Fatal("kept before anybody asked")
	}
	e.setKeep(true)
	e.wantState("on another device", coldKeep{CanDrop: true, Keep: true})
	if !e.rosterKeep() {
		t.Fatal("the session list does not say it is kept")
	}

	// Another device changes its mind, and changes it back.
	e.setKeep(false)
	e.wantState("undone", coldKeep{CanDrop: true})
	if e.rosterKeep() {
		t.Fatal("still kept in the list after undoing it")
	}
	e.setKeep(true)

	// On disk as soon as it is accepted, without waiting for a clean close.
	saved, _, err := session.FindSessionReadOnly(e.mgr.sessionBaseDir, e.sess.ID)
	if err != nil || saved.Metadata["keep_tool_work"] != true {
		t.Fatalf("the choice is not saved: %v", err)
	}
	e.restart()
	e.goCold()
	e.wantState("after a restart", coldKeep{CanDrop: true, Keep: true})
	if !e.rosterKeep() {
		t.Fatal("the restart forgot it was kept")
	}

	e.checkWhole(e.say("with everything"), "with everything")
	if e.rosterKeep() {
		t.Fatal("still kept after the send")
	}

	e.restart()
	e.goCold()
	e.wantState("cold again", coldKeep{CanDrop: true})
	e.original, e.shown = e.context(), displayed(t, e.sess)
	e.checkCleared(e.say("without it now"), "without it now")
}

func TestColdSend_UndoneKeepClears(t *testing.T) {
	e := newColdSendEnv(t)
	e.setKeep(true)
	e.setKeep(false)
	e.checkCleared(e.say("carry on"), "carry on")
}

// A send that never became a message neither clears nor uses up the choice.
func TestColdSend_RejectedSendChangesNothing(t *testing.T) {
	for _, keep := range []bool{false, true} {
		t.Run(fmt.Sprintf("keep %v", keep), func(t *testing.T) {
			e := newColdSendEnv(t)
			if keep {
				e.setKeep(true)
			}
			before := e.requests()
			code, body := e.mustCall(http.MethodPost, e.path("/send"), map[string]any{
				"text": "with a broken file", "attachments": []Attachment{{Name: "x.png", Mime: "image/png", Data: "not base64!"}},
			})
			if code != http.StatusBadRequest {
				t.Fatalf("broken attachment: %d %s", code, body)
			}
			e.sess.runtime.Bus.Drain(2 * time.Second)
			if a, b := crJSON(t, e.original), crJSON(t, e.context()); a != b {
				t.Fatalf("the rejected send changed the context: %s", crFirstDiff(a, b))
			}
			if a, b := crJSON(t, e.shown), crJSON(t, displayed(t, e.sess)); a != b {
				t.Fatalf("the rejected send changed the transcript: %s", crFirstDiff(a, b))
			}
			if e.requests() != before {
				t.Fatal("the rejected send called the model")
			}
			e.wantState("after the rejected send", coldKeep{CanDrop: true, Keep: keep})
			if req := e.say("now for real"); keep {
				e.checkWhole(req, "now for real")
			} else {
				e.checkCleared(req, "now for real")
			}
		})
	}
}

// Keeping is only for an idle conversation with something to clear.
func TestColdSend_KeepRefusedWhenNothingWouldBeCleared(t *testing.T) {
	refused := func(t *testing.T, e *coldSendEnv) {
		t.Helper()
		if code, k := e.state(); code == http.StatusOK && k.CanDrop {
			t.Fatalf("offered: %+v", k)
		}
		if code, body := e.mustCall(http.MethodPost, e.path("/cold-return"), map[string]bool{"keep": true}); code != http.StatusConflict {
			t.Fatalf("keep = %d %s, want 409", code, body)
		}
		if e.rosterKeep() {
			t.Fatal("the refused keep was recorded")
		}
	}
	t.Run("warm", func(t *testing.T) {
		e := newColdSendEnv(t)
		e.idleFor(0)
		refused(t, e)
	})
	t.Run("little to clear", func(t *testing.T) {
		e := newColdSendEnv(t)
		e.say("carry on")
		e.goCold()
		refused(t, e)
	})
	t.Run("running", func(t *testing.T) {
		e := newColdSendEnv(t)
		release := e.hold()
		before := e.requests()
		if code, body := e.mustCall(http.MethodPost, e.path("/send"), map[string]any{"text": "carry on", "cold_return_visible": true}); code != http.StatusAccepted {
			t.Fatalf("send: %d %s", code, body)
		}
		pollUntil(t, 5*time.Second, "request sent", func() bool { return e.requests() > before })
		refused(t, e)
		release()
		e.settle(before)
	})
}

// The page may have been open since the cache was cold. What counts is whether
// it is cold when the message is admitted.
func TestColdSend_WarmAgainByTheTimeItIsSent(t *testing.T) {
	t.Run("between looking and sending", func(t *testing.T) {
		e := newColdSendEnv(t)
		e.wantState("looking", coldKeep{CanDrop: true})
		e.idleFor(0)
		e.checkWhole(e.say("carry on"), "carry on")
	})
	t.Run("while the voice message is transcribed", func(t *testing.T) {
		e := newColdSendEnv(t)
		e.checkWhole(e.voiceMeanwhile("said slowly", func() { e.idleFor(0) }), "said slowly")
	})
}

func TestColdSend_KeptWhileVoiceIsTranscribed(t *testing.T) {
	e := newColdSendEnv(t)
	e.checkWhole(e.voiceMeanwhile("said slowly", func() { e.setKeep(true) }), "said slowly")
	if e.rosterKeep() {
		t.Fatal("still kept after the send")
	}
}

// voiceMeanwhile runs do after the recording arrives and before its text does.
func (e *coldSendEnv) voiceMeanwhile(text string, do func()) core.Request {
	e.t.Helper()
	stub := &voiceStub{result: text, release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(stub.release) })
	defer release()
	e.mgr.transcriber = stub
	form, contentType := voiceForm{audio: []byte("voice"), fields: map[string]string{"cold_return_visible": "true"}}.encode(e.t)
	before := e.requests()
	done := make(chan error, 1)
	go func() {
		req, err := http.NewRequest(http.MethodPost, e.srv.URL+e.path("/voice-send"), form)
		if err != nil {
			done <- err
			return
		}
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("X-Moa-Request", "1")
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			resp.Body.Close() //nolint:errcheck
			if resp.StatusCode != http.StatusAccepted {
				err = fmt.Errorf("voice: %s", resp.Status)
			}
		}
		done <- err
	}()
	pollUntil(e.t, 5*time.Second, "transcribing", func() bool { return stub.calls.Load() == 1 })
	do()
	release()
	if err := <-done; err != nil {
		e.t.Fatal(err)
	}
	e.settle(before)
	return e.since(before)[0]
}

func coldEvent() events.Event {
	return events.Event{ID: "evt-cold", Source: "ci", Title: "Build failed", Body: "EVENT-BODY"}
}

// Only what the user sends clears. The rest leaves the context as it was, and
// a choice to keep in place.
func TestColdSend_OnlyTheHumanClears(t *testing.T) {
	cases := []struct {
		name, said string
		send       func(t *testing.T, e *coldSendEnv)
	}{
		{"event", "EVENT-BODY", func(t *testing.T, e *coldSendEnv) {
			if _, err := e.mgr.deliverEvent(e.sess.ID, coldEvent(), true); err != nil {
				t.Fatal(err)
			}
		}},
		{"another owner", "from the owner", func(t *testing.T, e *coldSendEnv) {
			if _, _, _, err := e.mgr.send(e.sess.ID, "from the owner", nil, "", "", map[string]any{"source": "owner"}); err != nil {
				t.Fatal(err)
			}
		}},
		// The Automation API sends without a stamp, like the user does.
		{"automation", "from a script", func(t *testing.T, e *coldSendEnv) {
			e.sess.automationCreated = true
			resp := automationReq(t, e.srv, "/api/automation/sessions/"+e.sess.ID+"/reply", testAutomationToken, `{"text":"from a script"}`, false)
			defer resp.Body.Close() //nolint:errcheck
			if resp.StatusCode != http.StatusAccepted {
				t.Fatalf("automation reply: %s", resp.Status)
			}
		}},
		{"remote MCP", "from another client", func(t *testing.T, e *coldSendEnv) {
			dir := t.TempDir()
			rm, err := NewRemoteMCP(&core.RemoteMCPConfig{Enabled: true, Listen: "127.0.0.1:0"}, dir)
			if err != nil || rm == nil {
				t.Fatalf("NewRemoteMCP: %v %v", rm, err)
			}
			t.Cleanup(rm.Close)
			api := httptest.NewServer(NewServer(e.mgr, WithRemoteMCP(rm)))
			t.Cleanup(api.Close)
			remote := httptest.NewServer(rm.Handler())
			t.Cleanup(remote.Close)
			env := &remoteMCPEnv{mgr: e.mgr, rm: rm, api: api, remote: remote, dir: dir}
			_, token := env.createToken(t, "Grok Bot")
			mustTool(t, env.client(t, token), "session_act", map[string]any{"action": "send", "session_id": e.sess.ID, "text": "from another client"})
		}},
		{"skill command", "SKILL-BODY", func(t *testing.T, e *coldSendEnv) {
			dir := filepath.Join(e.sess.CWD, ".moa", "skills", "cold-check")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			body := "---\nname: cold-check\ndescription: Checks.\nuser-invocable: true\n---\nSKILL-BODY\n"
			if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if code, out := e.mustCall(http.MethodPost, e.path("/command"), map[string]any{"command": "/cold-check"}); code != http.StatusOK || !strings.Contains(out, "started skill") {
				t.Fatalf("skill: %d %s", code, out)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newColdSendEnv(t)
			before := e.requests()
			tc.send(t, e)
			e.settle(before)
			e.checkWhole(e.since(before)[0], tc.said)

			// It would still be cleared by the user, coming back cold later.
			e.goCold()
			e.wantState("afterwards", coldKeep{CanDrop: true})
			e.setKeep(true)
			before = e.requests()
			tc.send(t, e)
			e.settle(before)
			e.goCold()
			e.wantState("kept through it", coldKeep{CanDrop: true, Keep: true})
		})
	}
}

func TestColdSend_AnAnswerDoesNotClear(t *testing.T) {
	pinAsyncAskUser(t)
	e := &coldSendEnv{crEnv: newCREnv(t, "claude-opus-5-6")}
	e.srv = httptest.NewServer(NewServer(e.mgr))
	t.Cleanup(e.srv.Close)
	reply := e.prov.fn
	e.prov.fn = func(req core.Request) <-chan core.AssistantEvent {
		if f1LastUser(req) == "F1-TRIGGER" || f1LastUserIsAnswer(req) {
			return f1Script(false)(req)
		}
		return reply(req)
	}
	sendAndWait(t, e.mgr, e.sess, "F1-TRIGGER")
	qid, _ := f1AwaitAck(t, e.sess)
	e.work(crFirstTurns()...)
	e.goCold()
	e.wantState("before answering", coldKeep{CanDrop: true})

	before := e.requests()
	if code, body := f1PostAsk(t, &f1Env{srv: e.srv}, e.sess.ID, qid, "only blue"); !f1Is2xx(code) {
		t.Fatalf("answer: %d %s", code, body)
	}
	pollUntil(t, 10*time.Second, "answer delivered", func() bool {
		return e.requests() > before && strings.Contains(f1LastUser(e.lastRequest()), "only blue")
	})
	f1Settle(t, e.sess)
	for _, req := range e.since(before) {
		crCheckRequest(t, req, nil, crFirstTurns())
	}
	if n := crMarkers(displayed(t, e.sess)); n != 0 {
		t.Fatalf("%d markers, want none", n)
	}
}

// Scenario: an event wakes the cold conversation and the user writes while it
// works, and again right after. The event already paid for the whole context.
func TestColdSend_AfterAnEventWarmedIt(t *testing.T) {
	e := newColdSendEnv(t)
	release := e.hold()
	before := e.requests()
	if _, err := e.mgr.deliverEvent(e.sess.ID, coldEvent(), true); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "event request sent", func() bool { return e.requests() > before })
	code, out := e.mustCall(http.MethodPost, e.path("/send"), map[string]any{"text": "while it works"})
	if code != http.StatusAccepted || coldAction(t, out) != "steer" {
		t.Fatalf("send while running: %d %s", code, out)
	}
	release()
	pollUntil(t, 10*time.Second, "message delivered", func() bool { return strings.Contains(coldLastUser(e.lastRequest()), "while it works") })
	e.settle(before + 1)
	for _, req := range e.since(before) {
		crCheckRequest(t, req, nil, crFirstTurns())
	}
	e.checkTranscript("while it works", 0)
	e.checkWhole(e.say("right after"), "right after")
}

const coldRaceRounds = 4

// together runs both at the same time and waits for them.
func together(a, b func()) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, fn := range []func(){a, b} {
		wg.Go(func() {
			<-start
			fn()
		})
	}
	close(start)
	wg.Wait()
}

type coldReply struct {
	code int
	body string
	err  error
}

func (r coldReply) check(t *testing.T, what string, codes ...int) {
	t.Helper()
	for _, c := range codes {
		if r.err == nil && r.code == c {
			return
		}
	}
	t.Fatalf("%s: %d %s %v", what, r.code, r.body, r.err)
}

func (e *coldSendEnv) post(path string, body any) (r coldReply) {
	r.code, r.body, r.err = e.call(http.MethodPost, path, body)
	return r
}

// "Keep it" on one device against "Send" on another: a keep that was accepted
// holds for that message, and one that came late is refused, not saved for the
// next.
func TestColdSend_KeepRacesSend(t *testing.T) {
	for i := range coldRaceRounds {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			e := newColdSendEnv(t)
			release := e.hold()
			before := e.requests()
			var kept, sent coldReply
			together(
				func() { kept = e.post(e.path("/cold-return"), map[string]bool{"keep": true}) },
				func() {
					sent = e.post(e.path("/send"), map[string]any{"text": "carry on", "cold_return_visible": true})
				},
			)
			sent.check(t, "send", http.StatusAccepted)
			kept.check(t, "keep", http.StatusOK, http.StatusConflict)
			release()
			e.settle(before)
			if req := e.since(before)[0]; kept.code == http.StatusOK {
				e.checkWhole(req, "carry on")
			} else {
				e.checkCleared(req, "carry on")
			}
			if e.rosterKeep() {
				t.Fatal("still kept after the send")
			}
		})
	}
}

// An event against the user's message: whichever starts the run decides, and
// the context never changes under a request already sent.
func TestColdSend_EventRacesSend(t *testing.T) {
	for i := range coldRaceRounds {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			e := newColdSendEnv(t)
			release := e.hold()
			before := e.requests()
			deliver := func() error {
				_, err := e.mgr.deliverEvent(e.sess.ID, coldEvent(), true)
				return err
			}
			send := func() coldReply {
				return e.post(e.path("/send"), map[string]any{"text": "carry on", "cold_return_visible": true})
			}
			var eventErr error
			var sent coldReply
			together(func() { eventErr = deliver() }, func() { sent = send() })
			if eventErr != nil {
				t.Fatal(eventErr)
			}
			sent.check(t, "send", http.StatusAccepted)
			release()
			pollUntil(t, 10*time.Second, "both delivered", func() bool {
				raw := crJSON(t, e.lastRequest().Messages)
				return strings.Contains(raw, "carry on") && strings.Contains(raw, "EVENT-BODY")
			})
			e.settle(before)
			reqs := e.since(before)
			if coldAction(t, sent.body) == "send" {
				e.checkCleared(reqs[0], "carry on")
				return
			}
			for _, req := range reqs {
				crCheckRequest(t, req, nil, crFirstTurns())
			}
			e.checkTranscript("carry on", 0)
		})
	}
}

// Two devices send at once: only the message that starts the run clears. The
// other one is queued even if both devices saw the session idle.
func TestColdSend_TwoSendsClearOnce(t *testing.T) {
	for i := range coldRaceRounds {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			e := newColdSendEnv(t)
			release := e.hold()
			before := e.requests()
			said := []string{"from the phone", "from the laptop"}
			var sent [2]coldReply
			together(
				func() {
					sent[0] = e.post(e.path("/send"), map[string]any{"text": said[0], "cold_return_visible": true})
				},
				func() {
					sent[1] = e.post(e.path("/send"), map[string]any{"text": said[1], "cold_return_visible": true})
				},
			)
			first, queued := -1, false
			for i, r := range sent {
				r.check(t, said[i], http.StatusAccepted)
				if coldAction(t, r.body) == "steer" {
					queued = true
				} else if first >= 0 {
					t.Fatal("both messages started a run")
				} else {
					first = i
				}
			}
			if first < 0 {
				t.Fatalf("no message started a run: %+v", sent)
			}
			release()
			if queued {
				pollUntil(t, 10*time.Second, "queued message delivered", func() bool {
					return strings.Contains(crJSON(t, e.lastRequest().Messages), said[1-first])
				})
			}
			e.settle(before)
			e.checkCleared(e.since(before)[0], said[first])
			if queued {
				e.checkTranscript(said[1-first], 1)
			}
		})
	}
}

func TestColdSend_AfterProviderError(t *testing.T) {
	for _, keep := range []bool{false, true} {
		t.Run(fmt.Sprint(keep), func(t *testing.T) {
			e := newColdSendEnv(t)
			e.sess.runtime.State.MustTransition(bus.StateRunning)
			e.sess.runtime.State.MustTransition(bus.StateError)
			e.wantState("after failed run", coldKeep{CanDrop: true})
			if keep {
				e.setKeep(true)
			}
			const text = "/home/example/build.log is missing"
			if req := e.say(text); keep {
				e.checkWhole(req, text)
			} else {
				e.checkCleared(req, text)
			}
			if e.rosterKeep() {
				t.Fatal("kept past the send")
			}
		})
	}
}

func TestColdSend_NoOfferKeepsEverything(t *testing.T) {
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"old client", map[string]any{"text": "carry on"}},
		{"document note", map[string]any{"text": "carry on", "attachments": []Attachment{coldNote()}}},
		{"offer not on screen", map[string]any{"text": "carry on", "cold_return_visible": false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newColdSendEnv(t)
			e.wantState("eligible", coldKeep{CanDrop: true})
			e.checkWhole(e.send(tc.body), "carry on")
		})
	}
	t.Run("voice without flag spends Keep", func(t *testing.T) {
		e := newColdSendEnv(t)
		e.setKeep(true)
		e.mgr.transcriber = &voiceStub{result: "no line"}
		before := e.requests()
		if code, body := postVoice(t, e.srv, e.sess.ID, voiceForm{audio: []byte("voice")}); code != http.StatusAccepted {
			t.Fatalf("voice: %d %s", code, body)
		}
		e.settle(before)
		e.checkWhole(e.since(before)[0], "no line")
		if e.rosterKeep() {
			t.Fatal("Keep was not spent")
		}
	})
}
