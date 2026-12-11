package serve

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"github.com/e-aleixandre/moa/pkg/core"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func hmacSum(key []byte, parts ...string) []byte {
	m := hmac.New(sha256.New, key)
	for _, p := range parts {
		m.Write([]byte(p))
	}
	return m.Sum(nil)
}

func TestRemoteWebhookSignatureModeValidation(t *testing.T) {
	for in, want := range map[string]string{"": "moa", "moa": "moa", " GitHub ": "github", "standard": "standard", "bearer": "bearer"} {
		if got, err := normalizeRemoteSignature(in); err != nil || got != want {
			t.Fatalf("%q: %q %v", in, got, err)
		}
	}
	env := newRemoteMCPEnv(t, newMockProvider(simpleResponseHandler("ok")))
	add := func(m map[string]any) (int, string) {
		m["url"] = "https://hooks.example.com/"
		status, body := env.ownerAPI(t, "POST", "/api/remote-mcp/webhooks", m)
		return status, string(body)
	}
	if status, body := add(map[string]any{"secret": "k", "signature": "hmac"}); status != http.StatusBadRequest || !strings.Contains(body, `"moa", "github", "standard" or "bearer"`) {
		t.Fatalf("invalid mode: %d %s", status, body)
	}
	if status, body := add(map[string]any{"secret": "k", "signature": "bearer", "headers": map[string]string{"authorization": "Bearer x"}}); status != http.StatusBadRequest || !strings.Contains(body, "Authorization") {
		t.Fatalf("bearer + Authorization header: %d %s", status, body)
	}
	if status, body := add(map[string]any{"secret": "whsec_***", "signature": "standard"}); status != http.StatusBadRequest || !strings.Contains(body, "whsec_") {
		t.Fatalf("bad whsec_: %d %s", status, body)
	}
	// Without a secret there is nothing to collide with.
	if status, body := add(map[string]any{"signature": "bearer", "headers": map[string]string{"Authorization": "Bearer x"}}); status != http.StatusCreated {
		t.Fatalf("no secret: %d %s", status, body)
	}
}

func TestRemoteWebhookDeliversEachSignatureMode(t *testing.T) {
	fastWebhookRetries(t)
	rawKey := []byte("0123456789abcdef0123456789abcdef")
	whsec := "whsec_" + base64.StdEncoding.EncodeToString(rawKey)
	cases := []struct {
		name, mode, secret string
		check              func(t *testing.T, d sinkDelivery)
	}{
		{"default is moa", "", "s3cret", func(t *testing.T, d sinkDelivery) {
			verifySignature(t, "s3cret", d)
			for _, h := range []string{"X-Hub-Signature-256", "Webhook-Signature", "Authorization"} {
				if d.header.Get(h) != "" {
					t.Fatalf("%s sent in moa mode", h)
				}
			}
		}},
		{"moa", "moa", "s3cret", func(t *testing.T, d sinkDelivery) { verifySignature(t, "s3cret", d) }},
		{"github", "github", "s3cret", func(t *testing.T, d sinkDelivery) {
			want := "sha256=" + hex.EncodeToString(hmacSum([]byte("s3cret"), string(d.body)))
			if got := d.header.Get("X-Hub-Signature-256"); got != want {
				t.Fatalf("got %q want %q", got, want)
			}
			if d.header.Get("X-Moa-Signature") != "" || d.header.Get("Authorization") != "" {
				t.Fatalf("extra auth headers: %v", d.header)
			}
		}},
		{"standard raw secret", "standard", "plain-secret", func(t *testing.T, d sinkDelivery) {
			verifyStandard(t, []byte("plain-secret"), d)
		}},
		{"standard whsec_", "standard", whsec, func(t *testing.T, d sinkDelivery) { verifyStandard(t, rawKey, d) }},
		{"bearer", "bearer", "tok-123", func(t *testing.T, d sinkDelivery) {
			if got := d.header.Get("Authorization"); got != "Bearer tok-123" {
				t.Fatalf("Authorization %q", got)
			}
			if d.header.Get("X-Moa-Signature") != "" || d.header.Get("X-Hub-Signature-256") != "" {
				t.Fatalf("signature headers sent in bearer mode: %v", d.header)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env, sink := newWatchEnv(t, newMockProvider(simpleResponseHandler("ok")))
			hook, err := env.rm.watches.addWebhook(remoteWebhookInput{URL: sink.srv.URL, Secret: tc.secret, Signature: tc.mode}, remoteIdentity{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := env.rm.watches.test(context.Background(), "", hook.ID, ""); err != nil {
				t.Fatal(err)
			}
			pollUntil(t, 5*time.Second, "delivery", func() bool { return len(sink.deliveries()) == 1 })
			tc.check(t, sink.deliveries()[0])
		})
	}
}

func verifyStandard(t *testing.T, key []byte, d sinkDelivery) {
	t.Helper()
	id, ts, sig := d.header.Get("webhook-id"), d.header.Get("webhook-timestamp"), d.header.Get("webhook-signature")
	if id == "" || ts == "" || id != d.header.Get("X-Moa-Delivery") {
		t.Fatalf("standard headers: %v", d.header)
	}
	want := "v1," + base64.StdEncoding.EncodeToString(hmacSum(key, id+"."+ts+".", string(d.body)))
	if sig != want {
		t.Fatalf("webhook-signature %q want %q", sig, want)
	}
	if d.header.Get("X-Moa-Signature") != "" {
		t.Fatal("X-Moa-Signature sent in standard mode")
	}
}

func TestRemoteWebhookNoSecretSendsNoAuthWhateverTheMode(t *testing.T) {
	for _, mode := range []string{"moa", "github", "standard", "bearer"} {
		env, sink := newWatchEnv(t, newMockProvider(simpleResponseHandler("ok")))
		hook, err := env.rm.watches.addWebhook(remoteWebhookInput{URL: sink.srv.URL, Signature: mode}, remoteIdentity{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := env.rm.watches.test(context.Background(), "", hook.ID, ""); err != nil {
			t.Fatal(err)
		}
		pollUntil(t, 5*time.Second, "delivery", func() bool { return len(sink.deliveries()) == 1 })
		h := sink.deliveries()[0].header
		for _, name := range []string{"X-Moa-Signature", "X-Hub-Signature-256", "Webhook-Id", "Webhook-Signature", "Webhook-Timestamp", "Authorization"} {
			if h.Get(name) != "" {
				t.Fatalf("%s: %s sent without a secret", mode, name)
			}
		}
	}
}

func TestRemoteWebhookSignaturePersistsViewsAndLegacyFilesStayMoa(t *testing.T) {
	env := newRemoteMCPEnv(t, newMockProvider(simpleResponseHandler("ok")))
	hook, err := env.rm.watches.addWebhook(remoteWebhookInput{URL: "https://hooks.example.com/", Secret: "topsecret-xyz", Signature: "github"}, remoteIdentity{})
	if err != nil {
		t.Fatal(err)
	}
	if hook.Signature != "github" {
		t.Fatalf("view: %+v", hook)
	}
	reopened, err := NewRemoteMCP(&core.RemoteMCPConfig{Enabled: true}, env.dir)
	if err != nil {
		t.Fatal(err)
	}
	hooks, _ := reopened.watches.views()
	if len(hooks) != 1 || hooks[0].Signature != "github" || !hooks[0].Signed {
		t.Fatalf("after reopen: %+v", hooks)
	}
	if got := reopened.watches.state.Webhooks[0].target().Signature; got != "github" {
		t.Fatalf("target signature %q", got)
	}
	_, list := env.ownerAPI(t, "GET", "/api/remote-mcp", nil)
	if strings.Contains(string(list), "topsecret-xyz") || !strings.Contains(string(list), `"signature":"github"`) {
		t.Fatalf("listing: %s", list)
	}

	// A file written before the field existed loads as "moa".
	path := filepath.Join(env.dir, remoteWatchFile)
	raw, _ := os.ReadFile(path)
	legacy := strings.Replace(string(raw), `"signature": "github",`, "", 1)
	legacy = strings.Replace(legacy, `"signature":"github",`, "", 1)
	if legacy == string(raw) {
		t.Fatalf("no signature field in %s", raw)
	}
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	old, err := NewRemoteMCP(&core.RemoteMCPConfig{Enabled: true}, env.dir)
	if err != nil {
		t.Fatal(err)
	}
	hooks, _ = old.watches.views()
	if len(hooks) != 1 || hooks[0].Signature != "moa" {
		t.Fatalf("legacy file: %+v", hooks)
	}
	tgt := old.watches.state.Webhooks[0].target()
	h := http.Header{}
	signRemoteWebhook(h, tgt, "1", "evt_1", []byte("{}"))
	if h.Get("X-Moa-Signature") == "" {
		t.Fatalf("a legacy webhook must keep X-Moa-Signature: %v", h)
	}
}

func TestStandardWebhookIDFallback(t *testing.T) {
	if got := standardWebhookID("evt_Ab-9_"); got != "evt_Ab-9_" {
		t.Fatal(got)
	}
	if got := standardWebhookID("a b.c"); !strings.HasPrefix(got, "msg_") {
		t.Fatal(got)
	}
}

// Through the MCP tool: signature is accepted, a bad one is a tool error, and
// neither the secret nor the headers leak in any answer.
func TestRemoteWatchToolSignatureAndNoLeak(t *testing.T) {
	env, _ := newWatchEnv(t, newMockProvider(simpleResponseHandler("ok")))
	_, token := env.createToken(t, "Grok Bot")
	cs := env.client(t, token)
	if text, isErr := callTool(t, cs, "watch", map[string]any{"action": "add_webhook", "url": "https://hooks.example.com/", "secret": "leak-me-not", "signature": "nope"}); !isErr || !strings.Contains(text, "signature must be") || strings.Contains(text, "leak-me-not") {
		t.Fatalf("bad mode: %v %s", isErr, text)
	}
	out := mustTool(t, cs, "watch", map[string]any{"action": "add_webhook", "url": "https://hooks.example.com/", "secret": "leak-me-not", "signature": "bearer"})
	list := mustTool(t, cs, "watch", map[string]any{"action": "list"})
	for _, s := range []string{out, list} {
		if strings.Contains(s, "leak-me-not") || !strings.Contains(s, `"signature":"bearer"`) && !strings.Contains(s, `"signature": "bearer"`) {
			t.Fatalf("answer: %s", s)
		}
	}
}
