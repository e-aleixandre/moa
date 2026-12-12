package serve

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
)

func postReaction(t *testing.T, mgr *Manager, sessionID, target, emoji string, status int) {
	t.Helper()
	req := httptest.NewRequest("POST", "/api/sessions/"+sessionID+"/reactions", strings.NewReader(fmt.Sprintf(`{"target_msg_id":%q,"emoji":%q}`, target, emoji)))
	req.Header.Set("X-Moa-Request", "1")
	req.Host = "localhost"
	w := httptest.NewRecorder()
	NewServer(mgr).ServeHTTP(w, req)
	if w.Code != status {
		t.Fatalf("reaction %q: %d %s", emoji, w.Code, w.Body.String())
	}
}

func TestReactionIdleAndQueuedNoAutoTitle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	received := make(chan string, 4)
	release := make(chan struct{})
	reactionReply := func(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
		last := lastMessage(req)
		received <- last.Content[0].Text
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return simpleResponse("noted"), nil
	}
	mgr := newTestManagerWithConfig(t, ctx, newMockProvider(simpleResponseHandler("original"), reactionReply, reactionReply), t.TempDir(), core.MoaConfig{DisableSandbox: true, AutoTitleModel: "haiku", SessionBriefModel: "off"})
	sess, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	// An untitled session with an assistant message and no human prompt yet.
	if _, _, _, err := mgr.send(sess.ID, "notice", nil, "", "", map[string]any{"source": "event"}); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, mgr, sess.ID)
	msgs := sess.History()
	target := msgs[len(msgs)-1].MsgID
	for _, tc := range []struct {
		id, emoji string
		code      int
	}{{"", "👍", 400}, {"unknown", "👍", 404}, {target, " ", 400}, {target, strings.Repeat("a", 65), 400}} {
		postReaction(t, mgr, sess.ID, tc.id, tc.emoji, tc.code)
	}
	frames := make(chan Event, 8)
	defer sess.runtime.Bus.SubscribeAll(func(e any) {
		if frame, ok := wsEventFromBus(e); ok && (strings.HasPrefix(frame.Type, "reaction") || frame.Type == "user_message" || frame.Type == "steer") {
			frames <- frame
		}
	})()
	expect := func(emoji string) {
		t.Helper()
		select {
		case text := <-received:
			if text != fmt.Sprintf(`<reaction emoji="%s" target="%s" />`, emoji, target) {
				t.Fatalf("input %q", text)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("reaction not delivered")
		}
	}
	postReaction(t, mgr, sess.ID, target, "👍", 202)
	expect("👍")
	postReaction(t, mgr, sess.ID, target, "❤️", 202)
	init := buildInitData(sess, bus.StreamingAggregate{}, nil, "")
	if len(init.PendingSteers) != 0 || len(init.PendingReactions) != 1 || len(init.Reactions) != 1 {
		t.Fatalf("busy: %+v %+v %+v", init.PendingSteers, init.PendingReactions, init.Reactions)
	}
	close(release)
	expect("❤️")
	waitIdle(t, mgr, sess.ID)
	for _, want := range []string{"reaction", "reaction_queued", "reaction"} {
		select {
		case frame := <-frames:
			if frame.Type != want {
				t.Fatalf("frame %s want %s", frame.Type, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("missing %s", want)
		}
	}
	init = buildInitData(sess, bus.StreamingAggregate{}, nil, "")
	if len(init.Reactions) != 2 || len(init.PendingReactions) > 0 || sess.autoTitled.Load() {
		t.Fatalf("reactions %+v titled %v", init.Reactions, sess.autoTitled.Load())
	}
	for _, m := range init.Messages {
		if m.Role == "user" && m.Custom["source"] == core.SourceReaction {
			t.Fatal("duplicate user bubble")
		}
	}
}

func TestReactSilentReloadInit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := newMockProvider(func(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
		if !requestHasTool(req, "react") {
			t.Error("react not offered")
		}
		return toolCallResponse("ack", "react", map[string]any{"emoji": "👀"}), nil
	}, func(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
		ch := make(chan core.AssistantEvent, 1)
		ch <- core.AssistantEvent{Type: core.ProviderEventError, Error: &core.EmptyResponseError{Provider: "mock"}}
		close(ch)
		return ch, nil
	})
	mgr := newTestManager(t, ctx, p)
	sess, err := mgr.CreateSession(CreateOpts{Title: "Notices"})
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan bus.ToolExecEnded, 1)
	defer sess.runtime.Bus.Subscribe(func(e bus.ToolExecEnded) { events <- e })()
	_, id, _, err := mgr.Send(sess.ID, "FYI only", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	waitIdle(t, mgr, sess.ID)
	want := core.Reaction{Target: id, From: "assistant", Emoji: "👀"}
	select {
	case e := <-events:
		frame, ok := wsEventFromBus(e)
		if !ok || frame.Data.(ToolEndData).Reaction == nil || *frame.Data.(ToolEndData).Reaction != want {
			t.Fatalf("tool frame %+v", frame)
		}
	case <-time.After(time.Second):
		t.Fatal("no tool event")
	}
	if p.calls.Load() != 2 {
		t.Fatalf("unexpected calls: %d", p.calls.Load())
	}
	if err := mgr.CloseSession(sess.ID); err != nil {
		t.Fatal(err)
	}
	resumed, err := mgr.ResumeSession(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	init := buildInitData(resumed, bus.StreamingAggregate{}, nil, "")
	if len(init.Reactions) != 1 || init.Reactions[0] != want {
		t.Fatalf("restored %+v", init.Reactions)
	}
	if last := init.Messages[len(init.Messages)-1]; last.Role != "tool_result" || last.ToolName != "react" {
		t.Fatalf("silent turn has extra message: %+v", last)
	}
}

func TestReactionNeverRecalledAsMarkup(t *testing.T) {
	r := core.Reaction{Target: "msg", Emoji: "👍", From: "user"}
	items := []core.SteerItem{{ID: "r", Text: `<reaction />`, Custom: r.Custom()}, {ID: "text", Text: "normal"}}
	if out := recallableSteers(items); len(out) != 1 || out[0].ID != "text" {
		t.Fatalf("recall returned %+v", out)
	}
}
