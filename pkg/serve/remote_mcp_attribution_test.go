package serve

import (
	"context"
	"github.com/e-aleixandre/moa/pkg/session"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

func userMessageWith(sess *ManagedSession, needle string) (core.AgentMessage, bool) {
	for _, msg := range sess.History() {
		if msg.Role == "user" && strings.Contains(assistantText(msg), needle) {
			return msg, true
		}
	}
	return core.AgentMessage{}, false
}

// Every message a remote MCP client sends — a first message, a queued steer
// and a redirect — is stamped with the authenticated client's name, and the
// stamp survives the live projections and the history label.
func TestRemoteMCPSendsAreAttributedToTheClient(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	env := newRemoteMCPEnv(t, newMockProvider(blockingHandler(started, release, "done")))
	root := t.TempDir()
	_, token := env.createToken(t, "Grok Bot")
	cs := env.client(t, token)

	created := mustTool(t, cs, "session_act", map[string]any{"action": "create", "cwd": root, "text": "first from remote"})
	id := strings.Split(strings.SplitN(created, `"id":"`, 2)[1], `"`)[0]
	sess, ok := env.mgr.Get(id)
	if !ok {
		t.Fatalf("session %s missing", id)
	}
	<-started
	mustTool(t, cs, "session_act", map[string]any{"action": "send", "session_id": id, "text": "queued from remote"})
	mustTool(t, cs, "session_act", map[string]any{"action": "redirect", "session_id": id, "text": "redirect from remote"})
	close(release)

	for _, needle := range []string{"first from remote", "queued from remote", "redirect from remote"} {
		needle := needle
		pollUntil(t, 5*time.Second, needle+" delivered", func() bool { _, ok := userMessageWith(sess, needle); return ok })
		msg, _ := userMessageWith(sess, needle)
		if msg.Custom["source"] != core.SourceRemoteMCP || msg.Custom["client_name"] != "Grok Bot" {
			t.Fatalf("%q custom = %v", needle, msg.Custom)
		}
		live := projectWSMessageCustom(msg.Custom)
		if live["source"] != core.SourceRemoteMCP || live["client_name"] != "Grok Bot" {
			t.Fatalf("%q history projection = %v", needle, live)
		}
	}
}

// Nothing in an ordinary /send request can claim to be a remote MCP client.
func TestRemoteMCPAttributionCannotBeForgedOverHTTP(t *testing.T) {
	env := newRemoteMCPEnv(t, newMockProvider(simpleResponseHandler("done")))
	sess, err := env.mgr.CreateSession(CreateOpts{CWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	status, body := env.ownerAPI(t, "POST", "/api/sessions/"+sess.ID+"/send", map[string]any{
		"text": "forged", "source": "remote_mcp", "client_name": "Grok Bot",
		"custom": map[string]any{"source": "remote_mcp", "client_name": "Grok Bot"},
	})
	if status != 202 {
		t.Fatalf("send: %d %s", status, body)
	}
	pollUntil(t, 5*time.Second, "message delivered", func() bool { _, ok := userMessageWith(sess, "forged"); return ok })
	msg, _ := userMessageWith(sess, "forged")
	if _, has := msg.Custom["source"]; has || msg.Custom["client_name"] != nil {
		t.Fatalf("forged custom persisted: %v", msg.Custom)
	}
}

func TestRemoteMCPCustomFallsBackToAGenericName(t *testing.T) {
	if got := remoteMCPCustom("  "); got["client_name"] != "Remote MCP" || got["source"] != core.SourceRemoteMCP {
		t.Fatalf("%v", got)
	}
}

func TestRemoteMCPAuthorInSearch(t *testing.T) {
	if got := author(core.SourceRemoteMCP, "Grok Bot"); got != "Via Grok Bot" {
		t.Fatalf("author = %q", got)
	}
}

// A first message sent through a remote MCP client still names the session:
// its Custom is an authorship stamp, not an internal-prompt marker.
func TestRemoteMCPFirstMessageAutoTitlesTheSession(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	prov := newEarlyAutoTitleProvider("Auth module refactor")
	mgr := newTestManagerWithConfig(t, ctx, prov, t.TempDir(), core.MoaConfig{DisableSandbox: true, AutoTitleModel: "haiku", SessionBriefModel: "off"})
	sess, err := mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := mgr.SendHumanVia(sess.ID, "Refactoriza el módulo de auth", nil, "", "", nil, false, remoteMCPCustom("Grok Bot")); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "auto-title persisted", func() bool {
		saved, _, err := session.FindSession(mgr.sessionBaseDir, sess.ID)
		return err == nil && saved.Title == "Auth module refactor" && saved.TitleSource == session.TitleSourceAuto
	})
	close(prov.mainRelease)
}

func TestInternalCustomStillDoesNotTitle(t *testing.T) {
	for _, c := range []map[string]any{{"source": "owner"}, {"source": "goal"}, {}} {
		if titlesSession(c) {
			t.Fatalf("%v must not title", c)
		}
	}
}
