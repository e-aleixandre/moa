package acp

import (
	"context"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestLoadReappliesModelAndThoughtLevel(t *testing.T) {
	for _, current := range []string{"carbon", "MODEL_PLACEHOLDER_M533", ""} {
		t.Run("current="+current, func(t *testing.T) {
			p, wire := startFake(t)
			t.Setenv("FAKE_ACP_LOAD_MODEL", current)
			t.Setenv("FAKE_AGY_MODE", "plain")
			old := core.NewUserMessage("old")
			saveACP("load", "saved")
			saveMark("load", messageKey(old))
			req := request("load", old, core.NewUserMessage("new"))
			req.Model.ID = "agy.neon"
			req.Options.ThinkingLevel = "high" // also the advertised default
			ch, err := p.Stream(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if _, text := drain(t, ch); text != "reply" {
				t.Fatalf("reply = %q", text)
			}
			calls := wireCalls(wire, "session/set_config_option")
			n := len(calls)
			if len(wireCalls(wire, "session/load")) != 1 || n < 2 ||
				string(calls[n-2]) != `{"configId":"model","sessionId":"saved","value":"neon"}` ||
				string(calls[n-1]) != `{"configId":"thought","sessionId":"saved","value":"high"}` ||
				strings.Contains(readWire(wire), `"value":"MODEL_PLACEHOLDER_`) || strings.Contains(readWire(wire), `"value":""`) {
				t.Fatalf("expected model then thinking, no invalid restore:\n%s", readWire(wire))
			}
		})
	}
}
