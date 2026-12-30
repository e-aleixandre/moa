package main

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/serve"
)

func TestValidatePprofAddr(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"127.0.0.1:6060", "127.0.0.1:6060"},
		{"127.0.0.1:0", "127.0.0.1:0"},
		{"127.0.0.2:6060", "127.0.0.2:6060"},
		{"[::1]:6060", "[::1]:6060"},
		{"[::1]:0", "[::1]:0"},
	}
	for _, tc := range valid {
		got, err := validatePprofAddr(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("validatePprofAddr(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}

	invalid := []string{
		":6060",
		"0.0.0.0:6060",
		"[::]:6060",
		"192.168.1.10:6060",
		"10.0.0.1:6060",
		"100.64.0.1:6060",
		"8.8.8.8:6060",
		"localhost:6060",
		"example.com:6060",
		"127.0.0.1",
		"::1",
		"127.0.0.1:-1",
		"127.0.0.1:65536",
		"127.0.0.1:http",
	}
	for _, in := range invalid {
		if got, err := validatePprofAddr(in); err == nil {
			t.Errorf("validatePprofAddr(%q) = %q, want non-nil error", in, got)
		}
	}
}

func TestPprofNotRegisteredOnDefaultMuxOrMainServePort(t *testing.T) {
	for _, path := range []string{"/debug/pprof/", "/debug/pprof/heap?debug=1", "/debug/pprof/cmdline"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		http.DefaultServeMux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("DefaultServeMux GET %s = %d, want 404", path, rec.Code)
		}
	}

	t.Setenv("HOME", t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr := serve.NewManager(ctx, serve.ManagerConfig{
		DefaultModel:  core.Model{ID: "claude-sonnet-5-6", Provider: "anthropic"},
		WorkspaceRoot: t.TempDir(),
	})
	defer mgr.Shutdown()
	mainSrv := serve.NewServer(mgr)

	for _, path := range []string{"/debug/pprof/", "/debug/pprof/heap?debug=1", "/debug/pprof/goroutine?debug=1", "/debug/pprof/cmdline"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+path, nil)
		mainSrv.ServeHTTP(rec, req)
		body := rec.Body.String()
		if strings.Contains(body, "heap profile:") || strings.Contains(body, "goroutine profile:") || strings.Contains(body, "Types of profiles available") {
			t.Fatalf("main serve handler exposed pprof at %s: status=%d body=%.120q", path, rec.Code, body)
		}
	}
}

func TestStartPprofServerServesLoopbackAndShutsDown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if bound, err := startPprofServer(ctx, ""); err != nil || bound != "" {
		t.Fatalf("startPprofServer empty = (%q, %v), want (\"\", nil)", bound, err)
	}
	if _, err := startPprofServer(ctx, "0.0.0.0:6060"); err == nil {
		t.Fatal("startPprofServer accepted 0.0.0.0:6060")
	}

	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := startPprofServer(ctx, occupied.Addr().String()); err == nil {
		_ = occupied.Close()
		t.Fatal("startPprofServer succeeded on already-bound port")
	}
	_ = occupied.Close()

	bound, err := startPprofServer(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("startPprofServer: %v", err)
	}
	host, _, err := net.SplitHostPort(bound)
	if err != nil || host != "127.0.0.1" {
		t.Fatalf("bound = %q, want 127.0.0.1:<port>", bound)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/debug/pprof/", "heap"},
		{"/debug/pprof/heap?debug=1", "heap profile:"},
		{"/debug/pprof/goroutine?debug=1", "goroutine profile:"},
	} {
		resp, err := client.Get("http://" + bound + tc.path)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.path, err)
		}
		data, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("read %s: %v", tc.path, err)
		}
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(data), tc.want) {
			t.Fatalf("GET %s = %d, want 200 containing %q (got %.120q)", tc.path, resp.StatusCode, tc.want, string(data))
		}
	}

	cancel()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", bound, 100*time.Millisecond)
		if err != nil {
			return
		}
		_ = conn.Close()
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("pprof listener %s still accepting connections after context cancel", bound)
}

func TestRunServeRejectsNonLoopbackPprofAddr(t *testing.T) {
	if os.Getenv("MOA_TEST_RUN_SERVE_PPROF") == "1" {
		runServe([]string{"--pprof-addr", "0.0.0.0:6060"})
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunServeRejectsNonLoopbackPprofAddr$")
	cmd.Env = append(os.Environ(), "MOA_TEST_RUN_SERVE_PPROF=1", "HOME="+t.TempDir())
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("runServe(--pprof-addr 0.0.0.0:6060) succeeded; output=%s", out)
	}
	if !strings.Contains(string(out), "invalid --pprof-addr") {
		t.Fatalf("unexpected error output: %s", out)
	}
}

func TestRunServeEndToEndLoopbackPprofAndMainPortIsolation(t *testing.T) {
	if os.Getenv("MOA_TEST_RUN_SERVE_E2E_PPROF") == "1" {
		runServe([]string{
			"--host", "127.0.0.1",
			"--port", os.Getenv("MOA_TEST_MAIN_PORT"),
			"--pprof-addr", "127.0.0.1:0",
		})
		return
	}

	probeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, mainPort, _ := net.SplitHostPort(probeLn.Addr().String())
	_ = probeLn.Close()
	if _, err := strconv.Atoi(mainPort); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestRunServeEndToEndLoopbackPprofAndMainPortIsolation$")
	cmd.Env = append(os.Environ(),
		"MOA_TEST_RUN_SERVE_E2E_PPROF=1",
		"MOA_TEST_MAIN_PORT="+mainPort,
		"MOA_NO_UPDATE_CHECK=1",
		"HOME="+t.TempDir(),
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})

	pprofURLCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := sc.Text()
			if after, ok := strings.CutPrefix(line, "moa pprof listening on "); ok {
				pprofURLCh <- strings.TrimSpace(after)
			}
		}
	}()

	var pprofBase string
	select {
	case pprofBase = <-pprofURLCh:
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for moa serve pprof startup banner")
	}

	client := &http.Client{Timeout: 5 * time.Second}
	// Dedicated loopback pprof port serves heap profile.
	resp, err := client.Get(pprofBase + "heap?debug=1")
	if err != nil {
		t.Fatalf("GET pprof heap: %v", err)
	}
	pprofBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(pprofBody), "heap profile:") {
		t.Fatalf("pprof endpoint returned status=%d body=%.120q", resp.StatusCode, string(pprofBody))
	}

	// Wait until main HTTP server is up, then verify pprof is NOT reachable on it.
	mainURL := "http://127.0.0.1:" + mainPort
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		r, dialErr := client.Get(mainURL + "/api/version")
		if dialErr == nil {
			_ = r.Body.Close()
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	mainPprofResp, err := client.Get(mainURL + "/debug/pprof/heap?debug=1")
	if err != nil {
		t.Fatalf("GET main port /debug/pprof/heap: %v", err)
	}
	mainPprofBody, _ := io.ReadAll(mainPprofResp.Body)
	_ = mainPprofResp.Body.Close()
	if strings.Contains(string(mainPprofBody), "heap profile:") {
		t.Fatal("main moa serve port leaked pprof heap profile")
	}

	_ = cmd.Process.Signal(os.Interrupt)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("moa serve did not shut down cleanly on SIGINT")
	}
}
