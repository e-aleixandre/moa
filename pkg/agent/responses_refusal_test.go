package agent

import (
	"context"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/provider/openai"
)

func TestResponsesRefusalWithPendingToolCallNeverRunsTool(t *testing.T) {
	sse := func(events ...string) string {
		return "data: " + strings.Join(events, "\n\ndata: ") + "\n\n"
	}
	const (
		callAdded = `{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"probe","arguments":""}}`
		usage     = `"usage":{"input_tokens":1000,"output_tokens":500,"total_tokens":1500}`
		refusal   = "I can't help with that."
	)
	cases := []struct{ name, body string }{
		{"incomplete call then refusal message", sse(
			callAdded,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"probe","arguments":"{","status":"incomplete"}}`,
			`{"type":"response.output_item.added","output_index":1,"item":{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"refusal","refusal":""}]}}`,
			`{"type":"response.output_item.done","output_index":1,"item":{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"refusal","refusal":"`+refusal+`"}],"status":"completed"}}`,
			`{"type":"response.completed","response":{"id":"resp_1","status":"completed",`+usage+`}}`,
		)},
		{"arguments done without status then refusal.done", sse(
			callAdded,
			`{"type":"response.function_call_arguments.done","item_id":"fc_1","output_index":0,"arguments":"{"}`,
			`{"type":"response.refusal.done","item_id":"msg_1","output_index":1,"content_index":0,"refusal":"`+refusal+`"}`,
			`{"type":"response.completed","response":{"id":"resp_1","status":"completed",`+usage+`}}`,
		)},
		{"refusal only in completed output", sse(
			callAdded,
			`{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"refusal","refusal":"`+refusal+`"}]}],`+usage+`}}`,
		)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()

			var executions atomic.Int32
			reg := core.NewRegistry()
			if err := reg.Register(core.Tool{
				Name:       "probe",
				Parameters: []byte(`{"type":"object"}`),
				Execute: func(context.Context, map[string]any, func(core.Result)) (core.Result, error) {
					executions.Add(1)
					return core.TextResult("ran"), nil
				},
			}); err != nil {
				t.Fatal(err)
			}
			model := core.Model{ID: "gpt-5.3-codex", Provider: "openai", Pricing: testPricing()}
			ag, err := New(AgentConfig{
				Provider: openai.NewWithBaseURL("synthetic-not-a-credential", server.URL),
				Model:    model,
				Tools:    reg,
				MaxTurns: 3,
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			msgs, runErr := ag.Run(ctx, "go")

			if runErr == nil || !strings.Contains(runErr.Error(), "model stopped (refusal)") {
				t.Fatalf("run error = %v, want model stopped (refusal)", runErr)
			}
			if got := requests.Load(); got != 1 {
				t.Errorf("HTTP requests = %d, want 1", got)
			}
			if got := executions.Load(); got != 0 {
				t.Errorf("tool executions = %d, want 0", got)
			}
			if want := testPricing().Cost(*testUsage()); math.Abs(ag.RunCost()-want) > 1e-12 {
				t.Errorf("RunCost = %v, want exactly one usage charge %v", ag.RunCost(), want)
			}

			if len(msgs) != 3 || msgs[1].Role != "assistant" || msgs[1].StopReason != "refusal" {
				t.Fatalf("expected user, refusal and tool result: %+v", msgs)
			}
			if blocks := msgs[1].Content; len(blocks) != 2 || blocks[0].ToolCallID != "call_1" || blocks[1].Text != refusal {
				t.Errorf("expected a partial call and exactly one refusal: %+v", blocks)
			}
			if result := msgs[2]; result.Role != "tool_result" || result.ToolCallID != "call_1" || !result.IsError {
				t.Fatalf("tool_result = %+v, want error result for call_1", result)
			}
		})
	}
}
