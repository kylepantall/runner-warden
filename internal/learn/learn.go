// Package learn turns the job history into costs: the p90 of a job's recent
// peak memory and average CPU, for jobs no [[cost]] rule sizes.
package learn

import (
	"slices"
	"strings"
	"sync"
)

const (
	// Keep is how many recent peaks are kept per job.
	Keep = 20
	// MinSamples is how many peaks a job needs before its cost is learned.
	MinSamples = 3
	// Floor is the least a learned memory cost can be: a runner and its shell.
	Floor = 256 << 20
	// CPUFloor is the least a learned CPU cost can be, in millicpus.
	CPUFloor = 250
	// headroomPercent is added on top of the p90, so a run a little heavier
	// than the ones seen so far still fits.
	headroomPercent = 15
)

// Key names one job: owner/repo/workflow-file/job, owner and repo lowercased.
func Key(owner, repo, workflow, job string) string {
	return strings.ToLower(owner) + "/" + strings.ToLower(repo) + "/" + workflow + "/" + job
}

// Costs holds recent peak memory and CPU per job. Safe for concurrent use;
// nothing in it blocks on I/O, so the scheduler can ask it under its own lock.
type Costs struct {
	mu    sync.Mutex
	peaks map[string][]int64 // memory, newest first
	cpu   map[string][]int64 // millicpus, newest first
}

// New returns an empty Costs.
func New() *Costs { return &Costs{peaks: map[string][]int64{}, cpu: map[string][]int64{}} }

// Add records one finished run's peak memory; zero or negative peaks (not
// measured) are ignored.
func (c *Costs) Add(key string, peak int64) { c.add(false, key, peak) }

// Older records a peak older than every one recorded so far: loading history
// newest first.
func (c *Costs) Older(key string, peak int64) { c.older(false, key, peak) }

// AddCPU records one finished run's average CPU (millicpus). CPU is
// compressible: a burst slows neighbours down but never kills them, so the
// average, not the peak, is what a job costs.
func (c *Costs) AddCPU(key string, peak int64) { c.add(true, key, peak) }

// OlderCPU is Older for average CPU.
func (c *Costs) OlderCPU(key string, peak int64) { c.older(true, key, peak) }

// Mem is the learned memory cost for a job: the p90 of its recent peaks plus
// headroom, at least Floor. ok is false until the job has MinSamples peaks.
func (c *Costs) Mem(key string) (mem int64, ok bool) { return c.cost(false, key, Floor) }

// CPU is the learned CPU cost for a job in millicpus, like Mem, at least
// CPUFloor.
func (c *Costs) CPU(key string) (cpu int64, ok bool) { return c.cost(true, key, CPUFloor) }

// series is the memory or CPU peaks; the caller holds mu.
func (c *Costs) series(cpu bool) map[string][]int64 {
	if cpu {
		return c.cpu
	}
	return c.peaks
}

func (c *Costs) add(cpu bool, key string, peak int64) {
	if peak <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.series(cpu)
	p := append([]int64{peak}, m[key]...)
	if len(p) > Keep {
		p = p[:Keep]
	}
	m[key] = p
}

func (c *Costs) older(cpu bool, key string, peak int64) {
	if peak <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.series(cpu)
	if len(m[key]) < Keep {
		m[key] = append(m[key], peak)
	}
}

func (c *Costs) cost(cpu bool, key string, floor int64) (int64, bool) {
	c.mu.Lock()
	p := slices.Clone(c.series(cpu)[key])
	c.mu.Unlock()
	if len(p) < MinSamples {
		return 0, false
	}
	slices.Sort(p)
	// Nearest-rank p90.
	i := (len(p)*90+99)/100 - 1
	v := p[max(i, 0)]
	v += v * headroomPercent / 100
	return max(v, floor), true
}
