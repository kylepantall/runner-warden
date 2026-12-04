package daemon

import "testing"

func TestCPURate(t *testing.T) {
	for _, c := range []struct {
		cpu, secs float64
		want      int64
	}{{30, 15, 2000}, {0.75, 15, 50}, {0, 15, 0}, {-1, 15, 0}, {5, 0, 0}} {
		if got := cpuRate(c.cpu, c.secs); got != c.want {
			t.Fatalf("cpuRate(%v, %v) = %d, want %d", c.cpu, c.secs, got, c.want)
		}
	}
}
