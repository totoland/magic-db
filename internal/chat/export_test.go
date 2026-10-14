package chat

import "time"

// setIdle overrides the watchdog thresholds for tests.
func setIdle(notice, abort time.Duration) {
	IdleNotice, IdleAbort = notice, abort
}
