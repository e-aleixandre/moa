package serve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
)

const (
	// maxVoiceAudioBytes matches POST /api/transcribe.
	maxVoiceAudioBytes = 25 << 20
	// maxVoiceSendBody leaves room for the same inline attachments /send takes.
	maxVoiceSendBody = maxVoiceAudioBytes + maxSendBodySize
	// voiceSendTimeout bounds transcription plus delivery once the upload is
	// in. The plan transcriber's own budget caps at 60 s and the API key
	// fallback runs after it, so this leaves room for both.
	voiceSendTimeout = 3 * time.Minute
	// voiceSendOutcomeTTL is how long a finished voice send answers a retry of
	// the same msg_id with its recorded outcome instead of sending it again.
	voiceSendOutcomeTTL = 10 * time.Minute
)

// voiceSendOutcome is the reply to one voice send. done closes once status and
// body are final; a retry with the same key waits on it.
type voiceSendOutcome struct {
	done     chan struct{}
	status   int
	body     []byte
	finished time.Time
}

// voiceSendLedger makes POST voice-send idempotent per (session, msg_id). A
// phone that locks mid-request loses the response and retries the same audio
// when it wakes; that retry must get the first attempt's outcome, never a
// second copy of the message.
type voiceSendLedger struct {
	mu       sync.Mutex
	outcomes map[string]*voiceSendOutcome
	now      func() time.Time
}

func newVoiceSendLedger() *voiceSendLedger {
	return &voiceSendLedger{outcomes: map[string]*voiceSendOutcome{}, now: time.Now}
}

// claim returns the outcome for key and whether the caller owns producing it.
func (l *voiceSendLedger) claim(key string) (*voiceSendOutcome, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for k, o := range l.outcomes {
		if !o.finished.IsZero() && now.Sub(o.finished) > voiceSendOutcomeTTL {
			delete(l.outcomes, k)
		}
	}
	if o, ok := l.outcomes[key]; ok {
		return o, false
	}
	o := &voiceSendOutcome{done: make(chan struct{})}
	l.outcomes[key] = o
	return o, true
}

func (l *voiceSendLedger) finish(o *voiceSendOutcome, status int, body []byte) {
	l.mu.Lock()
	o.status, o.body, o.finished = status, body, l.now()
	l.mu.Unlock()
	close(o.done)
}

// forget drops an outcome a retry may legitimately redo: the request never
// got far enough to transcribe or send anything.
func (l *voiceSendLedger) forget(key string, o *voiceSendOutcome) {
	l.mu.Lock()
	if l.outcomes[key] == o {
		delete(l.outcomes, key)
	}
	l.mu.Unlock()
	close(o.done)
}

type voiceSendResponse struct {
	Action      string          `json:"action"`
	SteerID     string          `json:"steer_id,omitempty"`
	MsgID       string          `json:"msg_id,omitempty"`
	Text        string          `json:"text"`
	Attachments []AttachmentDTO `json:"attachments"`
}

// joinVoiceText puts the transcript between what the composer held before and
// after the caret, with a space where the two would otherwise touch.
func joinVoiceText(before, transcript, after string) string {
	var b strings.Builder
	b.WriteString(before)
	if before != "" && !endsInSpace(before) {
		b.WriteByte(' ')
	}
	b.WriteString(transcript)
	if after != "" && !startsWithSpace(after) {
		b.WriteByte(' ')
	}
	b.WriteString(after)
	return b.String()
}

func endsInSpace(s string) bool {
	r, _ := utf8.DecodeLastRuneInString(s)
	return unicode.IsSpace(r)
}

func startsWithSpace(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return unicode.IsSpace(r)
}

// handleVoiceSend is dictation's "send now": one request carries the audio and
// the rest of the composer, and the server transcribes it and sends the
// message exactly like POST /send would (direct run or queued steer).
//
// Multipart fields:
//
//	audio             the recording (required, <= 25 MB)
//	before, after     composer text around the caret, quotes, preview
//	                  reference and @mention block already serialized
//	msg_id, steer_id  client-minted identities, as in /send; msg_id also keys
//	                  retries of the same recording
//	session_mentions  JSON array, as in /send
//	attachments       JSON array of {name, mime, data}, as in /send
//	cold_return_visible   "true" only if the offer was visible at send time
//	redirect          "true" to redirect a busy run, as in /send
//
// Once the body has been read the work no longer depends on the connection: a
// phone that locks right after uploading cuts the TCP connection, and the
// message must reach the model anyway.
func handleVoiceSend(mgr *Manager) http.HandlerFunc {
	const maxConcurrent = 4
	sem := make(chan struct{}, maxConcurrent)
	ledger := newVoiceSendLedger()
	return func(w http.ResponseWriter, r *http.Request) {
		if mgr.transcriber == nil {
			http.Error(w, "transcription not available (no OpenAI API key configured)", http.StatusServiceUnavailable)
			return
		}
		sessionID := r.PathValue("id")
		if _, ok := mgr.Get(sessionID); !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		default:
			http.Error(w, "too many transcriptions in progress, try again in a moment", http.StatusServiceUnavailable)
			return
		}
		// Same reasoning as /api/transcribe: a voice note over a mobile link can
		// take longer than the global body deadline to arrive.
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(3 * time.Minute))
		r.Body = http.MaxBytesReader(w, r.Body, maxVoiceSendBody)
		if err := r.ParseMultipartForm(maxVoiceSendBody); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				http.Error(w, "voice message too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "invalid multipart form: "+err.Error(), http.StatusBadRequest)
			return
		}
		file, header, err := r.FormFile("audio")
		if err != nil {
			http.Error(w, "missing audio file: "+err.Error(), http.StatusBadRequest)
			return
		}
		if header.Size > maxVoiceAudioBytes {
			file.Close() //nolint:errcheck
			http.Error(w, "recording too large", http.StatusRequestEntityTooLarge)
			return
		}
		// net/http removes multipart temp files when the handler returns, and
		// a retry may be answered from the ledger: keep the audio in memory.
		audio, err := io.ReadAll(file)
		file.Close() //nolint:errcheck
		if err != nil {
			http.Error(w, "reading audio: "+err.Error(), http.StatusBadRequest)
			return
		}
		if len(audio) == 0 {
			http.Error(w, "No audio captured.", http.StatusBadRequest)
			return
		}
		mentions, err := parseSessionMentions(json.RawMessage(r.FormValue("session_mentions")))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var atts []Attachment
		if raw := r.FormValue("attachments"); raw != "" {
			if err := json.Unmarshal([]byte(raw), &atts); err != nil {
				http.Error(w, "attachments must be a JSON array", http.StatusBadRequest)
				return
			}
		}
		before, after := r.FormValue("before"), r.FormValue("after")
		steerID, msgID := r.FormValue("steer_id"), r.FormValue("msg_id")
		redirect := r.FormValue("redirect") == "true"
		offerVisible := r.FormValue("cold_return_visible") == "true"
		var via map[string]any
		if identity, ok := requestAuthIdentity(r); ok && identity.Kind == "mcp" {
			via = remoteMCPCustom(identity.Client)
		}
		filename := header.Filename

		var outcome *voiceSendOutcome
		key := ""
		if msgID != "" {
			key = sessionID + "\x00" + msgID
			var owner bool
			outcome, owner = ledger.claim(key)
			if !owner {
				select {
				case <-outcome.done:
					writeVoiceOutcome(w, outcome.status, outcome.body)
				case <-r.Context().Done():
				}
				return
			}
		}
		reply := func(status int, body []byte) {
			if outcome != nil {
				ledger.finish(outcome, status, body)
			}
			writeVoiceOutcome(w, status, body)
		}

		// Detached from r.Context() on purpose (see the doc comment); the
		// manager's lifetime still ends it on shutdown.
		ctx, cancel := context.WithTimeout(mgr.baseCtx, voiceSendTimeout)
		defer cancel()
		opts := core.TranscribeOptions{
			Language: core.GetSTTLanguage(mgr.moaCfg),
			Model:    core.GetSTTModel(mgr.moaCfg),
			Prompt:   core.BuildSTTPrompt(mgr.moaCfg.STTVocabulary),
		}
		transcript, err := mgr.transcriber.Transcribe(ctx, bytes.NewReader(audio), filename, opts)
		if err != nil {
			slog.Warn("voice send: transcription failed",
				"session", sessionID, "filename", filename, "size", len(audio), "error", err)
			if mgr.baseCtx.Err() != nil && outcome != nil {
				// Shutting down: nothing was sent, a retry after restart may redo it.
				ledger.forget(key, outcome)
				http.Error(w, "server shutting down", http.StatusServiceUnavailable)
				return
			}
			reply(http.StatusBadGateway, []byte("Transcription failed: "+err.Error()))
			return
		}
		transcript = strings.TrimSpace(transcript)
		if transcript == "" {
			reply(http.StatusUnprocessableEntity, []byte("No speech detected. Try again a bit closer to the mic."))
			return
		}

		action, acceptedID, descriptors, err := mgr.sendHumanMessage(sessionID, joinVoiceText(before, transcript, after), atts, steerID, msgID, mentions, redirect, via, offerVisible, false)
		switch {
		case errors.Is(err, ErrNotFound):
			reply(http.StatusNotFound, []byte("not found"))
		case errors.Is(err, ErrBadAttachment):
			reply(http.StatusBadRequest, []byte(err.Error()))
		case errors.Is(err, bus.ErrSteerQueueFull):
			reply(http.StatusServiceUnavailable, []byte(err.Error()))
		case err != nil:
			reply(http.StatusInternalServerError, []byte(err.Error()))
		default:
			resp := voiceSendResponse{Action: action, Text: transcript, Attachments: make([]AttachmentDTO, 0, len(descriptors))}
			if action == "steer" {
				resp.SteerID = acceptedID
			} else {
				resp.MsgID = acceptedID
			}
			for _, d := range descriptors {
				resp.Attachments = append(resp.Attachments, attachmentDTO(sessionID, d))
			}
			body, _ := json.Marshal(resp)
			reply(http.StatusAccepted, body)
		}
	}
}

// writeVoiceOutcome writes a recorded reply. Success bodies are JSON, failures
// plain text like http.Error. A client that hung up makes this a no-op.
func writeVoiceOutcome(w http.ResponseWriter, status int, body []byte) {
	if status == http.StatusAccepted {
		w.Header().Set("Content-Type", "application/json")
	} else {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
