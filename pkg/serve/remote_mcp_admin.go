package serve

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

// Settings › Connected apps: who is connected, the global switch, personal
// tokens and the approval of OAuth connections by the code the user types. Owner-admin routes
// on the main listener only; the remote listener never serves them.

type remoteMCPStatus struct {
	Configured bool               `json:"configured"`
	Enabled    bool               `json:"enabled"`
	URL        string             `json:"url"`
	Clients    []remoteClientView `json:"clients"`
	Activity   []remoteAuditEntry `json:"activity"`
	// Additive (F2): webhook destinations, never with a secret, and the
	// watches remote clients created, with their last delivery.
	Webhooks []remoteWebhookView `json:"webhooks"`
	Watches  []remoteWatchView   `json:"watches"`
}

func (rm *RemoteMCP) status() remoteMCPStatus {
	if rm == nil {
		return remoteMCPStatus{Clients: []remoteClientView{}, Activity: []remoteAuditEntry{}, Webhooks: []remoteWebhookView{}, Watches: []remoteWatchView{}}
	}
	hooks, watches := rm.watches.views()
	return remoteMCPStatus{
		Configured: true,
		Enabled:    rm.store.enabled(),
		URL:        rm.MCPURL(),
		Clients:    rm.store.approvedClients(),
		Activity:   rm.audit.latest(),
		Webhooks:   hooks,
		Watches:    watches,
	}
}

type remoteMCPStatusWithWarning struct {
	remoteMCPStatus
	Warning string `json:"warning"`
}

// isRemoteCutWarning: a revocation or switch-off took effect but its save
// failed; the response carries what holds now and after a restart.
func isRemoteCutWarning(err error) bool {
	return errors.Is(err, errRemoteCutWiped) || errors.Is(err, errRemoteCutNotSaved)
}

func remoteMCPOff(w http.ResponseWriter) {
	http.Error(w, "remote MCP is not enabled in the global config", http.StatusNotFound)
}

func handleRemoteMCPStatus(rm *RemoteMCP) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, rm.status())
	}
}

func handleRemoteMCPSwitch(rm *RemoteMCP) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if rm == nil {
			remoteMCPOff(w)
			return
		}
		limitBody(w, r, maxJSONBodySize)
		var body struct {
			Enabled *bool `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Enabled == nil {
			http.Error(w, "enabled is required", http.StatusBadRequest)
			return
		}
		err := rm.store.setEnabled(*body.Enabled)
		if isRemoteCutWarning(err) {
			// The switch is off (and stays off): say so, with what failed.
			writeJSON(w, http.StatusOK, remoteMCPStatusWithWarning{rm.status(), err.Error()})
			return
		}
		if err != nil {
			http.Error(w, "Remote control could not be turned on: "+err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, rm.status())
	}
}

func handleRemoteMCPCreateToken(rm *RemoteMCP) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if rm == nil {
			remoteMCPOff(w)
			return
		}
		limitBody(w, r, maxJSONBodySize)
		var body struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		name := cleanRemoteName(body.Name)
		if name == "" {
			name = "Token " + time.Now().Format("2 Jan 15:04")
		}
		client, token, err := rm.store.createBearer(name)
		if err != nil {
			http.Error(w, "the token could not be saved", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusCreated, map[string]any{"client": client.view(), "token": token})
	}
}

func handleRemoteMCPRevoke(rm *RemoteMCP) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if rm == nil {
			remoteMCPOff(w)
			return
		}
		err := rm.store.revoke(r.PathValue("id"))
		switch {
		case errors.Is(err, errRemoteClientNotFound):
			http.Error(w, "not found", http.StatusNotFound)
		case isRemoteCutWarning(err):
			// Revoked now; the warning says what holds after a restart.
			writeJSON(w, http.StatusOK, map[string]string{"warning": err.Error()})
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
}

// handleRemoteMCPAuthorization looks up the connection whose code the user
// typed (confirm false) and, once they confirmed what they saw, approves it.
func handleRemoteMCPAuthorization(rm *RemoteMCP) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if rm == nil {
			remoteMCPOff(w)
			return
		}
		limitBody(w, r, maxJSONBodySize)
		var body struct {
			Code    string `json:"code"`
			Confirm bool   `json:"confirm"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		req, ok := rm.authorizationByCode(body.Code, body.Confirm)
		if !ok {
			http.Error(w, "No connection is waiting for that code. Check it, or start again from your app.", http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"client_name": req.ClientName, "redirect_host": redirectHost(req.RedirectURI), "approved": body.Confirm})
	}
}

// handleRemoteMCPAddWebhook registers a destination for watches. The answer
// and every later listing leave the secret and header values out.
func handleRemoteMCPAddWebhook(rm *RemoteMCP) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if rm == nil {
			remoteMCPOff(w)
			return
		}
		limitBody(w, r, maxJSONBodySize)
		var body remoteWebhookInput
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		hook, err := rm.watches.addWebhook(body, remoteIdentity{})
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusCreated, hook)
	}
}

// handleRemoteMCPDeleteWebhook deletes a webhook with its watches. ?watches=
// lists, comma-separated, the ones the user confirmed (empty: none); any other
// answers 409. Without the parameter every watch goes.
func handleRemoteMCPDeleteWebhook(rm *RemoteMCP) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if rm == nil {
			remoteMCPOff(w)
			return
		}
		var confirmed *[]string
		if q := r.URL.Query(); q.Has("watches") {
			ids := strings.Split(q.Get("watches"), ",")
			confirmed = &ids
		}
		err := rm.watches.deleteWebhook(r.PathValue("id"), confirmed)
		switch {
		case errors.Is(err, errRemoteWebhookOtherWatches):
			http.Error(w, err.Error(), http.StatusConflict)
		case errors.Is(err, errRemoteWebhookNotFound):
			http.Error(w, "not found", http.StatusNotFound)
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
}

// handleRemoteMCPTestWebhook sends one test alert now and says what the
// receiver answered.
func handleRemoteMCPTestWebhook(rm *RemoteMCP) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if rm == nil {
			remoteMCPOff(w)
			return
		}
		res, err := rm.watches.test(r.Context(), "", r.PathValue("id"), "")
		if errors.Is(err, errRemoteWebhookNotFound) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, res)
	}
}

func handleRemoteMCPDeleteWatch(rm *RemoteMCP) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if rm == nil {
			remoteMCPOff(w)
			return
		}
		err := rm.watches.deleteWatch(r.PathValue("id"))
		switch {
		case errors.Is(err, errRemoteWatchNotFound):
			http.Error(w, "not found", http.StatusNotFound)
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
}
