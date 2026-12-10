package serve

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

// readCursorManager is a Manager over a session store the test owns, so a
// second Manager on the same base plays the restarted server.
func readCursorManager(t *testing.T, provider core.Provider, base string) *Manager {
	t.Helper()
	cfg := core.MoaConfig{DisableSandbox: true, AutoTitleModel: "off", SessionBriefModel: "off"}
	return startTestManager(t, context.Background(), ManagerConfig{
		ProviderFactory: func(core.Model) (core.Provider, error) { return provider, nil },
		DefaultModel:    core.Model{ID: "claude-haiku-4-5-20251001", Provider: "anthropic"},
		WorkspaceRoot:   t.TempDir(),
		MoaCfg:          cfg,
		ConfigLoader:    isolatedTestConfigLoader(t, cfg),
		SessionBaseDir:  base,
		SchedulePath:    filepath.Join(t.TempDir(), "schedules.json"),
	})
}

// exchange sends n prompts, waiting for each reply, and returns the branch.
func exchange(t *testing.T, mgr *Manager, id string, n int) []core.AgentMessage {
	t.Helper()
	for i := range n {
		if _, _, _, err := mgr.Send(id, "prompt", nil, "", ""); err != nil {
			t.Fatal(err)
		}
		pollUntil(t, 10*time.Second, "reply", func() bool {
			sess, _ := mgr.Get(id)
			return sess.info().State == StateIdle && len(sess.History()) >= 2*(i+1)
		})
	}
	messages, err := mgr.historyMessages(id)
	if err != nil {
		t.Fatal(err)
	}
	return messages
}

func assistantIDs(messages []core.AgentMessage) []string {
	var ids []string
	for _, m := range messages {
		if m.Role == "assistant" {
			ids = append(ids, m.MsgID)
		}
	}
	return ids
}

func readCursorOrFatal(t *testing.T, mgr *Manager, id string) string {
	t.Helper()
	cursor, err := mgr.ReadCursor(id)
	if err != nil {
		t.Fatal(err)
	}
	return cursor
}

func TestReadCursorNewSessionStartsWithNothingRead(t *testing.T) {
	mgr := newTestManager(t, context.Background(), newMockProvider())
	sess, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	exchange(t, mgr, sess.ID, 1)
	if got := readCursorOrFatal(t, mgr, sess.ID); got != "" {
		t.Fatalf("cursor = %q, want nothing read: the reply is news", got)
	}
}

func TestReadCursorSurvivesRestart(t *testing.T) {
	base := t.TempDir()
	first := readCursorManager(t, newMockProvider(), base)
	sess, err := first.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	replies := assistantIDs(exchange(t, first, sess.ID, 3))
	if got, err := first.AdvanceReadCursor(sess.ID, replies[1]); err != nil || got != replies[1] {
		t.Fatalf("advance = (%q, %v), want %q", got, err, replies[1])
	}
	first.Shutdown()

	second := readCursorManager(t, newMockProvider(), base)
	// Saved and not loaded: the sidecar answers.
	if got := readCursorOrFatal(t, second, sess.ID); got != replies[1] {
		t.Fatalf("saved cursor = %q, want %q", got, replies[1])
	}
	if _, err := second.ResumeSession(sess.ID); err != nil {
		t.Fatal(err)
	}
	if got := readCursorOrFatal(t, second, sess.ID); got != replies[1] {
		t.Fatalf("resumed cursor = %q, want %q (resume must not re-seed it)", got, replies[1])
	}
}

func TestReadCursorNeverMovesBack(t *testing.T) {
	mgr := newTestManager(t, context.Background(), newMockProvider())
	sess, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	replies := assistantIDs(exchange(t, mgr, sess.ID, 3))
	if _, err := mgr.AdvanceReadCursor(sess.ID, replies[2]); err != nil {
		t.Fatal(err)
	}
	got, err := mgr.AdvanceReadCursor(sess.ID, replies[0])
	if err != nil || got != replies[2] {
		t.Fatalf("stale advance = (%q, %v), want the newer cursor %q kept", got, err, replies[2])
	}
	if stored := readCursorOrFatal(t, mgr, sess.ID); stored != replies[2] {
		t.Fatalf("stored cursor = %q, want %q", stored, replies[2])
	}
	if _, err := mgr.AdvanceReadCursor(sess.ID, "not-a-message"); !errors.Is(err, ErrReadCursorNotOnBranch) {
		t.Fatalf("unknown message error = %v, want ErrReadCursorNotOnBranch", err)
	}
}

// Requests from several tabs arrive in any order; whatever the interleaving,
// the furthest one wins.
func TestReadCursorConcurrentAdvancesKeepTheFurthest(t *testing.T) {
	mgr := newTestManager(t, context.Background(), newMockProvider())
	sess, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	messages := exchange(t, mgr, sess.ID, 4)
	var wg sync.WaitGroup
	for round := range 5 {
		for i := range messages {
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				_, _ = mgr.AdvanceReadCursor(sess.ID, id)
			}(messages[(i+round)%len(messages)].MsgID)
		}
	}
	wg.Wait()
	if got, want := readCursorOrFatal(t, mgr, sess.ID), messages[len(messages)-1].MsgID; got != want {
		t.Fatalf("cursor = %q, want the tail %q", got, want)
	}
}

// A session written before cursors existed has no sidecar. Loading it must not
// turn its whole history into news.
func TestReadCursorMigratesSessionsWithoutOne(t *testing.T) {
	base := t.TempDir()
	first := readCursorManager(t, newMockProvider(), base)
	sess, err := first.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	messages := exchange(t, first, sess.ID, 3)
	first.Shutdown()
	store, err := session.FindSessionStoreReadOnly(base, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	sidecar := filepath.Join(store.Dir(), sess.ID+".read")
	if err := os.Remove(sidecar); err != nil {
		t.Fatalf("remove sidecar: %v", err)
	}
	tail := messages[len(messages)-1].MsgID

	second := readCursorManager(t, newMockProvider(), base)
	t.Cleanup(second.Shutdown)
	if got := readCursorOrFatal(t, second, sess.ID); got != tail {
		t.Fatalf("saved legacy cursor = %q, want its tail %q", got, tail)
	}
	if _, err := second.ResumeSession(sess.ID); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := session.LoadReadCursor(store.Dir(), sess.ID); err != nil || !ok || got != tail {
		t.Fatalf("seeded sidecar = (%q, %v, %v), want the tail %q", got, ok, err, tail)
	}
	// From here on, what it writes is news.
	after := exchange(t, second, sess.ID, 4)
	if got := readCursorOrFatal(t, second, sess.ID); got != tail {
		t.Fatalf("cursor = %q after new replies, want it still at %q", got, tail)
	}
	if after[len(after)-1].MsgID == tail {
		t.Fatal("the new exchange added nothing")
	}
}

func TestReadCursorSendReadsEverythingBefore(t *testing.T) {
	mgr := newTestManager(t, context.Background(), newMockProvider())
	sess, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	messages := exchange(t, mgr, sess.ID, 2)
	lastReply := messageIndex(messages, assistantIDs(messages)[1])
	if _, _, _, err := mgr.SendHuman(sess.ID, "next", nil, "", "", nil, false); err != nil {
		t.Fatal(err)
	}
	now, err := mgr.historyMessages(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := messageIndex(now, readCursorOrFatal(t, mgr, sess.ID)); got < lastReply {
		t.Fatalf("cursor at %d after sending, want at least the last reply (%d)", got, lastReply)
	}
}

func TestReadCursorDeletedWithSession(t *testing.T) {
	mgr := newTestManager(t, context.Background(), newMockProvider())
	sess, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	dir := sess.persister.storeDir()
	if _, ok, _ := session.LoadReadCursor(dir, sess.ID); !ok {
		t.Fatal("a new session has no cursor sidecar")
	}
	if err := mgr.Delete(sess.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := session.LoadReadCursor(dir, sess.ID); ok {
		t.Fatal("the cursor sidecar outlived its session")
	}
}

// The init snapshot carries the cursor and a move made anywhere reaches every
// socket of the session: desktop reads, the phone follows.
func TestReadCursorHTTPAndSocketSync(t *testing.T) {
	mgr := newTestManager(t, context.Background(), newMockProvider())
	srv := httptest.NewServer(NewServer(mgr))
	t.Cleanup(srv.Close)
	sess, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	replies := assistantIDs(exchange(t, mgr, sess.ID, 2))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, srv.URL+"/api/sessions/"+sess.ID+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "") //nolint:errcheck
	var init struct {
		Type string `json:"type"`
		Data struct {
			ReadThroughMsgID *string `json:"read_through_msg_id"`
		} `json:"data"`
	}
	if err := wsjson.Read(ctx, conn, &init); err != nil {
		t.Fatal(err)
	}
	if init.Type != "init" || init.Data.ReadThroughMsgID == nil || *init.Data.ReadThroughMsgID != "" {
		t.Fatalf("init = %+v, want read_through_msg_id \"\"", init)
	}

	resp := apiReq(t, srv, http.MethodPost, "/api/sessions/"+sess.ID+"/read-cursor", `{"msg_id":"`+replies[0]+`"}`)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), replies[0]) {
		t.Fatalf("POST read-cursor = %d %s", resp.StatusCode, body)
	}
	for {
		var evt struct {
			Type string         `json:"type"`
			Data ReadCursorData `json:"data"`
		}
		if err := wsjson.Read(ctx, conn, &evt); err != nil {
			t.Fatalf("no read_cursor event: %v", err)
		}
		if evt.Type == "read_cursor" {
			if evt.Data.MsgID != replies[0] {
				t.Fatalf("read_cursor = %q, want %q", evt.Data.MsgID, replies[0])
			}
			break
		}
	}

	resp = apiReq(t, srv, http.MethodPost, "/api/sessions/"+sess.ID+"/read-cursor", `{"msg_id":"elsewhere"}`)
	resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("off-branch cursor = %d, want 409", resp.StatusCode)
	}
	resp = apiReq(t, srv, http.MethodPost, "/api/sessions/"+sess.ID+"/read-cursor", `{}`)
	resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty cursor = %d, want 400", resp.StatusCode)
	}
	var decoded map[string]string
	resp = apiReq(t, srv, http.MethodPost, "/api/sessions/"+sess.ID+"/read-cursor", `{"msg_id":"`+replies[1]+`"}`)
	_ = json.NewDecoder(resp.Body).Decode(&decoded)
	resp.Body.Close() //nolint:errcheck
	if decoded["read_through_msg_id"] != replies[1] {
		t.Fatalf("advance answer = %v, want %q", decoded, replies[1])
	}
}

// Rewinding starts another conversation: its cursor is its tail, not a
// message of the abandoned branch.
func TestReadCursorBranchResetsToNewTail(t *testing.T) {
	mgr := newTestManager(t, context.Background(), newMockProvider())
	srv := httptest.NewServer(NewServer(mgr))
	t.Cleanup(srv.Close)
	sess, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	replies := assistantIDs(exchange(t, mgr, sess.ID, 3))
	if _, err := mgr.AdvanceReadCursor(sess.ID, replies[2]); err != nil {
		t.Fatal(err)
	}
	resp := apiReq(t, srv, http.MethodPost, "/api/sessions/"+sess.ID+"/branch", `{"entry_id":"`+replies[0]+`"}`)
	resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("branch = %d", resp.StatusCode)
	}
	if got := readCursorOrFatal(t, mgr, sess.ID); got != replies[0] {
		t.Fatalf("cursor after rewind = %q, want the new tail %q", got, replies[0])
	}
}
