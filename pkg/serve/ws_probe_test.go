package serve

import (
	"context"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// A client back from a short trip to the background asks an idle session
// socket whether it still carries traffic; only an answer proves it is not
// half-open, so the client can keep it instead of reopening it.
func TestSessionWebSocketAnswersProbe(t *testing.T) {
	srv, mgr, cancel := newTestServer(t)
	defer cancel()
	sess, err := mgr.CreateSession(CreateOpts{Title: "probe"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	conn, _, err := websocket.Dial(ctx, srv.URL+"/api/sessions/"+sess.ID+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow() //nolint:errcheck
	var init Event
	if err := wsjson.Read(ctx, conn, &init); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"probe"}`)); err != nil {
			t.Fatal(err)
		}
		readCtx, readStop := context.WithTimeout(ctx, 3*time.Second)
		var got map[string]any
		err := wsjson.Read(readCtx, conn, &got)
		readStop()
		if err != nil {
			t.Fatalf("probe %d: no answer: %v", i, err)
		}
		if got["type"] != "probe_ack" {
			t.Fatalf("probe %d: got %v, want probe_ack", i, got)
		}
	}
}
