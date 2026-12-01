package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/Mohith26/redline/internal/judge"
	"github.com/Mohith26/redline/internal/traffic"
)

// TestAggLagUnavailableFailsClosed: with no lag source, every tick reports
// full lag and measured=false, so the judge gate cannot silently pass.
func TestAggLagUnavailableFailsClosed(t *testing.T) {
	start := time.Unix(0, 0)
	a := NewAggregator(start, 100, nil)
	a.RecordOffered(start, start)
	a.Rotate(start.Add(time.Second))
	tk := a.AllTicks()[0]
	if tk.ScheduleLagMeasured || tk.ScheduleLagPct != 1 {
		t.Fatalf("unavailable lag: measured=%v pct=%v, want false/1", tk.ScheduleLagMeasured, tk.ScheduleLagPct)
	}
}

// TestAggLagCountsLateSends: samples sent later than the threshold count as late.
func TestAggLagCountsLateSends(t *testing.T) {
	start := time.Unix(0, 0)
	a := NewAggregator(start, 100, FixedLagThreshold(time.Millisecond))
	for i := 0; i < 90; i++ {
		s := start.Add(time.Duration(i) * 10 * time.Millisecond)
		a.RecordOffered(s, s.Add(100*time.Microsecond))
	}
	for i := 90; i < 100; i++ {
		s := start.Add(time.Duration(i) * 10 * time.Millisecond)
		a.RecordOffered(s, s.Add(5*time.Millisecond))
	}
	a.Rotate(start.Add(time.Second))
	tk := a.AllTicks()[0]
	if !tk.ScheduleLagMeasured || tk.ScheduledArrivals != 100 || tk.LateArrivals != 10 {
		t.Fatalf("got measured=%v sched=%d late=%d", tk.ScheduleLagMeasured, tk.ScheduledArrivals, tk.LateArrivals)
	}
	if tk.ScheduleLagPct != 0.1 {
		t.Fatalf("pct=%v want 0.1", tk.ScheduleLagPct)
	}
}

// TestAggLagCountsStalledBacklog: a sender stuck on an arrival scheduled
// early in the second produces late ticks even though it sent nothing.
func TestAggLagCountsStalledBacklog(t *testing.T) {
	start := time.Now().Add(-2 * time.Second)
	a := NewAggregator(start, 100, FixedLagThreshold(10*time.Millisecond))
	cursor := start.Add(100 * time.Millisecond)
	a.Pending = func() (time.Time, bool) { return cursor, true }
	a.RecordOffered(start, start)
	a.Rotate(start.Add(time.Second))
	tk := a.AllTicks()[0]
	// 900 ms of backlog at a 10 ms inter-arrival: about 90 unsent arrivals.
	if tk.LateArrivals < 80 || tk.ScheduleLagPct < 0.9 {
		t.Fatalf("stalled sender not flagged: late=%d pct=%v", tk.LateArrivals, tk.ScheduleLagPct)
	}
}

func runLagScenario(t *testing.T, rate float64, dur time.Duration, beforeSend func()) []judge.Tick {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer srv.Close()
	rl, err := OpenRecordLog(filepath.Join(t.TempDir(), "rec.bin"))
	if err != nil {
		t.Fatal(err)
	}
	defer rl.Close()
	s := &traffic.Scenario{
		Target:       srv.URL,
		Duration:     dur,
		Rate:         traffic.RateSchedule{Kind: "constant", Start: rate},
		Mix:          traffic.Mix{Routes: []traffic.Route{{Method: "GET", Path: "/ping", Weight: 1}}},
		ClientRetry:  traffic.ClientRetry{Max: 0, Backoff: "none", TimeoutMS: 1000},
		SLOMs:        500,
		ArrivalSeed:  7,
		TemplateSeed: 8,
		Users:        10,
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	r, err := NewRunner(s, rl)
	if err != nil {
		t.Fatal(err)
	}
	r.beforeSend = beforeSend
	ctx, cancel := context.WithTimeout(context.Background(), dur+10*time.Second)
	defer cancel()
	if err := r.Run(ctx); err != nil {
		t.Fatal(err)
	}
	var out []judge.Tick
	for i, tk := range r.Agg.AllTicks() {
		if !tk.ScheduleLagMeasured {
			t.Fatalf("tick %d: lag not measured", i)
		}
		t.Logf("tick %d offered=%.0f sched=%d late=%d lag=%.3f", i, tk.OfferedRPS, tk.ScheduledArrivals, tk.LateArrivals, tk.ScheduleLagPct)
		out = append(out, judge.Tick{T: float64(i), OfferedRPS: tk.OfferedRPS, CompletedRPS: tk.CompletedRPS,
			Goodput: tk.Goodput2xxInSLO, P99MS: tk.P99MS, ScheduleLagPct: tk.ScheduleLagPct, ReplicasUp: 1})
	}
	return out
}

// TestSlowSenderTripsJudgeLagGate: a sender artificially slowed to about
// 200 sends/s against a 1000 RPS schedule must report heavy schedule lag
// and make the judge return INCONCLUSIVE (Section 8.2).
func TestSlowSenderTripsJudgeLagGate(t *testing.T) {
	if testing.Short() {
		t.Skip("real-time test: needs a quiet host; run `make test-realtime`")
	}
	if testing.Short() {
		t.Skip("slow")
	}
	ticks := runLagScenario(t, 1000, 4*time.Second, func() { time.Sleep(5 * time.Millisecond) })
	var maxLag float64
	for _, tk := range ticks[:len(ticks)-1] {
		if tk.ScheduleLagPct > maxLag {
			maxLag = tk.ScheduleLagPct
		}
	}
	if maxLag < 0.5 {
		t.Fatalf("slowed sender max lag %.3f, want >= 0.5", maxLag)
	}
	p := judge.Protocol{WarmupEnd: 0, BaselineEnd: 2, VulnerableEnd: 2, TriggerEnd: 3, RecoveryEnd: 4, LoadMultiplier: 1}
	v := judge.Classify(&judge.Timeseries{Ticks: ticks}, p, judge.DefaultThresholds())
	if v.Class != judge.Inconclusive {
		t.Fatalf("judge class %s (lag max %.3f), want INCONCLUSIVE", v.Class, v.Metrics.GeneratorLagMax)
	}
}

// fullTickLag summarizes ScheduleLagPct over full ticks (the last tick is
// partial): mean, median, min, and count.
func fullTickLag(ticks []judge.Tick) (mean, median, mn float64, n int) {
	var v []float64
	for _, tk := range ticks[:len(ticks)-1] {
		v = append(v, tk.ScheduleLagPct)
	}
	n = len(v)
	if n == 0 {
		return 0, 0, 0, 0
	}
	sort.Float64s(v)
	for _, x := range v {
		mean += x
	}
	return mean / float64(n), v[n/2], v[0], n
}

// TestHealthySenderPassesLagGate: the same generator with no artificial
// delay, at 100 RPS for 10 s, is not reported as lagging: the median full
// tick is under the judge's 2% gate and the mean stays under 5% (a loaded
// host can stall the whole process for a tick or two, which the measurement
// rightly counts; the median ignores those isolated stalls). The same rate
// with a slowed sender is separated from it by at least 10x.
func TestHealthySenderPassesLagGate(t *testing.T) {
	if testing.Short() {
		t.Skip("real-time test: needs a quiet host; run `make test-realtime`")
	}
	if testing.Short() {
		t.Skip("slow")
	}
	mean, median, _, n := fullTickLag(runLagScenario(t, 100, 10*time.Second, nil))
	t.Logf("healthy: mean lag %.4f, median tick %.4f over %d ticks", mean, median, n)
	if n < 9 || median > 0.02 || mean > 0.05 {
		t.Fatalf("healthy lag mean %.4f median %.4f over %d ticks; want median <= 0.02, mean <= 0.05, >= 9 ticks", mean, median, n)
	}
	// Slowed to about 20 sends/s against a 100 RPS schedule.
	_, _, slowMin, _ := fullTickLag(runLagScenario(t, 100, 3*time.Second, func() { time.Sleep(50 * time.Millisecond) }))
	t.Logf("slowed sender min tick lag %.4f", slowMin)
	if slowMin < 0.5 || slowMin < 10*mean {
		t.Fatalf("slowed sender (min tick lag %.4f) not separated from healthy (mean %.4f) by 10x", slowMin, mean)
	}
}
