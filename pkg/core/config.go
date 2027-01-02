package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// IsMCPPathTrusted reports whether path is in the config's trusted MCP paths.
func IsMCPPathTrusted(cfg MoaConfig, path string) bool {
	for _, p := range cfg.TrustedMCPPaths {
		if p == path {
			return true
		}
	}
	return false
}

// IsProjectPathTrusted reports whether path is trusted to auto-load its
// repo-local .moa/config.json and .moa/tools/*. Repo-local config can escalate
// permissions and register shell-executing tools, so — like .mcp.json — it is
// only honored for directories the user has explicitly trusted.
//
// Paths are compared after canonicalization (abs + symlink-resolved) so a dir
// trusted via one spelling still matches when a caller later canonicalizes cwd
// (e.g. the serve path resolves /var → /private/var on macOS).
//
// A linked worktree is trusted when its repository is: the top level of a
// worktree whose common git dir (or the parent of a ".bare"/".git" common dir)
// is a trusted path inherits that trust, so every worktree of a trusted bare
// checkout loads its .moa/ without listing each one.
func IsProjectPathTrusted(cfg MoaConfig, path string) bool {
	if len(cfg.TrustedProjectPaths) == 0 {
		return false
	}
	target := canonicalOrRaw(path)
	repoRoots := worktreeRepoPaths(target)
	for _, p := range cfg.TrustedProjectPaths {
		if p == path {
			return true
		}
		trusted := canonicalOrRaw(p)
		if trusted == target {
			return true
		}
		for _, r := range repoRoots {
			if trusted == r {
				return true
			}
		}
	}
	return false
}

// worktreeRepoPaths returns the paths that identify the repository of the
// linked worktree whose top level is dir: its common git dir and, for the
// ".bare"/".git" layouts, that dir's parent. It returns nil unless dir/.git is
// a regular file naming a gitdir under <common>/worktrees/ that links back to
// dir/.git, so a stray .git file cannot borrow another repository's trust.
func worktreeRepoPaths(dir string) []string {
	if !filepath.IsAbs(dir) {
		return nil
	}
	dotGit := filepath.Join(dir, ".git")
	info, err := os.Lstat(dotGit)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	gitDir, ok := readGitPointer(dotGit, "gitdir: ", dir)
	if !ok {
		return nil
	}
	common, ok := readGitPointer(filepath.Join(gitDir, "commondir"), "", gitDir)
	if !ok || filepath.Dir(gitDir) != filepath.Join(common, "worktrees") {
		return nil
	}
	// The worktree's admin dir records where its .git file lives; it must be
	// this one, not a copy elsewhere pointing at a trusted repository.
	// Relative under worktree.useRelativePaths, so read against gitDir.
	back, ok := readGitPointer(filepath.Join(gitDir, "gitdir"), "", gitDir)
	if !ok || back != dotGit {
		return nil
	}
	paths := []string{common}
	if base := filepath.Base(common); base == ".bare" || base == ".git" {
		paths = append(paths, filepath.Dir(common))
	}
	return paths
}

// readGitPointer reads a one-line git pointer file (".git" or "commondir"),
// strips prefix, resolves a relative target against base and canonicalizes it.
func readGitPointer(file, prefix, base string) (string, bool) {
	data, err := os.ReadFile(file)
	if err != nil || len(data) > 4096 {
		return "", false
	}
	line := strings.TrimSpace(string(data))
	if !strings.HasPrefix(line, prefix) {
		return "", false
	}
	target := strings.TrimSpace(strings.TrimPrefix(line, prefix))
	if target == "" {
		return "", false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(base, target)
	}
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", false
	}
	return resolved, true
}

// canonicalOrRaw canonicalizes path, falling back to the raw value if that
// fails (e.g. the directory no longer exists).
func canonicalOrRaw(path string) string {
	if c, err := CanonicalizePath(path); err == nil {
		return c
	}
	return path
}

// CanonicalOrRaw is the exported form of canonicalOrRaw: a clean, absolute,
// symlink-resolved path, falling back to the input on failure. Used to compare
// session working directories when fanning out project-scoped preferences.
func CanonicalOrRaw(path string) string { return canonicalOrRaw(path) }

// LoadGlobalConfig loads only the user's global moa config
// (~/.config/moa/config.json), without merging any project config. Callers that
// need the trusted-project allowlist or global-only settings use this.
func LoadGlobalConfig() MoaConfig {
	return loadConfigFile(globalConfigPath())
}

// CanonicalizePath returns a clean, absolute, symlink-resolved path.
// Falls back to Abs+Clean if EvalSymlinks fails (e.g., broken symlinks).
func CanonicalizePath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	clean := filepath.Clean(abs)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return resolved, nil
	}
	return clean, nil
}

// MoaConfig holds sandbox, path, and permission settings. Loaded from config
// files at three levels: global (~/.config/moa/config.json), project (<cwd>/.moa/config.json),
// and session (flags). Merged with OR for booleans, concatenation for slices.
type MoaConfig struct {
	// Global only. Keep the original JSON across unrelated settings saves,
	// including entries this version cannot interpret (see custom_models.go).
	CustomModels           json.RawMessage       `json:"custom_models,omitempty"`
	CustomProviders        json.RawMessage       `json:"custom_providers,omitempty"`
	DisableSandbox         bool                  `json:"disable_sandbox"`                         // Deprecated: use PathScope. YOLO mode: allow any file path
	AllowedPaths           []string              `json:"allowed_paths"`                           // Additional directories accessible outside workspace
	PathScope              string                `json:"path_scope"`                              // "workspace", "unrestricted", or "" (derive from permission mode)
	Permissions            PermissionsConfig     `json:"permissions"`                             // Tool execution permission policy
	PinnedModels           []string              `json:"pinned_models"`                           // Model IDs pinned for Ctrl+P cycling
	BraveAPIKey            string                `json:"brave_api_key"`                           // Brave Search API key for web_search tool
	MCPServers             map[string]MCPServer  `json:"mcp_servers"`                             // MCP tool server connections
	DisabledMCPServers     []string              `json:"disabled_mcp_servers,omitempty"`          // MCP server names vetoed at this config level (server stays configured but is not started)
	TrustedMCPPaths        []string              `json:"trusted_mcp_paths"`                       // Project paths trusted for .mcp.json auto-load
	TrustedProjectPaths    []string              `json:"trusted_project_paths"`                   // Project paths trusted for .moa/config.json + .moa/tools/* auto-load
	AutoTitleModel         string                `json:"auto_title_model,omitempty"`              // "auto", "off", or model spec for automatic session titles
	SessionBriefModel      string                `json:"session_brief_model,omitempty"`           // "auto", "off", or model spec for web/Pulse session briefs
	MaxBudget              float64               `json:"max_budget"`                              // Max USD per agent run. 0 = unlimited.
	MaxTurns               int                   `json:"max_turns,omitempty"`                     // Max agent turns per run. 0 = unlimited.
	MaxToolCallsPerTurn    int                   `json:"max_tool_calls_per_turn,omitempty"`       // Max tool calls per turn. 0 = unlimited.
	MaxRunDurationStr      string                `json:"max_run_duration,omitempty"`              // Max run duration as Go duration string (e.g. "30m"). Empty = unlimited.
	MemoryEnabled          *bool                 `json:"memory_enabled,omitempty"`                // nil = true (enabled by default)
	AutoVerify             *bool                 `json:"auto_verify,omitempty"`                   // nil = false (disabled by default)
	PersistentShell        *bool                 `json:"persistent_shell,omitempty"`              // nil = true (enabled by default)
	UpdateCheck            *bool                 `json:"update_check,omitempty"`                  // nil = true (check stable releases at most every 6h)
	AskUserAsync           *bool                 `json:"ask_user_async,omitempty"`                // Pilot: ask_user posts a durable question and returns at once; the answer arrives later as an event. nil = the build's default (on); false turns it off.
	PushSummaries          string                `json:"push_summaries,omitempty"`                // How owner digests and event notifications are announced: "passive" (default: no sound, one per project replacing the last), "active" or "off".
	PushRelayURL           string                `json:"push_relay_url,omitempty"`                // Origin of the native push relay (default https://moa-push-relay.ealeixandre.workers.dev, provisional until push.letmoa.run exists). Only for an app built with its own APNs key and relay. Global config only.
	CacheTTL               string                `json:"cache_ttl,omitempty"`                     // Interactive prompt-cache TTL: "1h" (default) or "5m". Only "5m" changes behavior.
	WebSearch              *WebSearchConfig      `json:"web_search,omitempty"`                    // web_search tool backend: plan and/or a search API (global-only; see WebSearchConfig).
	CacheKeepAlive         *CacheKeepAliveConfig `json:"cache_keepalive,omitempty"`               // Keep idle Anthropic prompt caches warm with zero-output pings (global-only; off by default; see CacheKeepAliveConfig).
	STTLanguage            string                `json:"stt_language,omitempty"`                  // Speech-to-text language as ISO-639-1 (e.g. "es", "en"). Empty = "en"; "auto" lets the model detect.
	STTModel               string                `json:"stt_model,omitempty"`                     // Speech-to-text model id. Empty = "gpt-transcribe".
	STTVocabulary          []string              `json:"stt_vocabulary,omitempty"`                // Words the transcriber tends to get wrong (names, jargon). Keep it short: long lists hurt accuracy.
	SubagentMaxTurns       int                   `json:"subagent_max_turns,omitempty"`            // Max turns per subagent run. 0 = use package default.
	SubagentMaxRunDuration string                `json:"subagent_max_run_duration,omitempty"`     // Max subagent run duration as Go duration string. Empty = use package default.
	SubagentMaxConcurrent  int                   `json:"subagent_max_concurrent_async,omitempty"` // Max concurrent async subagents. 0 = use package default.
	SubagentDefaultModel   string                `json:"subagent_default_model,omitempty"`        // Default model spec/alias for new subagents when model is omitted. Empty = step-down from flagship or inherit parent. Global-only.
	SubagentAllowedModels  []string              `json:"subagent_allowed_models,omitempty"`       // Model IDs a subagent may run under. Empty/absent = no restriction (opt-in).
	CompactAt              int                   `json:"compact_at,omitempty"`                    // Default soft compaction threshold in tokens for sessions with none of their own. 0 = compact at the model window.
	CompactModel           string                `json:"compact_model,omitempty"`                 // Model that writes compaction summaries. Empty/"session" = the session's own model. See GetCompactModel.
	CompactStrategy        string                `json:"compact_strategy,omitempty"`              // What happens before an automatic compaction: "plain", "notify" (default) or "prepare". See GetCompactStrategy.
	DreamingReaderModel    string                `json:"dreaming_reader_model,omitempty"`         // Model that reads each changed sheet in the nightly dreaming. Empty = the default for the connected providers. See ResolveDreamingModels (global-only).
	DreamingOrganizerModel string                `json:"dreaming_organizer_model,omitempty"`      // Model that cross-checks and writes the plans in the nightly dreaming. Empty = the default for the connected providers (global-only).
	TrimDisabled           *bool                 `json:"trim_disabled,omitempty"`                 // Turn off the tool-result elision that runs before compaction. Absent/false = on. A pointer so an explicit false is distinguishable from "unset" when configs merge.
	ContextMode            string                `json:"context_mode,omitempty"`                  // How a full context is made smaller: "compact" (default: summarize) or "prune" (the session's own model folds closed spans into notes, with compaction as fallback). Global only; read when a session or subagent is created.
	Events                 *EventsConfig         `json:"events,omitempty"`                        // wake-on-event: inbound webhook sources (global-only; see EventsConfig).
	Preview                *PreviewConfig        `json:"preview,omitempty"`                       // Live Preview proxy address, remembered so the web UI does not ask again (global-only).
	Voice                  *VoiceConfig          `json:"voice,omitempty"`                         // Voice calls: plan provider, paid alternative and backend model (global-only; see VoiceConfig).
	ResumeAfterRestart     *bool                 `json:"resume_after_restart,omitempty"`          // After a moa restart, wake the sessions it cut (owners get one notice for theirs). nil = true; false keeps sessions stopped (global-only).

	// Coding agents moa drives over ACP on stdio, each a provider of its own
	// (global-only: they are commands moa runs). See ACPAgentConfig.
	ACPAgents map[string]ACPAgentConfig `json:"acp_agents,omitempty"`

	// Remote MCP control server (global-only: it opens a listener that acts
	// as the user). See RemoteMCPConfig.
	RemoteMCP *RemoteMCPConfig `json:"remote_mcp,omitempty"`
}

// DefaultRemoteMCPListen is where the remote MCP listener binds when it is
// enabled without an explicit address: loopback, for a proxy in front of it.
const DefaultRemoteMCPListen = "127.0.0.1:8091"

// RemoteMCPConfig turns on the remote MCP control server: a listener of its
// own that serves only /mcp, /oauth/* and /.well-known/*, never the web UI or
// /api. Only the global config is read; a project config cannot set it.
type RemoteMCPConfig struct {
	Enabled bool `json:"enabled,omitempty"`
	// Listen is the address the listener binds. Setting it also turns the
	// server on. Empty = DefaultRemoteMCPListen.
	Listen string `json:"listen,omitempty"`
	// PublicURL is the origin remote clients reach the listener through
	// (e.g. https://example.com). Empty = derived from each request.
	PublicURL string `json:"public_url,omitempty"`
}

// RemoteMCPListenAddr returns the address the remote MCP listener binds, or
// "" when the server is off.
func (c *RemoteMCPConfig) RemoteMCPListenAddr() string {
	if c == nil || (!c.Enabled && c.Listen == "") {
		return ""
	}
	if c.Listen != "" {
		return c.Listen
	}
	return DefaultRemoteMCPListen
}

// VoiceConfig chooses how voice calls are made. Every field is optional and
// additive: an absent value keeps the default. None of them is consent to
// pay: a paid provider is only used when the user picks it for a call.
type VoiceConfig struct {
	Provider     string           `json:"provider,omitempty"`      // plan used by default: "chatgpt-plan" or "grok-plan". Empty = ChatGPT, then Grok.
	PaidProvider string           `json:"paid_provider,omitempty"` // paid alternative offered when the plan fails: "xai-api" or "openai-live-api". Empty = the plan's own provider.
	BackendModel string           `json:"backend_model,omitempty"` // model behind ChatGPT-plan handoffs and Live delegation. Empty = DefaultVoiceBackendModel.
	Voice        string           `json:"voice,omitempty"`         // ChatGPT-plan voice ("cove" or "sol"). Empty = cove.
	Calls        VoiceCallsConfig `json:"calls,omitzero"`          // calls owners start (request_call): ring time, pause and allowed hours.
}

// VoiceCallsConfig bounds the calls owners start. Additive: absent fields keep
// the defaults (45 s of ringing, no pause, any hour).
type VoiceCallsConfig struct {
	RingSeconds int             `json:"ring_seconds,omitempty"` // how long one request rings before it is missed. 0 = DefaultCallRingSeconds.
	PausedUntil string          `json:"paused_until,omitempty"` // RFC 3339; no owner call is announced before it.
	Hours       *VoiceCallHours `json:"hours,omitempty"`        // when owners may call; nil = any time.
	// QuestionCallMinutes is how long an owner's tap-only question waits
	// unanswered before the owner calls about it. 0 = DefaultQuestionCallMinutes.
	QuestionCallMinutes int `json:"question_call_minutes,omitempty"`
}

// DefaultQuestionCallMinutes is how long an owner's tap-only question waits
// before it escalates to a call, unless Settings say otherwise.
const DefaultQuestionCallMinutes = 15

// Bounds of a question's wait before a call, in minutes (call_after_minutes
// and QuestionCallMinutes alike).
const (
	MinQuestionCallMinutes = 5
	MaxQuestionCallMinutes = 240
)

// VoiceCallHours is a daily window [From, Until) in TZ; Until before From
// crosses midnight.
type VoiceCallHours struct {
	From  string `json:"from"`  // "HH:MM"
	Until string `json:"until"` // "HH:MM"
	TZ    string `json:"tz"`    // IANA zone of the device that set it
}

// DefaultCallRingSeconds is how long an owner's call request rings (D6).
const DefaultCallRingSeconds = 45

// DefaultVoiceBackendModel serves the tools of a voice call when no model is
// configured.
const DefaultVoiceBackendModel = "gpt-6.2-sol"

// GetVoiceConfig returns the voice settings with defaults filled in.
func GetVoiceConfig(cfg MoaConfig) VoiceConfig {
	var out VoiceConfig
	if cfg.Voice != nil {
		out = *cfg.Voice
	}
	if out.BackendModel == "" {
		out.BackendModel = DefaultVoiceBackendModel
	}
	return out
}

// PreviewConfig remembers how the browser reaches the Live Preview proxy. Only
// the address is stored: whether the proxy is running is decided per use, in
// memory, so Moa never reopens a port on startup because of a saved flag.
type PreviewConfig struct {
	PublicURL string `json:"public_url,omitempty"` // URL through which the browser reaches the proxy listener
	Port      int    `json:"port,omitempty"`       // Local port the listener binds on 127.0.0.1
}

// Compaction strategies: what the agent gets before its context is summarized.
//
// An automatic compaction arrives mid-task with no warning, so anything the
// agent had worked out but not yet written down is replaced by a summary.
const (
	// CompactPlain summarizes with no warning. What the agent was holding
	// survives only insofar as the summarizer captured it.
	CompactPlain = "plain"
	// CompactNotify tells the agent the threshold is near and to persist
	// anything that exists only in the conversation. Costs no extra request:
	// the notice rides on the next message.
	CompactNotify = "notify"
	// CompactPrepare gives the agent a full turn to prepare before compacting
	// (the /prepare-compact path). More thorough — it can use the ephemeral
	// checkpoint — but costs a request and may write files.
	CompactPrepare = "prepare"
)

// GetCompactStrategy returns the configured pre-compaction strategy.
//
// Defaults to notify: it is free, and measured against the real API an agent
// holding unsaved findings persisted them in 6 of 6 runs, while one with
// nothing pending wrote nothing — the notice alone (without telling it what to
// do) changed nothing in 6 of 6.
func GetCompactStrategy(cfg MoaConfig) string {
	switch cfg.CompactStrategy {
	case CompactPlain, CompactNotify, CompactPrepare:
		return cfg.CompactStrategy
	default:
		return CompactNotify
	}
}

// IsMemoryEnabled returns whether cross-session memory is enabled.
// Default is true when MemoryEnabled is nil (not configured).
func IsMemoryEnabled(cfg MoaConfig) bool {
	if cfg.MemoryEnabled != nil {
		return *cfg.MemoryEnabled
	}
	return true
}

// IsAutoVerifyEnabled returns whether auto-verify is enabled.
// Default is false when AutoVerify is nil (not configured).
func IsAutoVerifyEnabled(cfg MoaConfig) bool {
	return cfg.AutoVerify != nil && *cfg.AutoVerify
}

// IsPersistentShellEnabled returns whether the bash tool persists cwd and
// exported env across calls. Default is true when PersistentShell is nil.
func IsPersistentShellEnabled(cfg MoaConfig) bool {
	if cfg.PersistentShell != nil {
		return *cfg.PersistentShell
	}
	return true
}

// IsAskUserAsync reports whether ask_user is asynchronous for a session built
// with cfg. nil means "no opinion": the caller supplies its default.
func IsAskUserAsync(cfg MoaConfig, def bool) bool {
	if cfg.AskUserAsync != nil {
		return *cfg.AskUserAsync
	}
	return def
}

// IsResumeAfterRestartEnabled returns whether moa wakes the sessions a restart
// cut. On by default.
func IsResumeAfterRestartEnabled(cfg MoaConfig) bool {
	return cfg.ResumeAfterRestart == nil || *cfg.ResumeAfterRestart
}

// IsUpdateCheckEnabled returns whether release update checks are enabled.
// They are enabled by default; MOA_NO_UPDATE_CHECK=1 is handled by pkg/release.
func IsUpdateCheckEnabled(cfg MoaConfig) bool {
	return cfg.UpdateCheck == nil || *cfg.UpdateCheck
}

// GetTrimDisabled reports whether the pre-compaction tool-result elision is
// turned off. Absent means on: the trim is the cheaper of the two ways to make
// room, and a session that never edits its config should get it.
//
// It exists so the one feature that rewrites context on the critical path of
// every session can be switched off by editing a file, without a rebuild — the
// first thing anyone wants when a context change misbehaves.
func GetTrimDisabled(cfg MoaConfig) bool {
	return cfg.TrimDisabled != nil && *cfg.TrimDisabled
}

// GetContextMode returns the global context mode: ContextModePrune only when
// the config says exactly "prune". Absent or any other value is compaction,
// the behaviour of every session before the mode existed, so a typo can never
// switch a session to the experimental path.
func GetContextMode(cfg MoaConfig) string {
	if cfg.ContextMode == ContextModePrune {
		return ContextModePrune
	}
	return ContextModeCompact
}

// GetCompactAt returns the default soft compaction threshold in tokens, applied
// to sessions — and to the subagents they spawn — that carry no threshold of
// their own. 0 means automatic: compaction waits for the model's window, which
// is the behaviour of every session before this setting existed.
//
// A negative value reads as unset rather than as an error: a hand-edited config
// must not be able to hand the engine a threshold it would have to defend
// against later. Values below CompactionSettings.MinCompactAt are deliberately
// NOT clamped here — EffectiveWindow already raises them, and the floor depends
// on reserve/keep values that belong to a session that may not exist yet.
func GetCompactAt(cfg MoaConfig) int {
	if cfg.CompactAt > 0 {
		return cfg.CompactAt
	}
	return 0
}

// CompactModelSession is the CompactModel value meaning "summarize with the
// model the session is already using", which is how compaction behaved before
// this setting existed.
const CompactModelSession = "session"

// GetCompactModel returns the model spec that should write compaction
// summaries, or "" to use the session's own model.
//
// Compaction is extraction, not reasoning: the summarizer re-reads a flattened
// transcript under its own system prompt, so the session's model is not
// required to be the one doing it, and the strongest (most expensive) model is
// rarely the right tool for it.
//
// An unset value and the explicit "session" both mean the session's model. The
// spec is not validated here — a hand-edited config must not stop a session
// from loading — so callers resolve it and fall back when it names a model they
// cannot reach.
func GetCompactModel(cfg MoaConfig) string {
	spec := strings.TrimSpace(cfg.CompactModel)
	if spec == "" || strings.EqualFold(spec, CompactModelSession) {
		return ""
	}
	return spec
}

// GetCacheTTL returns the prompt-cache TTL for the interactive agent. The
// default is "1h": interactive sessions routinely sit idle for more than five
// minutes, and a lapsed cache forces a full-price prefix rebuild that costs far
// more than the 2x (vs 1.25x) write premium of the extended window. An explicit
// "5m" opts back into the provider's short-lived cache; anything else
// (including a typo) also gets the 1h default. Subagents and one-shot calls
// never use this — their runs are short-lived, so the 5m cache fits them.
func GetCacheTTL(cfg MoaConfig) string {
	if cfg.CacheTTL == "5m" {
		return ""
	}
	return "1h"
}

// CacheTTLDuration maps the configured cache retention to a concrete window.
// Anthropic's default ephemeral cache lives 5 minutes; the extended window
// ("1h") lives an hour. Each request refreshes the timer, so the cache stays
// warm until the last run + this duration.
func CacheTTLDuration(cfg MoaConfig) time.Duration {
	if GetCacheTTL(cfg) == "1h" {
		return time.Hour
	}
	return 5 * time.Minute
}

// GetSTTLanguage returns the ISO-639-1 language hint for speech-to-text.
// Default is "en" (English) when unset — a safe international default that also
// avoids Whisper mis-detecting short/ambiguous clips. Set "stt_language" in
// config (e.g. "es") to override; "auto" (any case) yields "" so the model
// auto-detects.
//
// The value is normalized to a lowercase two-letter code. Anything that isn't a
// plausible ISO-639-1 code (wrong length, non-letters) falls back to "en" so a
// typo can't turn every transcription into an HTTP 400 from the provider.
func GetSTTLanguage(cfg MoaConfig) string {
	lang := strings.ToLower(strings.TrimSpace(cfg.STTLanguage))
	if lang == "" {
		return "en"
	}
	if lang == "auto" {
		return ""
	}
	if len(lang) != 2 || lang[0] < 'a' || lang[0] > 'z' || lang[1] < 'a' || lang[1] > 'z' {
		return "en"
	}
	return lang
}

// DefaultSTTModel is the speech-to-text model used when none is configured.
//
// gpt-transcribe replaced whisper-1 as the default: on our own Spanish dictation
// it was faster, 25% cheaper per minute, and noticeably better at technical
// names (whisper turned "MCP" into "MSP" and "goreleaser" into "Gore Leaser").
const DefaultSTTModel = "gpt-transcribe"

// GetSTTModel returns the speech-to-text model id to send to the provider.
//
// Set "stt_model" in config to try another one (e.g. "whisper-1" to go back, or
// "gpt-4o-mini-transcribe" for half the price) without needing a new build:
// these models appear and change price faster than moa releases.
func GetSTTModel(cfg MoaConfig) string {
	if model := strings.TrimSpace(cfg.STTModel); model != "" {
		return model
	}
	return DefaultSTTModel
}

// sttVocabularyLimit caps how many terms reach the provider.
//
// This is a quality ceiling, not an API one. Every vendor that offers custom
// vocabulary warns that long lists make transcription WORSE — the model starts
// forcing your terms onto words that merely sound similar, and it can also
// disturb punctuation and language detection. Deepgram recommends 20-50 terms;
// we take the top of that range and keep the first ones, since people write the
// words that actually fail first.
const sttVocabularyLimit = 50

// BuildSTTPrompt turns a configured vocabulary into the provider's prompt hint.
//
// The prompt is a hint, not a substitution: it biases spelling toward these
// words without forcing them. We send it as a plain comma-separated list, the
// shape OpenAI documents for "a list of correct spellings".
//
// It deliberately uses "prompt" rather than the newer "keywords" field: whisper-1
// rejects keywords outright, and the model is user-configurable, so a vocabulary
// that only works on some models would be a trap. Both produce the same result
// in practice.
//
// Terms are trimmed, blank ones dropped, and duplicates removed case-insensitively
// (keeping the first spelling, which is the one the user cared to write).
func BuildSTTPrompt(vocabulary []string) string {
	if len(vocabulary) == 0 {
		return ""
	}
	terms := make([]string, 0, len(vocabulary))
	seen := make(map[string]bool, len(vocabulary))
	for _, term := range vocabulary {
		term = strings.TrimSpace(term)
		// Newlines would break the multipart field, and a comma inside a term
		// would read as two terms; both are user typos, so normalize to spaces.
		term = strings.Map(func(r rune) rune {
			if r == '\n' || r == '\r' || r == ',' {
				return ' '
			}
			return r
		}, term)
		term = strings.Join(strings.Fields(term), " ")
		if term == "" {
			continue
		}
		key := strings.ToLower(term)
		if seen[key] {
			continue
		}
		seen[key] = true
		terms = append(terms, term)
		if len(terms) == sttVocabularyLimit {
			break
		}
	}
	if len(terms) == 0 {
		return ""
	}
	return strings.Join(terms, ", ")
}

// GetMaxRunDuration parses MaxRunDurationStr into a time.Duration.
// Returns 0 (unlimited) if empty or invalid.
func GetMaxRunDuration(cfg MoaConfig) time.Duration {
	if cfg.MaxRunDurationStr == "" {
		return 0
	}
	d, err := time.ParseDuration(cfg.MaxRunDurationStr)
	if err != nil {
		return 0
	}
	return d
}

// GetSubagentMaxRunDuration parses SubagentMaxRunDuration into a
// time.Duration. Returns 0 (use package default) if empty or invalid.
func GetSubagentMaxRunDuration(cfg MoaConfig) time.Duration {
	if cfg.SubagentMaxRunDuration == "" {
		return 0
	}
	d, err := time.ParseDuration(cfg.SubagentMaxRunDuration)
	if err != nil {
		return 0
	}
	return d
}

// MCPServer defines an MCP tool server connection. A server is EITHER
// command-based (stdio: a local subprocess) OR url-based (streamable HTTP: a
// remote endpoint). Setting both, or neither, is a configuration error.
type MCPServer struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	// Lazy delays the connection until a tool is called, using previously
	// discovered tool metadata to advertise tools in the meantime.
	Lazy bool `json:"lazy,omitempty"`
	// IdleTimeout closes an unused connection after a Go duration (e.g. "15m").
	// Empty means the connection stays open until the session ends.
	IdleTimeout string `json:"idle_timeout,omitempty"`
	// URL is the streamable-HTTP endpoint of a remote MCP server. Only http and
	// https are accepted. It is an outbound connection to an endpoint the
	// operator configured, so it carries the same trust as the rest of the file.
	URL string `json:"url"`
	// Headers are extra HTTP headers sent on every request to URL (typically
	// Authorization). Ignored for command-based servers.
	Headers map[string]string `json:"headers"`
}

// IsRemote reports whether the server is reached over HTTP rather than spawned
// as a subprocess.
func (s MCPServer) IsRemote() bool { return s.URL != "" }

// Validate checks that the entry describes exactly one transport, and that a
// remote one points at an absolute http(s) URL.
func (s MCPServer) Validate() error {
	if s.IdleTimeout != "" {
		d, err := time.ParseDuration(s.IdleTimeout)
		if err != nil || d <= 0 {
			return errors.New(`"idle_timeout" must be a positive Go duration (e.g. "15m")`)
		}
	}
	if s.Command != "" && s.URL != "" {
		return errors.New(`set either "command" or "url", not both`)
	}
	if s.Command == "" && s.URL == "" {
		return errors.New(`missing "command" or "url"`)
	}
	if s.URL == "" {
		return nil
	}
	if s.Lazy || s.IdleTimeout != "" {
		return errors.New(`"lazy" and "idle_timeout" are only supported for command-based servers`)
	}
	u, err := url.Parse(s.URL)
	if err != nil {
		return fmt.Errorf("invalid url: %v", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("url must be an absolute http or https URL")
	}
	if u.User != nil {
		// Userinfo would travel in every log line and metadata dump that shows
		// the endpoint. Credentials belong in headers, which are treated as
		// secrets.
		return errors.New("credentials in URL not allowed; use headers")
	}
	return nil
}

// ValidateMCPServers checks every entry of a server map, reporting the first
// offending name (in name order, so the message is stable) so the user can fix
// the file.
func ValidateMCPServers(servers map[string]MCPServer) error {
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := servers[name].Validate(); err != nil {
			return fmt.Errorf("mcp server %q: %w", name, err)
		}
	}
	return nil
}

// PermissionsConfig controls tool execution approval.
type PermissionsConfig struct {
	Mode  string   `json:"mode"`  // "yolo", "ask", or "auto" (default: "yolo")
	Allow []string `json:"allow"` // Glob patterns auto-approved in ask mode: "Bash(npm:*)", "edit"
	Deny  []string `json:"deny"`  // Glob patterns always denied (checked before allow)
	Model string   `json:"model"` // Model for auto mode evaluator (e.g. "haiku")
	Rules []string `json:"rules"` // Natural language rules for auto mode
}

// LoadMoaConfig reads and merges config from global and project levels.
// Global: ~/.config/moa/config.json. Project: <cwd>/.moa/config.json.
// Project values override/extend global values.
// Also loads global .mcp.json (always). Project .mcp.json is handled
// separately in main.go behind a trust gate.
func LoadMoaConfig(cwd string) MoaConfig {
	global := loadConfigFile(globalConfigPath())

	// The repo-local .moa/config.json can escalate permissions (mode, allow/deny,
	// disable_sandbox) and comes from whatever repo the user happens to be in, so
	// it is only merged for explicitly-trusted directories — mirroring the
	// .mcp.json trust gate. Untrusted dirs get global config only. The interactive
	// trust prompt (CLI) is the sole path that adds a dir to TrustedProjectPaths.
	merged := global
	if IsProjectPathTrusted(global, cwd) {
		project := loadConfigFile(filepath.Join(cwd, ".moa", "config.json"))
		merged = mergeConfigs(global, project)
	}

	// Your own settings for this project, kept with your config rather than in
	// the repository. They come last so they win over the project's, and go
	// through the same merge, so a limit can be tightened but never relaxed.
	// No trust gate: this file is yours, and moa never writes to it.
	if state, err := LoadProjectState(cwd); err != nil {
		slog.Warn("project state: cannot read your settings for this project", "error", err)
	} else if state.Config != nil {
		merged = mergeConfigs(merged, *state.Config)
	}

	// Load global .mcp.json (always trusted).
	globalDir := filepath.Dir(globalConfigPath())
	if globalDir != "" && globalDir != "." {
		globalMCP, err := LoadMCPFile(filepath.Join(globalDir, ".mcp.json"))
		if err != nil && !os.IsNotExist(err) {
			fmt.Fprintf(os.Stderr, "warning: invalid %s: %v\n",
				filepath.Join(globalDir, ".mcp.json"), err)
		}
		merged.MCPServers = MergeMCPServers(merged.MCPServers, globalMCP)
	}

	return merged
}

func globalConfigPath() string {
	return ConfigSubdir("config.json")
}

// Serialize global reads through publication so a slow reader can't reinstall
// a superseded catalog. Repeated reads of unchanged config don't re-log errors.
var globalRead struct {
	sync.Mutex
	hash [sha256.Size]byte
}

func loadConfigFile(path string) MoaConfig {
	if path == "" {
		return MoaConfig{}
	}
	global := path == globalConfigPath()
	if global {
		globalRead.Lock()
		defer globalRead.Unlock()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if global && os.IsNotExist(err) {
			configured.Store(nil)
			globalRead.hash = [sha256.Size]byte{}
		}
		return MoaConfig{}
	}
	var cfg MoaConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		fmt.Fprintf(os.Stderr, "warning: corrupt config %s: %v\n", path, err)
		return MoaConfig{}
	}
	if global {
		if sum := sha256.Sum256(data); sum != globalRead.hash {
			if len(cfg.CustomModels)+len(cfg.CustomProviders) == 0 {
				configured.Store(nil)
			} else {
				configured.Store(buildCustomCatalog(cfg))
			}
			globalRead.hash = sum
		}
	}
	if err := ValidateAuxiliaryModelConfig(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "warning: invalid auxiliary model config %s: %v; disabling affected feature\n", path, err)
		if ValidateAuxiliaryModelSpec(cfg.AutoTitleModel) != nil {
			cfg.AutoTitleModel = "off"
		}
		if ValidateAuxiliaryModelSpec(cfg.SessionBriefModel) != nil {
			cfg.SessionBriefModel = "off"
		}
	}
	if err := cfg.WebSearch.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "warning: invalid web_search config %s: %v; disabling web_search\n", path, err)
		cfg.WebSearch = &WebSearchConfig{Provider: WebSearchOff}
	}
	if dropped := cfg.Events.DropInvalid(); len(dropped) > 0 {
		fmt.Fprintf(os.Stderr, "warning: invalid events config %s: dropping sources %s\n",
			path, strings.Join(dropped, ", "))
	}
	cfg.Events.WarnShortSecrets()
	return cfg
}

// ValidateAuxiliaryModelConfig validates the two background-model settings
// without requiring credentials. Credential availability is intentionally a
// startup concern: a valid config remains valid when a user logs out.
func ValidateAuxiliaryModelConfig(cfg MoaConfig) error {
	if err := ValidateAuxiliaryModelSpec(cfg.AutoTitleModel); err != nil {
		return fmt.Errorf("auto_title_model: %w", err)
	}
	if err := ValidateAuxiliaryModelSpec(cfg.SessionBriefModel); err != nil {
		return fmt.Errorf("session_brief_model: %w", err)
	}
	return nil
}

// mergeScalar returns override if non-zero, otherwise base.
func mergeScalar[T comparable](base, override T) T {
	var zero T
	if override != zero {
		return override
	}
	return base
}

// concat joins two slices into a new one. Unlike append(base, override...) it
// can never write into base's spare capacity, so a merged config cannot corrupt
// the config it was merged from.
func concat[T any](base, override []T) []T {
	if len(base) == 0 && len(override) == 0 {
		return nil
	}
	out := make([]T, 0, len(base)+len(override))
	out = append(out, base...)
	out = append(out, override...)
	return out
}

func mergeConfigs(base, override MoaConfig) MoaConfig {
	merged := MoaConfig{
		CustomModels:    base.CustomModels,
		CustomProviders: base.CustomProviders,
		DisableSandbox:  base.DisableSandbox || override.DisableSandbox,
		AllowedPaths:    append(base.AllowedPaths, override.AllowedPaths...),
		PathScope:       mergeScalar(base.PathScope, override.PathScope),
		PinnedModels:    base.PinnedModels, // global-only preference; project level ignored
		// Global-only like PinnedModels: a delegation policy (default model and
		// allowlist) belongs to the owner, so a project config must not override it.
		SubagentDefaultModel:  base.SubagentDefaultModel,
		SubagentAllowedModels: base.SubagentAllowedModels,
		MCPServers:            MergeMCPServers(base.MCPServers, override.MCPServers),
		// disabled is a veto that accumulates across levels: a project can add
		// to but never relax a global disable (union, deduplicated). Provenance
		// is lost here, so a scope-aware caller uses LoadMoaConfigResolved.
		DisabledMCPServers:  unionStrings(base.DisabledMCPServers, override.DisabledMCPServers),
		TrustedMCPPaths:     base.TrustedMCPPaths,     // global-only; persisted via SaveGlobalConfig
		TrustedProjectPaths: base.TrustedProjectPaths, // global-only; persisted via SaveGlobalConfig
		// The preview address is the owner's, not a project's: a repository must
		// never be able to tell Moa where to publish a proxy.
		Preview: base.Preview,
		// The dreaming runs for the server, not for a repository: only the
		// global choice counts.
		DreamingReaderModel:    base.DreamingReaderModel,
		DreamingOrganizerModel: base.DreamingOrganizerModel,
		// Global-only: a repository must not choose how, or at whose cost, the
		// owner's calls are made.
		Voice: base.Voice,
		// Global-only: pings are spend the owner opts into, not a project.
		CacheKeepAlive: base.CacheKeepAlive,
		// Global-only: a repository must not redirect the user's queries.
		WebSearch: base.WebSearch,
		Permissions: PermissionsConfig{
			Mode:  mergeScalar(base.Permissions.Mode, override.Permissions.Mode),
			Model: mergeScalar(base.Permissions.Model, override.Permissions.Model),
			Allow: append(base.Permissions.Allow, override.Permissions.Allow...),
			Deny:  append(base.Permissions.Deny, override.Permissions.Deny...),
			Rules: append(base.Permissions.Rules, override.Permissions.Rules...),
		},
		BraveAPIKey:       mergeScalar(base.BraveAPIKey, override.BraveAPIKey),
		AutoTitleModel:    mergeScalar(base.AutoTitleModel, override.AutoTitleModel),
		SessionBriefModel: mergeScalar(base.SessionBriefModel, override.SessionBriefModel),
		CacheTTL:          mergeScalar(base.CacheTTL, override.CacheTTL),
		STTLanguage:       mergeScalar(base.STTLanguage, override.STTLanguage),
		STTModel:          mergeScalar(base.STTModel, override.STTModel),
		// Vocabulary accumulates instead of replacing: a project adds its own
		// jargon on top of the names you set globally, rather than erasing them.
		// Concatenated into a fresh slice so neither input is ever aliased.
		STTVocabulary: concat(base.STTVocabulary, override.STTVocabulary),
		// A project may set its own compaction default (its sessions tend to be
		// longer or shorter than average); with none set the global one carries
		// through. mergeConfigs builds the result field by field, so leaving this
		// out would silently drop the global value at project level.
		CompactAt: mergeScalar(base.CompactAt, override.CompactAt),
		// Same reasoning for the summarizer: a project may pick its own, and
		// with none set the global choice must survive the merge.
		CompactModel:  mergeScalar(base.CompactModel, override.CompactModel),
		PushSummaries: mergeScalar(base.PushSummaries, override.PushSummaries),
		// Where notification secrets are sent: a repository's project config
		// must not be able to redirect them.
		PushRelayURL: base.PushRelayURL,
		// Global only (decisions/poda-de-contexto.md): one switch for every
		// session, owner and subagent; a project config cannot change it.
		ContextMode: base.ContextMode,
		// A pointer, so an unset project config (nil) leaves the global switch
		// alone while an explicit false can still turn the trim back on for one
		// project after disabling it globally.
		TrimDisabled: mergeScalar(base.TrimDisabled, override.TrimDisabled),
	}
	// MaxBudget: project can tighten but not disable a global budget.
	if override.MaxBudget > 0 {
		merged.MaxBudget = override.MaxBudget
	} else {
		merged.MaxBudget = base.MaxBudget
	}
	// Project config may tighten resource guardrails but never relax a global
	// limit. A zero project value means "not specified", not "unlimited".
	merged.MaxTurns = tighterPositiveLimit(base.MaxTurns, override.MaxTurns)
	merged.MaxToolCallsPerTurn = tighterPositiveLimit(base.MaxToolCallsPerTurn, override.MaxToolCallsPerTurn)
	merged.MaxRunDurationStr = tighterDurationLimit(base.MaxRunDurationStr, override.MaxRunDurationStr)
	// MemoryEnabled: project overrides global (explicit wins).
	if override.MemoryEnabled != nil {
		merged.MemoryEnabled = override.MemoryEnabled
	} else {
		merged.MemoryEnabled = base.MemoryEnabled
	}
	// AutoVerify: project overrides global (explicit wins).
	if override.AutoVerify != nil {
		merged.AutoVerify = override.AutoVerify
	} else {
		merged.AutoVerify = base.AutoVerify
	}
	// PersistentShell: project overrides global (explicit wins).
	if override.PersistentShell != nil {
		merged.PersistentShell = override.PersistentShell
	} else {
		merged.PersistentShell = base.PersistentShell
	}
	// AskUserAsync: project overrides global (explicit wins).
	if override.AskUserAsync != nil {
		merged.AskUserAsync = override.AskUserAsync
	} else {
		merged.AskUserAsync = base.AskUserAsync
	}
	// A global opt-out is a privacy preference, not a project setting: a
	// trusted repository must never silently turn GitHub requests back on.
	if base.UpdateCheck != nil && !*base.UpdateCheck {
		merged.UpdateCheck = base.UpdateCheck
	} else if override.UpdateCheck != nil {
		merged.UpdateCheck = override.UpdateCheck
	} else {
		merged.UpdateCheck = base.UpdateCheck
	}
	merged.SubagentMaxTurns = mergeScalar(base.SubagentMaxTurns, override.SubagentMaxTurns)
	merged.SubagentMaxRunDuration = mergeScalar(base.SubagentMaxRunDuration, override.SubagentMaxRunDuration)
	// Event sources carry webhook secrets and are global-only: a project
	// config must not add a hook or override a secret.
	merged.Events = base.Events
	// What happens after a restart is the server's policy, not a project's.
	merged.ResumeAfterRestart = base.ResumeAfterRestart
	// The remote control server acts as the user: a repository must never be
	// able to open, move or reconfigure it.
	merged.RemoteMCP = base.RemoteMCP
	merged.SubagentMaxConcurrent = mergeScalar(base.SubagentMaxConcurrent, override.SubagentMaxConcurrent)
	return merged
}

func tighterPositiveLimit(base, override int) int {
	if override <= 0 {
		return base
	}
	if base <= 0 || override < base {
		return override
	}
	return base
}

func tighterDurationLimit(base, override string) string {
	if override == "" {
		return base
	}
	overrideDuration, err := time.ParseDuration(override)
	if err != nil || overrideDuration <= 0 {
		return base
	}
	if base == "" {
		return override
	}
	baseDuration, err := time.ParseDuration(base)
	if err != nil || baseDuration <= 0 || overrideDuration < baseDuration {
		return override
	}
	return base
}

// SaveGlobalConfig reads the current global config, applies update, and writes
// it back atomically. Creates ~/.config/moa/ if it doesn't exist.
func SaveGlobalConfig(update func(*MoaConfig)) error {
	path := globalConfigPath()
	if path == "" {
		return fmt.Errorf("cannot determine home directory")
	}
	return saveConfigFile(path, update)
}

// SaveProjectConfig reads the current project config, applies update, and writes
// it back atomically. Creates <cwd>/.moa/ if it doesn't exist.
func SaveProjectConfig(cwd string, update func(*MoaConfig)) error {
	return saveConfigFile(filepath.Join(cwd, ".moa", "config.json"), update)
}

// UpdatePinnedModels returns models with id added or removed. Adding preserves
// the existing order and appends new IDs; removing preserves the order of IDs
// that remain.
func UpdatePinnedModels(models []string, id string, pinned bool) []string {
	if pinned {
		updated := append([]string(nil), models...)
		for _, model := range updated {
			if model == id {
				return updated
			}
		}
		return append(updated, id)
	}

	updated := make([]string, 0, len(models))
	for _, model := range models {
		if model != id {
			updated = append(updated, model)
		}
	}
	return updated
}

// saveConfigFile is the read-modify-write primitive shared by SaveGlobalConfig
// and SaveProjectConfig. It re-reads path from disk, applies update, and writes
// the result back atomically (temp file → rename), creating parent dirs. Only
// what update changed is rewritten: fields this version does not know survive.
func saveConfigFile(path string, update func(*MoaConfig)) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("creating config dir: %w", err)
	}
	unlock, err := lockConfigFile(path + ".lock")
	if err != nil {
		return fmt.Errorf("locking config: %w", err)
	}
	defer unlock()

	// Never turn a failed read or a half-written JSON document into a
	// fresh config when saving an unrelated preference.
	var cfg MoaConfig
	raw, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return fmt.Errorf("refusing to overwrite invalid config %s: %w", path, err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	before, err := json.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("encoding config: %w", err)
	}
	update(&cfg)
	after, err := json.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("encoding config: %w", err)
	}
	if raw != nil {
		if bytes.Equal(before, after) {
			return nil
		}
		// Keep what this version does not know about.
		if after, err = applyConfigChange(raw, before, after); err != nil {
			return fmt.Errorf("encoding config: %w", err)
		}
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, after, "", "  "); err != nil {
		return fmt.Errorf("encoding config: %w", err)
	}
	data := indented.Bytes()

	// Atomic write: temp file in same dir → rename.
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("creating config temp file: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("setting config permissions: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing config: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("saving config: %w", err)
	}
	return nil
}

// mcpFileFormat matches Claude Code's .mcp.json structure.
type mcpFileFormat struct {
	MCPServers map[string]MCPServer `json:"mcpServers"`
}

// LoadMCPFile reads a .mcp.json file. Returns nil map if file doesn't exist.
// Returns error for parse failures — and for entries that don't describe
// exactly one valid transport — so callers can warn the user instead of
// silently starting a half-defined server.
func LoadMCPFile(path string) (map[string]MCPServer, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f mcpFileFormat
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parse %s: %w", filepath.Base(path), err)
	}
	if err := ValidateMCPServers(f.MCPServers); err != nil {
		return nil, fmt.Errorf("parse %s: %w", filepath.Base(path), err)
	}
	return f.MCPServers, nil
}

// MergeMCPServers merges server maps. Later maps override earlier ones by name
// (full replacement, not field-level merge).
func MergeMCPServers(maps ...map[string]MCPServer) map[string]MCPServer {
	result := make(map[string]MCPServer)
	for _, m := range maps {
		for k, v := range m {
			result[k] = v
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

// ResolvePathScope determines the effective path scope from config values.
//
// permMode is expected to be already resolved by the caller: bootstrap defaults
// an unset permission mode to "yolo" (moa's out-of-the-box posture for a
// single-user local tool) BEFORE calling this, so in normal operation the
// empty-mode branch below is never hit and the effective default scope is
// "unrestricted". The empty-mode → "workspace" branch is only a conservative
// fallback for direct callers that pass an unresolved mode; it does NOT reflect
// the CLI default.
//
// Priority:
//  1. Explicit pathScope ("workspace" or "unrestricted") — use as-is
//  2. Legacy disableSandbox: true → "unrestricted"
//  3. Derive from permission mode:
//     - "yolo" or "ask" → "unrestricted"
//     - "auto" → "workspace"
//     - "" (unresolved) → "workspace" (conservative fallback; see note above)
func ResolvePathScope(pathScope string, disableSandbox bool, permMode string) string {
	if pathScope == "workspace" || pathScope == "unrestricted" {
		return pathScope
	}
	if disableSandbox {
		return "unrestricted"
	}
	switch permMode {
	case "yolo", "ask":
		return "unrestricted"
	default:
		return "workspace"
	}
}

// PromptCacheKey builds the conversation identifier sent to the Responses
// providers (OpenAI, xAI) so requests sharing a prefix reach the machine
// holding their cache. Cache entries are per-machine, and traffic above a
// provider's per-machine limit overflows elsewhere and misses; a stable key
// per conversation is what keeps a session pinned to its own cache.
//
// The key only influences routing — a read still requires the prefix to match —
// so it is never a correctness concern, and an empty sessionID yields an empty
// key that callers omit from the request.
//
// It deliberately excludes the model: routing is already per-model, so adding
// it would only churn the key on every model switch. The session id is a random
// token, not derived from user content.
func PromptCacheKey(sessionID string) string {
	if sessionID == "" {
		return ""
	}
	return "moa:session:" + sessionID
}

// CacheDebug reports whether prompt-cache diagnostics are on
// (MOA_DEBUG_CACHE=1): the per-request shape and body-fingerprint logs and the
// provider's response request-id. They carry hashes, sizes and positions only
// — never message content, tokens or secrets — but are one line or more per
// request, so they are opt-in. Failure logs do not depend on it.
func CacheDebug() bool { return os.Getenv("MOA_DEBUG_CACHE") == "1" }

// SubagentPromptCacheKey derives a child's cache key from its parent session.
// Children of one session share the key: GPT-5.6 still reads a matching
// instructions+tools prefix on a sibling's first request (measured on disk:
// terra subagents ~49% first-request hits without a key, via prefix-hash
// routing). A per-job suffix would pin each child to its own machine and
// throw that away. The parent stays on a different key because its tool set
// (subagent, ask_user, …) is not the child's.
func SubagentPromptCacheKey(parentKey string) string {
	if parentKey == "" {
		return ""
	}
	return parentKey + ":subagent"
}
