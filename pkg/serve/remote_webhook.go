package serve

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Outbound webhooks of remote MCP watches. A remote client chooses where moa
// POSTs, so every destination is untrusted input aimed at the network moa
// runs in: only https, never a redirect, and every connection is checked
// after DNS resolution so no name can lead to loopback, a private or
// link-local network, the tailnet or a cloud metadata endpoint.

const (
	remoteWebhookTimeout        = 10 * time.Second
	remoteWebhookMaxURL         = 2048
	remoteWebhookMaxSecret      = 256
	remoteWebhookMaxHeaders     = 8
	remoteWebhookMaxHeaderValue = 4 << 10
	remoteWebhookMaxResponse    = 64 << 10
)

// remoteWebhookBackoff is the wait before each retry: three attempts in all.
// Overridden in tests.
var remoteWebhookBackoff = []time.Duration{2 * time.Second, 10 * time.Second}

var (
	errRemoteWebhookBlocked  = errors.New("destination address is not public")
	errRemoteWebhookRedirect = errors.New("redirect refused")
)

// remoteWebhookBlocked are the ranges a webhook may never reach. IPv4-mapped
// addresses are unmapped before the check, and the IPv6 translation and
// tunnel prefixes are refused outright because they can embed any IPv4.
var remoteWebhookBlocked = func() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
		"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
		"::/128", "::1/128", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/32",
		"2001:db8::/32", "2002::/16", "fc00::/7", "fe80::/10", "fec0::/10", "ff00::/8",
	} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

// remoteWebhookAddrAllowed reports whether a resolved address is a public
// unicast one.
func remoteWebhookAddrAllowed(addr netip.Addr) bool {
	addr = addr.Unmap().WithZone("")
	if !addr.IsValid() || !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	for _, p := range remoteWebhookBlocked {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}

// remoteWebhookDialControl runs on every connection, after DNS, so a name
// that resolves (or rebinds) to a blocked address is refused before any byte
// is sent.
func remoteWebhookDialControl(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("%w: %s", errRemoteWebhookBlocked, host)
	}
	if !remoteWebhookAddrAllowed(addr) {
		return fmt.Errorf("%w: %s", errRemoteWebhookBlocked, addr.Unmap())
	}
	return nil
}

// newRemoteWebhookClient is the delivery client: direct connections only (a
// proxy would hide the real destination from the dial check), no redirects
// and a short timeout. allowPrivate and tlsConfig exist for tests, which
// deliver to an httptest TLS server on loopback; production passes false, nil.
func newRemoteWebhookClient(allowPrivate bool, tlsConfig *tls.Config) *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	if !allowPrivate {
		dialer.Control = remoteWebhookDialControl
	}
	return &http.Client{
		Timeout: remoteWebhookTimeout,
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dialer.DialContext,
			TLSClientConfig:       tlsConfig,
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: remoteWebhookTimeout,
			MaxIdleConns:          4,
			IdleConnTimeout:       30 * time.Second,
			ForceAttemptHTTP2:     true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return errRemoteWebhookRedirect },
	}
}

// validateRemoteWebhookURL accepts an https URL without credentials in it.
// A literal address or localhost is refused here already; a name is checked
// again at every connection.
func validateRemoteWebhookURL(raw string, allowPrivate bool) error {
	if len(raw) > remoteWebhookMaxURL {
		return errors.New("url is too long")
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return errors.New("url must be an absolute https URL")
	}
	if u.Scheme != "https" {
		return errors.New("url must use https")
	}
	if u.User != nil {
		return errors.New("url must not carry a user or password; use a header instead")
	}
	if u.Fragment != "" {
		return errors.New("url must not have a fragment")
	}
	if allowPrivate {
		return nil
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return fmt.Errorf("%w: %s", errRemoteWebhookBlocked, host)
	}
	if addr, err := netip.ParseAddr(host); err == nil && !remoteWebhookAddrAllowed(addr) {
		return fmt.Errorf("%w: %s", errRemoteWebhookBlocked, addr)
	}
	return nil
}

var remoteHeaderName = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// remoteReservedHeaders are set by moa or by the transport; a destination
// cannot override them.
var remoteReservedHeaders = map[string]bool{
	"Host": true, "Content-Length": true, "Content-Type": true, "Transfer-Encoding": true,
	"Connection": true, "Te": true, "Trailer": true, "Upgrade": true, "Keep-Alive": true,
	"Proxy-Authorization": true, "Proxy-Connection": true, "User-Agent": true, "Cookie": true,
}

// cleanRemoteHeaders validates the extra headers of a destination (for
// example the Authorization a Grok routine trigger expects).
func cleanRemoteHeaders(in map[string]string) (map[string]string, error) {
	if len(in) > remoteWebhookMaxHeaders {
		return nil, fmt.Errorf("at most %d headers", remoteWebhookMaxHeaders)
	}
	out := map[string]string{}
	for name, value := range in {
		if !remoteHeaderName.MatchString(name) {
			return nil, fmt.Errorf("header %q is not a valid name", name)
		}
		canon := http.CanonicalHeaderKey(name)
		if remoteReservedHeaders[canon] || strings.HasPrefix(canon, "X-Moa-") {
			return nil, fmt.Errorf("header %s is set by moa", canon)
		}
		if len(value) > remoteWebhookMaxHeaderValue || strings.ContainsAny(value, "\r\n\x00") {
			return nil, fmt.Errorf("header %s has an invalid value", canon)
		}
		out[canon] = value
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// remoteWebhookSignature is X-Moa-Signature: HMAC-SHA256, keyed with the
// destination's secret, of "<X-Moa-Timestamp>.<body>". Signing the timestamp
// lets the receiver refuse a replayed delivery.
func remoteWebhookSignature(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// How a destination's secret authenticates a delivery. Receivers differ in
// what they accept (Grok Bot refuses X-Moa-Signature alone), so the choice
// is the webhook's. The empty value is "moa", which keeps every webhook saved
// before the field existed signing exactly as it did.
const (
	remoteSigMoa      = "moa"
	remoteSigGitHub   = "github"
	remoteSigStandard = "standard"
	remoteSigBearer   = "bearer"

	remoteStandardKeyPrefix = "whsec_"
)

// normalizeRemoteSignature returns the canonical mode, "moa" for empty.
func normalizeRemoteSignature(mode string) (string, error) {
	switch m := strings.ToLower(strings.TrimSpace(mode)); m {
	case "", remoteSigMoa:
		return remoteSigMoa, nil
	case remoteSigGitHub, remoteSigStandard, remoteSigBearer:
		return m, nil
	}
	return "", errors.New(`signature must be "moa", "github", "standard" or "bearer"`)
}

// standardWebhookKey is the HMAC key of the Standard Webhooks scheme: the
// base64 part of a whsec_ secret, or the raw secret otherwise.
func standardWebhookKey(secret string) ([]byte, error) {
	rest, ok := strings.CutPrefix(secret, remoteStandardKeyPrefix)
	if !ok {
		return []byte(secret), nil
	}
	key, err := base64.StdEncoding.DecodeString(rest)
	if err != nil || len(key) == 0 {
		return nil, errors.New("a secret starting with whsec_ must continue with base64 text, as Standard Webhooks defines")
	}
	return key, nil
}

// validateRemoteWebhookAuth checks that a secret can be used in the mode and
// does not collide with the destination's own headers.
func validateRemoteWebhookAuth(mode, secret string, headers map[string]string) error {
	if secret == "" {
		return nil
	}
	switch mode {
	case remoteSigStandard:
		_, err := standardWebhookKey(secret)
		return err
	case remoteSigBearer:
		if strings.ContainsAny(secret, "\r\n\x00") {
			return errors.New("a bearer secret cannot contain line breaks")
		}
		if _, ok := headers["Authorization"]; ok {
			return errors.New(`signature "bearer" sends the secret as the Authorization header: remove Authorization from headers`)
		}
	}
	return nil
}

// standardWebhookID is the webhook-id: the delivery id when it is plain
// token text (moa's are), else a msg_ id derived from it.
func standardWebhookID(deliveryID string) string {
	for _, r := range deliveryID {
		token := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-'
		if !token {
			sum := sha256.Sum256([]byte(deliveryID))
			return "msg_" + hex.EncodeToString(sum[:12])
		}
	}
	if deliveryID == "" {
		return "msg_0"
	}
	return deliveryID
}

// signRemoteWebhook sets the authentication headers of one delivery. Nothing
// is sent without a secret, whatever the mode.
func signRemoteWebhook(h http.Header, target remoteWebhookTarget, ts, deliveryID string, body []byte) {
	if target.Secret == "" {
		return
	}
	switch mode, _ := normalizeRemoteSignature(target.Signature); mode {
	case remoteSigGitHub:
		mac := hmac.New(sha256.New, []byte(target.Secret))
		mac.Write(body)
		h.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	case remoteSigStandard:
		key, err := standardWebhookKey(target.Secret)
		if err != nil {
			return // refused when the webhook was added; never sign with a wrong key
		}
		id := standardWebhookID(deliveryID)
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(id + "." + ts + "."))
		mac.Write(body)
		h.Set("webhook-id", id)
		h.Set("webhook-timestamp", ts)
		h.Set("webhook-signature", "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	case remoteSigBearer:
		h.Set("Authorization", "Bearer "+target.Secret)
	default:
		h.Set("X-Moa-Signature", remoteWebhookSignature(target.Secret, ts, body))
	}
}

// remoteWebhookTarget is what one delivery needs of a destination, copied
// out of the store so the store's lock is never held across the network.
type remoteWebhookTarget struct {
	URL       string
	Secret    string
	Signature string
	Headers   map[string]string
}

// postRemoteWebhook delivers one event with up to three attempts. Network
// errors, 408, 429 and 5xx are retried; any other answer is final. live is
// checked before every attempt: a revoked client or remote control turned
// off stops the retries, and ctx cuts the attempt in flight.
func postRemoteWebhook(ctx context.Context, client *http.Client, target remoteWebhookTarget, event, deliveryID string, body []byte, live func() bool) (int, error) {
	var lastErr error
	status := 0
	for attempt := 0; attempt <= len(remoteWebhookBackoff); attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(remoteWebhookBackoff[attempt-1]):
			case <-ctx.Done():
				return status, errRemoteDeliveryCancelled
			}
		}
		if ctx.Err() != nil || (live != nil && !live()) {
			return status, errRemoteDeliveryCancelled
		}
		var retryable bool
		status, retryable, lastErr = deliverRemoteWebhookOnce(ctx, client, target, event, deliveryID, body)
		if lastErr == nil {
			return status, nil
		}
		if ctx.Err() != nil {
			return status, errRemoteDeliveryCancelled
		}
		if !retryable {
			return status, lastErr
		}
	}
	return status, fmt.Errorf("gave up after %d attempts: %w", len(remoteWebhookBackoff)+1, lastErr)
}

var errRemoteDeliveryCancelled = errors.New("cancelled: remote access was turned off or the client was revoked")

func deliverRemoteWebhookOnce(ctx context.Context, client *http.Client, target remoteWebhookTarget, event, deliveryID string, body []byte) (int, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.URL, bytes.NewReader(body))
	if err != nil {
		return 0, false, errors.New("invalid destination url")
	}
	for k, v := range target.Headers {
		req.Header.Set(k, v)
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "moa-webhook")
	req.Header.Set("X-Moa-Event", event)
	req.Header.Set("X-Moa-Delivery", deliveryID)
	req.Header.Set("X-Moa-Timestamp", ts)
	signRemoteWebhook(req.Header, target, ts, deliveryID, body)
	resp, err := client.Do(req)
	if err != nil {
		err = plainWebhookError(err)
		if errors.Is(err, errRemoteWebhookRedirect) || errors.Is(err, errRemoteWebhookBlocked) {
			return 0, false, err
		}
		return 0, true, err
	}
	defer resp.Body.Close() //nolint:errcheck
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, remoteWebhookMaxResponse))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.StatusCode, false, nil
	}
	retryable := resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests
	return resp.StatusCode, retryable, fmt.Errorf("the destination answered %d", resp.StatusCode)
}

// remoteWebhookError is a delivery failure said in words the user can act
// on. The transport's own message embeds the full URL (whose path or query
// may hold a credential) and resolver details, so only the cause is kept;
// errors.Is still sees it.
type remoteWebhookError struct {
	msg   string
	cause error
}

func (e *remoteWebhookError) Error() string { return e.msg }
func (e *remoteWebhookError) Unwrap() error { return e.cause }

func plainWebhookError(err error) error {
	var dnsErr *net.DNSError
	var certErr *tls.CertificateVerificationError
	var netErr net.Error
	msg := "could not connect"
	switch {
	case errors.Is(err, errRemoteWebhookBlocked):
		msg = "refused: the address is not public (loopback, private, link-local or metadata)"
	case errors.Is(err, errRemoteWebhookRedirect):
		msg = "it answered with a redirect, which moa does not follow: use the final URL"
	case errors.As(err, &dnsErr):
		msg = "the host name was not found"
	case errors.As(err, &certErr):
		msg = "its TLS certificate is not valid"
	case errors.Is(err, syscall.ECONNREFUSED):
		msg = "the connection was refused"
	case errors.Is(err, context.Canceled):
		msg = errRemoteDeliveryCancelled.Error()
	case errors.As(err, &netErr) && netErr.Timeout():
		msg = "no answer within 10 seconds"
	}
	return &remoteWebhookError{msg: msg, cause: err}
}
