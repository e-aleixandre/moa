package serve

import (
	"encoding/json"
	"testing"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

func TestBuildInitData_OmitsLegacyTasks(t *testing.T) {
	_, mgr, cancel := newTestServer(t)
	defer cancel()

	sess, err := mgr.CreateSession(CreateOpts{Title: "ws-init-no-tasks"})
	if err != nil {
		t.Fatal(err)
	}

	initData := buildInitData(sess, bus.StreamingAggregate{}, nil, "")
	if initData.Tasks != nil {
		t.Fatalf("InitData.Tasks = %#v, want nil (session tasks come from /api/sessions/{id}/tasks)", initData.Tasks)
	}
	raw, err := json.Marshal(initData)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if _, has := m["tasks"]; has {
		t.Fatalf("marshaled InitData unexpectedly contains \"tasks\" key")
	}

	if _, ok := wsEventFromBus(bus.TasksUpdated{Tasks: []tasks.Task{{ID: 1, Title: "x"}}}); ok {
		t.Fatalf("wsEventFromBus(bus.TasksUpdated) returned ok=true, want false")
	}
}
