//go:build linux

package serve

import (
	"context"
	"testing"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/session"
)

// A keep-alive ping in an idle session is charged to the session's total but
// does not rewrite the transcript: on a large session that write is hundreds
// of MB for a fraction of a cent. The cost still reaches disk with the next
// save that happens anyway (here, closing the session).
func TestKeepAlivePingDoesNotRewriteTranscript(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr := newTestManager(t, ctx, newMockProvider(pricedResponse("an answer")))
	sess, err := mgr.CreateSession(CreateOpts{Title: "keepalive", Model: "haiku"})
	if err != nil {
		t.Fatal(err)
	}
	id := sess.ID
	dir := sess.persister.store.Dir()
	if _, _, _, err := mgr.Send(id, "hello", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	settleSaves(t, sess)
	before, _ := loadSaved(t, dir, id).Metadata[session.MetaSessionCostUSD].(float64)
	w := watchTranscriptWrites(t, dir, id)

	const ping = 0.25
	sess.runtime.Bus.Publish(bus.KeepAliveUsage{SessionID: id, CostUSD: ping})
	sess.runtime.Bus.Publish(bus.KeepAliveUsage{SessionID: id, CostUSD: ping})
	settleSaves(t, sess)
	if n := w.take(); n != 0 {
		t.Errorf("two keep-alive pings rewrote the transcript %d times, want 0", n)
	}

	if err := mgr.CloseSession(id); err != nil {
		t.Fatal(err)
	}
	if n := w.take(); n != 1 {
		t.Errorf("closing after keep-alive pings wrote %d times, want 1 (their cost is owed to disk)", n)
	}
	got, _ := loadSaved(t, dir, id).Metadata[session.MetaSessionCostUSD].(float64)
	if want := before + 2*ping; got < want-1e-9 || got > want+1e-9 {
		t.Errorf("saved session cost = %v, want %v (the turn plus both pings)", got, want)
	}
}

// Reopening a session that restores a permission mode, a path scope, extra
// allowed paths and a context limit writes nothing: those settings are
// applied before persistence is attached, and the header they rebuild is the
// one on disk. (Regression guard for the audit's "resume rewrites the
// transcript"; the rewrite it measured came from an instance whose config
// directory, and so allowed_paths, differed from the saved header.)
func TestResumeRestoringSettingsWritesNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr := newTestManager(t, ctx, newMockProvider(pricedResponse("an answer")))
	sess, err := mgr.CreateSession(CreateOpts{Title: "settings", Model: "haiku"})
	if err != nil {
		t.Fatal(err)
	}
	id := sess.ID
	dir := sess.persister.store.Dir()
	if _, _, _, err := mgr.Send(id, "hello", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	settleSaves(t, sess)
	for _, cmd := range []any{
		bus.SetPermissionMode{Mode: "ask"},
		bus.SetPathScope{Scope: "unrestricted"},
		bus.AddAllowedPath{Path: t.TempDir()},
		bus.SetCompactAt{Tokens: 150_000},
	} {
		if err := sess.runtime.Bus.Execute(cmd); err != nil {
			t.Fatalf("%T: %v", cmd, err)
		}
	}
	settleSaves(t, sess)
	if err := mgr.CloseSession(id); err != nil {
		t.Fatal(err)
	}
	saved := loadSaved(t, dir, id)
	if saved.Metadata["permission_mode"] != "ask" || saved.Metadata["path_scope"] != "unrestricted" || saved.Metadata[session.MetaCompactAt] == nil {
		t.Fatalf("settings did not reach disk: %v", saved.Metadata)
	}
	w := watchTranscriptWrites(t, dir, id)

	resumed, err := mgr.ResumeSession(id)
	if err != nil {
		t.Fatal(err)
	}
	settleSaves(t, resumed)
	if n := w.take(); n != 0 {
		t.Errorf("reopening rewrote the transcript %d times, want 0", n)
	}
	if err := mgr.CloseSession(id); err != nil {
		t.Fatal(err)
	}
	if n := w.take(); n != 0 {
		t.Errorf("closing the reopened, unchanged session rewrote the transcript %d times, want 0", n)
	}
}
