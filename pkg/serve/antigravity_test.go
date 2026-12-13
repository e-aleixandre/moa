package serve

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/provider/acp"
	"github.com/e-aleixandre/moa/pkg/provider/antigravity"
)

// An owner (or any other sender) writing to a Gemini session reaches agy
// word for word: an Antigravity session is an ordinary moa session.
func TestOwnerPromptReachesAntigravity(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	wire := filepath.Join(dir, "wire.log")
	t.Setenv("MOA_AGY_BIN", exe)
	t.Setenv("FAKE_AGY", "1")
	t.Setenv("FAKE_AGY_LOG", wire)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := antigravity.Default("test")
	mgr := newTestManager(t, ctx, p)
	p.CWD = func(id string) string {
		if s, ok := mgr.Get(id); ok {
			return s.CWD
		}
		return ""
	}
	sess, err := mgr.CreateSession(CreateOpts{Model: "gemini", PermissionMode: "yolo"})
	if err != nil {
		t.Fatal(err)
	}
	custom := map[string]any{"source": "owner", "owner_id": "o1", "owner_name": "moa"}
	if _, _, _, err := mgr.sendValidated(sess.ID, "run the tests and report", nil, "", "", custom, false, nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		b, _ := os.ReadFile(wire)
		if strings.Contains(string(b), `"text":"run the tests and report"`) {
			if !strings.Contains(string(b), `"name":"moa"`) {
				t.Fatalf("clientInfo is not moa:\n%s", b)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("agy never received the owner's prompt:\n%s", b)
		}
		time.Sleep(50 * time.Millisecond)
	}
	waitIdle(t, mgr, sess.ID)
}

func newAntigravityRoutingManager(t *testing.T, ctx context.Context, factory func(core.Model) (core.Provider, error)) (*Manager, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	wire := filepath.Join(dir, "wire.log")
	t.Setenv("MOA_AGY_BIN", exe)
	t.Setenv("FAKE_AGY", "1")
	t.Setenv("FAKE_AGY_LOG", wire)

	root := t.TempDir()
	moaCfg := core.MoaConfig{
		DisableSandbox:    true,
		AutoTitleModel:    "off",
		SessionBriefModel: "haiku",
	}
	mgr := NewManager(ctx, ManagerConfig{
		ProviderFactory: factory,
		AuxiliaryModelResolver: func(spec string) (core.Model, bool, error) {
			return core.ResolveAuxiliaryModel(spec, func(string) bool { return true })
		},
		DefaultModel:   core.Model{ID: "claude-haiku-4-5-20251001", Provider: "anthropic"},
		WorkspaceRoot:  root,
		MoaCfg:         moaCfg,
		ConfigLoader:   isolatedTestConfigLoader(t, moaCfg),
		SessionBaseDir: t.TempDir(),
		SchedulePath:   filepath.Join(t.TempDir(), "schedules.json"),
	})
	t.Cleanup(func() {
		mgr.mu.RLock()
		ids := make([]string, 0, len(mgr.sessions))
		for id := range mgr.sessions {
			ids = append(ids, id)
		}
		mgr.mu.RUnlock()
		for _, id := range ids {
			_ = mgr.Delete(id)
		}
		mgr.Shutdown()
	})
	return mgr, wire
}

func saveAntigravityHooks(t *testing.T, p *acp.Provider, mgr *Manager) {
	t.Helper()
	prevCWD, prevFullAccess, prevSetup := p.CWD, p.FullAccess, p.SessionSetup
	t.Cleanup(func() {
		p.CWD, p.FullAccess, p.SessionSetup = prevCWD, prevFullAccess, prevSetup
	})
	p.CWD = func(id string) string {
		if s, ok := mgr.Get(id); ok {
			return s.CWD
		}
		return ""
	}
	p.FullAccess = mgr.FullAccess
	p.SessionSetup = mgr.ACPSessionSetup
}

func TestSwitchBetweenGeminiAndOtherModelRequiresIdle(t *testing.T) {
	t.Setenv("FAKE_AGY_MODE", "silent")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	p := antigravity.Default("test")
	mock := newMockProvider(simpleResponseHandler("sonnet reply"))
	mgr, wire := newAntigravityRoutingManager(t, ctx, func(m core.Model) (core.Provider, error) {
		if m.Provider == antigravity.ProviderName {
			return p, nil
		}
		return mock, nil
	})
	saveAntigravityHooks(t, p, mgr)

	sess, err := mgr.CreateSession(CreateOpts{Model: "gemini", PermissionMode: "yolo"})
	if err != nil {
		t.Fatal(err)
	}
	reviewSend(t, mgr, sess.ID, "long task")
	pollUntil(t, 10*time.Second, "running prompt in wire log", func() bool {
		b, _ := os.ReadFile(wire)
		return strings.Contains(string(b), `"long task"`) && sess.info().State == StateRunning
	})

	err = sess.runtime.Bus.Execute(bus.SwitchModel{ModelSpec: "sonnet"})
	if err == nil || !strings.Contains(err.Error(), "while the session is busy") {
		t.Fatalf("busy switch err = %v, want busy refusal", err)
	}

	if err := sess.runtime.Bus.Execute(bus.AbortRun{SessionID: sess.ID}); err != nil {
		t.Fatalf("cancel run: %v", err)
	}
	reviewWaitIdle(t, mgr, sess.ID, 10*time.Second)

	if err := sess.runtime.Bus.Execute(bus.SwitchModel{ModelSpec: "sonnet"}); err != nil {
		t.Fatalf("idle switch after cancel failed: %v", err)
	}
}

func TestSwitchOpusToGeminiAndBack(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	p := antigravity.Default("test")
	var reqMu sync.Mutex
	var sonnetReqs []core.Request
	mock := newMockProvider(
		func(_ context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
			reqMu.Lock()
			sonnetReqs = append(sonnetReqs, req)
			reqMu.Unlock()
			return simpleResponse("sonnet initial answer"), nil
		},
		func(_ context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
			reqMu.Lock()
			sonnetReqs = append(sonnetReqs, req)
			reqMu.Unlock()
			return simpleResponse("sonnet resumed answer"), nil
		},
	)
	mgr, wire := newAntigravityRoutingManager(t, ctx, func(m core.Model) (core.Provider, error) {
		if m.Provider == antigravity.ProviderName {
			return p, nil
		}
		return mock, nil
	})
	saveAntigravityHooks(t, p, mgr)

	sess, err := mgr.CreateSession(CreateOpts{Model: "sonnet", PermissionMode: "yolo"})
	if err != nil {
		t.Fatal(err)
	}
	reviewSend(t, mgr, sess.ID, "first task on sonnet")
	reviewWaitIdle(t, mgr, sess.ID, 10*time.Second)

	// Switch Sonnet -> Gemini with history present.
	if err := sess.runtime.Bus.Execute(bus.SwitchModel{ModelSpec: "gemini"}); err != nil {
		t.Fatalf("switch sonnet -> gemini: %v", err)
	}
	reviewSend(t, mgr, sess.ID, "continue on gemini")
	reviewWaitIdle(t, mgr, sess.ID, 10*time.Second)

	wireStr := func() string {
		b, _ := os.ReadFile(wire)
		return string(b)
	}
	sessionPrompts := func(w string) []string {
		var out []string
		for _, line := range strings.Split(w, "\n") {
			if strings.Contains(line, `"session/prompt"`) {
				out = append(out, line)
			}
		}
		return out
	}

	decodePrompt := func(line string) []string {
		var rpc struct {
			Params struct {
				Prompt []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			} `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &rpc); err != nil {
			t.Fatalf("unmarshal session/prompt %q: %v", line, err)
		}
		var out []string
		for _, b := range rpc.Params.Prompt {
			out = append(out, b.Text)
		}
		return out
	}

	w1 := wireStr()
	if got := strings.Count(w1, `"session/new"`); got != 1 {
		t.Fatalf("session/new after 1st gemini turn = %d, want 1:\n%s", got, w1)
	}
	p1 := sessionPrompts(w1)
	if len(p1) == 0 {
		t.Fatalf("no session/prompt found after 1st gemini turn:\n%s", w1)
	}
	blocks1 := strings.Join(decodePrompt(p1[0]), "\n---\n")
	for _, want := range []string{`<prior_conversation_context>`, `first task on sonnet`, `sonnet initial answer`, `continue on gemini`} {
		if !strings.Contains(blocks1, want) {
			t.Errorf("1st gemini prompt missing %q:\n%s", want, blocks1)
		}
	}

	// Second consecutive Gemini turn stays incremental on the same ACP session.
	reviewSend(t, mgr, sess.ID, "second gemini turn")
	reviewWaitIdle(t, mgr, sess.ID, 10*time.Second)
	w2 := wireStr()
	if got := strings.Count(w2, `"session/new"`); got != 1 {
		t.Fatalf("session/new after 2nd gemini turn = %d, want 1", got)
	}
	p2 := sessionPrompts(w2)
	blocks2 := decodePrompt(p2[len(p2)-1])
	if len(blocks2) != 1 || blocks2[0] != "second gemini turn" {
		t.Fatalf("2nd gemini turn should be incremental without bridge: %#v", blocks2)
	}

	// Switch Gemini -> Sonnet and continue.
	if err := sess.runtime.Bus.Execute(bus.SwitchModel{ModelSpec: "sonnet"}); err != nil {
		t.Fatalf("switch gemini -> sonnet: %v", err)
	}
	reviewSend(t, mgr, sess.ID, "back to sonnet")
	reviewWaitIdle(t, mgr, sess.ID, 10*time.Second)

	reqMu.Lock()
	if len(sonnetReqs) < 2 {
		reqMu.Unlock()
		t.Fatalf("sonnet requests = %d, want >= 2", len(sonnetReqs))
	}
	backReq := sonnetReqs[len(sonnetReqs)-1]
	reqMu.Unlock()

	var foldedTexts []string
	var lastRole string
	for _, m := range backReq.Messages {
		if m.Role == lastRole && m.Role != "tool_result" {
			t.Errorf("non-alternating consecutive role %q in sonnet request", m.Role)
		}
		lastRole = m.Role
		if m.Role == "tool_result" && (m.ToolName == antigravity.MirrorTool || m.ToolName == antigravity.ApprovalTool) {
			t.Errorf("sonnet request still contains mirror tool_result: %#v", m)
		}
		for _, c := range m.Content {
			if c.Type == "tool_call" && (c.ToolName == antigravity.MirrorTool || c.ToolName == antigravity.ApprovalTool) {
				t.Errorf("sonnet request still contains mirror tool_call: %#v", c)
			}
			if c.Type == "text" {
				foldedTexts = append(foldedTexts, c.Text)
			}
		}
	}
	joined := strings.Join(foldedTexts, "\n")
	for _, want := range []string{"Antigravity requested approval: Run ls", "Antigravity result (Run ls): file.txt"} {
		if !strings.Contains(joined, want) {
			t.Errorf("folded sonnet request missing %q:\n%s", want, joined)
		}
	}

	// UI transcript still preserves the original Antigravity mirror card intact.
	sawCard := false
	for _, m := range sess.History() {
		for _, c := range m.Content {
			if c.Type == "tool_call" && c.ToolName == antigravity.ApprovalTool {
				sawCard = true
			}
		}
	}
	if !sawCard {
		t.Fatal("session UI history lost original Antigravity mirror tool card")
	}

	// Switch Sonnet -> Gemini again: starts a fresh ACP session and re-bridges.
	if err := sess.runtime.Bus.Execute(bus.SwitchModel{ModelSpec: "gemini"}); err != nil {
		t.Fatalf("switch sonnet -> gemini (2nd time): %v", err)
	}
	reviewSend(t, mgr, sess.ID, "third gemini turn")
	reviewWaitIdle(t, mgr, sess.ID, 10*time.Second)

	w3 := wireStr()
	if got := strings.Count(w3, `"session/new"`); got != 2 {
		t.Fatalf("session/new after return to gemini = %d, want 2:\n%s", got, w3)
	}
	p3 := sessionPrompts(w3)
	blocks3 := strings.Join(decodePrompt(p3[len(p3)-1]), "\n---\n")
	for _, want := range []string{`<prior_conversation_context>`, `back to sonnet`, `sonnet resumed answer`, `third gemini turn`} {
		if !strings.Contains(blocks3, want) {
			t.Errorf("re-bridged gemini prompt missing %q:\n%s", want, blocks3)
		}
	}
}

func TestFullAccessFollowsPermissionMode(t *testing.T) {
	mgr, sess, _ := reviewGemini(t, "plain") // yolo
	if !mgr.FullAccess(sess.ID) {
		t.Fatal("yolo session is not full access")
	}
	if err := sess.runtime.Bus.Execute(bus.SetPermissionMode{Mode: "ask"}); err != nil {
		t.Fatal(err)
	}
	if mgr.FullAccess(sess.ID) {
		t.Fatal("ask session is full access")
	}
}

// Given a Gemini session, when agy reports context usage, the indicator
// shows it; Compact sends agy exactly /compact and shows a compaction; Start
// fresh opens a new agy conversation with only what follows, and the
// transcript keeps the earlier messages.
func TestGeminiContextCompactAndStartFresh(t *testing.T) {
	mgr, sess, wire := reviewGemini(t, "plain")
	reviewSend(t, mgr, sess.ID, "first message")
	reviewWaitIdle(t, mgr, sess.ID, 10*time.Second)
	if info := sess.info(); info.ContextPercent != 25 || info.ContextWindow != 100000 {
		t.Fatalf("context = %d%% of %d, want 25%% of 100000", info.ContextPercent, info.ContextWindow)
	}

	if err := sess.runtime.Bus.Execute(bus.CompactSession{}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 10*time.Second, "compaction", func() bool {
		for _, m := range sess.runtime.Context().Agent.Messages() {
			if m.Role == "compaction_summary" {
				return true
			}
		}
		return false
	})
	reviewWaitIdle(t, mgr, sess.ID, 10*time.Second)
	if pct := sess.info().ContextPercent; pct != 2 {
		t.Errorf("context after compact = %d%%, want 2%%", pct)
	}
	if n := reviewPrompts(wire, `"text":"/compact"`); n != 1 {
		t.Errorf("/compact sent %d times", n)
	}

	reviewSend(t, mgr, sess.ID, "second message")
	reviewWaitIdle(t, mgr, sess.ID, 10*time.Second)
	if err := sess.runtime.Bus.Execute(bus.StartFreshSession{}); err != nil {
		t.Fatalf("start fresh: %v", err)
	}
	reviewSend(t, mgr, sess.ID, "hola")
	reviewWaitIdle(t, mgr, sess.ID, 10*time.Second)

	b, _ := os.ReadFile(wire)
	var last string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.Contains(l, `"session/prompt"`) {
			last = l
		}
	}
	if strings.Count(string(b), `"session/new"`) != 2 || !strings.Contains(last, `"prompt":[{"text":"hola","type":"text"}]`) {
		t.Errorf("start fresh: want a second session/new and a prompt of only hola, got last prompt %s", last)
	}
	for _, text := range []string{"first message", "second message"} {
		if n := reviewPrompts(wire, `"text":"`+text+`"`); n != 1 {
			t.Errorf("%q sent %d times", text, n)
		}
	}
	seen := map[string]bool{}
	for _, m := range sess.History() {
		seen[f1MsgText(m)] = true
	}
	if !seen["first message"] || !seen["second message"] || !seen["hola"] {
		t.Error("the transcript lost earlier messages")
	}
}

// A live reaction must address the same assistant message as one after reload.
func TestGeminiLiveMessageIDMatchesHistory(t *testing.T) {
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	mgr, _, _ := reviewGemini(t, "files")
	owner, err := mgr.CreateOwner(CreateOwnerOpts{Root: t.TempDir(), Name: "Studio", Model: "gemini"})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(NewServer(mgr))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	conn := dialSessionWS(t, ctx, srv.URL+"/api/sessions/"+owner.SessionID+"/ws?stream=2")
	reviewSend(t, mgr, owner.SessionID, "Send four images")
	var end wireEvent
	tools := 0
	for _, evt := range readUntil(t, ctx, conn, "run_end") {
		switch evt.Type {
		case "tool_end":
			tools++
		case "message_end":
			end = evt
		}
	}
	messages, err := mgr.historyMessages(owner.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) == 0 {
		t.Fatal("empty history")
	}
	last := messages[len(messages)-1]
	if tools != 4 || last.Role != "assistant" || core.ExtractAssistantText(last) != "Sent four images." {
		t.Fatalf("got %d tools, last message = %+v", tools, last)
	}
	if last.MsgID == "" || eventText(t, end, "msg_id") != last.MsgID {
		t.Fatalf("message_end = %s, history msg_id = %q", end.Data, last.MsgID)
	}
}
