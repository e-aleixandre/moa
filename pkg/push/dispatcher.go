package push

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
)

// Notification is the payload delivered (encrypted) to the service worker, which
// turns it into a system notification. Keep it minimal: it ends up on the lock
// screen, so no prompts, tool args, paths, diffs or final text — just a type and
// the session title. The one exception is ask_reply, which carries the first
// words of an answer because the user asked for it.
type Notification struct {
	Title     string `json:"title"`
	Body      string `json:"body,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Tag       string `json:"tag,omitempty"` // coalesces same-session notifications on the device
	// RequestID names the owner's call request of a call_request push, or the
	// question of an ask_reply, so a tap opens it. Additive: absent on every
	// other kind.
	RequestID string `json:"request_id,omitempty"`
	// Inbox asks the client to open the event inbox (pending events have no
	// session to deep-link). The service worker turns this into /?inbox=1.
	Inbox bool `json:"inbox,omitempty"`
	// Kind and Level come from the policy. Level is how the device should
	// present it: passive means no sound, replacing the previous one of its tag.
	Kind  Kind  `json:"kind,omitempty"`
	Level Level `json:"level,omitempty"`
	// Call makes this an incoming call invitation. It is only ever sent to
	// VoIP destinations, never through the notification policy.
	Call *CallInvite `json:"-"`
	// Sent is called once the transport has taken it. One replaced or dropped
	// before that never calls it.
	Sent func() `json:"-"`
}

// CallInvite names the invitation a VoIP push rings for: its ID is the
// CallKit UUID, and the envelope expires with the invitation.
type CallInvite struct {
	ID      string
	Expires time.Time
}

const (
	// sendTimeout bounds each push HTTP call so a hung endpoint cannot block the
	// bus subscriber goroutine that triggered the notification.
	sendTimeout = 10 * time.Second
	// ttlSeconds asks the push service to hold an undelivered message this long
	// (e.g. phone offline), so a "needs you" event still arrives on reconnect.
	ttlSeconds = 3600
)

// Dispatcher sends Web Push notifications to every stored subscription.
type Dispatcher struct {
	store      *Store
	vapid      VAPID
	subscriber string // VAPID JWT "sub": a mailto: or https URL identifying the server
}

// NewDispatcher builds a dispatcher over the given store and VAPID keys.
func NewDispatcher(store *Store, vapid VAPID, subscriber string) *Dispatcher {
	return &Dispatcher{store: store, vapid: vapid, subscriber: subscriber}
}

// VAPIDPublicKey returns the public key browsers need to subscribe.
func (d *Dispatcher) VAPIDPublicKey() string { return d.vapid.Public }

// Notify fans n out to all subscriptions, pruning any the push service reports
// as gone (404/410). Best-effort: per-subscription failures are logged, not
// returned.
func (d *Dispatcher) Notify(ctx context.Context, n Notification) {
	payload, err := json.Marshal(n)
	if err != nil {
		slog.Warn("push: marshal notification", "error", err)
		return
	}
	// A passive notification is not worth waking a phone in battery saver for.
	urgency := webpush.UrgencyHigh
	if n.Level == LevelPassive {
		urgency = webpush.UrgencyNormal
	}
	for _, sub := range d.store.All() {
		if ctx.Err() != nil {
			return
		}
		d.send(ctx, payload, sub, urgency)
	}
}

func (d *Dispatcher) send(parent context.Context, payload []byte, sub webpush.Subscription, urgency webpush.Urgency) {
	ctx, cancel := context.WithTimeout(parent, sendTimeout)
	defer cancel()

	s := sub // SendNotificationWithContext takes a pointer; avoid aliasing the loop var
	resp, err := webpush.SendNotificationWithContext(ctx, payload, &s, &webpush.Options{
		Subscriber:      d.subscriber,
		VAPIDPublicKey:  d.vapid.Public,
		VAPIDPrivateKey: d.vapid.Private,
		TTL:             ttlSeconds,
		Urgency:         urgency,
	})
	if err != nil {
		slog.Warn("push: send failed", "error", err)
		return
	}
	defer resp.Body.Close() //nolint:errcheck
	// Read (and cap) the body so the push service's error reason is visible in
	// logs; reading also drains it so the connection can be reused.
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))

	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		// Subscription is permanently invalid — drop it.
		if err := d.store.Remove(sub.Endpoint); err != nil {
			slog.Warn("push: prune subscription", "error", err)
		}
	case resp.StatusCode >= 300:
		slog.Warn("push: send rejected", "status", resp.StatusCode, "reason", strings.TrimSpace(string(body)))
	}
}
