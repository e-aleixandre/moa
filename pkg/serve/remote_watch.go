package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Remote MCP watches: "tell me when X happens". A remote agent sleeps between
// turns, so the rule lives in moa and moa wakes the agent with a signed POST
// to a webhook (a Grok routine trigger, or any receiver). Rules belong to the
// client that created them: they fire only while that client is connected and
// remote control is on, and its revocation deletes them and cuts what is
// being sent.

const (
	remoteWatchFile       = "remote_mcp_watches.json"
	remoteMaxWebhooks     = 20
	remoteMaxWatches      = 100
	remoteWatchQueueSize  = 128
	remoteWatchWorkers    = 2
	remoteWatchMaxPerHour = 60
	remoteWatchMaxTTL     = 90 * 24 * time.Hour
	// remoteWatchKeep is how long a rule that can no longer fire (a once rule
	// that fired, or one past its ttl) stays listed with its last result.
	remoteWatchKeep    = 7 * 24 * time.Hour
	remoteWatchMaxNote = 200
)

// The events a rule can watch.
const (
	remoteEventSessionDone       = "session.done"
	remoteEventSessionFailed     = "session.failed"
	remoteEventSessionNeedsInput = "session.needs_input"
	remoteEventForYouWaiting     = "for_you.waiting"
	remoteEventForYouNews        = "for_you.news"
	remoteEventTaskDone          = "task.done"
	remoteEventTaskComment       = "task.comment"
	remoteEventTest              = "test"
)

var remoteWatchEvents = []string{
	remoteEventSessionDone, remoteEventSessionFailed, remoteEventSessionNeedsInput,
	remoteEventForYouWaiting, remoteEventForYouNews, remoteEventTaskDone, remoteEventTaskComment,
}

// Delivery results.
const (
	remoteDeliverySending   = "sending"
	remoteDeliveryDelivered = "delivered"
	remoteDeliveryFailed    = "failed"
	remoteDeliveryDropped   = "dropped"
)

var (
	errRemoteWatchNotFound       = errors.New("not found")
	errRemoteWebhookNotFound     = errors.New("webhook not found")
	errRemoteWebhookOtherWatches = errors.New("the webhook has watches that were not confirmed")
	errRemoteNoWebhook           = errors.New("no webhook to send to: add one first (watch add_webhook, or Settings › Voice & Devices › Alerts to apps) or pass webhook_id")
)

type remoteWebhook struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	URL           string            `json:"url"`
	Secret        string            `json:"secret,omitempty"`
	Signature     string            `json:"signature,omitempty"` // "" is "moa"
	Headers       map[string]string `json:"headers,omitempty"`
	Default       bool              `json:"default,omitempty"`
	CreatedBy     string            `json:"created_by,omitempty"` // client id; empty: the user in Settings
	CreatedByName string            `json:"created_by_name,omitempty"`
	CreatedAt     time.Time         `json:"created_at"`
	LastAt        time.Time         `json:"last_at,omitzero"`
	LastCode      int               `json:"last_code,omitempty"`
	LastError     string            `json:"last_error,omitempty"`
}

type remoteWatch struct {
	ID         string    `json:"id"`
	ClientID   string    `json:"client_id"`
	ClientName string    `json:"client_name"`
	Events     []string  `json:"events"`
	SessionID  string    `json:"session_id,omitempty"`
	OwnerID    string    `json:"owner_id,omitempty"`
	TaskID     int64     `json:"task_id,omitempty"`
	Once       bool      `json:"once,omitempty"`
	WebhookID  string    `json:"webhook_id"`
	Note       string    `json:"note,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at,omitzero"`
	// FiredAt is set when a once rule fires: from then on it never fires.
	FiredAt     time.Time `json:"fired_at,omitzero"`
	Fires       int       `json:"fires,omitempty"`
	LastFiredAt time.Time `json:"last_fired_at,omitzero"`
	LastStatus  string    `json:"last_status,omitempty"`
	LastError   string    `json:"last_error,omitempty"`

	// The hourly cap, in memory only.
	windowStart time.Time
	windowCount int
}

type remoteWatchState struct {
	Webhooks []*remoteWebhook `json:"webhooks"`
	Watches  []*remoteWatch   `json:"watches"`
}

// remoteEvent is one thing that happened, as rules see it and as the webhook
// body carries it: ids and a short hint, never a transcript.
type remoteEvent struct {
	Event     string `json:"event"`
	SessionID string `json:"session_id,omitempty"`
	OwnerID   string `json:"owner_id,omitempty"`
	TaskID    int64  `json:"task_id,omitempty"`
	ItemID    string `json:"item_id,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Title     string `json:"title,omitempty"`
	Summary   string `json:"summary,omitempty"`
	Error     string `json:"error,omitempty"`
	URL       string `json:"url,omitempty"`
	// since is when the thing appeared, when known: a rule never fires for
	// what predates it.
	since time.Time
}

// remoteWebhookPayload is the JSON body POSTed to a webhook.
type remoteWebhookPayload struct {
	ID      string `json:"id"`
	WatchID string `json:"watch_id,omitempty"`
	Note    string `json:"note,omitempty"`
	At      string `json:"at"`
	Test    bool   `json:"test,omitempty"`
	remoteEvent
}

type remoteDelivery struct {
	id        string
	watchID   string
	webhookID string
	clientID  string
	event     string
	target    remoteWebhookTarget
	body      []byte
}

type remoteClientCtx struct {
	ctx    context.Context
	cancel context.CancelFunc
}

// remoteWatches holds the rules and destinations (a 0600 JSON file next to
// the credential store) and sends what fires through a bounded queue, so no
// event source ever waits on the network.
type remoteWatches struct {
	mu    sync.Mutex
	path  string
	state remoteWatchState
	now   func() time.Time
	// live reports whether a client may still act: it exists, is approved
	// and remote control is on. exists is only the first part.
	live   func(clientID string) bool
	exists func(clientID string) bool

	client       *http.Client
	allowPrivate bool // tests only: deliver to an httptest server on loopback

	root    context.Context
	stop    context.CancelFunc
	clients map[string]remoteClientCtx // per-client delivery contexts
	queue   chan remoteDelivery
	nudge   chan struct{}
	wg      sync.WaitGroup
	started bool

	src    *Manager
	bootAt time.Time
	// scan state, touched only by the scanner goroutine.
	seenForYou map[string]bool
	seenNews   map[string]time.Time
	seenTasks  map[int64]remoteTaskSeen
}

type remoteTaskSeen struct {
	status   string
	comments int
}

func openRemoteWatches(path string, live, exists func(string) bool) (*remoteWatches, error) {
	w := &remoteWatches{
		path: path, now: time.Now, live: live, exists: exists, bootAt: time.Now(),
		client:  newRemoteWebhookClient(false, nil),
		clients: map[string]remoteClientCtx{},
		queue:   make(chan remoteDelivery, remoteWatchQueueSize),
		nudge:   make(chan struct{}, 1),
	}
	w.root, w.stop = context.WithCancel(context.Background())
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("read remote MCP watches: %w", err)
	case len(data) > 0:
		if err := json.Unmarshal(data, &w.state); err != nil {
			return nil, fmt.Errorf("parse remote MCP watches: %w", err)
		}
	}
	w.mu.Lock()
	if w.dropGoneClientsLocked() {
		if err := w.saveLocked(); err != nil {
			slog.Warn("remote mcp: dropping the watches of revoked clients was not saved", "error", err)
		}
	}
	w.mu.Unlock()
	return w, nil
}

// start runs the delivery workers and the scanner. Idempotent.
func (w *remoteWatches) start(m *Manager) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.started {
		return
	}
	w.started = true
	w.src = m
	for range remoteWatchWorkers {
		w.wg.Add(1)
		go w.worker()
	}
	if m != nil {
		w.wg.Add(1)
		go w.scanner()
	}
}

// close stops the workers and cuts every delivery in flight.
func (w *remoteWatches) close() {
	w.stop()
	w.wg.Wait()
}

func (w *remoteWatches) saveLocked() error {
	data, err := json.MarshalIndent(w.state, "", "  ")
	if err != nil {
		return err
	}
	return writeRemoteFileAtomic(w.path, data)
}

func (w *remoteWatches) snapshotLocked() remoteWatchState {
	var out remoteWatchState
	data, _ := json.Marshal(w.state)
	_ = json.Unmarshal(data, &out)
	// The hourly windows are memory only; keep them across a rollback.
	for _, r := range out.Watches {
		if cur := w.watchLocked(r.ID); cur != nil {
			r.windowStart, r.windowCount = cur.windowStart, cur.windowCount
		}
	}
	return out
}

// commitLocked saves, or puts the state back as it was: memory never runs
// ahead of the file.
func (w *remoteWatches) commitLocked(before remoteWatchState) error {
	if err := w.saveLocked(); err != nil {
		w.state = before
		return fmt.Errorf("could not save: %w", err)
	}
	return nil
}

func (w *remoteWatches) watchLocked(id string) *remoteWatch {
	for _, r := range w.state.Watches {
		if r.ID == id {
			return r
		}
	}
	return nil
}

func (w *remoteWatches) webhookLocked(id string) *remoteWebhook {
	for _, h := range w.state.Webhooks {
		if h.ID == id {
			return h
		}
	}
	return nil
}

// dropGoneClientsLocked deletes the rules and destinations of clients that no
// longer exist. Reports whether anything changed.
func (w *remoteWatches) dropGoneClientsLocked() bool {
	changed := false
	hooks := w.state.Webhooks[:0]
	for _, h := range w.state.Webhooks {
		if h.CreatedBy != "" && !w.exists(h.CreatedBy) {
			changed = true
			continue
		}
		hooks = append(hooks, h)
	}
	w.state.Webhooks = hooks
	watches := w.state.Watches[:0]
	for _, r := range w.state.Watches {
		if !w.exists(r.ClientID) || w.webhookLocked(r.WebhookID) == nil {
			changed = true
			continue
		}
		watches = append(watches, r)
	}
	w.state.Watches = watches
	w.ensureDefaultLocked()
	return changed
}

// ensureDefaultLocked keeps exactly one default destination while any exist.
func (w *remoteWatches) ensureDefaultLocked() {
	found := false
	for _, h := range w.state.Webhooks {
		if h.Default && !found {
			found = true
			continue
		}
		h.Default = false
	}
	if !found && len(w.state.Webhooks) > 0 {
		w.state.Webhooks[0].Default = true
	}
}

// pruneLocked drops rules that cannot fire any more once they have been
// listed for remoteWatchKeep.
func (w *remoteWatches) pruneLocked() bool {
	now := w.now()
	kept := w.state.Watches[:0]
	changed := false
	for _, r := range w.state.Watches {
		end := r.FiredAt
		if end.IsZero() && !r.ExpiresAt.IsZero() && now.After(r.ExpiresAt) {
			end = r.ExpiresAt
		}
		if !end.IsZero() && now.Sub(end) > remoteWatchKeep {
			changed = true
			continue
		}
		kept = append(kept, r)
	}
	w.state.Watches = kept
	return changed
}

// cut runs after a revocation, a token revocation or remote control turned
// off (clientID "" = every client). It cancels the deliveries of every
// client that may no longer act, and deletes the rules and destinations of
// clients that are gone.
func (w *remoteWatches) cut(clientID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for id, c := range w.clients {
		if (clientID == "" || id == clientID) && !w.live(id) {
			c.cancel()
			delete(w.clients, id)
		}
	}
	if w.dropGoneClientsLocked() {
		if err := w.saveLocked(); err != nil {
			// The rules stay on disk, but they fire only for a live client.
			slog.Warn("remote mcp: deleting a revoked client's watches was not saved", "error", err)
		}
	}
}

// deliveryCtx is the context a client's deliveries run under; cut cancels it.
func (w *remoteWatches) deliveryCtx(clientID string) context.Context {
	w.mu.Lock()
	defer w.mu.Unlock()
	c, ok := w.clients[clientID]
	if !ok {
		ctx, cancel := context.WithCancel(w.root)
		c = remoteClientCtx{ctx: ctx, cancel: cancel}
		w.clients[clientID] = c
	}
	return c.ctx
}

func (r *remoteWatch) watches(event string) bool {
	for _, e := range r.Events {
		if e == event {
			return true
		}
	}
	return false
}

// active: the rule may still fire (its client aside).
func (r *remoteWatch) active(now time.Time) bool {
	return r.FiredAt.IsZero() && (r.ExpiresAt.IsZero() || now.Before(r.ExpiresAt))
}

func (r *remoteWatch) matches(ev remoteEvent, now time.Time) bool {
	if !r.active(now) || !r.watches(ev.Event) {
		return false
	}
	if r.SessionID != "" && r.SessionID != ev.SessionID {
		return false
	}
	if r.OwnerID != "" && r.OwnerID != ev.OwnerID {
		return false
	}
	if r.TaskID != 0 && r.TaskID != ev.TaskID {
		return false
	}
	return ev.since.IsZero() || !ev.since.Before(r.CreatedAt)
}

// wants reports whether any active rule of a live client watches event; the
// scanner and the session observers skip work nobody asked for.
func (w *remoteWatches) wants(event string) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	for _, r := range w.state.Watches {
		if r.active(now) && r.watches(event) && w.live(r.ClientID) {
			return true
		}
	}
	return false
}

func remotePayload(deliveryID string, r *remoteWatch, ev remoteEvent, at time.Time, test bool) []byte {
	p := remoteWebhookPayload{ID: deliveryID, At: at.UTC().Format(time.RFC3339), Test: test, remoteEvent: ev}
	if r != nil {
		p.WatchID, p.Note = r.ID, r.Note
	}
	p.Title = truncateSummary(p.Title)
	p.Summary = truncateSummary(p.Summary)
	p.Error = truncateSummary(p.Error)
	body, _ := json.Marshal(p)
	return body
}

// publish matches an event against the rules and queues what fires. It is
// called from the event sources' own goroutines and never waits on the
// network. A once rule is marked fired on disk before anything is sent: if
// that cannot be saved, nothing is sent, so it never fires twice.
func (w *remoteWatches) publish(ev remoteEvent) {
	if w == nil {
		return
	}
	w.mu.Lock()
	now := w.now()
	var out []remoteDelivery
	var once []*remoteWatch
	for _, r := range w.state.Watches {
		if !r.matches(ev, now) || !w.live(r.ClientID) {
			continue
		}
		hook := w.webhookLocked(r.WebhookID)
		if hook == nil {
			continue
		}
		if now.Sub(r.windowStart) >= time.Hour {
			r.windowStart, r.windowCount = now, 0
		}
		if r.windowCount >= remoteWatchMaxPerHour {
			r.LastStatus = remoteDeliveryDropped
			r.LastError = fmt.Sprintf("not sent: more than %d alerts in an hour", remoteWatchMaxPerHour)
			continue
		}
		r.windowCount++
		if r.Once {
			r.FiredAt = now
			once = append(once, r)
		}
		r.Fires++
		r.LastFiredAt, r.LastStatus, r.LastError = now, remoteDeliverySending, ""
		id := newRemoteID("evt_")
		out = append(out, remoteDelivery{
			id: id, watchID: r.ID, webhookID: hook.ID, clientID: r.ClientID, event: ev.Event,
			target: hook.target(), body: remotePayload(id, r, ev, now, false),
		})
	}
	if len(once) > 0 {
		if err := w.saveLocked(); err != nil {
			slog.Warn("remote mcp: a once watch could not be saved as fired, so it was not sent", "error", err)
			for _, r := range once {
				r.FiredAt = time.Time{}
				r.Fires--
				r.LastStatus, r.LastError = remoteDeliveryFailed, "not sent: moa could not save that it fired"
			}
			kept := out[:0]
			for _, d := range out {
				if r := w.watchLocked(d.watchID); r == nil || !r.Once {
					kept = append(kept, d)
				}
			}
			out = kept
		}
	}
	w.mu.Unlock()
	for _, d := range out {
		w.enqueue(d)
	}
}

func (h *remoteWebhook) target() remoteWebhookTarget {
	headers := make(map[string]string, len(h.Headers))
	for k, v := range h.Headers {
		headers[k] = v
	}
	return remoteWebhookTarget{URL: h.URL, Secret: h.Secret, Signature: h.Signature, Headers: headers}
}

func (w *remoteWatches) enqueue(d remoteDelivery) {
	select {
	case w.queue <- d:
	default:
		w.finish(d, 0, errors.New("not sent: too many alerts waiting"), remoteDeliveryDropped)
	}
}

func (w *remoteWatches) worker() {
	defer w.wg.Done()
	for {
		select {
		case <-w.root.Done():
			return
		case d := <-w.queue:
			ctx := w.deliveryCtx(d.clientID)
			// Taken before the check: a cut after it cancels this context.
			if !w.live(d.clientID) {
				w.finish(d, 0, errRemoteDeliveryCancelled, "")
				continue
			}
			code, err := postRemoteWebhook(ctx, w.client, d.target, d.event, d.id, d.body, func() bool { return w.live(d.clientID) })
			w.finish(d, code, err, "")
		}
	}
}

// finish records a delivery's result on its rule and destination.
func (w *remoteWatches) finish(d remoteDelivery, code int, err error, status string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	if status == "" {
		status = remoteDeliveryDelivered
		if err != nil {
			status = remoteDeliveryFailed
		}
	}
	errText := ""
	if err != nil {
		errText = truncateRunes(err.Error(), remoteAuditMaxError)
	}
	if r := w.watchLocked(d.watchID); r != nil {
		r.LastStatus, r.LastError = status, errText
	}
	if h := w.webhookLocked(d.webhookID); h != nil {
		h.LastAt, h.LastCode, h.LastError = now, code, errText
	}
	if err := w.saveLocked(); err != nil {
		slog.Warn("remote mcp: saving a delivery result failed", "error", err)
	}
}

// ── Administration (Settings and the watch tool) ──────────────────────────

type remoteWebhookInput struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Secret string `json:"secret"`
	// Signature: moa (default), github, standard or bearer.
	Signature string            `json:"signature"`
	Headers   map[string]string `json:"headers"`
	Default   bool              `json:"default"`
}

func (w *remoteWatches) addWebhook(in remoteWebhookInput, by remoteIdentity) (remoteWebhookView, error) {
	in.URL = strings.TrimSpace(in.URL)
	if err := validateRemoteWebhookURL(in.URL, w.allowPrivate); err != nil {
		return remoteWebhookView{}, err
	}
	if len(in.Secret) > remoteWebhookMaxSecret {
		return remoteWebhookView{}, fmt.Errorf("secret is longer than %d characters", remoteWebhookMaxSecret)
	}
	headers, err := cleanRemoteHeaders(in.Headers)
	if err != nil {
		return remoteWebhookView{}, err
	}
	signature, err := normalizeRemoteSignature(in.Signature)
	if err != nil {
		return remoteWebhookView{}, err
	}
	if err := validateRemoteWebhookAuth(signature, in.Secret, headers); err != nil {
		return remoteWebhookView{}, err
	}
	name := cleanRemoteName(in.Name)
	if name == "" {
		name = redirectHost(in.URL)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.state.Webhooks) >= remoteMaxWebhooks {
		return remoteWebhookView{}, fmt.Errorf("at most %d webhooks; delete one first", remoteMaxWebhooks)
	}
	before := w.snapshotLocked()
	h := &remoteWebhook{
		ID: newRemoteID("wh_"), Name: name, URL: in.URL, Secret: in.Secret, Signature: signature, Headers: headers,
		CreatedBy: by.ClientID, CreatedByName: by.Name, CreatedAt: w.now().UTC(),
	}
	if in.Default {
		for _, other := range w.state.Webhooks {
			other.Default = false
		}
		h.Default = true
	}
	w.state.Webhooks = append(w.state.Webhooks, h)
	w.ensureDefaultLocked()
	if err := w.commitLocked(before); err != nil {
		return remoteWebhookView{}, err
	}
	return w.webhookViewLocked(h), nil
}

// deleteWebhook removes a destination and the rules that send to it. With
// confirmed set, only those rules may go with it: one the user has not seen
// refuses the whole deletion.
func (w *remoteWatches) deleteWebhook(id string, confirmed *[]string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.webhookLocked(id) == nil {
		return errRemoteWebhookNotFound
	}
	if confirmed != nil {
		for _, r := range w.state.Watches {
			if r.WebhookID == id && !slices.Contains(*confirmed, r.ID) {
				return errRemoteWebhookOtherWatches
			}
		}
	}
	before := w.snapshotLocked()
	hooks := w.state.Webhooks[:0]
	for _, h := range w.state.Webhooks {
		if h.ID != id {
			hooks = append(hooks, h)
		}
	}
	w.state.Webhooks = hooks
	watches := w.state.Watches[:0]
	for _, r := range w.state.Watches {
		if r.WebhookID != id {
			watches = append(watches, r)
		}
	}
	w.state.Watches = watches
	w.ensureDefaultLocked()
	return w.commitLocked(before)
}

type remoteWatchInput struct {
	Events    []string
	SessionID string
	OwnerID   string
	TaskID    int64
	Once      bool
	TTL       time.Duration
	WebhookID string
	Note      string
}

func validRemoteEvent(e string) bool {
	for _, known := range remoteWatchEvents {
		if e == known {
			return true
		}
	}
	return false
}

func (w *remoteWatches) createWatch(in remoteWatchInput, id remoteIdentity) (remoteWatchView, error) {
	if len(in.Events) == 0 {
		return remoteWatchView{}, fmt.Errorf("events is required: one or more of %s", strings.Join(remoteWatchEvents, ", "))
	}
	seen := map[string]bool{}
	var events []string
	taskOnly, sessionOK := true, true
	for _, e := range in.Events {
		e = strings.TrimSpace(e)
		if !validRemoteEvent(e) {
			return remoteWatchView{}, fmt.Errorf("unknown event %q: use %s", e, strings.Join(remoteWatchEvents, ", "))
		}
		if !seen[e] {
			seen[e] = true
			events = append(events, e)
		}
		isTask := strings.HasPrefix(e, "task.")
		taskOnly = taskOnly && isTask
		sessionOK = sessionOK && !isTask
	}
	if in.TaskID != 0 && !taskOnly {
		return remoteWatchView{}, errors.New("task_id narrows task events only")
	}
	if (in.SessionID != "" || in.OwnerID != "") && !sessionOK {
		return remoteWatchView{}, errors.New("session_id and owner_id narrow session and for_you events only")
	}
	if in.TTL < 0 || in.TTL > remoteWatchMaxTTL {
		return remoteWatchView{}, fmt.Errorf("ttl must be between 1m and %s", remoteWatchMaxTTL)
	}
	note := truncateRunes(cleanRemoteName(in.Note), remoteWatchMaxNote)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pruneLocked()
	if len(w.state.Watches) >= remoteMaxWatches {
		return remoteWatchView{}, fmt.Errorf("at most %d watches; delete some first", remoteMaxWatches)
	}
	hookID := in.WebhookID
	if hookID == "" {
		for _, h := range w.state.Webhooks {
			if h.Default {
				hookID = h.ID
			}
		}
		if hookID == "" {
			return remoteWatchView{}, errRemoteNoWebhook
		}
	} else if w.webhookLocked(hookID) == nil {
		return remoteWatchView{}, errRemoteWebhookNotFound
	}
	before := w.snapshotLocked()
	now := w.now().UTC()
	r := &remoteWatch{
		ID: newRemoteID("w_"), ClientID: id.ClientID, ClientName: id.Name, Events: events,
		SessionID: in.SessionID, OwnerID: in.OwnerID, TaskID: in.TaskID, Once: in.Once,
		WebhookID: hookID, Note: note, CreatedAt: now,
	}
	if in.TTL > 0 {
		r.ExpiresAt = now.Add(in.TTL)
	}
	w.state.Watches = append(w.state.Watches, r)
	if err := w.commitLocked(before); err != nil {
		return remoteWatchView{}, err
	}
	w.wake()
	return w.watchViewLocked(r), nil
}

func (w *remoteWatches) deleteWatch(id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.watchLocked(id) == nil {
		return errRemoteWatchNotFound
	}
	before := w.snapshotLocked()
	kept := w.state.Watches[:0]
	for _, r := range w.state.Watches {
		if r.ID != id {
			kept = append(kept, r)
		}
	}
	w.state.Watches = kept
	return w.commitLocked(before)
}

// test sends one test event, now, to a destination (or a rule's), and says
// what the receiver answered. It is not queued: the caller waits for it.
func (w *remoteWatches) test(ctx context.Context, watchID, webhookID, clientID string) (remoteTestResult, error) {
	w.mu.Lock()
	var r *remoteWatch
	if watchID != "" {
		if r = w.watchLocked(watchID); r == nil {
			w.mu.Unlock()
			return remoteTestResult{}, errRemoteWatchNotFound
		}
		webhookID = r.WebhookID
	}
	h := w.webhookLocked(webhookID)
	if h == nil {
		w.mu.Unlock()
		return remoteTestResult{}, errRemoteWebhookNotFound
	}
	id := newRemoteID("evt_")
	ev := remoteEvent{Event: remoteEventTest, Title: "Test from moa", Summary: "If you see this, moa can reach this webhook."}
	if r != nil {
		ev.Summary = "If you see this, this watch can reach its webhook."
	}
	d := remoteDelivery{
		id: id, webhookID: h.ID, event: remoteEventTest, clientID: clientID,
		target: h.target(), body: remotePayload(id, r, ev, w.now(), true),
	}
	if r != nil {
		d.watchID = r.ID
	}
	w.mu.Unlock()
	live := func() bool { return true }
	if clientID != "" {
		dctx := w.deliveryCtx(clientID)
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(dctx, cancel)()
		live = func() bool { return w.live(clientID) }
	}
	// One attempt: the caller is waiting.
	code, _, err := deliverRemoteWebhookOnce(ctx, w.client, d.target, d.event, d.id, d.body)
	if err == nil && !live() {
		err = errRemoteDeliveryCancelled
	}
	w.mu.Lock()
	if h := w.webhookLocked(d.webhookID); h != nil {
		h.LastAt, h.LastCode, h.LastError = w.now(), code, ""
		if err != nil {
			h.LastError = truncateRunes(err.Error(), remoteAuditMaxError)
		}
		if serr := w.saveLocked(); serr != nil {
			slog.Warn("remote mcp: saving a test result failed", "error", serr)
		}
	}
	w.mu.Unlock()
	res := remoteTestResult{OK: err == nil, Status: code}
	if err != nil {
		res.Error = err.Error()
	}
	return res, nil
}

type remoteTestResult struct {
	OK     bool   `json:"ok"`
	Status int    `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
}

// ── Views: what Settings and the watch tool show. Never a secret: no
// secret, no header value, and the URL only as its host, since a path or a
// query can hold a token. ──────────────────────────────────────────────────

type remoteWebhookView struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Host        string     `json:"host"`
	Signed      bool       `json:"signed"`
	Signature   string     `json:"signature"`
	HeaderNames []string   `json:"header_names"`
	Default     bool       `json:"default"`
	CreatedBy   string     `json:"created_by"`
	CreatedAt   time.Time  `json:"created_at"`
	Watches     int        `json:"watches"`
	LastAt      *time.Time `json:"last_at"`
	LastCode    int        `json:"last_code,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
}

type remoteWatchView struct {
	ID          string     `json:"id"`
	Client      string     `json:"client"`
	ClientID    string     `json:"client_id"`
	Events      []string   `json:"events"`
	SessionID   string     `json:"session_id,omitempty"`
	OwnerID     string     `json:"owner_id,omitempty"`
	TaskID      int64      `json:"task_id,omitempty"`
	Once        bool       `json:"once"`
	WebhookID   string     `json:"webhook_id"`
	Webhook     string     `json:"webhook"`
	Note        string     `json:"note,omitempty"`
	State       string     `json:"state"` // active | fired | expired | paused
	CreatedAt   time.Time  `json:"created_at"`
	ExpiresAt   *time.Time `json:"expires_at"`
	Fires       int        `json:"fires"`
	LastFiredAt *time.Time `json:"last_fired_at"`
	LastStatus  string     `json:"last_status,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
}

func optTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func (w *remoteWatches) webhookViewLocked(h *remoteWebhook) remoteWebhookView {
	mode, _ := normalizeRemoteSignature(h.Signature)
	v := remoteWebhookView{
		ID: h.ID, Name: h.Name, Signed: h.Secret != "", Signature: mode, HeaderNames: []string{}, Default: h.Default,
		CreatedAt: h.CreatedAt, LastAt: optTime(h.LastAt), LastCode: h.LastCode, LastError: h.LastError,
		CreatedBy: "You",
	}
	if u, err := urlHost(h.URL); err == nil {
		v.Host = u
	}
	for k := range h.Headers {
		v.HeaderNames = append(v.HeaderNames, k)
	}
	sort.Strings(v.HeaderNames)
	for _, r := range w.state.Watches {
		if r.WebhookID == h.ID {
			v.Watches++
		}
	}
	if h.CreatedBy != "" {
		v.CreatedBy = h.CreatedByName
	}
	return v
}

func urlHost(raw string) (string, error) {
	host := redirectHost(raw)
	if host == "" {
		return "", errors.New("no host")
	}
	return host, nil
}

func (w *remoteWatches) watchViewLocked(r *remoteWatch) remoteWatchView {
	now := w.now()
	v := remoteWatchView{
		ID: r.ID, Client: r.ClientName, ClientID: r.ClientID, Events: append([]string(nil), r.Events...),
		SessionID: r.SessionID, OwnerID: r.OwnerID, TaskID: r.TaskID, Once: r.Once,
		WebhookID: r.WebhookID, Note: r.Note, CreatedAt: r.CreatedAt, ExpiresAt: optTime(r.ExpiresAt),
		Fires: r.Fires, LastFiredAt: optTime(r.LastFiredAt), LastStatus: r.LastStatus, LastError: r.LastError,
	}
	if h := w.webhookLocked(r.WebhookID); h != nil {
		v.Webhook = h.Name
	}
	switch {
	case !r.FiredAt.IsZero():
		v.State = "fired"
	case !r.ExpiresAt.IsZero() && !now.Before(r.ExpiresAt):
		v.State = "expired"
	case !w.live(r.ClientID):
		v.State = "paused"
	default:
		v.State = "active"
	}
	return v
}

func (w *remoteWatches) views() ([]remoteWebhookView, []remoteWatchView) {
	if w == nil {
		return []remoteWebhookView{}, []remoteWatchView{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pruneLocked() {
		if err := w.saveLocked(); err != nil {
			slog.Warn("remote mcp: pruning old watches was not saved", "error", err)
		}
	}
	hooks := make([]remoteWebhookView, 0, len(w.state.Webhooks))
	for _, h := range w.state.Webhooks {
		hooks = append(hooks, w.webhookViewLocked(h))
	}
	watches := make([]remoteWatchView, 0, len(w.state.Watches))
	for i := len(w.state.Watches) - 1; i >= 0; i-- {
		watches = append(watches, w.watchViewLocked(w.state.Watches[i]))
	}
	return hooks, watches
}

func remoteWatchPath(dir string) string { return filepath.Join(dir, remoteWatchFile) }
