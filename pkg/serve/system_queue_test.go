package serve

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/events"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

// queueIncomingAndOwner queues, behind a slow run, what Winerim's queue held:
// an Events webhook, a scheduled run, another owner's message, a report and
// the owner's own message, in that order.
func queueIncomingAndOwner(t *testing.T) (func(string) string, *http.Client, *Manager, *ManagedSession, <-chan bus.SteersCanceled) {
	t.Helper()
	prov := newMockProvider(delayedResponseHandler(5*time.Second, "slow"))
	ts, mgr := newNoticeTestServer(t, prov)
	sess, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan bus.SteersCanceled, 8)
	sess.runtime.Bus.Subscribe(func(e bus.SteersCanceled) { ch <- e })
	if _, _, _, err := mgr.Send(sess.ID, "start", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 2*time.Second, "running", func() bool { return sessState(sess) == StateRunning })

	ev := events.Event{ID: "ev1", Source: "tareas-winerim", Title: "message.posted", Body: "a webhook body"}
	if _, err := mgr.deliverEvent(sess.ID, ev, true); err != nil {
		t.Fatal(err)
	}
	steer := func(id, text string, custom map[string]any) {
		t.Helper()
		if err := sess.runtime.Bus.Execute(bus.SteerAgent{ID: id, Text: text, Custom: custom}); err != nil {
			t.Fatal(err)
		}
	}
	steer("sched", "Scheduled task #4773 is due ...", noticeCustom(tasks.Notice{ID: "n-sched", Title: "Scheduled task #4773", Kind: tasks.NoticeAssigned}, true, true))
	steer("owner-msg", `The owner "BiteRim" wrote to you ...`, noticeCustom(tasks.Notice{ID: "n-owner", Title: "Message from BiteRim", Kind: tasks.NoticeOwnerMessage}, true, true))
	steer("report", "Report body", map[string]any{"source": reportSource, "batch": "b1", "count": 1})
	if _, id, _, err := mgr.Send(sess.ID, "mine", nil, "q-owner", ""); err != nil || id != "q-owner" {
		t.Fatalf("owner steer = %q, %v", id, err)
	}
	return func(p string) string { return ts.URL + p }, ts.Client(), mgr, sess, ch
}

func queuedIDs(sess *ManagedSession) string {
	var ids []string
	for _, s := range sess.runtime.Context().Agent.PendingSteers() {
		ids = append(ids, s.ID)
	}
	return strings.Join(ids, ",")
}

// The init snapshot names incoming items by a label, never by the prompt the
// agent reads, and marks them system and non-recallable for older clients.
func TestQueueSnapshotLabelsIncomingItems(t *testing.T) {
	_, _, _, sess, _ := queueIncomingAndOwner(t)
	data := buildInitData(sess, bus.StreamingAggregate{}, nil, "")
	got := map[string]PendingSteerData{}
	var order []string
	for _, s := range data.PendingSteers {
		got[s.ID] = s
		order = append(order, s.ID)
	}
	if len(order) != 5 || order[4] != "q-owner" {
		t.Fatalf("queue = %v, want four incoming items then q-owner", order)
	}
	want := map[string]string{
		"sched":     "Scheduled task #4773",
		"owner-msg": "Message from BiteRim",
		"report":    "Report",
	}
	for _, s := range data.PendingSteers {
		if s.ID == "q-owner" {
			if s.System || s.NonRecallable || s.Label != "" || s.Text != "mine" {
				t.Fatalf("owner steer = %+v, want plain user text", s)
			}
			continue
		}
		if !s.System || !s.NonRecallable || s.Text != s.Label {
			t.Fatalf("incoming %s = %+v, want system + non_recallable with Text = Label", s.ID, s)
		}
		if strings.Contains(s.Text, "arrived from outside moa") || strings.Contains(s.Text, "wrote to you") {
			t.Fatalf("incoming %s leaks its prompt: %q", s.ID, s.Text)
		}
		if w, ok := want[s.ID]; ok && s.Label != w {
			t.Fatalf("label %s = %q, want %q", s.ID, s.Label, w)
		}
		if _, ok := want[s.ID]; !ok && s.Label != "tareas-winerim · message.posted" {
			t.Fatalf("event label = %q", s.Label)
		}
	}
}

// Bring back returns the owner's message only; the incoming items stay queued,
// in order, for the run to read, and the broadcast names only the owner's.
func TestRecallLeavesIncomingItemsQueued(t *testing.T) {
	url, client, _, sess, canceled := queueIncomingAndOwner(t)
	out := postOperation(t, client, url("/api/sessions/"+sess.ID+"/steers/cancel"), `{"recall_id":"r1"}`,
		http.Header{"X-Moa-Steers-Cancel-Response": {"discarded"}})
	raw, _ := json.Marshal(out)
	var reply struct {
		IDs    []string           `json:"discarded_steer_ids"`
		Steers []PendingSteerData `json:"discarded_steers"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatal(err)
	}
	if strings.Join(reply.IDs, ",") != "q-owner" || len(reply.Steers) != 1 || reply.Steers[0].Text != "mine" {
		t.Fatalf("recall reply = %+v, want only q-owner", reply)
	}
	select {
	case e := <-canceled:
		if strings.Join(e.SteerIDs, ",") != "q-owner" || len(e.Incoming) != 0 {
			t.Fatalf("broadcast = %+v, want only q-owner and no incoming", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no steers_canceled")
	}
	if got := queuedIDs(sess); !strings.HasSuffix(got, ",sched,owner-msg,report") {
		t.Fatalf("queue after recall = %q, want the four incoming items", got)
	}
	if n := len(sess.runtime.Context().Agent.PendingSteers()); n != 4 {
		t.Fatalf("queue after recall has %d items, want 4", n)
	}
}

// A recall with only incoming items queued changes nothing.
func TestRecallWithOnlyIncomingItemsIsANoOp(t *testing.T) {
	url, client, _, sess, _ := queueIncomingAndOwner(t)
	postOperation(t, client, url("/api/sessions/"+sess.ID+"/steers/cancel"), `{}`,
		http.Header{"X-Moa-Steers-Cancel-Response": {"discarded"}})
	before := queuedIDs(sess)
	out := postOperation(t, client, url("/api/sessions/"+sess.ID+"/steers/cancel"), `{}`,
		http.Header{"X-Moa-Steers-Cancel-Response": {"discarded"}})
	if ids, _ := out["discarded_steer_ids"].([]any); len(ids) != 0 {
		t.Fatalf("second recall discarded %v, want nothing", ids)
	}
	if after := queuedIDs(sess); after != before {
		t.Fatalf("queue %q became %q", before, after)
	}
}

// Stop ends the turn and starts none. Only the owner's message goes back to
// the composer; the webhook is appended to the transcript (no turn) under the
// MsgID the inbox recorded, so it is neither in the input nor lost.
func TestStopNeverHandsIncomingItemsToTheComposer(t *testing.T) {
	url, client, mgr, sess, canceled := queueIncomingAndOwner(t)
	var eventMsgID string
	for _, s := range sess.runtime.Context().Agent.PendingSteers() {
		if s.Custom["source_name"] == "tareas-winerim" {
			eventMsgID = s.MsgID
		}
	}
	if eventMsgID == "" {
		t.Fatal("queued event has no MsgID")
	}
	out := postOperation(t, client, url("/api/sessions/"+sess.ID+"/cancel-and-recall"), `{"stop_id":"s1"}`, nil)
	raw, _ := json.Marshal(out)
	var reply struct {
		IDs    []string           `json:"discarded_steer_ids"`
		Steers []PendingSteerData `json:"discarded_steers"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatal(err)
	}
	if strings.Join(reply.IDs, ",") != "q-owner" || len(reply.Steers) != 1 || reply.Steers[0].ID != "q-owner" {
		t.Fatalf("stop reply = %+v, want only q-owner for the composer", reply)
	}
	select {
	case e := <-canceled:
		if len(e.Incoming) != 4 {
			t.Fatalf("stop broadcast incoming = %d, want 4", len(e.Incoming))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no steers_canceled")
	}
	pollUntil(t, 5*time.Second, "idle", func() bool { return sessState(sess) == StateIdle })
	pollUntil(t, 5*time.Second, "event appended", func() bool {
		for _, m := range sess.runtime.Context().Agent.Messages() {
			if m.MsgID == eventMsgID {
				return true
			}
		}
		return false
	})
	var appended core.AgentMessage
	users := 0
	for _, m := range sess.runtime.Context().Agent.Messages() {
		if m.MsgID == eventMsgID {
			appended = m
		}
		if m.Role == "user" && m.Custom["source_name"] == "tareas-winerim" {
			users++
		}
	}
	if users != 1 || appended.Custom["autorun"] != false || appended.Custom["steer"] != nil {
		t.Fatalf("appended event = %+v (count %d), want one, appended without a turn", appended.Custom, users)
	}
	reports := 0
	for _, m := range sess.runtime.Context().Agent.Messages() {
		if m.Custom["source"] == reportSource && m.Custom["batch"] == "b1" {
			reports++
		}
	}
	if reports != 1 {
		t.Fatalf("withdrawn report appended %d times, want once", reports)
	}
	// Appending it started nothing.
	time.Sleep(200 * time.Millisecond)
	if st := sessState(sess); st != StateIdle {
		t.Fatalf("state after stop = %s, want idle", st)
	}
	_ = mgr
}

// A Stop with only the owner's messages queued behaves as before.
func TestStopWithOnlyOwnerStillRestoresThem(t *testing.T) {
	url, client, sess, events := startWithOwnerSteer(t)
	out := postOperation(t, client, url("/api/sessions/"+sess.ID+"/cancel-and-recall"), `{}`, nil)
	if ids, _ := out["discarded_steer_ids"].([]any); len(ids) != 1 || ids[0] != "q-owner" {
		t.Fatalf("stop reply ids = %v", out["discarded_steer_ids"])
	}
	select {
	case e := <-events:
		if len(e.Incoming) != 0 {
			t.Fatalf("incoming = %+v, want none", e.Incoming)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no steers_canceled")
	}
}

// Old payloads: an item without a source is the user's, and the snapshot of
// a plain queue carries none of the new fields.
func TestIncomingClassificationIsAdditive(t *testing.T) {
	cases := []struct {
		item core.SteerItem
		want bool
	}{
		{core.SteerItem{Text: "plain"}, false},
		{core.SteerItem{Text: "owner", Custom: map[string]any{"source": "owner"}}, false},
		{core.SteerItem{Command: "/compact", Text: "/compact"}, false},
		{core.SteerItem{Text: "x", Internal: true, Custom: map[string]any{"source": "event"}}, false},
		{core.SteerItem{Text: "x", Custom: map[string]any{"source": "question_answer"}}, false},
		{core.SteerItem{Text: "x", Custom: map[string]any{"source": "event"}}, true},
		{core.SteerItem{Text: "x", Custom: map[string]any{"source": "report"}}, true},
	}
	for _, c := range cases {
		if got := c.item.IsIncoming(); got != c.want {
			t.Errorf("IsIncoming(%+v) = %v, want %v", c.item, got, c.want)
		}
	}
	raw, _ := json.Marshal(PendingSteerData{ID: "q", Text: "t"})
	if strings.Contains(string(raw), "system") || strings.Contains(string(raw), "label") {
		t.Fatalf("plain steer JSON = %s, want no new fields", raw)
	}
	if got := incomingLabel(map[string]any{"source": "event"}); got != "Incoming" {
		t.Fatalf("label without names = %q", got)
	}
	if got := incomingLabel(map[string]any{"source": reportSource, "count": float64(3)}); got != "3 reports" {
		t.Fatalf("restored report label = %q", got)
	}
}

// An incoming item is announced live, by label, so the queue shows it without
// a reconnect; the owner's own steer is not (his client queued it itself).
func TestIncomingItemsAreAnnouncedLiveByLabel(t *testing.T) {
	prov := newMockProvider(delayedResponseHandler(5*time.Second, "slow"))
	_, mgr := newNoticeTestServer(t, prov)
	sess, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	queued := make(chan bus.SteerQueued, 8)
	sess.runtime.Bus.Subscribe(func(e bus.SteerQueued) { queued <- e })
	if _, _, _, err := mgr.Send(sess.ID, "start", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 2*time.Second, "running", func() bool { return sessState(sess) == StateRunning })
	if _, err := mgr.deliverEvent(sess.ID, events.Event{ID: "ev1", Source: "tareas-winerim", Title: "message.posted", Body: "b"}, true); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := mgr.Send(sess.ID, "mine", nil, "q-owner", ""); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-queued:
		ev, ok := wsEventFromBus(e)
		data, _ := ev.Data.(SteerQueuedData)
		if !ok || ev.Type != "steer_queued" || !data.System || !data.NonRecallable || data.Label != "tareas-winerim · message.posted" || data.Text != data.Label {
			t.Fatalf("announced = %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("incoming event not announced")
	}
	select {
	case e := <-queued:
		t.Fatalf("owner steer announced as well: %+v", e)
	case <-time.After(300 * time.Millisecond):
	}
}

// A run that fails clears its queue; the webhook it held is appended, not
// lost, once the session settles.
func TestFailedRunKeepsAQueuedEvent(t *testing.T) {
	failing := func(ctx context.Context, _ core.Request) (<-chan core.AssistantEvent, error) {
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return errorHandler(errors.New("provider down"))(ctx, core.Request{})
	}
	prov := newMockProvider(failing)
	_, mgr := newNoticeTestServer(t, prov)
	sess, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := mgr.Send(sess.ID, "start", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 2*time.Second, "running", func() bool { return sessState(sess) == StateRunning })
	if _, err := mgr.deliverEvent(sess.ID, events.Event{ID: "ev1", Source: "tareas-winerim", Title: "message.posted", Body: "b"}, true); err != nil {
		t.Fatal(err)
	}
	var msgID string
	for _, s := range sess.runtime.Context().Agent.PendingSteers() {
		msgID = s.MsgID
	}
	if msgID == "" {
		t.Fatal("event not queued")
	}
	pollUntil(t, 10*time.Second, "event appended after the failure", func() bool {
		for _, m := range sess.runtime.Context().Agent.Messages() {
			if m.MsgID == msgID {
				return true
			}
		}
		return false
	})
}
