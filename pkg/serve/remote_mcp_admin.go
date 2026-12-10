package serve

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// Settings › Remote MCP: who is connected, the global switch, personal
// tokens and the approval of pending OAuth connections. Owner-admin routes
// on the main listener only; the remote listener never serves them.

type remoteMCPStatus struct {
	Configured bool                `json:"configured"`
	Enabled    bool                `json:"enabled"`
	URL        string              `json:"url"`
	Clients    []remoteClientView  `json:"clients"`
	Pending    []remotePendingView `json:"pending"`
	Activity   []remoteAuditEntry  `json:"activity"`
}

func (rm *RemoteMCP) status() remoteMCPStatus {
	if rm == nil {
		return remoteMCPStatus{Clients: []remoteClientView{}, Pending: []remotePendingView{}, Activity: []remoteAuditEntry{}}
	}
	return remoteMCPStatus{
		Configured: true,
		Enabled:    rm.store.enabled(),
		URL:        rm.MCPURL(),
		Clients:    rm.store.approvedClients(),
		Pending:    rm.pendingAuthorizations(),
		Activity:   rm.audit.latest(),
	}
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
		if err := rm.store.setEnabled(*body.Enabled); err != nil {
			http.Error(w, "the switch could not be saved", http.StatusInternalServerError)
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
		case err != nil:
			// The client is already cut in memory; only the file lagged.
			http.Error(w, "revoked, but the change could not be saved", http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
}

func handleRemoteMCPDecide(rm *RemoteMCP, approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if rm == nil {
			remoteMCPOff(w)
			return
		}
		if !rm.decideAuthorization(r.PathValue("id"), approve) {
			http.Error(w, "this request expired or was already decided", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
