// Package friction is the report_friction tool: an agent running unattended
// (a subagent, a scheduled run) records a real obstacle in the harness or its
// environment so the owner can find it later, instead of working around it
// silently. Reports are appended to one JSONL file under the config directory.
package friction

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/recall"
)

const (
	// ToolName is the tool's name on the wire.
	ToolName = "report_friction"

	maxSummaryBytes = 200
	maxDetailBytes  = 1500
	// maxLineBytes keeps one record in a single O_APPEND write, which the
	// kernel does not interleave with another process's append for files of
	// this size on local filesystems.
	maxLineBytes = 3500
	// MaxFileBytes stops a looping agent from growing the file without bound.
	MaxFileBytes = 1 << 20
)

var categories = []string{"missing_tool", "broken_env", "auth_error", "hook_false_positive", "other"}

// Record is one JSONL line.
type Record struct {
	Time     string `json:"time"`
	Category string `json:"category"`
	Summary  string `json:"summary"`
	Detail   string `json:"detail,omitempty"`
}

var mu sync.Mutex

// DefaultPath is ~/.config/moa/friction.jsonl (or under MOA_CONFIG_DIR).
func DefaultPath() string { return core.ConfigSubdir("friction.jsonl") }

// NewTool returns the tool writing to path; an empty path resolves
// DefaultPath on each call, so tests running under the config harness never
// reach the developer's real home.
func NewTool(path string) core.Tool {
	return core.Tool{
		Name:       ToolName,
		Label:      "Report friction",
		Deferrable: true,
		Description: "Record a real obstacle in the harness or environment that blocked or slowed you (a missing tool, broken environment, auth error, a hook that blocked a legitimate action). " +
			"Use only for unattended work when you cannot ask anyone; it does not stop the run. Never include secrets.",
		Parameters: json.RawMessage(`{"type":"object","properties":{` +
			`"category":{"type":"string","enum":["missing_tool","broken_env","auth_error","hook_false_positive","other"]},` +
			`"summary":{"type":"string","description":"One line, max 200 bytes"},` +
			`"detail":{"type":"string","description":"What you tried and what happened, max 1500 bytes"}},` +
			`"required":["category","summary"]}`),
		Effect:  core.EffectWritePath,
		LockKey: func(map[string]any) string { return "friction-log" },
		Execute: func(ctx context.Context, params map[string]any, onUpdate func(core.Result)) (core.Result, error) {
			cat, _ := params["category"].(string)
			summary, _ := params["summary"].(string)
			detail, _ := params["detail"].(string)
			p := path
			if p == "" {
				p = DefaultPath()
			}
			if err := Append(p, cat, summary, detail); err != nil {
				return core.ErrorResult(err.Error()), nil
			}
			return core.TextResult("Friction recorded."), nil
		},
	}
}

// Append validates, redacts and appends one record.
func Append(path, category, summary, detail string) (err error) {
	if path == "" {
		return fmt.Errorf("friction log unavailable: no config directory")
	}
	valid := false
	for _, c := range categories {
		valid = valid || c == category
	}
	if !valid {
		return fmt.Errorf("category must be one of: %s", strings.Join(categories, ", "))
	}
	summary = clean(summary, maxSummaryBytes)
	if summary == "" {
		return fmt.Errorf("summary is required")
	}
	rec := Record{
		Time:     time.Now().UTC().Format(time.RFC3339),
		Category: category,
		Summary:  summary,
		Detail:   clean(detail, maxDetailBytes),
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	// JSON escaping can grow the line past the budget: drop the detail first.
	if len(line) >= maxLineBytes {
		rec.Detail = ""
		if line, err = json.Marshal(rec); err != nil {
			return err
		}
	}
	line = append(line, '\n')

	mu.Lock()
	defer mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	if st, serr := f.Stat(); serr == nil && st.Size() >= MaxFileBytes {
		return fmt.Errorf("friction log is full; the owner has to rotate it")
	}
	_, err = f.Write(line)
	return err
}

// clean redacts credential shapes, flattens newlines and truncates on a rune
// boundary.
func clean(s string, max int) string {
	s = recall.RedactArchiveText(strings.TrimSpace(s))
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= max {
		return s
	}
	s = s[:max]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
