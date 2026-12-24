package serve

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/e-aleixandre/moa/pkg/askuser"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/owner"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

var requestCallDescription = "Call the user by voice.\n\n" + owner.CallCriterion + "\n\n" +
	"Rings once. If answered, end your turn (agreements arrive as minutes/tasks). " +
	"If no call happens (unanswered, off/paused/outside hours, or failed), written_fallback is asked in writing and you get the answer. Do not re-call about the same issue."

// requestCallAsyncNote is what a session whose questions are asynchronous is
// told the fallback does.
const requestCallAsyncNote = " (if the question is asynchronous, as an acknowledgement now and the answer later)"

// newRequestCallTool is the owner's request_call. bridge is the owner
// session's ask_user bridge: the written fallback is an ordinary question. In
// a session that asks asynchronously the fallback is a durable question and the
// call returns an acknowledgement at once.
func (m *Manager) newRequestCallTool(sessionID string, bridge *askuser.Bridge, asyncQuestions bool) core.Tool {
	description := requestCallDescription
	if asyncQuestions {
		description = strings.Replace(description, "and you get the answer.", "and you get the answer"+requestCallAsyncNote+".", 1)
	}
	return core.Tool{
		Name:        "request_call",
		Description: description,
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"reason": {"type": "string", "description": "One-line reason shown before answering (e.g. \"OK to deploy 0.47; cuts 6 sessions\")"},
				"urgency": {"type": "string", "enum": ["normal", "urgent"], "description": "urgent only for broken prod or a real time window"},
				"brief": {
					"type": "object",
					"description": "Optional: what the voice needs to talk with the user from the first second (no preparation wait). Plain text, the user's language.",
					"properties": {
						"about": {"type": "string", "description": "What we are talking about"},
						"facts": {"type": "string", "description": "Facts and proposals from the material just seen"},
						"decided": {"type": "string", "description": "Decisions already closed"},
						"open": {"type": "string", "description": "What is still to decide"}
					}
				},
				"written_fallback": {
					"type": "object",
					"description": "Question asked in writing if no call happens",
					"properties": {
						"question": {"type": "string"},
						"options": {"type": "array", "items": {"type": "string"}},
						"requires_tap": {"type": "boolean", "description": "true for deploy/release/merge/permission approvals (user tap/typed reply only, same as ask_user)"}
					},
					"required": ["question"]
				}
			},
			"required": ["reason", "written_fallback"]
		}`),
		Effect: core.EffectInteractive,
		Execute: func(ctx context.Context, params map[string]any, _ func(core.Result)) (core.Result, error) {
			reason, _ := params["reason"].(string)
			reason = strings.Join(strings.Fields(reason), " ") // one line, as announced
			if reason == "" || len(reason) > 1000 || !utf8.ValidString(reason) {
				return core.ErrorResult("reason is required (one line, at most 1000 bytes)"), nil
			}
			urgency, _ := params["urgency"].(string)
			if urgency != "urgent" {
				urgency = "normal"
			}
			fb, _ := params["written_fallback"].(map[string]any)
			if fb == nil {
				return core.ErrorResult("written_fallback is required"), nil
			}
			question, err := askuser.ParseQuestion(fb)
			if err != nil {
				return core.ErrorResult("written_fallback: " + err.Error()), nil
			}
			// An approval asked in writing keeps its tap requirement whatever
			// path led to writing; accepted at either level, never dropped.
			fbTap, _ := fb["requires_tap"].(bool)
			topTap, _ := params["requires_tap"].(bool)
			requiresTap := fbTap || topTap
			own, err := m.callingOwner(sessionID)
			if err != nil {
				return core.ErrorResult(err.Error()), nil
			}
			req, state, w := m.callRequests().place(ctx, callPlacement{
				SessionID: sessionID, Owner: own, Reason: reason, Urgency: urgency, Question: question.Text,
				Brief: requestCallBrief(params["brief"]),
			})
			id := ""
			if req != nil {
				id = req.ID
				if state == crCancelled {
					return core.ErrorResult("Call request withdrawn: this run was stopped."), nil
				}
				if state == crAnswered {
					res := core.TextResult("The user answered: they are on a voice call with you now, through the call relay. End your turn. What you agree arrives as call minutes and relayed tasks.")
					res.Custom = map[string]any{"call_request": map[string]any{"id": id, "outcome": crAnswered, "reason": reason}}
					return res, nil
				}
			}
			why := w
			missed := req != nil && why == whyMissed
			if sess, ok := m.Get(sessionID); ok && sess.askAsync && m.questions != nil {
				ackFor := func(qid string) tasks.QuestionAck {
					// Called before the question is announced, so its push
					// finds the missed call bound to this very question.
					if missed {
						sess.missedCallFrom.Store(&missedCall{askID: qid, from: req.OwnerName})
					}
					ack := openAck(qid)
					ack.Text = "No call: " + whyText[why] + ". Your written_fallback was asked in writing instead; " + ack.Text
					ack.Custom["call_request"] = map[string]any{"id": id, "outcome": crWritten, "why": why, "reason": reason, "question_id": qid}
					return ack
				}
				return m.questions.postQuestions(ctx, sess, questionPost{
					questions: []askuser.Question{question}, requiresTap: requiresTap, tool: tasks.OriginRequestCall,
					maxOpen: maxOwnerQuestions, ack: ackFor,
				}), nil
			}
			if bridge == nil {
				return core.ErrorResult("No call (" + whyText[why] + ") and this session cannot ask in writing."), nil
			}
			if missed {
				if sess, ok := m.Get(sessionID); ok {
					sess.missedCallFrom.Store(&missedCall{from: req.OwnerName})
					defer sess.missedCallFrom.Store(nil)
				}
			}
			res := askuser.Ask(ctx, bridge, []askuser.Question{question}, requiresTap)
			var b strings.Builder
			b.WriteString("No call: " + whyText[why] + ". Your written_fallback was asked in writing instead.")
			if !res.IsError {
				b.WriteString(" The user's answer:")
			}
			b.WriteString("\n")
			for _, c := range res.Content {
				b.WriteString(c.Text)
			}
			out := core.TextResult(b.String())
			out.IsError = res.IsError
			out.Custom = map[string]any{"call_request": map[string]any{"id": id, "outcome": crWritten, "why": why, "reason": reason}}
			for k, v := range res.Custom {
				out.Custom[k] = v
			}
			return out, nil
		},
	}
}

// requestCallBrief renders request_call's structured brief as the four
// blocks a prepared brief has; anything else is no brief.
func requestCallBrief(raw any) string {
	in, _ := raw.(map[string]any)
	var b strings.Builder
	for _, block := range []struct{ key, title string }{
		{"about", "What we are talking about"}, {"facts", "Facts and proposals from the material just seen"},
		{"decided", "Decisions already closed"}, {"open", "What is still to decide"},
	} {
		if text, _ := in[block.key].(string); strings.TrimSpace(text) != "" {
			b.WriteString(block.title + ":\n" + strings.TrimSpace(text) + "\n\n")
		}
	}
	return voiceHead(strings.TrimSpace(b.String()), voiceBriefChars, "")
}

// handleCallRequests is GET /api/voice/requests.
func handleCallRequests(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"requests": m.callRequests().snapshot()})
	}
}

// handleCallRequestWrite is POST /api/voice/requests/{id}/write: Write it
// instead on a ringing request, Cancel on a held one.
func handleCallRequestWrite(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := m.callRequests().resolve(r.PathValue("id"), []string{crRinging, crHeld, crAccepted}, crWritten, whyDeclined); !ok {
			voiceError(w, http.StatusConflict, map[string]any{"error": "request_not_live"})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// handleCallRequestAccept is POST /api/voice/requests/{id}/accept: Call on a
// held request, before the current call is hung up.
func handleCallRequestAccept(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !m.callRequests().accept(r.PathValue("id")) {
			voiceError(w, http.StatusConflict, map[string]any{"error": "request_not_held"})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// handleCallRequestsWS is GET /api/voice/requests/ws: the live requests, sent
// whole on every change, so every open client can ring.
func handleCallRequestsWS(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, wsAcceptOptions())
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "") //nolint:errcheck
		lease, err := deviceLeaseForWebSocket(r, func(string) { _ = conn.CloseNow() })
		if err != nil {
			_ = conn.CloseNow()
			return
		}
		var leaseDone <-chan struct{}
		if lease != nil {
			defer lease.release()
			leaseDone = lease.Done()
		}
		reg := m.callRequests()
		// The client reports on this socket whether its document is visible
		// (same frame and 45 s expiry as conversation presence). Reading is also
		// what answers the keepalive pings, as CloseRead did.
		viewer := reg.clients.join()
		defer reg.clients.leave(viewer)
		ctx, stopReading := context.WithCancel(r.Context())
		defer stopReading()
		conn.SetReadLimit(presenceMaxMessage)
		go func() {
			defer stopReading()
			for {
				kind, data, err := conn.Read(ctx)
				if err != nil {
					return
				}
				if kind == websocket.MessageText {
					viewer.apply(data)
				}
			}
		}()
		changes, cancel := reg.subscribe()
		defer cancel()
		send := func() bool {
			return wsWriteJSON(ctx, conn, map[string]any{"type": "call_requests", "requests": reg.snapshot()}) == nil
		}
		if !send() {
			return
		}
		ping := time.NewTicker(30 * time.Second)
		defer ping.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-leaseDone:
				return
			case <-changes:
				if !send() {
					return
				}
			case <-ping.C:
				pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
				err := conn.Ping(pctx)
				pcancel()
				if err != nil {
					return
				}
			}
		}
	}
}
