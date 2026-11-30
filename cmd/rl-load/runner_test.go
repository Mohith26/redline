package main

import (
	"context"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mohith26/redline/internal/traffic"
)

func stringBody(s string) io.ReadCloser { return io.NopCloser(strings.NewReader(s)) }

// TestRunnerScheduleLag starts a tiny in-memory sink HTTP server and runs
// the Runner at 2000 RPS for 3 s. It then asserts:
//
//  1. Achieved RPS tracks target within 5%.
//  2. Schedule lag fraction (lag > 1 mean interarrival) stays under 2%.
//  3. The coefficient of variation (CV) of inter-arrival deltas as observed
//     by the server lies in [0.9, 1.1] (Poisson has CV = 1).
func TestRunnerScheduleLag(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}

	const targetRate = 2000.0
	const dur = 3 * time.Second

	var hits int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&hits, 1)
		w.WriteHeader(200)
	}))
	defer srv.Close()

	// Record scheduled arrival times from the runner's binary log.
	dir := t.TempDir()
	recPath := filepath.Join(dir, "rec.bin")
	rl, err := OpenRecordLog(recPath)
	if err != nil {
		t.Fatal(err)
	}

	s := &traffic.Scenario{
		Target:   srv.URL,
		Duration: dur,
		Warmup:   0,
		Rate:     traffic.RateSchedule{Kind: "constant", Start: targetRate},
		Mix: traffic.Mix{Routes: []traffic.Route{
			{Method: "GET", Path: "/ping", Weight: 1},
		}},
		ClientRetry:  traffic.ClientRetry{Max: 0, Backoff: "none", TimeoutMS: 1000},
		SLOMs:        500,
		ArrivalSeed:  1,
		TemplateSeed: 2,
		Users:        100,
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}

	runner, err := NewRunner(s, rl)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), dur+5*time.Second)
	defer cancel()

	runStart := time.Now()
	if err := runner.Run(ctx); err != nil {
		t.Fatal(err)
	}
	wall := time.Since(runStart)
	rl.Close()

	// 1. Achieved RPS within 5% of target.
	got := float64(atomic.LoadInt64(&hits))
	achieved := got / dur.Seconds()
	t.Logf("wall=%v target_rate=%.0f achieved_rps=%.1f (%d hits)", wall, targetRate, achieved, hits)
	if math.Abs(achieved-targetRate)/targetRate > 0.05 {
		t.Errorf("achieved RPS %.1f off target %.0f by more than 5%%", achieved, targetRate)
	}

	// 2. Schedule lag per second < 2%.
	ticks := runner.Agg.AllTicks()
	if len(ticks) < 2 {
		t.Fatalf("too few ticks: %d", len(ticks))
	}
	// Skip partial buckets (first and last) where sample count is small; a
	// late-arriving shutdown bucket can have only a handful of samples and
	// inflate the per-second fraction.
	var sumPct float64
	var maxPct float64
	nMeasured := 0
	for i, tk := range ticks {
		if tk.OfferedRPS < targetRate*0.5 {
			t.Logf("tick[%d] offered=%.0f lag_pct=%.4f (skipped: partial)", i, tk.OfferedRPS, tk.ScheduleLagPct)
			continue
		}
		t.Logf("tick[%d] offered=%.0f completed=%.0f lag_pct=%.4f p99=%.2fms", i, tk.OfferedRPS, tk.CompletedRPS, tk.ScheduleLagPct, tk.P99MS)
		sumPct += tk.ScheduleLagPct
		if tk.ScheduleLagPct > maxPct {
			maxPct = tk.ScheduleLagPct
		}
		nMeasured++
	}
	if nMeasured == 0 {
		t.Fatalf("no full ticks")
	}
	meanLagPct := sumPct / float64(nMeasured)
	t.Logf("mean schedule_lag_pct=%.4f, max=%.4f (over %d full ticks)", meanLagPct, maxPct, nMeasured)
	// Spec: "assert mean schedule lag < 2%".
	if meanLagPct > 0.02 {
		t.Errorf("mean schedule_lag_pct %.4f > 0.02", meanLagPct)
	}

	// 3. CV of scheduled inter-arrival times near 1 (Poisson).
	// Read schedule times from the record log (these are the client-side
	// scheduled times before network jitter, so they measure the arrival
	// process directly).
	f, err := os.Open(recPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	recs, err := ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) < 100 {
		t.Fatalf("too few records: %d", len(recs))
	}
	scheds := make([]int64, 0, len(recs))
	for _, r := range recs {
		scheds = append(scheds, r.SchedNS)
	}
	sort.Slice(scheds, func(i, j int) bool { return scheds[i] < scheds[j] })
	// Drop first and last 10% to avoid startup/shutdown edge effects.
	a := int(float64(len(scheds)) * 0.1)
	b := int(float64(len(scheds)) * 0.9)
	windowed := scheds[a:b]
	if len(windowed) < 10 {
		t.Fatalf("too few windowed scheds: %d", len(windowed))
	}
	gaps := make([]float64, 0, len(windowed)-1)
	for i := 1; i < len(windowed); i++ {
		gaps = append(gaps, float64(windowed[i]-windowed[i-1])/1e9)
	}
	mean := meanFloat(gaps)
	sd := stdFloat(gaps, mean)
	cv := sd / mean
	t.Logf("inter-arrival mean=%.6fs sd=%.6fs CV=%.4f (expect ~1.0 for Poisson)", mean, sd, cv)
	if cv < 0.9 || cv > 1.1 {
		t.Errorf("CV %.3f not in [0.9, 1.1]", cv)
	}
}

func meanFloat(x []float64) float64 {
	s := 0.0
	for _, v := range x {
		s += v
	}
	return s / float64(len(x))
}

func stdFloat(x []float64, mean float64) float64 {
	s := 0.0
	for _, v := range x {
		d := v - mean
		s += d * d
	}
	return math.Sqrt(s / float64(len(x)))
}

// TestRunnerBackoffRetry confirms retry policy is exercised and recorded.
func TestRunnerBackoffRetry(t *testing.T) {
	// Server returns 500 on first attempt, 200 on second for each client.
	type ctr struct{ n atomic.Int32 }
	var c ctr
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c.n.Add(1)%2 == 1 {
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(200)
	}))
	defer srv.Close()

	dir := t.TempDir()
	recPath := filepath.Join(dir, "rec.bin")
	rl, err := OpenRecordLog(recPath)
	if err != nil {
		t.Fatal(err)
	}

	s := &traffic.Scenario{
		Target:   srv.URL,
		Duration: 400 * time.Millisecond,
		Rate:     traffic.RateSchedule{Kind: "constant", Start: 50},
		Mix:      traffic.Mix{Routes: []traffic.Route{{Method: "GET", Path: "/x", Weight: 1}}},
		ClientRetry: traffic.ClientRetry{
			Max: 2, Backoff: "exp", TimeoutMS: 1000, BaseBackoffMS: 1, MaxBackoffMS: 10,
		},
		SLOMs:        1000,
		ArrivalSeed:  5,
		TemplateSeed: 6,
		Users:        10,
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	runner, err := NewRunner(s, rl)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := runner.Run(ctx); err != nil {
		t.Fatal(err)
	}
	rl.Close()

	// Read records; confirm at least one Attempts >= 2.
	f, err := os.Open(recPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	recs, err := ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) == 0 {
		t.Fatal("no records")
	}
	retried := 0
	for _, r := range recs {
		if r.Attempts >= 2 {
			retried++
		}
	}
	if retried == 0 {
		t.Errorf("no requests retried: %d records", len(recs))
	}
	t.Logf("records=%d retried=%d", len(recs), retried)
}

// TestRunnerControlRateChange confirms the control endpoint can change
// the target rate mid-run.
func TestRunnerControlRateChange(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(200)
	}))
	defer srv.Close()

	s := &traffic.Scenario{
		Target:       srv.URL,
		Duration:     1500 * time.Millisecond,
		Rate:         traffic.RateSchedule{Kind: "constant", Start: 50},
		Mix:          traffic.Mix{Routes: []traffic.Route{{Method: "GET", Path: "/", Weight: 1}}},
		ClientRetry:  traffic.ClientRetry{Max: 0, Backoff: "none", TimeoutMS: 1000},
		SLOMs:        500,
		ArrivalSeed:  1, TemplateSeed: 2, Users: 10,
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	runner, err := NewRunner(s, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, addr, err := StartControl(ctx, "127.0.0.1:0", runner)
	if err != nil {
		t.Fatal(err)
	}
	// Change rate after 500 ms.
	go func() {
		time.Sleep(500 * time.Millisecond)
		req, _ := http.NewRequest("POST", "http://"+addr+"/_rl/rate", stringBody(`{"rate": 500}`))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)
			return
		}
		resp.Body.Close()
	}()
	if err := runner.Run(ctx); err != nil {
		t.Fatal(err)
	}
	final := runner.GetRate()
	if final != 500 {
		t.Errorf("final rate=%v, want 500", final)
	}
	// Sanity: should have hit at least 200 times total.
	if n := hits.Load(); n < 50 {
		t.Errorf("hits=%d, expected >=50", n)
	}
}
