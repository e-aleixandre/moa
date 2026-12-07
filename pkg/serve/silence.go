package serve

import (
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
)

// silenceThreshold is how long a running session may emit nothing before it is
// reported as silent. Long silent commands (a full test suite, a big build)
// routinely take 20 minutes, so this is deliberately above that: the report is
// a prompt to look, not a verdict.
const silenceThreshold = 30 * time.Minute

// subscribeSilence stamps the session's last sign of progress. Events that only
// report bookkeeping — cache keep-alive, rate limits, config and MCP changes —
// are not progress and would mask a run that has stopped moving.
func (m *Manager) subscribeSilence(sess *ManagedSession) {
	sess.lastEventNanos.Store(time.Now().UnixNano())
	sess.pushUnsubs = append(sess.pushUnsubs, sess.runtime.Bus.SubscribeAll(func(event any) {
		switch event.(type) {
		case bus.KeepAliveUsage, bus.KeepAliveUpdated, bus.CacheUsageUpdated,
			bus.RateLimitUpdated, bus.ConfigChanged, bus.MCPChanged, bus.TreeSynced:
			return
		}
		sess.lastEventNanos.Store(time.Now().UnixNano())
	}))
}

// silentSince returns the time of the last progress of a session whose run has
// been quiet for silenceThreshold, or zero. A session that waits on the user
// (permission, question, password) or whose background jobs are still alive is
// not silent: it is waiting or working elsewhere.
func (s *ManagedSession) silentSince(info SessionInfo, now time.Time) time.Time {
	nanos := s.lastEventNanos.Load()
	// A quota or provider wait can last hours by design: the run is parked, not stuck.
	if nanos == 0 || info.State != StateRunning || info.BackgroundJobs > 0 ||
		info.PendingID != "" || len(info.PendingSecretIDs) > 0 ||
		info.ProviderExecution.Phase == "provider_wait" {
		return time.Time{}
	}
	last := time.Unix(0, nanos)
	if now.Sub(last) < silenceThreshold {
		return time.Time{}
	}
	return last
}
