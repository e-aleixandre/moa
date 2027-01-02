package unified

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"sync"
	"time"
)

const (
	// DefaultBaseURL is the pinned Grok Build unified backend origin.
	DefaultBaseURL = "https://api2.cursor.sh"
	// ClientVersion matches the verified Grok Build unified CLI header contract.
	ClientVersion = "cli-2026.08.11"
)

var (
	machineIDOnce sync.Once
	machineIDVal  string
)

func stableMachineID() string {
	machineIDOnce.Do(func() {
		host, _ := os.Hostname()
		seed := fmt.Sprintf("moa:%s:%d:%s:%s", host, os.Getuid(), runtime.GOOS, runtime.GOARCH)
		sum := sha256.Sum256([]byte(seed))
		machineIDVal = hex.EncodeToString(sum[:])
	})
	return machineIDVal
}

// ComputeChecksum reproduces getRequestHeadersExceptAccessToken's x-cursor-checksum:
// 6 big-endian bytes of floor(nowMs/1e6), obfuscated with a rolling XOR starting
// at 165, base64-encoded and concatenated with the 64-hex machine ID.
func ComputeChecksum(now time.Time, machineID string) string {
	ks := uint64(now.UnixMilli() / 1_000_000)
	b := []byte{
		byte(ks >> 40),
		byte(ks >> 32),
		byte(ks >> 24),
		byte(ks >> 16),
		byte(ks >> 8),
		byte(ks),
	}
	var last byte = 165
	for i := range b {
		b[i] = (b[i] ^ last) + byte(i)
		last = b[i]
	}
	return base64.StdEncoding.EncodeToString(b) + machineID
}

func clientArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x64"
	default:
		return runtime.GOARCH
	}
}

func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// SetHeaders applies the verified Connect-RPC headers for api2.cursor.sh.
// Data-plane calls authenticate with Authorization: Bearer only (no DPoP header).
func SetHeaders(h http.Header, token string, teamID int64, streaming bool) {
	h.Set("Authorization", "Bearer "+token)
	h.Set("Connect-Protocol-Version", "1")
	if streaming {
		h.Set("Content-Type", "application/connect+proto")
		h.Set("x-cursor-streaming", "true")
	} else {
		h.Set("Content-Type", "application/proto")
	}
	h.Set("x-cursor-client-version", ClientVersion)
	h.Set("x-cursor-client-type", "cli")
	h.Set("x-cursor-client-os", runtime.GOOS)
	h.Set("x-cursor-client-arch", clientArch())
	h.Set("x-cursor-client-device-type", "desktop")
	h.Set("x-cursor-checksum", ComputeChecksum(time.Now(), stableMachineID()))
	h.Set("x-request-id", newRequestID())
	h.Set("x-ghost-mode", "true")
	if teamID > 0 {
		h.Set("x-cursor-team-id", strconv.FormatInt(teamID, 10))
	}
}
