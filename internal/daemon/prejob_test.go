package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/kylepantall/runner-warden/internal/core"
	"github.com/kylepantall/runner-warden/internal/scheduler"
)

// One "not alive" sample before a runner takes its job must not reap it; a
// second one in a row does. A runner with a job is reaped at the first.
func TestRunnerWaitingForJobNeedsTwoDeadSamples(t *testing.T) {
	b := &fakeBackend{alive: false}
	d := testDaemon(t, b, &fakeAPI{})
	lane := scheduler.LaneKey{ScaleSetKey: core.ScaleSetKey{OS: core.Linux}, Lane: 1}
	rr := &runnerRec{name: rGood, lane: lane, started: time.Now()}
	d.runners[rGood] = rr
	ctx := context.Background()

	d.check(ctx, rr)
	if rr.killed {
		t.Fatal("one bad sample before the job must not reap the runner")
	}
	b.alive = true
	d.check(ctx, rr)
	if rr.notAlive != 0 {
		t.Fatal("an alive sample resets the count")
	}
	b.alive = false
	d.check(ctx, rr)
	d.check(ctx, rr)
	if !rr.killed {
		t.Fatal("two bad samples in a row reap the runner")
	}

	busy := &runnerRec{name: rGood2, lane: lane, started: time.Now(), jobAt: time.Now()}
	d.runners[rGood2] = busy
	d.check(ctx, busy)
	if !busy.killed {
		t.Fatal("a runner with a job is reaped at the first bad sample")
	}
}
