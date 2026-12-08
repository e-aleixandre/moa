package serve

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

const previewSessionURLLimit = 256

// previewSessionURL is the last address previewed from a session, kept on the
// server so every device opening that session proposes the same app.
type previewSessionURL struct {
	URL string    `json:"url"`
	At  time.Time `json:"at"`
}

// previewSessionStore is the optional persistence of session preview URLs.
// A PreviewStore without it keeps them in memory for the life of the process.
type previewSessionStore interface {
	LoadSessionURLs() (map[string]previewSessionURL, error)
	SaveSessionURLs(map[string]previewSessionURL) error
}

func previewSessionURLsPath() string { return core.ConfigSubdir("preview-sessions.json") }

func (globalPreviewStore) LoadSessionURLs() (map[string]previewSessionURL, error) {
	path := previewSessionURLsPath()
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out map[string]previewSessionURL
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (globalPreviewStore) SaveSessionURLs(urls map[string]previewSessionURL) error {
	path := previewSessionURLsPath()
	if path == "" {
		return errors.New("no config directory")
	}
	raw, err := json.Marshal(urls)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".preview-sessions-*.json")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// validPreviewSessionID accepts the ids Moa gives sessions without trusting
// them as anything but a map key.
func validPreviewSessionID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}

func (c *PreviewController) loadSessionURLsLocked() {
	if c.sessionURLs != nil {
		return
	}
	c.sessionURLs = map[string]previewSessionURL{}
	if store, ok := c.store.(previewSessionStore); ok {
		if loaded, err := store.LoadSessionURLs(); err == nil {
			for id, v := range loaded {
				if validPreviewSessionID(id) && v.URL != "" {
					c.sessionURLs[id] = v
				}
			}
		}
	}
}

// SessionURL is the address last previewed from a session, or "".
func (c *PreviewController) SessionURL(sessionID string) string {
	if !validPreviewSessionID(sessionID) {
		return ""
	}
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	c.loadSessionURLsLocked()
	return c.sessionURLs[sessionID].URL
}

// rememberSessionURL records a session's preview address. A failed save only
// costs the address surviving a restart.
func (c *PreviewController) rememberSessionURL(sessionID, raw string) error {
	if !validPreviewSessionID(sessionID) {
		return nil
	}
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	c.loadSessionURLsLocked()
	if current, ok := c.sessionURLs[sessionID]; ok && current.URL == raw {
		return nil
	}
	c.sessionURLs[sessionID] = previewSessionURL{URL: raw, At: time.Now().UTC()}
	if len(c.sessionURLs) > previewSessionURLLimit {
		ids := make([]string, 0, len(c.sessionURLs))
		for id := range c.sessionURLs {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return c.sessionURLs[ids[i]].At.Before(c.sessionURLs[ids[j]].At) })
		for _, id := range ids[:len(ids)-previewSessionURLLimit] {
			delete(c.sessionURLs, id)
		}
	}
	store, ok := c.store.(previewSessionStore)
	if !ok {
		return nil
	}
	snapshot := make(map[string]previewSessionURL, len(c.sessionURLs))
	for id, v := range c.sessionURLs {
		snapshot[id] = v
	}
	return store.SaveSessionURLs(snapshot)
}

// previewOwner is who a target belongs to. The owner's token and network
// identities are the same person; each paired device is its own owner, so
// one device can neither replace nor read another device's target.
func previewOwner(r *http.Request) (owner, deviceID string) {
	identity, ok := requestAuthIdentity(r)
	if ok && identity.Kind == "device" && identity.DeviceID != "" {
		return "device:" + identity.DeviceID, identity.DeviceID
	}
	return "owner", ""
}

// handlePreviewTarget is the whole activation surface.
//
// GET reports what is configured, what is listening, and this browser's own
// target. PUT with a URL brings the listener up (creating it if needed) and
// points this browser's target at the dev server, leaving other browsers'
// targets alone. PUT with "enabled": false is accepted for older clients and
// changes nothing: the listener stays up for everyone else, and the browser's
// target is replaced by its next activation or expires when idle.
//
// An optional session_id (query on GET, body on PUT) reads and records the
// address last previewed from that session, shared by every device.
func handlePreviewTarget(c *PreviewController) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if c == nil {
			writeJSON(w, http.StatusOK, map[string]any{"enabled": false, "supported": false})
			return
		}
		owner, deviceID := previewOwner(r)
		cookieID, _ := previewTargetCookieValue(r)
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			status := c.Status()
			out := map[string]any{
				"enabled":        status.Enabled,
				"supported":      true,
				"public_url":     status.PublicURL,
				"port":           status.Port,
				"suggested_port": status.SuggestedPort,
			}
			if status.Error != "" {
				out["error"] = status.Error
			}
			if proxy := c.Proxy(); proxy != nil {
				if t := proxy.targetFor(owner, cookieID); t != nil {
					out["url"] = t.typedURL()
					out["public_url"] = t.publicURL
					out["preview_url"] = proxy.previewURLFor(t)
					// ?probe=1 asks whether the dev server still answers, so the
					// panel can say "Not answering" instead of showing a blank frame.
					if r.URL.Query().Get("probe") == "1" {
						out["target_reachable"] = t.reachable(r.Context(), 800*time.Millisecond)
					}
				}
			}
			if sessionID := r.URL.Query().Get("session_id"); sessionID != "" {
				if saved := c.SessionURL(sessionID); saved != "" {
					out["session_url"] = saved
				}
			}
			writeJSON(w, http.StatusOK, out)
			return
		}
		if r.Method != http.MethodPut {
			w.Header().Set("Allow", "GET, HEAD, PUT")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var in struct {
			URL          string   `json:"url"`
			Aliases      []string `json:"aliases"`
			ParentOrigin string   `json:"parent_origin"`
			PublicURL    string   `json:"public_url"`
			Port         int      `json:"port"`
			Enabled      *bool    `json:"enabled"`
			SessionID    string   `json:"session_id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		if len(in.Aliases) > 16 {
			http.Error(w, "too many aliases", http.StatusBadRequest)
			return
		}
		if in.SessionID != "" && !validPreviewSessionID(in.SessionID) {
			http.Error(w, "invalid session_id", http.StatusBadRequest)
			return
		}
		if in.Enabled != nil && !*in.Enabled {
			writeJSON(w, http.StatusOK, map[string]any{"enabled": false, "supported": true})
			return
		}
		if in.ParentOrigin == "" {
			in.ParentOrigin = r.Header.Get("Origin")
		}
		proxy, started, err := c.Activate(in.PublicURL, in.Port)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		publicURL, _ := normalizedOrigin(in.PublicURL)
		if publicURL == "" {
			publicURL = proxy.PublicURL()
		}
		target, err := proxy.addTarget(previewTargetSpec{
			raw: in.URL, aliases: in.Aliases, parentOrigin: in.ParentOrigin, publicURL: publicURL,
			owner: owner, deviceID: deviceID, replace: cookieID,
		})
		if err != nil {
			// This call opened the port and nobody is using it: close it again
			// rather than leave a listener nobody asked for.
			if started && proxy.targetCount() == 0 {
				c.deactivateIfCurrent(proxy)
			}
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		out := map[string]any{
			"enabled":     true,
			"supported":   true,
			"url":         in.URL,
			"public_url":  target.publicURL,
			"port":        c.Status().Port,
			"preview_url": proxy.previewURLFor(target),
		}
		if in.SessionID != "" {
			if err := c.rememberSessionURL(in.SessionID, in.URL); err != nil {
				out["error"] = fmt.Sprintf("could not save this session's preview address: %v", err)
			}
		}
		writeJSON(w, http.StatusOK, out)
	}
}
