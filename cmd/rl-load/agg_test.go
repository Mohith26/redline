package main

import (
	"math"
	"testing"
	"time"
)

func TestAggBasic(t *testing.T) {
	start := time.Unix(0, 0)
	a := NewAggregator(start, 100, FixedLagThreshold(time.Millisecond))
	// 10 offered at t=0, 8 completed, 7 within SLO.
	t0 := start
	for i := 0; i < 10; i++ {
		a.RecordOffered(t0, t0)
	}
	for i := 0; i < 7; i++ {
		a.RecordCompleted(t0, 50, 200, "")
	}
	a.RecordCompleted(t0, 150, 200, "") // 2xx but not within SLO
	// rotate into second 1
	a.Rotate(start.Add(time.Second))
	ticks := a.AllTicks()
	if len(ticks) != 1 {
		t.Fatalf("ticks=%d, want 1", len(ticks))
	}
	tk := ticks[0]
	if tk.OfferedRPS != 10 {
		t.Errorf("offered=%v", tk.OfferedRPS)
	}
	if tk.CompletedRPS != 8 {
		t.Errorf("completed=%v", tk.CompletedRPS)
	}
	// 7 within SLO out of 8 completed = 0.875.
	if math.Abs(tk.Goodput2xxInSLO-0.875) > 1e-9 {
		t.Errorf("goodput=%v, want 0.875", tk.Goodput2xxInSLO)
	}
}

func TestAggPercentiles(t *testing.T) {
	start := time.Unix(0, 0)
	a := NewAggregator(start, 1000, FixedLagThreshold(time.Millisecond))
	for i := 1; i <= 100; i++ {
		a.RecordCompleted(start, float64(i), 200, "")
	}
	a.Rotate(start.Add(time.Second))
	tk := a.AllTicks()[0]
	// p50 should be 50, p95 95, p99 99.
	if tk.P50MS != 50 {
		t.Errorf("p50=%v, want 50", tk.P50MS)
	}
	if tk.P95MS != 95 {
		t.Errorf("p95=%v, want 95", tk.P95MS)
	}
	if tk.P99MS != 99 {
		t.Errorf("p99=%v, want 99", tk.P99MS)
	}
}

func TestAggRetriesCounter(t *testing.T) {
	start := time.Unix(0, 0)
	a := NewAggregator(start, 1000, FixedLagThreshold(time.Millisecond))
	a.RetryStarted()
	a.RetryStarted()
	a.Rotate(start.Add(time.Second))
	tk := a.AllTicks()[0]
	if tk.RetriesInFlight != 2 {
		t.Errorf("retries_in_flight=%d", tk.RetriesInFlight)
	}
	a.RetryFinished()
	a.Rotate(start.Add(2 * time.Second))
	tk2 := a.AllTicks()[1]
	if tk2.RetriesInFlight != 1 {
		t.Errorf("retries_in_flight=%d", tk2.RetriesInFlight)
	}
}

func TestAggErrorsByClass(t *testing.T) {
	start := time.Unix(0, 0)
	a := NewAggregator(start, 100, FixedLagThreshold(time.Millisecond))
	a.RecordCompleted(start, 5, 500, "5xx")
	a.RecordCompleted(start, 5, 0, "timeout")
	a.RecordCompleted(start, 5, 0, "timeout")
	a.Rotate(start.Add(time.Second))
	tk := a.AllTicks()[0]
	if tk.ErrorsByClass["5xx"] != 1 {
		t.Errorf("5xx=%d", tk.ErrorsByClass["5xx"])
	}
	if tk.ErrorsByClass["timeout"] != 2 {
		t.Errorf("timeout=%d", tk.ErrorsByClass["timeout"])
	}
}

func TestPercentileIdx(t *testing.T) {
	cases := []struct {
		n    int
		p    float64
		want int
	}{
		{100, 0.5, 49}, // ceil(50)-1 = 49
		{100, 0.95, 94},
		{100, 0.99, 98},
		{1, 0.5, 0},
		{0, 0.5, 0},
	}
	for _, c := range cases {
		if got := percentileIdx(c.n, c.p); got != c.want {
			t.Errorf("percentileIdx(%d,%g)=%d, want %d", c.n, c.p, got, c.want)
		}
	}
}
