package compaction

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/provider/anthropic"
)

func turns(n int) []core.AgentMessage {
	var msgs []core.AgentMessage
	for i := 0; i < n; i++ {
		msgs = append(msgs,
			core.AgentMessage{Message: core.NewUserMessage(strings.Repeat("question ", 300))},
			core.AgentMessage{Message: core.Message{Role: "assistant", Content: []core.Content{core.TextContent(strings.Repeat("answer ", 300))}}})
	}
	return msgs
}

// The budget is checked on the body that leaves for the API: a model that
// cannot stop thinking gets room for it on top of the text, and the lowest
// effort; any other model keeps the text budget and thinking off.
func TestCompact_SummaryRequestBody(t *testing.T) {
	cases := []struct {
		model        string
		wantMax      float64
		wantThinking string
		wantEffort   any
	}{
		{"claude-opus-5-6", 24000, "adaptive", "low"},
		{"claude-sonnet-5-6", 24000, "adaptive", "low"},
		{"claude-fable-5-2", 24000, "adaptive", "low"},
		{"claude-sonnet-5-5", 8000, "between_tools", nil},
		{"claude-haiku-5-5", 8000, "disabled", nil},
	}
	for _, tc := range cases {
		t.Run(tc.model, func(t *testing.T) {
			var body map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				for _, e := range []string{
					`{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","content":[],"usage":{"input_tokens":1,"output_tokens":1}}}`,
					`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
					`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"## Goal\nship"}}`,
					`{"type":"content_block_stop","index":0}`,
					`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`,
					`{"type":"message_stop"}`,
				} {
					var ev struct{ Type string }
					_ = json.Unmarshal([]byte(e), &ev)
					_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, e)
				}
			}))
			defer srv.Close()

			model, ok := core.ResolveModel(tc.model)
			if !ok {
				t.Fatal("unknown model")
			}
			// The session's own level must not reach the summarizer.
			res, _, err := Compact(context.Background(), anthropic.NewWithBaseURL("test-key", srv.URL), model,
				core.StreamOptions{ThinkingLevel: "xhigh"}, turns(6), 9000, 4000,
				core.CompactionSettings{Enabled: true, ReserveTokens: 100, KeepRecent: 200}, "")
			if err != nil || res == nil {
				t.Fatalf("res=%v err=%v", res, err)
			}
			if body["max_tokens"] != tc.wantMax {
				t.Errorf("max_tokens = %v, want %v", body["max_tokens"], tc.wantMax)
			}
			thinking, _ := body["thinking"].(map[string]any)
			if thinking["type"] != tc.wantThinking {
				t.Errorf("thinking = %v, want %s", thinking, tc.wantThinking)
			}
			output, _ := body["output_config"].(map[string]any)
			if output["effort"] != tc.wantEffort {
				t.Errorf("effort = %v, want %v", output["effort"], tc.wantEffort)
			}
			if strings.Contains(res.Summary, CutOffNote) {
				t.Error("a finished summary must not carry the cut-off note")
			}
		})
	}
}

func TestCompact_CutOffSummarySaysSo(t *testing.T) {
	prov := &reportingProvider{report: func(*core.AppliedOutputCap) {}}
	settings := core.CompactionSettings{Enabled: true, ReserveTokens: 100, KeepRecent: 200}
	model := core.Model{ID: "m", MaxInput: 4000}
	res, msgs, err := Compact(context.Background(), prov, model, core.StreamOptions{}, turns(6), 9000, 4000, settings, "")
	if err != nil || res == nil {
		t.Fatalf("res=%v err=%v", res, err)
	}
	if !strings.HasPrefix(res.Summary, CutOffNote+"sum") {
		t.Errorf("summary = %q", res.Summary)
	}
	if got := msgs[0].Content[0].Text; got != res.Summary {
		t.Errorf("the adopted message must carry the note too, got %q", got)
	}

	// The note describes that summary only: the next one starts clean.
	var req core.Request
	next := &capturingProvider{response: "complete", capture: func(r core.Request) { req = r }}
	if _, _, err := Compact(context.Background(), next, model, core.StreamOptions{}, append(msgs, turns(6)...), 9000, 4000, settings, ""); err != nil {
		t.Fatal(err)
	}
	if prompt := userPromptText(t, req); !strings.Contains(prompt, "<previous_summary>\nsum") {
		t.Error("the previous summary must be merged without its cut-off note")
	}
}

// Room for thinking never costs recent context: these are the cuts made before
// the output cap and the summary reserve were separated.
func TestFindCutPoint_UnaffectedByThinkingRoom(t *testing.T) {
	settings := core.CompactionSettings{Enabled: true, ReserveTokens: 16384, KeepRecent: 20000}
	msgs := turns(60)
	for window, want := range map[int]int{32_000: 100, 200_000: 73, 1_000_000: 73} {
		if got := FindCutPoint(msgs, 100_000, window, settings); got != want {
			t.Errorf("window %d: cut = %d, want %d", window, got, want)
		}
	}
}
