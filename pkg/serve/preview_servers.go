package serve

import (
	"bufio"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// previewServer is a TCP listener on this machine that Live Preview could
// open: what the panel offers before the user types an address.
type previewServer struct {
	Port    int    `json:"port"`
	URL     string `json:"url"`
	Address string `json:"address"`
	Process string `json:"process,omitempty"`

	inode string
}

// previewProbeTimeout is how long a listener has to answer. A dev server may be
// compiling its first page, so silence keeps it in the list.
const previewProbeTimeout = 700 * time.Millisecond

// previewProbeRetry is when a listener that did not answer as HTTP is asked
// again: what it fronts may have been starting. One that did is never asked
// twice.
const previewProbeRetry = time.Minute

// handlePreviewServers lists loopback and wildcard listening ports from /proc,
// without the ones that turn out not to speak HTTP. Moa's own listeners
// (including the port the request came in on), tailscaled and privileged ports
// are left out.
func handlePreviewServers(c *PreviewController) http.HandlerFunc {
	probe := newPreviewProbe()
	return func(w http.ResponseWriter, r *http.Request) {
		if runtime.GOOS != "linux" {
			writeJSON(w, http.StatusOK, map[string]any{"supported": false, "servers": []previewServer{}})
			return
		}
		servers := listPreviewServers("/proc", os.Getpid(), previewServersExcluded(r, c))
		writeJSON(w, http.StatusOK, map[string]any{"supported": true, "servers": probe.filter(servers)})
	}
}

// previewServersExcluded are Moa's own ports: where it serves, the preview
// listener, and the port this request arrived on — Moa's public face behind
// a tailscale serve front such as :8443.
func previewServersExcluded(r *http.Request, c *PreviewController) map[int]bool {
	exclude := map[int]bool{}
	if _, port, err := net.SplitHostPort(r.Host); err == nil {
		if n, err := strconv.Atoi(port); err == nil {
			exclude[n] = true
		}
	}
	if c != nil {
		status := c.Status()
		exclude[c.moaPort] = true
		exclude[status.Port] = true
	}
	return exclude
}

// notWebProcesses are never asked: they would only log the request as an attack
// or a broken client.
var notWebProcesses = map[string]bool{
	"postgres": true, "redis-server": true, "valkey-server": true, "mysqld": true, "mariadbd": true,
	"mongod": true, "memcached": true, "sshd": true,
}

// previewProbe tells the listeners that speak HTTP from databases and the like,
// and remembers it by socket, so refreshing the list does not ask again.
type previewProbe struct {
	client *http.Client
	now    func() time.Time

	mu    sync.Mutex
	known map[string]probeResult // by socket inode
}

type probeResult struct {
	show  bool
	until time.Time // zero: for as long as the socket lives
}

func newPreviewProbe() *previewProbe {
	return &previewProbe{
		client: &http.Client{
			Timeout:       previewProbeTimeout,
			Transport:     &http.Transport{DisableKeepAlives: true},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		now: time.Now,
	}
}

// filter asks the listeners it does not know yet, all at once, and leaves out
// the ones that are not HTTP. The lock is held while they answer, so two panels
// opening together ask once.
func (p *previewProbe) filter(servers []previewServer) []previewServer {
	p.mu.Lock()
	defer p.mu.Unlock()
	results := make([]probeResult, len(servers))
	var wg sync.WaitGroup
	for i, s := range servers {
		if notWebProcesses[s.Process] {
			continue
		}
		if known, ok := p.known[s.inode]; ok && (known.until.IsZero() || p.now().Before(known.until)) {
			results[i] = known
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = p.ask(s.URL)
		}()
	}
	wg.Wait()
	p.known = make(map[string]probeResult, len(servers))
	out := make([]previewServer, 0, len(servers))
	for i, s := range servers {
		p.known[s.inode] = results[i]
		if results[i].show {
			out = append(out, s)
		}
	}
	return out
}

// ask sends one HEAD. Any HTTP answer will do, an error or an API's included;
// only a listener that hangs up or replies in another protocol is left out.
func (p *previewProbe) ask(url string) probeResult {
	res, err := p.client.Head(url + "/")
	if err == nil {
		_ = res.Body.Close()
		return probeResult{show: true}
	}
	var netErr net.Error
	return probeResult{show: errors.As(err, &netErr) && netErr.Timeout(), until: p.now().Add(previewProbeRetry)}
}

type procListener struct {
	ip    net.IP
	port  int
	inode string
}

func listPreviewServers(procRoot string, ownPID int, exclude map[int]bool) []previewServer {
	var listeners []procListener
	for _, name := range []string{"tcp", "tcp6"} {
		listeners = append(listeners, readProcListeners(filepath.Join(procRoot, "net", name))...)
	}
	inodes := map[string]bool{}
	for _, l := range listeners {
		inodes[l.inode] = true
	}
	owners := socketOwners(procRoot, inodes)

	byPort := map[int]previewServer{}
	rank := map[int]int{}
	for _, l := range listeners {
		if l.port < 1024 || exclude[l.port] {
			continue
		}
		owner := owners[l.inode]
		if owner.pid == ownPID || owner.name == "tailscaled" {
			continue
		}
		// Only loopback and wildcard listeners: a dev server binds one of
		// those. A listener on one specific address is something else — the
		// 100.x ports of tailscale serve speak only HTTPS and answer http://
		// with 400.
		var u string
		var r int
		switch {
		case l.ip.IsUnspecified() || l.ip.To4() != nil && l.ip.IsLoopback():
			u, r = "http://127.0.0.1:"+strconv.Itoa(l.port), 0
		case l.ip.IsLoopback():
			// An IPv6-only loopback listener (Vite on Node 18+): localhost
			// resolves to ::1 as well, 127.0.0.1 would be refused.
			u, r = "http://localhost:"+strconv.Itoa(l.port), 1
		default:
			continue
		}
		if prev, ok := byPort[l.port]; ok && rank[l.port] <= r {
			if prev.Process == "" && owner.name != "" {
				prev.Process = owner.name
				byPort[l.port] = prev
			}
			continue
		}
		rank[l.port] = r
		byPort[l.port] = previewServer{Port: l.port, URL: u, Address: net.JoinHostPort(l.ip.String(), strconv.Itoa(l.port)), Process: owner.name, inode: l.inode}
	}
	out := make([]previewServer, 0, len(byPort))
	for _, s := range byPort {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Port < out[j].Port })
	return out
}

// readProcListeners parses /proc/net/tcp{,6} for sockets in LISTEN state.
func readProcListeners(path string) []procListener {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	var out []procListener
	scanner := bufio.NewScanner(f)
	scanner.Scan() // header
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 10 || fields[3] != "0A" {
			continue
		}
		addr, portHex, ok := strings.Cut(fields[1], ":")
		if !ok {
			continue
		}
		port, err := strconv.ParseUint(portHex, 16, 16)
		if err != nil {
			continue
		}
		ip := parseProcIP(addr)
		if ip == nil {
			continue
		}
		out = append(out, procListener{ip: ip, port: int(port), inode: fields[9]})
	}
	return out
}

// parseProcIP decodes the kernel's hex address: 32-bit words in host (little
// endian on every platform Moa runs on) byte order.
func parseProcIP(s string) net.IP {
	raw, err := hex.DecodeString(s)
	if err != nil || (len(raw) != 4 && len(raw) != 16) {
		return nil
	}
	ip := make(net.IP, len(raw))
	for i := 0; i < len(raw); i += 4 {
		ip[i], ip[i+1], ip[i+2], ip[i+3] = raw[i+3], raw[i+2], raw[i+1], raw[i]
	}
	if len(ip) == 16 {
		if v4 := ip.To4(); v4 != nil && !ip.IsUnspecified() {
			return v4
		}
	}
	return ip
}

type socketOwner struct {
	pid  int
	name string
}

// socketOwners maps socket inodes to the process holding them. Processes of
// other users are unreadable and simply stay unnamed. It stops as soon as
// every wanted inode is found.
func socketOwners(procRoot string, wanted map[string]bool) map[string]socketOwner {
	out := map[string]socketOwner{}
	if len(wanted) == 0 {
		return out
	}
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return out
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		fdDir := filepath.Join(procRoot, e.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		var name string
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil || !strings.HasPrefix(link, "socket:[") {
				continue
			}
			inode := strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")
			if !wanted[inode] {
				continue
			}
			if _, done := out[inode]; done {
				continue
			}
			if name == "" {
				comm, _ := os.ReadFile(filepath.Join(procRoot, e.Name(), "comm"))
				name = strings.TrimSpace(string(comm))
			}
			out[inode] = socketOwner{pid: pid, name: name}
		}
		if len(out) == len(wanted) {
			break
		}
	}
	return out
}
