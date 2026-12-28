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

func TestSendOnce_TakenOutByTheUser(t *testing.T) {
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

	finish := h.work()
	withdrawn := onceMsg("WITHDRAWN", "c-withdrawn")
	h.send(withdrawn)
	if err := h.sess().runtime.Bus.Execute(bus.CancelSteer{}); err != nil {
		t.Fatal(err)
	}
	h.duplicate(withdrawn)
	finish()
	h.duplicate(withdrawn)
	if h.times("REWOUND")+h.times("WITHDRAWN") != 0 {
		t.Fatal("a late retry brought back what the user took out")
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
