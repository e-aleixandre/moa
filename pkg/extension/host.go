package extension

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// Deadlines for blocking hooks.
const (
	shortDeadline    = 200 * time.Millisecond
	contextDeadline  = 500 * time.Millisecond
	observerDeadline = 5 * time.Second
	maxObservers     = 64 // max concurrent observer goroutines
)

type toolCallEntry struct {
	fn       ToolCallHook
	deadline time.Duration
}

// toolResultInputHook is ToolResultHook plus the call's input, which the
// public hook type does not carry; declarative PostToolUse hooks need it.
type toolResultInputHook func(ctx context.Context, toolName string, args map[string]any, result core.Result, isError bool) (*core.Result, error)

type toolResultEntry struct {
	fn       toolResultInputHook
	deadline time.Duration
}

type beforeAgentEndEntry struct {
	fn       BeforeAgentEndHook
	deadline time.Duration
}

// Host manages loaded extensions and dispatches hooks with deadlines and panic recovery.
type Host struct {
	beforeAgentStart []BeforeAgentStartHook
	beforeAgentEnd   []beforeAgentEndEntry
	toolCall         []toolCallEntry
	toolResult       []toolResultEntry
	contextHooks     []ContextHook
	observers        map[string][]ObserverHook
	observerSem      chan struct{} // limits concurrent observer goroutines
	tools            *core.Registry
	logger           *slog.Logger
	mu               sync.RWMutex
}

// NewHost creates an extension host.
func NewHost(tools *core.Registry, logger *slog.Logger) *Host {
	if logger == nil {
		logger = slog.Default()
	}
	return &Host{
		observers:   make(map[string][]ObserverHook),
		observerSem: make(chan struct{}, maxObservers),
		tools:       tools,
		logger:      logger,
	}
}

// Load initializes an extension, giving it access to register hooks and tools.
// If Init returns an error, any hooks or tools registered during Init are rolled back.
func (h *Host) Load(ext Extension) error {
	api := &hostAPI{host: h}
	snapshot := h.snapshot()
	err := ext.Init(api)
	if err != nil {
		h.restore(snapshot)
	}
	return err
}

// loadSnapshot captures the current hook/observer counts and tool names for rollback.
type loadSnapshot struct {
	beforeAgentStart int
	beforeAgentEnd   int
	toolCall         int
	toolResult       int
	contextHooks     int
	observers        map[string]int
	toolNames        map[string]bool // tools registered before Init
}

func (h *Host) snapshot() loadSnapshot {
	h.mu.RLock()
	defer h.mu.RUnlock()
	obs := make(map[string]int, len(h.observers))
	for k, v := range h.observers {
		obs[k] = len(v)
	}
	// Snapshot tool names from registry
	tools := make(map[string]bool)
	for _, t := range h.tools.All() {
		tools[t.Name] = true
	}
	return loadSnapshot{
		beforeAgentStart: len(h.beforeAgentStart),
		beforeAgentEnd:   len(h.beforeAgentEnd),
		toolCall:         len(h.toolCall),
		toolResult:       len(h.toolResult),
		contextHooks:     len(h.contextHooks),
		observers:        obs,
		toolNames:        tools,
	}
}

func (h *Host) restore(s loadSnapshot) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.beforeAgentStart) > s.beforeAgentStart {
		h.beforeAgentStart = h.beforeAgentStart[:s.beforeAgentStart]
	}
	if len(h.beforeAgentEnd) > s.beforeAgentEnd {
		h.beforeAgentEnd = h.beforeAgentEnd[:s.beforeAgentEnd]
	}
	if len(h.toolCall) > s.toolCall {
		h.toolCall = h.toolCall[:s.toolCall]
	}
	if len(h.toolResult) > s.toolResult {
		h.toolResult = h.toolResult[:s.toolResult]
	}
	if len(h.contextHooks) > s.contextHooks {
		h.contextHooks = h.contextHooks[:s.contextHooks]
	}
	for k, hooks := range h.observers {
		prev, ok := s.observers[k]
		if !ok {
			delete(h.observers, k)
		} else if len(hooks) > prev {
			h.observers[k] = hooks[:prev]
		}
	}
	// Remove tools that weren't present before Init
	for _, t := range h.tools.All() {
		if !s.toolNames[t.Name] {
			h.tools.Unregister(t.Name)
		}
	}
}

// FireBeforeAgentStart calls all before_agent_start hooks, collects injected messages.
// Each hook runs with a deadline. Panics are recovered and logged.
func (h *Host) FireBeforeAgentStart(ctx context.Context) []core.AgentMessage {
	h.mu.RLock()
	hooks := h.beforeAgentStart
	h.mu.RUnlock()

	var all []core.AgentMessage
	for _, fn := range hooks {
		msgs := h.runBeforeAgentStart(ctx, fn)
		all = append(all, msgs...)
	}
	return all
}

// FireBeforeAgentEnd runs before_agent_end (Stop) hooks. Returns first blocking decision, or nil.
func (h *Host) FireBeforeAgentEnd(ctx context.Context, info core.StopContext) *core.BeforeAgentEndDecision {
	h.mu.RLock()
	hooks := h.beforeAgentEnd
	h.mu.RUnlock()

	for _, entry := range hooks {
		if ctx.Err() != nil {
			return nil
		}
		decision := h.runBeforeAgentEnd(ctx, entry, info)
		if decision != nil && decision.Block {
			return decision
		}
	}
	return nil
}

// FireToolCall runs tool_call hooks. Returns first blocking decision, or nil.
func (h *Host) FireToolCall(ctx context.Context, name string, args map[string]any) *core.ToolCallDecision {
	h.mu.RLock()
	hooks := h.toolCall
	h.mu.RUnlock()

	for _, entry := range hooks {
		if ctx.Err() != nil {
			return nil
		}
		decision := h.runToolCall(ctx, entry, name, args)
		if decision != nil && decision.Block {
			return decision
		}
	}
	return nil
}

// FireToolResult runs tool_result hooks. Returns modified result (or original).
func (h *Host) FireToolResult(ctx context.Context, name string, args map[string]any, result core.Result, isError bool) core.Result {
	h.mu.RLock()
	hooks := h.toolResult
	h.mu.RUnlock()

	current := result
	for _, entry := range hooks {
		if ctx.Err() != nil {
			return current
		}
		modified := h.runToolResult(ctx, entry, name, args, current, isError)
		if modified != nil {
			current = *modified
		}
	}
	return current
}

// FireContext runs context hooks in order. Each receives and returns the message list.
func (h *Host) FireContext(ctx context.Context, msgs []core.AgentMessage) []core.AgentMessage {
	h.mu.RLock()
	hooks := h.contextHooks
	h.mu.RUnlock()

	current := msgs
	for _, fn := range hooks {
		modified := h.runContext(ctx, fn, current)
		if modified != nil {
			current = modified
		}
	}
	return current
}

// FireObserver dispatches observer hooks with a timeout.
// Each hook runs in its own goroutine with panic recovery and a deadline.
// A semaphore limits concurrent observer goroutines to prevent leaks from
// slow/blocking hooks.
func (h *Host) FireObserver(event core.AgentEvent) {
	h.mu.RLock()
	hooks := h.observers[event.Type]
	h.mu.RUnlock()

	for _, fn := range hooks {
		fn := fn
		// Acquire semaphore slot (non-blocking: drop if full)
		select {
		case h.observerSem <- struct{}{}:
		default:
			h.logger.Warn("observer semaphore full, dropping", "event", event.Type)
			continue
		}
		go func() {
			defer func() {
				<-h.observerSem
				if r := recover(); r != nil {
					h.logger.Error("observer hook panic", "event", event.Type, "error", r)
				}
			}()
			ctx, cancel := context.WithTimeout(context.Background(), observerDeadline)
			defer cancel()
			fn(ctx, event)
		}()
	}
}

// --- Internal: run hooks with deadline + recovery ---

// runWithTimeout executes fn in a goroutine with a deadline.
// If fn panics, recovers and returns zero value.
// If fn doesn't return before deadline, returns zero value and logs warning.
// Note: if fn ignores context and blocks forever, the goroutine leaks.
// Go has no mechanism to kill goroutines; this is a documented limitation.
func runWithTimeout[T any](ctx context.Context, deadline time.Duration, logger *slog.Logger, label string, fn func(context.Context) T) T {
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()

	ch := make(chan T, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				logger.Error("hook panic", "hook", label, "error", r)
				var zero T
				ch <- zero
			}
		}()
		ch <- fn(ctx)
	}()

	select {
	case result := <-ch:
		return result
	case <-ctx.Done():
		logger.Warn("hook timed out", "hook", label)
		var zero T
		return zero
	}
}

func (h *Host) runBeforeAgentStart(ctx context.Context, fn BeforeAgentStartHook) []core.AgentMessage {
	return runWithTimeout(ctx, shortDeadline, h.logger, "before_agent_start", func(ctx context.Context) []core.AgentMessage {
		msgs, err := fn(ctx)
		if err != nil {
			h.logger.Error("before_agent_start hook error", "error", err)
			return nil
		}
		return msgs
	})
}

func effectiveDeadline(d time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return shortDeadline
}

func (h *Host) runBeforeAgentEnd(ctx context.Context, entry beforeAgentEndEntry, info core.StopContext) *core.BeforeAgentEndDecision {
	return runWithTimeout(ctx, effectiveDeadline(entry.deadline), h.logger, "before_agent_end", func(ctx context.Context) *core.BeforeAgentEndDecision {
		return entry.fn(ctx, info)
	})
}

func (h *Host) runToolCall(ctx context.Context, entry toolCallEntry, name string, args map[string]any) *core.ToolCallDecision {
	return runWithTimeout(ctx, effectiveDeadline(entry.deadline), h.logger, "tool_call:"+name, func(ctx context.Context) *core.ToolCallDecision {
		return entry.fn(ctx, name, args)
	})
}

func (h *Host) runToolResult(ctx context.Context, entry toolResultEntry, name string, args map[string]any, res core.Result, isError bool) *core.Result {
	return runWithTimeout(ctx, effectiveDeadline(entry.deadline), h.logger, "tool_result:"+name, func(ctx context.Context) *core.Result {
		modified, err := entry.fn(ctx, name, args, res, isError)
		if err != nil {
			h.logger.Error("tool_result hook error", "tool", name, "error", err)
			return nil
		}
		return modified
	})
}

func (h *Host) runContext(ctx context.Context, fn ContextHook, msgs []core.AgentMessage) []core.AgentMessage {
	return runWithTimeout(ctx, contextDeadline, h.logger, "context", func(ctx context.Context) []core.AgentMessage {
		modified, err := fn(ctx, msgs)
		if err != nil {
			h.logger.Error("context hook error", "error", err)
			return nil
		}
		return modified
	})
}

// --- hostAPI implements API for extensions ---

type hostAPI struct {
	host *Host
}

func (a *hostAPI) OnBeforeAgentStart(fn BeforeAgentStartHook) {
	a.host.mu.Lock()
	a.host.beforeAgentStart = append(a.host.beforeAgentStart, fn)
	a.host.mu.Unlock()
}

func (a *hostAPI) OnBeforeAgentEnd(fn BeforeAgentEndHook) {
	a.onBeforeAgentEndWithDeadline(fn, 0)
}

func (a *hostAPI) onBeforeAgentEndWithDeadline(fn BeforeAgentEndHook, deadline time.Duration) {
	a.host.mu.Lock()
	a.host.beforeAgentEnd = append(a.host.beforeAgentEnd, beforeAgentEndEntry{fn: fn, deadline: deadline})
	a.host.mu.Unlock()
}

func (a *hostAPI) OnAgentEnd(fn ObserverHook) {
	a.host.mu.Lock()
	a.host.observers[core.AgentEventEnd] = append(a.host.observers[core.AgentEventEnd], fn)
	a.host.mu.Unlock()
}

func (a *hostAPI) OnTurnStart(fn ObserverHook) {
	a.host.mu.Lock()
	a.host.observers[core.AgentEventTurnStart] = append(a.host.observers[core.AgentEventTurnStart], fn)
	a.host.mu.Unlock()
}

func (a *hostAPI) OnTurnEnd(fn ObserverHook) {
	a.host.mu.Lock()
	a.host.observers[core.AgentEventTurnEnd] = append(a.host.observers[core.AgentEventTurnEnd], fn)
	a.host.mu.Unlock()
}

func (a *hostAPI) OnToolCall(fn ToolCallHook) {
	a.onToolCallWithDeadline(fn, 0)
}

func (a *hostAPI) onToolCallWithDeadline(fn ToolCallHook, deadline time.Duration) {
	a.host.mu.Lock()
	a.host.toolCall = append(a.host.toolCall, toolCallEntry{fn: fn, deadline: deadline})
	a.host.mu.Unlock()
}

func (a *hostAPI) OnToolResult(fn ToolResultHook) {
	a.onToolResultWithDeadline(func(ctx context.Context, name string, _ map[string]any, res core.Result, isError bool) (*core.Result, error) {
		return fn(ctx, name, res, isError)
	}, 0)
}

func (a *hostAPI) onToolResultWithDeadline(fn toolResultInputHook, deadline time.Duration) {
	a.host.mu.Lock()
	a.host.toolResult = append(a.host.toolResult, toolResultEntry{fn: fn, deadline: deadline})
	a.host.mu.Unlock()
}

func (a *hostAPI) OnContext(fn ContextHook) {
	a.host.mu.Lock()
	a.host.contextHooks = append(a.host.contextHooks, fn)
	a.host.mu.Unlock()
}

func (a *hostAPI) RegisterTool(t core.Tool) error {
	if core.BuiltinOnlyToolName(t.Name) {
		return fmt.Errorf("tool %s: name reserved for a builtin", t.Name)
	}
	return a.host.tools.Register(t)
}

func (a *hostAPI) UnregisterTool(name string) {
	a.host.tools.Unregister(name)
}

func (a *hostAPI) Logger() *slog.Logger {
	return a.host.logger
}

// ensure hostAPI implements API
var _ API = (*hostAPI)(nil)
