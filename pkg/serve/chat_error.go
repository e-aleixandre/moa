package serve

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/e-aleixandre/moa/pkg/session"
)

// Closed vocabulary shared with frontend/src/data/chat-error.js. Never log
// arbitrary exception names or tool identifiers (including MCP server names).
var chatErrorNames = []string{"Error", "TypeError", "RangeError", "ReferenceError", "SyntaxError", "URIError", "EvalError", "AggregateError"}
var chatErrorKinds = []string{
	"user", "assistant", "conversation", "ledger", "delegation", "event", "file", "skill",
	"document", "streaming", "system", "compaction", "waypoint", "prose", "diff", "fanout",
	"read", "ls", "grep", "find", "write", "edit", "multiedit", "apply_patch", "bash",
	"bash_status", "bash_wait", "bash_cancel", "web_search", "fetch_content", "load_skill",
	"ask_user", "send_file", "sessions", "tasks", "history", "book", "memory", "notify",
	"react", "converse", "request_call", "checkpoint", "verify", "moa_docs", "prune",
	"subagent", "subagent_wait", "subagent_steer", "subagent_cancel", "subagent_status",
	"antigravity", "antigravity_approval", "acp", "acp_approval",
	"run_with_secret", "browser_fill_secret", "mcp", "unknown",
}

// Browsers and reloads share this bound, without keeping any session IDs.
func handleChatError() http.HandlerFunc {
	var mu sync.Mutex
	seen := make(map[string]bool)
	return func(w http.ResponseWriter, r *http.Request) {
		limitBody(w, r, 1024)
		var build, id, name, kind string
		var trace [][]int
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" || !decodeChatError(r.Body, map[string]any{
			"build_id": &build, "session_id": &id, "name": &name, "kind": &kind, "trace": &trace,
		}) || !validBuildID(build) || session.ValidateID(id) != nil || strings.ToLower(id) != id ||
			!slices.Contains(chatErrorNames, name) || !slices.Contains(chatErrorKinds, kind) || !validChatTrace(trace) {
			http.Error(w, "invalid chat error report", http.StatusBadRequest)
			return
		}
		key := fmt.Sprintf("%s:%s:%s:%v", build, name, kind, trace)
		mu.Lock()
		first := len(seen) < 100 && !seen[key]
		if first {
			seen[key] = true
		}
		mu.Unlock()
		if first {
			slog.Warn("chat render error", "build_id", build, "session_id", id, "name", name, "kind", kind, "trace", trace)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// Decoding into a struct would silently accept duplicate and case-folded keys.
func decodeChatError(body io.Reader, fields map[string]any) bool {
	d := json.NewDecoder(body)
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || fields[key] == nil || d.Decode(fields[key]) != nil {
			return false
		}
		delete(fields, key)
	}
	end, err := d.Token()
	return err == nil && end == json.Delim('}') && len(fields) == 0 && d.Decode(&struct{}{}) == io.EOF
}

func validChatTrace(trace [][]int) bool {
	if trace == nil || len(trace) > 5 {
		return false
	}
	for _, frame := range trace {
		if len(frame) != 2 || frame[0] < 1 || frame[0] > 9999999 || frame[1] < 1 || frame[1] > 9999999 {
			return false
		}
	}
	return true
}
