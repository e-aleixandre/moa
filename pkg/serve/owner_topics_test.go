package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

// converseAs runs the converse tool in an owner's own conversation, as its
// model would, and returns what the tool answered.
func converseAs(t *testing.T, mgr *Manager, own OwnerInfo, args map[string]any) core.Result {
	t.Helper()
	sess, ok := mgr.Get(own.SessionID)
	if !ok {
		t.Fatalf("owner %s not loaded", own.Name)
	}
	tool, ok := sess.infra.toolReg.Get(converseToolName)
	if !ok {
		t.Fatalf("owner %s has no converse tool", own.Name)
	}
	res, err := tool.Execute(context.Background(), args, nil)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

var sentIn = regexp.MustCompile(`in conversation #(\d+)`)

func sentThread(t *testing.T, res core.Result) int64 {
	t.Helper()
	if res.IsError || len(res.Content) == 0 {
		t.Fatalf("converse failed: %+v", res)
	}
	m := sentIn.FindStringSubmatch(res.Content[0].Text)
	if m == nil {
		t.Fatalf("result names no conversation: %q", res.Content[0].Text)
	}
	id, _ := strconv.ParseInt(m[1], 10, 64)
	return id
}

// A pair of owners holds one conversation per topic: subject opens one,
// thread_id answers in one, the recipient is told which, and the user reads
// each by its id.
func TestConverseThreadsByTopic(t *testing.T) {
	prov := &converseProvider{}
	srv, mgr := newNoticeTestServer(t, prov)
	base := srv.URL
	moa, _ := mgr.CreateOwner(CreateOwnerOpts{Root: t.TempDir(), Name: "moa"})
	infra, _ := mgr.CreateOwner(CreateOwnerOpts{Root: t.TempDir(), Name: "Infra"})
	web, _ := mgr.CreateOwner(CreateOwnerOpts{Root: t.TempDir(), Name: "Web"})
	moa = setCanSend(t, base, moa, infra.ID, web.ID)

	general := sentThread(t, converseAs(t, mgr, moa, map[string]any{"to": "Infra", "text": "How much memory?"}))
	res := converseAs(t, mgr, moa, map[string]any{"to": "Infra", "text": "About the connector", "subject": "Conector Ágora"})
	topic := sentThread(t, res)
	if topic == general || !strings.Contains(resultText(res), fmt.Sprintf(`conversation #%d "Conector Ágora"`, topic)) ||
		!strings.Contains(resultText(res), fmt.Sprintf("thread_id: %d", topic)) {
		t.Fatalf("subject result = %q (general #%d)", resultText(res), general)
	}

	infraSess, _ := mgr.Get(infra.SessionID)
	pollUntil(t, 10*time.Second, "both messages in Infra's conversation", func() bool { return len(ownerMessagesIn(infraSess)) == 2 })
	got := ownerMessagesIn(infraSess)[1]
	if fmt.Sprint(got.Custom["thread_id"]) != fmt.Sprint(topic) || got.Custom["thread_subject"] != "Conector Ágora" {
		t.Fatalf("delivered custom = %+v", got.Custom)
	}
	if text := got.Content[0].Text; !strings.Contains(text, fmt.Sprintf("thread_id: %d", topic)) || !strings.Contains(text, `"Conector Ágora"`) {
		t.Fatalf("delivered text = %q", text)
	}
	projected := projectWSMessageCustom(got.Custom)
	if projected["thread_subject"] != "Conector Ágora" || fmt.Sprint(projected["thread_id"]) != fmt.Sprint(topic) {
		t.Fatalf("projection = %+v", projected)
	}
	if first := ownerMessagesIn(infraSess)[0]; first.Custom["thread_subject"] != nil {
		t.Fatalf("a thread without subject carries one: %+v", first.Custom)
	}

	// Infra answers in the first conversation by its id.
	if id := sentThread(t, converseAs(t, mgr, infra, map[string]any{"to": "moa", "text": "2 GB.", "thread_id": float64(general)})); id != general {
		t.Fatalf("answer went to #%d, want #%d", id, general)
	}
	// Another pair's conversation is refused, whoever names it.
	for _, c := range []struct {
		own OwnerInfo
		to  string
	}{{moa, "Web"}} {
		res := converseAs(t, mgr, c.own, map[string]any{"to": c.to, "text": "x", "thread_id": float64(general)})
		if !res.IsError || !strings.Contains(resultText(res), fmt.Sprintf("conversation #%d is not between you and Web", general)) {
			t.Fatalf("%s used another pair's thread: %+v", c.own.Name, res)
		}
	}

	list := converseThreads(t, base, moa)
	if len(list) != 2 || list[0].ID != general || list[1].ID != topic || list[1].Subject != "Conector Ágora" || list[1].OtherID != infra.ID {
		t.Fatalf("moa's threads = %+v", list)
	}
	var d ownerThreadDetail
	if err := json.Unmarshal(ownerAPI(t, base, "GET", fmt.Sprintf("/api/owner-conversations/%d?owner=%s", topic, moa.ID), "", http.StatusOK), &d); err != nil {
		t.Fatal(err)
	}
	if d.Thread == nil || d.Thread.ID != topic || d.Thread.Subject != "Conector Ágora" || d.Thread.OtherID != infra.ID || len(d.Messages) != 1 {
		t.Fatalf("detail by id = %+v", d)
	}
	ownerAPI(t, base, "GET", "/api/owner-conversations/999", "", http.StatusNotFound)
	ownerAPI(t, base, "GET", "/api/owner-conversations/x", "", http.StatusBadRequest)
	// The pair's route still reads the latest conversation.
	if d := converseDetail(t, base, moa, infra); d.Thread == nil || d.Thread.ID != general {
		t.Fatalf("pair detail = %+v", d.Thread)
	}

	// Stop on one conversation leaves the other open.
	ownerAPI(t, base, "POST", fmt.Sprintf("/api/owner-conversations/%d/stop", topic), "", http.StatusOK)
	held := converseAs(t, mgr, infra, map[string]any{"to": "moa", "text": "on the connector", "thread_id": float64(topic)})
	if !strings.HasPrefix(resultText(held), "Not delivered: the user stopped your conversation #") {
		t.Fatalf("stopped thread = %q", resultText(held))
	}
	if id := sentThread(t, converseAs(t, mgr, moa, map[string]any{"to": "Infra", "text": "and the disk?", "thread_id": float64(general)})); id != general {
		t.Fatalf("open thread after another's Stop: #%d", id)
	}

	// Revoking Can write to closes every conversation of the pair, both ways,
	// whatever thread_id is named.
	moa = setCanSend(t, base, moa, web.ID)
	for _, c := range []struct {
		own  OwnerInfo
		to   string
		args map[string]any
	}{
		{moa, "Infra", map[string]any{"thread_id": float64(general)}},
		{moa, "Infra", map[string]any{"subject": "New topic"}},
		{infra, "moa", map[string]any{"thread_id": float64(general)}},
		{infra, "moa", map[string]any{}},
	} {
		args := map[string]any{"to": c.to, "text": "after revoking"}
		for k, v := range c.args {
			args[k] = v
		}
		if res := converseAs(t, mgr, c.own, args); !res.IsError || !strings.Contains(resultText(res), "You may not write to") {
			t.Fatalf("%s wrote after the revoke with %v: %+v", c.own.Name, c.args, res)
		}
	}
	if list := converseThreads(t, base, moa); len(list) != 2 {
		t.Fatalf("a revoked pair opened a thread: %+v", list)
	}
}

// After a final message, the next one without thread_id or subject opens a
// new conversation; a paused one keeps it instead.
func TestConverseFinalThenNewThreadPausedKeeps(t *testing.T) {
	prov := &converseProvider{}
	srv, mgr := newNoticeTestServer(t, prov)
	moa, _ := mgr.CreateOwner(CreateOwnerOpts{Root: t.TempDir(), Name: "moa"})
	infra, _ := mgr.CreateOwner(CreateOwnerOpts{Root: t.TempDir(), Name: "Infra"})
	moa = setCanSend(t, srv.URL, moa, infra.ID)
	first := sentThread(t, converseAs(t, mgr, moa, map[string]any{"to": "Infra", "text": "q"}))
	if id := sentThread(t, converseAs(t, mgr, infra, map[string]any{"to": "moa", "text": "answer", "final": true})); id != first {
		t.Fatalf("final went to #%d", id)
	}
	second := sentThread(t, converseAs(t, mgr, moa, map[string]any{"to": "Infra", "text": "new question"}))
	if second == first {
		t.Fatal("the message after a final continued the closed conversation")
	}
	for i := 1; i < tasks.OwnerTurnLimit; i++ {
		converseAs(t, mgr, infra, map[string]any{"to": "moa", "text": "turn"})
	}
	held := converseAs(t, mgr, moa, map[string]any{"to": "Infra", "text": "one more"})
	if want := fmt.Sprintf("Not delivered: your conversation #%d with Infra is paused", second); !strings.HasPrefix(resultText(held), want) {
		t.Fatalf("paused = %q", resultText(held))
	}
	if list := converseThreads(t, srv.URL, moa); len(list) != 2 {
		t.Fatalf("threads = %+v", list)
	}
}
