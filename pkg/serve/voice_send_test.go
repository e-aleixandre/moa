package serve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// voiceStub is a transcriber that can hold a call until released and records
// whether its context was still alive when it answered.
type voiceStub struct {
	result  string
	err     error
	release chan struct{}

	calls   atomic.Int32
	mu      sync.Mutex
	got     []byte
	ctxErrs []error
}

func (s *voiceStub) Transcribe(ctx context.Context, audio io.Reader, _ string, _ core.TranscribeOptions) (string, error) {
	b, _ := io.ReadAll(audio)
	s.calls.Add(1)
	if s.release != nil {
		<-s.release
	}
	s.mu.Lock()
	s.got = b
	s.ctxErrs = append(s.ctxErrs, ctx.Err())
	s.mu.Unlock()
	return s.result, s.err
}

func (s *voiceStub) contextErrors() []error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]error(nil), s.ctxErrs...)
}

type voiceForm struct {
	audio  []byte
	fields map[string]string
}

func (f voiceForm) encode(t *testing.T) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if f.audio != nil {
		part, err := mw.CreateFormFile("audio", "recording.webm")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(f.audio); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range f.fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf, mw.FormDataContentType()
}

func voiceRequest(t *testing.T, ctx context.Context, srv *httptest.Server, sessionID string, f voiceForm) (*http.Response, error) {
	t.Helper()
	body, ct := f.encode(t)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/sessions/"+sessionID+"/voice-send", body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", ct)
	req.Header.Set("X-Moa-Request", "1")
	return http.DefaultClient.Do(req)
}

func postVoice(t *testing.T, srv *httptest.Server, sessionID string, f voiceForm) (int, string) {
	t.Helper()
	resp, err := voiceRequest(t, context.Background(), srv, sessionID, f)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func newVoiceServer(t *testing.T, stub core.Transcriber, handlers ...mockHandler) (*httptest.Server, *Manager) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	mgr := newTestManager(t, ctx, newMockProvider(handlers...))
	mgr.transcriber = stub
	srv := httptest.NewServer(NewServer(mgr))
	t.Cleanup(srv.Close)
	return srv, mgr
}

func userTexts(sess *ManagedSession) []string {
	var out []string
	for _, m := range sess.runtime.Context().Agent.Messages() {
		if m.Role != "user" {
			continue
		}
		for _, c := range m.Content {
			if c.Type == "text" {
				out = append(out, c.Text)
			}
		}
	}
	return out
}

func hasUserText(sess *ManagedSession, want string) bool {
	for _, got := range userTexts(sess) {
		if got == want {
			return true
		}
	}
	return false
}

func TestVoiceSend_IdleSessionTranscribesAndRunsWithDraft(t *testing.T) {
	stub := &voiceStub{result: "  revisa el login en Safari "}
	srv, mgr := newVoiceServer(t, stub, simpleResponseHandler("ok"))
	sess, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}

	status, body := postVoice(t, srv, sess.ID, voiceForm{audio: []byte("voice-bytes"), fields: map[string]string{
		"before": "Contexto: PR 482.",
		"after":  "\n\nfin",
		"msg_id": "c-voice_1",
	}})
	if status != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body=%s", status, body)
	}
	var resp voiceSendResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Action != "send" || resp.MsgID != "c-voice_1" || resp.Text != "revisa el login en Safari" {
		t.Fatalf("response = %+v, want send under c-voice_1 with the trimmed transcript", resp)
	}
	if string(stub.got) != "voice-bytes" {
		t.Fatalf("transcriber got %q", stub.got)
	}
	want := "Contexto: PR 482. revisa el login en Safari\n\nfin"
	pollUntil(t, 5*time.Second, "message delivered", func() bool { return hasUserText(sess, want) })
	pollUntil(t, 5*time.Second, "run settles", func() bool { return sessState(sess) == StateIdle })
}

func TestVoiceSend_RunningSessionQueuesSteer(t *testing.T) {
	stub := &voiceStub{result: "y añade un test"}
	srv, mgr := newVoiceServer(t, stub, delayedResponseHandler(3*time.Second, "slow"), simpleResponseHandler("ok"))
	sess, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if action, _, _, err := mgr.Send(sess.ID, "start", nil, "", ""); err != nil || action != "send" {
		t.Fatalf("start = (%q, %v)", action, err)
	}
	pollUntil(t, 2*time.Second, "running", func() bool { return sessState(sess) == StateRunning })

	status, body := postVoice(t, srv, sess.ID, voiceForm{audio: []byte("voice"), fields: map[string]string{
		"steer_id": "c-vsteer", "msg_id": "c-vmsg",
	}})
	if status != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body=%s", status, body)
	}
	var resp voiceSendResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Action != "steer" || resp.SteerID != "c-vsteer" {
		t.Fatalf("response = %+v, want a steer under c-vsteer", resp)
	}
	queued := sess.runtime.Context().Agent.PendingSteers()
	if len(queued) != 1 || queued[0].ID != "c-vsteer" || queued[0].Text != "y añade un test" {
		t.Fatalf("queue = %+v, want the transcript as c-vsteer", queued)
	}
	pollUntil(t, 10*time.Second, "steer delivered", func() bool { return hasUserText(sess, "y añade un test") })
}

// The phone locks right after the upload: the connection is gone before the
// transcription answers. The server must finish and deliver anyway.
func TestVoiceSend_ClientDisconnectAfterUploadStillDelivers(t *testing.T) {
	stub := &voiceStub{result: "mensaje desde el bolsillo", release: make(chan struct{})}
	srv, mgr := newVoiceServer(t, stub, simpleResponseHandler("ok"))
	sess, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}

	ctx, hangUp := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		resp, err := voiceRequest(t, ctx, srv, sess.ID, voiceForm{audio: []byte("voice"), fields: map[string]string{"msg_id": "c-locked"}})
		if err == nil {
			resp.Body.Close() //nolint:errcheck
		}
		done <- err
	}()
	pollUntil(t, 2*time.Second, "upload received", func() bool { return stub.calls.Load() == 1 })
	hangUp()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("client error = %v, want the cancelled request", err)
	}
	// Let the server notice the closed connection before answering.
	time.Sleep(50 * time.Millisecond)
	close(stub.release)

	pollUntil(t, 5*time.Second, "message delivered after hang-up", func() bool {
		return hasUserText(sess, "mensaje desde el bolsillo")
	})
	if errs := stub.contextErrors(); len(errs) != 1 || errs[0] != nil {
		t.Fatalf("transcription context errors = %v, want one live context", errs)
	}

	// The phone wakes up and retries the same recording: it learns the
	// outcome, and the message is not sent twice.
	status, body := postVoice(t, srv, sess.ID, voiceForm{audio: []byte("voice"), fields: map[string]string{"msg_id": "c-locked"}})
	if status != http.StatusAccepted || !strings.Contains(body, `"msg_id":"c-locked"`) {
		t.Fatalf("retry = %d %s, want the first attempt's 202", status, body)
	}
	pollUntil(t, 5*time.Second, "run settles", func() bool { return sessState(sess) == StateIdle })
	if n := stub.calls.Load(); n != 1 {
		t.Fatalf("transcriptions = %d, want 1", n)
	}
	count := 0
	for _, text := range userTexts(sess) {
		if text == "mensaje desde el bolsillo" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("message delivered %d times, want once", count)
	}
}

func TestVoiceSend_RetryWhileInFlightWaitsForTheFirstOutcome(t *testing.T) {
	stub := &voiceStub{result: "una vez", release: make(chan struct{})}
	srv, mgr := newVoiceServer(t, stub, simpleResponseHandler("ok"))
	sess, _ := mgr.CreateSession(CreateOpts{})

	first := make(chan int, 1)
	go func() {
		status, _ := postVoice(t, srv, sess.ID, voiceForm{audio: []byte("v"), fields: map[string]string{"msg_id": "c-dup"}})
		first <- status
	}()
	pollUntil(t, 2*time.Second, "first in flight", func() bool { return stub.calls.Load() == 1 })
	second := make(chan int, 1)
	go func() {
		status, _ := postVoice(t, srv, sess.ID, voiceForm{audio: []byte("v"), fields: map[string]string{"msg_id": "c-dup"}})
		second <- status
	}()
	time.Sleep(50 * time.Millisecond)
	close(stub.release)
	if a, b := <-first, <-second; a != http.StatusAccepted || b != http.StatusAccepted {
		t.Fatalf("statuses = %d, %d, want 202 twice", a, b)
	}
	if n := stub.calls.Load(); n != 1 {
		t.Fatalf("transcriptions = %d, want 1", n)
	}
	pollUntil(t, 5*time.Second, "run settles", func() bool { return sessState(sess) == StateIdle })
}

func TestVoiceSend_ErrorsLeaveTheSessionUsable(t *testing.T) {
	cases := []struct {
		name   string
		stub   *voiceStub
		form   voiceForm
		status int
		body   string
	}{
		{"missing audio", &voiceStub{result: "x"}, voiceForm{fields: map[string]string{"before": "hola"}}, http.StatusBadRequest, "missing audio"},
		{"empty audio", &voiceStub{result: "x"}, voiceForm{audio: []byte{}}, http.StatusBadRequest, "No audio captured"},
		{"transcription error", &voiceStub{err: errors.New("plan transcribe: HTTP 500")}, voiceForm{audio: []byte("v"), fields: map[string]string{"msg_id": "c-err"}}, http.StatusBadGateway, "Transcription failed"},
		{"silence", &voiceStub{result: "  \n"}, voiceForm{audio: []byte("v")}, http.StatusUnprocessableEntity, "No speech detected"},
		{"bad mentions", &voiceStub{result: "x"}, voiceForm{audio: []byte("v"), fields: map[string]string{"session_mentions": `{"no":1}`}}, http.StatusBadRequest, "session_mentions"},
		{"bad attachments", &voiceStub{result: "x"}, voiceForm{audio: []byte("v"), fields: map[string]string{"attachments": `nope`}}, http.StatusBadRequest, "attachments"},
		{"too large", &voiceStub{result: "x"}, voiceForm{audio: make([]byte, maxVoiceAudioBytes+1)}, http.StatusRequestEntityTooLarge, "too large"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, mgr := newVoiceServer(t, tc.stub, simpleResponseHandler("ok"))
			sess, err := mgr.CreateSession(CreateOpts{})
			if err != nil {
				t.Fatal(err)
			}
			status, body := postVoice(t, srv, sess.ID, tc.form)
			if status != tc.status || !strings.Contains(body, tc.body) {
				t.Fatalf("got %d %q, want %d containing %q", status, body, tc.status, tc.body)
			}
			if texts := userTexts(sess); len(texts) != 0 {
				t.Fatalf("messages sent on failure: %v", texts)
			}
			if sessState(sess) != StateIdle {
				t.Fatalf("state = %v, want idle", sessState(sess))
			}
			if action, _, _, err := mgr.Send(sess.ID, "sigue funcionando", nil, "", ""); err != nil || action != "send" {
				t.Fatalf("send after failure = (%q, %v)", action, err)
			}
			pollUntil(t, 5*time.Second, "run settles", func() bool { return sessState(sess) == StateIdle })
		})
	}
}

func TestVoiceSend_UnknownSessionAndNoTranscriber(t *testing.T) {
	stub := &voiceStub{result: "x"}
	srv, _ := newVoiceServer(t, stub)
	if status, _ := postVoice(t, srv, "nope", voiceForm{audio: []byte("v")}); status != http.StatusNotFound {
		t.Fatalf("unknown session = %d, want 404", status)
	}
	if n := stub.calls.Load(); n != 0 {
		t.Fatalf("transcribed %d times for a missing session", n)
	}

	bare, bareMgr := newVoiceServer(t, nil)
	sess, _ := bareMgr.CreateSession(CreateOpts{})
	if status, _ := postVoice(t, bare, sess.ID, voiceForm{audio: []byte("v")}); status != http.StatusServiceUnavailable {
		t.Fatalf("no transcriber = %d, want 503", status)
	}
}

func TestJoinVoiceText(t *testing.T) {
	for _, tc := range []struct{ before, transcript, after, want string }{
		{"", "hola", "", "hola"},
		{"Contexto:", "hola", "", "Contexto: hola"},
		{"Contexto: ", "hola", "", "Contexto: hola"},
		{"<quote>\n\n", "hola", "\n\nref", "<quote>\n\nhola\n\nref"},
		{"a", "b", "c", "a b c"},
	} {
		if got := joinVoiceText(tc.before, tc.transcript, tc.after); got != tc.want {
			t.Errorf("joinVoiceText(%q, %q, %q) = %q, want %q", tc.before, tc.transcript, tc.after, got, tc.want)
		}
	}
}

func TestCapabilitiesAdvertiseLiveTranscriptionOnlyForThePlan(t *testing.T) {
	for _, tc := range []struct {
		name string
		mgr  *Manager
		want bool
	}{
		{"plan", &Manager{transcriber: &voiceStub{}, transcribeLive: true}, true},
		{"api key", &Manager{transcriber: &voiceStub{}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handleCapabilities(tc.mgr)(rec, httptest.NewRequest(http.MethodGet, "/api/capabilities", nil))
			var caps map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &caps); err != nil {
				t.Fatal(err)
			}
			if caps["transcribe_live"] != tc.want || caps["transcribe"] != true {
				t.Fatalf("caps = %v, want transcribe_live %v", caps, tc.want)
			}
		})
	}
}
