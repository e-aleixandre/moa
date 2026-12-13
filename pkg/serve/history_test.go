package serve

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

func historyMessage(role, id string) core.AgentMessage {
	return core.WrapMessage(core.Message{Role: role, MsgID: id, Content: []core.Content{core.TextContent(id)}})
}

func TestHistoryPageConcatenatesFullTranscript(t *testing.T) {
	messages := make([]core.AgentMessage, 0, 23)
	for i := range 23 {
		messages = append(messages, historyMessage("user", fmt.Sprintf("m-%02d", i)))
	}
	before := ""
	var got []string
	for {
		page, next, more, ok := historyPage(messages, before, 5)
		if !ok {
			t.Fatal("page rejected")
		}
		pageIDs := make([]string, 0, len(page))
		for _, message := range page {
			pageIDs = append(pageIDs, message.MsgID)
		}
		got = append(pageIDs, got...)
		if !more {
			break
		}
		before = next
	}
	if len(got) != len(messages) {
		t.Fatalf("got %d messages, want %d: %v", len(got), len(messages), got)
	}
	for i, message := range messages {
		if got[i] != message.MsgID {
			t.Fatalf("message %d = %q, want %q", i, got[i], message.MsgID)
		}
	}
}

func TestHistoryPagesCrossCompactionMarker(t *testing.T) {
	tree := session.NewTree()
	tree.Append(session.Entry{Type: session.EntryMessage, Message: historyMessage("user", "before")})
	markerID := tree.Append(session.Entry{Type: session.EntryCompaction, Compaction: session.CompactionData{Summary: "kept context", TokensBefore: 12000}})
	tree.Append(session.Entry{Type: session.EntryMessage, Message: historyMessage("assistant", "after")})
	messages := tree.AllMessages()
	if messages[1].MsgID != markerID {
		t.Fatalf("compaction MsgID = %q, want entry ID %q", messages[1].MsgID, markerID)
	}
	page, cursor, more, ok := historyPage(messages, "", 1)
	if !ok || !more || len(page) != 1 || cursor != "after" {
		t.Fatalf("tail page=%#v cursor=%q more=%v ok=%v", page, cursor, more, ok)
	}
	page, cursor, more, ok = historyPage(messages, cursor, 1)
	if !ok || !more || len(page) != 1 || page[0].MsgID != markerID || cursor != markerID {
		t.Fatalf("marker page=%#v cursor=%q more=%v ok=%v", page, cursor, more, ok)
	}
	page, _, more, ok = historyPage(messages, cursor, 1)
	if !ok || more || len(page) != 1 || page[0].MsgID != "before" {
		t.Fatalf("prefix page=%#v more=%v ok=%v", page, more, ok)
	}
}

func TestHistoryPageIncludesAssistantBeforeParallelResults(t *testing.T) {
	messages := []core.AgentMessage{
		historyMessage("user", "u"), historyMessage("assistant", "call"),
		historyMessage("tool_result", "r1"), historyMessage("tool_result", "r2"),
		historyMessage("assistant", "after"),
	}
	page, _, _, ok := historyPage(messages, "after", 2)
	if !ok || len(page) != 3 {
		t.Fatalf("page = %#v, ok=%v, want assistant plus both results", page, ok)
	}
	if page[0].MsgID != "call" || page[0].Role != "assistant" {
		t.Fatalf("page begins with %#v, want call assistant", page[0])
	}
}

func TestHistoryPageBoundsHugeParallelToolResultRun(t *testing.T) {
	messages := []core.AgentMessage{historyMessage("user", "before"), historyMessage("assistant", "call")}
	for i := range initHistoryMaxMessages * 20 {
		messages = append(messages, historyMessage("tool_result", fmt.Sprintf("result-%d", i)))
	}
	page, _, _, ok := historyPage(messages, "", 1)
	if !ok {
		t.Fatal("page rejected")
	}
	if len(page) > initHistoryMaxMessages {
		t.Fatalf("page has %d messages, cap is %d", len(page), initHistoryMaxMessages)
	}
	if page[0].Role != "assistant" || page[0].MsgID != "call" {
		t.Fatalf("page starts with %#v, want the tool-call assistant", page[0])
	}
	if len(page) != initHistoryMaxMessages {
		t.Fatalf("page has %d messages, want cap %d", len(page), initHistoryMaxMessages)
	}
}

func TestHistoryPageAndInitBoundaryNeverBeginWithResult(t *testing.T) {
	messages := []core.AgentMessage{
		historyMessage("user", "before"), historyMessage("assistant", "call"),
		historyMessage("tool_result", "r1"), historyMessage("tool_result", "r2"), historyMessage("assistant", "tail"),
	}
	start := historyPageStart(messages, len(messages), 2)
	if start != 1 || messages[start].Role != "assistant" {
		t.Fatalf("init boundary start=%d message=%#v", start, messages[start])
	}
	page, _, _, ok := historyPage(messages, "tail", 2)
	if !ok || len(page) == 0 || page[0].Role != "assistant" || page[0].MsgID != "call" {
		t.Fatalf("page boundary invalid: %#v", page)
	}
}

func TestHistoryPageCursorGoneAndLegacyCursor(t *testing.T) {
	messages := []core.AgentMessage{historyMessage("user", "one")}
	if _, _, _, ok := historyPage(messages, "old-branch", 1); ok {
		t.Fatal("off-branch cursor accepted")
	}
	legacy := []core.AgentMessage{historyMessage("user", ""), historyMessage("user", "later")}
	page, next, more, ok := historyPage(legacy, "later", 1)
	if !ok || len(page) != 1 || more || next != "" {
		t.Fatalf("legacy page = %#v next=%q more=%v ok=%v", page, next, more, ok)
	}
}

func TestHistoryEndpointSavedAndMissing(t *testing.T) {
	mgr := newTestManager(t, context.Background(), newMockProvider())
	store, err := session.NewFileStore(mgr.sessionBaseDir, "saved-project")
	if err != nil {
		t.Fatal(err)
	}
	saved := store.Create()
	saved.Entries = []session.Entry{{ID: "entry", Type: session.EntryMessage, Message: historyMessage("user", "saved-message")}}
	saved.LeafID = "entry"
	if err := store.Save(saved); err != nil {
		t.Fatal(err)
	}
	handler := NewServer(mgr)
	for _, test := range []struct {
		path string
		code int
	}{
		{"/api/sessions/" + saved.ID + "/history", http.StatusOK},
		{"/api/sessions/missing/history", http.StatusNotFound},
		{"/api/sessions/" + saved.ID + "/history?before=off-branch", http.StatusGone},
	} {
		req := httptest.NewRequest(http.MethodGet, test.path, nil)
		req.Host = "localhost"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != test.code {
			t.Fatalf("GET %s = %d, want %d: %s", test.path, rec.Code, test.code, rec.Body.String())
		}
	}
}

func TestHistoryOmittedToolResults(t *testing.T) {
	for _, tc := range []struct {
		name         string
		count, bytes int
	}{
		{"messages", initHistoryMaxMessages + 2, 1},
		{"bytes", 20, historyContentMaxBytes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			messages := []core.AgentMessage{historyMessage("assistant", "batch")}
			body := strings.Repeat("x", tc.bytes)
			for i := range tc.count {
				id := fmt.Sprintf("call-%d", i)
				messages[0].Content = append(messages[0].Content, core.ToolCallContent(id, "read", nil))
				res := core.WrapMessage(core.NewToolResultMessage(id, "read", []core.Content{core.TextContent(body)}, i%2 == 0))
				res.MsgID = "result-" + id
				messages = append(messages, res)
			}
			messages[0].Content = append(messages[0].Content, core.ToolCallContent("live", "read", nil))
			messages[len(messages)-1].Custom = map[string]any{"rejected": true, "private": "private"}
			page, _, _, ok := historyPage(messages, "", 1)
			if !ok || len(page) >= len(messages) || len(page) > initHistoryMaxMessages || encodedHistorySize(page) > initHistoryMaxBytes {
				t.Fatalf("expected bounded page, got %d messages, %d bytes", len(page), encodedHistorySize(page))
			}
			got, _ := page[0].Custom["omitted_tool_results"].(map[string]string)
			if len(got) != len(messages)-len(page) {
				t.Fatalf("%d results cut but %d statuses (page: %d messages, %d bytes)", len(messages)-len(page), len(got), len(page), encodedHistorySize(page))
			}
			for _, msg := range messages[len(page):] {
				want := "done"
				if msg.Custom["rejected"] == true {
					want = "rejected"
				} else if msg.IsError {
					want = "error"
				}
				if got[msg.ToolCallID] != want {
					t.Errorf("%s: got %q, want %q", msg.ToolCallID, got[msg.ToolCallID], want)
				}
			}
			next, ok := historyAfter(messages, page[len(page)-1].MsgID, 1)
			if !ok || len(next.Messages) == 0 {
				t.Fatal("could not page into the split batch")
			}
			last := next.Messages[len(next.Messages)-1]
			if last.Custom["rejected"] != true || len(last.Custom) != 1 {
				t.Fatalf("loaded rejection: %v", last.Custom)
			}
			if messages[0].Custom != nil {
				t.Fatal("projection changed the transcript")
			}
		})
	}
}

func TestHistoryOmittedToolResultsAcrossInitAndBranch(t *testing.T) {
	call := historyMessage("assistant", "shared")
	call.Custom = map[string]any{"private": "do not project"}
	messages := []core.AgentMessage{call}
	for i := range initFullTailMaxMessages + 1 {
		id := fmt.Sprintf("tool-%d", i)
		messages[0].Content = append(messages[0].Content, core.ToolCallContent(id, "bash", nil))
		result := historyMessage("tool_result", "r-"+id)
		result.ToolCallID = id
		messages = append(messages, result)
	}
	tail, truncated := limitInitTail(messages)
	if !truncated || tail[0].Role != "tool_result" {
		t.Fatal("fixture did not split the run")
	}
	page, _, _, ok := historyPage(messages, tail[0].MsgID, 1)
	if !ok || len(page) != 2 {
		t.Fatalf("page size: %d", len(page))
	}
	statuses := page[0].Custom["omitted_tool_results"].(map[string]string)
	if len(statuses) != len(tail) || statuses[tail[0].ToolCallID] != "done" || len(page[0].Custom) != 1 || len(call.Custom) != 1 {
		t.Fatalf("projected custom: %v, original: %v", page[0].Custom, call.Custom)
	}
	// Rewind to the same assistant, then fork with the same provider IDs.
	if _, _, _, ok := historyPage(messages[:1], tail[0].MsgID, 1); ok {
		t.Fatal("accepted old cursor")
	}
	if page := historyWindow(messages[:1], 0, 1); len(page.Messages[0].Custom) != 0 {
		t.Fatal("rewind retained outcomes")
	}
	fork := append([]core.AgentMessage(nil), messages[:3]...)
	fork[2].IsError = true
	fork[2].MsgID = "other"
	page, _, _, _ = historyPage(fork, "other", 1)
	got := page[0].Custom["omitted_tool_results"].(map[string]string)
	if len(got) != 1 || got[fork[2].ToolCallID] != "error" || statuses[fork[2].ToolCallID] != "done" {
		t.Fatalf("mixed branch results: %v", got)
	}
}

func TestHistoryWindowAggregateResultLimit(t *testing.T) {
	call := historyMessage("assistant", "call")
	call.Content = []core.Content{core.ToolCallContent("a", "read", nil), core.ToolCallContent("b", "read", nil)}
	// Each message fits individually, but their sum forces a page break.
	call.Content = append(call.Content, core.TextContent(strings.Repeat("x", historyContentMaxBytes)))
	large := historyMessage("tool_result", "result")
	large.ToolCallID = "a"
	for range 15 {
		large.Content = append(large.Content, core.TextContent(strings.Repeat("x", historyContentMaxBytes)))
	}
	other := historyMessage("tool_result", "other")
	other.ToolCallID = "b"
	messages := []core.AgentMessage{historyMessage("user", "start"), call, large, historyMessage("assistant", "later"), other}
	around, _ := historyAround(messages, "call", 1)
	after, _ := historyAfter(messages, "start", 1)
	for _, page := range []historyResponse{around, after} {
		if len(page.Messages) != 1 || page.NextAfter != "call" {
			t.Fatalf("bad cursor %q", page.NextAfter)
		}
		got := page.Messages[0].Custom["omitted_tool_results"].(map[string]string)
		if len(got) != 1 || got["a"] != "done" {
			t.Fatalf("crossed turn: %v", got)
		}
		next, ok := historyAfter(messages, page.NextAfter, 1)
		if !ok || next.NextAfter != "result" || next.Messages[0].ToolCallID != "a" || encodedHistorySize(next.Messages) > initHistoryMaxBytes {
			t.Fatal("paged result lost cursor or identity")
		}
	}
}

func TestHistoryOmittedResultsKeepExactFitAssistant(t *testing.T) {
	batch := historyMessage("assistant", "batch")
	batch.Content = []core.Content{core.ToolCallContent("a", "read", nil)}
	result := historyMessage("tool_result", "r")
	result.ToolCallID = "a"
	result.IsError = true
	for _, overhead := range []int{0, 3} { // message budget; with array brackets and comma
		t.Run(fmt.Sprintf("array-overhead-%d", overhead), func(t *testing.T) {
			prefix := historyMessage("user", "prefix")
			for range 15 {
				prefix.Content = append(prefix.Content, core.TextContent(strings.Repeat("x", historyContentMaxBytes)))
			}
			prefix.Content[0].Text = "x"
			remaining := initHistoryMaxBytes - overhead - encodedMessageSize(prefix) - encodedMessageSize(batch)
			prefix.Content[0].Text += strings.Repeat("x", remaining)
			_, p := sanitizeHistoryMessage(prefix)
			_, b := sanitizeHistoryMessage(batch)
			if p+b+overhead != initHistoryMaxBytes {
				t.Fatalf("fixture size: %d", p+b+overhead)
			}
			page, before, more, ok := historyPage([]core.AgentMessage{prefix, batch, result}, "", 3)
			if !ok || len(page) != 2 || page[1].MsgID != "batch" {
				t.Fatalf("lost batch: len=%d before=%q more=%v", len(page), before, more)
			}
			got, _ := page[1].Custom["omitted_tool_results"].(map[string]string)
			if got["a"] != "error" {
				t.Fatalf("missing outcome: %v", got)
			}
		})
	}
}

func TestHistoryBeforeOversizedResultKeepsNextBatch(t *testing.T) {
	batchA := historyMessage("assistant", "batch-a")
	batchA.Content = []core.Content{core.ToolCallContent("a", "read", nil)}
	resultA := historyMessage("tool_result", "result-a")
	resultA.ToolCallID, resultA.IsError = "a", true
	for range 17 {
		resultA.Content = append(resultA.Content, core.TextContent(strings.Repeat("x", historyContentMaxBytes)))
	}
	batchB := historyMessage("assistant", "batch-b")
	batchB.Content = []core.Content{core.ToolCallContent("b", "read", nil)}
	resultB := historyMessage("tool_result", "result-b")
	resultB.ToolCallID = "b"
	messages := []core.AgentMessage{batchA, resultA, batchB, resultB, historyMessage("user", "anchor")}

	page, before, more, ok := historyPage(messages, "anchor", 4)
	if !ok || len(page) != 4 || before != "" || more {
		t.Fatalf("before anchor: len=%d next_before=%q has_more=%v ok=%v", len(page), before, more, ok)
	}
	for i, msg := range page {
		if msg.MsgID != messages[i].MsgID {
			t.Fatalf("row %d: got %q, want %q", i, msg.MsgID, messages[i].MsgID)
		}
	}
	marker := page[1]
	if marker.Role != "tool_result" || marker.ToolCallID != "a" || !marker.IsError || len(marker.Content) != 1 || marker.Content[0].Text != "[historic message too large to load on this device]" {
		t.Fatal("oversized result lost its marker, identity or error status")
	}
	if page[3].Content[0].Text != "result-b" || encodedHistorySize(page) > initHistoryMaxBytes {
		t.Fatal("expected the intact second result in a bounded page")
	}
}

func TestHistoryBeforeOversizedAssistantKeepsNextBatch(t *testing.T) {
	large := historyMessage("assistant", "large")
	for range 17 {
		large.Content = append(large.Content, core.TextContent(strings.Repeat("x", historyContentMaxBytes)))
	}
	batch := historyMessage("assistant", "batch-b")
	batch.Content = []core.Content{core.ToolCallContent("b", "read", nil)}
	result := historyMessage("tool_result", "result-b")
	result.ToolCallID = "b"
	messages := []core.AgentMessage{large, batch, result, historyMessage("user", "anchor")}

	page, before, more, ok := historyPage(messages, "anchor", 3)
	if !ok || len(page) != 3 || before != "" || more {
		t.Fatalf("before anchor: len=%d next_before=%q has_more=%v ok=%v", len(page), before, more, ok)
	}
	if page[0].Role != "assistant" || page[0].MsgID != "large" || len(page[0].Content) != 1 || page[0].Content[0].Text != "[historic message too large to load on this device]" {
		t.Fatal("oversized assistant lost its marker or identity")
	}
	if page[1].MsgID != "batch-b" || page[2].MsgID != "result-b" || encodedHistorySize(page) > initHistoryMaxBytes {
		t.Fatal("expected the intact second batch in a bounded page")
	}
}

func TestHistoryAroundResultAfterOversizedSibling(t *testing.T) {
	batch := historyMessage("assistant", "batch")
	batch.Content = []core.Content{core.ToolCallContent("a", "read", nil), core.ToolCallContent("b", "read", nil)}
	large := historyMessage("tool_result", "result-a")
	large.ToolCallID, large.IsError = "a", true
	for range 17 {
		large.Content = append(large.Content, core.TextContent(strings.Repeat("x", historyContentMaxBytes)))
	}
	result := historyMessage("tool_result", "result-b")
	result.ToolCallID = "b"
	messages := []core.AgentMessage{batch, large, result}

	page, ok := historyAround(messages, "result-b", 1)
	if !ok || len(page.Messages) != 3 || page.Messages[2].MsgID != "result-b" || page.HasNewer {
		t.Fatalf("around result-b: len=%d next_after=%q has_newer=%v ok=%v", len(page.Messages), page.NextAfter, page.HasNewer, ok)
	}
	marker := page.Messages[1]
	if marker.MsgID != "result-a" || marker.ToolCallID != "a" || !marker.IsError || len(marker.Content) != 1 || marker.Content[0].Text != "[historic message too large to load on this device]" {
		t.Fatal("oversized sibling lost its marker, identity or error status")
	}
}
