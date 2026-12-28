package serve

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/attachment"
	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
)

// POST /send with `once`: msg_id is the message. A client that got no answer
// sends it again with the same ids, and the conversation has it once.

type onceReply struct {
	code        int
	Action      string          `json:"action"`
	MsgID       string          `json:"msg_id"`
	SteerID     string          `json:"steer_id"`
	Duplicate   bool            `json:"duplicate"`
	Attachments []AttachmentDTO `json:"attachments"`
}

type onceHarness struct {
	t    *testing.T
	root string
	mgr  *Manager
	stop context.CancelFunc
	id   string
	// gate holds the provider while it is set: the session is working.
	mu   sync.Mutex
	gate chan struct{}
}

func newOnceHarness(t *testing.T) *onceHarness {
	h := &onceHarness{t: t, root: t.TempDir()}
	h.start()
	sess, err := h.mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	h.id = sess.ID
	return h
}

func (h *onceHarness) start() {
	ctx, cancel := context.WithCancel(context.Background())
	h.stop = cancel
	h.t.Cleanup(cancel)
	reply := func(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
		h.mu.Lock()
		gate := h.gate
		h.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return simpleResponseHandler("reply")(ctx, req)
	}
	handlers := make([]mockHandler, 40)
	for i := range handlers {
		handlers[i] = reply
	}
	provider := newMockProvider(handlers...)
	cfg := core.MoaConfig{DisableSandbox: true, AutoTitleModel: "off", SessionBriefModel: "off"}
	mgr := NewManager(ctx, ManagerConfig{
		ProviderFactory: func(core.Model) (core.Provider, error) { return provider, nil },
		DefaultModel:    core.Model{ID: "claude-haiku-4-5-20251001", Provider: "anthropic", MaxInput: 200_000},
		WorkspaceRoot:   h.root,
		MoaCfg:          cfg,
		ConfigLoader:    isolatedTestConfigLoader(h.t, cfg),
		SessionBaseDir:  h.root + "/sessions",
		SchedulePath:    h.root + "/schedules.json",
	})
	h.t.Cleanup(func() {
		_ = mgr.CloseSession(h.id)
		mgr.Shutdown()
	})
	h.mgr = mgr
	store, err := attachment.New(h.root + "/blobs")
	if err != nil {
		h.t.Fatal(err)
	}
	h.mgr.attachStore = store
}

// restart is a new process over the same disk.
func (h *onceHarness) restart() {
	h.t.Helper()
	if err := h.mgr.CloseSession(h.id); err != nil {
		h.t.Fatal(err)
	}
	h.mgr.Shutdown()
	h.stop()
	h.start()
	if _, err := h.mgr.ResumeSession(h.id); err != nil {
		h.t.Fatal(err)
	}
}

func (h *onceHarness) work() (finish func()) {
	h.t.Helper()
	gate := make(chan struct{})
	h.mu.Lock()
	h.gate = gate
	h.mu.Unlock()
	if r := h.send(map[string]any{"text": "work"}); r.Action != "send" {
		h.t.Fatalf("starting work: %+v", r)
	}
	return func() {
		h.mu.Lock()
		h.gate = nil
		h.mu.Unlock()
		close(gate)
		h.settle()
	}
}

func (h *onceHarness) send(body map[string]any) onceReply {
	h.t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+h.id+"/send", bytes.NewReader(raw))
	req.SetPathValue("id", h.id)
	rec := httptest.NewRecorder()
	handleSend(h.mgr)(rec, req)
	r := onceReply{code: rec.Code}
	_ = json.Unmarshal(rec.Body.Bytes(), &r)
	if rec.Code != http.StatusAccepted {
		h.t.Errorf("send: %d %s", rec.Code, rec.Body.String())
	}
	return r
}

func (h *onceHarness) sess() *ManagedSession {
	s, ok := h.mgr.Get(h.id)
	if !ok {
		h.t.Fatal("session not loaded")
	}
	return s
}

func (h *onceHarness) settle() {
	h.t.Helper()
	pollUntil(h.t, 10*time.Second, "settled", func() bool {
		n, _ := bus.QueryTyped[bus.GetQueueLen, int](h.sess().runtime.Bus, bus.GetQueueLen{})
		return n == 0 && sessState(h.sess()) == StateIdle
	})
}

// times counts, in the whole transcript, the messages that say text.
func (h *onceHarness) times(text string) int {
	h.t.Helper()
	msgs, err := h.mgr.historyMessages(h.id)
	if err != nil {
		h.t.Fatal(err)
	}
	n := 0
	for _, m := range msgs {
		for _, c := range m.Content {
			if m.Role == "user" && strings.Contains(c.Text, text) {
				n++
			}
		}
	}
	return n
}

func (h *onceHarness) duplicate(body map[string]any) {
	h.t.Helper()
	runs := h.sess().runtime.Context().RunGenAtomic.Load()
	if r := h.send(body); !r.Duplicate || r.MsgID != body["msg_id"] {
		h.t.Fatalf("retry = %+v, want the same success marked duplicate", r)
	}
	if got := h.sess().runtime.Context().RunGenAtomic.Load(); got != runs {
		h.t.Fatalf("the retry started a run (%d -> %d)", runs, got)
	}
}

func onceMsg(text, id string) map[string]any {
	return map[string]any{"text": text, "msg_id": id, "steer_id": "s-" + id, "once": true}
}

func withFile(body map[string]any) map[string]any {
	body["attachments"] = []map[string]string{{
		"name": "plan.txt", "mime": "text/plain", "data": base64.StdEncoding.EncodeToString([]byte("table plan")),
	}}
	return body
}

func TestSendOnce_LostAnswer(t *testing.T) {
	h := newOnceHarness(t)
	idle, busy := onceMsg("IDLE", "c-idle"), onceMsg("BUSY", "c-busy")

	h.send(idle)
	h.settle()
	h.duplicate(idle)

	finish := h.work()
	if r := h.send(busy); r.Action != "steer" || r.SteerID != "s-c-busy" {
		t.Fatalf("busy send = %+v", r)
	}
	h.duplicate(busy) // still queued
	finish()
	h.duplicate(busy) // delivered: only its msg_id tells it apart now
	h.restart()
	h.duplicate(idle)
	h.duplicate(busy)
	if h.times("IDLE") != 1 || h.times("BUSY") != 1 {
		t.Fatalf("IDLE %d, BUSY %d, want 1 and 1", h.times("IDLE"), h.times("BUSY"))
	}
}

func TestSendOnce_AtTheSameTime(t *testing.T) {
	for _, tc := range []struct {
		name       string
		busy, file bool
	}{{"idle", false, false}, {"working", true, false}, {"idle with a file", false, true}, {"working with a file", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newOnceHarness(t)
			finish := h.settle
			if tc.busy {
				finish = h.work()
			}
			body := onceMsg("TWICE", "c-twice")
			if tc.file {
				body = withFile(body)
			}
			const copies = 6
			replies := make([]onceReply, copies)
			var ready, done sync.WaitGroup
			ready.Add(1)
			for i := range replies {
				done.Add(1)
				go func() {
					defer done.Done()
					ready.Wait()
					replies[i] = h.send(body)
				}()
			}
			ready.Done()
			done.Wait()
			finish()
			taken := []onceReply{}
			for _, r := range replies {
				if !r.Duplicate {
					taken = append(taken, r)
				}
			}
			if len(taken) != 1 || h.times("TWICE") != 1 {
				t.Fatalf("%d accepted and %d in the transcript, want 1 and 1", len(taken), h.times("TWICE"))
			}
			if !tc.file {
				return
			}
			// The copies neither stored the file again nor took the original's.
			raw, err := os.ReadFile(filepath.Join(h.root, "blobs", "sessions", h.id+".json"))
			if err != nil {
				t.Fatal(err)
			}
			id := taken[0].Attachments[0].ID
			if n := strings.Count(string(raw), `"att_`); n < 1 || strings.Count(string(raw), id) != n {
				t.Fatalf("the session's files are not only %s:\n%s", id, raw)
			}
			file, _, err := h.mgr.attachStore.Open(h.id, id)
			if err != nil {
				t.Fatalf("the original's file is gone: %v", err)
			}
			_ = file.Close()
		})
	}
}

func TestSendOnce_AfterTheContextWasCut(t *testing.T) {
	for name, cut := range map[string]func(*onceHarness) error{
		"compact":     func(h *onceHarness) error { return h.sess().runtime.Bus.Execute(bus.CompactSession{}) },
		"start fresh": func(h *onceHarness) error { return h.sess().runtime.Bus.Execute(bus.StartFreshSession{}) },
		"trim": func(h *onceHarness) error {
			ids := historyMsgIDs(h.sess())
			h.sess().runtime.Bus.Publish(bus.ContextTrimmed{Payload: &core.TrimPayload{
				WatermarkMsgID: ids[len(ids)-1], Version: 1, TokensBefore: 9000, TokensAfter: 4000, Results: 1,
			}})
			pollUntil(h.t, 5*time.Second, "trim recorded", func() bool { return h.sess().runtime.Context().Tree.TrimWatermark() != "" })
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newOnceHarness(t)
			direct, queued := onceMsg("DIRECT", "c-direct"), onceMsg("QUEUED", "c-queued")
			h.send(direct)
			h.settle()
			finish := h.work()
			h.send(queued)
			finish()
			for range 4 {
				h.send(map[string]any{"text": "more " + strings.Repeat("words ", 12000)})
				h.settle()
			}
			if err := cut(h); err != nil {
				t.Fatal(err)
			}
			h.settle()
			for _, m := range h.sess().runtime.Context().Agent.Messages() {
				if m.MsgID == "c-direct" && name != "trim" {
					t.Fatal("the message is still in the context: nothing was cut")
				}
			}
			h.duplicate(direct)
			h.duplicate(queued)
			h.restart()
			h.duplicate(direct)
			h.duplicate(queued)
		})
	}
}

func TestSendOnce_AfterARewind(t *testing.T) {
	h := newOnceHarness(t)
	h.send(map[string]any{"text": "BEFORE", "msg_id": "c-before"})
	h.settle()
	rewound := onceMsg("REWOUND", "c-rewound")
	h.send(rewound)
	h.settle()
	if err := h.sess().runtime.Bus.Execute(bus.BranchTo{EntryID: "c-rewound", Before: true}); err != nil {
		t.Fatal(err)
	}
	h.duplicate(rewound)
	h.restart()
	h.duplicate(rewound)

	if h.times("REWOUND") != 0 {
		t.Fatal("a late retry brought back what a rewind took out")
	}
}

func TestSendOnce_SameIDIsTheSameMessageWhateverItSays(t *testing.T) {
	h := newOnceHarness(t)
	h.send(onceMsg("ORIGINAL", "c-same"))
	h.settle()
	h.duplicate(onceMsg("CHANGED", "c-same"))
	if h.times("ORIGINAL") != 1 || h.times("CHANGED") != 0 {
		t.Fatal("another text under a used id replaced or joined the original")
	}
}

// Clients that do not say `once` keep what they had: every send is delivered,
// and a queued one lands under an id of its own.
func TestSendWithoutOnce_IsAsBefore(t *testing.T) {
	h := newOnceHarness(t)
	old := map[string]any{"text": "OLD", "msg_id": "c-old", "steer_id": "s-old"}
	h.send(old)
	h.settle()
	if r := h.send(old); r.Duplicate || r.MsgID == "c-old" {
		t.Fatalf("second send = %+v, want it delivered under a fresh id", r)
	}
	h.settle()
	finish := h.work()
	h.send(map[string]any{"text": "OLD", "msg_id": "c-queued", "steer_id": "s-queued"})
	h.send(map[string]any{"text": "OLD", "steer_id": "s-bare"})
	finish()
	if n := h.times("OLD"); n != 4 {
		t.Fatalf("delivered %d of 4", n)
	}
	for _, id := range historyMsgIDs(h.sess()) {
		if id == "c-queued" {
			t.Fatal("a queued message took the client's msg_id without once")
		}
	}
	// `once` without a usable id cannot tell messages apart: both are sent.
	for range 2 {
		h.send(map[string]any{"text": "NOID", "once": true})
		h.settle()
	}
	if n := h.times("NOID"); n != 2 {
		t.Fatalf("without an id, delivered %d of 2", n)
	}
}

// Two copies can both pass the manager's early look; the lock that accepts a
// message is what decides. Straight to it, on each way in.
func TestSendOnce_TheBusDecides(t *testing.T) {
	h := newOnceHarness(t)
	content := []core.Content{core.TextContent("c")}
	twice := func(name string, cmd any) {
		t.Helper()
		if err := h.sess().runtime.Bus.Execute(cmd); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := h.sess().runtime.Bus.Execute(cmd); !errors.Is(err, bus.ErrMessageAlreadyAccepted) {
			t.Fatalf("%s again = %v, want ErrMessageAlreadyAccepted", name, err)
		}
	}
	twice("prompt", bus.SendPrompt{Text: "a", MsgID: "c-prompt", Once: true})
	h.settle()
	twice("prompt with content", bus.SendPromptWithContent{Content: content, MsgID: "c-content", Once: true})
	h.settle()
	finish := h.work()
	twice("steer", bus.SteerAgent{ID: "s1", Text: "b", MsgID: "c-steer", Once: true})
	finish()
}

// What left the queue without being delivered is nowhere: trying again is an
// order to send it, from this device or another, before and after a restart.
func TestSendOnce_WithdrawnFromTheQueueCanBeSentAgain(t *testing.T) {
	for _, reopen := range []bool{false, true} {
		h := newOnceHarness(t)
		finish := h.work()
		body := onceMsg("WITHDRAWN", "c-withdrawn")
		h.send(body)
		if err := h.sess().runtime.Bus.Execute(bus.CancelSteer{}); err != nil {
			t.Fatal(err)
		}
		if !reopen {
			if r := h.send(body); r.Duplicate || r.Action != "steer" {
				t.Fatalf("while working = %+v, want it queued again", r)
			}
			h.duplicate(body)
		}
		finish()
		if reopen {
			h.restart()
			if r := h.send(body); r.Duplicate {
				t.Fatalf("after a restart = %+v, want it sent", r)
			}
			h.settle()
		}
		h.duplicate(body)
		if n := h.times("WITHDRAWN"); n != 1 {
			t.Fatalf("reopen=%v: %d in the transcript, want 1", reopen, n)
		}
	}
}

// A prompt that is not announced has no ID of its own to repeat.
func TestSendOnce_IgnoredForAPromptNobodyAnnounces(t *testing.T) {
	h := newOnceHarness(t)
	accepted := ""
	cmd := bus.SendPrompt{Text: "CUSTOM", MsgID: "c-custom", Once: true, AcceptedMsgID: &accepted, Custom: map[string]any{"annotation": "keep"}}
	for range 2 {
		if err := h.sess().runtime.Bus.Execute(cmd); err != nil {
			t.Fatal(err)
		}
		h.settle()
	}
	if h.times("CUSTOM") != 2 || accepted != "" {
		t.Fatal("a repeat was told apart by an ID its message does not carry")
	}
}

// Unlike onceHarness.send, keep non-202 responses for the admission races.
type reservationResponse struct {
	onceReply
	raw string
}

func reservationPOST(h *onceHarness, body map[string]any) reservationResponse {
	data, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+h.id+"/send", bytes.NewReader(data))
	req.SetPathValue("id", h.id)
	rec := httptest.NewRecorder()
	handleSend(h.mgr)(rec, req)
	r := reservationResponse{raw: rec.Body.String()}
	r.code = rec.Code
	_ = json.Unmarshal(rec.Body.Bytes(), &r.onceReply)
	return r
}

func TestSendOnce_BeforeQueueRejection(t *testing.T) {
	h := newOnceHarness(t)
	finish := h.work()
	defer finish()
	s := h.sess()
	for i := 0; ; i++ {
		if i == 64 {
			t.Fatal("could not fill the queue")
		}
		err := s.runtime.Bus.Execute(bus.SteerAgent{Text: "filler"})
		if errors.Is(err, bus.ErrSteerQueueFull) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	// Hold the real TrySteer lock before the full-queue rejection. The timeout also lets a fixed, serialized retry proceed.
	held, release := make(chan struct{}), make(chan struct{})
	go s.workGate(func() {
		close(held)
		select {
		case <-release:
		case <-time.After(3 * time.Second):
		}
	})
	awaitClosed(t, held, "steer admission gate")
	body := onceMsg("REJECTED-COPY", "c-full")
	first := make(chan reservationResponse, 1)
	go func() { first <- reservationPOST(h, body) }()
	pollUntil(t, 5*time.Second, "claim visible or first request finished", func() bool {
		taken, err := bus.QueryTyped[bus.MsgIDInUse, bool](s.runtime.Bus, bus.MsgIDInUse{MsgID: "c-full"})
		if err != nil {
			t.Fatal(err)
		}
		return taken || len(first) != 0
	})
	retry := reservationPOST(h, body)
	close(release)
	original := <-first
	s.runtime.Bus.Drain(time.Second)
	taken, err := bus.QueryTyped[bus.MsgIDInUse, bool](s.runtime.Bus, bus.MsgIDInUse{MsgID: "c-full"})
	if err != nil || taken || h.times("REJECTED-COPY") != 0 {
		t.Fatalf("expected no admission: taken=%v err=%v", taken, err)
	}
	if original.code != http.StatusServiceUnavailable || retry.code != http.StatusServiceUnavailable {
		t.Fatalf("full queue, neither copy accepted: first %d %s; retry %d %s; want two 503s", original.code, original.raw, retry.code, retry.raw)
	}
}

func TestSendOnce_AfterProviderFailure(t *testing.T) {
	h := newOnceHarness(t)
	s := h.sess()
	ag := s.runtime.Context().Agent
	answer, next, fail := make(chan struct{}), make(chan struct{}), make(chan struct{})
	proceed := sync.OnceFunc(func() { close(answer) })
	breakStream := sync.OnceFunc(func() { close(fail) })
	defer proceed()
	defer breakStream()
	provider := newMockProvider(
		func(ctx context.Context, _ core.Request) (<-chan core.AssistantEvent, error) {
			select {
			case <-answer:
				return simpleResponse("first answer"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
		func(ctx context.Context, _ core.Request) (<-chan core.AssistantEvent, error) {
			close(next)
			select {
			case <-fail:
				return nil, errors.New("provider down")
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
		simpleResponseHandler("recovered"),
	)
	if err := ag.Reconfigure(provider, ag.Model(), ag.ThinkingLevel(), ag.CompactAt()); err != nil {
		t.Fatal(err)
	}

	// Only the first steer crosses a turn boundary. No Stop or recall.
	delivered := onceMsg("CROSSED-BOUNDARY", "c-crossed")
	dropped := withFile(onceMsg("NOT-DRAINED", "c-dropped"))
	h.send(onceMsg("start", "c-start"))
	if r := h.send(delivered); r.Action != "steer" {
		t.Fatalf("first steer: %+v", r)
	}
	proceed()
	awaitClosed(t, next, "provider request after first steer")
	queued := h.send(dropped)
	if queued.Action != "steer" || len(queued.Attachments) != 1 {
		t.Fatalf("second steer: %+v", queued)
	}
	breakStream()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !s.runtime.WaitSettled(ctx) || sessState(s) != StateError {
		t.Fatalf("expected provider error, got %v", sessState(s))
	}
	s.runtime.Bus.Drain(2 * time.Second)
	if ag.QueueLen() != 0 || h.times("CROSSED-BOUNDARY") != 1 || h.times("NOT-DRAINED") != 0 {
		t.Fatal("expected an empty queue and only the first steer in history")
	}
	if _, ok := h.mgr.attachStore.Lookup(h.id, queued.Attachments[0].ID); ok {
		t.Fatal("discarded attachment was not released")
	}
	h.duplicate(delivered)
	if r := h.send(dropped); r.Duplicate || r.MsgID != "c-dropped" || len(r.Attachments) != 1 {
		t.Fatalf("steer discarded by provider error, no message or file left, retry = %+v; want a fresh admission", r)
	}
	h.settle()
	h.restart()
	h.duplicate(delivered)
	h.duplicate(dropped)
	if h.times("CROSSED-BOUNDARY") != 1 || h.times("NOT-DRAINED") != 1 {
		t.Fatal("expected exactly one of each steer after recovery")
	}
}

func TestSendOnce_ConcurrentAttachmentQuota(t *testing.T) {
	t.Setenv("MOA_ATTACHMENTS_DIR", filepath.Join(t.TempDir(), "files"))
	h := newOnceHarness(t)
	s := h.sess()
	// An image wider than the provider limit always uses the disk fallback.
	// Leave room for exactly one occurrence with a sparse quota fixture.
	data := makeLargeTestPNG(t, core.MaxImageDimension+1, 2, false)
	dir, err := ensureSessionAttachDir(h.id)
	if err != nil {
		t.Fatal(err)
	}
	prior := filepath.Join(dir, "prior.bin")
	if err := os.WriteFile(prior, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(prior, maxSessionDiskBytes-int64(len(data))); err != nil {
		t.Fatal(err)
	}
	body := onceMsg("ONE-WIDE-IMAGE", "c-wide")
	body["attachments"] = []Attachment{{Name: "wide.png", Mime: "image/png", Data: b64(data)}}
	replies := make(chan reservationResponse, 2)
	func() {
		s.attachMu.Lock()
		defer s.attachMu.Unlock()
		// Each idle send updates Updated after its early probe and before
		// taking attachMu. Neither can reach the bus until both have probed.
		for range 2 {
			s.mu.Lock()
			before := s.Updated
			s.mu.Unlock()
			go func() { replies <- reservationPOST(h, body) }()
			pollUntil(t, 3*time.Second, "idle send past early probe", func() bool {
				s.mu.Lock()
				defer s.mu.Unlock()
				return !s.Updated.Equal(before)
			})
		}
	}()
	a, b := <-replies, <-replies
	h.settle()
	if h.times("ONE-WIDE-IMAGE") != 1 || dirSize(dir) != maxSessionDiskBytes {
		t.Fatalf("expected one stored image and message: %s / %s", a.raw, b.raw)
	}
	if a.code != http.StatusAccepted || b.code != http.StatusAccepted || a.Duplicate == b.Duplicate {
		t.Fatalf("identical concurrent uploads: %d %s / %d %s; want two 202s, one duplicate", a.code, a.raw, b.code, b.raw)
	}
}

func TestSendOnce_KeepsMentions(t *testing.T) {
	h := newOnceHarness(t)
	target := "1234567890abcdefabcd2324"
	for _, id := range []string{"idle", "busy"} {
		body := withFile(onceMsg("MENTION-"+id, "c-"+id))
		body["session_mentions"] = []string{target}
		finish := h.settle
		if id == "busy" {
			finish = h.work()
		}
		h.send(body)
		h.duplicate(body)
		finish()
		h.restart()
		h.duplicate(body)
		history, err := h.mgr.historyMessages(h.id)
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		for _, msg := range history {
			if msg.MsgID == "c-"+id {
				b, _ := json.Marshal(msg.Custom)
				if !strings.Contains(string(b), target) {
					t.Errorf("%s: receipts=%s", id, b)
				}
				found++
			}
		}
		if found != 1 || h.times("MENTION-"+id) != 1 {
			t.Errorf("%s: %d found", id, found)
		}
	}
}

// Fail the first gate, before the launch goroutine enters runFn. Exercise both
// HTTP starts and the queue pump; the retry always comes through /send.
func TestSendOnce_GateBeforeTheFirstRun(t *testing.T) {
	for _, rail := range []string{"plain", "file", "pump"} {
		for _, mode := range []string{"ok", "stop", "error", "panic"} {
			t.Run(rail+"-"+mode, func(t *testing.T) {
				h := newOnceHarness(t)
				s := h.sess()
				rt := s.runtime
				sc := rt.Context()
				body := onceMsg("NOT-THERE", "c-gate")
				if rail == "file" {
					body = withFile(body)
				}
				entered, release := make(chan struct{}), make(chan struct{})
				ended := make(chan bus.RunEnded, 2)
				rt.Bus.Subscribe(func(e bus.RunEnded) { ended <- e })
				once := true
				sc.BeforeFirstRun = func(ctx context.Context) error {
					if !once {
						return nil
					}
					once = false
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(5 * time.Second):
						return context.DeadlineExceeded
					}
					switch mode {
					case "panic":
						panic("gate before runFn")
					case "error":
						return context.Canceled
					}
					return nil
				}
				if rail == "pump" {
					if err := rt.Bus.Execute(bus.SteerAgent{ID: "queued", MsgID: "c-gate", Once: true, Text: "NOT-THERE"}); err != nil {
						t.Fatal(err)
					}
				} else {
					h.send(body)
				}
				awaitClosed(t, entered, "first-run gate")
				h.duplicate(body)
				if mode == "stop" {
					if err := rt.Bus.Execute(bus.AbortRun{}); err != nil {
						t.Fatal(err)
					}
				} else {
					close(release)
				}
				select {
				case e := <-ended:
					t.Logf("ended err=%v", e.Err)
				case <-time.After(8 * time.Second):
					t.Fatal("not ended")
				}
				if !rt.WaitSettled(context.Background()) {
					t.Fatal("not settled")
				}
				rt.Bus.Drain(time.Second)
				n := h.times("NOT-THERE")
				taken, err := bus.QueryTyped[bus.MsgIDInUse, bool](rt.Bus, bus.MsgIDInUse{MsgID: "c-gate"})
				if err != nil {
					t.Fatal(err)
				}
				q := sc.Agent.QueueLen()
				inflight := sc.Agent.(interface{ HoldsMsgID(string) bool }).HoldsMsgID("c-gate")
				r := h.send(body)
				if !rt.WaitSettled(context.Background()) {
					t.Fatal("not settled")
				}
				t.Logf("after gate: history=%d queue=%d heldByAgent=%v claimed=%v retry=%+v", n, q, inflight, taken, r)
				if r.Duplicate != (n == 1) || h.times("NOT-THERE") != 1 {
					t.Errorf("retry lost or doubled a message: history after retry=%d", h.times("NOT-THERE"))
				}
			})
		}
	}
}
