package serve

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"strings"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
)

// Resolve on the active transcript, including the unsaved tail. Internal
// wake-ups (notably other reactions) are not the last human message.
func reactionTarget(sess *ManagedSession, id string) string {
	var found string
	sess.runtime.Context().VisitTranscript(func(m *core.AgentMessage) {
		if m.MsgID == "" || len(m.MsgID) > 128 || (id != "" && id != m.MsgID) {
			return
		}
		switch m.Role {
		case "user":
			if isExtensionMessage(m.Custom) && m.Custom["source"] != core.SourceRemoteMCP {
				return
			}
		case "assistant":
			if id == "" || strings.TrimSpace(core.ExtractAssistantText(*m)) == "" {
				return
			}
		default:
			return
		}
		found = m.MsgID
	})
	return found
}

func handleReaction(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limitBody(w, r, 1024)
		var body struct {
			Target string `json:"target_msg_id"`
			Emoji  string `json:"emoji"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", 400)
			return
		}
		reaction := core.Reaction{Target: body.Target, Emoji: strings.TrimSpace(body.Emoji), From: "user"}
		if body.Target == "" || len(body.Target) > 128 || !core.ValidReactionEmoji(reaction.Emoji) {
			http.Error(w, "invalid reaction", 400)
			return
		}
		text := fmt.Sprintf(`<reaction emoji="%s" target="%s" />`, html.EscapeString(reaction.Emoji), html.EscapeString(body.Target))
		var session *ManagedSession
		action, id, _, err := mgr.sendValidated(r.PathValue("id"), text, nil, "", "", reaction.Custom(), false, func(s *ManagedSession) error {
			if reactionTarget(s, body.Target) == "" {
				return ErrNotFound
			}
			session = s
			return nil
		})
		switch {
		case errors.Is(err, ErrNotFound):
			http.Error(w, "message not found", http.StatusNotFound)
		case errors.Is(err, bus.ErrSteerQueueFull):
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		default:
			if action == "steer" {
				session.runtime.Bus.Publish(queuedReaction{Reaction: reaction, SteerID: id})
			}
			writeJSON(w, http.StatusAccepted, reaction)
		}
	}
}

type deliveredReaction struct {
	core.Reaction
	MsgID string `json:"msg_id"`
}

type queuedReaction struct {
	core.Reaction
	SteerID string `json:"steer_id"`
}

func transcriptReactions(messages []core.AgentMessage) []core.Reaction {
	var out []core.Reaction
	for _, msg := range messages {
		if r := core.ReactionFromCustom(msg.Custom); r != nil && !msg.IsError {
			out = append(out, *r)
		}
	}
	return out
}
