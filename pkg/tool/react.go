package tool

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/e-aleixandre/moa/pkg/core"
)

func NewReact(resolve func(string) string) core.Tool {
	return core.Tool{
		Name: "react", Label: "React",
		Description: `React with an emoji to a chat message (default: latest user message). Only finish silently for a pure notice or acknowledgement needing no action or answer. Never replace a real reply or task with a reaction.`,
		Parameters:  json.RawMessage(`{"type":"object","properties":{"emoji":{"type":"string"},"message_id":{"type":"string"}},"required":["emoji"],"additionalProperties":false}`),
		Execute: func(_ context.Context, args map[string]any, _ func(core.Result)) (core.Result, error) {
			emoji, _ := args["emoji"].(string)
			emoji = strings.TrimSpace(emoji)
			if !core.ValidReactionEmoji(emoji) {
				return core.ErrorResult("expected a short emoji"), nil
			}
			id, ok := args["message_id"].(string)
			if args["message_id"] != nil && !ok {
				return core.ErrorResult("invalid message_id"), nil
			}
			target := resolve(id)
			if target == "" {
				return core.ErrorResult("no matching chat message"), nil
			}
			result := core.TextResult("Reacted.")
			result.Custom = core.Reaction{Target: target, Emoji: emoji, From: "assistant"}.Custom()
			return result, nil
		},
	}
}
