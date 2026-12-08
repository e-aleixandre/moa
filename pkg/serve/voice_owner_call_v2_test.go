package serve

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

// The owner-call redesign of 8/12 (decisions/llamada-owner-rediseno.md).

// v2OwnerWithReport makes the called session an owner whose PROJECT.md,
// latest 8,000-character report and a recently sent HTML file carry markers.
func v2OwnerWithReport(t *testing.T, f *vpFixture) (report string, artifactID string) {
	t.Helper()
	vpSeedOwnerBook(t, f, "PROJECT.md", "# Proyecto\nPROJECT-INDEX-MARKER")
	report = "REPORT-HEAD " + strings.Repeat("a", 3990) + " REPORT-MIDDLE " + strings.Repeat("b", 3980) + " REPORT-TAIL"
	if n := len([]rune(report)); n < 8000 {
		t.Fatalf("report is %d chars", n)
	}
	appendConversationTestMessage(f.sess, "u-ask", "user", "¿Qué propones?", nil)
	appendConversationTestMessage(f.sess, "a-report", "assistant", report, nil)
	html := filepath.Join(t.TempDir(), "informe.html")
	body := "<html><head><style>.x{color:red}</style><script>SCRIPT-NOISE()</script></head><body><h1>Informe</h1><p>HTML-FACT: 42 cartas sin datos.</p></body></html>"
	if err := os.WriteFile(html, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := f.sess.artifactStore.Upsert(html, session.ArtifactMeta{Name: "informe.html", Mime: "text/html; charset=utf-8", Size: int64(len(body))})
	if err != nil {
		t.Fatal(err)
	}
	return report, a.ID
}

func v2LiveBody(t *testing.T, f *vpFixture) string {
	t.Helper()
	requests, _, _ := f.up.snapshot()
	for _, r := range requests {
		if r.path == "/backend-api/wham/realtime/calls" {
			return string(r.body)
		}
	}
	t.Fatal("no ChatGPT call POST")
	return ""
}

// Gherkin 1: the Context Pack is ready before the audio opens, without
// queuing anything in the owner; it carries the report whole and the sent
// HTML as text, and both Live and the backend have it from t=0.
func TestVoiceOwnerCall_ContextPackBeforeAudio(t *testing.T) {
	limits := vpDefaultLimits()
	limits.briefChars = 12000
	f := vpNewFixtureWithLimits(t, "chatgpt-plan", limits)
	_, artifactID := v2OwnerWithReport(t, f)
	before := f.prov.calls.Load()
	c := f.call()
	p := f.up.peer(t, f.provider)

	packs := f.voiceText.distillInputs()
	if len(packs) != 1 {
		t.Fatalf("distill requests = %d, want 1 before the audio", len(packs))
	}
	for name, text := range map[string]string{"distill input": packs[0], "Live instructions": v2LiveBody(t, f)} {
		for _, want := range []string{"REPORT-HEAD", "REPORT-MIDDLE", "REPORT-TAIL", "HTML-FACT: 42 cartas", artifactID, "PROJECT-INDEX-MARKER"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
		for _, banned := range []string{"SCRIPT-NOISE", "characters truncated", "action=read"} {
			if strings.Contains(text, banned) {
				t.Errorf("%s carries %q", name, banned)
			}
		}
	}
	if f.prov.calls.Load() != before {
		t.Fatal("preparing the call ran the owner session")
	}
	p.tool(t, "first", "book_list", map[string]any{})
	p.result(t, "first")
	reqs := f.voiceText.backendRequests()
	if len(reqs) == 0 || !strings.Contains(vpMessageText(reqs[0].Messages[0]), "REPORT-MIDDLE") || !strings.Contains(vpMessageText(reqs[0].Messages[0]), "HTML-FACT") {
		t.Fatal("the backend's first message is not the Context Pack")
	}
	c.hangup()
	if len(f.records("brief")) != 0 {
		t.Fatal("a brief was queued in the owner")
	}
}

// A distilled brief is what Live starts with; the backend keeps the pack and
// the brief. A caller's own brief skips the distillation.
func TestVoiceOwnerCall_DistilledBriefReachesLiveAndBackend(t *testing.T) {
	f := vpNewFixture(t, "chatgpt-plan")
	v2OwnerWithReport(t, f)
	f.voiceText.distill = func(core.Request) (string, error) { return "DISTILLED-BRIEF: de qué hablamos…", nil }
	c := f.call()
	p := f.up.peer(t, f.provider)
	live := v2LiveBody(t, f)
	if !strings.Contains(live, "DISTILLED-BRIEF") || strings.Contains(live, "REPORT-MIDDLE") {
		t.Fatal("Live did not start with the distilled brief alone")
	}
	p.tool(t, "first", "book_list", map[string]any{})
	p.result(t, "first")
	seed := vpMessageText(f.voiceText.backendRequests()[0].Messages[0])
	if !strings.Contains(seed, "DISTILLED-BRIEF") || !strings.Contains(seed, "REPORT-MIDDLE") {
		t.Fatal("the backend seed lacks the brief or the pack")
	}
	c.hangup()
}

func TestRequestCallBriefRendersFourBlocks(t *testing.T) {
	got := requestCallBrief(map[string]any{"about": "A", "facts": "B", "decided": "C", "open": "D"})
	for _, want := range []string{"What we are talking about:\nA", "Facts and proposals from the material just seen:\nB", "Decisions already closed:\nC", "What is still to decide:\nD"} {
		if !strings.Contains(got, want) {
			t.Errorf("brief lacks %q:\n%s", want, got)
		}
	}
	if requestCallBrief(nil) != "" || requestCallBrief("text") != "" {
		t.Error("a missing brief rendered something")
	}
}

// Gherkin 2: the backend reads the book by search, the session's files and
// one message whole by id and offset; every request shares the call's cache
// key and the seed, and no later request repeats the call's opening context.
func TestVoiceOwnerCall_BackendToolsAndCache(t *testing.T) {
	f := vpNewFixture(t, "chatgpt-plan")
	_, artifactID := v2OwnerWithReport(t, f)
	vpSeedBookFile(t, f, "decisions/cellaria.md", "# Cellaria\nSEARCHABLE-DECISION sobre las cartas")
	c := f.call()
	p := f.up.peer(t, f.provider)

	p.tool(t, "search", "book_search", map[string]any{"query": "cellaria cartas"})
	if v := p.result(t, "search"); vpError(v) || !strings.Contains(vpJSON(v), "decisions/cellaria.md") {
		t.Fatalf("book_search: %v", v)
	}
	p.tool(t, "attachment", "read_attachment", map[string]any{"attachment_id": artifactID})
	if v := p.result(t, "attachment"); vpError(v) || !strings.Contains(vpJSON(v), "HTML-FACT") || strings.Contains(vpJSON(v), "SCRIPT-NOISE") {
		t.Fatalf("read_attachment: %v", v)
	}
	p.tool(t, "message", "read_session", map[string]any{"message_id": "a-report", "offset": 4000})
	v := p.result(t, "message")
	if vpError(v) || strings.Contains(vpJSON(v), "REPORT-HEAD") || !strings.Contains(vpJSON(v), "REPORT-TAIL") {
		t.Fatalf("read_session message_id/offset: %v", v)
	}
	callID := c.c.ID
	c.hangup()
	reqs := f.voiceText.backendRequests()
	if len(reqs) < 6 {
		t.Fatalf("backend requests = %d", len(reqs))
	}
	seed := vpMessageText(reqs[0].Messages[0])
	for i, r := range reqs {
		if r.Options.PromptCacheKey != "voice:"+callID {
			t.Fatalf("request %d cache key %q", i, r.Options.PromptCacheKey)
		}
		if vpMessageText(r.Messages[0]) != seed {
			t.Fatalf("request %d does not open with the same seed", i)
		}
		for j, m := range r.Messages[1:] {
			if strings.Contains(vpMessageText(m), "Called session:") {
				t.Fatalf("request %d message %d repeats the call context", i, j+1)
			}
		}
	}
}

func vpSeedBookFile(t *testing.T, f *vpFixture, path, content string) {
	t.Helper()
	ownerID, err := f.mgr.voiceBookOwner(f.sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, dir, err := f.mgr.ownerBookDir(ownerID)
	if err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(dir, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Gherkin 5: hanging up cancels a handoff in flight at once, so the backend
// is free and writes the minutes within their budget.
func TestVoiceOwnerCall_HangupCancelsHandoffAndWritesMinutes(t *testing.T) {
	limits := vpDefaultLimits()
	limits.minutes = 2 * time.Second
	f := vpNewFixtureWithLimits(t, "chatgpt-plan", limits)
	inFlight := make(chan struct{})
	var once sync.Once
	cancelled := make(chan struct{})
	f.voiceText.fallback = handoffOnceProvider(func(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
		if strings.Contains(vpLastUser(req), "BLOCK-HANDOFF") {
			once.Do(func() { close(inFlight) })
			<-ctx.Done()
			close(cancelled)
			return nil, ctx.Err()
		}
		return f.prov.Stream(ctx, req)
	})
	f.voiceText.scriptMinutes(map[string]any{"topics": []string{"TOPIC-CARTAS"}, "decided": []string{"DECIDED-AFTER-CANCEL"}, "passed": []string{}, "open": []string{}, "next_steps": []string{"NEXT-STEP-1"}})
	c := f.call()
	p := f.up.peer(t, f.provider)
	p.user(t, "u-block", "BLOCK-HANDOFF")
	p.delegate(t, "item-block", "BLOCK-HANDOFF")
	select {
	case <-inFlight:
	case <-time.After(vpDeadline):
		t.Fatal("handoff never reached the backend")
	}
	started := time.Now()
	c.hangup()
	select {
	case <-cancelled:
	default:
		t.Fatal("hangup did not cancel the handoff in flight")
	}
	if took := time.Since(started); took > limits.minutes+time.Second {
		t.Fatalf("hangup took %s", took)
	}
	minutes := vpJSON(f.records("minutes"))
	for _, want := range []string{"DECIDED-AFTER-CANCEL", "TOPIC-CARTAS", "NEXT-STEP-1", "Topics discussed", "Next steps"} {
		if !strings.Contains(minutes, want) {
			t.Errorf("minutes lack %q: %s", want, minutes)
		}
	}
}

// Gherkin 4 (server side): a barge-in drops the audio still queued towards
// the client before the interrupt goes out.
func TestVoiceClientDropAudioKeepsControls(t *testing.T) {
	cl := &voiceClient{limit: 1 << 20, wake: make(chan struct{}, 1)}
	cl.ctx, cl.cancel = context.WithCancel(context.Background())
	defer cl.cancel()
	cl.enqueue(voiceFrame{kind: websocket.MessageBinary, data: make([]byte, 4800)})
	cl.enqueue(voiceFrame{kind: websocket.MessageText, data: []byte(`{"type":"transcript"}`)})
	cl.enqueue(voiceFrame{kind: websocket.MessageBinary, data: make([]byte, 4800)})
	if dropped := cl.dropAudio(); dropped != 9600 {
		t.Fatalf("dropped %d bytes", dropped)
	}
	if len(cl.queue) != 1 || cl.queue[0].kind != websocket.MessageText || cl.audio != 0 || cl.backlogged() {
		t.Fatalf("queue after barge-in: %d frames, %d audio bytes", len(cl.queue), cl.audio)
	}
}
