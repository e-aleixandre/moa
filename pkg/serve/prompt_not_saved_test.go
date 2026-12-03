package serve

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// Review of #198: the scenario the provider-wait test used to cover (the
// store is broken before the prompt is sent) now fails before the provider
// call, visibly, and keeps the prompt in the live history.
func TestPromptThatCannotBeSavedIsNotSentAndSaysWhatToDo(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var calls atomic.Int32
	p := newMockProvider(func(c context.Context, r core.Request) (<-chan core.AssistantEvent, error) {
		calls.Add(1)
		return pricedResponse("an answer")(c, r)
	})
	mgr := newTestManager(t, ctx, p)
	sess, err := mgr.CreateSession(CreateOpts{Title: "blocked", Model: "haiku"})
	if err != nil {
		t.Fatal(err)
	}
	dir := sess.persister.store.Dir()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, []byte("blocked real store"), 0600); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Remove(dir); _ = os.MkdirAll(dir, 0700) }()
	if _, _, _, err := mgr.Send(sess.ID, "PROMPT-KEPT", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if !sess.runtime.WaitSettled(ctx) {
		t.Fatal("did not settle")
	}
	if calls.Load() != 0 {
		t.Fatalf("provider called %d times with an unsaved prompt", calls.Load())
	}
	info := sess.info()
	t.Logf("state=%s error=%q", sessState(sess), info.Error)
	if sessState(sess) != StateError || !strings.Contains(info.Error, "could not be saved") || !strings.Contains(info.Error, "send it again") {
		t.Errorf("failure not visible: state=%s error=%q", sessState(sess), info.Error)
	}
	if strings.Contains(info.Error, "/") {
		t.Errorf("the error shows an internal path: %q", info.Error)
	}
	found := false
	for _, m := range sess.History() {
		for _, c := range m.Content {
			if strings.Contains(c.Text, "PROMPT-KEPT") {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("the prompt vanished from the live history")
	}
}
