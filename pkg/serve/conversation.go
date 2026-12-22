package serve

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/tool"
)

const (
	defaultConversationPageSize     = 50
	maxConversationPageSize         = 100
	maxConversationTextBytes        = 12 << 10
	maxConversationToolSummaryBytes = 512
)

// ConversationMessage is the owner-facing transcript DTO. Tool activity is
// projected into role=tool items; tool result output remains available only
// through the explicit detail query.
type ConversationMessage struct {
	ID     string `json:"id"`
	Role   string `json:"role"`
	Source string `json:"source,omitempty"`
	// CallID and Kind place a voice call record (source voice_call) in its
	// call: brief, question, relay or minutes. Never a typed message.
	CallID string `json:"call_id,omitempty"`
	Kind   string `json:"kind,omitempty"`
	// Minutes is a minutes record's structured lists, so a reader never has
	// to parse Text. Absent on records from before they were stored.
	Minutes       *voiceMinutesItems `json:"minutes,omitempty"`
	Timestamp     time.Time          `json:"timestamp,omitempty"`
	Text          string             `json:"text,omitempty"`
	Truncated     bool               `json:"truncated,omitempty"`
	Omitted       bool               `json:"omitted,omitempty"`
	OmittedBlocks int                `json:"omitted_blocks,omitempty"`
	Tool          string             `json:"tool,omitempty"`
	Action        string             `json:"action,omitempty"`
	Target        string             `json:"target,omitempty"`
	Status        string             `json:"status,omitempty"`
	Attachments   []AttachmentDTO    `json:"attachments,omitempty"`
	// PatchFiles is an apply_patch item's files and counts, without diffs: the
	// closed card's content (see tool.SummarizePatchFiles).
	PatchFiles []tool.PatchFileDisplay `json:"patch_files,omitempty"`
	// PatchMore counts the files past the list's cap, so totals stay true.
	PatchMore *tool.PatchMore `json:"patch_more,omitempty"`
	// full is what Text or Target was cut from, kept only when it was cut. It
	// never reaches the wire (the HTTP budget stays as it is); the owner's
	// sessions tool reads it to serve a message whole on request.
	full string
}

// fullText is the uncut text of a message, or the uncut arguments of a tool
// item.
func (msg ConversationMessage) fullText() string {
	if msg.full != "" {
		return msg.full
	}
	if msg.Role == "tool" {
		return msg.Target
	}
	return msg.Text
}

type conversationBranch struct {
	LeafID string `json:"leaf_id,omitempty"`
	Source string `json:"source"` // active or saved
}

type conversationResponse struct {
	SessionID  string                `json:"session_id"`
	Title      string                `json:"title"`
	Branch     conversationBranch    `json:"branch"`
	Order      string                `json:"order"`
	Messages   []ConversationMessage `json:"messages"`
	NextCursor string                `json:"next_cursor,omitempty"`
	HasMore    bool                  `json:"has_more"`
}

type conversationSnapshot struct {
	id     string
	title  string
	leafID string
	source string
	items  *conversationItems
}

type conversationToolDetail struct {
	output     string
	arguments  map[string]any
	patchFiles any
}

type conversationToolDetailResponse struct {
	Output string         `json:"output"`
	Args   map[string]any `json:"args,omitempty"`
	// PatchFiles is an apply_patch's per-file diff record, as the tool bounded
	// it. It is here because the transcript's own tool items cut arguments.
	PatchFiles any `json:"patch_files,omitempty"`
}

type conversationProjection struct {
	messages    []ConversationMessage
	toolDetails map[string]conversationToolDetail
}

type conversationCursor struct {
	SessionID string `json:"s"`
	BeforeID  string `json:"b"`
	// Scope binds cursors for other conversation-like resources to their
	// resource ID. Empty is the parent-session conversation.
	Scope string `json:"p,omitempty"`
}

func handleConversationMessages(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		detail := r.URL.Query().Get("detail")
		if detail != "" && detail != "full" {
			http.Error(w, "invalid detail", http.StatusBadRequest)
			return
		}
		limit := defaultConversationPageSize
		if raw := r.URL.Query().Get("limit"); raw != "" {
			value, err := strconv.Atoi(raw)
			if err != nil || value < 1 || value > maxConversationPageSize {
				http.Error(w, "invalid limit", http.StatusBadRequest)
				return
			}
			limit = value
		}
		snapshot, err := m.conversationSnapshot(r.PathValue("id"))
		if errors.Is(err, ErrNotFound) || errors.Is(err, session.ErrNotFound) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, "conversation unavailable", http.StatusConflict)
			return
		}
		if detail == "full" {
			itemID := r.URL.Query().Get("item_id")
			if itemID == "" {
				http.Error(w, "item_id is required", http.StatusBadRequest)
				return
			}
			toolDetail, ok := snapshot.items.toolDetail(itemID)
			if !ok {
				http.Error(w, "tool item not found", http.StatusNotFound)
				return
			}
			writeJSON(w, http.StatusOK, conversationToolDetailResponse{Output: toolDetail.output, Args: toolDetail.arguments, PatchFiles: toolDetail.patchFiles})
			return
		}
		beforeID := ""
		if raw := r.URL.Query().Get("cursor"); raw != "" {
			cursor, err := m.decodeConversationCursor(raw)
			if err != nil || cursor.SessionID != snapshot.id || cursor.BeforeID == "" || cursor.Scope != "" {
				http.Error(w, "invalid cursor", http.StatusBadRequest)
				return
			}
			beforeID = cursor.BeforeID
		}
		messages, nextBefore, hasMore, ok := snapshot.items.page(beforeID, limit)
		if !ok {
			http.Error(w, "invalid cursor", http.StatusBadRequest)
			return
		}
		response := conversationResponse{
			SessionID: snapshot.id,
			Title:     snapshot.title,
			Branch:    conversationBranch{LeafID: snapshot.leafID, Source: snapshot.source},
			Order:     "newest_first",
			Messages:  messages,
			HasMore:   hasMore,
		}
		if response.HasMore {
			response.NextCursor, err = m.encodeConversationCursor(conversationCursor{SessionID: snapshot.id, BeforeID: nextBefore})
			if err != nil {
				http.Error(w, "conversation unavailable", http.StatusServiceUnavailable)
				return
			}
		}
		writeJSON(w, http.StatusOK, response)
	}
}

// conversationPage returns a newest-first page. A cursor's BeforeID is the
// oldest item from the prior page, so later pages are strictly older even when
// live messages append after the first request. If a branch no longer contains
// that anchor, the cursor is invalid rather than risking a gap or reordering.
func conversationPage(messages []ConversationMessage, beforeID string, limit int) ([]ConversationMessage, string, bool, bool) {
	start, end, ok := conversationPageBounds(len(messages), func(i int) string { return messages[i].ID }, beforeID, limit)
	if !ok {
		return nil, "", false, false
	}
	page := make([]ConversationMessage, 0, end-start)
	for i := end - 1; i >= start; i-- {
		page = append(page, messages[i])
	}
	if start == 0 {
		return page, "", false, true
	}
	return page, messages[start].ID, true, true
}

// conversationPageBounds is the half-open range [start, end) of the items a
// newest-first page covers, shared by every projection so that cursors mean
// the same thing everywhere.
func conversationPageBounds(count int, idAt func(int) string, beforeID string, limit int) (start, end int, ok bool) {
	end = count
	if beforeID != "" {
		end = -1
		for i := 0; i < count; i++ {
			if idAt(i) == beforeID {
				end = i
				break
			}
		}
		if end < 0 {
			return 0, 0, false
		}
	}
	return max(0, end-limit), end, true
}

func (m *Manager) conversationSnapshot(id string) (conversationSnapshot, error) {
	return m.conversationSnapshotFor(id, nil)
}

// readTarget is the identity of the object a read projects: the live runtime
// or the saved record it is about to load.
type readTarget struct {
	kind        string
	codebaseKey string
	cwd         string
}

// conversationSnapshotFor is conversationSnapshot with an admission check made
// on the very object that is then projected (the live session, or the saved
// record loaded from disk), never on a roster that may describe another one.
func (m *Manager) conversationSnapshotFor(id string, admit func(readTarget) error) (conversationSnapshot, error) {
	if sess, ok := m.Get(id); ok {
		if admit != nil {
			sess.mu.Lock()
			target := readTarget{kind: sess.Kind, codebaseKey: sess.codebaseKey, cwd: sess.CWD}
			sess.mu.Unlock()
			if err := admit(target); err != nil {
				return conversationSnapshot{}, err
			}
		}
		msgs, err := bus.QueryTyped[bus.GetDisplayMessages, []core.AgentMessage](sess.runtime.Bus, bus.GetDisplayMessages{})
		if err != nil {
			return conversationSnapshot{}, err
		}
		return conversationSnapshot{id: sess.ID, title: sess.title(), leafID: sess.runtime.Context().Tree.LeafID(), source: "active", items: m.indexConversation(sess.ID, msgs)}, nil
	}

	// This intentionally does not call ResumeSession or session.FindSession:
	// both can initialize state and the latter can migrate legacy files.
	saved, _, err := session.FindSessionReadOnly(m.sessionBaseDir, id)
	if err != nil {
		return conversationSnapshot{}, err
	}
	if admit != nil {
		cwd, _ := saved.Metadata["cwd"].(string)
		if err := admit(readTarget{kind: saved.Kind(), codebaseKey: session.CodebaseKeyIn(saved.Metadata), cwd: cwd}); err != nil {
			return conversationSnapshot{}, err
		}
	}
	items, leaf, err := m.savedConversationItems(saved)
	if err != nil {
		return conversationSnapshot{}, err
	}
	return conversationSnapshot{id: saved.ID, title: saved.Title, leafID: leaf, source: "saved", items: items}, nil
}

func (m *Manager) savedConversationItems(saved *session.Session) (*conversationItems, string, error) {
	if len(saved.Entries) == 0 {
		return m.indexConversation(saved.ID, saved.Messages), "", nil
	}
	tree, err := session.NewTreeFromEntriesRepairing(saved.Entries, saved.LeafID, m.questions.repairer(saved.ID))
	if err != nil {
		return nil, "", err
	}
	return m.indexConversation(saved.ID, tree.AllMessages()), tree.LeafID(), nil
}

// conversationItems is a transcript indexed for reading: every item the
// conversation shows is located, but only the ones a reader asks for are
// projected. Projecting an item is the expensive part (tool arguments are
// serialized, tool output is converted, text is cut), and a page, a single
// tool's detail or the read tool's window needs a handful out of tens of
// thousands.
type conversationItems struct {
	m         *Manager
	sessionID string
	messages  []core.AgentMessage
	items     []conversationItem
	// results is the first tool_result of each tool call ID. A tool call ID is
	// expected to be unique; retaining the first also gives malformed legacy
	// transcripts deterministic behavior.
	results map[string]int
}

// conversationItem places one shown item in the source messages. block is the
// tool_call's content index for a tool item and -1 for the message itself.
type conversationItem struct {
	id    string
	msg   int
	block int
}

// indexConversation decides, over every message, what depends on the whole
// transcript and is cheap: which items exist and their IDs (including the
// duplicate suffix and the legacy index), and where each tool call's result
// is. Nothing is projected.
func (m *Manager) indexConversation(sessionID string, messages []core.AgentMessage) *conversationItems {
	c := &conversationItems{
		m:         m,
		sessionID: sessionID,
		messages:  messages,
		items:     make([]conversationItem, 0, len(messages)),
		results:   make(map[string]int),
	}
	seenIDs := make(map[string]int, len(messages))
	for index, msg := range messages {
		if msg.Role == "tool_result" && msg.ToolCallID != "" {
			if _, exists := c.results[msg.ToolCallID]; !exists {
				c.results[msg.ToolCallID] = index
			}
		}
		// Custom messages are extensions (shell, subagent and internal injected
		// notifications), not owner-authored display conversation.
		voiceCall := msg.Custom["source"] == "voice_call"
		// A voice call's minutes are a session_event record: display-only, but
		// part of the conversation a reader should see.
		shown := msg.Role == "user" || msg.Role == "assistant" || (voiceCall && msg.Role == "session_event")
		if !shown || (isExtensionMessage(msg.Custom) && !voiceCall) {
			continue
		}
		id := msg.MsgID
		if id == "" {
			// Legacy flat sessions can predate MsgID. This synthetic, path-local
			// ID is deterministic without modifying the persisted transcript.
			id = fmt.Sprintf("legacy-%d", index)
		}
		baseID := id
		if duplicate := seenIDs[baseID]; duplicate > 0 {
			// Corrupt/legacy transcripts may have repeated MsgIDs. Keep the wire
			// cursor anchor unambiguous without modifying persisted state.
			id = fmt.Sprintf("%s~%d", baseID, duplicate)
		}
		seenIDs[baseID]++
		if conversationMessageShown(msg) {
			c.items = append(c.items, conversationItem{id: id, msg: index, block: -1})
		}
		if msg.Role != "assistant" {
			continue
		}
		for blockIndex, block := range msg.Content {
			if block.Type == "tool_call" {
				c.items = append(c.items, conversationItem{id: "tool:" + id + ":" + strconv.Itoa(blockIndex), msg: index, block: blockIndex})
			}
		}
	}
	return c
}

// conversationMessageShown is shouldShowConversationMessage over the text
// safeDisplayText would build, without building it when the answer is plain.
func conversationMessageShown(msg core.AgentMessage) bool {
	if startsWithVisibleASCII(msg.Content) {
		return true
	}
	text, omitted, _ := safeDisplayText(msg.Content)
	return shouldShowConversationMessage(msg.Role, text, omitted, msg.Content)
}

// startsWithVisibleASCII reports that the first text block holds a visible
// ASCII character, with only ASCII before it, inside the display budget. The
// displayed text then contains that character however it is cut, and
// shouldShowConversationMessage shows any message with visible text. Anything
// else (leading whitespace past the budget, non-ASCII, invalid UTF-8, no text)
// is left to the exact computation.
func startsWithVisibleASCII(content []core.Content) bool {
	for _, block := range content {
		if block.Type != "text" {
			continue
		}
		text := block.Text[:min(len(block.Text), maxConversationTextBytes)]
		for i := 0; i < len(text); i++ {
			if text[i] >= utf8.RuneSelf {
				return false
			}
			if text[i] > ' ' {
				return true
			}
		}
		return false
	}
	return false
}

func (c *conversationItems) len() int { return len(c.items) }

// role is an item's role without projecting it.
func (c *conversationItems) role(i int) string {
	if c.items[i].block >= 0 {
		return "tool"
	}
	return c.messages[c.items[i].msg].Role
}

// page is conversationPage over the items, projecting only the page.
func (c *conversationItems) page(beforeID string, limit int) ([]ConversationMessage, string, bool, bool) {
	start, end, ok := conversationPageBounds(len(c.items), func(i int) string { return c.items[i].id }, beforeID, limit)
	if !ok {
		return nil, "", false, false
	}
	page := make([]ConversationMessage, 0, end-start)
	for i := end - 1; i >= start; i-- {
		page = append(page, c.message(i))
	}
	if start == 0 {
		return page, "", false, true
	}
	return page, c.items[start].id, true, true
}

// toolDetail is the detail of the tool item with this ID.
func (c *conversationItems) toolDetail(itemID string) (conversationToolDetail, bool) {
	for i := len(c.items) - 1; i >= 0; i-- {
		if c.items[i].block >= 0 && c.items[i].id == itemID {
			return c.detail(i), true
		}
	}
	return conversationToolDetail{}, false
}

// detail is the result detail of tool item i.
func (c *conversationItems) detail(i int) conversationToolDetail {
	block := c.messages[c.items[i].msg].Content[c.items[i].block]
	if result, found := c.results[block.ToolCallID]; found {
		return conversationToolDetailFromResult(c.messages[result])
	}
	return conversationToolDetail{}
}

// message projects item i.
func (c *conversationItems) message(i int) ConversationMessage {
	item := c.items[i]
	msg := c.messages[item.msg]
	if item.block >= 0 {
		return c.toolItem(item, msg)
	}
	voiceCall := msg.Custom["source"] == "voice_call"
	text, omitted, truncated := safeDisplayText(msg.Content)
	out := ConversationMessage{ID: item.id, Role: msg.Role, Text: text, Omitted: omitted, Truncated: truncated}
	if voiceCall {
		out.Source = "voice_call"
		out.CallID, _ = msg.Custom["call_id"].(string)
		out.Kind, _ = msg.Custom["kind"].(string)
		if out.Kind == "minutes" {
			out.Minutes = voiceMinutesFromCustom(msg.Custom)
		}
	}
	if truncated {
		out.full = fullDisplayText(msg.Content)
	}
	if msg.Timestamp > 0 {
		out.Timestamp = time.Unix(msg.Timestamp, 0).UTC()
	}
	for _, block := range msg.Content {
		if (block.Type == "image" || block.Type == "document") && block.AttachmentID != "" {
			out.Attachments = append(out.Attachments, c.m.attachmentDTOFromContent(c.sessionID, block))
		} else if block.Type != "text" && block.Type != "tool_call" {
			out.OmittedBlocks++
		}
	}
	return out
}

func (c *conversationItems) toolItem(item conversationItem, msg core.AgentMessage) ConversationMessage {
	block := msg.Content[item.block]
	action, rawTarget := conversationToolActivityRaw(block.ToolName, block.Arguments)
	out := ConversationMessage{
		ID:        item.id,
		Role:      "tool",
		Tool:      block.ToolName,
		Action:    action,
		Target:    conversationToolText(rawTarget),
		Status:    "pending",
		Timestamp: conversationTimestamp(msg.Timestamp),
	}
	if out.Target != rawTarget {
		out.full = rawTarget
	}
	if index, found := c.results[block.ToolCallID]; found {
		result := c.messages[index]
		out.Status = conversationToolStatus(result)
		if result.Timestamp > 0 {
			out.Timestamp = conversationTimestamp(result.Timestamp)
		}
		out.PatchFiles, out.PatchMore = tool.SummarizePatchFiles(result.Custom[core.CustomKeyPatchFiles])
	}
	return out
}

func (m *Manager) attachmentDTOFromContent(sessionID string, content core.Content) AttachmentDTO {
	if m.attachStore != nil {
		if descriptor, ok := m.attachStore.Lookup(sessionID, content.AttachmentID); ok {
			return attachmentDTO(sessionID, descriptor)
		}
	}
	kind := "file"
	if content.Type == "image" {
		kind = "image"
	}
	return AttachmentDTO{
		ID: content.AttachmentID, Name: content.Filename, Mime: content.MimeType,
		Size: content.AttachmentSize, Kind: kind,
		URL: fmt.Sprintf("/api/sessions/%s/attachments/%s", sessionID, content.AttachmentID),
	}
}

// isExtensionMessage reports whether a user/assistant message is an injected
// extension (subagent/goal/shell/schedule/model-switch and other internal
// notifications) that must stay out of the owner-facing transcript, as opposed
// to an ordinary reply that merely carries benign display metadata.
//
// The agent loop stamps compaction_epoch onto every assistant message once a
// session has compacted (usage tracking); that key alone must NOT hide the
// message. Treating any non-empty Custom as an extension silently dropped every
// post-compaction assistant reply from /messages — so read_session surfaced the
// user's own turn as the newest message even after the agent had answered.
// request_cost_usd is the same kind of accounting stamp, on every priced reply.
func isExtensionMessage(custom map[string]any) bool {
	for key := range custom {
		if !accountingCustomKeys[key] && key != core.CustomKeyHumanSessionMentions {
			return true
		}
	}
	return false
}

// accountingCustomKeys are the bookkeeping stamps the agent loop puts on
// ordinary assistant replies; they never mark a message as injected.
var accountingCustomKeys = map[string]bool{"compaction_epoch": true, "request_cost_usd": true}

// shouldShowConversationMessage keeps parent and subagent transcript
// projections consistent when content has no visible text.
func shouldShowConversationMessage(role, text string, omitted bool, content []core.Content) bool {
	trimmedText := strings.TrimSpace(text)
	if trimmedText == "" && !omitted {
		if hasAttachmentDescriptors(content) {
			return true
		}
		// An assistant turn made entirely of tool calls is represented by the
		// individual tool items below, not by an empty assistant item.
		if role != "assistant" || !hasToolCalls(content) {
			return false
		}
	}
	if role == "assistant" && trimmedText == "" && onlyThinkingAndToolCalls(content) {
		return false
	}
	return trimmedText != "" || omitted || hasAttachmentDescriptors(content)
}

func hasAttachmentDescriptors(content []core.Content) bool {
	for _, block := range content {
		if (block.Type == "image" || block.Type == "document") && block.AttachmentID != "" {
			return true
		}
	}
	return false
}

func hasToolCalls(content []core.Content) bool {
	for _, block := range content {
		if block.Type == "tool_call" {
			return true
		}
	}
	return false
}

func onlyThinkingAndToolCalls(content []core.Content) bool {
	for _, block := range content {
		if block.Type != "thinking" && block.Type != "tool_call" && block.Type != "text" {
			return false
		}
	}
	return true
}

func conversationTimestamp(timestamp int64) time.Time {
	if timestamp == 0 {
		return time.Time{}
	}
	return time.Unix(timestamp, 0).UTC()
}

func conversationToolStatus(result core.AgentMessage) string {
	if result.Custom != nil && result.Custom["rejected"] == true {
		return "rejected"
	}
	if result.IsError {
		return "error"
	}
	return "ok"
}

func conversationToolDetailFromResult(result core.AgentMessage) conversationToolDetail {
	var output strings.Builder
	for _, block := range result.Content {
		if block.Type != "text" {
			continue
		}
		if output.Len() > 0 {
			output.WriteByte('\n')
		}
		output.WriteString(strings.ToValidUTF8(block.Text, "�"))
	}
	return conversationToolDetail{output: output.String(), patchFiles: result.Custom[core.CustomKeyPatchFiles]}
}

// conversationToolActivity exposes a bounded description of every tool's
// arguments. The transcript's default budget excludes result output, not input
// arguments: owner-authorized clients need to know what each tool was asked to
// do, including MCP and other unknown tools.
func conversationToolActivity(name string, args map[string]any) (action, target string) {
	action, raw := conversationToolActivityRaw(name, args)
	return action, conversationToolText(raw)
}

// conversationToolActivityRaw is conversationToolActivity before the size
// bound, so a reader that asks for the whole call can have it.
func conversationToolActivityRaw(name string, args map[string]any) (action, target string) {
	action = name
	switch name {
	case "bash":
		target = conversationToolString(args, "command")
	case "fetch_content":
		action = "fetch"
		target = conversationToolString(args, "url")
	case "subagent":
		target = conversationToolString(args, "task")
	default:
		target = conversationToolArgumentsRaw(args)
	}
	return action, strings.ToValidUTF8(strings.TrimSpace(target), "�")
}

func conversationToolString(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return value
}

func conversationToolArguments(args map[string]any) string {
	return conversationToolText(conversationToolArgumentsRaw(args))
}

func conversationToolArgumentsRaw(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	encoded, err := json.Marshal(args)
	if err == nil {
		return string(encoded)
	}

	// json.Marshal rejects an entire argument map when only one value is not
	// serializable. Preserve the serializable values in a deterministic order
	// instead of fmt.Sprint's map-order-dependent output.
	keys := make([]string, 0, len(args))
	for key := range args {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		value, valueErr := json.Marshal(args[key])
		if valueErr != nil {
			continue
		}
		quotedKey, _ := json.Marshal(key)
		parts = append(parts, string(quotedKey)+":"+string(value))
	}
	if len(parts) == 0 {
		return ""
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func conversationToolText(value string) string {
	value = strings.ToValidUTF8(strings.TrimSpace(value), "�")
	if len(value) <= maxConversationToolSummaryBytes {
		return value
	}
	return conversationHead(value, maxConversationToolSummaryBytes-3) + "..."
}

func conversationHead(value string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	end := min(len(value), maxBytes)
	for end > 0 && end < len(value) && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end]
}

// fullDisplayText is safeDisplayText without the byte budget: the same text
// blocks joined the same way.
func fullDisplayText(content []core.Content) string {
	var parts []string
	for _, block := range content {
		if block.Type == "text" {
			parts = append(parts, block.Text)
		}
	}
	return strings.ToValidUTF8(strings.Join(parts, "\n"), "�")
}

func safeDisplayText(content []core.Content) (text string, omitted, truncated bool) {
	var b strings.Builder
	for _, block := range content {
		if block.Type == "tool_call" {
			continue
		}
		if block.Type != "text" {
			omitted = true
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		remaining := maxConversationTextBytes - b.Len()
		if remaining <= 0 {
			truncated = true
			break
		}
		part := block.Text
		if len(part) > remaining {
			part = part[:remaining]
			for len(part) > 0 && !utf8.ValidString(part) {
				part = part[:len(part)-1]
			}
			truncated = true
		}
		b.WriteString(part)
	}
	return b.String(), omitted, truncated
}

func (m *Manager) encodeConversationCursor(cursor conversationCursor) (string, error) {
	if len(m.conversationKey) == 0 {
		return "", fmt.Errorf("cursor key unavailable")
	}
	payload, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, m.conversationKey)
	_, _ = mac.Write(payload)
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func (m *Manager) decodeConversationCursor(raw string) (conversationCursor, error) {
	if len(m.conversationKey) == 0 {
		return conversationCursor{}, fmt.Errorf("cursor key unavailable")
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 2 || len(parts[0]) > 1024 || len(parts[1]) > 128 {
		return conversationCursor{}, fmt.Errorf("malformed cursor")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return conversationCursor{}, err
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return conversationCursor{}, err
	}
	mac := hmac.New(sha256.New, m.conversationKey)
	_, _ = mac.Write(payload)
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return conversationCursor{}, fmt.Errorf("invalid cursor signature")
	}
	var cursor conversationCursor
	if err := json.Unmarshal(payload, &cursor); err != nil {
		return conversationCursor{}, err
	}
	return cursor, nil
}
