package core

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"sync"
)

// ToolEffect classifies a tool's side effects for the conflict-aware scheduler.
// The zero value (EffectUnknown) is treated as a barrier — safe by default.
type ToolEffect int

const (
	EffectUnknown     ToolEffect = iota // zero value — serialized (conservative)
	EffectReadOnly                      // no side effects — safe to parallelize
	EffectWritePath                     // writes to a specific path via LockKey
	EffectShell                         // may write anywhere — acts as barrier
	EffectInteractive                   // blocks on a human response (e.g. ask_user) — acts as a total barrier
)

// Tool is a callable function with JSON Schema parameters.
type Tool struct {
	Name        string          `json:"name"`
	Label       string          `json:"label"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
	SpecFunc    func() ToolSpec `json:"-"` // Lets schemas that reflect live policy be refreshed for each provider request.
	Execute     ExecuteFunc     `json:"-"`
	Effect      ToolEffect      `json:"-"` // scheduling hint for conflict-aware execution
	LockKey     LockKeyFunc     `json:"-"` // required when Effect is EffectWritePath
	// Deferrable marks a tool the provider may load on demand, through
	// tool_search, instead of with every request (MCP tools and low-frequency
	// subagent built-ins).
	Deferrable bool `json:"-"`
}

// LockKeyFunc returns a canonical path used as a lock key for scheduling.
// Returns empty string on failure, which causes fallback to shell scheduling.
type LockKeyFunc func(args map[string]any) string

// Spec returns a ToolSpec (definition without the execute function).
func (t Tool) Spec() ToolSpec {
	if t.SpecFunc != nil {
		return t.SpecFunc()
	}
	return ToolSpec{
		Name:        t.Name,
		Description: t.Description,
		Parameters:  t.Parameters,
	}
}

// ExecuteFunc runs a tool.
// onUpdate streams partial results (e.g., bash stdout lines).
type ExecuteFunc func(ctx context.Context, params map[string]any, onUpdate func(Result)) (Result, error)

// Result is what a tool returns to the LLM.
// Uses the same Content type as messages — no duplication.
type Result struct {
	Content []Content `json:"content"`
	IsError bool      `json:"is_error,omitempty"`
	// Custom annotates the recorded tool result with facts the UI needs but the
	// model does not — it is merged into the tool_result message's own Custom
	// map and never reaches the provider. The subagent tool uses it to record
	// which job a call spawned, a link that is otherwise lost on restart.
	Custom map[string]any `json:"custom,omitempty"`
}

// CustomKeyPatchFiles is the Result.Custom key under which apply_patch records
// the per-file diffs of what it wrote. The frontend renders them; the model
// never receives them.
const CustomKeyPatchFiles = "patch_files"

// TextResult creates a Result with a single text content block.
func TextResult(text string) Result {
	return Result{Content: []Content{TextContent(text)}}
}

// ErrorResult creates a Result representing an error message.
// Sets IsError=true so the agent loop can detect tool-level errors
// even when the tool returns (Result, nil) instead of (Result, error).
func ErrorResult(msg string) Result {
	return Result{Content: []Content{TextContent("Error: " + msg)}, IsError: true}
}

// RejectedResult is an ErrorResult for a call the human refused at a prompt
// the tool itself raised. The marker lets the loop tell a refusal, which is
// the user's answer, from a failure the model should change course on.
func RejectedResult(msg string) Result {
	r := ErrorResult(msg)
	r.Custom = map[string]any{"rejected": true}
	return r
}

const (
	// ToolCallDecisionKindPermission marks user-facing permission denials.
	ToolCallDecisionKindPermission = "permission"
	// ToolCallDecisionKindPolicy marks non-permission policy/plan blocks.
	ToolCallDecisionKindPolicy = "policy"
)

// ToolCallDecision is returned by tool-call hooks to optionally block execution.
type ToolCallDecision struct {
	Block  bool
	Reason string
	Kind   string // optional classification (e.g. permission, policy)
}

// StopContext carries lightweight metadata for BeforeAgentEnd (Stop) hooks.
type StopContext struct {
	RetryCount int      // Number of Stop hook retries already triggered in this run (0 on first check).
	ToolsUsed  []string // Distinct tool names executed during this run.
	// VerifiedByExtension contains only extensions edited successfully this run.
	// True means the latest verify passed after the last edit of that extension.
	VerifiedByExtension map[string]bool
	// LastAssistantText is the text of the final assistant message the run is
	// about to end with.
	LastAssistantText string
	// SessionRole is who is ending: SessionRoleSession, SessionRoleOwner or
	// SessionRoleSubagent. Empty for agents with no session (embedders).
	SessionRole string
	// HasProjectOwner reports whether the session's codebase has an owner.
	HasProjectOwner bool
}

// Session roles reported to Stop hooks.
const (
	SessionRoleSession  = "session"
	SessionRoleOwner    = "owner"
	SessionRoleSubagent = "subagent"
)

// BeforeAgentEndDecision is returned by BeforeAgentEnd (Stop) hooks to block
// the agent from finishing and inject feedback for another turn.
type BeforeAgentEndDecision struct {
	Block  bool
	Reason string
}

// Registry holds registered tools. Thread-safe.
type Registry struct {
	mu    sync.RWMutex
	tools map[string]Tool
}

// ReservedToolName reports whether name is reserved for an internal tool which
// must never be supplied by scripts, extensions, or MCP servers.
func ReservedToolName(name string) bool {
	return name == "checkpoint" || name == ToolSearchName
}

// ToolSearchName is the tool the agent adds to a request whose deferrable
// tools the provider loads on demand. It is never registered: the agent
// provides it only while deferral is on, so no other source may claim it.
const ToolSearchName = "tool_search"

// BuiltinOnlyToolName reports whether name belongs to a builtin that the
// permission gate trusts by name: the secret-action tools show the owner their
// own card instead of a permission prompt. Scripts and extensions must never
// supply these names, even where the builtin is not registered (CLI,
// headless), or their tool would run without either prompt. MCP tools cannot
// collide: their names always carry the mcp__ prefix.
func BuiltinOnlyToolName(name string) bool {
	return name == "run_with_secret" || name == "browser_fill_secret"
}

// NewRegistry creates an empty tool registry.
func NewRegistry() *Registry {
	return &Registry{tools: make(map[string]Tool)}
}

// Register adds or replaces a tool.
// Returns error if a WritePath tool is missing its LockKey function.
func (r *Registry) Register(t Tool) error {
	if ReservedToolName(t.Name) {
		return fmt.Errorf("tool %s: reserved for internal use", t.Name)
	}
	if t.Effect == EffectWritePath && t.LockKey == nil {
		return fmt.Errorf("tool %s: EffectWritePath requires LockKey", t.Name)
	}
	r.mu.Lock()
	r.tools[t.Name] = t
	r.mu.Unlock()
	return nil
}

// WithInternalTools returns a new, isolated registry containing this
// registry's current tools plus internal tools. It never mutates the receiver,
// including when an internal tool uses a reserved name. Creating an overlay
// only changes tool visibility; it does not grant permissions to execute any
// tool in the overlay.
func (r *Registry) WithInternalTools(internal ...Tool) (*Registry, error) {
	overlay := NewRegistry()
	r.mu.RLock()
	for name, t := range r.tools {
		overlay.tools[name] = t
	}
	r.mu.RUnlock()
	for _, t := range internal {
		if t.Effect == EffectWritePath && t.LockKey == nil {
			return nil, fmt.Errorf("tool %s: EffectWritePath requires LockKey", t.Name)
		}
		overlay.tools[t.Name] = t
	}
	return overlay, nil
}

// RegisterOrLog registers a tool and logs a warning on failure.
// Use for dynamic tool sources (MCP, extensions) where
// a registration error shouldn't abort the caller.
func RegisterOrLog(reg *Registry, t Tool) {
	if err := reg.Register(t); err != nil {
		slog.Warn("tool registration failed", "tool", t.Name, "error", err)
	}
}

// Unregister removes a tool.
func (r *Registry) Unregister(name string) {
	r.mu.Lock()
	delete(r.tools, name)
	r.mu.Unlock()
}

// Get returns a tool by name.
func (r *Registry) Get(name string) (Tool, bool) {
	r.mu.RLock()
	t, ok := r.tools[name]
	r.mu.RUnlock()
	return t, ok
}

// All returns all registered tools (snapshot), sorted by name for deterministic order.
func (r *Registry) All() []Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := make([]Tool, 0, len(r.tools))
	for _, t := range r.tools {
		result = append(result, t)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

// Specs returns ToolSpecs for all registered tools (for sending to LLM), sorted by name.
func (r *Registry) Specs() []ToolSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := make([]ToolSpec, 0, len(r.tools))
	for _, t := range r.tools {
		result = append(result, t.Spec())
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

// Count returns the number of registered tools.
func (r *Registry) Count() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.tools)
}
