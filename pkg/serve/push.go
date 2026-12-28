package serve

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/push"
	"github.com/e-aleixandre/moa/pkg/session"
)

// minRunForPush (a var so tests need not wait a minute) gates the "finished" notification: a run must take at least this
// long to be worth a buzz. A quick answer shouldn't notify; a long run (where
// you likely stepped away) still does. Blocking events (ask/permission) and
// errors are never gated by duration.
var minRunForPush = 60 * time.Second

// subscribePush feeds a session's bus to the push policy (pkg/push/policy.go,
// where every rule lives). This only says what happened and what is known
// about it: who is looking, whether the run was a report being digested.
//
// Each trigger dedupes to one source: success comes from RunEnded{Err==nil,
// !Cancelled}, failure from StateChanged("error") — never both, and a run the
// user cancelled says nothing.
//
// The unsubscribe funcs are stored on the session and invoked by Delete BEFORE
// the runtime closes, so an event drained during shutdown cannot notify for a
// session that is already gone (the deleted guard is belt-and-suspenders).
func (m *Manager) subscribePush(sess *ManagedSession) {
	if m.pushPolicy == nil {
		return
	}
	pol := m.pushPolicy
	b := sess.runtime.Bus

	// Only the action is the Title and only the session title the Body, never
	// the specifics: notifications land on the device lock screen and in the OS
	// notification history, so — per the push.Notification contract — they must
	// not carry prompts, tool args/commands, paths, diffs, final text or error
	// detail. Open the app to see it.
	//
	// How the turns of a session an owner launched (origin "owner", not the
	// owner's own conversation) end is its owner's to hear, through its
	// reports, unless the user detached it: then nobody else hears it. Origin
	// and Kind are assigned after the session is built, so they are read here,
	// when an event arrives, not at subscription time.
	//
	// What only the user can give pushes for those sessions too: a permission,
	// a password, and a question that is theirs (question_routing.go).
	allowed := func(kind push.Kind) bool {
		if sess.deleted.Load() {
			return false
		}
		switch kind {
		case push.KindSecret, push.KindPermission, push.KindAsk:
			return true
		}
		return sess.Origin != "owner" || sess.Kind == session.KindOwner || sess.ownerDetached.Load()
	}
	signal := func(kind push.Kind) push.Signal {
		return push.Signal{
			Kind:      kind,
			SessionID: sess.ID,
			Title:     sess.title(),
			Watched:   sess.presence.watched(),
			// Checked again when the notification leaves the delivery queue,
			// so a session reattached to its owner meanwhile announces nothing.
			StillPending: func() bool { return allowed(kind) },
		}
	}
	// A question or permission someone was looking at waits out a grace period;
	// it is sent only if that very request is still open, which is also checked
	// before an immediate send (the request may have been answered while this
	// event waited its turn).
	request := func(kind push.Kind, id string) {
		if !allowed(kind) {
			return
		}
		approvals := sess.runtime.Context().Approvals
		s := signal(kind)
		s.RequestID = id
		if kind == push.KindAsk {
			s.Headline = sess.missedCallHeadline(id)
		}
		s.StillPending = func() bool {
			if !allowed(kind) {
				return false
			}
			switch kind {
			case push.KindAsk:
				return approvals.AskPending(id)
			case push.KindSecret:
				broker := sess.runtime.Context().SecretBroker
				return broker != nil && broker.IsPending(id)
			}
			return approvals.PermissionPending(id)
		}
		pol.Handle(s)
	}

	// One subscriber sees the run's events in the order they were published, so
	// what a run was (a digest of a report, when it began) is learnt before it
	// ends. Runs are told apart by generation, not by "the current one": the
	// runtime can publish the next run's start before the previous run's end.
	type runInfo struct {
		start  time.Time
		digest bool
		event  bool // started by an event, as what the user asks about a question is
	}
	runs := map[uint64]*runInfo{}
	// An input that lands in a digest run and did not come from a report (the
	// user's own instruction) makes it a turn somebody asked for.
	landed := func(gen uint64, custom map[string]any) {
		if r := runs[gen]; r != nil && r.digest {
			if o := bus.OriginOfInput(custom); o.Explicit && o.Source != reportSource {
				r.digest = false
			}
		}
	}

	sess.pushUnsubs = append(sess.pushUnsubs,
		func() { pol.CancelSession(sess.ID) },
		b.SubscribeAll(func(event any) {
			switch e := event.(type) {
			case bus.AskUserRequested:
				if e.Async {
					return // it is in the store, and announced from there (question_routing.go)
				}
				if !e.RequiresTap && !allowed(push.KindDone) {
					return // a blocking question its owner may answer
				}
				request(push.KindAsk, e.ID)
			case bus.PermissionRequested:
				request(push.KindPermission, e.ID)
			case bus.SecretRequested:
				request(push.KindSecret, e.Request.ID)
			case bus.AskUserResolved:
				pol.Resolved(push.KindAsk, sess.ID, e.ID)
			case bus.SecretResolved:
				pol.Resolved(push.KindSecret, sess.ID, e.ID)
			case bus.PermissionResolved:
				pol.Resolved(push.KindPermission, sess.ID, e.ID)
			case bus.RunStarted:
				runs[e.RunGen] = &runInfo{start: e.At, digest: e.Origin.Source == reportSource, event: e.Origin.Source == eventOrigin}
			case bus.Steered:
				landed(e.RunGen, e.Custom)
			case bus.UserMessageAppended:
				landed(e.RunGen, e.Custom)
			case bus.RunEnded:
				r := runs[e.RunGen]
				delete(runs, e.RunGen)
				announced := sess.replyAnnounced.Swap(false)
				if e.Err != nil || e.Cancelled || !allowed(push.KindDone) {
					return
				}
				switch {
				case announced && r != nil && r.event:
					// it was to answer the user, and that notification is out
				case r != nil && r.digest:
					s := signal(push.KindDigest)
					s.Project = sess.CWD
					pol.Handle(s)
				case r != nil && !r.start.IsZero() && !e.At.IsZero() && e.At.Sub(r.start) < minRunForPush:
					// quick answer — not worth a buzz
				default:
					pol.Handle(signal(push.KindDone))
				}
			case bus.StateChanged:
				if e.State == string(bus.StateError) && allowed(push.KindFailed) {
					pol.Handle(signal(push.KindFailed))
				}
			}
		}),
	)
}

// missedCallHeadline is the headline of the question that follows a call the
// user missed, "" for any other.
func (s *ManagedSession) missedCallHeadline(askID string) string {
	if mc := s.missedCallFrom.Load(); mc != nil && (mc.askID == "" || mc.askID == askID) {
		return "Missed call from " + mc.from
	}
	return ""
}

// handlePushVAPIDKey returns the server's VAPID public key so the browser can
// subscribe. GET → no X-Moa-Request header required.
func handlePushVAPIDKey(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if mgr.pushDispatcher == nil {
			http.Error(w, "push not available", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"key": mgr.pushDispatcher.VAPIDPublicKey()})
	}
}

// handlePushSubscribe stores a browser's Web Push subscription.
func handlePushSubscribe(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if mgr.pushStore == nil {
			http.Error(w, "push not available", http.StatusServiceUnavailable)
			return
		}
		limitBody(w, r, maxJSONBodySize)
		var sub webpush.Subscription
		if err := json.NewDecoder(r.Body).Decode(&sub); err != nil {
			slog.Warn("push: subscribe decode failed", "error", err)
			http.Error(w, "invalid subscription", http.StatusBadRequest)
			return
		}
		if !strings.HasPrefix(sub.Endpoint, "https://") || sub.Keys.P256dh == "" || sub.Keys.Auth == "" {
			slog.Warn("push: subscribe rejected",
				"endpoint_https", strings.HasPrefix(sub.Endpoint, "https://"),
				"has_p256dh", sub.Keys.P256dh != "", "has_auth", sub.Keys.Auth != "")
			http.Error(w, "invalid subscription", http.StatusBadRequest)
			return
		}
		if err := mgr.pushStore.Add(sub); err != nil {
			http.Error(w, "could not store subscription", http.StatusInternalServerError)
			return
		}
		slog.Info("push: subscription stored", "total", mgr.pushStore.Len())
		w.WriteHeader(http.StatusNoContent)
	}
}

// handlePushUnsubscribe removes a subscription by endpoint.
func handlePushUnsubscribe(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if mgr.pushStore == nil {
			http.Error(w, "push not available", http.StatusServiceUnavailable)
			return
		}
		limitBody(w, r, maxJSONBodySize)
		var body struct {
			Endpoint string `json:"endpoint"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Endpoint == "" {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if err := mgr.pushStore.Remove(body.Endpoint); err != nil {
			http.Error(w, "could not remove subscription", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
