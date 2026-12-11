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

// remoteAuditMaxBytes caps the log: past it, the file is rotated to one
// ".1" copy (the previous copy is dropped), so the audit never takes more
// than twice this. A variable for tests.
var remoteAuditMaxBytes int64 = 5 << 20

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
// are dropped when the file is opened, and the file is rotated by size.
type remoteAudit struct {
	mu     sync.Mutex
	path   string
	size   int64
	recent []remoteAuditEntry
}

func openRemoteAudit(path string, now time.Time) *remoteAudit {
	a := &remoteAudit{path: path}
	if fi, err := os.Stat(path + ".1"); err == nil && now.Sub(fi.ModTime()) > remoteAuditRetention {
		_ = os.Remove(path + ".1")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return a
	}
	defer func() {
		if fi, err := os.Stat(path); err == nil {
			a.size = fi.Size()
		}
	}()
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
	if a.size > 0 && a.size+int64(len(line))+1 > remoteAuditMaxBytes {
		if err := os.Rename(a.path, a.path+".1"); err != nil && !os.IsNotExist(err) {
			// Without a rotation the log would grow without bound: stop
			// writing it rather than fill the disk.
			slog.Warn("remote mcp: audit log rotation failed; not writing it", "error", err)
			return
		}
		a.size = 0
	}
	f, err := os.OpenFile(a.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		slog.Warn("remote mcp: audit log unavailable", "error", err)
		return
	}
	defer f.Close() //nolint:errcheck // append-only log, write error checked below
	if a.size == 0 {
		// Unknown until the file is first opened (it was unreadable at start).
		if fi, err := f.Stat(); err == nil {
			a.size = fi.Size()
		}
	}
	n, err := f.Write(append(line, '\n'))
	a.size += int64(n)
	if err != nil {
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
