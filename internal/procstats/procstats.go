// Package procstats reports CPU and memory usage of the current process.
package procstats

import (
	"runtime"
	"sync"
	"time"
)

type Snapshot struct {
	CPUPercent    float64 `json:"cpuPercent"`
	HeapAllocMB   float64 `json:"heapAllocMb"`
	SysMB         float64 `json:"sysMb"`
	NumGoroutine  int     `json:"numGoroutine"`
	NumCPU        int     `json:"numCpu"`
	UptimeSeconds int64   `json:"uptimeSeconds"`
}

// Sampler computes CPU percent from the delta in process CPU time between
// successive Snapshot calls. Percent is normalized to all cores (100 = one core busy).
type Sampler struct {
	mu       sync.Mutex
	started  time.Time
	lastWall time.Time
	lastCPU  time.Duration
	lastPct  float64
}

func NewSampler() *Sampler {
	now := time.Now()
	cpu, _ := cpuTime()
	return &Sampler{started: now, lastWall: now, lastCPU: cpu}
}

func (s *Sampler) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	if cpu, err := cpuTime(); err == nil {
		wall := now.Sub(s.lastWall)
		// Only recompute if enough wall time passed to avoid noisy spikes from rapid polling.
		if wall >= 200*time.Millisecond {
			s.lastPct = float64(cpu-s.lastCPU) / float64(wall) * 100
			if s.lastPct < 0 {
				s.lastPct = 0
			}
			s.lastWall = now
			s.lastCPU = cpu
		}
	}

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return Snapshot{
		CPUPercent:    s.lastPct,
		HeapAllocMB:   float64(ms.HeapAlloc) / (1 << 20),
		SysMB:         float64(ms.Sys) / (1 << 20),
		NumGoroutine:  runtime.NumGoroutine(),
		NumCPU:        runtime.NumCPU(),
		UptimeSeconds: int64(now.Sub(s.started).Seconds()),
	}
}
