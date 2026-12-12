package subagent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/e-aleixandre/moa/pkg/agent"
	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

// Sentinel errors returned by promote/Promote, distinguishable by callers
// (e.g. pkg/serve maps them to specific HTTP statuses).
var (
	ErrUnknownJob = errors.New("unknown job ID")
	ErrNotSync    = errors.New("subagent is already async")
	ErrNotRunning = errors.New("subagent already finished")
)

const (
	statusRunning    = "running"
	statusCancelling = "cancelling"
	statusCompleted  = "completed"
	statusFailed     = "failed"
	statusCancelled  = "cancelled"
)

var fallbackJobCounter atomic.Uint64

type job struct {
	mu                    sync.Mutex
	id                    string
	originToolCallID      string
	task                  string
	title                 string
	model                 string
	thinking              string
	status                string
	result                string
	err                   string
	progress              [8]string
	progIdx               int
	progLen               int
	cancel                context.CancelFunc
	done                  chan struct{}
	promoted              chan struct{}
	startedAt             time.Time
	finishedAt            time.Time
	sync                  bool // true when this job runs synchronously (blocking the parent tool call)
	waiters               int  // number of subagent_wait calls currently blocked on this job
	resultClaimed         bool // completion result owner: a waiter or async notification
	notifyAsyncCompletion bool // async notification owns the terminal result
	childAgent            *agent.Agent
	// daybreak is whether the child runs with the Daybreak program, set at
	// launch or by its own reconfiguration: a parent's later change does not
	// reach a running child.
	daybreak bool
	// systemPrompt is the prompt the child runs with, saved with its
	// transcript so a resume sends the same one.
	systemPrompt string
	messages     []core.AgentMessage
	usage        *core.Usage
	costUSD      float64
	// contextPct is how full the child's OWN context window is (0-100), or -1
	// when its model is unknown so no window can be measured. The parent's
	// percentage says nothing about a child: they hold different transcripts
	// and often run different models, so a UI zoomed into the child has to
	// read this one.
	contextPct int
	// ctxTokens and cacheExpires describe the child's conversation for a
	// resume decision: its context size and when its prompt cache goes cold.
	// Zero when unknown (no request yet, or a provider with no known window).
	ctxTokens    int
	cacheExpires time.Time
	// accentIndex is a per-session creation ordinal (0, 1, 2, ...) assigned
	// when the job is created, monotonically increasing and never reused
	// (even once earlier subagents finish). It lets clients derive a stable
	// accent color that survives WS reconnects, unlike deriving the index
	// from the subagent's position in a Go map (non-deterministic order,
	// and finished subagents are dropped from the reconnect snapshot).
	accentIndex int
	// endedTools are the child's calls that ended while a sibling in their
	// batch still runs: their results reach messages only with the whole
	// batch, so a client rebuilding the child from messages alone would show
	// them as still running.
	endedTools []bus.LiveToolCall
}

type jobSnapshot struct {
	ID               string
	OriginToolCallID string
	Task             string
	Title            string
	Model            string
	Thinking         string
	Status           string
	Result           string
	Error            string
	Progress         []string
	StartedAt        time.Time
	FinishedAt       time.Time
	Sync             bool
	Usage            *core.Usage
	CostUSD          float64
	ContextPercent   int
	ContextTokens    int
	CacheExpiresAt   time.Time
	AccentIndex      int
	Daybreak         bool
}

type jobStore struct {
	mu         sync.RWMutex
	jobs       map[string]*job
	nextAccent int
	// onChildEvent is Config.OnChildEvent, set once by RegisterAll before any
	// job exists. The store needs it for the child-queue events that no agent
	// emits: a message queued (or redirected, or recalled) by the parent's
	// tool or by the owner from the subagent view must reach every client
	// showing that child's queue, just like the session's own queue.
	onChildEvent func(jobID string, inner any)
}

func newJobStore() *jobStore {
	return &jobStore{jobs: make(map[string]*job)}
}

func (s *jobStore) create(task, model string, cancel context.CancelFunc, thinking ...string) *job {
	return s.createJob(task, model, cancel, false, "", thinking...)
}

func (s *jobStore) createWithOrigin(task, model string, cancel context.CancelFunc, originToolCallID string, thinking ...string) *job {
	return s.createJob(task, model, cancel, false, originToolCallID, thinking...)
}

// createSync creates a job for a synchronous subagent run (sync=true), so
// that live-agent tracking (tray, subagent_status, count) has a single
// source of truth across sync and async subagents.
func (s *jobStore) createSync(task, model string, cancel context.CancelFunc, thinking ...string) *job {
	return s.createJob(task, model, cancel, true, "", thinking...)
}

func (s *jobStore) createSyncWithOrigin(task, model string, cancel context.CancelFunc, originToolCallID string, thinking ...string) *job {
	return s.createJob(task, model, cancel, true, originToolCallID, thinking...)
}

func (s *jobStore) createJob(task, model string, cancel context.CancelFunc, sync bool, originToolCallID string, thinking ...string) *job {
	thinkingLevel := ""
	if len(thinking) > 0 {
		thinkingLevel = thinking[0]
	}
	for {
		id := randomJobID()
		j := &job{
			id:               id,
			originToolCallID: originToolCallID,
			task:             task,
			model:            model,
			thinking:         thinkingLevel,
			status:           statusRunning,
			cancel:           cancel,
			done:             make(chan struct{}),
			promoted:         make(chan struct{}),
			startedAt:        time.Now(),
			sync:             sync,
			// Unknown until the child closes its first message, which is also
			// when there is a transcript worth measuring.
			contextPct: -1,
		}

		s.mu.Lock()
		if _, exists := s.jobs[id]; !exists {
			// accentIndex is the job's creation ordinal within this store
			// (one store per session): assigned once here, under the same
			// lock that guards the map, and never reused — nextAccent only
			// increments, so a finished/removed subagent never frees up its
			// slot for a later one to collide with.
			j.accentIndex = s.nextAccent
			s.nextAccent++
			s.jobs[id] = j
			s.mu.Unlock()
			return j
		}
		s.mu.Unlock()
	}
}

func (s *jobStore) setChildAgent(id string, a *agent.Agent) {
	j, ok := s.get(id)
	if !ok {
		return
	}
	j.mu.Lock()
	j.childAgent = a
	j.mu.Unlock()
}

func (j *job) getChildAgent() *agent.Agent {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.childAgent
}

// isPromoted reports whether this job's promoted channel has been closed,
// i.e. it was flipped from sync to async while running. Non-blocking.
func (j *job) isPromoted() bool {
	select {
	case <-j.promoted:
		return true
	default:
		return false
	}
}

// isSync reports whether this job is currently running in sync mode
// (blocking its parent's tool call). Reads under j.mu since promote() may
// flip it concurrently.
func (j *job) isSync() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.sync
}

func (s *jobStore) get(id string) (*job, bool) {
	s.mu.RLock()
	j, ok := s.jobs[id]
	s.mu.RUnlock()
	return j, ok
}

func (s *jobStore) snapshot(id string) (jobSnapshot, bool) {
	j, ok := s.get(id)
	if !ok {
		return jobSnapshot{}, false
	}

	j.mu.Lock()
	defer j.mu.Unlock()
	return snapshotLocked(j), true
}

func snapshotLocked(j *job) jobSnapshot {
	progress := make([]string, 0, j.progLen)
	if j.progLen > 0 {
		start := (j.progIdx - j.progLen + len(j.progress)) % len(j.progress)
		for i := 0; i < j.progLen; i++ {
			idx := (start + i) % len(j.progress)
			progress = append(progress, j.progress[idx])
		}
	}
	return jobSnapshot{
		ID:               j.id,
		OriginToolCallID: j.originToolCallID,
		Task:             j.task,
		Title:            j.title,
		Model:            j.model,
		Thinking:         j.thinking,
		Status:           j.status,
		Result:           j.result,
		Error:            j.err,
		Progress:         progress,
		StartedAt:        j.startedAt,
		FinishedAt:       j.finishedAt,
		Sync:             j.sync,
		Usage:            j.usage,
		CostUSD:          j.costUSD,
		ContextPercent:   j.contextPct,
		ContextTokens:    j.ctxTokens,
		CacheExpiresAt:   j.cacheExpires,
		AccentIndex:      j.accentIndex,
		Daybreak:         j.daybreak,
	}
}

// setDaybreak records the child's Daybreak program before it starts.
func (s *jobStore) setDaybreak(id string, on bool) {
	j, ok := s.get(id)
	if !ok {
		return
	}
	j.mu.Lock()
	j.daybreak = on
	j.mu.Unlock()
}

func (s *jobStore) setSystemPrompt(id, prompt string) {
	j, ok := s.get(id)
	if !ok {
		return
	}
	j.mu.Lock()
	j.systemPrompt = prompt
	j.mu.Unlock()
}

func (s *jobStore) systemPrompt(id string) string {
	j, ok := s.get(id)
	if !ok {
		return ""
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.systemPrompt
}

func (s *jobStore) setTitle(id, title string) {
	j, ok := s.get(id)
	if !ok || title == "" {
		return
	}
	j.mu.Lock()
	if j.title == "" {
		j.title = title
	}
	j.mu.Unlock()
}

// setMessages stores a defensive deep copy of the child's message list.
// Kept separate from snapshotLocked so that subagent_status (called
// frequently while polling) never copies the full transcript.
func (s *jobStore) setMessages(id string, msgs []core.AgentMessage) {
	j, ok := s.get(id)
	if !ok {
		return
	}
	copied := make([]core.AgentMessage, len(msgs))
	for i, m := range msgs {
		copied[i] = session.DeepCopyMessage(m)
	}
	j.mu.Lock()
	j.messages = copied
	j.endedTools = withoutLandedResults(j.endedTools, copied)
	j.mu.Unlock()
}

// endTool records a child call that ended; setMessages drops it once its
// result is in the stored history.
func (s *jobStore) endTool(id string, call bus.LiveToolCall) {
	j, ok := s.get(id)
	if !ok || call.ToolCallID == "" {
		return
	}
	j.mu.Lock()
	j.endedTools = append(j.endedTools, call)
	j.mu.Unlock()
}

// endedTools returns a copy of the calls that ended ahead of their batch.
func (s *jobStore) endedTools(id string) []bus.LiveToolCall {
	j, ok := s.get(id)
	if !ok {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.endedTools) == 0 {
		return nil
	}
	return append([]bus.LiveToolCall(nil), j.endedTools...)
}

func withoutLandedResults(calls []bus.LiveToolCall, msgs []core.AgentMessage) []bus.LiveToolCall {
	if len(calls) == 0 {
		return calls
	}
	landed := make(map[string]bool)
	for _, m := range msgs {
		if m.Role == "tool_result" {
			landed[m.ToolCallID] = true
		}
	}
	kept := calls[:0]
	for _, c := range calls {
		if !landed[c.ToolCallID] {
			kept = append(kept, c)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return kept
}

// messages returns a defensive deep copy of the stored message list for id.
func (s *jobStore) messages(id string) []core.AgentMessage {
	j, ok := s.get(id)
	if !ok {
		return nil
	}
	j.mu.Lock()
	src := j.messages
	j.mu.Unlock()
	copied := make([]core.AgentMessage, len(src))
	for i, m := range src {
		copied[i] = session.DeepCopyMessage(m)
	}
	return copied
}

// setUsage records the child's aggregated usage/cost and context fill on the
// job, so that subagent_status can surface tokens/cost while the job is still
// running or after it completes, and a reconnecting client can restore the
// child's own context reading instead of starting blank.
func (s *jobStore) setUsage(id string, usage *core.Usage, costUSD float64, contextPct int) {
	j, ok := s.get(id)
	if !ok {
		return
	}
	j.mu.Lock()
	j.usage = usage
	j.costUSD = costUSD
	j.contextPct = contextPct
	j.mu.Unlock()
}

// setCache records the child's context size and cache expiry (see job.ctxTokens).
func (s *jobStore) setCache(id string, tokens int, expires time.Time) {
	j, ok := s.get(id)
	if !ok {
		return
	}
	j.mu.Lock()
	j.ctxTokens = tokens
	// A keep-alive ping may have refreshed the cache after the last message;
	// the expiry never moves backwards.
	if expires.After(j.cacheExpires) {
		j.cacheExpires = expires
	}
	j.mu.Unlock()
}

// touchCache records that a keep-alive ping refreshed the child's cache at
// the given time, which no message in its transcript shows.
func (s *jobStore) touchCache(id, provider, model string, at time.Time) {
	j, ok := s.get(id)
	if !ok {
		return
	}
	expires := core.CacheExpiry(provider, model, false, at)
	j.mu.Lock()
	if expires.After(j.cacheExpires) {
		j.cacheExpires = expires
	}
	j.mu.Unlock()
}

func (s *jobStore) addProgress(id, line string) {
	j, ok := s.get(id)
	if !ok {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.progress[j.progIdx] = line
	j.progIdx = (j.progIdx + 1) % len(j.progress)
	if j.progLen < len(j.progress) {
		j.progLen++
	}
}

func (s *jobStore) setCompleted(id, result string) {
	j, ok := s.get(id)
	if !ok {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.status == statusCancelled || j.status == statusFailed || j.status == statusCompleted {
		return
	}
	j.status = statusCompleted
	j.result = result
	j.err = ""
	j.finishedAt = time.Now()
	claimTerminalResultLocked(j)
}

func (s *jobStore) setFailed(id, err string) {
	j, ok := s.get(id)
	if !ok {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.status == statusCancelled || j.status == statusCompleted || j.status == statusFailed {
		return
	}
	j.status = statusFailed
	j.err = err
	j.finishedAt = time.Now()
	claimTerminalResultLocked(j)
}

func (s *jobStore) setCancelled(id string) {
	j, ok := s.get(id)
	if !ok {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.status == statusCompleted || j.status == statusFailed || j.status == statusCancelled {
		return
	}
	j.status = statusCancelled
	j.err = ""
	j.finishedAt = time.Now()
	claimTerminalResultLocked(j)
}

func claimTerminalResultLocked(j *job) {
	// resultClaimed is the single one-time token for delivering the full result
	// to the model, shared by the async notification lane and subagent_wait.
	// When no waiter is registered, the async notification owns delivery and
	// claims now; when a waiter is blocked, the notification is suppressed and
	// the waiter claims on wake.
	notify := j.waiters == 0
	j.notifyAsyncCompletion = notify
	if notify {
		j.resultClaimed = true
	}
}

func (s *jobStore) requestCancel(id string) (*job, jobSnapshot, bool) {
	j, ok := s.get(id)
	if !ok {
		return nil, jobSnapshot{}, false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	snap := snapshotLocked(j)
	if j.status != statusRunning {
		return j, snap, false
	}
	j.status = statusCancelling
	return j, snapshotLocked(j), true
}

// promote flips a running sync job to async, unblocking its parent's
// blocking tool call while the child keeps running in the background.
// Locking j.mu here linearizes promote against setCompleted/setFailed/
// setCancelled (also taken under j.mu), so a promote-vs-finish race can never
// result in double delivery of the result.
func (s *jobStore) promote(id string) error {
	j, ok := s.get(id)
	if !ok {
		return ErrUnknownJob
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.sync {
		return ErrNotSync
	}
	if j.status != statusRunning {
		return ErrNotRunning
	}
	j.sync = false
	close(j.promoted)
	return nil
}

// claimAsyncCompletion consumes the async completion claim selected when the
// terminal state was set. This runs before done is closed, so a fast-path wait
// can only read an already-owned result, never cause a second notification.
func (j *job) claimAsyncCompletion() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.notifyAsyncCompletion {
		return false
	}
	j.notifyAsyncCompletion = false
	return true
}

// wait blocks until the job finishes, the context is cancelled, or timeout
// elapses (timeout <= 0 waits indefinitely). It returns the job snapshot and a
// delivered flag. If the job finished (even if ctx/timeout also fired) the
// snapshot is terminal.
//
// delivered reports whether THIS call owns the one-time full-result delivery to
// the model. It is true when the wait consumes the completion result (a blocked
// waiter, or the first caller to reach a terminal job before the async
// notification claimed it). It is false when the async notification already
// delivered the result — the caller returns a brief acknowledgment instead of
// re-dumping the same result the model already saw.
func (s *jobStore) wait(ctx context.Context, id string, timeout time.Duration) (jobSnapshot, bool, error) {
	j, ok := s.get(id)
	if !ok {
		return jobSnapshot{}, false, ErrUnknownJob
	}
	j.mu.Lock()
	if j.status == statusCompleted || j.status == statusFailed || j.status == statusCancelled {
		delivered := !j.resultClaimed
		j.resultClaimed = true
		snap := snapshotLocked(j)
		j.mu.Unlock()
		return snap, delivered, nil
	}
	j.waiters++
	done := j.done
	j.mu.Unlock()

	var timer *time.Timer
	var timeoutCh <-chan time.Time
	if timeout > 0 {
		timer = time.NewTimer(timeout)
		timeoutCh = timer.C
	}
	select {
	case <-done:
	case <-ctx.Done():
	case <-timeoutCh:
	}
	if timer != nil {
		timer.Stop()
	}

	j.mu.Lock()
	defer j.mu.Unlock()
	if j.waiters > 0 {
		j.waiters--
	}
	snap := snapshotLocked(j)
	if j.status == statusCompleted || j.status == statusFailed || j.status == statusCancelled {
		delivered := !j.resultClaimed
		j.resultClaimed = true
		return snap, delivered, nil
	}
	if ctx.Err() != nil {
		return snap, false, ctx.Err()
	}
	return snap, false, nil
}

func (s *jobStore) cleanup(olderThan time.Duration) {
	if olderThan <= 0 {
		return
	}
	cutoff := time.Now().Add(-olderThan)

	s.mu.Lock()
	defer s.mu.Unlock()
	for id, j := range s.jobs {
		j.mu.Lock()
		finishedAt := j.finishedAt
		status := j.status
		j.mu.Unlock()
		if (status == statusCompleted || status == statusFailed || status == statusCancelled) && !finishedAt.IsZero() && finishedAt.Before(cutoff) {
			delete(s.jobs, id)
		}
	}
}

// delete immediately removes a job from the store, regardless of TTL. Used
// for synchronous subagents once their (blocking) tool call has returned:
// they have no async status to poll, so there is no reason to keep them
// around consuming memory until the TTL cleanup sweep.
func (s *jobStore) delete(id string) {
	s.mu.Lock()
	delete(s.jobs, id)
	s.mu.Unlock()
}

// runningCount returns the number of live (running/cancelling) ASYNC jobs.
// Sync jobs are excluded: they block the parent tool call and shouldn't count
// against the async concurrency cap, nor against the "N agents working" async
// counter shown in the UI. A job promoted from sync to async while running is
// counted here (its sync flag flips to false), even though the cap in
// newSubagent's async path is not re-checked retroactively — promoting an
// already-running child adds no new load, it just unblocks the parent, so
// runningCount (and the cap) may legitimately exceed MaxConcurrentAsync right
// after a promotion.
func (s *jobStore) runningCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	count := 0
	for _, j := range s.jobs {
		j.mu.Lock()
		running := (j.status == statusRunning || j.status == statusCancelling) && !j.sync
		j.mu.Unlock()
		if running {
			count++
		}
	}
	return count
}

func randomJobID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("sa-fallback-%d", fallbackJobCounter.Add(1))
	}
	return "sa-" + hex.EncodeToString(b[:])
}

// ---------------------------------------------------------------------------
// Jobs — exported handle for external consumers (tray, init snapshot,
// cancellation). Wraps the package-private jobStore.
// ---------------------------------------------------------------------------

// JobInfo describes a live (or recently finished) subagent job.
type JobInfo struct {
	ProviderExecution core.ProviderExecution
	JobID             string
	OriginToolCallID  string
	Task              string
	Title             string
	Model             string
	Thinking          string
	Status            string
	Async             bool
	StartedAt         time.Time
	FinishedAt        time.Time
	// Usage/CostUSD carry the child's accumulated usage/cost so far (nil Usage
	// until the child has closed at least one message), so a reconnect snapshot
	// can restore live cost without resetting it.
	Usage   *core.Usage
	CostUSD float64
	// ContextPercent is how full the CHILD's own context window is (0-100),
	// or -1 when unknown — see job.contextPct.
	ContextPercent int
	// AccentIndex is the job's stable creation ordinal (see job.accentIndex),
	// used by clients to pick a deterministic accent color that survives
	// reconnects.
	AccentIndex int
	// Daybreak is whether the child runs with the Daybreak program.
	Daybreak bool
	// PendingSteers is the running child's visible queue, so a reconnecting
	// client restores the subagent view's queue marker.
	PendingSteers []core.SteerItem
}

// Jobs is a handle onto the subagent job store, returned by RegisterAll.
type Jobs struct {
	store *jobStore
}

// Reconfigure switches a running child's model, thinking level and Daybreak
// program in one change.
func (j *Jobs) Reconfigure(jobID string, provider core.Provider, model core.Model, thinking string, daybreak bool) (string, error) {
	if j == nil || j.store == nil {
		return "", ErrUnknownJob
	}
	job, ok := j.store.get(jobID)
	if !ok {
		return "", ErrUnknownJob
	}
	job.mu.Lock()
	status, child := job.status, job.childAgent
	job.mu.Unlock()
	if status != statusRunning || child == nil || !child.IsRunning() {
		return "", ErrNotRunning
	}
	// The child reads the program per request: drop it before the new model
	// and add it after, so no request pairs it with a model it doesn't suit.
	was := child.Daybreak()
	if !daybreak {
		child.SetDaybreak(false)
	}
	application, err := child.ReconfigureWithApplication(provider, model, thinking, child.CompactAt())
	if err != nil {
		child.SetDaybreak(was)
		return "", err
	}
	child.SetDaybreak(daybreak)
	job.mu.Lock()
	job.model, job.thinking, job.daybreak = model.ID, thinking, daybreak
	job.mu.Unlock()
	return application, nil
}

// Snapshot lists all jobs currently tracked (live and recently finished,
// subject to the store's TTL cleanup).
func (j *Jobs) Snapshot() []JobInfo {
	if j == nil || j.store == nil {
		return nil
	}
	j.store.mu.RLock()
	ids := make([]string, 0, len(j.store.jobs))
	for id := range j.store.jobs {
		ids = append(ids, id)
	}
	j.store.mu.RUnlock()

	infos := make([]JobInfo, 0, len(ids))
	for _, id := range ids {
		snap, ok := j.store.snapshot(id)
		if !ok {
			continue
		}
		var execution core.ProviderExecution
		var pending []core.SteerItem
		if job, ok := j.store.get(id); ok {
			if child := job.getChildAgent(); child != nil {
				var model core.Model
				execution, model, snap.Thinking = child.ProviderSnapshot()
				snap.Model = model.ID
				// Only a running child still reads its queue; a terminal
				// one's leftovers would show as waiting forever.
				if snap.Status == statusRunning {
					pending = child.PendingSteers()
				}
			}
		}
		infos = append(infos, JobInfo{
			ProviderExecution: execution,
			JobID:             snap.ID,
			OriginToolCallID:  snap.OriginToolCallID,
			Task:              snap.Task,
			Title:             snap.Title,
			Model:             snap.Model,
			Thinking:          snap.Thinking,
			Status:            snap.Status,
			Async:             !snap.Sync,
			StartedAt:         snap.StartedAt,
			FinishedAt:        snap.FinishedAt,
			Usage:             snap.Usage,
			CostUSD:           snap.CostUSD,
			ContextPercent:    snap.ContextPercent,
			AccentIndex:       snap.AccentIndex,
			Daybreak:          snap.Daybreak,
			PendingSteers:     pending,
		})
	}
	return infos
}

// Daybreak reports whether jobID runs with the Daybreak program.
func (j *Jobs) Daybreak(jobID string) bool {
	if j == nil || j.store == nil {
		return false
	}
	snap, ok := j.store.snapshot(jobID)
	return ok && snap.Daybreak
}

// Messages returns a defensive deep copy of the stored transcript for jobID.
func (j *Jobs) Messages(jobID string) []core.AgentMessage {
	if j == nil || j.store == nil {
		return nil
	}
	return j.store.messages(jobID)
}

// SystemPrompt returns the prompt the child runs with, "" when the job is
// not tracked.
func (j *Jobs) SystemPrompt(jobID string) string {
	if j == nil || j.store == nil {
		return ""
	}
	return j.store.systemPrompt(jobID)
}

// EndedTools returns the child's calls that ended while their batch still
// runs, which the stored transcript does not show as ended yet.
func (j *Jobs) EndedTools(jobID string) []bus.LiveToolCall {
	if j == nil || j.store == nil {
		return nil
	}
	return j.store.endedTools(jobID)
}

// Cancel requests cancellation of a running job. Returns false if no job with
// that ID is tracked (so callers can surface a 404); returns true if the job
// exists, whether or not it was still running (idempotent for finished jobs).
func (j *Jobs) Cancel(jobID string) bool {
	if j == nil || j.store == nil {
		return false
	}
	if _, ok := j.store.get(jobID); !ok {
		return false
	}
	jb, _, requested := j.store.requestCancel(jobID)
	if requested && jb != nil {
		jb.cancel()
	}
	return true
}

// Promote flips a running sync subagent job to async, unblocking its parent's
// blocking tool call while the child keeps running in the background.
// Propagates ErrUnknownJob, ErrNotSync, ErrNotRunning from the underlying
// store so callers (e.g. pkg/serve) can map them to specific responses.
func (j *Jobs) Promote(jobID string) error {
	if j == nil || j.store == nil {
		return ErrUnknownJob
	}
	return j.store.promote(jobID)
}

// Has reports whether a job with jobID is currently tracked.
func (j *Jobs) Has(jobID string) bool {
	if j == nil || j.store == nil {
		return false
	}
	_, ok := j.store.get(jobID)
	return ok
}

// steerJob is the single admission point for a steer aimed at a child, shared
// by the HTTP route (Jobs.Steer) and the subagent_steer tool.
//
// Status and child are read together under the job's lock because the two facts
// are not independent: a job that has just gone terminal still holds its
// childAgent (it is never cleared, so the transcript survives for the tray), and
// an Agent only refuses a steer while it is aborting — not once its run is
// simply over. Reading them separately let a message be accepted moments after
// the last delivery point: "queued" for something nobody would ever read.
//
// The child's own lock is taken OUTSIDE this one. The agent loop emits events
// while holding its steerMu, and those handlers take the job lock
// (forwardAsyncEvent → addProgress), so holding the job lock across
// child.Steer would invert that order and deadlock.
//
// A job that goes terminal in the gap between the two is handled by the child
// itself: its run is over, its queue is no longer drained, and Agent.Steer's
// own verdict is the last word.
//
// Returns (accepted, status). The status is returned so callers can say why:
// "the job already completed" is a far more useful answer than a bare false.
func (s *jobStore) steerJob(jobID, text string, redirect bool) (bool, string) {
	jb, ok := s.get(jobID)
	if !ok {
		return false, ""
	}
	jb.mu.Lock()
	status, child := jb.status, jb.childAgent
	jb.mu.Unlock()

	if status != statusRunning || child == nil {
		return false, status
	}
	// A user-initiated steer to a subagent child: not Internal (the Internal
	// flag is only for system-generated completions folded into a snapshot).
	// Like the user's own send, it waits for the child's current tool batch
	// unless redirect asks it to withdraw the calls not yet started.
	// The child's own verdict is the last word: reporting success for a message
	// it refused would tell the caller it was queued when it was dropped.
	item := core.SteerItem{ID: core.NewSteerID(), Text: text, Redirect: redirect}
	if !child.Steer(item) {
		return false, status
	}
	// Announce it to the clients of the child's queue whoever sent it (the
	// owner from the subagent view or the parent's subagent_steer): the steer
	// event that delivers it carries the same ID and retires the line.
	s.emit(jobID, bus.SteerQueued{SessionID: jobID, ID: item.ID, Text: text, Redirect: redirect, Recallable: true})
	return true, status
}

func (s *jobStore) emit(jobID string, inner any) {
	if s.onChildEvent != nil {
		s.onChildEvent(jobID, inner)
	}
}

// redirectJobQueue marks the child's whole queue Redirect, as the session's
// own RedirectQueue does for its run. Returns the IDs marked and false when
// no job with that ID is tracked. The child's lock is taken outside the job's
// (see steerJob).
func (s *jobStore) redirectJobQueue(jobID string) ([]string, bool) {
	jb, ok := s.get(jobID)
	if !ok {
		return nil, false
	}
	child := jb.getChildAgent()
	if child == nil {
		return nil, true
	}
	ids := child.RedirectQueued()
	if len(ids) > 0 {
		s.emit(jobID, bus.SteersRedirected{SessionID: jobID, SteerIDs: ids})
	}
	return ids, true
}

// recallJobQueue withdraws the child's whole queue and returns it, so it goes
// back to the composer it came from; recallID is echoed in the broadcast like
// the session's own recall, so only the client that asked restores the text.
// Returns false when no job with that ID is tracked.
func (s *jobStore) recallJobQueue(jobID, recallID string) ([]core.SteerItem, bool) {
	jb, ok := s.get(jobID)
	if !ok {
		return nil, false
	}
	child := jb.getChildAgent()
	if child == nil {
		return nil, true
	}
	discarded := child.CancelSteer()
	ids := make([]string, 0, len(discarded))
	for _, item := range discarded {
		if !item.Internal {
			ids = append(ids, item.ID)
		}
	}
	s.emit(jobID, bus.SteersCanceled{SessionID: jobID, SteerIDs: ids, RecallID: recallID})
	return discarded, true
}

// Steer queues a message for inter-step delivery to the running child agent
// of jobID. Returns false if no job with that ID is tracked, if the job is no
// longer running (finished, cancelled or still initializing), or if the child
// itself refused the message. Non-blocking; safe to call concurrently.
func (j *Jobs) Steer(jobID string, text string, redirect bool) bool {
	if j == nil || j.store == nil {
		return false
	}
	accepted, _ := j.store.steerJob(jobID, text, redirect)
	return accepted
}

// RedirectQueue marks the whole queue of jobID's child Redirect and returns
// the IDs marked. Propagates ErrUnknownJob when jobID is not tracked.
func (j *Jobs) RedirectQueue(jobID string) ([]string, error) {
	if j == nil || j.store == nil {
		return nil, ErrUnknownJob
	}
	ids, ok := j.store.redirectJobQueue(jobID)
	if !ok {
		return nil, ErrUnknownJob
	}
	return ids, nil
}

// RecallQueue withdraws and returns the queue of jobID's child. Propagates
// ErrUnknownJob when jobID is not tracked.
func (j *Jobs) RecallQueue(jobID, recallID string) ([]core.SteerItem, error) {
	if j == nil || j.store == nil {
		return nil, ErrUnknownJob
	}
	items, ok := j.store.recallJobQueue(jobID, recallID)
	if !ok {
		return nil, ErrUnknownJob
	}
	return items, nil
}
