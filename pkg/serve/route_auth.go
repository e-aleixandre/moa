package serve

import (
	"net/http"
	"strings"
)

// routeAccess is the Serve authorization policy for an HTTP route. Token
// owners and active paired devices are the same single user's administrative
// identities. Authentication still enforces device expiry and revocation.
type routeAccess uint8

const (
	routeOwnerSurface routeAccess = iota
	routeOwnerAdmin
	routePairingClaim
	routeDeviceSession
	routeNativeDevice
)

// routeAuthorizationMiddleware is kept separate from authentication so route
// policy is declared in one place rather than distributed through handlers.
// Authentication establishes the identity; this middleware determines which
// surface that identity can use.
func routeAuthorizationMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		access := serveRouteAccess(r)
		identity, authenticated := requestAuthIdentity(r)
		// The locked-phone voice credential reaches its few routes and no
		// other, whatever the route's own policy.
		if authenticated && identity.VoiceOnly && !voiceOnlyRoute(r) {
			http.Error(w, "this credential only answers calls", http.StatusForbidden)
			return
		}

		switch access {
		case routeOwnerAdmin:
			if !authenticated || (identity.Kind != "token" && identity.Kind != "network" && identity.Kind != "device") {
				http.Error(w, "this route requires owner authentication", http.StatusForbidden)
				return
			}
		case routePairingClaim:
			// Claim is intentionally unauthenticated because the short-lived QR
			// secret is its authority. A paired device may not use this route to
			// turn a captured pairing payload into a new device credential.
			if authenticated && identity.Kind == "device" {
				http.Error(w, "paired devices cannot claim pairings", http.StatusForbidden)
				return
			}
		case routeDeviceSession:
			if !authenticated || identity.Kind != "device" {
				http.Error(w, "paired device authentication required", http.StatusForbidden)
				return
			}
		case routeNativeDevice:
			// Only native code holds the credential header. A WebView session
			// cookie must not be able to swap the push keys (an XSS could).
			if !authenticated || identity.Kind != "device" || !identity.Header {
				http.Error(w, "native device authentication required", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// serveRouteAccess reserves administration to authenticated user identities.
// Every other generic Serve route — including the Live Preview target, a
// per-device browser setting — is available to an authenticated paired
// device.
func serveRouteAccess(r *http.Request) routeAccess {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/pulse/pairings/claim":
		return routePairingClaim
	case r.Method == http.MethodPost && r.URL.Path == "/api/pulse/device-session":
		// Only the durable header may mint a browser session; otherwise a 24h
		// cookie could renew itself until the device credential expires.
		return routeNativeDevice
	case r.Method == http.MethodPost && r.URL.Path == "/api/pulse/device/revoke":
		return routeDeviceSession
	case r.URL.Path == "/api/push/native" || r.URL.Path == "/api/push/native/status",
		r.URL.Path == "/api/push/voip" || r.URL.Path == "/api/push/voip/status":
		return routeNativeDevice
	case r.URL.Path == "/api/quick-shell":
		return routeOwnerAdmin
	case r.URL.Path == "/api/voice/invites" && r.Method == http.MethodPost:
		return routeOwnerAdmin
	case r.URL.Path == "/api/pulse/pairings" && r.Method == http.MethodPost:
		return routeOwnerAdmin
	case r.URL.Path == "/api/pulse/devices" && r.Method == http.MethodGet:
		return routeOwnerAdmin
	case isPulseDeviceRevokeRoute(r.URL.Path) && r.Method == http.MethodPost:
		return routeOwnerAdmin
	case r.URL.Path == "/api/remote-mcp" || strings.HasPrefix(r.URL.Path, "/api/remote-mcp/"):
		// Who may act as the user remotely is the user's own decision.
		return routeOwnerAdmin
	case r.URL.Path == eventHooksPath || strings.HasPrefix(r.URL.Path, eventHooksPath+"/"):
		// Hook URLs are credentials to reach the user's agents.
		return routeOwnerAdmin
	case isProvidersPath(r.URL.Path):
		// Classified by path, whatever the method, so an unknown path or
		// method never falls through to the generic default.
		if r.Method == http.MethodGet && r.URL.Path == providersPath+"/status" {
			return routeOwnerSurface
		}
		return routeOwnerAdmin
	default:
		return routeOwnerSurface
	}
}

func isPulseDeviceRevokeRoute(path string) bool {
	prefix := "/api/pulse/devices/"
	if !strings.HasPrefix(path, prefix) {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(path, prefix), "/")
	return len(parts) == 2 && parts[0] != "" && parts[1] == "revoke"
}

// voiceOnlyRoute lists what a Moa-Voice credential may do: follow, answer
// and decline an invitation, join and hang up its call, and, for the car,
// list the owners and call one of them.
func voiceOnlyRoute(r *http.Request) bool {
	if r.URL.Path == "/api/voice/directory" {
		return r.Method == http.MethodGet
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/voice/"), "/")
	if !strings.HasPrefix(r.URL.Path, "/api/voice/") || len(parts) < 2 || parts[1] == "" {
		return false
	}
	switch {
	case parts[0] == "invites" && len(parts) == 2:
		return r.Method == http.MethodGet
	case parts[0] == "invites" && len(parts) == 3:
		return r.Method == http.MethodPost && (parts[2] == "answer" || parts[2] == "decline")
	case parts[0] == "owners" && len(parts) == 3:
		return r.Method == http.MethodPost && parts[2] == "call"
	case parts[0] == "calls" && len(parts) == 3:
		return (r.Method == http.MethodGet && parts[2] == "ws") || (r.Method == http.MethodPost && parts[2] == "hangup")
	}
	return false
}
