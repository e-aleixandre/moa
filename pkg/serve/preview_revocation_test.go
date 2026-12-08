package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// SEC-06: the Live Preview cookie a paired device obtained must die with the
// device. Revoking the device in moa has to shut it out of the :7351 proxy at
// once, not when the browser happens to drop the cookie.
func TestPreviewRevokedDeviceLosesTheProxy(t *testing.T) {
	if !deviceStoreLockSupported() {
		t.Skip("device auth fails closed where advisory process locks are unavailable")
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hmr" {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "app")
	}))
	defer upstream.Close()

	preview := NewPreviewController(0, nil, &memoryPreviewStore{})
	t.Cleanup(preview.Close)
	mgr := newTestManager(t, context.Background(), newMockProvider())
	handler := NewServer(mgr, WithAuthToken("owner", false), WithDeviceStorePath(filepath.Join(t.TempDir(), "devices.json")), WithPreviewController(preview))
	owner := &http.Cookie{Name: authCookieName, Value: "owner"}
	device := pairedDevice(t, handler, owner, "phone")

	port := freePort(t)
	body := fmt.Sprintf(`{"url":%q,"public_url":"http://127.0.0.1:%d","port":%d,"parent_origin":"http://device.test"}`, upstream.URL, port, port)
	activated := pairingRequest(handler, http.MethodPut, "/api/preview/target", body, nil, device.Credential)
	if activated.Code != http.StatusOK {
		t.Fatalf("paired device PUT = %d: %s", activated.Code, activated.Body.String())
	}
	var result map[string]any
	if err := json.Unmarshal(activated.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	previewURL, _ := result["preview_url"].(string)

	// The device's browser exchanges the capability on the real listener.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	grant, err := client.Get(previewURL)
	if err != nil {
		t.Fatal(err)
	}
	_ = grant.Body.Close()
	if grant.StatusCode != http.StatusFound {
		t.Fatalf("capability exchange = %d", grant.StatusCode)
	}
	cookies := grant.Cookies()
	get := func() int {
		req, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/", nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := get(); code != http.StatusOK {
		t.Fatalf("preview before revocation = %d", code)
	}

	// An HMR socket open at revocation time must not outlive it either.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsHeader := cookieHeader(cookies)
	wsHeader.Set("Origin", "http://127.0.0.1:"+strconv.Itoa(port))
	socket, _, err := websocket.Dial(ctx, "ws://127.0.0.1:"+strconv.Itoa(port)+"/hmr", &websocket.DialOptions{HTTPHeader: wsHeader})
	if err != nil {
		t.Fatalf("HMR socket before revocation: %v", err)
	}
	defer func() { _ = socket.CloseNow() }()
	socketClosed := make(chan error, 1)
	go func() {
		_, _, err := socket.Read(ctx)
		socketClosed <- err
	}()

	revoked := pairingRequest(handler, http.MethodPost, "/api/pulse/devices/"+device.DeviceID+"/revoke", `{}`, owner, "")
	if revoked.Code != http.StatusOK && revoked.Code != http.StatusNoContent {
		t.Fatalf("revoke = %d: %s", revoked.Code, revoked.Body.String())
	}
	if code := get(); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Fatalf("revoked device still reaches the preview: %d", code)
	}
	select {
	case err := <-socketClosed:
		if err == nil {
			t.Fatal("the HMR socket kept delivering after revocation")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the HMR socket outlived the device's revocation")
	}
}
