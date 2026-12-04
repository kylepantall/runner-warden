package scheduler

import "testing"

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
