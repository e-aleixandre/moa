package agent

import (
	"strings"
	"sync"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func steerIDs(items []core.SteerItem) string {
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	return strings.Join(ids, ",")
}

// A recall takes what was written (messages, owner messages, commands) and
// leaves incoming items queued in their order.
func TestClearAuthoredKeepsIncomingItemsInOrder(t *testing.T) {
	var q steerQueue
	for _, it := range []core.SteerItem{
		{ID: "ev", Custom: map[string]any{"source": "event"}},
		{ID: "u1"},
		{ID: "sched", Custom: map[string]any{"source": "event", "source_name": "tasks"}},
		{ID: "cmd", Command: "/compact", Text: "/compact"},
		{ID: "owner", Custom: map[string]any{"source": "owner"}},
		{ID: "rep", Custom: map[string]any{"source": "report"}},
	} {
		q.push(it)
	}
	if got := steerIDs(q.clearAuthored()); got != "u1,cmd,owner" {
		t.Fatalf("recalled = %q", got)
	}
	if got := steerIDs(q.snapshot()); got != "ev,sched,rep" {
		t.Fatalf("kept = %q", got)
	}
	if got := steerIDs(q.clearAuthored()); got != "" {
		t.Fatalf("second recall = %q, want nothing", got)
	}
}

// Concurrent producers and recalls never lose an incoming item.
func TestClearAuthoredRacesProducers(t *testing.T) {
	var q steerQueue
	var wg sync.WaitGroup
	n := steerBufferSize / 2
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < n; i++ {
			if !q.push(core.SteerItem{ID: "ev", Custom: map[string]any{"source": "event"}}) || !q.push(core.SteerItem{ID: "u"}) {
				t.Errorf("queue full")
			}
		}
	}()
	recalledUser := 0
	go func() {
		defer wg.Done()
		for i := 0; i < n; i++ {
			for _, it := range q.clearAuthored() {
				if it.IsIncoming() {
					t.Errorf("recall took an incoming item")
				}
				recalledUser++
			}
		}
	}()
	wg.Wait()
	for _, it := range q.clearAuthored() {
		_ = it
		recalledUser++
	}
	if q.len() != n || recalledUser != n {
		t.Fatalf("kept %d incoming, recalled %d user, want %d each", q.len(), recalledUser, n)
	}
}
