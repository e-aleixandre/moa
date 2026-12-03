package serve

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/e-aleixandre/moa/pkg/bus"
)

type wireEvent struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
	Seq  uint64          `json:"seq"`
}

func dialSessionWS(t *testing.T, ctx context.Context, url string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{CompressionMode: websocket.CompressionNoContextTakeover})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	conn.SetReadLimit(16 << 20)
	var init wireEvent
	if err := wsjson.Read(ctx, conn, &init); err != nil || init.Type != "init" {
		t.Fatalf("init = %q, %v", init.Type, err)
	}
	return conn
}

// readUntil returns every event up to and including the first of type last.
func readUntil(t *testing.T, ctx context.Context, conn *websocket.Conn, last string) []wireEvent {
	t.Helper()
	var out []wireEvent
	for {
		var evt wireEvent
		if err := wsjson.Read(ctx, conn, &evt); err != nil {
			t.Fatalf("read after %d events: %v", len(out), err)
		}
		out = append(out, evt)
		if evt.Type == last {
			return out
		}
	}
}

func eventText(t *testing.T, evt wireEvent, field string) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(evt.Data, &m); err != nil {
		t.Fatal(err)
	}
	s, _ := m[field].(string)
	return s
}

// A burst of deltas leaves in fewer frames, with the same text, in order, and
// without holding the first delta back.
func TestWebSocketCoalescesDeltaBursts(t *testing.T) {
	srv, mgr, cancel := newTestServer(t)
	defer cancel()
	sess, err := mgr.CreateSession(CreateOpts{Title: "coalesce"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, wsCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer wsCancel()
	conn := dialSessionWS(t, ctx, srv.URL+"/api/sessions/"+sess.ID+"/ws")

	b := sess.runtime.Bus
	var before, after strings.Builder
	for i := range 50 {
		d := strings.Repeat(string(rune('a'+i%26)), 3)
		before.WriteString(d)
		b.Publish(bus.TextDelta{Delta: d})
	}
	b.Publish(bus.ToolCallStreaming{ToolCallID: "c1", ToolName: "bash"})
	for i := range 50 {
		d := strings.Repeat(string(rune('A'+i%26)), 3)
		after.WriteString(d)
		b.Publish(bus.TextDelta{Delta: d})
	}
	b.Publish(bus.RunEnded{})
	events := readUntil(t, ctx, conn, "run_end")

	var got strings.Builder
	frames, toolAt := 0, -1
	var lastSeq uint64
	for i, evt := range events {
		if evt.Seq <= lastSeq {
			t.Fatalf("event %d (%s) seq %d after %d", i, evt.Type, evt.Seq, lastSeq)
		}
		lastSeq = evt.Seq
		switch evt.Type {
		case "text_delta":
			if frames == 0 && eventText(t, evt, "delta") != "aaa" {
				t.Fatalf("first frame = %q, want the first delta alone", eventText(t, evt, "delta"))
			}
			frames++
			got.WriteString(eventText(t, evt, "delta"))
		case "tool_call_start":
			toolAt = got.Len()
			// The frame flushed before it covers up to the delta just
			// before the tool call.
			if prev := events[i-1]; prev.Type != "text_delta" || prev.Seq != evt.Seq-1 {
				t.Fatalf("frame before tool_call_start = %s seq %d, want text_delta seq %d", prev.Type, prev.Seq, evt.Seq-1)
			}
		}
	}
	if got.String() != before.String()+after.String() || toolAt != before.Len() {
		t.Fatalf("text = %q (tool call at %d), want %q then the tool call then %q", got.String(), toolAt, before.String(), after.String())
	}
	if frames >= 100 {
		t.Fatalf("100 deltas published in a burst left as %d frames, want them coalesced", frames)
	}
}

func TestMergeWsDeltaKeepsStreamsApart(t *testing.T) {
	held := Event{Type: "tool_call_delta", Seq: 1, Data: ToolCallDeltaData{ToolCallID: "a", Args: map[string]any{"x": "1"}}}
	if mergeWsDelta(&held, Event{Type: "tool_call_delta", Seq: 2, Data: ToolCallDeltaData{ToolCallID: "b"}}) {
		t.Fatal("merged tool_call_delta of different calls")
	}
	if !mergeWsDelta(&held, Event{Type: "tool_call_delta", Seq: 3, Data: ToolCallDeltaData{ToolCallID: "a", Args: map[string]any{"x": "12"}}}) ||
		held.Seq != 3 || held.Data.(ToolCallDeltaData).Args["x"] != "12" {
		t.Fatalf("tool_call_delta merge = %+v, want the newest args with its seq", held)
	}
	upd := Event{Type: "tool_update", Seq: 1, Data: ToolUpdateData{ToolCallID: "a", Delta: "x"}}
	if mergeWsDelta(&upd, Event{Type: "tool_update", Seq: 2, Data: ToolUpdateData{ToolCallID: "b", Delta: "y"}}) {
		t.Fatal("merged tool_update of different calls")
	}
	text := Event{Type: "text_delta", Seq: 1, Data: DeltaData{Delta: "x"}}
	if mergeWsDelta(&text, Event{Type: "thinking_delta", Seq: 2, Data: DeltaData{Delta: "y"}}) {
		t.Fatal("merged text into thinking")
	}
}

func publishStreamedReply(b bus.EventBus, deltas ...string) string {
	b.Publish(bus.MessageStarted{})
	for _, d := range deltas {
		b.Publish(bus.TextDelta{Delta: d})
	}
	full := strings.Join(deltas, "")
	b.Publish(bus.MessageEnded{FullText: full})
	b.Publish(bus.RunEnded{FinalText: full})
	return full
}

// A client that announces stream=2 is not sent text it already streamed; any
// other client receives exactly what it did before.
func TestWebSocketStreamV2OmitsAlreadyStreamedText(t *testing.T) {
	srv, mgr, cancel := newTestServer(t)
	defer cancel()
	sess, err := mgr.CreateSession(CreateOpts{Title: "stream-v2"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, wsCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer wsCancel()
	url := srv.URL + "/api/sessions/" + sess.ID + "/ws"
	legacy := dialSessionWS(t, ctx, url)
	v2 := dialSessionWS(t, ctx, url+"?stream=2")

	full := publishStreamedReply(sess.runtime.Bus, "Hello", ", ", "world")
	// Text that never streamed (a reply without deltas) must still travel.
	sess.runtime.Bus.Publish(bus.MessageStarted{})
	sess.runtime.Bus.Publish(bus.MessageEnded{FullText: "not streamed"})
	sess.runtime.Bus.Publish(bus.RunEnded{FinalText: "not streamed"})

	ends := func(conn *websocket.Conn) []string {
		var texts []string
		for range 2 {
			for _, evt := range readUntil(t, ctx, conn, "run_end") {
				if evt.Type == "message_end" || evt.Type == "run_end" {
					texts = append(texts, evt.Type+":"+eventText(t, evt, "text"))
				}
			}
		}
		return texts
	}
	if got, want := strings.Join(ends(legacy), "|"), "message_end:"+full+"|run_end:"+full+"|message_end:not streamed|run_end:not streamed"; got != want {
		t.Fatalf("legacy client got %q, want %q", got, want)
	}
	if got, want := strings.Join(ends(v2), "|"), "message_end:|run_end:|message_end:not streamed|run_end:"; got != want {
		t.Fatalf("stream=2 client got %q, want %q", got, want)
	}
}

// A delta dropped under backpressure never reached the client, so the
// message_end must carry the text that repairs it.
func TestWsReactorKeepsMessageTextAfterDroppedDelta(t *testing.T) {
	b := bus.NewLocalBus()
	defer b.Close()
	r := newWsReactor(b, context.Background(), "", nil)
	defer r.cleanup()

	b.Publish(bus.MessageStarted{})
	var full strings.Builder
	for range wsReactorBuffer + 10 {
		full.WriteString("x")
		b.Publish(bus.TextDelta{Delta: "x"})
	}
	b.Drain(5 * time.Second)
	for len(r.Events()) > 0 {
		<-r.Events()
	}
	b.Publish(bus.MessageEnded{FullText: full.String()})
	b.Drain(5 * time.Second)
	evt := <-r.Events()
	if evt.Type != "message_end" || evt.textStreamed {
		t.Fatalf("event %s textStreamed=%v, want message_end with its text kept", evt.Type, evt.textStreamed)
	}
	if v2 := streamV2Event(evt); v2.Data.(MessageEndData).Text != full.String() {
		t.Fatal("stream=2 dropped the text that repairs a lost delta")
	}
}

// Every socket watching a session gets the edit's start line, but the file is
// read once per event, not once per socket.
func TestWebSocketEditStartLineReadOncePerEvent(t *testing.T) {
	var reads atomic.Int32
	orig := editStartLineForFile
	editStartLineForFile = func(path, oldText string) int {
		reads.Add(1)
		return orig(path, oldText)
	}
	defer func() { editStartLineForFile = orig }()

	srv, mgr, cancel := newTestServer(t)
	defer cancel()
	sess, err := mgr.CreateSession(CreateOpts{Title: "edit-start"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "f.txt")
	if err := os.WriteFile(path, []byte("one\ntwo\nthree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, wsCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer wsCancel()
	url := srv.URL + "/api/sessions/" + sess.ID + "/ws"
	conns := []*websocket.Conn{dialSessionWS(t, ctx, url), dialSessionWS(t, ctx, url), dialSessionWS(t, ctx, url)}

	sess.runtime.Bus.Publish(bus.ToolExecStarted{ToolCallID: "e1", ToolName: "edit",
		Args: map[string]any{"path": path, "oldText": "three", "newText": "3"}})
	for i, conn := range conns {
		evts := readUntil(t, ctx, conn, "tool_start")
		var d ToolStartData
		if err := json.Unmarshal(evts[len(evts)-1].Data, &d); err != nil {
			t.Fatal(err)
		}
		if d.StartLine != 3 {
			t.Fatalf("socket %d start_line = %d, want 3", i, d.StartLine)
		}
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("file read %d times for one edit watched by %d sockets, want 1", got, len(conns))
	}
}
