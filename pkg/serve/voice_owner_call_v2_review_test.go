package serve

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// Fixes from the review of PR #227 (ea058c19).

func v2MinutesRequests(f *vpFixture) int {
	n := 0
	for _, r := range f.voiceText.backendRequests() {
		if _, minutes := vpBackendRequest(r); minutes {
			n++
		}
	}
	return n
}

// B1: a call the user never spoke in has nothing to minute. The backend,
// which holds the Context Pack, is not asked, and the owner is not woken.
func TestVoiceOwnerCall_SilentHangupWritesNoMinutes(t *testing.T) {
	f := vpNewFixture(t, "chatgpt-plan")
	v2OwnerWithReport(t, f)
	f.voiceText.scriptMinutes(map[string]any{"decided": []string{"INVENTED-FROM-PACK"}, "passed": []string{}, "open": []string{}})
	before := f.prov.calls.Load()
	c := f.call()
	f.up.peer(t, f.provider)
	c.hangup()
	if n := v2MinutesRequests(f); n != 0 {
		t.Fatalf("backend asked for minutes %d times in a silent call", n)
	}
	if strings.Contains(vpJSON(f.records("minutes")), "INVENTED-FROM-PACK") {
		t.Fatal("silent call recorded minutes")
	}
	vpStable(t, func() bool { return f.prov.calls.Load() == before }, "silent call woke the owner")
	if !strings.Contains(f.log.String(), "voice minutes skipped") {
		t.Error("skip not traced")
	}
}

// B1 control: once the user spoke, the minutes are asked for, and the request
// says they come from the call alone, never from the context before it.
func TestVoiceOwnerCall_MinutesComeOnlyFromTheCall(t *testing.T) {
	f := vpNewFixture(t, "chatgpt-plan")
	f.voiceText.scriptMinutes(map[string]any{"decided": []string{"SPOKEN-DECISION"}, "passed": []string{}, "open": []string{}})
	c := f.call()
	p := f.up.peer(t, f.provider)
	p.user(t, "u-1", "Decidimos lanzar el lunes")
	c.await("user transcript", func(v map[string]any) bool { return strings.Contains(vpJSON(v), "Decidimos lanzar el lunes") })
	c.hangup()
	if n := v2MinutesRequests(f); n == 0 {
		t.Fatal("minutes not asked after the user spoke")
	}
	var input string
	for _, r := range f.voiceText.backendRequests() {
		if _, minutes := vpBackendRequest(r); minutes {
			input = vpLastUser(r)
		}
	}
	for _, want := range []string{"from the transcript below only", "only from what was said in this call", "never from the context you were given before it"} {
		if !strings.Contains(input, want) {
			t.Errorf("minutes request lacks %q", want)
		}
	}
	if !strings.Contains(vpJSON(f.records("minutes")), "SPOKEN-DECISION") {
		t.Error("minutes not recorded")
	}
}

// M1: evicting an exchange keeps the session's answers in the ledger.
func TestVoiceBackendLedgerKeepsSessionAnswers(t *testing.T) {
	b := &voiceBackend{}
	b.recordAnswer("¿Qué API?", "ANSWER-KEPT-IN-LEDGER "+strings.Repeat("x", 3000))
	big := strings.Repeat("y", voiceBackendMessagesBytes/3)
	for range 4 {
		b.messages = append(b.messages, core.NewUserMessage(big), core.Message{Role: "assistant", Content: []core.Content{{Type: "text", Text: "ok"}}})
	}
	start := len(b.messages)
	if !b.fit(&start) || b.prefix == nil {
		t.Fatal("history did not compact")
	}
	if text := vpMessageText(*b.prefix); !strings.Contains(text, "ANSWER-KEPT-IN-LEDGER") || len(text) > voiceBackendLedgerBytes {
		t.Fatalf("ledger lost the answer or its bound: %d bytes", len(text))
	}
	for i := range 20 {
		b.recordAnswer("q", strings.Repeat("z", 2000)+string(rune('a'+i)))
	}
	if len(b.answers) == 0 || len(vpJSON(b.ledger())) > voiceBackendLedgerBytes {
		t.Fatal("ledger answers not bounded, newest kept")
	}
}

// M1: an asynchronous answer a handoff carried reaches the ledger too.
func TestVoiceHandoff_DeliveredAnswerReachesLedger(t *testing.T) {
	f := vpNewFixture(t, "chatgpt-plan")
	cl := f.call()
	c := persistentCall(t, f, cl)
	c.remember("answer", "Q-ASYNC", "ASYNC-ANSWER-LEDGER")
	testHandoff(c, context.Background(), "next")
	b := c.backendConversation()
	if !strings.Contains(strings.Join(b.answers, "\n"), "ASYNC-ANSWER-LEDGER") {
		t.Fatalf("ledger answers = %v", b.answers)
	}
	cl.hangup()
}

// M5: the brief comes before the pack in the seed, so a cut seed keeps it.
func TestVoiceSeedPutsBriefBeforePack(t *testing.T) {
	f := vpNewFixture(t, "chatgpt-plan")
	v2OwnerWithReport(t, f)
	f.voiceText.distill = func(core.Request) (string, error) { return "BRIEF-FIRST", nil }
	cl := f.call()
	f.up.peer(t, f.provider)
	c := persistentCall(t, f, cl)
	seed := vpMessageText(*c.backendConversation().seed)
	brief, pack := strings.Index(seed, "BRIEF-FIRST"), strings.Index(seed, "<voice_context_pack>")
	if brief < 0 || pack < 0 || brief > pack {
		t.Fatalf("brief at %d, pack at %d", brief, pack)
	}
	cl.hangup()
}

// v2BlockQuestion makes the session's answer to a voice question wait for
// release (or its run's cancellation).
func v2BlockQuestion(f *vpFixture, answer string) (asked chan struct{}, release chan struct{}) {
	asked, release = make(chan struct{}, 4), make(chan struct{})
	f.voiceText.fallback = handoffOnceProvider(func(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
		if strings.Contains(vpLastUser(req), "<voice_question>") {
			asked <- struct{}{}
			select {
			case <-release:
				return simpleResponse(answer), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return f.prov.Stream(ctx, req)
	})
	return asked, release
}

func v2ShortAskWait(t *testing.T, d time.Duration) {
	old := voiceAskWait
	voiceAskWait = d
	t.Cleanup(func() { voiceAskWait = old })
}

// M3: a busy session is not waited for; its answer arrives later.
func TestVoiceAskSession_BusySessionAnswersLater(t *testing.T) {
	v2ShortAskWait(t, 10*time.Second)
	f := vpNewFixture(t, "chatgpt-plan")
	busy, releaseBusy := make(chan struct{}), make(chan struct{})
	f.voiceText.fallback = handoffOnceProvider(func(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
		if strings.Contains(vpLastUser(req), "BUSY-RUN") {
			close(busy)
			select {
			case <-releaseBusy:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return simpleResponse("BUSY-ANSWER-LATE"), nil
		}
		return simpleResponse("BUSY-ANSWER-LATE"), nil
	})
	c := f.call()
	p := f.up.peer(t, f.provider)
	if _, _, _, err := f.mgr.Send(f.sess.ID, "BUSY-RUN", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	<-busy
	started := time.Now()
	p.tool(t, "ask-busy", "ask_session", map[string]any{"question": "¿Cuál es el plan?"})
	v := p.result(t, "ask-busy")
	if v["status"] != "asked" || time.Since(started) > 5*time.Second {
		t.Fatalf("busy session was waited for: %v after %s", v, time.Since(started))
	}
	close(releaseBusy)
	p.await(t, "late answer injected", func(v map[string]any) bool {
		return v["type"] == "session.context.append" && strings.Contains(vpJSON(v), "BUSY-ANSWER-LATE")
	})
	c.hangup()
}

// M3: an answer slower than the wait is not lost: it is injected later and
// reaches the backend with the next handoff, once.
func TestVoiceAskSession_AnswerAfterTimeoutArrivesLater(t *testing.T) {
	v2ShortAskWait(t, 300*time.Millisecond)
	f := vpNewFixture(t, "chatgpt-plan")
	asked, release := v2BlockQuestion(f, "SLOW-ANSWER-MARKER")
	c := f.call()
	p := f.up.peer(t, f.provider)
	p.tool(t, "ask-slow", "ask_session", map[string]any{"question": "¿Y el coste?"})
	<-asked
	if v := p.result(t, "ask-slow"); v["status"] != "asked" {
		t.Fatalf("slow answer: %v", v)
	}
	close(release)
	p.await(t, "slow answer injected", func(v map[string]any) bool {
		return v["type"] == "session.context.append" && strings.Contains(vpJSON(v), "SLOW-ANSWER-MARKER")
	})
	pollUntil(t, vpDeadline, "answer remembered", func() bool {
		s, _ := persistentCall(t, f, c).callData()
		return strings.Contains(s, "SLOW-ANSWER-MARKER")
	})
	p.tool(t, "after", "book_list", map[string]any{})
	p.result(t, "after")
	// Carried by the next handoff (each of its requests repeats its input),
	// by no other.
	carried := false
	for _, in := range f.voiceText.backendInputs() {
		if strings.Contains(in, "<voice_call_data>") && strings.Contains(in, "SLOW-ANSWER-MARKER") {
			if !strings.Contains(in, "VP-BACKEND-CALL:after:END") {
				t.Fatalf("slow answer carried by another handoff:\n%s", in)
			}
			carried = true
		}
	}
	if !carried {
		t.Fatal("slow answer never reached the backend")
	}
	c.hangup()
}

// M3: hanging up while the backend waits for an answer ends the wait at once
// and nothing reaches the ended call.
func TestVoiceAskSession_HangupDuringWait(t *testing.T) {
	v2ShortAskWait(t, 60*time.Second)
	f := vpNewFixture(t, "chatgpt-plan")
	asked, release := v2BlockQuestion(f, "ANSWER-AFTER-HANGUP")
	defer close(release)
	c := f.call()
	p := f.up.peer(t, f.provider)
	p.user(t, "u-1", "pregunta a la sesión")
	marker := f.voiceText.script("ask-wait", "ask_session", map[string]any{"question": "¿Cuándo?"})
	p.delegate(t, "item-wait", marker)
	<-asked
	started := time.Now()
	c.hangup()
	if took := time.Since(started); took > 20*time.Second {
		t.Fatalf("hangup waited %s for the answer", took)
	}
	for _, fr := range p.snapshot() {
		if strings.Contains(vpJSON(fr), "ANSWER-AFTER-HANGUP") {
			t.Fatal("answer reached the ended call")
		}
	}
}
