//go:build windows

package procstats

import (
	"syscall"
	"time"
)

// cpuTime returns total user+kernel CPU time consumed by this process.
func cpuTime() (time.Duration, error) {
	h, err := syscall.GetCurrentProcess()
	if err != nil {
		return 0, err
	}
	var creation, exit, kernel, user syscall.Filetime
	if err := syscall.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return 0, err
	}
	// Filetime is in 100ns units.
	return time.Duration(kernel.Nanoseconds() + user.Nanoseconds()), nil
}
