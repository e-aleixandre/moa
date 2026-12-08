package mcp

import (
	"context"
	"maps"
	"net"
	"net/http"
	"time"
)

// Bounds for the remote transport. They are variables (not constants) so tests
// can shorten them; production code never reassigns them.
var (
	// remoteDialTimeout caps establishing the TCP/TLS connection.
	remoteDialTimeout = 10 * time.Second
	// remoteResponseHeaderTimeout caps the wait for response HEADERS only. It
	// bounds a blackholed POST/DELETE/GET (a peer that accepts the connection
	// and never answers) without touching the SSE body, whose headers arrive at
	// stream start and whose events may then trickle in for hours.
	remoteResponseHeaderTimeout = 15 * time.Second
)

type slowResponseKey struct{}

// withSlowResponse marks ctx as belonging to a tool call, whose response
// headers may legitimately take minutes (a remote tool that renders an image
// sends nothing until it is done). Such requests skip the header timeout; the
// caller's context (or remoteToolCallTimeout) is their only bound.
func withSlowResponse(ctx context.Context) context.Context {
	return context.WithValue(ctx, slowResponseKey{}, true)
}

func isSlowResponse(ctx context.Context) bool {
	v, _ := ctx.Value(slowResponseKey{}).(bool)
	return v
}

// headerRoundTripper adds fixed headers (typically Authorization) to every
// request the streamable transport makes. The SDK transport takes an
// *http.Client, not a header map, so this is where per-server credentials go.
type headerRoundTripper struct {
	base http.RoundTripper
	// slow carries tool-call requests; see withSlowResponse. Nil falls back to base.
	slow    http.RoundTripper
	headers map[string]string
}

func (h headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	// A RoundTripper must not modify the request it is given.
	clone := req.Clone(req.Context())
	for k, v := range h.headers {
		// An Authorization already on the request was set by the OAuth
		// handler from stored tokens; those take precedence over a static one.
		if http.CanonicalHeaderKey(k) == "Authorization" && clone.Header.Get("Authorization") != "" {
			continue
		}
		clone.Header.Set(k, v)
	}
	base := h.base
	if h.slow != nil && isSlowResponse(req.Context()) {
		base = h.slow
	}
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

// remoteHTTPClient builds the client a remote MCP server is reached with.
//
// No Client.Timeout is set on purpose: the streamable transport keeps a
// long-lived SSE stream open for server-initiated messages, and an overall
// deadline would tear it down mid-session. Connect is bounded by
// serverStartTimeout, tool calls by the caller's context, and every other
// request (handshake, SSE open, DELETE, cancellation notices) by the
// transport's dial/response-header timeouts. Tool-call requests alone skip the
// header timeout (withSlowResponse).
//
// Redirects are never followed: the round tripper re-applies the configured
// headers on every hop, so a 30x to another origin would ship the server's
// credentials there. Returning the 30x as-is makes the SDK fail the request
// instead.
func remoteHTTPClient(headers map[string]string) *http.Client {
	return &http.Client{
		Transport: headerRoundTripper{
			base:    remoteTransport(remoteResponseHeaderTimeout),
			slow:    remoteTransport(0),
			headers: maps.Clone(headers),
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// remoteTransport builds a remote MCP transport; headerTimeout 0 disables the
// response-header cap (tool calls only, see withSlowResponse).
func remoteTransport(headerTimeout time.Duration) *http.Transport {
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: remoteDialTimeout}).DialContext,
		ResponseHeaderTimeout: headerTimeout,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   remoteDialTimeout,
		ExpectContinueTimeout: time.Second,
	}
}
