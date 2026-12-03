package serve

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

// requestMarshals counts MarshalJSON calls made while serving a conversation
// read. The session's own persistence also marshals tool arguments, so a call
// only counts when a read entry point is on its stack.
var requestMarshals atomic.Int64

type countedArg struct{}

func (countedArg) MarshalJSON() ([]byte, error) {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		if strings.Contains(frame.Function, "handleConversationMessages") || strings.Contains(frame.Function, ".readSession") {
			requestMarshals.Add(1)
			break
		}
		if !more {
			break
		}
	}
	// Failing keeps the value in the live transcript: the tree's deep copy
	// falls back to a shallow one instead of turning it into plain JSON.
	return nil, errors.New("not serializable")
}

// windowTranscript appends a long live transcript whose oldest assistant turn
// holds a tool call with a countedArg argument, far outside the newest window.
func windowTranscript(t *testing.T, turns int) (*Manager, *ManagedSession) {
	t.Helper()
	mgr := newTestManager(t, context.Background(), newMockProvider())
	sess, err := mgr.CreateSession(CreateOpts{Title: "window"})
	if err != nil {
		t.Fatal(err)
	}
	appendConversationTestMessage(sess, "old-call", "assistant", "", nil,
		core.ToolCallContent("old", "custom_tool", map[string]any{"arg": countedArg{}}))
	appendConversationToolResult(sess, "old-result", "old", "custom_tool", "old output", false, nil)
	for i := 0; i < turns; i++ {
		appendConversationTestMessage(sess, fmt.Sprintf("u%d", i), "user", fmt.Sprintf("question %d", i), nil)
		appendConversationTestMessage(sess, fmt.Sprintf("a%d", i), "assistant", fmt.Sprintf("answer %d", i), nil)
	}
	return mgr, sess
}

// A page projects only its own window: tool arguments of older messages are
// never serialized.
func TestConversationMessagesDoesNotProjectOutsideTheWindow(t *testing.T) {
	mgr, sess := windowTranscript(t, 100)
	req := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sess.ID+"/messages?limit=50", nil)
	req.Host = "localhost"
	rec := httptest.NewRecorder()
	requestMarshals.Store(0)
	NewServer(mgr).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("messages = %d: %s", rec.Code, rec.Body.String())
	}
	if n := requestMarshals.Load(); n != 0 {
		t.Fatalf("tool arguments outside the 50-item window were serialized %d time(s)", n)
	}
}

// The owners' read tool projects only the messages it prints.
func TestReadSessionDoesNotProjectOutsideTheWindow(t *testing.T) {
	mgr, sess := windowTranscript(t, 100)
	requestMarshals.Store(0)
	result := mgr.readSession(sess.ID, sessionReadOptions{limit: 10, tools: true})
	if result.IsError {
		t.Fatalf("read = %#v", result)
	}
	if n := requestMarshals.Load(); n != 0 {
		t.Fatalf("tool arguments outside the read window were serialized %d time(s)", n)
	}
}
