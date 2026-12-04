package scheduler

import (
	"testing"

	"github.com/kylepantall/runner-warden/internal/admission"
)

// A learned cost replaces the default; a rule's memory beats both.
func TestLearnedMemSizesJobsNoRuleCovers(t *testing.T) {
	asked := map[string]string{}
	h := newHarness(t, func(o *Options) {
		o.Budget = 20 * gib
		costRules(heavy("ruled", 5*gib))(o)
		o.LearnedMem = func(owner, repo, workflow, job string) (int64, bool) {
			asked[job] = owner + "/" + repo + "/" + workflow
			switch job {
			case "android", "ruled":
				return 7 * gib, true
			}
			return 0, false
		}
	})
	android := h.assign(lane("a", 1), h.job("a", "android"))
	ruled := h.assign(lane("a", 2), h.job("a", "ruled"))
	plain := h.assign(lane("a", 3), h.job("a", "plain"))
	for _, c := range []struct {
		id   string
		want int64
	}{{android.JobID, 7 * gib}, {ruled.JobID, 5 * gib}, {plain.JobID, 1 * gib}} {
		g, ok := h.startsFor(c.id)
		if !ok {
			t.Fatalf("%s not started", c.id)
		}
		if g.MemBytes < c.want || g.MemBytes > c.want+gib/2 {
			t.Fatalf("%s reserved %d, want about %d", c.id, g.MemBytes, c.want)
		}
	}
	if asked["android"] != "a/r/ci.yml" {
		t.Fatalf("asked with %q", asked["android"])
	}
}

// Learned CPU replaces the default, is capped at the budget, and a rule's CPU
// beats it.
func TestLearnedCPUSizesJobsNoRuleCovers(t *testing.T) {
	h := newHarness(t, func(o *Options) {
		o.Budget, o.CPUBudget, o.DefaultJobCPU = 20*gib, 8000, 2000
		o.Costs = []admission.Rule{{Match: "*/*/*/ruled", CPU: 3000}}
		o.LearnedCPU = func(_, _, _, job string) (int64, bool) {
			switch job {
			case "guards", "ruled":
				return 300, true
			case "hog":
				return 32000, true
			}
			return 0, false
		}
	})
	for i, c := range []struct {
		job  string
		want int64
	}{{"guards", 300}, {"ruled", 3000}, {"plain", 2000}, {"hog", 8000}} {
		j := h.assign(lane("a", i+1), h.job("a", c.job))
		for _, l := range h.s.Snapshot().Lanes {
			for _, js := range l.Jobs {
				if js.JobID == j.JobID && js.CPU != c.want {
					t.Fatalf("%s: cpu=%d want %d", c.job, js.CPU, c.want)
				}
			}
		}
	}
}
