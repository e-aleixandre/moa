package serve

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
)

// Two agents of one session wait at once: every reader sees both, oldest first,
// and each answer settles its own.
func TestTwoWaitingPermissionsAreSeenAndAnsweredEach(t *testing.T) {
	env := newRemoteMCPEnv(t, newMockProvider(simpleResponseHandler("ok")))
	sess, err := env.mgr.CreateSession(CreateOpts{PermissionMode: "ask"})
	if err != nil {
		t.Fatal(err)
	}
	waiting := func() []bus.PendingPermissionInfo {
		return sess.runtime.Context().Approvals.PendingInfo().Permissions
	}
	allowed := map[string]chan bool{}
	var ids []string
	for _, command := range []string{"touch first", "touch second"} {
		done := make(chan bool, 1)
		allowed[command] = done
		go func() {
			done <- sess.runtime.Context().GetGate().Check(t.Context(), "bash", map[string]any{"command": command}) == nil
		}()
		n := len(ids) + 1
		pollUntil(t, 5*time.Second, "permission asked", func() bool { return len(waiting()) == n })
		ids = append(ids, waiting()[n-1].ID)
	}

	init := buildInitData(sess, bus.StreamingAggregate{}, nil, "")
	if init.PendingPermission == nil || init.PendingPermission.ID != ids[0] {
		t.Fatalf("pending_permission = %+v, want the oldest", init.PendingPermission)
	}
	var inInit, inForYou []string
	for _, p := range init.PendingPermissions {
		inInit = append(inInit, p.ID)
	}
	for _, item := range env.mgr.ForYou(t.Context()) {
		if item.Kind == "permission" {
			inForYou = append(inForYou, item.ID)
		}
	}
	if !slices.Equal(inInit, ids) || !slices.Equal(inForYou, ids) {
		t.Fatalf("init = %v, for you = %v, want %v", inInit, inForYou, ids)
	}

	// A remote client may answer any of them, not only the first.
	_, token := env.createToken(t, "Claude Code")
	cs := env.client(t, token)
	mustTool(t, cs, "resolve_permission", map[string]any{"action": "allow_always", "session_id": sess.ID, "permission_id": ids[1]})
	if !<-allowed["touch second"] {
		t.Fatal("the approved command was blocked")
	}

	path := "/api/sessions/" + sess.ID + "/permission"
	for name, body := range map[string]map[string]any{
		"answer":   {"id": ids[1], "approved": true},
		"add rule": {"id": ids[1], "action": "add_rule", "rule": "anything goes"},
	} {
		if status, out := env.ownerAPI(t, http.MethodPost, path, body); status != http.StatusConflict {
			t.Fatalf("late %s = %d %s, want 409", name, status, out)
		}
	}
	if got := waiting(); len(got) != 1 || got[0].ID != ids[0] {
		t.Fatalf("waiting = %+v, want only the first", got)
	}
	if status, out := env.ownerAPI(t, http.MethodPost, path, map[string]any{"id": ids[0], "approved": false}); status != http.StatusNoContent {
		t.Fatalf("answer = %d %s", status, out)
	}
	if <-allowed["touch first"] {
		t.Fatal("the denied command ran")
	}
}
