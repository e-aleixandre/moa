package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/internal/testenv"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/provider/acp"
	"github.com/e-aleixandre/moa/pkg/provider/acp/fakeacp"
	"github.com/e-aleixandre/moa/pkg/usage"
)

// The test binary doubles as a fake `agy` (see fakeacp).
func TestMain(m *testing.M) {
	if fakeacp.Active() {
		fakeacp.Serve()
		os.Exit(0)
	}
	os.Exit(testenv.Run(m))
}

// startFake points agy at the fake and isolates moa's config directory; it
// returns the wire log.
func startFake(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("MOA_AGY_BIN", exe)
	t.Setenv("FAKE_AGY", "1")
	t.Setenv("FAKE_AGY_LOG", dir+"/wire.log")
	t.Setenv("MOA_CONFIG_DIR", dir)
	return dir + "/wire.log"
}

func modelsPath() string { return filepath.Join(core.ConfigDir(), "antigravity-models.json") }

// Antigravity's profile on the wire: one worker per session when moa's MCP
// server is attached, its permission flag in yolo, and moa's context and
// eager MCP servers in its own _meta extension, not in the prompt.
func TestProfileUsesAgyFlagsAndMeta(t *testing.T) {
	wire := startFake(t)
	t.Setenv("FAKE_AGY_MODE", "plain")
	p := acp.New(Agent(), "test")
	t.Cleanup(p.Close)
	cwd := t.TempDir()
	p.CWD = func(string) string { return cwd }
	p.FullAccess = func(string) bool { return true }
	p.SessionSetup = func(id string) acp.SessionConfig {
		return acp.SessionConfig{
			MCPServers:   []acp.MCPServer{{Type: "http", Name: "moa", URL: "http://127.0.0.1:1/mcp/" + id, Headers: []acp.MCPHeader{{Name: "Authorization", Value: "Bearer tok"}}}},
			SystemPrompt: "Owner role.",
			ConfigDigest: "d1",
		}
	}
	req := core.Request{
		Model:    core.Model{ID: "agy.carbon", Provider: ProviderName},
		Messages: []core.Message{core.NewUserMessage("hi")},
		Options:  core.StreamOptions{PromptCacheKey: core.PromptCacheKey("s1")},
	}
	ch, err := p.Stream(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	for ev := range ch {
		if ev.Type == core.ProviderEventError {
			t.Fatal(ev.Error)
		}
	}
	b, _ := os.ReadFile(wire)
	w := string(b)
	if !strings.Contains(w, `{"argv":["acp","--process-per-session","--dangerously-skip-permissions"]}`) {
		t.Fatalf("argv:\n%s", w)
	}
	var newParams struct {
		Meta struct {
			Antigravity struct {
				Eager        []string `json:"eagerMcpServers"`
				SystemPrompt struct {
					Append string `json:"append"`
				} `json:"systemPrompt"`
			} `json:"antigravity"`
		} `json:"_meta"`
	}
	for _, line := range strings.Split(w, "\n") {
		var rpc struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal([]byte(line), &rpc) == nil && rpc.Method == "session/new" {
			_ = json.Unmarshal(rpc.Params, &newParams)
		}
	}
	got := newParams.Meta.Antigravity
	if !slices.Equal(got.Eager, []string{"moa"}) || !strings.HasPrefix(got.SystemPrompt.Append, "Owner role.") || !strings.Contains(got.SystemPrompt.Append, "`schedule`") {
		t.Fatalf("_meta.antigravity = %+v", got)
	}
	if strings.Contains(w, "moa_session_context") {
		t.Fatalf("context also went in the prompt:\n%s", w)
	}
}

// Gemini's quota comes from agy's /usage in print mode: used percent and
// renewal per window, 5h first; the Claude and GPT group only once used, and
// a signed-out agy is ErrSignedOut, not a failure.
func TestReadUsage(t *testing.T) {
	startFake(t)
	s, err := ReadUsage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, q := range s.Quotas {
		end := "-"
		if q.PeriodEnd != nil {
			end = q.PeriodEnd.UTC().Format(time.RFC3339)
		}
		got = append(got, fmt.Sprintf("%s %s %.0f%% %s", q.ID, q.Label, *q.Utilization, end))
	}
	want := []string{"gemini-5h  61% 2026-11-26T13:08:42Z", "gemini-weekly  16% 2026-12-03T08:08:42Z"}
	if !slices.Equal(got, want) {
		t.Errorf("quotas = %q, want %q", got, want)
	}

	t.Setenv("FAKE_AGY_USAGE", "3p")
	s, err = ReadUsage(context.Background())
	if err != nil || len(s.Quotas) != 4 || s.Quotas[2].Label != "Claude/GPT 5h" || s.Quotas[3].Label != "Claude/GPT week" {
		t.Errorf("with Claude/GPT used: %+v, %v", s, err)
	}

	t.Setenv("FAKE_AGY_USAGE", "signed_out")
	if _, err := ReadUsage(context.Background()); !errors.Is(err, usage.ErrSignedOut) {
		t.Errorf("signed out: %v", err)
	}

	t.Setenv("MOA_AGY_BIN", filepath.Join(t.TempDir(), "missing-agy"))
	if _, err := ReadUsage(context.Background()); !errors.Is(err, usage.ErrNotInstalled) {
		t.Errorf("not installed: %v", err)
	}
}
