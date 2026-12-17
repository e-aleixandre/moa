package serve

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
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

	// emit, when set, receives live events for NDJSON clients.
	emit func(quickEvent)
}

// quickEvent is one NDJSON line: step_start, step_end or done.
type quickEvent struct {
	Type    string     `json:"type"`
	Command string     `json:"command,omitempty"`
	Cwd     string     `json:"cwd"`
	Step    *quickStep `json:"step,omitempty"`
	Pending string     `json:"pending,omitempty"`
	Error   string     `json:"error,omitempty"`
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
		stream := strings.Contains(r.Header.Get("Accept"), "application/x-ndjson")
		if stream {
			rc := http.NewResponseController(w)
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.Header().Set("X-Accel-Buffering", "no")
			w.WriteHeader(http.StatusOK)
			enc := json.NewEncoder(w)
			out.emit = func(ev quickEvent) {
				if enc.Encode(ev) == nil {
					_ = rc.Flush()
				}
			}
			_ = rc.Flush()
		}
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
		if stream {
			out.emit(quickEvent{Type: "done", Cwd: out.Cwd, Pending: out.Pending, Error: out.Error})
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// The EXIT trap keeps the status of the original script. Its NUL-framed
// trailer survives head/tail truncation without needing a temporary file.
const quickTrap = `trap 'builtin printf "\000moa-cwd:%s\000" "$PWD" >&2' EXIT
`

func (out *quickResponse) run(ctx context.Context, home, command, script string, timeout time.Duration) quickStep {
	if out.emit != nil {
		out.emit(quickEvent{Type: "step_start", Command: recall.RedactArchiveText(command), Cwd: quickCwd(home, out.Cwd)})
	}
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
	if out.emit != nil {
		out.emit(quickEvent{Type: "step_end", Step: &step, Cwd: quickCwd(home, out.Cwd)})
	}
	return step
}

// quickCwd reports the home directory as "", as the final response does.
func quickCwd(home, cwd string) string {
	if cwd == home {
		return ""
	}
	return cwd
}
