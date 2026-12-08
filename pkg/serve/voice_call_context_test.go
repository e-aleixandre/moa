package serve

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/owner"
)

// Gherkin 3 (8/12): a free session answers ask_session inside the backend's
// own turn, so the backend integrates the answer instead of "I'll let you
// know"; nothing is injected later.
func TestVoiceHandoff_AskSessionAnswersInSameTurnWhenFree(t *testing.T) {
	f := vpNewFixture(t, "chatgpt-plan")
	f.voiceText.fallback = handoffOnceProvider(func(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
		if strings.Contains(vpLastUser(req), "<voice_question>") {
			return simpleResponse("API de consultas fijas y agregadas, SIN-IDENTIDADES-NI-DISTRIBUIDORES."), nil
		}
		return f.prov.Stream(ctx, req)
	})
	c := f.call()
	p := f.up.peer(t, f.provider)
	p.tool(t, "ask-topic", "ask_session", map[string]any{"question": "Topic context for Cellaria"})
	v := p.result(t, "ask-topic")
	if v["status"] != "answered" || !strings.Contains(vpJSON(v), "SIN-IDENTIDADES") {
		t.Fatalf("free session's answer not returned in the same turn: %v", v)
	}
	c.hangup()
	if log := f.log.String(); !strings.Contains(log, "voice answer returned") || strings.Contains(log, "voice answer injected") {
		t.Errorf("answer was not returned synchronously:\n%s", log)
	}
	if strings.Contains(f.log.String(), "SIN-IDENTIDADES") {
		t.Errorf("trace leaked call content")
	}
}

// Each handoff carries only what is new: the transcript since the previous
// answer and a session answer that arrived in between, once.
func TestVoiceHandoff_SendsOnlyTheDelta(t *testing.T) {
	f := vpNewFixture(t, "chatgpt-plan")
	c := f.call()
	p := f.up.peer(t, f.provider)
	p.user(t, "u-old", "OLD-UTTERANCE")
	p.tool(t, "first", "book_list", map[string]any{})
	p.result(t, "first")
	call := persistentCall(t, f, c)
	call.remember("answer", "Q-LATE", "LATE-ANSWER")
	p.user(t, "u-new", "NEW-UTTERANCE")
	p.tool(t, "second", "book_list", map[string]any{})
	p.result(t, "second")
	p.tool(t, "third", "book_list", map[string]any{})
	p.result(t, "third")
	c.hangup()
	var second, third string
	for _, in := range f.voiceText.backendInputs() {
		switch {
		case strings.Contains(in, "VP-BACKEND-CALL:second:END") && strings.Contains(in, "Latest request"):
			second = in
		case strings.Contains(in, "VP-BACKEND-CALL:third:END") && strings.Contains(in, "Latest request"):
			third = in
		}
	}
	if second == "" || third == "" {
		t.Fatalf("handoffs not seen")
	}
	transcript, _ := between(second, "<voice_call_transcript>", "</voice_call_transcript>")
	if strings.Contains(transcript, "OLD-UTTERANCE") || !strings.Contains(transcript, "NEW-UTTERANCE") {
		t.Errorf("second handoff did not send only the new transcript:\n%s", transcript)
	}
	if data, ok := between(second, "<voice_call_data>", "</voice_call_data>"); !ok || !strings.Contains(data, "LATE-ANSWER") || !strings.Contains(data, "not the owner's words") {
		t.Errorf("second handoff lost the answer that arrived in between:\n%s", second)
	}
	if strings.Contains(third, "LATE-ANSWER") || strings.Contains(third, "NEW-UTTERANCE") {
		t.Errorf("third handoff repeated what the backend already had:\n%s", third)
	}
}


func between(s, open, close string) (string, bool) {
	i := strings.Index(s, open)
	if i < 0 {
		return "", false
	}
	rest := s[i+len(open):]
	j := strings.Index(rest, close)
	if j < 0 {
		return "", false
	}
	return rest[:j], true
}

// vpSeedOwnerBook makes the called session an owner whose book holds path
// with content.
func vpSeedOwnerBook(t *testing.T, f *vpFixture, path, content string) {
	t.Helper()
	info, err := f.mgr.CreateOwner(CreateOwnerOpts{Root: t.TempDir(), Name: "Winerim"})
	if err != nil {
		t.Fatal(err)
	}
	f.sess, _ = f.mgr.Get(info.SessionID)
	store, err := owner.Default()
	if err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(store.BookDir(info.CodebaseKey), path)
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The delta block stays bounded: the newest items that fit, a re-read file
// replacing its older copy, and nothing already sent.
func TestVoiceCallDataKeepsNewestWithinBudget(t *testing.T) {
	c := &voiceCall{}
	for i := range voiceCallDataItems + 2 {
		c.remember("book", fmt.Sprintf("work/f%d.md", i), fmt.Sprintf("FILE-%d ", i)+strings.Repeat("x", voiceCallDataBookChar))
	}
	c.remember("book", "work/f7.md", "FILE-7-REREAD")
	data, upto := c.callData()
	if n := len([]rune(data)); n > voiceCallDataChars+500 {
		t.Fatalf("call data is %d chars", n)
	}
	if !strings.Contains(data, "FILE-7-REREAD") || strings.Contains(data, "FILE-7 ") || strings.Contains(data, "FILE-0 ") {
		t.Fatalf("newest file lost, or stale copy kept")
	}
	c.markDataSent(upto)
	if again, _ := c.callData(); again != "" {
		t.Fatalf("data already sent is sent again: %q", again)
	}
}
