package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/provider/acp"
)

func TestStaleModelOnReopen(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		retry   bool
		wantErr string
	}{
		{"stale", true, ""},
		{"stale-key", false, "unknown model key foo: model not found"},
		{"stale-always", true, "unknown model key"},
		{"stale-restore-failed", false, "unknown model key"},
		{"stale-late", false, "unknown model key"},
		{"unknown", false, "unknown error"},
		{"stale-text", false, "unknown model key"},
		{"stale-thought", false, "unknown model key"},
		{"stale-tool", false, "unknown model key"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			wire := startFake(t)
			p := acp.New(Agent(), "test")
			t.Cleanup(p.Close)
			cwd := t.TempDir()
			p.CWD = func(string) string { return cwd }
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			req := core.Request{
				Model:    core.Model{ID: "agy.neon", Provider: ProviderName},
				Messages: []core.Message{core.NewUserMessage("first")},
				Options:  core.StreamOptions{PromptCacheKey: core.PromptCacheKey("thread"), ThinkingLevel: "high"},
			}
			run := func() (string, error) {
				ch, err := p.Stream(ctx, req)
				if err != nil {
					t.Fatal(err)
				}
				var text string
				for ev := range ch {
					switch ev.Type {
					case core.ProviderEventTextDelta:
						text += ev.Delta
					case core.ProviderEventError:
						return text, ev.Error
					}
				}
				return text, ctx.Err()
			}
			// Warm the catalog: discovery must not refresh the binding on reopen.
			t.Setenv("FAKE_AGY_MODE", "plain")
			if text, err := run(); err != nil || text != "reply" {
				t.Fatalf("first: %q, %v", text, err)
			}
			p.CloseSession("thread")
			if err := os.Truncate(wire, 0); err != nil {
				t.Fatal(err)
			}
			t.Setenv("FAKE_AGY_MODE", tc.mode)
			reopen := "session/load"
			if tc.mode == "stale-key" {
				reopen = "session/resume"
			} else {
				t.Setenv("FAKE_ACP_LOAD_MODEL", "neon")
			}
			req.Messages = append(req.Messages, core.NewUserMessage("second"))
			text, err := run()
			if tc.wantErr == "" {
				if err != nil || text != "reply" {
					t.Errorf("retry: %q, %v", text, err)
				}
			} else if !errors.Is(err, core.ErrNoAutoRetry) || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %v, want non-retriable %q", err, tc.wantErr)
			}
			b, err := os.ReadFile(wire)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
				var rpc struct {
					Method string
					Params struct {
						SessionID, ConfigID, Value string
						Prompt                     json.RawMessage
					}
				}
				if err := json.Unmarshal([]byte(line), &rpc); err != nil {
					t.Fatal(err)
				}
				if !strings.HasPrefix(rpc.Method, "session/") {
					continue
				}
				if rpc.Params.SessionID != "s1" {
					t.Fatalf("changed session: %s", line)
				}
				switch rpc.Method {
				case "session/prompt":
					got = append(got, string(rpc.Params.Prompt))
				case "session/set_config_option":
					got = append(got, rpc.Params.ConfigID+"="+rpc.Params.Value)
				default:
					got = append(got, rpc.Method)
				}
			}
			const second = `[{"text":"second","type":"text"}]`
			want := []string{reopen, second}
			if tc.retry || tc.mode == "stale-restore-failed" || tc.mode == "stale-late" {
				want = append(want, "model=carbon", "model=neon")
			}
			if tc.retry || tc.mode == "stale-late" {
				want = append(want, "thought=high")
			}
			if tc.retry {
				want = append(want, second)
			}
			if !slices.Equal(got, want) {
				t.Errorf("wire = %q, want %q", got, want)
			}
		})
	}
}
