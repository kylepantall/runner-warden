package scheduler

import (
	"testing"

	"github.com/kylepantall/runner-warden/internal/admission"
)

func TestRuleMaxConcurrentCapsMatchingJobs(t *testing.T) {
	h := newHarness(t, func(o *Options) {
		o.Costs = []admission.Rule{{Match: "a/r/ci.yml/win*", Mem: gib, MaxConc: 1}}
	})
	j1 := h.assign(lane("a", 1), h.job("a", "win-1"))
	j2 := h.assign(lane("a", 2), h.job("a", "win-2"))
	other := h.assign(lane("a", 3), h.job("a", "linux"))
	if _, ok := h.startsFor(j1.JobID); !ok {
		t.Fatal("first matching job must start")
	}
	if _, ok := h.startsFor(j2.JobID); ok {
		t.Fatal("second matching job must wait for the rule's cap")
	}
	if _, ok := h.startsFor(other.JobID); !ok {
		t.Fatal("a job outside the rule must not wait behind it")
	}
	r1 := h.begin(lane("a", 1), j1)
	h.done(lane("a", 1), j1, r1, "succeeded")
	if _, ok := h.startsFor(j2.JobID); !ok {
		t.Fatalf("second matching job must start once the first ends (state %s)", h.state(j2.JobID))
	}
}
