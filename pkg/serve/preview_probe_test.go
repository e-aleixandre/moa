package serve

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net"
	"strconv"
	"testing"
	"time"
)

func TestPreviewTargetReachableFollowsTheDevServer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	target := &previewTarget{ips: []net.IP{net.ParseIP("127.0.0.1")}, port: port}

	if !target.reachable(context.Background(), time.Second) {
		t.Fatal("a listening dev server must read as reachable")
	}
	// Stopping the server is the case the panel exists to report.
	_ = ln.Close()
	if target.reachable(context.Background(), time.Second) {
		t.Fatal("a stopped dev server must read as not reachable")
	}
	if (&previewTarget{port: port}).reachable(context.Background(), time.Second) {
		t.Fatal("a target with no resolved address cannot be reachable")
	}
}

func TestPreviewTargetEndpointProbe(t *testing.T) {
	dev, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	devPort := dev.Addr().(*net.TCPAddr).Port
	c := NewPreviewController(7401, nil, &memoryPreviewStore{})
	t.Cleanup(c.Close)
	h := handlePreviewTarget(c)
	get := func(path string) map[string]any {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodGet, path, nil))
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// No target yet: the probe has nothing to report.
	if _, ok := get("/api/preview/target?probe=1")["target_reachable"]; ok {
		t.Fatal("target_reachable present without a target")
	}

	port := freePort(t)
	proxy, _, err := c.Activate("http://127.0.0.1:"+strconv.Itoa(port), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := proxy.setTarget("http://127.0.0.1:"+strconv.Itoa(devPort), nil, "https://moa.test"); err != nil {
		t.Fatal(err)
	}
	if _, ok := get("/api/preview/target")["target_reachable"]; ok {
		t.Fatal("a plain GET must not dial the dev server")
	}
	if got := get("/api/preview/target?probe=1")["target_reachable"]; got != true {
		t.Fatalf("live dev server: target_reachable = %v", got)
	}
	_ = dev.Close()
	if got := get("/api/preview/target?probe=1")["target_reachable"]; got != false {
		t.Fatalf("stopped dev server: target_reachable = %v", got)
	}
}
