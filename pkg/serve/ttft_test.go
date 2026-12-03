package serve

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type ttftLogBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *ttftLogBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *ttftLogBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func captureTTFTLogs(t *testing.T) *ttftLogBuf {
	t.Helper()
	buf := &ttftLogBuf{}
	orig := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(orig) })
	return buf
}

func waitTTFTLine(t *testing.T, buf *ttftLogBuf, sessionID string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, line := range strings.Split(buf.String(), "\n") {
			if strings.Contains(line, "msg=ttft") && strings.Contains(line, "session="+sessionID) {
				return line
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no ttft line for %s in logs:\n%s", sessionID, buf.String())
	return ""
}

// One human send logs exactly one ttft line with every stage measured, and
// never the message text.
func TestTTFTLoggedOncePerHumanSend(t *testing.T) {
	logs := captureTTFTLogs(t)
	mgr := newTestManager(t, context.Background(), newMockProvider(simpleResponseHandler("reply-secret-text")))
	sess, err := mgr.CreateSession(CreateOpts{Title: "ttft"})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(NewServer(mgr, WithAuthToken("owner", false)))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, server.URL+"/api/sessions/"+sess.ID+"/ws", &websocket.DialOptions{HTTPHeader: http.Header{"Cookie": []string{authCookieName + "=owner"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "") //nolint:errcheck
	var init Event
	if err := wsjson.Read(ctx, conn, &init); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := mgr.SendHuman(sess.ID, "prompt-secret-text", nil, "", "", nil, false); err != nil {
		t.Fatal(err)
	}
	for {
		var evt Event
		if err := wsjson.Read(ctx, conn, &evt); err != nil {
			t.Fatal(err)
		}
		if evt.Type == "text_delta" {
			break
		}
	}
	line := waitTTFTLine(t, logs, sess.ID)
	for _, field := range []string{"model=", "queue_ms=", "provider_ms=", "ws_write_ms=", "total_ms="} {
		if !strings.Contains(line, field) {
			t.Errorf("ttft line lacks %s: %s", field, line)
		}
	}
	if regexp.MustCompile(`_ms=-1`).MatchString(line) {
		t.Errorf("a stage was not measured: %s", line)
	}
	time.Sleep(100 * time.Millisecond)
	if n := strings.Count(logs.String(), "msg=ttft"); n != 1 {
		t.Errorf("ttft lines = %d, want 1:\n%s", n, logs.String())
	}
	if strings.Contains(logs.String(), "secret-text") {
		t.Errorf("log leaked message content:\n%s", logs.String())
	}
}

// With nobody connected the run still closes its measurement, flagging the
// missing stage instead of leaving it armed.
func TestTTFTWithoutClientClosesAtRunEnd(t *testing.T) {
	logs := captureTTFTLogs(t)
	mgr := newTestManager(t, context.Background(), newMockProvider(simpleResponseHandler("hi")))
	sess, err := mgr.CreateSession(CreateOpts{Title: "ttft"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := mgr.SendHuman(sess.ID, "hello", nil, "", "", nil, false); err != nil {
		t.Fatal(err)
	}
	line := waitTTFTLine(t, logs, sess.ID)
	if !strings.Contains(line, "ws_write_ms=-1") {
		t.Errorf("want ws_write_ms=-1 without a client: %s", line)
	}
}
