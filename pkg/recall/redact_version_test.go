package recall

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
)

// rulesFingerprint pins the redaction rules to redactorVersion. A changed
// rule must bump the version, or existing shards keep text the new rules
// would have redacted (and prefix searches can still probe it).
func rulesFingerprint() string {
	var b strings.Builder
	for _, r := range secretRules {
		fmt.Fprintf(&b, "%s|%d|%s|%v\n", r.re.String(), r.group, strings.Join(r.hints, ","), r.accept != nil)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}

func TestRedactorVersionTracksTheRules(t *testing.T) {
	pinned := map[int]string{2: "b7be64471b51ebd3"}
	got := rulesFingerprint()
	if pinned[redactorVersion] != got {
		t.Fatalf("the redaction rules changed (fingerprint %s): bump redactorVersion and pin the new fingerprint here", got)
	}
}
