package serve

import (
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

	if !target.reachable(time.Second) {
		t.Fatal("a listening dev server must read as reachable")
	}
	// Stopping the server is the case the panel exists to report.
	_ = ln.Close()
	if target.reachable(time.Second) {
		t.Fatal("a stopped dev server must read as not reachable")
	}
	if (&previewTarget{port: port}).reachable(time.Second) {
		t.Fatal("a target with no resolved address cannot be reachable")
	}
}
