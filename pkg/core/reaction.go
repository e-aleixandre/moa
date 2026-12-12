package core

import (
	"strings"
	"unicode"
)

const SourceReaction = "reaction"

// Reaction is recorded on the turn input or tool result, never by editing a
// past message. Flat strings round-trip through AgentMessage.Custom on disk.
type Reaction struct {
	Target string `json:"target_msg_id"`
	Emoji  string `json:"emoji"`
	From   string `json:"from"`
}

func ValidReactionEmoji(s string) bool {
	return s != "" && len(s) <= 64 && strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || r == unicode.ReplacementChar
	}) < 0
}

func (r Reaction) Custom() map[string]any {
	return map[string]any{"source": SourceReaction, "target_msg_id": r.Target, "emoji": r.Emoji, "from": r.From}
}

func ReactionFromCustom(custom map[string]any) *Reaction {
	if custom["source"] != SourceReaction {
		return nil
	}
	target, _ := custom["target_msg_id"].(string)
	emoji, _ := custom["emoji"].(string)
	from, _ := custom["from"].(string)
	if target == "" || len(target) > 128 || !ValidReactionEmoji(emoji) || (from != "assistant" && from != "user") {
		return nil
	}
	return &Reaction{Target: target, Emoji: emoji, From: from}
}
