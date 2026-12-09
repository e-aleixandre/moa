package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

// converseProvider plays several owners: "CONVERSE <owner>|<text>" from the
// user makes a converse call; with ping on, a message from another owner is
// answered with another converse call to it, so two owners talk on their own.
type converseProvider struct {
	ping atomic.Bool
	n    atomic.Int32
	mu   sync.Mutex
	got  []string
}

var wroteToYou = regexp.MustCompile(`The owner "([^"]+)" wrote to you`)

func (p *converseProvider) Stream(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
	if isTestAutoTitleRequest(req) {
		return simpleResponse("title"), nil
	}
	role, text := lastText(req)
	id := fmt.Sprintf("cv-%d", p.n.Add(1))
	if role == "user" {
		if i := strings.Index(text, "CONVERSE "); i >= 0 {
			to, body, _ := strings.Cut(strings.TrimSpace(text[i+len("CONVERSE "):]), "|")
			args := map[string]any{"to": to, "text": body}
			if rest, ok := strings.CutPrefix(to, "FINAL "); ok {
				args["to"], args["final"] = rest, true
			}
			return toolCallHandlerFor(id, converseToolName, args)(ctx, req)
		}
		if m := wroteToYou.FindStringSubmatch(text); m != nil {
			p.mu.Lock()
			p.got = append(p.got, text)
			p.mu.Unlock()
			if p.ping.Load() {
				return toolCallHandlerFor(id, converseToolName, map[string]any{"to": m[1], "text": "ping"})(ctx, req)
			}
		}
	}
	return simpleResponse("ok"), nil
}

func ownerSays(t *testing.T, mgr *Manager, own OwnerInfo, text string) {
	t.Helper()
	sess, ok := mgr.Get(own.SessionID)
	if !ok {
		t.Fatalf("owner %s not loaded", own.Name)
	}
	pollUntil(t, 10*time.Second, own.Name+" idle", func() bool { return sessState(sess) == StateIdle })
	if _, _, _, err := mgr.Send(own.SessionID, text, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 10*time.Second, own.Name+" idle again", func() bool { return sessState(sess) == StateIdle })
}

func converseThreads(t *testing.T, base string, own OwnerInfo) []ownerThreadView {
	t.Helper()
	var out struct {
		Threads []ownerThreadView `json:"threads"`
	}
	if err := json.Unmarshal(ownerAPI(t, base, "GET", "/api/owners/"+own.ID+"/conversations", "", http.StatusOK), &out); err != nil {
		t.Fatal(err)
	}
	return out.Threads
}

func converseDetail(t *testing.T, base string, own, other OwnerInfo) ownerThreadDetail {
	t.Helper()
	var out ownerThreadDetail
	if err := json.Unmarshal(ownerAPI(t, base, "GET", "/api/owners/"+own.ID+"/conversations/"+other.ID, "", http.StatusOK), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func ownerMessagesIn(sess *ManagedSession) []core.AgentMessage {
	var out []core.AgentMessage
	for _, m := range sess.History() {
		if m.Custom["kind"] == string(tasks.NoticeOwnerMessage) {
			out = append(out, m)
		}
	}
	return out
}

// An owner with "Can write to" writes to another; the message reaches the
// other owner's conversation as a message from that owner (not the user),
// and both owners' threads list and read it.
func TestConverseDeliversToTheOtherOwner(t *testing.T) {
	prov := &converseProvider{}
	srv, mgr := newNoticeTestServer(t, prov)
	moa, err := mgr.CreateOwner(CreateOwnerOpts{Root: t.TempDir(), Name: "moa"})
	if err != nil {
		t.Fatal(err)
	}
	infra, err := mgr.CreateOwner(CreateOwnerOpts{Root: t.TempDir(), Name: "Infra"})
	if err != nil {
		t.Fatal(err)
	}
	base := srv.URL
	if got := converseDetail(t, base, moa, infra); got.Thread != nil || len(got.Messages) != 0 {
		t.Fatalf("thread before any message: %+v", got)
	}

	// Without the permission nothing is written.
	ownerSays(t, mgr, moa, "CONVERSE Infra|How much memory has the API?")
	if list := converseThreads(t, base, moa); len(list) != 0 {
		t.Fatalf("written without permission: %+v", list)
	}

	moa = setCanSend(t, base, moa, infra.ID)
	ownerSays(t, mgr, moa, "CONVERSE Infra|How much memory has the API?")
	infraSess, _ := mgr.Get(infra.SessionID)
	pollUntil(t, 10*time.Second, "message in Infra's conversation", func() bool { return len(ownerMessagesIn(infraSess)) == 1 })
	got := ownerMessagesIn(infraSess)[0]
	if got.Custom["source"] != "event" || got.Custom["owner_id"] != moa.ID || got.Custom["owner_name"] != "moa" || got.Custom["thread_id"] == nil {
		t.Fatalf("delivered custom = %+v", got.Custom)
	}
	if text := got.Content[0].Text; !strings.Contains(text, "How much memory has the API?") || !strings.Contains(text, "Not the user") {
		t.Fatalf("delivered text = %q", text)
	}
	projected := projectWSMessageCustom(got.Custom)
	if projected["kind"] != "owner_message" || projected["owner_id"] != moa.ID || projected["thread_id"] == nil {
		t.Fatalf("projection drops the owner: %+v", projected)
	}

	// Infra has no permission of its own, but may answer whoever wrote to it.
	ownerSays(t, mgr, infra, "CONVERSE moa|2 GB.")
	moaSess, _ := mgr.Get(moa.SessionID)
	pollUntil(t, 10*time.Second, "answer in moa's conversation", func() bool { return len(ownerMessagesIn(moaSess)) == 1 })

	for _, viewer := range []OwnerInfo{moa, infra} {
		list := converseThreads(t, base, viewer)
		if len(list) != 1 || list[0].Last == nil || list[0].Last.Body != "2 GB." || list[0].Burst != 2 || !list[0].Live {
			t.Fatalf("threads of %s = %+v", viewer.Name, list)
		}
	}
	if list := converseThreads(t, base, moa); list[0].OtherID != infra.ID || list[0].OtherName != "Infra" {
		t.Fatalf("other owner = %+v", list[0])
	}
	d := converseDetail(t, base, infra, moa)
	if d.Thread == nil || len(d.Messages) != 2 || d.Messages[0].FromOwnerID != moa.ID || d.Messages[1].FromOwnerID != infra.ID {
		t.Fatalf("detail = %+v", d)
	}
}

// A closing message wakes the recipient (its turn runs and it reads the
// closing instructions) without taking a turn from the thread.
func TestConverseFinalWakesRecipientWithoutTurn(t *testing.T) {
	prov := &converseProvider{}
	srv, mgr := newNoticeTestServer(t, prov)
	moa, err := mgr.CreateOwner(CreateOwnerOpts{Root: t.TempDir(), Name: "moa"})
	if err != nil {
		t.Fatal(err)
	}
	infra, err := mgr.CreateOwner(CreateOwnerOpts{Root: t.TempDir(), Name: "Infra"})
	if err != nil {
		t.Fatal(err)
	}
	moa = setCanSend(t, srv.URL, moa, infra.ID)
	ownerSays(t, mgr, moa, "CONVERSE FINAL Infra|Here is the answer: 2 GB.")
	infraSess, _ := mgr.Get(infra.SessionID)
	pollUntil(t, 10*time.Second, "closing message in Infra's conversation", func() bool { return len(ownerMessagesIn(infraSess)) == 1 })
	pollUntil(t, 10*time.Second, "Infra woke on it", func() bool {
		prov.mu.Lock()
		defer prov.mu.Unlock()
		return len(prov.got) == 1
	})
	if !strings.Contains(prov.got[0], "closing message") || !strings.Contains(prov.got[0], "Do not send a closing or courtesy reply") {
		t.Fatalf("delivered text = %q", prov.got[0])
	}
	if list := converseThreads(t, srv.URL, moa); len(list) != 1 || list[0].Burst != 0 {
		t.Fatalf("closing message took a turn: %+v", list)
	}
}

// Two owners that answer each other on their own stop at the twelfth turn:
// exactly twelve messages are delivered, the next is kept, and Let them
// continue delivers it on a fresh burst. The user writing to an owner gives
// its open threads a fresh burst too.
func TestConverseLoopPausesAtTwelveTurns(t *testing.T) {
	prov := &converseProvider{}
	srv, mgr := newNoticeTestServer(t, prov)
	moa, _ := mgr.CreateOwner(CreateOwnerOpts{Root: t.TempDir(), Name: "moa"})
	infra, _ := mgr.CreateOwner(CreateOwnerOpts{Root: t.TempDir(), Name: "Infra"})
	base := srv.URL
	moa = setCanSend(t, base, moa, infra.ID)
	prov.ping.Store(true)
	ownerSays(t, mgr, moa, "CONVERSE Infra|ping")

	var th ownerThreadView
	pollUntil(t, 60*time.Second, "the thread to pause with one message held", func() bool {
		list := converseThreads(t, base, moa)
		if len(list) == 1 {
			th = list[0]
		}
		return th.State == tasks.ThreadPausedLimit && th.Held == 1
	})
	time.Sleep(300 * time.Millisecond)
	d := converseDetail(t, base, moa, infra)
	delivered := 0
	for _, m := range d.Messages {
		if !m.Held {
			delivered++
		}
	}
	if len(d.Messages) != tasks.OwnerTurnLimit+1 || delivered != tasks.OwnerTurnLimit || d.Thread.Burst != tasks.OwnerTurnLimit || d.Thread.Live {
		t.Fatalf("after the limit: %d messages, %d delivered, thread %+v", len(d.Messages), delivered, d.Thread)
	}
	moaSess, _ := mgr.Get(moa.SessionID)
	infraSess, _ := mgr.Get(infra.SessionID)
	if n := len(ownerMessagesIn(moaSess)) + len(ownerMessagesIn(infraSess)); n != tasks.OwnerTurnLimit {
		t.Fatalf("%d messages reached the owners, want %d", n, tasks.OwnerTurnLimit)
	}

	prov.ping.Store(false)
	var view ownerThreadView
	if err := json.Unmarshal(ownerAPI(t, base, "POST", fmt.Sprintf("/api/owner-conversations/%d/continue", th.ID), "", http.StatusOK), &view); err != nil {
		t.Fatal(err)
	}
	if view.State != tasks.ThreadOpen || view.Burst != 1 || view.Held != 0 {
		t.Fatalf("after Let them continue: %+v", view)
	}
	pollUntil(t, 10*time.Second, "the held message delivered", func() bool {
		return len(ownerMessagesIn(moaSess))+len(ownerMessagesIn(infraSess)) == tasks.OwnerTurnLimit+1
	})

	pollUntil(t, 10*time.Second, "moa idle", func() bool { return sessState(moaSess) == StateIdle })
	if _, _, _, err := mgr.SendHuman(moa.SessionID, "thanks, that is all", nil, "", "", nil, false); err != nil {
		t.Fatal(err)
	}
	if list := converseThreads(t, base, moa); list[0].Burst != 0 {
		t.Fatalf("the user's message did not reset the burst: %+v", list[0])
	}

	if err := json.Unmarshal(ownerAPI(t, base, "POST", fmt.Sprintf("/api/owner-conversations/%d/stop", th.ID), "", http.StatusOK), &view); err != nil {
		t.Fatal(err)
	}
	if view.State != tasks.ThreadStopped {
		t.Fatalf("after Stop: %+v", view)
	}
	ownerSays(t, mgr, moa, "CONVERSE Infra|one more")
	if d := converseDetail(t, base, moa, infra); !d.Messages[len(d.Messages)-1].Held {
		t.Fatalf("a stopped thread delivered: %+v", d.Messages[len(d.Messages)-1])
	}
	ownerAPI(t, base, "POST", "/api/owner-conversations/999/stop", "", http.StatusNotFound)
	ownerAPI(t, base, "POST", "/api/owner-conversations/abc/continue", "", http.StatusBadRequest)
}

// A subagent of the owner never writes in its name, whatever its tools: the
// tool is not inherited, and refuses a subagent's context anyway. Only the
// owner's own conversation has the tool.
func TestConverseIsTheOwnersOwn(t *testing.T) {
	prov := &converseProvider{}
	srv, mgr := newNoticeTestServer(t, prov)
	moa, _ := mgr.CreateOwner(CreateOwnerOpts{Root: t.TempDir(), Name: "moa"})
	infra, _ := mgr.CreateOwner(CreateOwnerOpts{Root: t.TempDir(), Name: "Infra"})
	setCanSend(t, srv.URL, moa, infra.ID)
	sess, _ := mgr.Get(moa.SessionID)
	tool, ok := sess.infra.toolReg.Get(converseToolName)
	if !ok {
		t.Fatal("owner has no converse tool")
	}
	res, err := tool.Execute(core.WithAgentID(context.Background(), "job-1"), map[string]any{"to": "Infra", "text": "as a child"}, nil)
	if err != nil || !res.IsError {
		t.Fatalf("subagent wrote: %+v %v", res, err)
	}
	if list := converseThreads(t, srv.URL, moa); len(list) != 0 {
		t.Fatalf("subagent message recorded: %+v", list)
	}
	child, err := mgr.CreateSession(CreateOpts{CWD: moa.Root})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := child.infra.toolReg.Get(converseToolName); ok {
		t.Fatal("a session of the project has the converse tool")
	}
}

// Answering needs no grant of its own only while the user still lets the
// other owner write: revoking "Can write to" ends the conversation both ways.
func TestConverseRevokedPermissionEndsBothWays(t *testing.T) {
	prov := &converseProvider{}
	srv, mgr := newNoticeTestServer(t, prov)
	moa, _ := mgr.CreateOwner(CreateOwnerOpts{Root: t.TempDir(), Name: "moa"})
	infra, _ := mgr.CreateOwner(CreateOwnerOpts{Root: t.TempDir(), Name: "Infra"})
	base := srv.URL
	moa = setCanSend(t, base, moa, infra.ID)
	ownerSays(t, mgr, moa, "CONVERSE Infra|question")
	ownerSays(t, mgr, infra, "CONVERSE moa|answer")
	if d := converseDetail(t, base, moa, infra); len(d.Messages) != 2 {
		t.Fatalf("exchange = %+v", d.Messages)
	}
	moa = setCanSend(t, base, moa)
	ownerSays(t, mgr, moa, "CONVERSE Infra|after revoking")
	ownerSays(t, mgr, infra, "CONVERSE moa|after revoking")
	if d := converseDetail(t, base, moa, infra); len(d.Messages) != 2 {
		t.Fatalf("written after the user revoked Can write to: %+v", d.Messages)
	}
}
