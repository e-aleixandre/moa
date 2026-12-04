package agent

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/prune"
)

// advertisedActions reads the action enum of the prune tool a request carried.
func advertisedActions(t *testing.T, req core.Request) []string {
	t.Helper()
	for _, s := range req.Tools {
		if s.Name != prune.ToolName {
			continue
		}
		var schema struct {
			Properties struct {
				Action struct {
					Enum []string `json:"enum"`
				} `json:"action"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(s.Parameters, &schema); err != nil {
			t.Fatal(err)
		}
		return schema.Properties.Action.Enum
	}
	t.Fatal("the prune request carries no prune tool")
	return nil
}

// Every action the tool's schema offers besides apply is free there, so a
// model that trusts the schema must not lose an attempt for using one. In
// production a "check" (offered, never implemented) burned the last attempt
// and sent a session to the fallback compaction.
func TestPrune_EveryAdvertisedActionIsHonoured(t *testing.T) {
	var actions []string
	prov := &pfProvider{normal: pfGrow}
	prov.prune = func(n int, req core.Request) *core.Message {
		if n == 1 {
			actions = advertisedActions(t, req)
		}
		var extra []string
		for _, a := range actions {
			if a != "apply" {
				extra = append(extra, a)
			}
		}
		if n <= len(extra) {
			return &core.Message{Role: "assistant", StopReason: "tool_use", Usage: &core.Usage{Input: 500, Output: 50},
				Content: []core.Content{core.ToolCallContent("prune-"+core.NewMsgID(), prune.ToolName, map[string]any{"action": extra[n-1], "folds": []any{map[string]any{"range": "R1", "note": pfNote}}})}}
		}
		return pfApply("R1", "R2", "R3", "R4")
	}
	f := newPF(t, true, prov)
	if err := f.send(t); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(actions, "apply") {
		t.Fatalf("schema actions %v", actions)
	}
	trims := f.eventsOf(core.AgentEventContextTrimmed)
	if len(trims) != 1 || trims[0].Prune == nil {
		t.Fatalf("no prune applied (actions %v, %d summaries)", actions, f.sum.count())
	}
	p := trims[0].Prune
	if p.Attempts != 1 || len(p.Rejections) != 0 {
		t.Fatalf("advertised actions %v cost attempts: attempts %d, rejections %v", actions, p.Attempts, p.Rejections)
	}
}
