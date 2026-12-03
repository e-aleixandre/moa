package serve

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
)

// rawWSFrame is one server→client frame as seen on the wire.
type rawWSFrame struct {
	opcode  byte
	payload []byte
	at      time.Time
}

// dialRawWS opens a session socket without permessage-deflate and hands every
// frame to the returned channel. Unlike a library client it does NOT answer
// pings by itself: the test decides when (and whether) a pong goes back, which
// is how a slow mobile link that delays the pong is simulated faithfully.
func dialRawWS(t *testing.T, srv *httptest.Server, path string) (net.Conn, <-chan rawWSFrame) {
	t.Helper()
	host := strings.TrimPrefix(srv.URL, "http://")
	conn, err := net.Dial("tcp", host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", path, host); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("handshake status = %d", resp.StatusCode)
	}
	frames := make(chan rawWSFrame, 64)
	go func() {
		defer close(frames)
		for {
			var h [2]byte
			if _, err := io.ReadFull(br, h[:]); err != nil {
				return
			}
			n := uint64(h[1] & 0x7f)
			switch n {
			case 126:
				var b [2]byte
				if _, err := io.ReadFull(br, b[:]); err != nil {
					return
				}
				n = uint64(binary.BigEndian.Uint16(b[:]))
			case 127:
				var b [8]byte
				if _, err := io.ReadFull(br, b[:]); err != nil {
					return
				}
				n = binary.BigEndian.Uint64(b[:])
			}
			payload := make([]byte, n)
			if _, err := io.ReadFull(br, payload); err != nil {
				return
			}
			frames <- rawWSFrame{opcode: h[0] & 0x0f, payload: payload, at: time.Now()}
		}
	}()
	return conn, frames
}

// writeRawPong sends a masked client pong (zero mask key: payload unchanged).
func writeRawPong(conn net.Conn, payload []byte) error {
	frame := append([]byte{0x8a, 0x80 | byte(len(payload)), 0, 0, 0, 0}, payload...)
	_, err := conn.Write(frame)
	return err
}

func nextRawFrame(t *testing.T, frames <-chan rawWSFrame, opcode byte, what string) rawWSFrame {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case f, ok := <-frames:
			if !ok {
				t.Fatalf("socket closed waiting for %s", what)
			}
			if f.opcode == opcode {
				return f
			}
		case <-timeout:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// An event published while the server waits for a pong must not wait for the
// pong: on a slow mobile link the pong can take seconds, and the streamed
// reply froze for exactly that long.
func TestWebSocketEventNotHeldBehindSlowPong(t *testing.T) {
	interval, timeout := wsPingInterval, wsPongTimeout
	wsPingInterval, wsPongTimeout = 150*time.Millisecond, 5*time.Second
	defer func() { wsPingInterval, wsPongTimeout = interval, timeout }()

	srv, mgr, cancel := newTestServer(t)
	defer cancel()
	sess, err := mgr.CreateSession(CreateOpts{Title: "slow-pong"})
	if err != nil {
		t.Fatal(err)
	}
	conn, frames := dialRawWS(t, srv, "/api/sessions/"+sess.ID+"/ws")
	nextRawFrame(t, frames, 0x1, "init")

	ping := nextRawFrame(t, frames, 0x9, "ping")
	const pongDelay = 1500 * time.Millisecond
	published := time.Now()
	sess.runtime.Bus.Publish(bus.ContextUpdated{Percent: 42})
	time.AfterFunc(pongDelay, func() { _ = writeRawPong(conn, ping.payload) })

	for {
		f := nextRawFrame(t, frames, 0x1, "context_update")
		var evt Event
		if err := json.Unmarshal(f.payload, &evt); err != nil {
			t.Fatal(err)
		}
		if evt.Type != "context_update" {
			continue
		}
		if lag := f.at.Sub(published); lag > 500*time.Millisecond {
			t.Fatalf("event delivered %v after publish, held behind a pong delayed %v", lag, pongDelay)
		}
		return
	}
}

// The keepalive goroutine must end with the handler, whichever side closes.
func TestWebSocketKeepaliveGoroutineEndsWithHandler(t *testing.T) {
	interval := wsPingInterval
	wsPingInterval = 20 * time.Millisecond
	defer func() { wsPingInterval = interval }()

	srv, mgr, cancel := newTestServer(t)
	defer cancel()
	sess, err := mgr.CreateSession(CreateOpts{Title: "keepalive-leak"})
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		conn, frames := dialRawWS(t, srv, "/api/sessions/"+sess.ID+"/ws")
		nextRawFrame(t, frames, 0x1, "init")
		nextRawFrame(t, frames, 0x9, "ping") // keepalive running, pong never sent
		_ = conn.Close()
	}
	pollUntil(t, 5*time.Second, "handlers released", func() bool { return sess.wsConns.Load() == 0 })
	pollUntil(t, 5*time.Second, "keepalive goroutines gone", func() bool {
		buf := make([]byte, 1<<20)
		return !strings.Contains(string(buf[:runtime.Stack(buf, true)]), "serve.wsKeepalive")
	})
}
