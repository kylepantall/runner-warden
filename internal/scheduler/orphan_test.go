package scheduler

import "testing"

// A held job that a runner on another lane takes must leave its old lane's
// queue; left there, it blocks that lane's queue head for good.
func TestStartedOnOtherLaneLeavesOldQueue(t *testing.T) {
	h := newHarness(t, nil)
	h.s.Drain(true) // keep the job held
	a := h.assign(lane("a", 3), h.job("a", "linux"))
	h.s.Drain(false)
	a.RunnerName = "someone-elses"
	h.s.Started(lane("a", 1).ScaleSetKey, 1, a)
	h.wait()
	h.done(lane("a", 1), a, "someone-elses", "succeeded")

	b := h.assign(lane("a", 3), h.job("a", "linux"))
	if _, ok := h.startsFor(b.JobID); !ok {
		t.Fatalf("lane 3 is stuck: no runner for %s (state %s)", b.JobID, h.state(b.JobID))
	}
}
