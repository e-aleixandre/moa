// Package permission mediates tool execution approvals between the agent
// loop and the frontend. Three modes: yolo (auto-approve all), ask (auto-approve
// reads, confirm writes), auto (AI decides, with user-provided rules).
package permission

import (
	"context"
	"strings"
	"sync"

	"github.com/e-aleixandre/moa/pkg/core"
)

// Mode controls how tool permissions are evaluated.
type Mode string

const (
	ModeYolo Mode = "yolo" // Everything auto-approved
	ModeAsk  Mode = "ask"  // Read tools auto-approved, writes require confirmation
	ModeAuto Mode = "auto" // AI evaluator decides; falls back to ask if no evaluator
)

// Response carries the user's decision back to the agent loop.
type Response struct {
	Approved bool
	Feedback string // optional: denial reason or approval note
	Allow    string // non-empty: add this glob pattern to the allow list
}

// Request is sent to the UI when user approval is needed.
// The receiver must send exactly one value on Response.
type Request struct {
	// Ctx is the call that waits: once it is done nobody reads Response, so the
	// receiver must stop offering the request. Nil means it never ends.
	Ctx      context.Context
	ToolName string
	Args     map[string]any
	Response chan<- Response
}

const permissionFeedbackArgKey = "__permission_feedback"

// readOnly tools never require approval (even in ask/auto mode).
var readOnly = map[string]bool{
	"read": true, "ls": true, "grep": true, "find": true, "send_file": true,
	"history": true, // reads only this session's own transcript
	// Only answers inside the harness's own prune turn; anywhere else it is
	// refused without doing anything.
	"prune": true,
	// Reads the transcripts of the caller's own project, already scoped and
	// redacted by the server.
	"recall": true,
	// Ranks tool definitions already in the request; core reserves the name.
	"tool_search": true,
	// Appends a size-capped, redacted line to moa's own friction log; unattended
	// runs must be able to report without a prompt nobody will answer.
	"report_friction": true,
	// Mirrors a call an ACP agent runs on its own authority; the calls it
	// asks about come as "antigravity_approval" or "acp_approval", which are
	// not read-only.
	"antigravity":      true,
	core.ACPMirrorTool: true,
}

// selfApproving tools always show the user a card for the exact action and
// cannot run without the user's answer to it, in every mode: a permission
// prompt in front of that card would ask the same question twice. Deny globs
// still block them.
var selfApproving = map[string]bool{
	"run_with_secret": true, "browser_fill_secret": true,
}

// PopApprovedFeedback removes and returns a permission feedback note (if any)
// injected by askUser on approved decisions.
func PopApprovedFeedback(args map[string]any) string {
	if args == nil {
		return ""
	}
	v, ok := args[permissionFeedbackArgKey]
	if !ok {
		return ""
	}
	delete(args, permissionFeedbackArgKey)
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

// Gate mediates tool permissions. Created once, shared between agent and frontend.
type Gate struct {
	mu        sync.RWMutex
	mode      Mode
	reqCh     chan Request
	allow     []string   // glob patterns auto-approved in ask mode
	deny      []string   // glob patterns always denied
	rules     []string   // natural language rules for auto mode
	evaluator *Evaluator // AI evaluator for auto mode (nil = fallback to ask)
	headless  bool       // deny instead of blocking when no user available
}

// Config holds the gate's initial settings from merged config files.
type Config struct {
	Allow     []string   // glob patterns: "Bash(npm:*)", "edit"
	Deny      []string   // glob patterns always denied
	Rules     []string   // natural language rules for auto mode
	Evaluator *Evaluator // AI evaluator (nil in ask mode)
	Headless  bool       // Deny instead of blocking when user approval needed (headless/CLI mode).
}

// New creates a Gate with the given mode and config.
func New(mode Mode, cfg Config) *Gate {
	return &Gate{
		mode:      mode,
		reqCh:     make(chan Request),
		allow:     cfg.Allow,
		deny:      cfg.Deny,
		rules:     cfg.Rules,
		evaluator: cfg.Evaluator,
		headless:  cfg.Headless,
	}
}

// Mode returns the active permission mode.
func (g *Gate) Mode() Mode {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.mode
}

// SetMode changes the permission mode at runtime.
func (g *Gate) SetMode(mode Mode) {
	g.mu.Lock()
	g.mode = mode
	g.mu.Unlock()
}

// Requests returns the channel the UI listens on for approval requests.
func (g *Gate) Requests() <-chan Request { return g.reqCh }

// Rules returns the current rule set (for AI evaluator).
func (g *Gate) Rules() []string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	cp := make([]string, len(g.rules))
	copy(cp, g.rules)
	return cp
}

// SnapshotConfig returns a Config snapshot of the current gate state.
// Useful for preserving config when reconstructing a gate after yolo mode.
func (g *Gate) SnapshotConfig() Config {
	g.mu.RLock()
	defer g.mu.RUnlock()
	allow := make([]string, len(g.allow))
	copy(allow, g.allow)
	deny := make([]string, len(g.deny))
	copy(deny, g.deny)
	rules := make([]string, len(g.rules))
	copy(rules, g.rules)
	return Config{
		Allow:     allow,
		Deny:      deny,
		Rules:     rules,
		Evaluator: g.evaluator,
		Headless:  g.headless,
	}
}

// Allow returns the current allow patterns.
func (g *Gate) AllowPatterns() []string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	cp := make([]string, len(g.allow))
	copy(cp, g.allow)
	return cp
}

// AddAllow appends a glob allow pattern (for ask mode "always allow").
func (g *Gate) AddAllow(pattern string) {
	g.mu.Lock()
	g.allow = append(g.allow, pattern)
	g.mu.Unlock()
}

// AddRule appends a natural language rule (for auto mode).
func (g *Gate) AddRule(rule string) {
	g.mu.Lock()
	g.rules = append(g.rules, rule)
	g.mu.Unlock()
}

// CheckDeny evaluates only explicit deny policy rules without prompting the user.
// Used by MCP bridges (such as Antigravity) to enforce permissions.deny while
// avoiding duplicate interactive prompts for self-approving or ACP-approved tools.
func (g *Gate) CheckDeny(name string, args map[string]any) *core.ToolCallDecision {
	g.mu.RLock()
	mode := g.mode
	deny := append([]string(nil), g.deny...)
	g.mu.RUnlock()
	if mode == ModeYolo {
		return nil
	}
	if matchPolicy(deny, name, args, true) {
		return &core.ToolCallDecision{Block: true, Reason: "denied by policy", Kind: core.ToolCallDecisionKindPermission}
	}
	return nil
}

// Check decides whether a tool call may proceed. May block waiting for user
// approval. Returns nil to approve, or a blocking ToolCallDecision to reject.
// Called from the agent loop goroutine.
//
// ask mode: deny globs → readOnly → allow globs → ask user
// auto mode: deny globs → readOnly → AI evaluator (rules) → ask user (fallback)
func (g *Gate) Check(ctx context.Context, name string, args map[string]any) *core.ToolCallDecision {
	g.mu.RLock()
	mode := g.mode
	allow := append([]string(nil), g.allow...)
	deny := append([]string(nil), g.deny...)
	rules := append([]string(nil), g.rules...)
	evaluator := g.evaluator
	g.mu.RUnlock()

	// Anti prompt-injection trust gate: a shell command that downloads and
	// executes remote code (e.g. `curl … | sh`) or restarts moa itself
	// (moa-update, systemctl restart moa) always requires an explicit
	// user confirmation, overriding yolo, allow globs, readOnly and the auto
	// evaluator. Heuristic mitigation, not a sandbox — see dangerous.go. An
	// explicit deny glob still wins (blocks outright) in non-yolo modes, so it
	// is checked first there; yolo already skips deny, so we route straight to
	// the user without changing that.
	dangerous := isShellTool(name) && IsDangerousCommand(primaryArg(name, args))

	if mode == ModeYolo {
		if dangerous {
			return g.askUser(ctx, name, args)
		}
		return nil
	}

	// Deny globs take priority in every non-yolo mode — including for
	// read-only tools, so rules like Read(*.env) actually block.
	if matchPolicy(deny, name, args, true) {
		return &core.ToolCallDecision{Block: true, Reason: "denied by policy", Kind: core.ToolCallDecisionKindPermission}
	}

	if dangerous {
		return g.askUser(ctx, name, args)
	}

	if readOnly[name] || selfApproving[name] {
		return nil
	}

	switch mode {
	case ModeAsk:
		if matchPolicy(allow, name, args, false) {
			return nil
		}

	case ModeAuto:
		if evaluator != nil {
			switch evaluator.Evaluate(ctx, name, args, rules) {
			case DecisionApprove:
				return nil
			case DecisionDeny:
				return &core.ToolCallDecision{Block: true, Reason: "denied by AI evaluator", Kind: core.ToolCallDecisionKindPermission}
			case DecisionAsk:
				// fall through to user prompt
			}
		}
	}

	return g.askUser(ctx, name, args)
}

// askUser sends a request to the UI and blocks until the user responds.
func (g *Gate) askUser(ctx context.Context, name string, args map[string]any) *core.ToolCallDecision {
	if g.headless {
		return &core.ToolCallDecision{
			Block:  true,
			Reason: "denied: no interactive approval available (headless mode). Add to permissions.allow to auto-approve.",
			Kind:   core.ToolCallDecisionKindPermission,
		}
	}

	// Checked first: select picks randomly among ready cases, and a stopped
	// run must not prompt for the rest of its batch.
	if ctx.Err() != nil {
		return cancelledDecision(ctx)
	}

	respCh := make(chan Response, 1)

	select {
	case g.reqCh <- Request{Ctx: ctx, ToolName: name, Args: core.CloneArgs(args), Response: respCh}:
	case <-ctx.Done():
		return cancelledDecision(ctx)
	}

	select {
	case resp := <-respCh:
		if resp.Allow != "" {
			g.AddAllow(resp.Allow)
		}
		if resp.Approved {
			if fb := strings.TrimSpace(resp.Feedback); fb != "" && args != nil {
				args[permissionFeedbackArgKey] = fb
			}
			return nil
		}
		reason := "denied by user"
		if resp.Feedback != "" {
			reason = resp.Feedback
		}
		return &core.ToolCallDecision{Block: true, Reason: reason, Kind: core.ToolCallDecisionKindPermission}
	case <-ctx.Done():
		return cancelledDecision(ctx)
	}
}

func cancelledDecision(ctx context.Context) *core.ToolCallDecision {
	reason := "cancelled"
	if ctx.Err() == context.Canceled {
		reason = "not executed: the user stopped the session before approving it."
	}
	return &core.ToolCallDecision{Block: true, Reason: reason, Kind: core.ToolCallDecisionKindPermission}
}
