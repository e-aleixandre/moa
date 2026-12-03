package serve

import "time"

// Pacing of the sessions woken after a restart. Vars so tests can shorten them.
var (
	restartWakeDelay    = 5 * time.Second
	restartWakeInterval = 15 * time.Second
)

type restartLedger struct{}

func (l *restartLedger) abandon() {}
