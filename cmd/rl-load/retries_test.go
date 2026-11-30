package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/Mohith26/redline/internal/traffic"
)

func runRetryScenario(t *testing.T, retryMax int) (mid []int, final int64) {
	t.Helper()
	// Every attempt takes 200 ms and fails with 503, so with backoff "none"
	// retries are never sleeping: the old gauge (backoff sleeps only) read 0.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		w.WriteHeader(503)
	}))
	defer srv.Close()
	rl, err := OpenRecordLog(filepath.Join(t.TempDir(), "r.bin"))
	if err != nil {
		t.Fatal(err)
	}
	defer rl.Close()
	s := &traffic.Scenario{
		Target: srv.URL, Duration: 3 * time.Second,
		Rate:        traffic.RateSchedule{Kind: "constant", Start: 50},
		Mix:         traffic.Mix{Routes: []traffic.Route{{Method: "GET", Path: "/", Weight: 1}}},
		ClientRetry: traffic.ClientRetry{Max: retryMax, Backoff: "none", TimeoutMS: 2000},
		SLOMs:       500, ArrivalSeed: 3, TemplateSeed: 4, Users: 10,
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	r, err := NewRunner(s, rl)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	r.Run(ctx)
	for i, tk := range r.Agg.AllTicks() {
		if i >= 1 && i <= 2 {
			mid = append(mid, tk.RetriesInFlight)
		}
	}
	return mid, r.Agg.retries.Load()
}

// TestRetriesInFlightCountsActiveRetryAttempts: at 50 RPS with 3 retries of
// 200 ms each (no backoff), about 50 x 0.6 = 30 retry attempts are in flight
// at any moment once the pipeline fills; with retries off the gauge is 0;
// the gauge returns to 0 after the run.
func TestRetriesInFlightCountsActiveRetryAttempts(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	mid, final := runRetryScenario(t, 3)
	t.Logf("retry=3 retries_in_flight in full ticks: %v (expected about 30)", mid)
	for _, v := range mid {
		if v < 10 {
			t.Fatalf("retries_in_flight %v, want >= 10 in every full tick", mid)
		}
	}
	if final != 0 {
		t.Fatalf("gauge leaked: %d after the run", final)
	}
	mid0, _ := runRetryScenario(t, 0)
	for _, v := range mid0 {
		if v != 0 {
			t.Fatalf("retry=0: retries_in_flight %v, want 0", mid0)
		}
	}
}
