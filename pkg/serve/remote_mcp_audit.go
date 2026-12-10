package serve

import (
	"bufio"
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"sync"
	"time"
)

const (
	remoteAuditRecent     = 20
	remoteAuditMaxTarget  = 200
	remoteAuditMaxError   = 300
	remoteAuditMaxLineLen = 4 << 10
)

// remoteAuditEntry is one remote MCP call: who, what and on what, never the
// content (messages, answers, book text) and never a secret.
type remoteAuditEntry struct {
	At       time.Time `json:"at"`
	ClientID string    `json:"client_id"`
	Client   string    `json:"client"`
	Tool     string    `json:"tool"`
	Action   string    `json:"action"`
	Target   string    `json:"target,omitempty"`
	OK       bool      `json:"ok"`
	Error    string    `json:"error,omitempty"`
}

// remoteAudit appends one JSON line per call to a 0600 file and keeps the
// latest entries in memory for Settings. Entries older than the retention
// are dropped when the file is opened.
type remoteAudit struct {
	mu     sync.Mutex
	path   string
	recent []remoteAuditEntry
}

func openRemoteAudit(path string, now time.Time) *remoteAudit {
	a := &remoteAudit{path: path}
	data, err := os.ReadFile(path)
	if err != nil {
		return a
	}
	var kept bytes.Buffer
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	dropped := false
	for sc.Scan() {
		var e remoteAuditEntry
		if json.Unmarshal(sc.Bytes(), &e) != nil || now.Sub(e.At) > remoteAuditRetention {
			dropped = true
			continue
		}
		kept.Write(sc.Bytes())
		kept.WriteByte('\n')
		a.recent = append(a.recent, e)
		if len(a.recent) > remoteAuditRecent {
			a.recent = a.recent[1:]
		}
	}
	if dropped {
		if err := writeRemoteFileAtomic(path, kept.Bytes()); err != nil {
			slog.Warn("remote mcp: pruning the audit log failed", "error", err)
		}
	}
	return a
}

func (a *remoteAudit) record(e remoteAuditEntry) {
	e.Target = truncateRunes(e.Target, remoteAuditMaxTarget)
	e.Error = truncateRunes(e.Error, remoteAuditMaxError)
	line, err := json.Marshal(e)
	if err != nil || len(line) > remoteAuditMaxLineLen {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.recent = append(a.recent, e)
	if len(a.recent) > remoteAuditRecent {
		a.recent = a.recent[len(a.recent)-remoteAuditRecent:]
	}
	f, err := os.OpenFile(a.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		slog.Warn("remote mcp: audit log unavailable", "error", err)
		return
	}
	defer f.Close() //nolint:errcheck // append-only log, write error checked below
	if _, err := f.Write(append(line, '\n')); err != nil {
		slog.Warn("remote mcp: audit write failed", "error", err)
	}
}

// latest returns the recent entries, newest first.
func (a *remoteAudit) latest() []remoteAuditEntry {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]remoteAuditEntry, 0, len(a.recent))
	for i := len(a.recent) - 1; i >= 0; i-- {
		out = append(out, a.recent[i])
	}
	return out
}
