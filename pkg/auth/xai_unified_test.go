package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

func verifyDPoPProof(t *testing.T, proof, wantHTM, wantHTU string) (jkt string, iat int64, ath string) {
	t.Helper()
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("DPoP proof must have 3 JWS parts, got %d", len(parts))
	}
	hb, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decoding DPoP header: %v", err)
	}
	var header struct {
		Typ string `json:"typ"`
		Alg string `json:"alg"`
		JWK struct {
			Kty string `json:"kty"`
			Crv string `json:"crv"`
			X   string `json:"x"`
			Y   string `json:"y"`
		} `json:"jwk"`
	}
	if err := json.Unmarshal(hb, &header); err != nil {
		t.Fatalf("parsing DPoP header: %v", err)
	}
	if header.Typ != "dpop+jwt" || header.Alg != "ES256" {
		t.Fatalf("unexpected DPoP header typ=%q alg=%q", header.Typ, header.Alg)
	}
	if header.JWK.Kty != "EC" || header.JWK.Crv != "P-256" {
		t.Fatalf("unexpected DPoP JWK kty=%q crv=%q", header.JWK.Kty, header.JWK.Crv)
	}

	pb, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decoding DPoP payload: %v", err)
	}
	var payload struct {
		JTI string `json:"jti"`
		HTM string `json:"htm"`
		HTU string `json:"htu"`
		IAT int64  `json:"iat"`
		ATH string `json:"ath"`
	}
	if err := json.Unmarshal(pb, &payload); err != nil {
		t.Fatalf("parsing DPoP payload: %v", err)
	}
	if payload.JTI == "" {
		t.Fatalf("DPoP payload missing jti")
	}
	if payload.HTM != wantHTM {
		t.Fatalf("DPoP htm = %q, want %q", payload.HTM, wantHTM)
	}
	if payload.HTU != wantHTU {
		t.Fatalf("DPoP htu = %q, want %q", payload.HTU, wantHTU)
	}

	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("decoding DPoP signature: %v", err)
	}
	if len(sig) != 64 {
		t.Fatalf("DPoP ES256 signature len = %d, want 64", len(sig))
	}
	xb, _ := base64.RawURLEncoding.DecodeString(header.JWK.X)
	yb, _ := base64.RawURLEncoding.DecodeString(header.JWK.Y)
	uncompressed := make([]byte, 0, 65)
	uncompressed = append(uncompressed, 0x04)
	uncompressed = append(uncompressed, xb...)
	uncompressed = append(uncompressed, yb...)
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), uncompressed)
	if err != nil {
		t.Fatalf("ParseUncompressedPublicKey: %v", err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(sig[0:32])
	s := new(big.Int).SetBytes(sig[32:64])
	if !ecdsa.Verify(pub, digest[:], r, s) {
		t.Fatalf("DPoP ES256 signature verification failed")
	}

	canonical := `{"crv":"P-256","kty":"EC","x":"` + header.JWK.X + `","y":"` + header.JWK.Y + `"}`
	sum := sha256.Sum256([]byte(canonical))
	return base64.RawURLEncoding.EncodeToString(sum[:]), payload.IAT, payload.ATH
}

func TestDPoPKeyAndProof(t *testing.T) {
	k, err := GenerateDPoPKey()
	if err != nil {
		t.Fatalf("GenerateDPoPKey: %v", err)
	}
	jkt, err := k.Thumbprint()
	if err != nil || jkt == "" {
		t.Fatalf("Thumbprint: %v (%q)", err, jkt)
	}
	now := time.Unix(1770000000, 0)
	proof, err := k.SignProof("post", "https://api2.cursor.sh/auth/poll?foo=1#frag", now, "access-tok-123")
	if err != nil {
		t.Fatalf("SignProof: %v", err)
	}
	gotJKT, iat, ath := verifyDPoPProof(t, proof, "POST", "https://api2.cursor.sh/auth/poll")
	if gotJKT != jkt {
		t.Fatalf("jkt mismatch: got %q, want %q", gotJKT, jkt)
	}
	if iat != now.Unix() {
		t.Fatalf("iat = %d, want %d", iat, now.Unix())
	}
	wantATHSum := sha256.Sum256([]byte("access-tok-123"))
	wantATH := base64.RawURLEncoding.EncodeToString(wantATHSum[:])
	if ath != wantATH {
		t.Fatalf("ath = %q, want %q", ath, wantATH)
	}
}

func TestXAIUnifiedLoginFlowAndPersistence(t *testing.T) {
	var mu sync.Mutex
	var savedUUID, savedChallenge, savedJKT string
	pollCount := 0
	var srvURL string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/login_intent":
			var body struct {
				UUID       string `json:"uuid"`
				Challenge  string `json:"challenge"`
				DeviceName string `json:"deviceName"`
				Platform   string `json:"platform"`
				DPoPJKT    string `json:"dpop_jkt"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode login_intent: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if body.UUID == "" || body.Challenge == "" || body.DPoPJKT == "" || body.DeviceName != "Moa" {
				t.Errorf("incomplete login_intent: %+v", body)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			savedUUID, savedChallenge, savedJKT = body.UUID, body.Challenge, body.DPoPJKT
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"shortCode":"GRK5-ABCD"}`))

		case "/auth/poll":
			jkt, _, _ := verifyDPoPProof(t, r.Header.Get("DPoP"), "POST", srvURL+"/auth/poll")
			var body struct {
				UUID     string `json:"uuid"`
				Verifier string `json:"verifier"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			wantUUID, wantChallenge, wantJKT := savedUUID, savedChallenge, savedJKT
			pollCount++
			n := pollCount
			mu.Unlock()

			if body.UUID != wantUUID || jkt != wantJKT {
				t.Errorf("poll mismatch uuid=%q/%q jkt=%q/%q", body.UUID, wantUUID, jkt, wantJKT)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sum := sha256.Sum256([]byte(body.Verifier))
			if base64.RawURLEncoding.EncodeToString(sum[:]) != wantChallenge {
				t.Errorf("PKCE verifier does not match challenge")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if n == 1 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"accessToken":"jwt-access-1","refreshToken":"session_rt_initial","tokenType":"DPoP","selectedTeamId":42}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	ep := XAIUnifiedEndpoints{
		APIBaseURL: srv.URL,
		WebBaseURL: "https://cursor.com",
		Wait:       func(context.Context, time.Duration) error { return nil },
	}
	intent, err := StartXAIUnifiedFlow(context.Background(), srv.Client(), ep)
	if err != nil {
		t.Fatalf("StartXAIUnifiedFlow: %v", err)
	}
	if intent.ShortCode != "GRK5-ABCD" {
		t.Fatalf("ShortCode = %q, want GRK5-ABCD", intent.ShortCode)
	}
	parsedURL, err := url.Parse(intent.LoginURL)
	if err != nil {
		t.Fatalf("parse LoginURL: %v", err)
	}
	if parsedURL.Host != "cursor.com" || parsedURL.Path != "/loginDeepControl" {
		t.Fatalf("unexpected LoginURL: %s", intent.LoginURL)
	}
	if got := parsedURL.Query().Get("surface"); got != "grok-build" {
		t.Fatalf("surface = %q, want grok-build", got)
	}
	if got := parsedURL.Query().Get("supportsSelectedTeamLogin"); got != "true" {
		t.Fatalf("supportsSelectedTeamLogin = %q, want true", got)
	}

	creds, err := CompleteXAIUnifiedFlow(context.Background(), srv.Client(), ep, intent)
	if err != nil {
		t.Fatalf("CompleteXAIUnifiedFlow: %v", err)
	}
	if creds.Access != "jwt-access-1" || creds.Refresh != "session_rt_initial" || creds.Backend != BackendXAIUnified || creds.TeamID != 42 || creds.DPoPKey == nil {
		t.Fatalf("unexpected creds: %+v", creds)
	}

	// Verify persistence in auth.json with mode 0600 and round-trip decode.
	dir := t.TempDir()
	authPath := filepath.Join(dir, "auth.json")
	store := NewStore(authPath)
	gen, err := store.CommitLogin("xai", "", Credential{
		Type:    "oauth",
		Access:  creds.Access,
		Refresh: creds.Refresh,
		Expires: creds.Expires,
		Backend: creds.Backend,
		DPoPKey: creds.DPoPKey,
		TeamID:  creds.TeamID,
	})
	if err != nil {
		t.Fatalf("CommitLogin: %v", err)
	}
	info, err := os.Stat(authPath)
	if err != nil {
		t.Fatalf("stat auth.json: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Fatalf("auth.json mode = %o, want 0600", perm)
	}
	reloaded := NewStore(authPath)
	got, ok := reloaded.Get("xai")
	if !ok {
		t.Fatalf("reloaded store missing xai")
	}
	if !got.IsXAIUnified() || got.Generation != gen || got.TeamID != 42 || got.DPoPKey == nil || got.DPoPKey.D != creds.DPoPKey.D {
		t.Fatalf("reloaded credential mismatch: %+v", got)
	}
}

func TestXAIUnifiedRefreshClockSkewAndRotation(t *testing.T) {
	key, err := GenerateDPoPKey()
	if err != nil {
		t.Fatalf("GenerateDPoPKey: %v", err)
	}
	wantJKT, _ := key.Thumbprint()

	localNow := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	serverNow := localNow.Add(45 * time.Second) // >15s skew
	attempts := 0
	var srvURL string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/token" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		attempts++
		jkt, iat, _ := verifyDPoPProof(t, r.Header.Get("DPoP"), "POST", srvURL+"/oauth/token")
		if jkt != wantJKT {
			t.Errorf("jkt mismatch")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Date", serverNow.Format(http.TimeFormat))
		w.Header().Set("Content-Type", "application/json")
		diff := serverNow.Unix() - iat
		if diff < 0 {
			diff = -diff
		}
		if diff > 15 {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid_dpop_proof"}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"jwt-rotated-2","refresh_token":"session_rt_rotated_2","expires_in":3600}`))
	}))
	defer srv.Close()
	srvURL = srv.URL

	dir := t.TempDir()
	store := NewStore(filepath.Join(dir, "auth.json"))
	ep := XAIUnifiedEndpoints{
		APIBaseURL: srv.URL,
		Now:        func() time.Time { return localNow },
	}
	store.refreshXAIUnified = tokenEndpoints{client: srv.Client(), xaiUnified: ep}.refreshXAIUnified

	gen, err := store.CommitLogin("xai", "", Credential{
		Type:    "oauth",
		Access:  "expired-jwt",
		Refresh: "session_rt_old",
		Expires: 1, // expired
		Backend: BackendXAIUnified,
		DPoPKey: key,
		TeamID:  7,
	})
	if err != nil {
		t.Fatalf("CommitLogin: %v", err)
	}

	snap, err := store.ResolveSnapshot(context.Background(), "xai")
	if err != nil {
		t.Fatalf("ResolveSnapshot: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("expected 2 refresh attempts (skew retry), got %d", attempts)
	}
	if snap.Token != "jwt-rotated-2" || snap.Credential.Refresh != "session_rt_rotated_2" {
		t.Fatalf("unexpected rotated snapshot: token=%q refresh=%q", snap.Token, snap.Credential.Refresh)
	}
	if snap.Generation != gen {
		t.Fatalf("generation changed on rotation: got %q, want %q", snap.Generation, gen)
	}
	if snap.Credential.Backend != BackendXAIUnified || snap.Credential.TeamID != 7 || snap.Credential.DPoPKey == nil {
		t.Fatalf("rotation dropped unified metadata: %+v", snap.Credential)
	}
}

func TestXAIUnifiedRefreshShouldLogout(t *testing.T) {
	key, _ := GenerateDPoPKey()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"shouldLogout":true}`))
	}))
	defer srv.Close()

	_, err := RefreshXAIUnifiedToken(context.Background(), srv.Client(), XAIUnifiedEndpoints{APIBaseURL: srv.URL}, "session_rt_revoked", key)
	if err == nil {
		t.Fatal("expected error for shouldLogout")
	}
	pe, ok := core.AsProviderCredentialError(err)
	if !ok || pe.Class != core.CredentialReconnect {
		t.Fatalf("expected CredentialReconnect, got %v", err)
	}
}

func TestLegacyXAIRefreshRemainsUntouched(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(filepath.Join(dir, "auth.json"))
	legacyCalled := false
	unifiedCalled := false
	store.refresh = func(_ context.Context, provider, refreshToken string) (*OAuthCredentials, error) {
		legacyCalled = true
		return &OAuthCredentials{Access: "legacy-new", Refresh: "legacy-rt-2", Expires: time.Now().Add(time.Hour).UnixMilli()}, nil
	}
	store.refreshXAIUnified = func(context.Context, Credential) (*OAuthCredentials, error) {
		unifiedCalled = true
		return nil, nil
	}
	if _, err := store.CommitLogin("xai", "", Credential{
		Type:    "oauth",
		Access:  "legacy-old",
		Refresh: "legacy-rt-1",
		Expires: 1,
	}); err != nil {
		t.Fatalf("CommitLogin: %v", err)
	}
	snap, err := store.ResolveSnapshot(context.Background(), "xai")
	if err != nil {
		t.Fatalf("ResolveSnapshot: %v", err)
	}
	if !legacyCalled || unifiedCalled || snap.Token != "legacy-new" || snap.Credential.IsXAIUnified() {
		t.Fatalf("legacy refresh routing broken: legacy=%v unified=%v token=%q", legacyCalled, unifiedCalled, snap.Token)
	}
}

func TestProviderLoginManagerXAIUnifiedFlow(t *testing.T) {
	t.Setenv("XAI_API_KEY", "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/auth/login_intent":
			_, _ = w.Write([]byte(`{"shortCode":"MGR-1234"}`))
		case "/auth/poll":
			_, _ = w.Write([]byte(`{"accessToken":"web-unified-jwt","refreshToken":"session_rt_web","tokenType":"DPoP","selectedTeamId":11}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store := NewStore(filepath.Join(t.TempDir(), "auth.json"))
	settled := make(chan string, 1)
	mgr := NewProviderLoginManager(context.Background(), store)
	defer mgr.Close()
	mgr.endpoints = tokenEndpoints{
		client: srv.Client(),
		xaiUnified: XAIUnifiedEndpoints{
			APIBaseURL: srv.URL,
			WebBaseURL: "https://cursor.com",
			Wait:       func(context.Context, time.Duration) error { return nil },
		},
	}
	mgr.onSettled = func(provider, state string) {
		if provider == "xai" {
			settled <- state
		}
	}

	view, err := mgr.Begin(context.Background(), "xai", "browser-secret-1", "")
	if err != nil {
		t.Fatalf("Begin xai unified: %v", err)
	}
	if view.Flow != "device" || view.UserCode != "MGR-1234" || !strings.Contains(view.VerificationURIComplete, "surface=grok-build") {
		t.Fatalf("unexpected LoginAttemptView: %+v", view)
	}
	select {
	case state := <-settled:
		if state != attemptSaved {
			t.Fatalf("settled state = %q, want saved", state)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for unified login to settle")
	}

	got, ok := store.Get("xai")
	if !ok || !got.IsXAIUnified() || got.Access != "web-unified-jwt" || got.TeamID != 11 || got.DPoPKey == nil {
		t.Fatalf("stored unified credential mismatch: %+v", got)
	}
}
