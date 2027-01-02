package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/e-aleixandre/moa/pkg/auth"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/provider/acp"
	"github.com/e-aleixandre/moa/pkg/provider/antigravity"
	"github.com/e-aleixandre/moa/pkg/provider/openai"
	"github.com/e-aleixandre/moa/pkg/push"
	"github.com/e-aleixandre/moa/pkg/recall"
	"github.com/e-aleixandre/moa/pkg/release"
	"github.com/e-aleixandre/moa/pkg/serve"
	"github.com/e-aleixandre/moa/pkg/usage"
)

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	port := fs.Int("port", 8080, "HTTP port")
	host := fs.String("host", "127.0.0.1", "Bind address (use 0.0.0.0 for remote access)")
	modelFlag := fs.String("model", "sonnet", "Default model for new sessions")
	allowedHosts := fs.String("allowed-hosts", "", "Comma-separated extra Host names accepted by the anti DNS-rebinding check (localhost and IP literals are always allowed; e.g. a Tailscale MagicDNS name)")
	previewPort := fs.Int("preview-port", 0, "Initial local port for the Live Preview proxy (0 = decide when the preview is first used)")
	previewPublicURL := fs.String("preview-public-url", "", "Legacy fallback public URL for API clients; the web UI derives the address from each browser's host")
	tokenFlag := fs.String("token", "", "Shared secret for opt-in auth. When set, requests must present a valid session cookie or ?token=<secret> in the URL (which sets the cookie). Overrides MOA_SERVE_TOKEN.")
	automationTokenFlag := fs.String("automation-token", "", "Shared secret enabling the Automation API (POST /api/automation/runs), presented as 'Authorization: Bearer <secret>'. Separate from --token; without it the automation routes do not exist. Overrides MOA_AUTOMATION_TOKEN.")
	pprofAddr := fs.String("pprof-addr", "", "Loopback IP:port for an isolated runtime pprof server (e.g. 127.0.0.1:6060 or [::1]:6060; disabled when empty)")
	_ = fs.Parse(args)

	if _, err := validatePprofAddr(*pprofAddr); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	// Token: flag wins over env.
	token := *tokenFlag
	if token == "" {
		token = os.Getenv("MOA_SERVE_TOKEN")
	}
	automationToken := *automationTokenFlag
	if automationToken == "" {
		automationToken = os.Getenv("MOA_AUTOMATION_TOKEN")
	}

	if *host != "127.0.0.1" && *host != "localhost" && *host != "::1" {
		if token == "" {
			fmt.Fprintf(os.Stderr, "⚠️  WARNING: Binding to %s with NO authentication.\n", *host)
			fmt.Fprintf(os.Stderr, "   Anyone with network access can control agents.\n")
			fmt.Fprintf(os.Stderr, "   Use --token, a reverse proxy + auth, or Tailscale, for remote access.\n\n")
		} else {
			fmt.Fprintf(os.Stderr, "🔒 Binding to %s with token authentication enabled.\n", *host)
			fmt.Fprintf(os.Stderr, "   Visit http://%s:%d/?token=<secret> once to set the session cookie.\n\n", *host, *port)
		}
	}

	if err := core.ValidateModelSpec(*modelFlag); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	defaultModel, defaultDaybreak, _ := core.ResolveModelDaybreak(*modelFlag)
	authStore := auth.NewStore("")
	daybreakCatalog := newDaybreakCatalogs(authStore)

	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: cannot get working directory: %v\n", err)
		os.Exit(1)
	}
	moaCfg := core.LoadMoaConfig(cwd)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	// Dictation: the ChatGPT plan first (OAuth "openai" login), the billed API
	// key only as a fallback. The key is "openai-transcribe" or an "openai"
	// API key; without an OAuth login the key is used directly, as before.
	var apiKeyTranscriber core.Transcriber
	if cred, ok := authStore.Get("openai-transcribe"); ok && cred.Key != "" {
		apiKeyTranscriber = openai.New(cred.Key)
	} else if apiKey, isOAuth, err := authStore.GetAPIKey("openai"); err == nil && apiKey != "" && !isOAuth {
		apiKeyTranscriber = openai.New(apiKey)
	}
	transcriber := apiKeyTranscriber
	if authStore.CredentialKind("openai") == "oauth" {
		// ResolveSnapshot refreshes through the auth store, which serialises
		// rotation with every other user of the credential.
		plan := openai.NewPlanTranscriber(func(ctx context.Context) (string, string, error) {
			snap, err := authStore.ResolveSnapshot(ctx, "openai")
			if err != nil {
				return "", "", err
			}
			if snap.Kind != "oauth" {
				return "", "", fmt.Errorf("openai login is not a ChatGPT plan")
			}
			return snap.Token, snap.AccountID, nil
		})
		transcriber = &core.FallbackTranscriber{Primary: plan, Fallback: apiKeyTranscriber}
	}

	// Web Push (optional): VAPID keys + subscription store live in the moa
	// config dir. Any failure degrades gracefully — serve runs without push.
	// An unresolvable config dir disables push instead of dropping key files
	// into whatever directory serve happened to be started from.
	pushStore, pushDispatcher := buildPush(core.ConfigDir())
	pushNative := buildNativePush(core.ConfigDir(), moaCfg.PushRelayURL, "push_native.json")
	// Incoming calls: the same relay, a separate destination per device.
	var pushVoIP *push.NativeSender
	if pushNative != nil {
		pushVoIP = buildNativePush(core.ConfigDir(), moaCfg.PushRelayURL, "push_voip.json")
	}

	// The per-project transcript index behind the recall tool. It only reads
	// the session files and runs beside the sessions, never in their turns.
	var recallSvc *recall.Service
	if sessionsDir, codebasesDir := core.ConfigSubdir("sessions"), core.ConfigSubdir("codebases"); sessionsDir != "" && codebasesDir != "" {
		recallSvc = recall.New(recall.Config{SessionsDir: sessionsDir, CodebasesDir: codebasesDir})
		recallSvc.Start(ctx)
		defer recallSvc.Close()
	}

	// Remote MCP control server: only when the global config turns it on
	// (a project config cannot), on a listener of its own. Built before the
	// manager so the sessions it resumes at startup are wired to the watches.
	remoteMCP, err := serve.NewRemoteMCP(moaCfg.RemoteMCP, core.ConfigDir())
	if err != nil {
		fmt.Fprintf(os.Stderr, "⚠️  Remote MCP disabled: %v\n", err)
		remoteMCP = nil
	}
	mgr := serve.NewManager(ctx, serve.ManagerConfig{
		ProviderFactory: func(model core.Model) (core.Provider, error) {
			build, err := buildProvider(model, authStore)
			if err != nil {
				return nil, err
			}
			return build.Provider, nil
		},
		PlanSearchers:          newPlanSearchers(authStore, nil),
		Transcriber:            transcriber,
		UsagePoller:            newAnthropicUsagePoller(authStore, nil),
		PushStore:              pushStore,
		PushDispatcher:         pushDispatcher,
		PushNative:             pushNative,
		PushVoIP:               pushVoIP,
		DefaultModel:           defaultModel,
		DefaultDaybreak:        defaultDaybreak,
		DaybreakCatalog:        daybreakCatalog.Snapshot,
		WorkspaceRoot:          cwd,
		MoaCfg:                 moaCfg,
		AuxiliaryModelResolver: auxiliaryModelResolver(authStore),
		// Read on every compaction, not captured once: changing compact_model in
		// Settings must take effect without restarting live sessions.
		CompactSummarizer: compactSummarizerResolver(authStore, func(m core.Model) (core.Provider, error) {
			build, err := buildProvider(m, authStore)
			if err != nil {
				return nil, err
			}
			return build.Provider, nil
		}, func() string { return core.GetCompactModel(core.LoadGlobalConfig()) }),
		ProviderCredentialAvailable: func(provider string) bool {
			return completionConfigured(authStore, provider)
		},
		ReleaseInfo:        release.Info{Version: version, Commit: commit, Date: date},
		UpdateChecker:      release.NewChecker(release.Info{Version: version, Commit: commit, Date: date}),
		UpdateCheckEnabled: core.IsUpdateCheckEnabled(moaCfg),
		Recall:             recallSvc,
		RemoteMCP:          remoteMCP,
	})
	// Every ACP agent (Antigravity and the ones in acp_agents) runs in the
	// session's directory, follows its permission mode and gets moa's tools.
	antigravity.Default(version)
	for _, p := range acp.Providers() {
		p.CWD = func(sessionID string) string {
			if sess, ok := mgr.Get(sessionID); ok {
				return sess.CWD
			}
			return ""
		}
		p.FullAccess = mgr.FullAccess
		p.SessionSetup = mgr.ACPSessionSetup
	}
	// Agents configured since the last run list their models in the
	// selector without waiting for a first session on them.
	go acp.Discover(ctx)

	// Settings → Providers administers the same live store every provider
	// request resolves from, so a saved login applies on the next request.
	providerLogins := auth.NewProviderLoginManager(ctx, authStore)

	// serve speaks plain HTTP (the security boundary is Tailscale), so the auth
	// cookie is not forced Secure: it becomes Secure per request when the
	// browser arrived over TLS, directly or through a loopback proxy.
	//
	// The preview proxy is NOT started here. moa serve is a long-lived process
	// running several agent sessions at once, so needing a restart to turn the
	// preview on is unacceptable: the controller binds a port only when someone
	// opens a preview, and releases it when they close it. The flags remain the
	// initial configuration; the web UI derives the public address per browser.
	preview := serve.NewPreviewController(*port, splitCSV(*allowedHosts), serve.GlobalPreviewStore())
	if *previewPort != 0 || *previewPublicURL != "" {
		preview.Configure(*previewPublicURL, *previewPort)
	}
	srv := serve.NewServer(mgr,
		serve.WithRemoteMCP(remoteMCP),
		serve.WithAllowedHosts(splitCSV(*allowedHosts)),
		serve.WithAuthToken(token, false),
		serve.WithAutomationToken(automationToken),
		serve.WithDeviceAuthentication(),
		serve.WithPreviewController(preview),
		serve.WithProviderCredentials(authStore, providerLogins),
		serve.WithVoiceCalls(serve.VoiceCallOptions{Backend: newVoiceBackendFactory(authStore, nil)}),
		serve.WithRealtimeClientSecretBroker(func() (string, bool) {
			// Priority:
			//  1) dedicated OpenAI API key ("openai-transcribe" slot, shared
			//     with Whisper STT — both are auxiliary features that need a
			//     plain OpenAI API key). Kept separate from the main "openai"
			//     credential so the agent can stay on an OpenAI OAuth
			//     subscription: OAuth cannot mint Realtime client secrets, and
			//     putting a plain OPENAI_API_KEY in the environment would
			//     otherwise divert every agent call to paid API billing.
			if cred, ok := authStore.Get("openai-transcribe"); ok && cred.Type == "api_key" && cred.Key != "" {
				return cred.Key, true
			}
			//  2) OPENAI_API_KEY env / main "openai" credential, but only when
			//     it is an API key (never an OAuth token).
			if key := os.Getenv("OPENAI_API_KEY"); key != "" {
				return key, !auth.IsOAuthToken(key)
			}
			credential, ok := authStore.Get("openai")
			return credential.Key, ok && credential.Type == "api_key" && credential.Key != ""
		}, nil),
	)

	addr := fmt.Sprintf("%s:%d", *host, *port)
	fmt.Printf("moa serve listening on http://%s\n", addr)

	// ReadHeaderTimeout and IdleTimeout bound slow-header and idle keep-alive
	// connections. We deliberately leave ReadTimeout/WriteTimeout unset: a global
	// write deadline would sever long-lived WebSocket connections. Per-message WS
	// write deadlines live in pkg/serve/ws.go instead.
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = httpServer.Shutdown(shutdownCtx)
		preview.Close()
		providerLogins.Close()
	}()

	if remoteMCP != nil {
		fmt.Printf("moa remote MCP listening on http://%s (only /mcp, /oauth/*, /.well-known/*)\n", remoteMCP.Addr())
		go func() {
			if err := remoteMCP.ListenAndServe(ctx); err != nil {
				fmt.Fprintf(os.Stderr, "⚠️  Remote MCP stopped: %v\n", err)
			}
		}()
	}

	if *pprofAddr != "" {
		boundPprof, err := startPprofServer(ctx, *pprofAddr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: pprof: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("moa pprof listening on http://%s/debug/pprof/\n", boundPprof)
	}

	if err := httpServer.ListenAndServe(); err != http.ErrServerClosed {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	// HTTP is down; synchronously flush every session to disk before exiting so a
	// turn that finished just before shutdown is not lost with the async
	// RunEnded→TreeSynced→save chain.
	mgr.Shutdown()
}

// splitCSV splits a comma-separated flag value into trimmed, non-empty items.
func splitCSV(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// pushSubscriber is the VAPID JWT "sub" claim — a contact for the push service
// to reach the app operator. Pass a BARE email (or an https: URL): webpush-go
// prepends "mailto:" itself for non-https values, so a "mailto:" prefix here
// would produce an invalid "mailto:mailto:…" sub and Apple rejects it with
// BadJwtToken.
const pushSubscriber = "moa@ourown.studio"

// buildPush loads (or generates) the VAPID key pair and subscription store from
// the config dir and returns a store + dispatcher. On any error it logs and
// returns (nil, nil) so serve keeps running without Web Push.
func buildPush(cfgDir string) (*push.Store, *push.Dispatcher) {
	if cfgDir == "" {
		fmt.Fprintln(os.Stderr, "⚠️  Web Push disabled: cannot resolve the moa config directory")
		return nil, nil
	}
	vapid, err := push.LoadOrGenerateVAPID(filepath.Join(cfgDir, "vapid.json"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "⚠️  Web Push disabled: %v\n", err)
		return nil, nil
	}
	store, err := push.NewStore(filepath.Join(cfgDir, "push_subscriptions.json"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "⚠️  Web Push disabled: %v\n", err)
		return nil, nil
	}
	return store, push.NewDispatcher(store, vapid, pushSubscriber)
}

// buildNativePush opens the native push registrations and the sender to the
// configured relay. On any error it logs and returns nil: serve runs without
// native push, and Web Push is unaffected.
func buildNativePush(cfgDir, relayURL, file string) *push.NativeSender {
	if cfgDir == "" {
		fmt.Fprintln(os.Stderr, "⚠️  Native push disabled: cannot resolve the moa config directory")
		return nil
	}
	if relayURL == "" {
		relayURL = push.DefaultRelayURL
	}
	relay, err := push.NormalizeRelayURL(relayURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "⚠️  Native push disabled: push_relay_url: %v\n", err)
		return nil
	}
	store, err := push.NewNativeStore(filepath.Join(cfgDir, file))
	if err != nil {
		fmt.Fprintf(os.Stderr, "⚠️  Native push disabled: %v\n", err)
		return nil
	}
	return push.NewNativeSender(store, relay)
}

// errUsageTokenExpired signals the poller that an OAuth credential exists but
// its access token has expired. We surface it as a transient error (not "no
// token") so the poller keeps serving the last good snapshot; a real API call
// renews the token on demand. Crucially, we never refresh from here — that would
// rotate the shared refresh token from a read-only widget.
var errUsageTokenExpired = errors.New("oauth token expired")

// newAnthropicUsagePoller builds a plan-usage poller backed by the auth store.
// It stays inert unless an Anthropic OAuth (Claude subscription) credential is
// present — a plain API key has no plan usage to report. It reads the token
// without triggering a refresh (see auth.Store.PeekOAuthToken).
//
// Stored plan sign-ins are polled one by one, and only when a client asks:
// the widget reads the account being spent, Providers reads them all. client
// is the HTTP client of the polls (nil for the default).
func newAnthropicUsagePoller(authStore *auth.Store, client *http.Client) *usage.MultiPoller {
	anthropic := usage.NewPollerWithClient(func(context.Context) (string, bool, error) {
		token, isOAuth, valid := authStore.PeekOAuthToken("anthropic")
		if !isOAuth {
			return "", false, nil // no Claude subscription credential → inert
		}
		if !valid {
			return "", false, errUsageTokenExpired
		}
		return token, true, nil
	}, client)
	// An API key selects xAI's developer product, whose consumer plan
	// quota is unrelated and must never be displayed.
	credential, storedXAIAPIKey := authStore.Get("xai")
	storedXAIAPIKey = storedXAIAPIKey && credential.Type == "api_key" && credential.Key != ""
	xaiAPIKey := os.Getenv("XAI_API_KEY") != "" || storedXAIAPIKey
	xaiPoller := usage.NewProviderPoller(func(context.Context) (string, bool, error) {
		if xaiAPIKey {
			return "", false, nil
		}
		token, isOAuth, valid := authStore.PeekOAuthToken("xai")
		if !isOAuth {
			return "", false, nil
		}
		if !valid {
			return "", false, errUsageTokenExpired
		}
		return token, true, nil
	}, func(ctx context.Context, httpClient *http.Client, token string) (*usage.Snapshot, error) {
		if snap, err := authStore.PeekSnapshot("xai"); err == nil && snap.Credential.IsXAIUnified() {
			return usage.FetchXAIUnified(ctx, httpClient, token, snap.Credential.TeamID)
		}
		return usage.FetchXAI(ctx, httpClient, token)
	})
	multi := &usage.MultiPoller{Pollers: map[string]*usage.Poller{"anthropic": anthropic, "xai": xaiPoller}}
	// Gemini's quota comes from `agy usage --json`, read on demand when the
	// user opens Usage or Settings → Providers and cached for 2 minutes. A
	// client leaving does not abort the read, and missing agy returns
	// ErrNotInstalled cleanly even if agy is installed later without restarting.
	multi.OnDemand = map[string]*usage.Poller{"antigravity": usage.NewProviderPollerWithInterval(
		func(context.Context) (string, bool, error) { return "", true, nil },
		func(ctx context.Context, _ *http.Client, _ string) (*usage.Snapshot, error) {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			return antigravity.ReadUsage(ctx)
		}, 2*time.Minute)}
	multi.Accounts = &usage.AccountPollers{New: func(generation string) *usage.Poller {
		return usage.NewPollerWithClient(func(context.Context) (string, bool, error) {
			token, found, valid := authStore.PeekAnthropicAccountToken(generation)
			switch {
			case !found:
				return "", false, nil // the account left the chain
			case !valid:
				return "", false, errUsageTokenExpired
			}
			return token, true, nil
		}, client)
	}}
	multi.ServingAccount = func() (string, int, bool) {
		account, ok := authStore.ServingAnthropicAccount(time.Now())
		return account.Generation, account.Position, ok
	}
	if xaiAPIKey {
		multi.StaticStatus = map[string]usage.ProviderStatus{"xai": {AuthKind: "api_key", Reason: "plan_unsupported"}}
	}
	// Meta has no usage endpoint Moa can poll: the only known subscription
	// snapshot rides the key-mint response. Report the credential kind so the
	// UI states it plainly instead of showing a pending widget forever.
	if kind := authStore.CredentialKind("meta"); kind != "" {
		if multi.StaticStatus == nil {
			multi.StaticStatus = map[string]usage.ProviderStatus{}
		}
		multi.StaticStatus["meta"] = usage.ProviderStatus{AuthKind: kind, Reason: "plan_unsupported"}
	}
	return multi
}
