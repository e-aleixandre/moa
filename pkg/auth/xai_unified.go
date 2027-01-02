package auth

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

const (
	xaiUnifiedAPIBase        = "https://api2.cursor.sh"
	xaiUnifiedWebBase        = "https://cursor.com"
	xaiUnifiedDefaultTimeout = 15 * time.Minute
	xaiUnifiedBasePollDelay  = 1 * time.Second
	xaiUnifiedMaxPollDelay   = 10 * time.Second
	xaiUnifiedClockSkewMin   = 1 * time.Second
)

// XAIUnifiedEndpoints configures endpoints and timing for the unified Grok
// Build auth client (api2.cursor.sh). Production leaves it zero-valued, which
// pins requests to https://api2.cursor.sh and https://cursor.com.
type XAIUnifiedEndpoints struct {
	APIBaseURL  string
	WebBaseURL  string
	Wait        func(context.Context, time.Duration) error
	Now         func() time.Time
	PollTimeout time.Duration
}

func (e XAIUnifiedEndpoints) apiBase() string {
	if e.APIBaseURL != "" {
		return strings.TrimRight(e.APIBaseURL, "/")
	}
	return xaiUnifiedAPIBase
}

func (e XAIUnifiedEndpoints) webBase() string {
	if e.WebBaseURL != "" {
		return strings.TrimRight(e.WebBaseURL, "/")
	}
	return xaiUnifiedWebBase
}

func (e XAIUnifiedEndpoints) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e XAIUnifiedEndpoints) wait(ctx context.Context, d time.Duration) error {
	if e.Wait != nil {
		return e.Wait(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (e XAIUnifiedEndpoints) timeout() time.Duration {
	if e.PollTimeout > 0 {
		return e.PollTimeout
	}
	return xaiUnifiedDefaultTimeout
}

// XAIUnifiedIntent holds the active state of a unified Grok Build sign-in
// started via POST /auth/login_intent.
type XAIUnifiedIntent struct {
	UUID      string
	Verifier  string
	Challenge string
	ShortCode string
	LoginURL  string
	DPoPKey   *DPoPKey
	ExpiresIn time.Duration

	issuedAt  time.Time
	endpoints XAIUnifiedEndpoints
}

// GenerateDPoPKey generates a fresh software ECDSA P-256 JWK for RFC 9449 DPoP.
func GenerateDPoPKey() (*DPoPKey, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generating P-256 key: %w", err)
	}
	pubBytes, err := priv.PublicKey.Bytes()
	if err != nil || len(pubBytes) != 65 || pubBytes[0] != 0x04 {
		return nil, fmt.Errorf("encoding P-256 public key: %w", err)
	}
	db, err := priv.Bytes()
	if err != nil || len(db) != 32 {
		return nil, fmt.Errorf("encoding P-256 private key: %w", err)
	}
	return &DPoPKey{
		Kty: "EC",
		Crv: "P-256",
		X:   base64.RawURLEncoding.EncodeToString(pubBytes[1:33]),
		Y:   base64.RawURLEncoding.EncodeToString(pubBytes[33:65]),
		D:   base64.RawURLEncoding.EncodeToString(db),
	}, nil
}

func (k *DPoPKey) privateKey() (*ecdsa.PrivateKey, error) {
	if k == nil || k.Kty != "EC" || k.Crv != "P-256" || k.X == "" || k.Y == "" || k.D == "" {
		return nil, fmt.Errorf("invalid DPoP P-256 key")
	}
	xb, err := base64.RawURLEncoding.DecodeString(k.X)
	if err != nil || len(xb) != 32 {
		return nil, fmt.Errorf("invalid DPoP key X coordinate")
	}
	yb, err := base64.RawURLEncoding.DecodeString(k.Y)
	if err != nil || len(yb) != 32 {
		return nil, fmt.Errorf("invalid DPoP key Y coordinate")
	}
	db, err := base64.RawURLEncoding.DecodeString(k.D)
	if err != nil || len(db) != 32 {
		return nil, fmt.Errorf("invalid DPoP key private scalar")
	}
	priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), db)
	if err != nil {
		return nil, fmt.Errorf("parsing DPoP private key: %w", err)
	}
	pubBytes, err := priv.PublicKey.Bytes()
	if err != nil || len(pubBytes) != 65 || !bytes.Equal(pubBytes[1:33], xb) || !bytes.Equal(pubBytes[33:65], yb) {
		return nil, fmt.Errorf("DPoP key public coordinates do not match private scalar")
	}
	return priv, nil
}

// Thumbprint returns the RFC 7638 SHA-256 JWK thumbprint (dpop_jkt).
func (k *DPoPKey) Thumbprint() (string, error) {
	if _, err := k.privateKey(); err != nil {
		return "", err
	}
	// RFC 7638 requires lexicographically sorted required members with no whitespace.
	canonical := fmt.Sprintf(`{"crv":%q,"kty":%q,"x":%q,"y":%q}`, k.Crv, k.Kty, k.X, k.Y)
	sum := sha256.Sum256([]byte(canonical))
	return base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

// SignProof creates a compact JWS DPoP proof (RFC 9449, typ="dpop+jwt", ES256).
// When accessToken is non-empty, the ath claim (SHA-256 of accessToken) is added.
func (k *DPoPKey) SignProof(htm, htu string, now time.Time, accessToken string) (string, error) {
	priv, err := k.privateKey()
	if err != nil {
		return "", err
	}
	u, err := url.Parse(htu)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("invalid DPoP htu %q", htu)
	}
	u.RawQuery = ""
	u.Fragment = ""

	jti, err := newUUIDv4()
	if err != nil {
		return "", err
	}
	header := struct {
		Typ string `json:"typ"`
		Alg string `json:"alg"`
		JWK struct {
			Crv string `json:"crv"`
			Kty string `json:"kty"`
			X   string `json:"x"`
			Y   string `json:"y"`
		} `json:"jwk"`
	}{
		Typ: "dpop+jwt",
		Alg: "ES256",
	}
	header.JWK.Crv = k.Crv
	header.JWK.Kty = k.Kty
	header.JWK.X = k.X
	header.JWK.Y = k.Y

	payload := struct {
		JTI string `json:"jti"`
		HTM string `json:"htm"`
		HTU string `json:"htu"`
		IAT int64  `json:"iat"`
		ATH string `json:"ath,omitempty"`
	}{
		JTI: jti,
		HTM: strings.ToUpper(htm),
		HTU: u.String(),
		IAT: now.Unix(),
	}
	if accessToken != "" {
		ath := sha256.Sum256([]byte(accessToken))
		payload.ATH = base64.RawURLEncoding.EncodeToString(ath[:])
	}

	hb, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	pb, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(pb)
	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		return "", fmt.Errorf("signing DPoP proof: %w", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[0:32])
	s.FillBytes(sig[32:64])
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

func newUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// StartXAIUnifiedFlow registers a PKCE + DPoP login intent on api2.cursor.sh
// and returns the browser sign-in URL (cursor.com/loginDeepControl).
func StartXAIUnifiedFlow(ctx context.Context, client *http.Client, endpoints XAIUnifiedEndpoints) (*XAIUnifiedIntent, error) {
	if client == nil {
		client = oauthClient
	}
	uid, err := newUUIDv4()
	if err != nil {
		return nil, fmt.Errorf("generating login uuid: %w", err)
	}
	verifierBytes := make([]byte, 32)
	if _, err := rand.Read(verifierBytes); err != nil {
		return nil, fmt.Errorf("generating PKCE verifier: %w", err)
	}
	verifier := base64.RawURLEncoding.EncodeToString(verifierBytes)
	challengeSum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(challengeSum[:])

	dpopKey, err := GenerateDPoPKey()
	if err != nil {
		return nil, err
	}
	jkt, err := dpopKey.Thumbprint()
	if err != nil {
		return nil, err
	}

	reqBody, err := json.Marshal(struct {
		UUID       string `json:"uuid"`
		Challenge  string `json:"challenge"`
		DeviceName string `json:"deviceName"`
		Platform   string `json:"platform"`
		DPoPJKT    string `json:"dpop_jkt"`
	}{
		UUID:       uid,
		Challenge:  challenge,
		DeviceName: "Moa",
		Platform:   runtime.GOOS,
		DPoPJKT:    jkt,
	})
	if err != nil {
		return nil, err
	}

	intentURL := endpoints.apiBase() + "/auth/login_intent"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, intentURL, bytes.NewReader(reqBody))
	if err != nil {
		return nil, fmt.Errorf("building login_intent request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("login_intent request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 2048))
		return nil, fmt.Errorf("login_intent failed (HTTP %d)", resp.StatusCode)
	}
	var parsed struct {
		ShortCode string `json:"shortCode"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxOAuthResponse)).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("parsing login_intent response: %w", err)
	}
	if parsed.ShortCode == "" {
		return nil, fmt.Errorf("login_intent response missing shortCode")
	}

	u, err := url.Parse(endpoints.webBase() + "/loginDeepControl")
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("challenge", challenge)
	q.Set("uuid", uid)
	q.Set("mode", "login")
	q.Set("redirectTarget", "cli")
	q.Set("surface", "grok-build")
	q.Set("supportsSelectedTeamLogin", "true")
	u.RawQuery = q.Encode()

	return &XAIUnifiedIntent{
		UUID:      uid,
		Verifier:  verifier,
		Challenge: challenge,
		ShortCode: parsed.ShortCode,
		LoginURL:  u.String(),
		DPoPKey:   dpopKey,
		ExpiresIn: endpoints.timeout(),
		issuedAt:  endpoints.now(),
		endpoints: endpoints,
	}, nil
}

// CompleteXAIUnifiedFlow polls POST /auth/poll with a DPoP proof until the user
// finishes "Sign in with Grok" in the browser or the intent expires.
func CompleteXAIUnifiedFlow(ctx context.Context, client *http.Client, endpoints XAIUnifiedEndpoints, intent *XAIUnifiedIntent) (*OAuthCredentials, error) {
	if intent == nil || intent.UUID == "" || intent.Verifier == "" || intent.DPoPKey == nil {
		return nil, fmt.Errorf("missing unified login intent")
	}
	if client == nil {
		client = oauthClient
	}
	ep := intent.endpoints
	if endpoints.APIBaseURL != "" {
		ep.APIBaseURL = endpoints.APIBaseURL
	}
	if endpoints.Wait != nil {
		ep.Wait = endpoints.Wait
	}
	if endpoints.Now != nil {
		ep.Now = endpoints.Now
	}

	issuedAt := intent.issuedAt
	if issuedAt.IsZero() {
		issuedAt = ep.now()
	}
	expiresIn := intent.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = ep.timeout()
	}
	deadline := issuedAt.Add(expiresIn)
	remaining := deadline.Sub(ep.now())
	if remaining <= 0 {
		return nil, errXAIExpired
	}
	ctx, cancel := context.WithTimeout(ctx, remaining)
	defer cancel()

	pollURL := ep.apiBase() + "/auth/poll"
	delay := xaiUnifiedBasePollDelay
	var clockOffset time.Duration

	for {
		if err := ep.wait(ctx, delay); err != nil {
			if ctx.Err() != nil {
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					return nil, errXAIExpired
				}
				return nil, fmt.Errorf("unified login canceled: %w", ctx.Err())
			}
			return nil, err
		}
		if !ep.now().Before(deadline) {
			return nil, errXAIExpired
		}

		creds, pending, newOffset, err := pollXAIUnifiedOnce(ctx, client, pollURL, intent, ep.now(), clockOffset)
		clockOffset = newOffset
		if err != nil {
			return nil, err
		}
		if creds != nil {
			return creds, nil
		}
		if !pending {
			return nil, fmt.Errorf("unified login did not complete")
		}
		nextDelay := time.Duration(float64(delay) * 1.2)
		if nextDelay > xaiUnifiedMaxPollDelay {
			nextDelay = xaiUnifiedMaxPollDelay
		}
		delay = nextDelay
	}
}

func pollXAIUnifiedOnce(ctx context.Context, client *http.Client, pollURL string, intent *XAIUnifiedIntent, now time.Time, offset time.Duration) (*OAuthCredentials, bool, time.Duration, error) {
	send := func(off time.Duration) (*http.Response, error) {
		proof, err := intent.DPoPKey.SignProof(http.MethodPost, pollURL, now.Add(off), "")
		if err != nil {
			return nil, err
		}
		body, err := json.Marshal(struct {
			UUID     string `json:"uuid"`
			Verifier string `json:"verifier"`
		}{UUID: intent.UUID, Verifier: intent.Verifier})
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, pollURL, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("DPoP", proof)
		return client.Do(req)
	}

	resp, err := send(offset)
	if err != nil {
		return nil, false, offset, fmt.Errorf("unified poll request: %w", err)
	}
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponse))
	resp.Body.Close() //nolint:errcheck

	if nextOff, ok := serverClockOffset(resp.Header.Get("Date"), now); ok {
		if resp.StatusCode == http.StatusUnauthorized && isInvalidDPoPBody(bodyBytes) && absDuration(nextOff-offset) >= xaiUnifiedClockSkewMin {
			offset = nextOff
			resp, err = send(offset)
			if err != nil {
				return nil, false, offset, fmt.Errorf("unified poll retry: %w", err)
			}
			bodyBytes, _ = io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponse))
			resp.Body.Close() //nolint:errcheck
		} else {
			offset = nextOff
		}
	}

	switch resp.StatusCode {
	case http.StatusNotFound:
		return nil, true, offset, nil
	case http.StatusForbidden:
		return nil, false, offset, errXAIDenied
	case http.StatusOK:
		var parsed struct {
			AccessToken    string `json:"accessToken"`
			RefreshToken   string `json:"refreshToken"`
			TokenType      string `json:"tokenType"`
			SelectedTeamID int64  `json:"selectedTeamId"`
		}
		if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
			return nil, false, offset, fmt.Errorf("parsing unified poll response: %w", err)
		}
		if parsed.AccessToken == "" || parsed.RefreshToken == "" {
			return nil, false, offset, fmt.Errorf("unified poll response incomplete")
		}
		expires := unifiedTokenExpiry(parsed.AccessToken, 0, now)
		return &OAuthCredentials{
			Access:  parsed.AccessToken,
			Refresh: parsed.RefreshToken,
			Expires: expires,
			Backend: BackendXAIUnified,
			DPoPKey: cloneDPoPKey(intent.DPoPKey),
			TeamID:  parsed.SelectedTeamID,
		}, false, offset, nil
	default:
		return nil, false, offset, fmt.Errorf("unified poll failed (HTTP %d)", resp.StatusCode)
	}
}

// LoginXAIUnified runs the interactive CLI login for xAI via the unified Grok
// Build backend.
func LoginXAIUnified(ctx context.Context, openURL func(string), display func(*XAIUnifiedIntent)) (*OAuthCredentials, error) {
	intent, err := StartXAIUnifiedFlow(ctx, nil, XAIUnifiedEndpoints{})
	if err != nil {
		return nil, err
	}
	if display != nil {
		display(intent)
	}
	if openURL != nil && intent.LoginURL != "" {
		openURL(intent.LoginURL)
	}
	return CompleteXAIUnifiedFlow(ctx, nil, XAIUnifiedEndpoints{}, intent)
}

// RefreshXAIUnifiedToken refreshes a unified xAI session via POST /oauth/token
// with a DPoP proof, retrying once if the server reports invalid_dpop_proof
// due to clock skew.
func RefreshXAIUnifiedToken(ctx context.Context, client *http.Client, endpoints XAIUnifiedEndpoints, refreshToken string, dpopKey *DPoPKey) (*OAuthCredentials, error) {
	return refreshXAIUnifiedToken(ctx, client, endpoints, refreshToken, dpopKey)
}

func refreshXAIUnifiedToken(ctx context.Context, client *http.Client, endpoints XAIUnifiedEndpoints, refreshToken string, dpopKey *DPoPKey) (*OAuthCredentials, error) {
	if refreshToken == "" || dpopKey == nil {
		return nil, core.NewProviderCredentialError("xai", core.CredentialSourceStore, "refresh", core.CredentialReconnect)
	}
	if client == nil {
		client = oauthClient
	}
	tokenURL := endpoints.apiBase() + "/oauth/token"
	now := endpoints.now()

	send := func(at time.Time) (*http.Response, error) {
		proof, err := dpopKey.SignProof(http.MethodPost, tokenURL, at, "")
		if err != nil {
			return nil, err
		}
		payload, err := json.Marshal(struct {
			GrantType    string `json:"grant_type"`
			RefreshToken string `json:"refresh_token"`
		}{
			GrantType:    "refresh_token",
			RefreshToken: refreshToken,
		})
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("DPoP", proof)
		return client.Do(req)
	}

	resp, err := send(now)
	if err != nil {
		return nil, oauthTransportError("xai", "refresh")
	}
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponse))
	resp.Body.Close() //nolint:errcheck

	// Retry once on invalid_dpop_proof if the server Date header shows clock skew.
	if resp.StatusCode == http.StatusUnauthorized && isInvalidDPoPBody(bodyBytes) {
		if offset, ok := serverClockOffset(resp.Header.Get("Date"), now); ok && absDuration(offset) >= xaiUnifiedClockSkewMin {
			resp, err = send(now.Add(offset))
			if err != nil {
				return nil, oauthTransportError("xai", "refresh")
			}
			bodyBytes, _ = io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponse))
			resp.Body.Close() //nolint:errcheck
		}
	}

	if resp.StatusCode != http.StatusOK {
		if isShouldLogoutBody(bodyBytes) || isInvalidDPoPBody(bodyBytes) {
			return nil, core.NewProviderCredentialError("xai", core.CredentialSourceStore, "refresh", core.CredentialReconnect)
		}
		return nil, oauthStatusError("xai", "refresh", resp.StatusCode, bytes.NewReader(bodyBytes))
	}

	var parsed struct {
		AccessToken      string `json:"access_token"`
		RefreshToken     string `json:"refresh_token"`
		ExpiresIn        int    `json:"expires_in"`
		AccessTokenCamel string `json:"accessToken"`
		RefreshCamel     string `json:"refreshToken"`
		ExpiresInCamel   int    `json:"expiresIn"`
	}
	if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
		return nil, providerProtocolError("xai", "refresh")
	}
	access := parsed.AccessToken
	if access == "" {
		access = parsed.AccessTokenCamel
	}
	refresh := parsed.RefreshToken
	if refresh == "" {
		refresh = parsed.RefreshCamel
	}
	if refresh == "" {
		refresh = refreshToken
	}
	expiresIn := parsed.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = parsed.ExpiresInCamel
	}
	if access == "" {
		return nil, providerProtocolError("xai", "refresh")
	}
	return &OAuthCredentials{
		Access:  access,
		Refresh: refresh,
		Expires: unifiedTokenExpiry(access, expiresIn, now),
		Backend: BackendXAIUnified,
		DPoPKey: cloneDPoPKey(dpopKey),
	}, nil
}

func isInvalidDPoPBody(body []byte) bool {
	var v struct {
		Error string `json:"error"`
	}
	return json.Unmarshal(body, &v) == nil && v.Error == "invalid_dpop_proof"
}

func isShouldLogoutBody(body []byte) bool {
	var v struct {
		ShouldLogout bool `json:"shouldLogout"`
	}
	return json.Unmarshal(body, &v) == nil && v.ShouldLogout
}

func serverClockOffset(dateHeader string, localNow time.Time) (time.Duration, bool) {
	if dateHeader == "" {
		return 0, false
	}
	srvTime, err := http.ParseTime(dateHeader)
	if err != nil {
		return 0, false
	}
	return srvTime.Sub(localNow), true
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// unifiedTokenExpiry computes the refresh deadline (unix ms) with a 5-minute
// buffer, preferring expires_in, then the JWT exp claim, then a 1-hour fallback.
func unifiedTokenExpiry(accessToken string, expiresInSec int, now time.Time) int64 {
	const buffer = 5 * time.Minute
	if expiresInSec > 0 {
		return now.Add(time.Duration(expiresInSec)*time.Second - buffer).UnixMilli()
	}
	if exp, ok := jwtExp(accessToken); ok {
		return exp.Add(-buffer).UnixMilli()
	}
	return now.Add(time.Hour - buffer).UnixMilli()
}

func jwtExp(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil || claims.Exp <= 0 {
		return time.Time{}, false
	}
	return time.Unix(claims.Exp, 0), true
}
