package anthropic

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

// transformationsJSON is an input_transformations array with n entries of
// each given type:reason.
func transformationsJSON(counts [][3]any) string {
	var parts []string
	for _, c := range counts {
		for i := 0; i < c[2].(int); i++ {
			parts = append(parts, `{"type":"`+c[0].(string)+`","reason":"`+c[1].(string)+`","path":"messages.`+itoa(i)+`.content.0"}`)
		}
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

// Anthropic reports one transformation per dropped thinking block: on a long
// session the same value came back 139 times on one reply, and every reply
// stored all of them. Each value is stored once with how many times it
// occurred, so nothing is lost and the record no longer grows with the
// session.
func TestStream_InputTransformationsStoredOnceWithCounts(t *testing.T) {
	delta := transformationsJSON([][3]any{
		{"thinking_dropped", "prefix_binding_mismatch", 139},
		{"thinking_dropped", "model_binding_mismatch", 2},
		{"thinking_dropped", "not_a_known_reason", 5},
		{"thinking_mismatch_allowed", "organization_binding_mismatch", 1},
	})
	sse := "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"m1","model":"claude-x","usage":{"input_tokens":1,"output_tokens":0}}}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"input_transformations":` + delta + `,"usage":{"output_tokens":1}}` + "\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` + "\n\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sse)
	}))
	defer srv.Close()

	a := NewWithBaseURL("sk-ant-api03-test", srv.URL)
	ch, err := a.Stream(context.Background(), core.Request{Model: core.Model{ID: "claude-x"}, Messages: []core.Message{core.NewUserMessage("hi")}})
	if err != nil {
		t.Fatal(err)
	}
	var final *core.Message
	for ev := range ch {
		if ev.Type == core.ProviderEventDone {
			final = ev.Message
		}
	}
	if final == nil || final.ProviderSource == nil {
		t.Fatal("no final message with a provider source")
	}
	src := final.ProviderSource
	wantValues := []string{
		"thinking_dropped:prefix_binding_mismatch",
		"thinking_dropped:model_binding_mismatch",
		"thinking_mismatch_allowed:organization_binding_mismatch",
	}
	if !reflect.DeepEqual(src.InputTransformations, wantValues) {
		t.Errorf("input_transformations = %d values %v, want %v", len(src.InputTransformations), firstFew(src.InputTransformations), wantValues)
	}
	wantCounts := map[string]int{
		"thinking_dropped:prefix_binding_mismatch": 139,
		"thinking_dropped:model_binding_mismatch":  2,
	}
	if !reflect.DeepEqual(src.InputTransformationCounts, wantCounts) {
		t.Errorf("input_transformation_counts = %v, want %v", src.InputTransformationCounts, wantCounts)
	}
}

func firstFew(v []string) []string {
	if len(v) > 4 {
		return v[:4]
	}
	return v
}

// Transcripts saved before the counts existed repeat a value once per
// occurrence; they decode unchanged.
func TestProviderSource_ReadsRepeatedFormat(t *testing.T) {
	old := `{"kind":"anthropic","input_transformations":["thinking_dropped:prefix_binding_mismatch","thinking_dropped:prefix_binding_mismatch","thinking_dropped:model_binding_mismatch"]}`
	var src core.ProviderSource
	if err := json.Unmarshal([]byte(old), &src); err != nil {
		t.Fatal(err)
	}
	if len(src.InputTransformations) != 3 || src.InputTransformationCounts != nil {
		t.Fatalf("old record decoded as %+v", src)
	}
	again, err := json.Marshal(src)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != old {
		t.Errorf("old record re-encodes as %s, want it unchanged", again)
	}
}
