package bus

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/permission"
)

// asker is a call waiting for its permission through the real gate and bridge.
type asker struct {
	id      string
	cancel  context.CancelFunc
	blocked chan bool
}

// askPermissions asks for each path in turn, so their order is known.
func askPermissions(t *testing.T, am *ApprovalManager, b EventBus, gate *permission.Gate, paths ...string) []asker {
	t.Helper()
	asked := make(chan PermissionRequested, len(paths))
	defer b.Subscribe(func(e PermissionRequested) { asked <- e })()
	out := make([]asker, 0, len(paths))
	for _, path := range paths {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		a := asker{cancel: cancel, blocked: make(chan bool, 1)}
		go func() { a.blocked <- gate.Check(ctx, "write", map[string]any{"path": path}) != nil }()
		select {
		case e := <-asked:
			a.id = e.ID
		case <-time.After(5 * time.Second):
			t.Fatal("permission never asked")
		}
		out = append(out, a)
	}
	return out
}

func newPermissionQueue(t *testing.T, paths ...string) (*ApprovalManager, EventBus, []asker) {
	t.Helper()
	am, b := newTestApprovalManager(t)
	gate := permission.New(permission.ModeAsk, permission.Config{})
	am.StartPermissionBridge(t.Context(), gate)
	return am, b, askPermissions(t, am, b, gate, paths...)
}

func waitingIDs(am *ApprovalManager) []string {
	var ids []string
	for _, p := range am.PendingInfo().Permissions {
		ids = append(ids, p.ID)
	}
	return ids
}

func TestPermissionIDsAreNotRepeatedAcrossSessionsOrRestarts(t *testing.T) {
	_, _, one := newPermissionQueue(t, "a")
	other, _, two := newPermissionQueue(t, "a")
	if one[0].id == two[0].id {
		t.Fatalf("two sessions asked under the same id %q", one[0].id)
	}
	if err := other.ResolvePermission(one[0].id, true, "", ""); !errors.Is(err, ErrPermissionNotPending) {
		t.Fatalf("another session's answer = %v, want ErrPermissionNotPending", err)
	}
	if !other.PermissionPending(two[0].id) {
		t.Fatal("another session's answer settled this one")
	}
}

func TestPendingPermissionsAreOldestFirst(t *testing.T) {
	am, _, asked := newPermissionQueue(t, "a", "b", "c", "d", "e")
	var want []string
	for _, a := range asked {
		want = append(want, a.id)
	}
	for len(want) > 0 {
		for range 20 { // a map is walked in a different order each time
			if got := waitingIDs(am); !slices.Equal(got, want) {
				t.Fatalf("waiting = %v, want %v", got, want)
			}
			if first := am.PendingInfo().Permission; first == nil || first.ID != want[0] {
				t.Fatalf("shown = %+v, want the oldest %s", first, want[0])
			}
		}
		if got := am.state.Current(); got != StatePermission {
			t.Fatalf("state with %d waiting = %s, want permission", len(want), got)
		}
		if err := am.ResolvePermission(want[0], true, "", ""); err != nil {
			t.Fatal(err)
		}
		want = want[1:]
	}
	if got := am.state.Current(); got != StateRunning {
		t.Fatalf("state with none waiting = %s, want running", got)
	}
}

// A subagent cancelled or timed out while it waits takes its request with it:
// first in line, it would hide the ones other agents still wait on.
func TestCancelledPermissionGivesWayToTheNext(t *testing.T) {
	am, b, asked := newPermissionQueue(t, "a", "b")
	resolved := make(chan string, 4)
	b.Subscribe(func(e PermissionResolved) { resolved <- e.ID })
	asked[0].cancel()
	select {
	case id := <-resolved:
		if id != asked[0].id {
			t.Fatalf("resolved %s, want the cancelled %s", id, asked[0].id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("clients never heard that the cancelled permission is gone")
	}
	if got := waitingIDs(am); !slices.Equal(got, []string{asked[1].id}) {
		t.Fatalf("waiting = %v, want only %s", got, asked[1].id)
	}
	if err := am.ResolvePermission(asked[0].id, true, "", ""); !errors.Is(err, ErrPermissionNotPending) {
		t.Fatalf("answer to the cancelled one = %v", err)
	}
	if got := am.state.Current(); got != StatePermission {
		t.Fatalf("state = %s, want permission while the other waits", got)
	}
	if err := am.ResolvePermission(asked[1].id, true, "", ""); err != nil {
		t.Fatal(err)
	}
	if blocked := <-asked[1].blocked; blocked {
		t.Fatal("the approved call was blocked")
	}
}

// Two devices answer the same request while another waits: one answer counts,
// and it is not taken for the next request.
func TestDoubleAnswerSettlesOnePermission(t *testing.T) {
	for range 50 {
		am, _, asked := newPermissionQueue(t, "a", "b")
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i, approved := range []bool{true, false} {
			wg.Go(func() { errs[i] = am.ResolvePermission(asked[0].id, approved, "", "") })
		}
		wg.Wait()
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("answers = %v, want exactly one accepted", errs)
		}
		if blocked := <-asked[0].blocked; blocked != (errs[1] == nil) {
			t.Fatalf("blocked = %v with answers %v", blocked, errs)
		}
		if !am.PermissionPending(asked[1].id) {
			t.Fatal("the second answer reached the next request")
		}
	}
}

// An answer that crosses the end of the run must not set the session running
// again: nothing would ever settle it.
func TestLateAnswerDoesNotReviveAnEndedRun(t *testing.T) {
	for range 200 {
		am, _, asked := newPermissionQueue(t, "a")
		var wg sync.WaitGroup
		wg.Go(func() { _ = am.ResolvePermission(asked[0].id, true, "", "") })
		wg.Go(func() { asked[0].cancel() })
		wg.Go(func() { _ = am.state.Transition(StateIdle) })
		wg.Wait()
		<-asked[0].blocked
		if got := am.state.Current(); got != StateIdle {
			t.Fatalf("state = %s after its run ended", got)
		}
	}
}
