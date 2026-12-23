package serve

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

// mcpStdioHelperEnv re-executes the test binary as a stdio MCP server. It names
// a file holding the behaviour, so it can change between two starts of moa.
const mcpStdioHelperEnv = "MOA_TEST_MCP_STDIO"

func serveMCPStdioHelper(modeFile string) {
	mode, _ := os.ReadFile(modeFile)
	switch string(mode) {
	case "serve":
		server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "relay", Version: "0.1"}, nil)
		sdkmcp.AddTool(server, &sdkmcp.Tool{Name: "mark_task_done", Description: "Marks the originating task done"},
			func(context.Context, *sdkmcp.CallToolRequest, struct{}) (*sdkmcp.CallToolResult, any, error) {
				return &sdkmcp.CallToolResult{}, nil, nil
			})
		_ = server.Run(context.Background(), &sdkmcp.StdioTransport{})
	case "mute": // never answers and ignores a closed stdin
		_ = os.WriteFile(modeFile+".started", nil, 0o600)
		time.Sleep(time.Minute)
	case "exit-on-eof": // never answers, leaves when stdin is closed
		_ = os.WriteFile(modeFile+".started", nil, 0o600)
		_, _ = io.Copy(io.Discard, os.Stdin)
	}
}

// Stopping moa while a restored session's server is still starting aborts the
// handshake. That is not a failed server: the session must keep its tools, or
// the next start rewrites its prompt cache.
func TestShutdownDuringMCPStartKeepsTools(t *testing.T) {
	for _, mode := range []string{"mute", "exit-on-eof"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("XDG_CACHE_HOME", t.TempDir())
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			modeFile := filepath.Join(t.TempDir(), "mode")
			setMode := func(m string) {
				if err := os.WriteFile(modeFile, []byte(m), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cfg := core.MoaConfig{
				DisableSandbox: true,
				MCPServers: map[string]core.MCPServer{
					"relay": {Command: exe, Env: map[string]string{mcpStdioHelperEnv: modeFile}},
				},
			}
			requests := make(chan core.Request, 4)
			respond := func(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
				requests <- req
				return simpleResponse("done"), nil
			}
			provider := newMockProvider(respond, respond)
			root, sessions := t.TempDir(), t.TempDir()
			start := func() (*Manager, context.CancelFunc) {
				ctx, cancel := context.WithCancel(context.Background())
				mgr := NewManager(ctx, ManagerConfig{
					ProviderFactory: func(core.Model) (core.Provider, error) { return provider, nil },
					DefaultModel:    core.Model{ID: "claude-haiku-4-5-20251001", Provider: "anthropic"},
					WorkspaceRoot:   root,
					MoaCfg:          cfg,
					ConfigLoader:    isolatedTestConfigLoader(t, cfg),
					SessionBaseDir:  sessions,
					SchedulePath:    filepath.Join(t.TempDir(), "schedules.json"),
				})
				t.Cleanup(cancel)
				return mgr, cancel
			}

			setMode("serve")
			mgr, _ := start()
			sess, err := mgr.CreateSession(CreateOpts{})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, _, err := mgr.Send(sess.ID, "first", nil, "", ""); err != nil {
				t.Fatal(err)
			}
			before := recvRequest(t, requests, 20*time.Second, "first request")
			if !requestHasTool(before, restoreRelayTool) {
				t.Fatalf("tools = %v, want the relay tool", toolNames(before.Tools))
			}
			mgr.Shutdown()
			sess.infra.mcpMgr.Close() // the process exit that would end the server

			setMode(mode)
			mgr, signal := start()
			resumed, err := mgr.ResumeSession(sess.ID)
			if err != nil {
				t.Fatal(err)
			}
			pollUntil(t, 10*time.Second, "server process started", func() bool {
				_, err := os.Stat(modeFile + ".started")
				return err == nil
			})
			// As `moa serve` stops: the signal cancels the manager's context and
			// Shutdown follows once HTTP has drained.
			signal()
			waitMCPSettled(t, resumed.infra.mcpMgr)
			time.Sleep(200 * time.Millisecond) // the failure's notification is asynchronous
			mgr.Shutdown()
			resumed.infra.mcpMgr.Close()

			saved, _, err := session.FindSession(sessions, sess.ID)
			if err != nil {
				t.Fatal(err)
			}
			if defs := mcpToolSeedFromMeta(saved.Metadata); len(defs["relay"]) != 1 {
				t.Fatalf("saved MCP tools = %+v, want the relay tool", defs)
			}
		})
	}
}
