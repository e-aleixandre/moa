package serve

import (
	"fmt"
	"strings"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/owner"
)

type sessionReadOptions struct {
	limit     int
	messageID string
	offset    int
	tools     bool
	// voice words the read-whole hints for a voice backend's read_session,
	// which takes message_id and offset without an action.
	voice bool
}

// ownerReadSession saves tokens by default and hides nothing: every message is
// abridged to its beginning and end, and every cut says how much is missing
// and how to read it whole (message_id). Tool calls are left out unless asked
// for — an owner reads what was said first — but can be listed, with the same
// notice on their arguments and results.
func (m *Manager) ownerReadSession(own owner.Owner, id string, opts sessionReadOptions) core.Result {
	if _, err := m.ownerSession(own, id); err != nil {
		return core.ErrorResult(err.Error())
	}
	return m.readSession(id, opts)
}

// readSession renders a session for a reader whose scope was already checked.
func (m *Manager) readSession(id string, opts sessionReadOptions) core.Result {
	snapshot, err := m.conversationSnapshot(id)
	if err != nil {
		return core.ErrorResult(fmt.Sprintf("cannot read session %s: %v", id, err))
	}
	return readSessionSnapshot(snapshot, opts)
}

// readSessionSnapshot formats an already authorized snapshot. Who may read it
// is decided by the caller: the owner's tool and read_session differ only
// there.
func readSessionSnapshot(snapshot conversationSnapshot, opts sessionReadOptions) core.Result {
	if opts.messageID != "" {
		return readSessionMessage(snapshot, opts.messageID, opts.offset, opts.voice)
	}
	limit := opts.limit
	if limit <= 0 {
		limit = defaultSessionReadLimit
	}
	if limit > maxSessionReadLimit {
		limit = maxSessionReadLimit
	}
	// A voice call's minutes record is part of what the conversation shows, so
	// every message item is read; tool items only when asked for.
	var items []int
	for i := 0; i < snapshot.items.len(); i++ {
		if snapshot.items.role(i) != "tool" || opts.tools {
			items = append(items, i)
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
	for _, i := range items {
		msg := snapshot.items.message(i)
		how := fmt.Sprintf("read it whole with action=read, session_id=%s, message_id=%s", snapshot.id, msg.ID)
		if opts.voice {
			how = fmt.Sprintf("read it whole with read_session session_id=%s, message_id=%s", snapshot.id, msg.ID)
		}
		if msg.Role == "tool" {
			fmt.Fprintf(&sb, "[%s] tool %s (%s): %s\n", msg.ID, msg.Tool, msg.Status, abridge(msg.fullText(), readToolHead, readToolTail, how))
			if output := snapshot.items.detail(i).output; strings.TrimSpace(output) != "" {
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

// readSessionMessage returns one message whole, or one chunk of it when it is
// longer than a read returns. A tool call reads as its arguments followed by
// its result.
func readSessionMessage(snapshot conversationSnapshot, messageID string, offset int, voice bool) core.Result {
	foundAt := -1
	for i := snapshot.items.len() - 1; i >= 0; i-- {
		if snapshot.items.items[i].id == messageID || (messageID == lastMessageID && snapshot.items.role(i) == "assistant") {
			foundAt = i
			break
		}
	}
	if foundAt < 0 {
		if messageID == lastMessageID {
			return core.TextResult("That session has no assistant message yet.")
		}
		return core.ErrorResult(fmt.Sprintf("message %s not found in session %s", messageID, snapshot.id))
	}
	found := snapshot.items.message(foundAt)
	text := found.fullText()
	label := found.Role
	if found.Role == "tool" {
		label = "tool " + found.Tool
		text = "arguments: " + text + "\n\nresult (" + found.Status + "):\n" + snapshot.items.detail(foundAt).output
	}
	chunk, err := textChunk(text, offset, readChunkChars, func(next int) string {
		if voice {
			return fmt.Sprintf("Read on with read_session session_id=%s, message_id=%s, offset=%d.", snapshot.id, found.ID, next)
		}
		return fmt.Sprintf("Read on with action=read, session_id=%s, message_id=%s, offset=%d.", snapshot.id, found.ID, next)
	})
	if err != nil {
		return core.ErrorResult(err.Error())
	}
	return core.TextResult(fmt.Sprintf("%s — [%s] %s:\n\n%s", snapshot.id, found.ID, label, chunk))
}
