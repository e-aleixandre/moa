package serve

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/e-aleixandre/moa/pkg/recall"
	"github.com/e-aleixandre/moa/pkg/tool"
)

const (
	quickTimeout  = 30 * time.Second
	quickOutput   = 24 * 1024 // per stream
	quickMaxSteps = 6
)

type quickRequest struct {
	Mode            string              `json:"mode"`
	Text            string              `json:"text"`
	Cwd             string              `json:"cwd"`
	OriginalRequest string              `json:"originalRequest,omitempty"` // unchanged confirmation only
	History         []quickHistoryEntry `json:"history,omitempty"`
}

type quickHistoryEntry struct {
	Request string      `json:"request,omitempty"`
	Steps   []quickStep `json:"steps,omitempty"`
}

type quickStep struct {
	Command   string `json:"command"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	ExitCode  int    `json:"exitCode"`
	TimedOut  bool   `json:"timedOut,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

type quickResponse struct {
	Cwd     string      `json:"cwd"`
	Steps   []quickStep `json:"steps"`
	Pending string      `json:"pending,omitempty"`
	Error   string      `json:"error,omitempty"`
}

// No session, transcript, job or shell state on the server. Even the directory
// is round-tripped by the sheet. Closing it cancels the HTTP request.
func handleQuickShell(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var req quickRequest
		// Allow room for scrollback without increasing the command limit.
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128<<10))
		if err != nil || json.Unmarshal(b, &req) != nil || len(req.Text) > 16<<10 || len(req.OriginalRequest) > 16<<10 ||
			(req.Mode != "command" && req.Mode != "natural") || strings.TrimSpace(req.Text) == "" || strings.ContainsRune(req.Text, 0) {
			http.Error(w, "Invalid terminal request.", 400)
			return
		}
		home, err := os.UserHomeDir()
		if err != nil {
			http.Error(w, "Home directory unavailable.", 500)
			return
		}
		if req.Cwd == "" {
			req.Cwd = home
		}
		if info, err := os.Stat(req.Cwd); !filepath.IsAbs(req.Cwd) || err != nil || !info.IsDir() {
			http.Error(w, "Directory unavailable. Reset to return home.", 400)
			return
		}
		out := quickResponse{Cwd: req.Cwd, Steps: []quickStep{}}
		ctx, cancel := context.WithTimeout(r.Context(), 80*time.Second)
		defer cancel()
		if req.Mode == "command" {
			step := out.run(ctx, home, req.Text, req.Text, quickTimeout)
			if strings.TrimSpace(req.OriginalRequest) != "" && step.ExitCode != 0 && !step.TimedOut && ctx.Err() == nil {
				m.planQuickShell(ctx, home, req.OriginalRequest, req.History, &out)
			}
		} else {
			m.planQuickShell(ctx, home, req.Text, req.History, &out)
		}
		if out.Cwd == home {
			out.Cwd = ""
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// The EXIT trap keeps the status of the original script. Its NUL-framed
// trailer survives head/tail truncation without needing a temporary file.
const quickTrap = `trap 'builtin printf "\000moa-cwd:%s\000" "$PWD" >&2' EXIT
`

func (out *quickResponse) run(ctx context.Context, home, command, script string, timeout time.Duration) quickStep {
	env := []string{"HOME=" + home, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=C.UTF-8", "TERM=dumb", "NO_COLOR=1"}
	result := tool.RunShell(ctx, tool.ShellConfig{Command: quickTrap + script, Dir: out.Cwd, Env: env, Timeout: timeout, MaxOutput: quickOutput - 128, NoSpill: true})
	const marker = "\x00moa-cwd:"
	if i := strings.LastIndex(result.Stderr, marker); i >= 0 && strings.HasSuffix(result.Stderr, "\x00") {
		cwd := result.Stderr[i+len(marker) : len(result.Stderr)-1]
		if filepath.IsAbs(cwd) {
			out.Cwd = cwd
		}
		result.Stderr = result.Stderr[:i]
	}
	step := quickStep{Command: recall.RedactArchiveText(command), ExitCode: result.ExitCode, TimedOut: result.TimedOut, Truncated: result.Truncated}
	clean := func(s string) string {
		s = tool.StripANSI(strings.ToValidUTF8(s, ""))
		s = strings.Map(func(r rune) rune {
			if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
				return -1
			}
			return r
		}, s)
		// Redact the visible text before any output or history truncation.
		s = recall.RedactArchiveText(s)
		if len(s) > quickOutput {
			step.Truncated = true
			s = strings.ToValidUTF8(s[:quickOutput], "")
		}
		return s
	}
	step.Stdout, step.Stderr = clean(result.Stdout), clean(result.Stderr)
	out.Steps = append(out.Steps, step)
	return step
}

// No general shell parsing on the automatic path. Only literal words, simple
// switches and a small set of inspections; anything else stays editable.
var quickWords = regexp.MustCompile(`^[a-zA-Z0-9_./~ -]+$`)
var quickSensitive = regexp.MustCompile(`(?i)(^|/)\.[^/]|^/(proc|sys|dev|run)(/|$)|^/etc/|secret|credential|token|password|auth\.json|\.pem|\.key|id_rsa|id_ed25519`)

func quickGitStatus(command string) bool {
	return command == "git status" || command == "git status -s" || command == "git status --short"
}

func quickInspection(command, cwd, home string) string {
	if !quickWords.MatchString(command) {
		return ""
	}
	args := strings.Fields(command)
	if len(args) == 0 {
		return ""
	}
	switch args[0] {
	case "ls", "pwd", "free", "df", "du", "uptime", "uname", "whoami", "wc", "head", "tail", "cat":
		// Validate the operands below.
	case "ps":
		if command == "ps" || command == "ps -e" || command == "ps -A" {
			return command
		}
		return ""
	case "git":
		if quickGitStatus(command) {
			// A repository can configure executable filters, hooks and external
			// helpers. Don't invoke them or write the optional index refresh.
			return `export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_OPTIONAL_LOCKS=0 GIT_NO_LAZY_FETCH=1
 git config --includes --get-regexp '^filter\.' >/dev/null
 if [ "$?" = 1 ]; then git -c core.fsmonitor=false -c core.hooksPath=/dev/null status --ignore-submodules=all` + strings.TrimPrefix(command, "git status") + `
 else echo 'Cannot inspect repository filters safely.' >&2; exit 1; fi`
		}
		return ""
	default:
		return ""
	}

	// Check each operand, including relative names in a sensitive cwd and
	// symlinks into credential stores. Reject ambiguous paths, not just tokens.
	for _, arg := range args[1:] {
		if strings.HasPrefix(arg, "-") {
			if strings.HasPrefix(arg, "--") || strings.ContainsAny(arg, "/.~") {
				return ""
			}
			continue
		}
		if strings.HasPrefix(arg, "~") {
			if arg != "~" && !strings.HasPrefix(arg, "~/") {
				return ""
			}
			arg = home + arg[1:]
		}
		if quickSensitive.MatchString(arg) {
			return ""
		}
		path := arg
		if !filepath.IsAbs(arg) {
			path = filepath.Join(cwd, arg)
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || quickSensitive.MatchString(resolved) {
			return ""
		}
		if args[0] == "cat" || args[0] == "head" || args[0] == "tail" || args[0] == "wc" {
			if info, err := os.Stat(resolved); err != nil || !info.Mode().IsRegular() {
				return ""
			}
		}
	}
	return command
}
