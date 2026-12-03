package anthropic

import (
	"encoding/json"
	"strings"
	"testing"
)

func BenchmarkStreamToolUseInputJSON(b *testing.B) {
	// Simulate a 64 KB write/edit tool call streamed in 64-byte input_json_delta chunks.
	payload := `{"path":"big.go","content":"` + strings.Repeat("a", 65536) + `"}`
	const chunkSize = 64
	chunks := make([]string, 0, len(payload)/chunkSize+1)
	for i := 0; i < len(payload); i += chunkSize {
		end := min(i+chunkSize, len(payload))
		delta, err := json.Marshal(struct {
			Index int `json:"index"`
			Delta struct {
				Type        string `json:"type"`
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
		}{
			Index: 0,
			Delta: struct {
				Type        string `json:"type"`
				PartialJSON string `json:"partial_json"`
			}{
				Type:        "input_json_delta",
				PartialJSON: payload[i:end],
			},
		})
		if err != nil {
			b.Fatal(err)
		}
		chunks = append(chunks, string(delta))
	}

	a := &Anthropic{}
	startJSON := `{"index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"write"}}`

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		state := &streamState{}
		a.handleContentBlockStart(startJSON, state)
		for _, c := range chunks {
			a.handleContentBlockDelta(c, state)
		}
		a.handleContentBlockStop(state)
	}
}
