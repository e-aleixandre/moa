// Package recall is a derived, per-project full-text index over the session
// transcripts, and the read-only `recall` tool that searches it.
package recall

import (
	"context"
	"errors"

	"github.com/e-aleixandre/moa/pkg/core"
)

const (
	archiveName     = "archive.sqlite"
	redactedMark    = "[REDACTED_SECRET]"
	redactorVersion = 1
	MaxOutputBytes  = 16 << 10
)

type Config struct {
	SessionsDir  string
	CodebasesDir string
}

type Caller struct {
	SessionID   string
	Owner       bool
	CodebaseKey string
}

type Service struct{ cfg Config }

func New(cfg Config) *Service                 { return &Service{cfg: cfg} }
func (s *Service) Close()                     {}
func (s *Service) Sync(context.Context) error { return errors.New("not implemented") }
func (s *Service) shardPath(key string) string {
	return s.cfg.CodebasesDir + "/" + key + "/" + archiveName
}
func (s *Service) Tool(Caller) core.Tool {
	return core.Tool{Name: "recall", Execute: func(context.Context, map[string]any, func(core.Result)) (core.Result, error) {
		return core.ErrorResult("not implemented"), nil
	}}
}

func RedactArchiveText(s string) string { return s }
