// Package learn turns the job history into memory costs: the p90 of a job's
// recent peaks, for jobs no [[cost]] rule sizes.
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
	// Floor is the least a learned cost can be: a runner and its shell.
	Floor = 256 << 20
	// headroomPercent is added on top of the p90, so a run a little heavier
	// than the ones seen so far still fits.
	headroomPercent = 15
)

// Key names one job: owner/repo/workflow-file/job, owner and repo lowercased.
func Key(owner, repo, workflow, job string) string {
	return strings.ToLower(owner) + "/" + strings.ToLower(repo) + "/" + workflow + "/" + job
}

// Costs holds recent peak memory per job. Safe for concurrent use; nothing in
// it blocks on I/O, so the scheduler can ask it under its own lock.
type Costs struct {
	mu    sync.Mutex
	peaks map[string][]int64 // newest first
}

// New returns an empty Costs.
func New() *Costs { return &Costs{peaks: map[string][]int64{}} }

// Add records one finished run's peak; zero or negative peaks (not measured)
// are ignored.
func (c *Costs) Add(key string, peak int64) {
	if peak <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	p := append([]int64{peak}, c.peaks[key]...)
	if len(p) > Keep {
		p = p[:Keep]
	}
	c.peaks[key] = p
}

// Older records a peak older than every one recorded so far: loading history
// newest first.
func (c *Costs) Older(key string, peak int64) {
	if peak <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.peaks[key]) < Keep {
		c.peaks[key] = append(c.peaks[key], peak)
	}
}

// Mem is the learned memory cost for a job: the p90 of its recent peaks plus
// headroom, at least Floor. ok is false until the job has MinSamples peaks.
func (c *Costs) Mem(key string) (mem int64, ok bool) {
	c.mu.Lock()
	p := slices.Clone(c.peaks[key])
	c.mu.Unlock()
	if len(p) < MinSamples {
		return 0, false
	}
	slices.Sort(p)
	// Nearest-rank p90.
	i := (len(p)*90+99)/100 - 1
	v := p[max(i, 0)]
	v += v * headroomPercent / 100
	return max(v, Floor), true
}
