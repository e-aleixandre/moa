package serve

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/tool"
)

// The reference below is the conversation projection as it was before it was
// windowed: it projects every message up front. The windowed projection must
// answer exactly what this one answers, for every page, detail and read.

type refSnapshot struct {
	id, title   string
	messages    []ConversationMessage
	toolDetails map[string]conversationToolDetail
}

func refSafeConversationMessages(m *Manager, sessionID string, messages []core.AgentMessage) refSnapshot {
	out := make([]ConversationMessage, 0, len(messages))
	details := make(map[string]conversationToolDetail)
	results := make(map[string]core.AgentMessage)
	for _, msg := range messages {
		if msg.Role == "tool_result" && msg.ToolCallID != "" {
			if _, exists := results[msg.ToolCallID]; !exists {
				results[msg.ToolCallID] = msg
			}
		}
	}
	seenIDs := make(map[string]int, len(messages))
	for index, msg := range messages {
		voiceCall := msg.Custom["source"] == "voice_call"
		shown := msg.Role == "user" || msg.Role == "assistant" || (voiceCall && msg.Role == "session_event")
		if !shown || (isExtensionMessage(msg.Custom) && !voiceCall) {
			continue
		}
		id := msg.MsgID
		if id == "" {
			id = fmt.Sprintf("legacy-%d", index)
		}
		baseID := id
		if duplicate := seenIDs[baseID]; duplicate > 0 {
			id = fmt.Sprintf("%s~%d", baseID, duplicate)
		}
		seenIDs[baseID]++
		text, omitted, truncated := safeDisplayText(msg.Content)
		if shouldShowConversationMessage(msg.Role, text, omitted, msg.Content) {
			item := ConversationMessage{ID: id, Role: msg.Role, Text: text, Omitted: omitted, Truncated: truncated}
			if voiceCall {
				item.Source = "voice_call"
				item.CallID, _ = msg.Custom["call_id"].(string)
				item.Kind, _ = msg.Custom["kind"].(string)
				if item.Kind == "minutes" {
					item.Minutes = voiceMinutesFromCustom(msg.Custom)
				}
			}
			if truncated {
				item.full = fullDisplayText(msg.Content)
			}
			if msg.Timestamp > 0 {
				item.Timestamp = time.Unix(msg.Timestamp, 0).UTC()
			}
			for _, block := range msg.Content {
				if (block.Type == "image" || block.Type == "document") && block.AttachmentID != "" {
					item.Attachments = append(item.Attachments, m.attachmentDTOFromContent(sessionID, block))
				} else if block.Type != "text" && block.Type != "tool_call" {
					item.OmittedBlocks++
				}
			}
			out = append(out, item)
		}
		if msg.Role != "assistant" {
			continue
		}
		for blockIndex, block := range msg.Content {
			if block.Type != "tool_call" {
				continue
			}
			toolID := fmt.Sprintf("tool:%s:%d", id, blockIndex)
			action, rawTarget := conversationToolActivityRaw(block.ToolName, block.Arguments)
			toolItem := ConversationMessage{
				ID:        toolID,
				Role:      "tool",
				Tool:      block.ToolName,
				Action:    action,
				Target:    conversationToolText(rawTarget),
				Status:    "pending",
				Timestamp: conversationTimestamp(msg.Timestamp),
			}
			if toolItem.Target != rawTarget {
				toolItem.full = rawTarget
			}
			if result, found := results[block.ToolCallID]; found {
				toolItem.Status = conversationToolStatus(result)
				if result.Timestamp > 0 {
					toolItem.Timestamp = conversationTimestamp(result.Timestamp)
				}
				details[toolID] = conversationToolDetailFromResult(result)
				toolItem.PatchFiles, toolItem.PatchMore = tool.SummarizePatchFiles(result.Custom[core.CustomKeyPatchFiles])
			} else {
				details[toolID] = conversationToolDetail{}
			}
			out = append(out, toolItem)
		}
	}
	return refSnapshot{id: sessionID, title: "ref", messages: out, toolDetails: details}
}

func refConversationPage(messages []ConversationMessage, beforeID string, limit int) ([]ConversationMessage, string, bool, bool) {
	end := len(messages)
	if beforeID != "" {
		end = -1
		for i, message := range messages {
			if message.ID == beforeID {
				end = i
				break
			}
		}
		if end < 0 {
			return nil, "", false, false
		}
	}
	start := max(0, end-limit)
	page := make([]ConversationMessage, 0, end-start)
	for i := end - 1; i >= start; i-- {
		page = append(page, messages[i])
	}
	if start == 0 {
		return page, "", false, true
	}
	return page, messages[start].ID, true, true
}

func refReadSessionSnapshot(snapshot refSnapshot, opts sessionReadOptions) core.Result {
	if opts.messageID != "" {
		return refReadSessionMessage(snapshot, opts.messageID, opts.offset)
	}
	limit := opts.limit
	if limit <= 0 {
		limit = defaultSessionReadLimit
	}
	if limit > maxSessionReadLimit {
		limit = maxSessionReadLimit
	}
	var items []ConversationMessage
	for _, msg := range snapshot.messages {
		voiceRecord := msg.Role == "session_event" && msg.Source == "voice_call"
		if msg.Role == "user" || msg.Role == "assistant" || voiceRecord || (opts.tools && msg.Role == "tool") {
			items = append(items, msg)
		}
	}
	if len(items) == 0 {
		return core.TextResult("That session has said nothing yet.")
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s — %s\n\n", snapshot.id, snapshot.title)
	if total := len(items); total > limit {
		items = items[total-limit:]
		fmt.Fprintf(&sb, "[showing the last %d of %d messages; %d earlier ones are not shown — raise limit (max %d) to see more]\n\n",
			limit, total, total-limit, maxSessionReadLimit)
	}
	for _, msg := range items {
		how := fmt.Sprintf("read it whole with action=read, session_id=%s, message_id=%s", snapshot.id, msg.ID)
		if msg.Role == "tool" {
			fmt.Fprintf(&sb, "[%s] tool %s (%s): %s\n", msg.ID, msg.Tool, msg.Status, abridge(msg.fullText(), readToolHead, readToolTail, how))
			if output := snapshot.toolDetails[msg.ID].output; strings.TrimSpace(output) != "" {
				fmt.Fprintf(&sb, "  result: %s\n", abridge(output, readToolHead, readToolTail, how))
			}
			sb.WriteString("\n")
			continue
		}
		role := msg.Role
		if role == "session_event" {
			role = "voice call " + msg.Kind
		}
		fmt.Fprintf(&sb, "[%s] %s: %s\n\n", msg.ID, role, abridge(msg.fullText(), readMessageHead, readMessageTail, how))
	}
	return core.TextResult(sb.String())
}

func refReadSessionMessage(snapshot refSnapshot, messageID string, offset int) core.Result {
	var found *ConversationMessage
	for i := len(snapshot.messages) - 1; i >= 0; i-- {
		msg := snapshot.messages[i]
		if msg.ID == messageID || (messageID == lastMessageID && msg.Role == "assistant") {
			found = &snapshot.messages[i]
			break
		}
	}
	if found == nil {
		if messageID == lastMessageID {
			return core.TextResult("That session has no assistant message yet.")
		}
		return core.ErrorResult(fmt.Sprintf("message %s not found in session %s", messageID, snapshot.id))
	}
	text := found.fullText()
	label := found.Role
	if found.Role == "tool" {
		label = "tool " + found.Tool
		text = "arguments: " + text + "\n\nresult (" + found.Status + "):\n" + snapshot.toolDetails[found.ID].output
	}
	chunk, err := textChunk(text, offset, readChunkChars, func(next int) string {
		return fmt.Sprintf("Read on with action=read, session_id=%s, message_id=%s, offset=%d.", snapshot.id, found.ID, next)
	})
	if err != nil {
		return core.ErrorResult(err.Error())
	}
	return core.TextResult(fmt.Sprintf("%s — [%s] %s:\n\n%s", snapshot.id, found.ID, label, chunk))
}

// --- generated transcripts -------------------------------------------------

// edgeTexts are the display texts the visibility decision has to get right:
// empty, whitespace of every kind, whitespace that fills the whole 12 KB
// budget with text only after it, a cut in the middle of a rune, invalid UTF-8.
var edgeTexts = []string{
	"hello", "", " ", "  \n\t ", "\u00a0\u2003\u0085", " \t leading then text", "日本語 text", "é", "tab\there",
	"\x01\x02", "\x7f", "bad\xffutf8", "\xff\xfe", "  \xff then", " \xff\xffz",
	strings.Repeat("a", 13000),
	strings.Repeat(" ", maxConversationTextBytes) + "late text",
	strings.Repeat(" ", maxConversationTextBytes-1) + "x",
	strings.Repeat(" ", maxConversationTextBytes+500) + "x",
	strings.Repeat("\n", maxConversationTextBytes+1),
	strings.Repeat(" ", maxConversationTextBytes-1) + "é",
	strings.Repeat(" ", maxConversationTextBytes-2) + "日",
	strings.Repeat("é", 7000),
	strings.Repeat("ab ", 5000),
	strings.Repeat(" ", maxConversationTextBytes-3) + "ab\xff",
}

var edgeIDs = []string{"dup", "dup", "dup~1", "legacy-3", "legacy-7", "tool:dup:1", "tool:dup:0", "x", "x"}

// genText favors the short edge cases: the 12 KB ones make every page costly
// to compare and are needed only now and then.
func genText(rng *rand.Rand) string {
	for {
		text := edgeTexts[rng.Intn(len(edgeTexts))]
		if len(text) < 4000 || rng.Intn(8) == 0 {
			return text
		}
	}
}

func genContent(rng *rand.Rand, role string, attach bool) []core.Content {
	var content []core.Content
	for n := rng.Intn(4); n >= 0; n-- {
		switch rng.Intn(10) {
		case 0:
			content = append(content, core.ThinkingContent("thought"))
		case 1:
			content = append(content, core.Content{Type: "image", Data: "AAAA", MimeType: "image/png"})
		case 2:
			if attach {
				content = append(content, core.Content{Type: "image", AttachmentID: "att_0123456789abcdef01234567", AttachmentSize: 4, MimeType: "image/png", Filename: "a.png"})
				break
			}
			fallthrough
		case 3:
			if role == "assistant" {
				content = append(content, genToolCall(rng))
				break
			}
			fallthrough
		default:
			content = append(content, core.TextContent(genText(rng)))
		}
	}
	return content
}

func genToolCall(rng *rand.Rand) core.Content {
	id := fmt.Sprintf("call%d", rng.Intn(14))
	if rng.Intn(25) == 0 {
		id = ""
	}
	var name string
	var args map[string]any
	switch rng.Intn(8) {
	case 0:
		name, args = "bash", map[string]any{"command": "go test " + strings.Repeat("-run X ", rng.Intn(120))}
	case 1:
		name, args = "fetch_content", map[string]any{"url": "https://example.com/\xff"}
	case 2:
		name, args = "subagent", map[string]any{"task": "  " + strings.Repeat("é", rng.Intn(400))}
	case 3:
		name, args = "custom", map[string]any{"a": make(chan int), "b": 1, "c": []any{"x", 2.5}}
	case 4:
		name, args = "read", nil
	case 5:
		name, args = "write", map[string]any{"path": strings.Repeat("p", 600), "n": 3}
	default:
		name, args = "read", map[string]any{"path": "pkg/x.go", "flag": true}
	}
	return core.ToolCallContent(id, name, args)
}

func genMessage(rng *rand.Rand, i int, attach bool) core.AgentMessage {
	msg := core.AgentMessage{Message: core.Message{Timestamp: int64(1_700_000_000 + i)}}
	if rng.Intn(10) != 0 {
		msg.MsgID = fmt.Sprintf("m%d", i)
	}
	if rng.Intn(8) == 0 {
		msg.MsgID = edgeIDs[rng.Intn(len(edgeIDs))]
	}
	if rng.Intn(15) == 0 {
		msg.Timestamp = 0
	}
	switch rng.Intn(14) {
	case 0, 1, 2:
		msg.Role = "user"
		msg.Content = genContent(rng, "user", attach)
	case 3, 4, 5, 6:
		msg.Role = "assistant"
		msg.Content = genContent(rng, "assistant", attach)
	case 7:
		msg.Role = "assistant"
		msg.Content = []core.Content{core.ThinkingContent("only thinking")}
	case 8:
		msg.Role = "assistant"
		msg.Content = []core.Content{genToolCall(rng), genToolCall(rng)}
	case 9, 10:
		msg.Role = "tool_result"
		msg.ToolCallID = fmt.Sprintf("call%d", rng.Intn(14))
		msg.ToolName = "read"
		msg.IsError = rng.Intn(4) == 0
		for n := rng.Intn(3); n >= 0; n-- {
			msg.Content = append(msg.Content, core.TextContent([]string{"output", "bad\xffout", strings.Repeat("o", 3000), "  "}[rng.Intn(4)]))
		}
		switch rng.Intn(6) {
		case 0:
			msg.Custom = map[string]any{"rejected": true}
		case 1:
			msg.Custom = map[string]any{core.CustomKeyPatchFiles: []any{map[string]any{"path": "a.go", "add": 1, "del": 2, "diff": "@@"}}}
		}
	case 11:
		msg.Role = "session_event"
		msg.Content = []core.Content{core.TextContent("minutes text")}
		if rng.Intn(3) > 0 {
			msg.Custom = map[string]any{"source": "voice_call", "call_id": "c1", "kind": []string{"minutes", "brief", "relay"}[rng.Intn(3)],
				"minutes": map[string]any{"decided": []any{"d"}, "open": []any{"o"}}}
		}
	default:
		msg.Role = []string{"user", "assistant"}[rng.Intn(2)]
		msg.Content = genContent(rng, msg.Role, attach)
	}
	if msg.Role == "user" || msg.Role == "assistant" {
		switch rng.Intn(7) {
		case 0:
			msg.Custom = map[string]any{"shell": true}
		case 1:
			msg.Custom = map[string]any{"compaction_epoch": 2, "request_cost_usd": 0.1}
		case 2:
			msg.Custom = map[string]any{core.CustomKeyHumanSessionMentions: []any{"x"}}
		case 3:
			msg.Custom = map[string]any{"compaction_epoch": 1, "subagent": "x"}
		}
	}
	return msg
}

func genTranscript(seed int64, n int, attach bool) []core.AgentMessage {
	rng := rand.New(rand.NewSource(seed))
	out := make([]core.AgentMessage, n)
	for i := range out {
		out[i] = genMessage(rng, i, attach)
	}
	return out
}

// brief keeps a failure readable when an item holds a 12 KB text.
func brief(v any) string {
	s := fmt.Sprintf("%#v", v)
	if len(s) > 700 {
		s = s[:700] + "..."
	}
	return s
}

// --- comparisons -------------------------------------------------------------

func readOptionSets(ref refSnapshot) []sessionReadOptions {
	var sets []sessionReadOptions
	for _, tools := range []bool{false, true} {
		for _, limit := range []int{0, 1, 2, 5, 20, 60, 61, 1000} {
			sets = append(sets, sessionReadOptions{limit: limit, tools: tools})
		}
	}
	ids := []string{lastMessageID, "missing", "tool:nope:0"}
	for _, msg := range ref.messages {
		ids = append(ids, msg.ID)
	}
	for _, id := range ids {
		for _, offset := range []int{0, 7, 3000, 20000} {
			sets = append(sets, sessionReadOptions{messageID: id, offset: offset})
		}
	}
	return sets
}

func compareToRef(t *testing.T, m *Manager, label string, messages []core.AgentMessage, fullGrid bool) {
	t.Helper()
	const sessionID = "0123456789abcdef"
	ref := refSafeConversationMessages(m, sessionID, messages)
	items := m.indexConversation(sessionID, messages)
	snap := conversationSnapshot{id: sessionID, title: "ref", items: items}

	if items.len() != len(ref.messages) {
		t.Fatalf("%s: %d items, reference has %d", label, items.len(), len(ref.messages))
	}
	for i := range ref.messages {
		if got := items.message(i); !reflect.DeepEqual(got, ref.messages[i]) {
			t.Fatalf("%s: item %d = %s, want %s", label, i, brief(got), brief(ref.messages[i]))
		}
	}

	beforeIDs := []string{"", "no-such-item"}
	for _, msg := range ref.messages {
		beforeIDs = append(beforeIDs, msg.ID)
	}
	limits := []int{1, 2, 3, 7, 50, 99, 100}
	if fullGrid {
		limits = limits[:0]
		for limit := 1; limit <= maxConversationPageSize; limit++ {
			limits = append(limits, limit)
		}
	}
	for _, beforeID := range beforeIDs {
		for _, limit := range limits {
			wantPage, wantNext, wantMore, wantOK := refConversationPage(ref.messages, beforeID, limit)
			gotPage, gotNext, gotMore, gotOK := items.page(beforeID, limit)
			if !reflect.DeepEqual(gotPage, wantPage) || gotNext != wantNext || gotMore != wantMore || gotOK != wantOK {
				t.Fatalf("%s: page(before=%q, limit=%d) = %s %q %v %v, want %s %q %v %v", label, beforeID, limit, brief(gotPage), gotNext, gotMore, gotOK, brief(wantPage), wantNext, wantMore, wantOK)
			}
		}
	}

	probe := []string{"missing", "tool:missing:0"}
	for _, msg := range ref.messages {
		probe = append(probe, msg.ID)
	}
	for id := range ref.toolDetails {
		probe = append(probe, id)
	}
	for _, id := range probe {
		want, wantOK := ref.toolDetails[id]
		got, gotOK := items.toolDetail(id)
		if gotOK != wantOK || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: toolDetail(%q) = %s %v, want %s %v", label, id, brief(got), gotOK, brief(want), wantOK)
		}
	}

	for _, opts := range readOptionSets(ref) {
		want := refReadSessionSnapshot(ref, opts)
		got := readSessionSnapshot(snap, opts)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: read %+v differs:\n got: %s\nwant: %s", label, opts, brief(got), brief(want))
		}
	}
}

func TestConversationWindowMatchesFullProjection(t *testing.T) {
	m := newTestManager(t, context.Background(), newMockProvider())
	for seed := int64(1); seed <= 30; seed++ {
		n := 25 + int(seed)*2
		// Every limit against every cursor is the exhaustive grid; it is
		// quadratic, so only some transcripts get it.
		compareToRef(t, m, fmt.Sprintf("seed %d", seed), genTranscript(seed, n, seed%2 == 0), seed%15 == 0)
	}
}

// Hand-built transcripts for the cases the generator can only hit by chance.
func TestConversationWindowMatchesFullProjectionEdgeCases(t *testing.T) {
	m := newTestManager(t, context.Background(), newMockProvider())
	text := func(id, role string, texts ...string) core.AgentMessage {
		msg := core.AgentMessage{Message: core.Message{MsgID: id, Role: role, Timestamp: 1_700_000_000}}
		for _, s := range texts {
			msg.Content = append(msg.Content, core.TextContent(s))
		}
		return msg
	}
	call := func(id, role, callID string, extra ...core.Content) core.AgentMessage {
		msg := text(id, role)
		msg.Content = append(msg.Content, core.ToolCallContent(callID, "read", map[string]any{"path": "a"}))
		msg.Content = append(msg.Content, extra...)
		return msg
	}
	result := func(id, callID, out string) core.AgentMessage {
		msg := core.WrapMessage(core.NewToolResultMessage(callID, "read", []core.Content{core.TextContent(out)}, false))
		msg.MsgID = id
		msg.Timestamp = 1_700_000_100
		return msg
	}
	late := strings.Repeat(" ", maxConversationTextBytes) + "late"
	transcripts := map[string][]core.AgentMessage{
		"empty": nil,
		"duplicate message ids": {
			text("a", "user", "one"), text("a", "assistant", "two"), text("a", "user", "three"), text("a~1", "user", "four"),
			call("a", "assistant", "c1"), result("r", "c1", "x"),
		},
		"legacy messages without ids": {
			text("", "user", "one"), text("", "assistant", "two"), text("legacy-0", "user", "clash"), call("", "assistant", "c1"),
		},
		"tool call without result": {call("a", "assistant", "orphan")},
		"duplicated results, first wins": {
			call("a", "assistant", "c1"), result("r1", "c1", "first"), result("r2", "c1", "second"),
		},
		"result before its call": {result("r1", "c1", "early"), call("a", "assistant", "c1")},
		"whitespace then late text beyond the budget": {
			text("a", "user", late), text("b", "assistant", late, "visible"), text("c", "user", "  ", "visible"),
			text("d", "assistant", strings.Repeat(" ", maxConversationTextBytes-1), "x"),
			text("e", "user", "\u00a0\u2003\u0085"), text("f", "user", " \u00a0", "ok"),
		},
		"thinking-only and tool-call-only assistants": {
			{Message: core.Message{MsgID: "t", Role: "assistant", Content: []core.Content{core.ThinkingContent("hm")}}},
			call("c", "assistant", "c1"),
			{Message: core.Message{MsgID: "u", Role: "assistant", Content: []core.Content{core.ThinkingContent("hm"), core.TextContent(" ")}}},
			{Message: core.Message{MsgID: "v", Role: "user", Content: []core.Content{{Type: "image", Data: "x"}}}},
		},
		"attachments": {
			{Message: core.Message{MsgID: "img", Role: "user", Content: []core.Content{{Type: "image", AttachmentID: "att_0123456789abcdef01234567", AttachmentSize: 1, Filename: "a.png"}}}},
			{Message: core.Message{MsgID: "doc", Role: "user", Content: []core.Content{core.TextContent(" "), {Type: "document", AttachmentID: "att_fedcba9876543210fedcba98"}, {Type: "image"}}}},
		},
		"voice call minutes and extensions": {
			{Message: core.Message{MsgID: "v1", Role: "session_event", Content: []core.Content{core.TextContent("minutes")}},
				Custom: map[string]any{"source": "voice_call", "call_id": "c", "kind": "minutes", "minutes": map[string]any{"decided": []any{"x"}}}},
			{Message: core.Message{MsgID: "v2", Role: "session_event", Content: []core.Content{core.TextContent("other")}}},
			{Message: core.Message{MsgID: "v3", Role: "user", Content: []core.Content{core.TextContent("voice user")}}, Custom: map[string]any{"source": "voice_call", "kind": "relay"}},
			{Message: core.Message{MsgID: "e1", Role: "user", Content: []core.Content{core.TextContent("shell")}}, Custom: map[string]any{"shell": true}},
			{Message: core.Message{MsgID: "e2", Role: "assistant", Content: []core.Content{core.TextContent("reply")}}, Custom: map[string]any{"compaction_epoch": 3, "request_cost_usd": 0.5, core.CustomKeyHumanSessionMentions: []any{"s"}}},
			{Message: core.Message{MsgID: "e3", Role: "assistant", Content: []core.Content{core.TextContent("reply"), core.ToolCallContent("c9", "bash", map[string]any{"command": "ls"})}}, Custom: map[string]any{"compaction_epoch": 3, "extra": 1}},
		},
		"invalid utf8": {
			text("a", "user", "bad\xffutf8"), text("b", "assistant", "\xff"), text("c", "user", strings.Repeat("x", maxConversationTextBytes-1)+"é"),
			{Message: core.Message{MsgID: "d", Role: "assistant", Content: []core.Content{core.ToolCallContent("c1", "bash", map[string]any{"command": "echo \xff"})}}},
			result("r", "c1", "out\xff"),
		},
	}
	for name, messages := range transcripts {
		compareToRef(t, m, name, messages, true)
	}
}

// End to end: a live session, the real routes, byte for byte against the
// reference projection of the very same messages.
func TestConversationWindowLiveSessionMatchesFullProjection(t *testing.T) {
	m := newTestManager(t, context.Background(), newMockProvider())
	sess, err := m.CreateSession(CreateOpts{Title: "live"})
	if err != nil {
		t.Fatal(err)
	}
	for i, msg := range genTranscript(7, 160, true) {
		if msg.MsgID == "" || strings.ContainsAny(msg.MsgID, "dxl") {
			msg.MsgID = fmt.Sprintf("u%d", i)
		}
		sess.runtime.Context().Tree.Append(session.Entry{Type: session.EntryMessage, Message: msg})
	}
	live, err := bus.QueryTyped[bus.GetDisplayMessages, []core.AgentMessage](sess.runtime.Bus, bus.GetDisplayMessages{})
	if err != nil {
		t.Fatal(err)
	}
	ref := refSafeConversationMessages(m, sess.ID, live)
	ref.title = sess.title()
	if len(ref.messages) < 60 {
		t.Fatalf("generated transcript is too short: %d items", len(ref.messages))
	}
	handler := NewServer(m)
	get := func(query string) (int, []byte) {
		req := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sess.ID+"/messages?"+query, nil)
		req.Host = "localhost"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code, rec.Body.Bytes()
	}
	encode := func(v any) []byte {
		var b bytes.Buffer
		if err := json.NewEncoder(&b).Encode(v); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}

	leaf := sess.runtime.Context().Tree.LeafID()
	for _, limit := range []int{0, 1, 7, 50, 100} {
		before := ""
		for {
			query := url.Values{}
			if limit > 0 {
				query.Set("limit", fmt.Sprint(limit))
			}
			if before != "" {
				query.Set("cursor", before)
			}
			effective := limit
			if effective == 0 {
				effective = defaultConversationPageSize
			}
			beforeID := ""
			if before != "" {
				cursor, err := m.decodeConversationCursor(before)
				if err != nil {
					t.Fatal(err)
				}
				beforeID = cursor.BeforeID
			}
			page, next, more, ok := refConversationPage(ref.messages, beforeID, effective)
			if !ok {
				t.Fatalf("reference rejected cursor %q", beforeID)
			}
			want := conversationResponse{SessionID: sess.ID, Title: ref.title, Branch: conversationBranch{LeafID: leaf, Source: "active"}, Order: "newest_first", Messages: page, HasMore: more}
			if more {
				want.NextCursor, err = m.encodeConversationCursor(conversationCursor{SessionID: sess.ID, BeforeID: next})
				if err != nil {
					t.Fatal(err)
				}
			}
			code, body := get(query.Encode())
			if code != http.StatusOK || !bytes.Equal(body, encode(want)) {
				t.Fatalf("limit %d cursor %q: status %d, body differs\n got: %.700s\nwant: %.700s", limit, beforeID, code, body, encode(want))
			}
			if !more {
				break
			}
			before = want.NextCursor
		}
	}
	if code, _ := get("cursor=" + url.QueryEscape("tampered")); code != http.StatusBadRequest {
		t.Fatalf("tampered cursor = %d", code)
	}

	for _, msg := range ref.messages {
		detail, known := ref.toolDetails[msg.ID]
		code, body := get("detail=full&item_id=" + url.QueryEscape(msg.ID))
		if !known {
			if code != http.StatusNotFound {
				t.Fatalf("detail of %q = %d, want 404", msg.ID, code)
			}
			continue
		}
		want := encode(conversationToolDetailResponse{Output: detail.output, Args: detail.arguments, PatchFiles: detail.patchFiles})
		if code != http.StatusOK || !bytes.Equal(body, want) {
			t.Fatalf("detail of %q: %d\n got: %.700s\nwant: %.700s", msg.ID, code, body, want)
		}
	}

	for _, opts := range readOptionSets(ref) {
		want := refReadSessionSnapshot(ref, opts)
		if got := m.readSession(sess.ID, opts); !reflect.DeepEqual(got, want) {
			t.Fatalf("live read %+v differs:\n got: %s\nwant: %s", opts, brief(got), brief(want))
		}
	}
}
