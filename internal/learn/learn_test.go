package learn

import "testing"

func TestMemNeedsSamples(t *testing.T) {
	c := New()
	k := Key("Me", "Tool", "ci.yml", "build")
	c.Add(k, 1<<30)
	c.Add(k, 1<<30)
	if _, ok := c.Mem(k); ok {
		t.Fatal("learned from 2 samples")
	}
	c.Add(k, 1<<30)
	got, ok := c.Mem(k)
	if !ok || got != (1<<30)+(1<<30)*headroomPercent/100 {
		t.Fatalf("Mem = %d, %v", got, ok)
	}
}

func TestMemIsP90WithHeadroom(t *testing.T) {
	c := New()
	k := Key("me", "tool", "ci.yml", "build")
	for i := int64(1); i <= 10; i++ {
		c.Add(k, i<<30)
	}
	got, _ := c.Mem(k)
	want := int64(9<<30) + int64(9<<30)*headroomPercent/100
	if got != want {
		t.Fatalf("Mem = %d, want %d", got, want)
	}
}

func TestMemKeepsRecentAndIgnoresUnmeasured(t *testing.T) {
	c := New()
	k := Key("me", "tool", "ci.yml", "build")
	for range Keep {
		c.Add(k, 8<<30)
	}
	for range Keep {
		c.Add(k, 1<<30)
		c.Add(k, 0)
	}
	got, _ := c.Mem(k)
	if got != (1<<30)+(1<<30)*headroomPercent/100 {
		t.Fatalf("old peaks still count: %d", got)
	}
}

func TestMemFloor(t *testing.T) {
	c := New()
	k := Key("me", "tool", "ci.yml", "wait")
	for range 3 {
		c.Add(k, 10<<20)
	}
	if got, _ := c.Mem(k); got != Floor {
		t.Fatalf("Mem = %d, want floor", got)
	}
}

func TestKeyLowercasesOwnerAndRepo(t *testing.T) {
	if Key("Me", "Tool", "CI.yml", "Build") != "me/tool/CI.yml/Build" {
		t.Fatal(Key("Me", "Tool", "CI.yml", "Build"))
	}
}

func TestCPUIsLearnedApartFromMemory(t *testing.T) {
	c := New()
	for _, p := range []int64{100, 3000, 1000} {
		c.AddCPU("k", p)
	}
	c.Add("k", 1<<30)
	if v, ok := c.CPU("k"); !ok || v != 3450 {
		t.Fatalf("cpu=%d ok=%v", v, ok)
	}
	if _, ok := c.Mem("k"); ok {
		t.Fatal("one memory peak must not count as three")
	}
	c.OlderCPU("idle", 10)
	c.OlderCPU("idle", 20)
	c.OlderCPU("idle", 30)
	if v, ok := c.CPU("idle"); !ok || v != CPUFloor {
		t.Fatalf("floor: %d %v", v, ok)
	}
}
