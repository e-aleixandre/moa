package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestDecodeSummaryPrefix_SkipsMCPToolsPreservesOtherMetadata(t *testing.T) {
	sess := Session{
		ID:      "0123456789abcdef01234567",
		Version: SessionVersion,
		Created: time.Now().UTC().Truncate(time.Second),
		Updated: time.Now().UTC().Truncate(time.Second),
		Title:   "MCP session",
		Metadata: map[string]any{
			"model":           "anthropic/claude-opus-4-6",
			MetaCWD:           "/tmp/proj",
			MetaKind:          KindOwner,
			MetaOwnerDetached: true,
			MetaMCPTools: map[string]any{
				"tools": []any{map[string]any{"name": "mcp__a__b", "description": "big"}},
			},
		},
		LeafID:  "e1",
		Entries: []Entry{{ID: "e1", Type: EntryMessage, Timestamp: time.Now().UTC()}},
	}
	raw, err := json.Marshal(&sess)
	if err != nil {
		t.Fatal(err)
	}
	sum, ok := decodeSummaryPrefix(bytes.NewReader(raw))
	if !ok {
		t.Fatalf("decodeSummaryPrefix returned ok=false")
	}
	if sum.ID != sess.ID || sum.Title != sess.Title {
		t.Fatalf("header mismatch: got %+v", sum)
	}
	if _, hasMCP := sum.Metadata[MetaMCPTools]; hasMCP {
		t.Fatalf("expected %q to be omitted from Summary.Metadata", MetaMCPTools)
	}
	if got, _ := sum.Metadata[MetaCWD].(string); got != "/tmp/proj" {
		t.Fatalf("cwd = %q, want /tmp/proj", got)
	}
	if got, _ := sum.Metadata[MetaKind].(string); got != KindOwner {
		t.Fatalf("kind = %q, want %q", got, KindOwner)
	}
	if !OwnerDetachedIn(sum.Metadata) {
		t.Fatalf("expected owner_detached=true to be preserved")
	}

	// Null metadata should also decode cleanly.
	nullMeta := `{"id":"0123456789abcdef01234567","version":2,"metadata":null,"entries":[]}`
	sumNull, ok := decodeSummaryPrefix(strings.NewReader(nullMeta))
	if !ok || sumNull.ID != sess.ID || sumNull.Metadata != nil {
		t.Fatalf("null metadata decode failed: ok=%v sum=%+v", ok, sumNull)
	}
}

func BenchmarkDecodeSummaryPrefix_WithMCPTools(b *testing.B) {
	// Realistic 65 KB mcp_tools payload (matching production sessions).
	tools := make([]map[string]any, 40)
	for i := range tools {
		tools[i] = map[string]any{
			"name":        fmt.Sprintf("mcp__server__tool_%02d", i),
			"description": strings.Repeat("Describes tool behavior and parameters. ", 15),
			"parameters":  strings.Repeat(`{"type":"object","properties":{"id":{"type":"string"}}}`, 15),
		}
	}
	sess := Session{
		ID:      "0123456789abcdef01234567",
		Version: SessionVersion,
		Created: time.Now().UTC(),
		Updated: time.Now().UTC(),
		Title:   "Benchmark session",
		Metadata: map[string]any{
			"model":      "anthropic/claude-opus-4-6",
			MetaCWD:      "/home/user/project",
			MetaKind:     "session",
			MetaMCPTools: map[string]any{"tools": tools},
		},
		LeafID: "e1",
		Entries: []Entry{
			{ID: "e1", Type: EntryMessage, Timestamp: time.Now().UTC()},
		},
	}
	raw, err := json.Marshal(&sess)
	if err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sum, ok := decodeSummaryPrefix(bytes.NewReader(raw))
		if !ok || sum.ID != sess.ID {
			b.Fatalf("decodeSummaryPrefix failed: ok=%v id=%q", ok, sum.ID)
		}
	}
}
