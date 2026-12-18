package extension

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/e-aleixandre/moa/pkg/core"
)

const (
	// DefaultHookTimeout is applied when a declarative hook rule omits timeout.
	DefaultHookTimeout = 10 * time.Second
	// MaxHookTimeout is the hard upper bound for any declarative hook rule.
	MaxHookTimeout = 60 * time.Second

	// hookHostGrace gives runHookCommand time to kill the process group and reap
	// before Host's outer runWithTimeout abandons the goroutine.
	hookHostGrace = 2 * time.Second

	// maxHookCaptureBytes bounds raw stdout/stderr capture per stream.
	maxHookCaptureBytes = 32 * 1024
	// maxHookFeedbackBytes bounds the trimmed feedback returned to the model.
	maxHookFeedbackBytes = 4096
)

// HookRule defines a single declarative shell hook entry.
type HookRule struct {
	// Matcher matches tool names for PreToolUse and PostToolUse.
	// Supports empty / "*" (all), exact names, pipe-separated alternatives
	// (e.g. "edit|write|multiedit|apply_patch"), and glob patterns (e.g. "mcp_*").
	// Optional for Stop hooks (empty or "*" always matches).
	Matcher string `json:"matcher,omitempty"`
	// Command is executed via `bash -c <command>` in the workspace directory.
	Command string `json:"command"`
	// Timeout is a positive Go duration string (e.g. "5s", "15s").
	// Defaults to DefaultHookTimeout (10s); capped at MaxHookTimeout (60s).
	Timeout string `json:"timeout,omitempty"`
}

// DeclarativeConfig holds declarative hooks loaded from .moa/hooks.json
// (and optionally ~/.config/moa/hooks.json).
type DeclarativeConfig struct {
	PreToolUse  []HookRule `json:"PreToolUse,omitempty"`
	PostToolUse []HookRule `json:"PostToolUse,omitempty"`
	Stop        []HookRule `json:"Stop,omitempty"`
}

// PathChecker reports whether a resolved filesystem path is allowed by the
// session's path policy (*tool.PathPolicy satisfies this interface).
type PathChecker interface {
	IsAllowed(realPath string) bool
}

// IsEmpty reports whether no hook rules are configured.
func (c *DeclarativeConfig) IsEmpty() bool {
	if c == nil {
		return true
	}
	return len(c.PreToolUse) == 0 && len(c.PostToolUse) == 0 && len(c.Stop) == 0
}

// Validate checks structural validity of every rule.
func (c *DeclarativeConfig) Validate() error {
	if c == nil {
		return nil
	}
	if err := validateRuleList("PreToolUse", c.PreToolUse); err != nil {
		return err
	}
	if err := validateRuleList("PostToolUse", c.PostToolUse); err != nil {
		return err
	}
	if err := validateRuleList("Stop", c.Stop); err != nil {
		return err
	}
	return nil
}

func validateRuleList(event string, rules []HookRule) error {
	for i, r := range rules {
		if strings.TrimSpace(r.Command) == "" {
			return fmt.Errorf("hooks config: %s[%d] has empty command", event, i)
		}
		if r.Timeout != "" {
			d, err := time.ParseDuration(r.Timeout)
			if err != nil {
				return fmt.Errorf("hooks config: %s[%d] has invalid timeout %q: %w", event, i, r.Timeout, err)
			}
			if d <= 0 {
				return fmt.Errorf("hooks config: %s[%d] has non-positive timeout %q", event, i, r.Timeout)
			}
			if d > MaxHookTimeout {
				return fmt.Errorf("hooks config: %s[%d] timeout %q exceeds maximum %s", event, i, r.Timeout, MaxHookTimeout)
			}
		}
		if m := strings.TrimSpace(r.Matcher); m != "" && m != "*" {
			for _, tok := range strings.Split(m, "|") {
				tok = strings.TrimSpace(tok)
				if tok == "" {
					return fmt.Errorf("hooks config: %s[%d] has empty branch in matcher %q", event, i, r.Matcher)
				}
				if tok == "*" {
					continue
				}
				if _, err := path.Match(tok, ""); err != nil {
					return fmt.Errorf("hooks config: %s[%d] has invalid matcher %q: %w", event, i, r.Matcher, err)
				}
			}
		}
	}
	return nil
}

func (r HookRule) effectiveTimeout() time.Duration {
	if r.Timeout == "" {
		return DefaultHookTimeout
	}
	d, err := time.ParseDuration(r.Timeout)
	if err != nil || d <= 0 {
		return DefaultHookTimeout
	}
	if d > MaxHookTimeout {
		return MaxHookTimeout
	}
	return d
}

// MergeDeclarativeConfigs merges global and project hook configs.
// Global rules come first so global guardrails run before project rules
// (first blocker wins for PreToolUse and Stop).
func MergeDeclarativeConfigs(global, project *DeclarativeConfig) *DeclarativeConfig {
	merged := &DeclarativeConfig{}
	if global != nil {
		merged.PreToolUse = append(merged.PreToolUse, global.PreToolUse...)
		merged.PostToolUse = append(merged.PostToolUse, global.PostToolUse...)
		merged.Stop = append(merged.Stop, global.Stop...)
	}
	if project != nil {
		merged.PreToolUse = append(merged.PreToolUse, project.PreToolUse...)
		merged.PostToolUse = append(merged.PostToolUse, project.PostToolUse...)
		merged.Stop = append(merged.Stop, project.Stop...)
	}
	if merged.IsEmpty() {
		return nil
	}
	return merged
}

// LoadDeclarativeFile reads and validates a single hooks.json file.
// Returns (nil, nil) if the file does not exist.
func LoadDeclarativeFile(filePath string) (*DeclarativeConfig, error) {
	if filePath == "" {
		return nil, nil
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", filePath, err)
	}
	var cfg DeclarativeConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", filePath, err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// LoadProjectDeclarativeConfig loads <cwd>/.moa/hooks.json, verifying that
// symlink resolution does not escape the workspace (or allowed path policy).
// Returns (nil, nil) if the file does not exist.
func LoadProjectDeclarativeConfig(cwd string, allowed PathChecker) (*DeclarativeConfig, error) {
	if strings.TrimSpace(cwd) == "" {
		return nil, nil
	}
	realCWD, err := canonicalDir(cwd)
	if err != nil {
		return nil, fmt.Errorf("hooks: workspace %q: %w", cwd, err)
	}
	cfgPath := filepath.Join(realCWD, ".moa", "hooks.json")
	if _, err := os.Lstat(cfgPath); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("hooks: stat %s: %w", cfgPath, err)
	}
	realCfg, err := filepath.EvalSymlinks(cfgPath)
	if err != nil {
		return nil, fmt.Errorf("hooks: resolve %s: %w", cfgPath, err)
	}
	if !isWithinDir(realCWD, realCfg) {
		return nil, fmt.Errorf("hooks: %s resolves to %s, outside workspace %s — refusing to load", cfgPath, realCfg, realCWD)
	}
	if allowed != nil && !allowed.IsAllowed(realCfg) {
		return nil, fmt.Errorf("hooks: %s resolves to %s, outside allowed paths — refusing to load", cfgPath, realCfg)
	}
	return LoadDeclarativeFile(realCfg)
}

// LoadDeclarativeHooks loads global (~/.config/moa/hooks.json) and, when
// trustProject is true, project (<cwd>/.moa/hooks.json) declarative hooks and
// returns an Extension ready to pass to agent.AgentConfig.Extensions.
//
// Project hooks execute shell commands automatically on tool calls and stops,
// so they are gated by the same trusted_project_paths check as .moa/config.json
// and .moa/tools/*.json. Global hooks are owned by the user and always load.
//
// Invalid or unreadable files are logged as warnings and skipped so a broken
// hooks.json never prevents a session from starting. Returns nil when no rules
// are active.
func LoadDeclarativeHooks(cwd string, trustProject bool, allowed PathChecker, logger *slog.Logger) Extension {
	if logger == nil {
		logger = slog.Default()
	}

	var globalCfg *DeclarativeConfig
	if globalPath := core.ConfigSubdir("hooks.json"); globalPath != "" {
		cfg, err := LoadDeclarativeFile(globalPath)
		if err != nil {
			logger.Warn("ignoring invalid global hooks.json", "path", globalPath, "error", err)
		} else {
			globalCfg = cfg
		}
	}

	var projectCfg *DeclarativeConfig
	if trustProject && cwd != "" {
		cfg, err := LoadProjectDeclarativeConfig(cwd, allowed)
		if err != nil {
			logger.Warn("ignoring invalid project hooks.json", "cwd", cwd, "error", err)
		} else {
			projectCfg = cfg
		}
	}

	merged := MergeDeclarativeConfigs(globalCfg, projectCfg)
	if merged == nil {
		return nil
	}
	return NewDeclarativeExtension(merged, cwd, allowed, logger)
}

// NewDeclarativeExtension constructs an Extension that executes the rules in
// cfg against cwd. Returns nil if cfg has no rules.
func NewDeclarativeExtension(cfg *DeclarativeConfig, cwd string, allowed PathChecker, logger *slog.Logger) Extension {
	if cfg == nil || cfg.IsEmpty() {
		return nil
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &declarativeExtension{
		cfg:     cfg,
		cwd:     cwd,
		allowed: allowed,
		logger:  logger,
	}
}

type declarativeExtension struct {
	cfg     *DeclarativeConfig
	cwd     string
	allowed PathChecker
	logger  *slog.Logger
}

func (e *declarativeExtension) Init(api API) error {
	ha, hasCustomDeadline := api.(*hostAPI)

	for _, rule := range e.cfg.PreToolUse {
		r := rule
		timeout := r.effectiveTimeout()
		fn := func(ctx context.Context, toolName string, args map[string]any) *core.ToolCallDecision {
			if !matchTool(r.Matcher, toolName) {
				return nil
			}
			return e.runPreToolUse(ctx, r, timeout, toolName, args)
		}
		if hasCustomDeadline {
			ha.onToolCallWithDeadline(fn, timeout+hookHostGrace)
		} else {
			api.OnToolCall(fn)
		}
	}

	for _, rule := range e.cfg.PostToolUse {
		r := rule
		timeout := r.effectiveTimeout()
		fn := func(ctx context.Context, toolName string, args map[string]any, res core.Result, isError bool) (*core.Result, error) {
			if res.Custom["rejected"] == true {
				return nil, nil
			}
			if !matchTool(r.Matcher, toolName) {
				return nil, nil
			}
			return e.runPostToolUse(ctx, r, timeout, toolName, args, res, isError), nil
		}
		if hasCustomDeadline {
			ha.onToolResultWithDeadline(fn, timeout+hookHostGrace)
		} else {
			api.OnToolResult(func(ctx context.Context, toolName string, res core.Result, isError bool) (*core.Result, error) {
				return fn(ctx, toolName, nil, res, isError)
			})
		}
	}

	for _, rule := range e.cfg.Stop {
		r := rule
		timeout := r.effectiveTimeout()
		fn := func(ctx context.Context, info core.StopContext) *core.BeforeAgentEndDecision {
			if !matchStop(r.Matcher) {
				return nil
			}
			return e.runStop(ctx, r, timeout, info)
		}
		if hasCustomDeadline {
			ha.onBeforeAgentEndWithDeadline(fn, timeout+hookHostGrace)
		} else {
			api.OnBeforeAgentEnd(fn)
		}
	}

	return nil
}

func (e *declarativeExtension) runPreToolUse(ctx context.Context, r HookRule, timeout time.Duration, toolName string, args map[string]any) *core.ToolCallDecision {
	payload, _ := json.Marshal(map[string]any{
		"event":      "PreToolUse",
		"tool_name":  toolName,
		"tool_input": args,
		"cwd":        e.cwd,
	})
	res := e.execHook(ctx, r.Command, timeout, payload, []string{
		"MOA_HOOK_EVENT=PreToolUse",
		"MOA_TOOL_NAME=" + toolName,
		"MOA_CWD=" + e.cwd,
	})
	if res.cancelled || res.startErr != nil {
		return nil
	}
	if res.timedOut {
		e.logger.Warn("PreToolUse hook timed out", "tool", toolName, "timeout", timeout)
		return nil
	}
	if res.exitCode == 0 {
		return nil
	}
	// Exit code 2 explicitly blocks the tool call and feeds stderr/stdout back
	// to the model (Claude Code convention). Other non-zero exit codes (e.g.
	// 127 command-not-found or script crash) are treated as hook errors and
	// fail-open so a broken script cannot brick every tool call in the session.
	if res.exitCode != 2 {
		e.logger.Warn("PreToolUse hook failed (fail-open)", "tool", toolName, "exit_code", res.exitCode, "stderr", formatHookFeedback(res.stderr, res.stdout))
		return nil
	}
	reason := formatHookFeedback(res.stderr, res.stdout)
	if reason == "" {
		reason = "blocked by PreToolUse hook (exit 2)"
	}
	return &core.ToolCallDecision{
		Block:  true,
		Reason: reason,
		Kind:   core.ToolCallDecisionKindPolicy,
	}
}

func (e *declarativeExtension) runPostToolUse(ctx context.Context, r HookRule, timeout time.Duration, toolName string, args map[string]any, result core.Result, isError bool) *core.Result {
	payload, _ := json.Marshal(map[string]any{
		"event":       "PostToolUse",
		"tool_name":   toolName,
		"tool_input":  args,
		"tool_output": extractResultText(result),
		"is_error":    isError,
		"cwd":         e.cwd,
	})
	res := e.execHook(ctx, r.Command, timeout, payload, []string{
		"MOA_HOOK_EVENT=PostToolUse",
		"MOA_TOOL_NAME=" + toolName,
		"MOA_CWD=" + e.cwd,
	})
	if res.cancelled || res.startErr != nil {
		return nil
	}
	if res.timedOut {
		e.logger.Warn("PostToolUse hook timed out", "tool", toolName, "timeout", timeout)
		return nil
	}
	if res.exitCode != 0 && res.exitCode != 2 {
		e.logger.Warn("PostToolUse hook failed (ignored)", "tool", toolName, "exit_code", res.exitCode, "stderr", formatHookFeedback(res.stderr, res.stdout))
		return nil
	}
	feedback := formatHookFeedback(res.stderr, res.stdout)
	if feedback == "" {
		if res.exitCode == 0 {
			return nil
		}
		feedback = "PostToolUse hook returned feedback (exit 2)"
	}
	modified := appendHookFeedback(result, "[PostToolUse hook feedback]\n"+feedback)
	return &modified
}

func (e *declarativeExtension) runStop(ctx context.Context, r HookRule, timeout time.Duration, info core.StopContext) *core.BeforeAgentEndDecision {
	payload, _ := json.Marshal(map[string]any{
		"event":                 "Stop",
		"cwd":                   e.cwd,
		"stop_hook_active":      info.RetryCount > 0,
		"retry_count":           info.RetryCount,
		"tools_used":            info.ToolsUsed,
		"verified_by_extension": info.VerifiedByExtension,
		"last_assistant_text":   info.LastAssistantText,
		"session_role":          info.SessionRole,
		"has_project_owner":     info.HasProjectOwner,
	})
	res := e.execHook(ctx, r.Command, timeout, payload, []string{
		"MOA_HOOK_EVENT=Stop",
		"MOA_CWD=" + e.cwd,
		"MOA_STOP_RETRY=" + strconv.Itoa(info.RetryCount),
	})
	if res.cancelled || res.startErr != nil {
		return nil
	}
	if res.timedOut {
		e.logger.Warn("Stop hook timed out", "timeout", timeout)
		return nil
	}
	if res.exitCode == 0 {
		return nil
	}
	if res.exitCode != 2 {
		e.logger.Warn("Stop hook failed (fail-open)", "exit_code", res.exitCode, "stderr", formatHookFeedback(res.stderr, res.stdout))
		return nil
	}
	reason := formatHookFeedback(res.stderr, res.stdout)
	if reason == "" {
		reason = "blocked by Stop hook (exit 2)"
	}
	return &core.BeforeAgentEndDecision{
		Block:  true,
		Reason: reason,
	}
}

type hookExecResult struct {
	stdout    string
	stderr    string
	exitCode  int
	timedOut  bool
	cancelled bool
	startErr  error
}

func (e *declarativeExtension) execHook(ctx context.Context, command string, timeout time.Duration, stdin []byte, extraEnv []string) hookExecResult {
	if ctx.Err() != nil {
		return hookExecResult{cancelled: true}
	}
	realCWD, err := canonicalDir(e.cwd)
	if err != nil {
		e.logger.Warn("declarative hook skipped: invalid workspace", "cwd", e.cwd, "error", err)
		return hookExecResult{startErr: err}
	}
	if e.allowed != nil && !e.allowed.IsAllowed(realCWD) {
		err := fmt.Errorf("workspace %s is outside allowed paths", realCWD)
		e.logger.Warn("declarative hook skipped", "error", err)
		return hookExecResult{startErr: err}
	}

	if timeout <= 0 || timeout > MaxHookTimeout {
		timeout = DefaultHookTimeout
	}
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, "bash", "-c", command)
	cmd.Dir = realCWD
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Env = append(os.Environ(), extraEnv...)
	setProcGroup(cmd)
	cmd.WaitDelay = 500 * time.Millisecond

	stdout := &limitedBuffer{limit: maxHookCaptureBytes}
	stderr := &limitedBuffer{limit: maxHookCaptureBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		e.logger.Warn("declarative hook failed to start", "error", err)
		return hookExecResult{startErr: err}
	}

	err = cmd.Wait()
	// Always reap the hook's process group so background children (e.g. `sleep &`)
	// cannot linger after the hook exits, times out, or is cancelled.
	killProcGroup(cmd)

	// Check parent context first: an explicit stop/cancel unwinds immediately.
	if ctx.Err() != nil {
		return hookExecResult{
			stdout:    stdout.String(),
			stderr:    stderr.String(),
			exitCode:  -1,
			cancelled: true,
		}
	}
	if cmdCtx.Err() != nil {
		return hookExecResult{
			stdout:   stdout.String(),
			stderr:   stderr.String(),
			exitCode: -1,
			timedOut: true,
		}
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return hookExecResult{
				stdout:   stdout.String(),
				stderr:   stderr.String(),
				exitCode: exitErr.ExitCode(),
			}
		}
		e.logger.Warn("declarative hook wait error", "error", err)
		return hookExecResult{
			stdout:   stdout.String(),
			stderr:   stderr.String(),
			exitCode: -1,
			startErr: err,
		}
	}

	return hookExecResult{
		stdout:   stdout.String(),
		stderr:   stderr.String(),
		exitCode: 0,
	}
}

// matchTool reports whether toolName matches a pipe-separated glob/exact pattern.
func matchTool(matcher, toolName string) bool {
	m := strings.TrimSpace(matcher)
	if m == "" || m == "*" {
		return true
	}
	for _, tok := range strings.Split(m, "|") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if tok == "*" || tok == toolName {
			return true
		}
		if ok, err := path.Match(tok, toolName); err == nil && ok {
			return true
		}
	}
	return false
}

func matchStop(matcher string) bool {
	m := strings.TrimSpace(matcher)
	if m == "" || m == "*" {
		return true
	}
	return matchTool(m, "stop")
}

func formatHookFeedback(stderr, stdout string) string {
	se := strings.TrimSpace(stderr)
	so := strings.TrimSpace(stdout)
	var combined string
	switch {
	case se != "" && so != "":
		combined = se + "\n" + so
	case se != "":
		combined = se
	case so != "":
		combined = so
	default:
		return ""
	}
	return truncateUTF8(combined, maxHookFeedbackBytes)
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	const suffix = "\n... (truncated)"
	budget := maxBytes - len(suffix)
	if budget <= 0 {
		return suffix
	}
	cut := budget
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimRight(s[:cut], "\r\n ") + suffix
}

func extractResultText(res core.Result) string {
	var parts []string
	for _, c := range res.Content {
		if c.Type == "text" && c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return truncateUTF8(strings.Join(parts, "\n"), maxHookFeedbackBytes)
}

func appendHookFeedback(res core.Result, feedback string) core.Result {
	out := res
	out.Content = make([]core.Content, len(res.Content), len(res.Content)+1)
	copy(out.Content, res.Content)
	out.Content = append(out.Content, core.TextContent(feedback))
	return out
}

func canonicalDir(dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", errors.New("empty directory")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", real)
	}
	return real, nil
}

func isWithinDir(baseDir, targetPath string) bool {
	rel, err := filepath.Rel(baseDir, targetPath)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.buf.Len() < b.limit {
		rem := b.limit - b.buf.Len()
		if len(p) > rem {
			b.buf.Write(p[:rem])
			b.truncated = true
		} else {
			b.buf.Write(p)
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	// Always report full write so the child process does not receive SIGPIPE.
	return n, nil
}

func (b *limitedBuffer) String() string {
	return b.buf.String()
}
