package serve

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

const maxDeltaTombstones = 2048

type trackedEntry[V any] struct {
	val       V
	changedAt uint64
}

// deltaTracker maintains a single in-memory snapshot with per-item last-changed
// revisions so any client holding an earlier revision from the same server
// process receives only what changed or disappeared since then, without a fixed
// checkpoint ring that another polling client could evict.
type deltaTracker[K cmp.Ordered, V any] struct {
	mu      sync.Mutex
	prefix  string
	rev     uint64
	minRev  uint64
	entries map[K]trackedEntry[V]
	deleted map[K]uint64
	keyOf   func(V) K
	equal   func(a, b V) bool
}

func newDeltaTracker[K cmp.Ordered, V any](prefix string, keyOf func(V) K, equal func(a, b V) bool) *deltaTracker[K, V] {
	return &deltaTracker[K, V]{
		prefix:  prefix,
		minRev:  1,
		entries: make(map[K]trackedEntry[V]),
		deleted: make(map[K]uint64),
		keyOf:   keyOf,
		equal:   equal,
	}
}

func (d *deltaTracker[K, V]) formatRev(seq uint64) string {
	return d.prefix + strconv.FormatUint(seq, 10)
}

func (d *deltaTracker[K, V]) parseRev(header string) (uint64, bool) {
	if header == "" || !strings.HasPrefix(header, d.prefix) {
		return 0, false
	}
	seq, err := strconv.ParseUint(header[len(d.prefix):], 10, 64)
	if err != nil || seq == 0 {
		return 0, false
	}
	return seq, true
}

func (d *deltaTracker[K, V]) hasEntryLocked(k K) bool {
	_, ok := d.entries[k]
	return ok
}

func (d *deltaTracker[K, V]) recordDelete(k K) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.rev == 0 {
		return
	}
	d.rev++
	delete(d.entries, k)
	d.deleted[k] = d.rev
	d.pruneTombstonesLocked()
}

// observe builds the authoritative snapshot under d.mu (so concurrent readers
// are observed in strict causal order) and either computes the delta since
// sinceHeader or reports isDelta=false so the caller serves the full snapshot.
func (d *deltaTracker[K, V]) observe(ctx context.Context, sinceHeader string, build func() ([]V, error)) (full []V, rev string, upserted []V, deleted []K, isDelta bool, err error) {
	if err := ctx.Err(); err != nil {
		return nil, "", nil, nil, false, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, "", nil, nil, false, err
	}

	list, err := build()
	if err != nil {
		return nil, "", nil, nil, false, err
	}

	if d.rev == 0 {
		d.rev = 1
		for _, item := range list {
			d.entries[d.keyOf(item)] = trackedEntry[V]{val: item, changedAt: 1}
		}
	} else {
		seen := make(map[K]struct{}, len(list))
		nextRev := d.rev + 1
		bumped := false
		for _, item := range list {
			k := d.keyOf(item)
			seen[k] = struct{}{}
			prev, exists := d.entries[k]
			if !exists || !d.equal(prev.val, item) {
				bumped = true
				d.entries[k] = trackedEntry[V]{val: item, changedAt: nextRev}
				delete(d.deleted, k)
			}
		}
		for k := range d.entries {
			if _, ok := seen[k]; !ok {
				bumped = true
				delete(d.entries, k)
				d.deleted[k] = nextRev
			}
		}
		if bumped {
			d.rev = nextRev
			d.pruneTombstonesLocked()
		}
	}

	rev = d.formatRev(d.rev)
	sinceSeq, ok := d.parseRev(sinceHeader)
	if !ok || sinceSeq < d.minRev || sinceSeq > d.rev {
		return list, rev, nil, nil, false, nil
	}

	upserted = make([]V, 0)
	if sinceSeq < d.rev {
		for _, item := range list {
			k := d.keyOf(item)
			if entry, ok := d.entries[k]; ok && entry.changedAt > sinceSeq {
				upserted = append(upserted, item)
			}
		}
	}
	deleted = make([]K, 0)
	if sinceSeq < d.rev {
		for k, delAt := range d.deleted {
			if delAt > sinceSeq {
				deleted = append(deleted, k)
			}
		}
		slices.Sort(deleted)
	}
	return list, rev, upserted, deleted, true, nil
}

func (d *deltaTracker[K, V]) pruneTombstonesLocked() {
	if len(d.deleted) <= maxDeltaTombstones {
		return
	}
	type tomb struct {
		k  K
		at uint64
	}
	all := make([]tomb, 0, len(d.deleted))
	for k, at := range d.deleted {
		all = append(all, tomb{k: k, at: at})
	}
	slices.SortFunc(all, func(a, b tomb) int { return cmp.Compare(a.at, b.at) })
	maxDropped := all[len(all)-maxDeltaTombstones/2-1].at
	for k, at := range d.deleted {
		if at <= maxDropped {
			delete(d.deleted, k)
		}
	}
	if maxDropped > d.minRev {
		d.minRev = maxDropped
	}
}

type savedOwnerCount struct {
	Count         int       `json:"count"`
	LatestUpdated time.Time `json:"latest_updated,omitzero"`
}

type savedSessionCounts struct {
	Total       int                        `json:"total"`
	AllOrdinary int                        `json:"all_ordinary"`
	ByProject   map[string]int             `json:"by_project"`
	ByOwner     map[string]savedOwnerCount `json:"by_owner,omitempty"`
}

type sessionRosterLite struct {
	Sessions    []SessionInfo      `json:"sessions"`
	Revision    string             `json:"revision"`
	SavedCounts savedSessionCounts `json:"saved_counts"`
}

type sessionRosterDelta struct {
	Delta       bool                `json:"delta"`
	Revision    string              `json:"revision"`
	Upserted    []SessionInfo       `json:"upserted"`
	Deleted     []string            `json:"deleted"`
	SavedCounts *savedSessionCounts `json:"saved_counts,omitempty"`
}

type tasksListDelta struct {
	Delta    bool           `json:"delta"`
	SyncRev  string         `json:"sync_rev"`
	Revision int64          `json:"revision"`
	Counts   tasks.Counts   `json:"counts"`
	Upserted []tasks.Record `json:"upserted"`
	Deleted  []int64        `json:"deleted"`
}

func sameSessionInfo(a, b SessionInfo) bool {
	if a.State == StateSaved && b.State == StateSaved &&
		len(a.PendingSecretIDs) == 0 && len(b.PendingSecretIDs) == 0 &&
		len(a.OpenQuestionIDs) == 0 && len(b.OpenQuestionIDs) == 0 &&
		a.ErrorDetail == nil && b.ErrorDetail == nil &&
		a.OwnerQuestion == nil && b.OwnerQuestion == nil &&
		a.PendingReports == nil && b.PendingReports == nil &&
		a.MCP == nil && b.MCP == nil &&
		a.Activity == nil && b.Activity == nil &&
		a.KeepAlive == nil && b.KeepAlive == nil &&
		a.ProviderExecution == (core.ProviderExecution{}) && b.ProviderExecution == (core.ProviderExecution{}) {
		return a.ID == b.ID &&
			a.Updated.Equal(b.Updated) &&
			a.Title == b.Title &&
			a.Unseen == b.Unseen &&
			a.Model == b.Model &&
			a.CWD == b.CWD &&
			a.Origin == b.Origin &&
			a.Kind == b.Kind &&
			a.OwnerID == b.OwnerID &&
			a.OwnerName == b.OwnerName &&
			a.DetachedOwnerID == b.DetachedOwnerID &&
			a.DetachedOwnerName == b.DetachedOwnerName &&
			a.ownerDetached == b.ownerDetached &&
			a.codebaseKey == b.codebaseKey &&
			a.Created.Equal(b.Created) &&
			a.ServerInstance == b.ServerInstance &&
			a.KeepToolWork == b.KeepToolWork &&
			a.Provider == b.Provider &&
			a.Thinking == b.Thinking &&
			a.Fast == b.Fast &&
			a.FastSupported == b.FastSupported &&
			a.FastNote == b.FastNote &&
			a.Daybreak == b.Daybreak &&
			a.DaybreakSupported == b.DaybreakSupported &&
			a.PendingSince.Equal(b.PendingSince) &&
			a.PendingID == b.PendingID &&
			a.Error == b.Error &&
			a.UnseenSeq == b.UnseenSeq &&
			a.AttentionNamespace == b.AttentionNamespace &&
			a.UntrustedMCP == b.UntrustedMCP &&
			a.BackgroundJobs == b.BackgroundJobs &&
			a.SilentSince.Equal(b.SilentSince) &&
			a.ContextPercent == b.ContextPercent &&
			a.ContextWindow == b.ContextWindow &&
			a.CompactAt == b.CompactAt &&
			a.CompactAtMin == b.CompactAtMin &&
			a.PermissionMode == b.PermissionMode &&
			a.CostUSD == b.CostUSD &&
			a.CacheExpiresAt.Equal(b.CacheExpiresAt) &&
			a.RunStartedAt.Equal(b.RunStartedAt) &&
			a.BriefAttempting == b.BriefAttempting &&
			a.BriefProgress == b.BriefProgress &&
			a.BriefUpdated.Equal(b.BriefUpdated)
	}
	return reflect.DeepEqual(a, b)
}

func (m *Manager) sessionRosterTracker(includeOwners, lite bool) *deltaTracker[string, SessionInfo] {
	variant := "ordinary"
	if includeOwners {
		variant = "owners"
	}
	if lite {
		variant += "-lite"
	}
	m.deltaTrackersMu.Lock()
	defer m.deltaTrackersMu.Unlock()
	if m.sessionTrackers == nil {
		m.sessionTrackers = make(map[string]*deltaTracker[string, SessionInfo], 4)
	}
	t := m.sessionTrackers[variant]
	if t == nil {
		t = newDeltaTracker(
			m.serverInstance+":"+variant+":",
			func(s SessionInfo) string { return s.ID },
			sameSessionInfo,
		)
		m.sessionTrackers[variant] = t
	}
	return t
}

func (m *Manager) recordSessionTrackerDelete(id string) {
	m.deltaTrackersMu.Lock()
	trackers := make([]*deltaTracker[string, SessionInfo], 0, len(m.sessionTrackers))
	for _, t := range m.sessionTrackers {
		trackers = append(trackers, t)
	}
	m.deltaTrackersMu.Unlock()
	for _, t := range trackers {
		t.recordDelete(id)
	}
}

func (m *Manager) tasksListTracker(variant string) *deltaTracker[int64, tasks.Record] {
	m.deltaTrackersMu.Lock()
	defer m.deltaTrackersMu.Unlock()
	if m.taskTrackers == nil {
		m.taskTrackers = make(map[string]*deltaTracker[int64, tasks.Record], 4)
	}
	t := m.taskTrackers[variant]
	if t == nil {
		t = newDeltaTracker(
			m.serverInstance+":"+variant+":",
			func(r tasks.Record) int64 { return r.ID },
			func(a, b tasks.Record) bool { return reflect.DeepEqual(a, b) },
		)
		m.taskTrackers[variant] = t
	}
	return t
}
