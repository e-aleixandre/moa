package bus

import (
	"log/slog"
	"math"
	"strings"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/sessioncheckpoint"
)

// SessionPersister abstracts session persistence.
type SessionPersister interface {
	// Snapshot persists the current session state.
	// Called by the persistence reactor. Implementations must be safe for
	// sequential calls (reactor serializes, but calls may come from
	// different goroutines).
	Snapshot(messages []core.AgentMessage, epoch int, metadata map[string]any) error
}

// TreePersister extends SessionPersister with tree-based persistence.
// Implementations that support v2 sessions should implement this interface.
type TreePersister interface {
	SessionPersister
	// SnapshotTree persists the session tree entries and leaf.
	SnapshotTree(entries []session.Entry, leafID string, metadata map[string]any) error
}

// TreeRevisionPersister is a TreePersister handed the tree itself rather than
// a copy of it. Each save rewrites the whole transcript, so a persister that
// knows which tree revision and header it last made durable can skip a save
// that would write the same thing again, and the deep copy of the entries
// with it. A skipped save reports success: what it would write is on disk.
type TreeRevisionPersister interface {
	TreePersister
	SnapshotTreeRevision(tree *session.Tree, metadata map[string]any, acknowledged bool) error
}

// collectMetadata gathers all session metadata for persistence, in the
// map[string]any format of session.Session.Metadata.
func collectMetadata(sctx *SessionContext) map[string]any {
	return collectMetadataAck(sctx, nil)
}

// collectMetadataAck is collectMetadata for the snapshot of a compaction
// boundary whose summary embeds the checkpoint at generation ack: that
// checkpoint is no longer pending in it, while a newer one is kept literally.
// Text and generation come from one read, so a write in between cannot pair
// a new text with the acknowledged generation.
func collectMetadataAck(sctx *SessionContext, ack *uint64) map[string]any {
	meta := make(map[string]any)
	m := sctx.Agent.Model()
	if m.Provider != "" {
		meta["model"] = m.Provider + "/" + m.ID
	} else if m.ID != "" {
		meta["model"] = m.ID
	}
	if lvl := sctx.Agent.ThinkingLevel(); lvl != "" {
		meta["thinking"] = lvl
	}
	meta[session.MetaFast] = sctx.Agent.Fast()
	meta[session.MetaDaybreak] = sctx.Agent.Daybreak()
	// The context limit is a per-session choice like model and thinking, so it
	// has to outlive closing the session — otherwise it silently reverts to
	// "auto" on the next resume, which is exactly the unattended case it exists
	// for. Omitted when 0 so untouched sessions carry no key.
	if at := sctx.Agent.CompactAt(); at > 0 {
		meta[session.MetaCompactAt] = at
	}
	if g := sctx.GetGate(); g != nil {
		meta["permission_mode"] = string(g.Mode())
	} else {
		meta["permission_mode"] = "yolo"
	}
	if sctx.PathPolicy != nil {
		meta["path_scope"] = sctx.PathPolicy.Scope()
		if paths := sctx.PathPolicy.AllowedPaths(); len(paths) > 0 {
			meta["allowed_paths"] = paths
		}
	}
	if sctx.SessionCheckpoint != nil {
		if text, gen := sctx.SessionCheckpoint.Read(); text != "" && (ack == nil || gen != *ack) {
			meta[sessioncheckpoint.MetadataKey] = text
		}
	}
	// Persist the workspace directory so the UI can offer it as a recent
	// project when creating new sessions. collectMetadata builds the map from
	// scratch on every save, so omitting this drops the cwd that
	// SetRuntimeMetadata wrote at creation.
	if sctx.CWD != "" {
		meta[session.MetaCWD] = sctx.CWD
	}
	// The session's spend so far, so the total survives closing and reopening
	// it. Omitted at 0 (a cleared or new session), which loads as 0.
	if cost := sctx.sessionCostTotal(); cost > 0 {
		meta[session.MetaSessionCostUSD] = cost
	}
	return meta
}

// sessionCostFromMetadata reads a saved session total. Anything no build
// writes (missing, not a number, negative, NaN, Inf) starts the total at 0.
func sessionCostFromMetadata(meta map[string]any) float64 {
	v, ok := meta[session.MetaSessionCostUSD].(float64)
	if !ok || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

// RegisterPersistenceReactor subscribes to state-changing events and auto-saves.
// Saves are serialized through the session's persistMu, shared with Flush and
// the compaction commit, and each snapshot is taken under it: a save never
// writes a state older than one another path already made durable.
// If the persister implements TreePersister and the session has a tree,
// it saves tree entries instead of flat messages.
func RegisterPersistenceReactor(b EventBus, sctx *SessionContext, p SessionPersister) {
	tp, hasTree := p.(TreePersister)
	rp, hasRevision := p.(TreeRevisionPersister)

	save := func() {
		sctx.persistMu.Lock()
		defer sctx.persistMu.Unlock()
		meta := collectMetadata(sctx)

		if hasRevision && sctx.Tree != nil {
			if err := rp.SnapshotTreeRevision(sctx.Tree, meta, false); err != nil {
				slog.Error("session persistence failed", "error", err)
			}
			return
		}
		// Prefer tree-based persistence when available (even if empty, to clear v2 fields)
		if hasTree && sctx.Tree != nil {
			entries, leafID := sctx.Tree.Snapshot()
			if err := tp.SnapshotTree(entries, leafID, meta); err != nil {
				slog.Error("session persistence failed", "error", err)
			}
			return
		}

		msgs := sctx.Agent.Messages()
		epoch := sctx.Agent.CompactionEpoch()
		if err := p.Snapshot(msgs, epoch, meta); err != nil {
			slog.Error("session persistence failed", "error", err)
		}
	}
	if hasTree {
		// Tree-based persistence: save AFTER the TreeSyncer has applied the
		// mutation for the same event. The syncer publishes TreeSynced once it
		// has appended the new turn / compaction / clear, so snapshotting here
		// always sees the latest tree state. This fixes the lost-last-turn race
		// where save() and syncMessages() both raced on RunEnded.
		b.Subscribe(func(e TreeSynced) { save() })
	} else {
		// Flat persistence reads Agent.Messages() directly, which is already up
		// to date when RunEnded fires, so there is no ordering dependency.
		b.Subscribe(func(e RunEnded) { save() })
		b.Subscribe(func(e CommandExecuted) { save() })
		b.Subscribe(func(e CompactionEnded) { save() })
	}
	// Metadata-only changes never mutate the tree → safe to persist directly.
	b.Subscribe(func(e ConfigChanged) { save() })
	// A child or a background summary can finish while the session is idle:
	// its spend must reach disk without waiting for the next turn. A run's
	// own cost is already in the total when its RunEnded is published, so
	// the save that follows the turn (TreeSynced, or RunEnded when flat)
	// writes it: one rewrite per turn instead of two. A keep-alive ping's
	// cost waits for the next save (see SessionCostUpdated.persistLater).
	b.Subscribe(func(e SessionCostUpdated) {
		if e.persistLater {
			return
		}
		save()
	})
}

// extractFinalAssistantText returns the text of the last assistant message
// from the given slice. Used to populate RunEnded.FinalText.
func extractFinalAssistantText(msgs []core.AgentMessage) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" {
			var parts []string
			for _, c := range msgs[i].Content {
				if c.Type == "text" && c.Text != "" {
					parts = append(parts, c.Text)
				}
			}
			return strings.Join(parts, "")
		}
	}
	return ""
}
