package serve

// Waking what a moa restart cut (decisions/reanudar-tras-reinicio.md).
//
// A ledger beside the sessions records every run in flight. When moa stops in
// order, each session it cuts is captured with what it was doing (the call
// that was cut, the subagents and bash jobs that die with the process, the
// messages still queued); when it crashes, the runs it was in are still
// there, with less detail. The next process wakes each loose session with a
// fixed note and tells each owner, once, which of its sessions were cut.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/owner"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

// Pacing of the sessions woken after a restart: two at a time, so a deploy
// that cut ten sessions does not spend the plan's quota in one burst. Vars so
// tests can shorten them.
var (
	restartWakeDelay    = 5 * time.Second
	restartWakeInterval = 15 * time.Second
	// restartBusyWait bounds how long a wake waits for a load of the same
	// session that someone else started.
	restartBusyWait = 10 * time.Second
)

// restartLedgerTTL is how old a cut can be and still be woken. A restart or a
// crash is back in seconds, a reboot in minutes; a cut older than this is the
// return after an outage someone handled by hand (or a rollback to a binary
// that kept no ledger), when the user has moved on and a note about it would
// be stale. It is listed in the news instead.
const restartLedgerTTL = time.Hour

// systemNewsSession is the session the restart news is filed under: none, so
// no session's model reads it as something it told the user, and clients get
// it without a session (newsItem).
const systemNewsSession = "moa"

const (
	restartLedgerName  = "restart-ledger.json"
	restartLedgerBoots = 8
	restartSource      = "restart"
	restartTextLimit   = 300
)

// Why a cut session is not woken.
const (
	restartBlockOff      = "off"
	restartBlockSafeMode = "safe_mode"
	restartBlockTwice    = "twice"
	restartBlockAPIKey   = "api_key"
)

// Session roles in the ledger.
const (
	restartRoleOwner = "owner"
	restartRoleChild = "child"
)

type ledgerBoot struct {
	ID      string    `json:"id"`
	Started time.Time `json:"started"`
	Clean   bool      `json:"clean,omitempty"`
}

// ledgerRun is one session a run was in flight in.
type ledgerRun struct {
	Boot  string    `json:"boot"`
	Since time.Time `json:"since"`
	// Cut is when moa stopped: the shutdown's time, or for a crash the last
	// time the crashed process wrote the ledger.
	Cut   time.Time `json:"cut,omitempty"`
	Title string    `json:"title,omitempty"`
	CWD   string    `json:"cwd,omitempty"`
	Doing string    `json:"doing,omitempty"`
	// Owner is the session's role in its project (restartRole*), Key its
	// codebase. Detached: a child its owner no longer follows.
	Owner    string `json:"owner,omitempty"`
	Key      string `json:"key,omitempty"`
	Detached bool   `json:"detached,omitempty"`
	// APIKey: the turn was paid with the backup API key, which is never
	// repeated on its own (work/anthropic-api-respaldo.md).
	APIKey bool `json:"api_key,omitempty"`
	// Orderly: captured by an orderly shutdown, with the fields below.
	Orderly   bool     `json:"orderly,omitempty"`
	Tools     []string `json:"tools,omitempty"`
	Subagents []string `json:"subagents,omitempty"`
	Jobs      []string `json:"jobs,omitempty"`
	Queue     []string `json:"queue,omitempty"`
	Chain     int      `json:"chain,omitempty"`
	Gen       uint64   `json:"gen,omitempty"`
	// Idle: no turn was running when the stop came; only subagents it had
	// launched died with the process.
	Idle bool `json:"idle,omitempty"`
}

type ledgerState struct {
	Boots   []ledgerBoot          `json:"boots"`
	Running map[string]*ledgerRun `json:"running"`
	// Chain counts the restarts in a row that cut a session; a run that ends
	// on its own resets it.
	Chain   map[string]int        `json:"chain"`
	Pending map[string]*ledgerRun `json:"pending"`
}

type restartLedger struct {
	mu     sync.Mutex
	path   string
	boot   string
	bootAt time.Time
	state  ledgerState
	// safe: the last two processes did not stop in order, so nothing wakes.
	safe bool
	// An empty replacement ledger cannot authorize stale-work reviews this boot.
	recoveryFailed bool
	// off: resume_after_restart is off. What the last process recorded is
	// only told to the owners, without a turn, and the ledger is gone.
	off bool
	// expired are the cuts older than restartLedgerTTL, for the news only.
	expired []restartWake
	// closed: the process is over for the ledger (a clean stop, or a
	// simulated crash); nothing more is written.
	closed bool

	wakeCancel context.CancelFunc
	wakeDone   chan struct{}
}

// restartLedgerPath is the ledger file, beside the session base directory
// like schedules.json and tasks.sqlite: inside it, it would read as one more
// file among the sessions to code that scans them.
func restartLedgerPath(sessionBaseDir string) string {
	base := sessionBaseDir
	if base == "" {
		base = core.ConfigSubdir("sessions")
	}
	if base == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(base), restartLedgerName)
}

// openRestartLedger reads what the last process left and starts this boot:
// the runs it was in become pending wakes, one cut further along their chain.
// A chain survives only while its session is pending or cut again. A cut
// older than restartLedgerTTL is not pending any more: it is kept aside for
// the news.
//
// With the switch off (on false) nothing is recorded: the ledger the last
// process left, if any, is read once for its owners' notices and removed, so
// no later process wakes from it. Nil when there is nothing to do.
func openRestartLedger(path string, on bool) *restartLedger {
	now := time.Now().UTC()
	l := &restartLedger{path: path, boot: newRestartBootID(), bootAt: now}
	// A crash leaves no time of its own: the last write of the process that
	// crashed is the closest bound.
	lastWrite := now
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if info, statErr := os.Stat(path); statErr == nil {
			lastWrite = info.ModTime().UTC()
		}
		if err := json.Unmarshal(data, &l.state); err != nil {
			slog.Warn("restart ledger unreadable; starting a new one", "path", path, "error", err)
			l.recoveryFailed = true
			l.state = ledgerState{}
		}
	case os.IsNotExist(err):
		if !on {
			return nil
		}
	default:
		l.recoveryFailed = true
		slog.Warn("restart ledger unreadable; starting a new one", "path", path, "error", err)
	}
	st := &l.state
	if n := len(st.Boots); n >= 2 && !st.Boots[n-1].Clean && !st.Boots[n-2].Clean {
		l.safe = true
	}
	chain := map[string]int{}
	pending := map[string]*ledgerRun{}
	for id, run := range st.Pending {
		if run != nil {
			pending[id] = run
			chain[id] = st.Chain[id]
		}
	}
	for id, run := range st.Running {
		if run == nil {
			continue
		}
		chain[id] = st.Chain[id] + 1
		run.Chain = chain[id]
		pending[id] = run
	}
	for id, run := range pending {
		if run.Cut.IsZero() {
			run.Cut = lastWrite
		}
		if now.Sub(run.Cut) > restartLedgerTTL {
			l.expired = append(l.expired, restartWake{id: id, run: *run})
			delete(pending, id)
			delete(chain, id)
		}
	}
	sort.Slice(l.expired, func(i, j int) bool { return l.expired[i].id < l.expired[j].id })
	st.Chain, st.Pending, st.Running = chain, pending, map[string]*ledgerRun{}
	if !on {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			slog.Warn("restart ledger not removed with resume_after_restart off", "path", path, "error", err)
		}
		if len(pending) == 0 && !l.recoveryFailed {
			return nil
		}
		l.off, l.closed, l.path, l.expired = true, true, "", nil
		return l
	}
	st.Boots = append(st.Boots, ledgerBoot{ID: l.boot, Started: now})
	if len(st.Boots) > restartLedgerBoots {
		st.Boots = st.Boots[len(st.Boots)-restartLedgerBoots:]
	}
	l.saveLocked()
	return l
}

func newRestartBootID() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// saveLocked writes the ledger through a rename, so a crash leaves the old
// file or the new one. No fsync: what it guards against is the process
// dying, and the page cache survives that.
func (l *restartLedger) saveLocked() {
	if l.closed || l.path == "" {
		return
	}
	data, err := json.Marshal(&l.state)
	if err != nil {
		slog.Warn("restart ledger not saved", "error", err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		slog.Warn("restart ledger not saved", "error", err)
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(l.path), restartLedgerName+".*.tmp")
	if err != nil {
		slog.Warn("restart ledger not saved", "error", err)
		return
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr == nil && cerr == nil {
		werr = os.Rename(tmp.Name(), l.path)
	}
	if werr != nil || cerr != nil {
		_ = os.Remove(tmp.Name())
		slog.Warn("restart ledger not saved", "error", errors.Join(werr, cerr))
	}
}

// started records a run. A run of a session still waiting to be woken means
// someone resumed it first (the user wrote to it, a schedule, an answer):
// that wake is dropped. Once the shutdown has captured a session, a late
// event cannot replace what was captured.
func (l *restartLedger) started(id string, gen uint64, run ledgerRun) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	delete(l.state.Pending, id)
	if old := l.state.Running[id]; old != nil && old.Orderly {
		l.saveLocked()
		return
	}
	run.Boot, run.Since, run.Gen = l.boot, time.Now().UTC(), gen
	l.state.Running[id] = &run
	l.saveLocked()
}

// ended forgets a run, unless moa stopping cut it. A run that ended on its
// own also ends its chain of cuts; a Stop is neither, and only forgets it.
func (l *restartLedger) ended(id string, gen uint64, cancelled bool, cause error) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || (cancelled && errors.Is(cause, core.ErrMoaRestarting)) {
		return
	}
	run := l.state.Running[id]
	if run != nil && gen < run.Gen {
		return
	}
	_, chained := l.state.Chain[id]
	if run == nil && (cancelled || !chained) {
		return
	}
	delete(l.state.Running, id)
	if !cancelled {
		delete(l.state.Chain, id)
	}
	l.saveLocked()
}

// doing updates what the run in flight was asked.
func (l *restartLedger) doing(id, text string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if run := l.state.Running[id]; !l.closed && run != nil && !run.Orderly && run.Doing != text {
		run.Doing = text
		l.saveLocked()
	}
}

// paidWithAPIKey marks the run in flight as paid with the backup API key.
func (l *restartLedger) paidWithAPIKey(id string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if run := l.state.Running[id]; !l.closed && run != nil && !run.APIKey {
		run.APIKey = true
		l.saveLocked()
	}
}

// covers says the next process tells about this session's cut turn.
func (l *restartLedger) covers(id string) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state.Running[id] != nil
}

// markClean records that this process stopped in order. Nothing is written
// after it.
func (l *restartLedger) markClean() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	for i := range l.state.Boots {
		if l.state.Boots[i].ID == l.boot {
			l.state.Boots[i].Clean = true
		}
	}
	l.saveLocked()
	l.closed = true
}

// abandon stops writing the ledger without marking the boot clean: what a
// crash leaves. Tests only.
func (l *restartLedger) abandon() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
}

type restartWake struct {
	id  string
	run ledgerRun
}

// pending is what this boot has to wake, oldest first.
func (l *restartLedger) pending() []restartWake {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]restartWake, 0, len(l.state.Pending))
	for id, run := range l.state.Pending {
		out = append(out, restartWake{id: id, run: *run})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].run.Since.Equal(out[j].run.Since) {
			return out[i].run.Since.Before(out[j].run.Since)
		}
		return out[i].id < out[j].id
	})
	return out
}

// pendingStill keeps the wakes that are still owed: a session resumed by
// someone since the list was read is not woken.
func (l *restartLedger) pendingStill(ws []restartWake) []restartWake {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := ws[:0:0]
	for _, w := range ws {
		if l.state.Pending[w.id] != nil {
			out = append(out, w)
		}
	}
	return out
}

// settled removes handled wakes: woken, told about or left stopped, none of
// them is handled again by a later boot.
func (l *restartLedger) settled(ids ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, id := range ids {
		delete(l.state.Pending, id)
	}
	l.saveLocked()
}

// restartCapture is what a shutdown records about one session it cuts.
type restartCapture struct {
	id   string
	base ledgerRun
	run  ledgerRun
}

// captureRestart records every session the stopping process cuts: a run in
// flight or a subagent alive (background bash jobs alone are not a cut turn).
// It runs before the runs are ended, while the calls in flight and the queue
// still exist.
func (m *Manager) captureRestart() {
	l := m.restart
	if l == nil {
		return
	}
	m.mu.RLock()
	sessions := make([]*ManagedSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		if s != nil {
			sessions = append(sessions, s)
		}
	}
	m.mu.RUnlock()
	var captured []restartCapture
	for _, s := range sessions {
		if c, ok := s.restartCapture(); ok {
			captured = append(captured, c)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	for _, c := range captured {
		old := l.state.Running[c.id]
		if old != nil && old.Orderly {
			continue
		}
		run := c.base
		if old != nil {
			run = *old
			run.Title, run.Detached = c.base.Title, c.base.Detached
		} else {
			run.Boot, run.Since = l.boot, time.Now().UTC()
		}
		run.Orderly, run.Cut, run.Idle = true, time.Now().UTC(), c.run.Idle
		run.Tools, run.Subagents, run.Jobs, run.Queue = c.run.Tools, c.run.Subagents, c.run.Jobs, c.run.Queue
		run.APIKey = run.APIKey || c.run.APIKey
		l.state.Running[c.id] = &run
	}
	l.saveLocked()
}

func (s *ManagedSession) restartCapture() (restartCapture, bool) {
	sctx := s.runtime.Context()
	// An error is at rest like idle (bus.Runtime): the run already ended.
	state := SessionState(s.runtime.State.Current())
	inRun := (state != StateIdle && state != StateError) || (sctx.Agent != nil && sctx.Agent.IsRunning())
	var subs []string
	if s.subagents != nil {
		for _, info := range s.subagents.Snapshot() {
			if info.Status != "running" {
				continue
			}
			label := info.JobID
			if t := firstNonEmpty(info.Title, info.Task); t != "" {
				label += " «" + abridgeRestart(t, 120) + "»"
			}
			subs = append(subs, label)
		}
	}
	if !inRun && len(subs) == 0 {
		return restartCapture{}, false
	}
	c := restartCapture{id: s.ID, base: s.restartBase()}
	c.run.Subagents = subs
	// Only subagents alive (async ones outlive a Stop): no turn was cut.
	c.run.Idle = !inRun
	aggregate, tools, _ := sctx.SnapshotInFlightWithCut()
	for _, tc := range tools {
		if tc.Phase == bus.LiveToolPhaseRunning || tc.Phase == bus.LiveToolPhaseGenerating {
			c.run.Tools = append(c.run.Tools, restartToolLabel(tc.ToolName, tc.Args))
		}
	}
	if s.bashJobs != nil {
		for _, job := range s.bashJobs.Snapshot() {
			if job.Status == "running" {
				c.run.Jobs = append(c.run.Jobs, abridgeRestart(job.Command, 200))
			}
		}
	}
	if sctx.Agent != nil {
		for _, item := range sctx.Agent.PendingSteers() {
			if item.Custom["source"] == core.SourceReaction {
				continue
			}
			text := firstNonEmpty(item.Command, item.Text)
			if text == "" {
				text = "(a message with attachments)"
			}
			c.run.Queue = append(c.run.Queue, abridgeRestart(text, restartTextLimit))
		}
	}
	if pe := aggregate.ProviderExecution; pe.Source != nil && pe.Source.Kind == "api_backup" &&
		(pe.Phase == "awaiting_provider" || pe.Phase == "working") {
		c.run.APIKey = true
	}
	return c, true
}

// restartBase is what the ledger knows about a session whatever it is doing.
func (s *ManagedSession) restartBase() ledgerRun {
	return ledgerRun{
		Title:    s.title(),
		CWD:      s.CWD,
		Owner:    s.restartRole,
		Key:      s.restartKey,
		Detached: s.ownerDetached.Load(),
	}
}

// restartLedgerBarrier is published to wait for the ledger subscriber to
// have handled every event before it.
type restartLedgerBarrier struct {
	ack chan struct{}
}

// subscribeRestartLedger feeds one session's runs to the ledger. One
// SubscribeAll subscriber keeps their order.
func (m *Manager) subscribeRestartLedger(sess *ManagedSession, ownerSession bool) {
	l := m.restart
	if l == nil {
		return
	}
	if m.reports != nil {
		if own, found, err := m.reports.store.FindByDir(sess.CWD); err == nil && found {
			sess.restartKey = own.CodebaseKey
			sess.restartRole = restartRoleChild
			if ownerSession {
				sess.restartRole = restartRoleOwner
			}
		}
	}
	sess.pushUnsubs = append(sess.pushUnsubs, sess.runtime.Bus.SubscribeAll(func(event any) {
		switch e := event.(type) {
		case bus.RunStarted:
			run := sess.restartBase()
			run.Doing = restartDoing(sess.History())
			l.started(sess.ID, e.RunGen, run)
		case bus.UserMessageAppended:
			if restartDoingSource(e.Custom) && strings.TrimSpace(e.Text) != "" {
				l.doing(sess.ID, abridgeRestart(e.Text, restartTextLimit))
			}
		case bus.RunEnded:
			l.ended(sess.ID, e.RunGen, e.Cancelled, e.CancelCause)
		case bus.ProviderExecutionChanged:
			if e.State.Phase == "working" && e.State.Source != nil && e.State.Source.Kind == "api_backup" {
				l.paidWithAPIKey(sess.ID)
			}
		case restartLedgerBarrier:
			close(e.ack)
		}
	}))
}

// recording reports whether the ledger still records this process: not after
// a first Shutdown (a second one finds every runtime closed, and nothing would
// answer a barrier) nor with the switch off.
func (l *restartLedger) recording() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.closed
}

// syncRestartLedger waits until the ledger has seen every event published so
// far for this session, so a run that ended on its own during the shutdown
// drain is not taken for a cut one.
func (s *ManagedSession) syncRestartLedger() {
	ack := make(chan struct{})
	s.runtime.Bus.Publish(restartLedgerBarrier{ack: ack})
	select {
	case <-ack:
	case <-time.After(2 * time.Second):
		slog.Warn("restart ledger: subscriber did not catch up before shutdown", "session", s.ID)
	}
}

// restartDoing is the last thing a person, the owner or a schedule asked.
func restartDoing(msgs []core.AgentMessage) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		msg := msgs[i]
		if msg.Role != "user" || !restartDoingSource(msg.Custom) {
			continue
		}
		var b strings.Builder
		for _, c := range msg.Content {
			b.WriteString(c.Text)
		}
		if text := strings.TrimSpace(b.String()); text != "" {
			return abridgeRestart(text, restartTextLimit)
		}
	}
	return ""
}

func restartDoingSource(custom map[string]any) bool {
	source, _ := custom["source"].(string)
	return source == "" || source == "owner" || source == "schedule" || source == core.SourceRemoteMCP
}

func restartToolLabel(name string, args map[string]any) string {
	if cmd, ok := args["command"].(string); ok && name == "bash" {
		return "bash: " + abridgeRestart(cmd, 200)
	}
	if len(args) == 0 {
		return name
	}
	data, err := json.Marshal(args)
	if err != nil {
		return name
	}
	return name + " " + abridgeRestart(string(data), 200)
}

func abridgeRestart(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) <= limit {
		return text
	}
	return cutAtRuneBoundary(text, limit) + "…"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

// startRestartWake starts waking what the last process cut. The goroutine is
// the manager's: Shutdown cancels it and waits before it looks at the loaded
// sessions.
func (m *Manager) startRestartWake() {
	l := m.restart
	if l == nil {
		return
	}
	work := l.pending()
	if len(work) == 0 && len(l.expired) == 0 {
		return
	}
	ctx, cancel := context.WithCancel(m.baseCtx)
	done := make(chan struct{})
	l.mu.Lock()
	l.wakeCancel, l.wakeDone = cancel, done
	l.mu.Unlock()
	go func() {
		defer close(done)
		m.wakeAfterRestart(ctx, l, work)
	}()
}

// stopRestartWake cancels the wake goroutine and waits for it.
func (m *Manager) stopRestartWake() {
	l := m.restart
	if l == nil {
		return
	}
	l.mu.Lock()
	cancel, done := l.wakeCancel, l.wakeDone
	l.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
}

// restartGroup is one conversation to wake or tell: a loose session, or an
// owner with the sessions of its project that were cut (its own included).
type restartGroup struct {
	loose    *restartWake
	key      string
	owner    owner.Owner
	sessions []restartWake
}

func (g restartGroup) ids() []string {
	if g.loose != nil {
		return []string{g.loose.id}
	}
	out := make([]string, 0, len(g.sessions))
	for _, w := range g.sessions {
		out = append(out, w.id)
	}
	return out
}

// ownRun is the owner's own conversation, if the restart cut it.
func (g restartGroup) ownRun() *restartWake {
	for i := range g.sessions {
		if g.sessions[i].id == g.owner.SessionID {
			return &g.sessions[i]
		}
	}
	return nil
}

func (m *Manager) restartGroups(work []restartWake) []restartGroup {
	var loose, owned []restartGroup
	byKey := map[string]int{}
	for i := range work {
		w := work[i]
		own, ok := m.restartOwnerOf(w.run)
		if !ok {
			loose = append(loose, restartGroup{loose: &w})
			continue
		}
		idx, seen := byKey[own.CodebaseKey]
		if !seen {
			idx = len(owned)
			byKey[own.CodebaseKey] = idx
			owned = append(owned, restartGroup{key: own.CodebaseKey, owner: own})
		}
		owned[idx].sessions = append(owned[idx].sessions, w)
	}
	// Loose sessions first: by the time an owner reads, nothing loose is
	// still waiting for its turn.
	return append(loose, owned...)
}

// restartOwnerOf is the owner a cut session answers to, if it still exists
// and the session still reports to it.
func (m *Manager) restartOwnerOf(run ledgerRun) (owner.Owner, bool) {
	if m.reports == nil || run.Key == "" || run.Owner == "" || (run.Owner == restartRoleChild && run.Detached) {
		return owner.Owner{}, false
	}
	own, found, err := m.reports.store.FindByCodebase(run.Key)
	if err != nil || !found || own.SessionID == "" {
		return owner.Owner{}, false
	}
	return own, true
}

// all is every cut session of the group.
func (g restartGroup) all() []restartWake {
	if g.loose != nil {
		return []restartWake{*g.loose}
	}
	return g.sessions
}

// restartOutcome is what became of one conversation, for the news.
type restartOutcome struct {
	g     restartGroup
	block string
	err   error
	// quiet: the owner got the list in its conversation, without a turn.
	quiet bool
}

func (m *Manager) wakeAfterRestart(ctx context.Context, l *restartLedger, work []restartWake) {
	var outcomes []restartOutcome
	// One news item for the whole restart, also when the stop of this
	// process ends the wake halfway: what was not reached yet stays pending.
	defer func() {
		if !l.off {
			m.publishRestartNews(l, outcomes)
		}
	}()
	if !sleepCtx(ctx, restartWakeDelay) {
		return
	}
	woken := 0
	for _, g := range m.restartGroups(work) {
		if ctx.Err() != nil {
			return
		}
		// Someone resumed it meanwhile (the user wrote to it): its wake is
		// dropped, note and all.
		if g.loose != nil {
			if len(l.pendingStill(g.all())) == 0 {
				continue
			}
		} else if g.sessions = l.pendingStill(g.sessions); len(g.sessions) == 0 {
			continue
		}
		block := l.restartBlock(g)
		// A blocked owner still gets the list of what was cut, without a turn.
		quiet := g.loose == nil && block != ""
		if g.loose != nil && block != "" {
			outcomes = append(outcomes, restartOutcome{g: g, block: block})
			l.settled(g.ids()...)
			continue
		}
		if !quiet && woken > 0 && woken%2 == 0 && !sleepCtx(ctx, restartWakeInterval) {
			return
		}
		var err error
		if g.loose != nil {
			err = m.wakeLoose(ctx, g.loose, l.boot)
		} else {
			err = m.tellOwner(ctx, g, l, quiet)
		}
		if errors.Is(err, ErrNotFound) || errors.Is(err, session.ErrNotFound) {
			// Deleted since: there is nothing left to wake or tell.
			l.settled(g.ids()...)
			continue
		}
		if err != nil && ctx.Err() != nil {
			return // stopped while waiting: the next start handles it
		}
		if err != nil {
			slog.Warn("restart: could not wake a cut session", "sessions", g.ids(), "error", err)
		} else if !quiet {
			woken++
		}
		outcomes = append(outcomes, restartOutcome{g: g, block: block, err: err, quiet: quiet})
		l.settled(g.ids()...)
	}
}

// restartBlock is why a group is not woken: the switch off or safe mode for
// every one, and for a loose session or an owner's own conversation, the
// limits of its own run.
func (l *restartLedger) restartBlock(g restartGroup) string {
	switch {
	case l.off:
		return restartBlockOff
	case l.safe:
		return restartBlockSafeMode
	}
	run := g.loose
	if run == nil {
		run = g.ownRun()
	}
	switch {
	case run == nil:
		return ""
	case run.run.Chain >= 2:
		return restartBlockTwice
	case run.run.APIKey:
		return restartBlockAPIKey
	}
	return ""
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// loadForRestart is the loaded session, loading it if needed. If someone
// else is loading it right now, it waits for that load (bounded, and never
// past ctx) instead of sending into a session that is not there yet.
func (m *Manager) loadForRestart(ctx context.Context, id string) (*ManagedSession, error) {
	if s, ok := m.Get(id); ok {
		return s, nil
	}
	s, err := m.ResumeSession(id)
	if err == nil || !errors.Is(err, ErrBusy) {
		return s, err
	}
	deadline := time.NewTimer(restartBusyWait)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if s, ok := m.Get(id); ok {
			return s, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, err
		case <-tick.C:
		}
	}
}

// restartBootAt is when this process started (now without a ledger).
func (m *Manager) restartBootAt() time.Time {
	if l := m.restart; l != nil {
		return l.bootAt
	}
	return time.Now().UTC()
}

// restartNoteAt is the time a note gives: when moa stopped, or after a crash,
// when it started again.
func restartNoteAt(run ledgerRun, bootAt time.Time) time.Time {
	if run.Orderly && !run.Cut.IsZero() {
		return run.Cut
	}
	return bootAt
}

// wakeLoose gives a cut session a turn with the note, never paid with the
// backup API key. A session already busy (someone wrote to it first) gets the
// note as its next message.
func (m *Manager) wakeLoose(ctx context.Context, w *restartWake, boot string) error {
	if _, err := m.loadForRestart(ctx, w.id); err != nil {
		return err
	}
	custom := map[string]any{"source": restartSource, "boot": boot, "crashed": !w.run.Orderly, core.CustomNoAPIBackup: true}
	_, _, _, err := m.send(w.id, restartNoteText(w.run, restartNoteAt(w.run, m.restartBootAt())), nil, "", "", custom)
	return err
}

// tellOwner hands the owner one notice listing its cut sessions: through the
// reports outbox and its batching window, or, for an owner that is not to be
// woken (quiet), straight into its conversation without a turn.
func (m *Manager) tellOwner(ctx context.Context, g restartGroup, l *restartLedger, quiet bool) error {
	rep := owner.Report{ID: "restart-" + l.boot, Status: reportStatusRestart}
	crashed := false
	var cut time.Time
	for _, w := range g.sessions {
		crashed = crashed || !w.run.Orderly
		if w.run.Cut.After(cut) {
			cut = w.run.Cut
		}
		rep.RestartSessions = append(rep.RestartSessions, owner.ReportRestartSession{
			SessionID: w.id,
			Title:     w.run.Title,
			Own:       w.id == g.owner.SessionID,
			Crashed:   !w.run.Orderly,
			Doing:     w.run.Doing,
			Tools:     w.run.Tools,
			Subagents: w.run.Subagents,
			Jobs:      w.run.Jobs,
			Queue:     w.run.Queue,
			Chain:     w.run.Chain,
			APIKey:    w.run.APIKey,
			Idle:      w.run.Idle,
		})
	}
	if crashed || cut.IsZero() {
		cut = l.bootAt
	}
	rep.At = cut.Format(time.RFC3339)
	if quiet {
		return m.appendOwnerNotice(ctx, g.owner, rep)
	}
	if !m.reports.add(g.key, rep) {
		return errors.New("the owner notice could not be saved")
	}
	return nil
}

// appendOwnerNotice puts the restart notice in the owner's conversation
// without starting a turn: the owner is not to be resumed on its own, but
// the list of what was cut has to be there when someone next writes to it.
// An owner someone is already talking to gets it as its next message.
func (m *Manager) appendOwnerNotice(ctx context.Context, own owner.Owner, rep owner.Report) error {
	sess, err := m.loadForRestart(ctx, own.SessionID)
	if err != nil {
		return err
	}
	text := reportsMessage(own, []owner.Report{rep})
	custom := map[string]any{"source": reportSource, "batch": rep.ID, "count": 1, "sessions": restartReportSessions(rep)}
	msg := core.AgentMessage{Message: core.NewUserMessage(text), Custom: custom}
	msg.EnsureMsgID()
	err = func() error {
		sess.lifecycle.RLock()
		defer sess.lifecycle.RUnlock()
		if sess.closing.Load() {
			return ErrNotFound
		}
		return sess.runtime.Bus.Execute(bus.AppendToConversation{SessionID: sess.ID, Message: msg})
	}()
	if err != nil {
		if state := sess.runtime.State.Current(); state == bus.StateRunning || state == bus.StatePermission {
			custom[core.CustomNoAPIBackup] = true
			_, _, _, err = m.send(sess.ID, text, nil, "", "", custom)
		}
		return err
	}
	sess.runtime.Bus.Publish(bus.CommandExecuted{SessionID: sess.ID, Command: "event", Messages: sess.runtime.Context().Agent.Messages()})
	return sess.runtime.Flush()
}

// restartReportSessions are the rows the client shows for a restart notice.
func restartReportSessions(rep owner.Report) []map[string]string {
	var out []map[string]string
	for _, cut := range rep.RestartSessions {
		if !cut.Own {
			out = append(out, map[string]string{"id": cut.SessionID, "title": cut.Title, "status": reportStatusRestart, "origin": ""})
		}
	}
	return out
}

const restartEffectsWarning = "It may or may not have had effects; check the real state before repeating it; " +
	"never repeat a push, deploy or message to third parties without checking."

// restartNoteText is the fixed note a woken session reads. It states facts;
// the agent decides what to do with them.
func restartNoteText(run ledgerRun, at time.Time) string {
	var b strings.Builder
	switch {
	case run.Orderly && run.Idle:
		fmt.Fprintf(&b, "moa restarted at %s UTC. No turn of yours was running, but subagents you had launched died with it.\n", at.Format("15:04"))
	case run.Orderly:
		fmt.Fprintf(&b, "moa restarted at %s UTC while you were working, and your turn was cut.\n", at.Format("15:04"))
	default:
		fmt.Fprintf(&b, "moa stopped unexpectedly while you were working (it crashed) and started again at %s UTC: "+
			"your last turn may not have been saved, so what you did since your last saved message may be missing here "+
			"while its effects are real.\n", at.Format("15:04"))
	}
	switch {
	case len(run.Tools) > 0:
		for _, t := range run.Tools {
			fmt.Fprintf(&b, "- Cut while running: `%s`. %s\n", t, restartEffectsWarning)
		}
	case !run.Orderly:
		fmt.Fprintf(&b, "- What was running is unknown. %s\n", restartEffectsWarning)
	}
	if len(run.Subagents) > 0 {
		fmt.Fprintf(&b, "- Subagents that died: %s. Resume one with the subagent tool's resume=<job id> if you still need it.\n",
			strings.Join(run.Subagents, ", "))
	}
	if len(run.Jobs) > 0 {
		fmt.Fprintf(&b, "- Background bash jobs that died: `%s`.\n", strings.Join(run.Jobs, "`, `"))
	}
	if len(run.Queue) > 0 {
		b.WriteString("- Messages that were queued for you and never delivered:\n")
		for _, q := range run.Queue {
			fmt.Fprintf(&b, "  «%s»\n", q)
		}
	}
	b.WriteString("Decide how to continue from here.")
	return b.String()
}

// restartNotOnYourOwn closes the line of a session the owner must not resume
// by itself.
const restartNotOnYourOwn = "do not resume it unless the user asks you to or has checked it"

// writeRestartSessions renders the owner's restart notice.
func writeRestartSessions(b *strings.Builder, rep owner.Report) {
	crashed := false
	for _, s := range rep.RestartSessions {
		crashed = crashed || s.Crashed
	}
	when := ""
	if at, err := time.Parse(time.RFC3339, rep.At); err == nil {
		when = " at " + at.UTC().Format("15:04") + " UTC"
	}
	if crashed {
		fmt.Fprintf(b, "- moa crashed and started again%s. It cut these sessions of your project; their last turn may not have been saved.", when)
	} else {
		fmt.Fprintf(b, "- moa restarted%s and cut these sessions of your project.", when)
	}
	b.WriteString(" None of them continues on its own: check what each one left done, then decide which to resume and how (sessions send).\n")
	for _, s := range rep.RestartSessions {
		if s.Own {
			b.WriteString("  - your own conversation was cut too\n")
		} else {
			fmt.Fprintf(b, "  - %s — %s\n", s.SessionID, strings.TrimSpace(s.Title))
		}
		if s.Idle {
			b.WriteString("    no turn was running; only the subagents it had launched died\n")
		}
		if s.Doing != "" {
			fmt.Fprintf(b, "    was doing: %s\n", s.Doing)
		}
		for _, t := range s.Tools {
			fmt.Fprintf(b, "    cut while running: `%s` — it may or may not have had effects; check the real state before repeating it\n", t)
		}
		if len(s.Subagents) > 0 {
			fmt.Fprintf(b, "    subagents that died: %s (the session can resume them with resume=<job id>)\n", strings.Join(s.Subagents, ", "))
		}
		if len(s.Jobs) > 0 {
			fmt.Fprintf(b, "    background bash jobs that died: `%s`\n", strings.Join(s.Jobs, "`, `"))
		}
		for _, q := range s.Queue {
			fmt.Fprintf(b, "    queued and never delivered: «%s»\n", q)
		}
		if s.APIKey {
			fmt.Fprintf(b, "    its turn was paid with the backup API key: %s\n", restartNotOnYourOwn)
		}
		if s.Chain >= 2 {
			fmt.Fprintf(b, "    cut by %d restarts in a row: %s\n", s.Chain, restartNotOnYourOwn)
		}
	}
}

// publishRestartNews tells the user in For you, in one item per restart,
// what it cut and what became of each conversation: woken, its owner told,
// or left stopped and why. It is filed under no session, so no model reads it
// as something it said.
func (m *Manager) publishRestartNews(l *restartLedger, outcomes []restartOutcome) {
	if m.tasks == nil || (len(outcomes) == 0 && len(l.expired) == 0) {
		return
	}
	var resumed, told, stopped []string
	crashed, cut := false, 0
	for _, o := range outcomes {
		for _, w := range o.g.all() {
			crashed = crashed || !w.run.Orderly
			cut++
		}
		if o.g.loose != nil {
			title := restartTitle(o.g.loose.run.Title)
			switch {
			case o.err != nil:
				stopped = append(stopped, fmt.Sprintf("%s: moa could not wake it (%v).", title, o.err))
			case o.block != "":
				stopped = append(stopped, title+": "+restartBlockText(o.block))
			default:
				resumed = append(resumed, title+m.restartWaitingText(o.g.loose.id))
			}
			continue
		}
		name := restartTitle(o.g.owner.Name)
		own := o.g.ownRun() != nil
		children := len(o.g.sessions)
		if own {
			children--
		}
		what := restartCutCount(children, own)
		switch {
		case o.err != nil:
			stopped = append(stopped, fmt.Sprintf("%s (%s): moa could not tell it (%v).", name, what, o.err))
		case o.quiet:
			stopped = append(stopped, fmt.Sprintf("%s (%s): %s It has the list in its conversation.", name, what, restartBlockText(o.block)))
		default:
			told = append(told, fmt.Sprintf("%s: %s", name, what))
		}
	}
	for _, w := range l.expired {
		cut++
		stopped = append(stopped, fmt.Sprintf("%s: cut at %s UTC, more than an hour before moa started again.",
			restartTitle(w.run.Title), w.run.Cut.UTC().Format("Jan 2 15:04")))
	}
	sessions := "1 session"
	if cut != 1 {
		sessions = fmt.Sprintf("%d sessions", cut)
	}
	in := tasks.NewsInput{SessionID: systemNewsSession, Key: "restart/" + l.boot, Kind: tasks.NewsInfo,
		Title: "moa restarted and cut " + sessions}
	if crashed {
		in.Title = "moa crashed and cut " + sessions
	}
	var b strings.Builder
	section := func(head string, lines []string) {
		if len(lines) == 0 {
			return
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(head + "\n")
		for _, line := range lines {
			b.WriteString("- " + line + "\n")
		}
	}
	section("Resumed with a note of what was cut:", resumed)
	section("Their owner was told and decides which to resume:", told)
	section("Not resumed. Open each and tell it to continue:", stopped)
	in.Body = b.String()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := m.publishNews(ctx, in); err != nil {
		slog.Warn("restart: news not published", "error", err)
	}
}

// restartWaitingText says a woken session is waiting for the plan: its wake
// never uses the backup API key.
func (m *Manager) restartWaitingText(id string) string {
	s, ok := m.Get(id)
	if !ok {
		return ""
	}
	aggregate, _, _ := s.runtime.Context().SnapshotInFlightWithCut()
	pe := aggregate.ProviderExecution
	if pe.Phase != "provider_wait" || pe.Wait == nil || pe.Wait.Kind != "quota_confirmed" {
		return ""
	}
	return fmt.Sprintf(" (waiting for the plan's limit to reset at %s UTC; the API key is not used)", pe.Wait.NextAttemptAt.UTC().Format("15:04"))
}

func restartTitle(title string) string {
	if title = strings.TrimSpace(title); title != "" {
		return title
	}
	return "A session"
}

func restartCutCount(children int, own bool) string {
	var parts []string
	if own {
		parts = append(parts, "its own conversation")
	}
	switch children {
	case 0:
	case 1:
		parts = append(parts, "1 of its sessions")
	default:
		parts = append(parts, fmt.Sprintf("%d of its sessions", children))
	}
	return strings.Join(parts, " and ")
}

func restartBlockText(block string) string {
	switch block {
	case restartBlockSafeMode:
		return "moa crashed twice in a row, so nothing was resumed on its own."
	case restartBlockTwice:
		return "Restarts cut it twice in a row, so it was not resumed again on its own."
	case restartBlockAPIKey:
		return "Its turn was being paid with the backup API key, which is never repeated on its own."
	}
	return "It was not resumed on its own."
}
