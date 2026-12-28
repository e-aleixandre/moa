package serve

import (
	"net/http"
	"testing"
)

// Deleting a webhook takes its rules along, but only the ones the user was
// asked about. A client that does not say which keeps the old behavior.
func TestRemoteWebhookDeleteTakesOnlyConfirmedWatches(t *testing.T) {
	env, sink := newWatchEnv(t, newMockProvider(simpleResponseHandler("ok")))
	_, token := env.createToken(t, "Grok Bot")
	cs := env.client(t, token)
	hook := func() string {
		return decodeTool[remoteWebhookView](t, mustTool(t, cs, "watch", map[string]any{"action": "add_webhook", "name": "Routine", "url": sink.srv.URL + "/x"})).ID
	}
	watch := func(hookID string) string {
		return decodeTool[remoteWatchView](t, mustTool(t, cs, "watch", map[string]any{"action": "create", "events": []any{"session.done"}, "webhook_id": hookID})).ID
	}
	left := func() (hooks, watches int) {
		_, body := env.ownerAPI(t, "GET", "/api/remote-mcp", nil)
		st := decodeTool[remoteMCPStatus](t, string(body))
		return len(st.Webhooks), len(st.Watches)
	}
	del := func(path string, wantStatus, wantHooks, wantWatches int) {
		t.Helper()
		status, body := env.ownerAPI(t, "DELETE", "/api/remote-mcp/webhooks/"+path, nil)
		hooks, watches := left()
		if status != wantStatus || hooks != wantHooks || watches != wantWatches {
			t.Fatalf("%s: %d %s; left %d webhooks and %d watches", path, status, body, hooks, watches)
		}
	}

	a, other := hook(), hook()
	watch(other)
	seen, unseen := watch(a), watch(a)
	del(a+"?watches=", http.StatusConflict, 2, 3)
	del(a+"?watches="+seen, http.StatusConflict, 2, 3)
	// A rule already gone does not get in the way, nor does another webhook's.
	del(a+"?watches="+seen+","+unseen+",gone", http.StatusNoContent, 1, 1)

	del(other, http.StatusNoContent, 0, 0)

	del(hook()+"?watches=", http.StatusNoContent, 0, 0)
}
