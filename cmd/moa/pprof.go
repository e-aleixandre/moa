package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	httppprof "net/http/pprof"
	"strconv"
	"strings"
	"time"
)

func init() {
	// Importing net/http/pprof registers handlers on http.DefaultServeMux in
	// its package init. Reset DefaultServeMux so pprof is never reachable on
	// any default mux and exists only on the dedicated loopback server started
	// when --pprof-addr is explicitly configured.
	http.DefaultServeMux = http.NewServeMux()
}

// validatePprofAddr accepts only an explicit loopback IP literal and TCP port
// (e.g. "127.0.0.1:6060" or "[::1]:6060"). Hostnames (including "localhost"),
// wildcard addresses ("0.0.0.0:6060", ":6060"), and non-loopback IPs are
// rejected so runtime profiles can never be exposed off-host by configuration
// or /etc/hosts resolution.
func validatePprofAddr(addr string) (string, error) {
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" {
		return "", nil
	}
	host, portStr, err := net.SplitHostPort(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid --pprof-addr %q: expected <loopback-ip>:<port> (e.g. 127.0.0.1:6060 or [::1]:6060)", addr)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return "", fmt.Errorf("invalid --pprof-addr %q: host must be a loopback IP literal (e.g. 127.0.0.1 or ::1)", addr)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return "", fmt.Errorf("invalid --pprof-addr %q: port must be an integer between 0 and 65535", addr)
	}
	return net.JoinHostPort(ip.String(), strconv.Itoa(port)), nil
}

func newPprofMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /debug/pprof/", httppprof.Index)
	mux.HandleFunc("GET /debug/pprof/cmdline", httppprof.Cmdline)
	mux.HandleFunc("GET /debug/pprof/profile", httppprof.Profile)
	mux.HandleFunc("GET /debug/pprof/symbol", httppprof.Symbol)
	mux.HandleFunc("GET /debug/pprof/trace", httppprof.Trace)
	return mux
}

// startPprofServer binds the validated loopback address synchronously and
// serves pprof on its own ServeMux until ctx is cancelled. WriteTimeout is
// intentionally unset so multi-second CPU profiles and execution traces are not
// cut short.
func startPprofServer(ctx context.Context, addr string) (string, error) {
	cleanAddr, err := validatePprofAddr(addr)
	if err != nil || cleanAddr == "" {
		return "", err
	}
	ln, err := net.Listen("tcp", cleanAddr)
	if err != nil {
		return "", err
	}
	srv := &http.Server{
		Handler:           newPprofMux(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			// Listener is loopback-only diagnostics; log without killing live sessions.
			fmt.Printf("warning: pprof server stopped: %v\n", err)
		}
	}()
	return ln.Addr().String(), nil
}
