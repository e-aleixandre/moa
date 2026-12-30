package subagent

import (
	"log/slog"

	"github.com/e-aleixandre/moa/pkg/core"
)

// childRequestFingerprints turns the per-request thunks of one child job into
// at most two audit snapshots: the first request is evaluated and emitted
// immediately (so a crash still leaves an audit), later ones are evaluated as
// they arrive so the serialized request body is never retained across the SSE
// stream or tool execution, and the last fingerprint is emitted once when the
// job ends.
//
// It is driven by one job's agent run and its deferred finish, which never
// overlap, so it needs no locking. Diagnostics must never alter the job.
type childRequestFingerprints struct {
	count       uint64
	first       *core.RequestFingerprint
	firstFailed bool
	last        *core.RequestFingerprint
	emit        func(count uint64, first core.RequestFingerprint, last *core.RequestFingerprint)
}

func (t *childRequestFingerprints) observe(f core.RequestFingerprintFunc) {
	t.count++
	if t.count > 1 {
		if t.firstFailed {
			return
		}
		fp, err := f()
		if err != nil {
			t.last = nil
			slog.Warn("subagent: request fingerprint unavailable")
			return
		}
		t.last = &fp
		return
	}
	fp, err := f()
	if err != nil {
		t.firstFailed = true
		slog.Warn("subagent: request fingerprint unavailable")
		return
	}
	t.first = &fp
	t.emit(1, fp, nil)
}

// finish emits the final snapshot and drops the retained fingerprint.
func (t *childRequestFingerprints) finish() {
	final := t.last
	t.last = nil
	if t.count == 0 || t.first == nil {
		return
	}
	if t.count == 1 {
		t.emit(1, *t.first, t.first)
		return
	}
	t.emit(t.count, *t.first, final)
}
