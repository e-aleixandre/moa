package serve

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// PreviewSettings is what Moa remembers about the Live Preview proxy between
// runs. Port is the listener's own address (127.0.0.1:Port) and follows every
// successful activation, from any browser, because it is not sensitive: it
// names nothing about who is asking. PublicURL is how a browser reaches that
// listener from its own host and is per-browser, not per-server — it is set
// only by explicit configuration (startup flags, or a value already saved by
// an older Moa) and never overwritten by what one browser derives for itself
// on activation, or a loopback address saved here would leak into every other
// browser's proposal on the next restart. Whether the proxy is RUNNING is
// never persisted either — activation is per use, in memory, so a restart
// leaves no port open until someone opens a preview again.
type PreviewSettings struct {
	PublicURL string
	Port      int
}

// PreviewStore persists PreviewSettings. Every error is reported to the caller
// and degrades the preview only: Moa itself must keep running.
type PreviewStore interface {
	Load() (PreviewSettings, error)
	Save(PreviewSettings) error
}

// globalPreviewStore keeps the settings in the user's global moa config
// (~/.config/moa/config.json), never in the repository or in a session.
type globalPreviewStore struct{}

// GlobalPreviewStore returns the PreviewStore backed by the global moa config.
func GlobalPreviewStore() PreviewStore { return globalPreviewStore{} }

func (globalPreviewStore) Load() (PreviewSettings, error) {
	cfg := core.LoadGlobalConfig()
	if cfg.Preview == nil {
		return PreviewSettings{}, nil
	}
	return PreviewSettings{PublicURL: cfg.Preview.PublicURL, Port: cfg.Preview.Port}, nil
}

func (globalPreviewStore) Save(s PreviewSettings) error {
	return core.SaveGlobalConfig(func(cfg *core.MoaConfig) {
		cfg.Preview = &core.PreviewConfig{PublicURL: s.PublicURL, Port: s.Port}
	})
}

// PreviewController owns the lifetime of the Live Preview listener.
//
// The listener is created on demand — when someone first loads a URL in the
// preview panel — and then stays up for every browser until Moa stops or the
// port changes. Closing a panel only concerns that browser: taking the port
// down with it cut the preview another device was using, and raced the next
// open. A Moa nobody previewed with still opens no extra port, and turning the
// preview on never costs a restart.
type PreviewController struct {
	moaPort      int
	allowedHosts []string
	store        PreviewStore

	// devices answers whether a paired device is still paired; the proxy
	// asks on every request so a revoked device is shut out at once.
	devices atomic.Pointer[deviceStore]

	mu         sync.Mutex
	settings   PreviewSettings
	storeErr   string
	proxy      *PreviewProxy
	server     *http.Server
	listener   net.Listener
	activePort int
	activeURL  string

	sessionMu   sync.Mutex
	sessionURLs map[string]previewSessionURL
}

// NewPreviewController loads the remembered public URL and port. A store that
// cannot be read is recorded and surfaced through the API; it never aborts
// startup, because a bad config file must not take Moa down with it.
func NewPreviewController(moaPort int, allowedHosts []string, store PreviewStore) *PreviewController {
	c := &PreviewController{moaPort: moaPort, allowedHosts: append([]string(nil), allowedHosts...), store: store}
	if store != nil {
		settings, err := store.Load()
		if err != nil {
			c.storeErr = fmt.Sprintf("could not read the saved preview settings: %v", err)
		} else {
			c.settings = settings
		}
	}
	return c
}

// Configure sets the address without opening anything. It is what the startup
// flags do: they are initial configuration, not activation, so passing them
// still costs no open port until a preview is actually used.
func (c *PreviewController) Configure(publicURL string, port int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.settings = PreviewSettings{PublicURL: strings.TrimRight(strings.TrimSpace(publicURL), "/"), Port: port}
	c.storeErr = ""
}

// SuggestedPort is the default port for the proxy listener: the port right
// above the one Moa itself serves on. It is derived rather than fixed so two
// Moa instances (8080 and 7401, say) never propose the same preview port, and
// so the user can predict it from the address they already type. It is only a
// proposal: binding is what decides, and a busy port fails loudly.
func (c *PreviewController) SuggestedPort() int {
	if c.moaPort <= 0 || c.moaPort >= 65535 {
		return 7492
	}
	return c.moaPort + 1
}

// PreviewStatus is the API view of the proxy: what is configured, and what is
// actually listening right now. "enabled" means a bound listener, never an
// intention — reporting an active listener that is not there is the one lie
// that would leave the user staring at a preview that can never load.
type PreviewStatus struct {
	Enabled       bool
	PublicURL     string
	Port          int
	SuggestedPort int
	Error         string
}

func (c *PreviewController) Status() PreviewStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	status := PreviewStatus{
		Enabled:       c.proxy != nil,
		PublicURL:     c.settings.PublicURL,
		Port:          c.settings.Port,
		SuggestedPort: c.SuggestedPort(),
		Error:         c.storeErr,
	}
	if status.Port == 0 {
		status.Port = c.SuggestedPort()
	}
	if status.Enabled {
		status.PublicURL = c.activeURL
		status.Port = c.activePort
	}
	return status
}

// Proxy returns the running proxy, or nil when the listener is down.
func (c *PreviewController) Proxy() *PreviewProxy {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.proxy
}

// Activate brings the listener up, binding synchronously so a busy port is an
// error to the caller rather than a goroutine writing to stderr. Returns the
// live proxy and whether this call is the one that started it (so a caller that
// then fails to set a target can undo exactly what it caused).
func (c *PreviewController) Activate(publicURL string, port int) (*PreviewProxy, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	publicURL = strings.TrimRight(strings.TrimSpace(publicURL), "/")
	if publicURL == "" {
		publicURL = c.settings.PublicURL
	}
	origin, err := normalizedOrigin(publicURL)
	if err != nil {
		return nil, false, errors.New("the preview address must be an absolute http(s) URL, e.g. https://your-host:7492")
	}
	if port == 0 {
		port = portFromOrigin(origin)
	}
	if port == 0 {
		port = c.settings.Port
	}
	if port == 0 {
		port = c.SuggestedPort()
	}
	if port < 1 || port > 65535 {
		return nil, false, errors.New("the preview port must be between 1 and 65535")
	}
	if port == c.moaPort {
		return nil, false, errors.New("the preview port must differ from the port Moa serves on")
	}

	if c.proxy != nil {
		// Each browser reaches the listener through its own address; only a
		// different port needs a different listener.
		if c.activePort == port {
			c.activeURL = origin
			return c.proxy, false, nil
		}
		c.stopLocked()
	}

	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, false, fmt.Errorf("port %d is not available for the preview proxy: %w", port, err)
	}
	proxy := NewPreviewProxy(origin, c.moaPort, port)
	proxy.deviceActive = c.deviceActive
	server := &http.Server{
		Handler:           proxy.ProtectedHandler(c.allowedHosts),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() { _ = server.Serve(listener) }()

	c.proxy, c.server, c.listener, c.activeURL, c.activePort = proxy, server, listener, origin, port
	c.remember(port)
	return proxy, true, nil
}

// remember persists the port a listener actually bound to, once bound, so a
// port that cannot be opened is never written back as the saved default. The
// public URL is deliberately left untouched: it is whatever each browser
// reports for itself (its own host), and one browser's — possibly
// localhost's — activation must never overwrite the address every other
// browser is proposed on the next restart. Only an explicit Configure (flags,
// or a legacy config already on disk) sets that field.
func (c *PreviewController) remember(port int) {
	next := PreviewSettings{PublicURL: c.settings.PublicURL, Port: port}
	if c.store == nil || (c.settings == next && c.storeErr == "") {
		c.settings = next
		return
	}
	c.settings = next
	if err := c.store.Save(next); err != nil {
		c.storeErr = fmt.Sprintf("could not save the preview settings: %v", err)
		return
	}
	c.storeErr = ""
}

// Deactivate tears the listener down and severs everything in flight: pending
// upstream dials, upstream requests, and any client connection (including HMR
// websocket upgrades) still parked on the listener. It is the shutdown and
// port-change path; closing one browser's panel does not get here.
func (c *PreviewController) Deactivate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopLocked()
}

// A failed activation must not close a newer listener started by another device.
func (c *PreviewController) deactivateIfCurrent(proxy *PreviewProxy) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.proxy == proxy {
		c.stopLocked()
	}
}

func (c *PreviewController) stopLocked() {
	if c.proxy == nil {
		return
	}
	// Upstream first: Close cancels every target, which ends its requests and
	// in-progress dials, so no late dial can outlive the shutdown.
	c.proxy.Close()
	// The listener is closed directly as well as through the server. Close only
	// closes listeners Serve has already registered, and Serve runs on another
	// goroutine: without this, an activate/deactivate/activate burst can leave
	// the port bound and the next activation fails with "address already in use".
	_ = c.listener.Close()
	_ = c.server.Close()
	c.proxy, c.server, c.listener, c.activeURL, c.activePort = nil, nil, nil, "", 0
}

// Close is the process-shutdown path.
func (c *PreviewController) Close() { c.Deactivate() }

func portFromOrigin(origin string) int {
	u, err := url.Parse(origin)
	if err != nil {
		return 0
	}
	if p := u.Port(); p != "" {
		var n int
		if _, err := fmt.Sscanf(p, "%d", &n); err == nil {
			return n
		}
	}
	return 0
}

// attachDevices ties every paired device's previews to its pairing: each
// request checks the device is still active, and revoking or expiring it ends
// its targets and the connections they hold.
func (c *PreviewController) attachDevices(devices *deviceStore) {
	if c == nil || devices == nil {
		return
	}
	c.devices.Store(devices)
	devices.addOnDeactivate(func(id string) error {
		if proxy := c.Proxy(); proxy != nil {
			proxy.dropDevice(id)
		}
		return nil
	})
}

func (c *PreviewController) deviceActive(id string) bool {
	devices := c.devices.Load()
	return devices != nil && devices.isActive(id)
}
