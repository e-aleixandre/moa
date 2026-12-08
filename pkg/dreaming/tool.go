package dreaming

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/e-aleixandre/moa/pkg/core"
)

// UndoToolName is the owner's tool to undo a night.
const UndoToolName = "dreaming_undo"

// NewUndoTool lets the owner undo one night of the book's dreaming, by the
// commit the morning news gave. It is registered only in the owner's own
// conversation, and only for an owner that has the dreaming configured.
func NewUndoTool(codebaseDir string) core.Tool {
	return core.Tool{
		Name:        UndoToolName,
		Deferrable:  true,
		Label:       "Undo dreaming",
		Description: "Undo one night of book dreaming by the commit from morning news (skips sheets edited since). Use only when the user asks.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"commit":{"type":"string","description":"Commit hex ID from morning news (7+ chars)"}},"required":["commit"]}`),
		Effect:      core.EffectWritePath,
		LockKey:     func(map[string]any) string { return "dreaming:" + codebaseDir },
		Execute: func(_ context.Context, params map[string]any, _ func(core.Result)) (core.Result, error) {
			commit, _ := params["commit"].(string)
			commit = strings.TrimSpace(commit)
			if len(commit) < 7 || strings.Trim(commit, "0123456789abcdef") != "" {
				return core.ErrorResult("commit must be the hex id from the morning news"), nil
			}
			rep, err := Store{Codebase: codebaseDir}.Undo(commit, nil)
			if errors.Is(err, ErrBusy) {
				return core.ErrorResult(err.Error()), nil
			}
			if err != nil {
				return core.ErrorResult("could not undo: " + err.Error()), nil
			}
			msg := fmt.Sprintf("Undone: %d sheets restored.", len(rep.Applied))
			if len(rep.Conflicts) > 0 {
				msg += " Left as they are because they changed after that night: " + trimIDs(rep.Conflicts) + "."
			}
			return core.TextResult(msg), nil
		},
	}
}
