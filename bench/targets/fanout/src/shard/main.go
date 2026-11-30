package main

import (
	"log"
	"net/http"
	"os"
	"sync/atomic"
	"time"
)

var inFlight int64

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func handle(w http.ResponseWriter, r *http.Request) {
	n := atomic.AddInt64(&inFlight, 1)
	defer atomic.AddInt64(&inFlight, -1)
	// Per-request latency grows with concurrency so a modest offered load
	// tips the 20-way fan-out past the aggregator's 500 ms timeout.
	// At 15 RPS baseline (300 shard RPS) steady-state concurrency sits
	// around n~15-20 and p99 is well under the 500 ms aggr timeout; at the
	// trigger multiplier (1.5x=450 shard RPS plus 2x retries up to 900)
	// concurrency runs away and most shard calls time out at the aggr.
	lat := 5*time.Millisecond + time.Duration(n)*2*time.Millisecond
	if lat > 1500*time.Millisecond {
		lat = 1500 * time.Millisecond
	}
	time.Sleep(lat)
	w.Write([]byte(`{"ok":true}`))
}

func health(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"ok":true}`)) }

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", health)
	mux.HandleFunc("/", handle)
	addr := ":" + env("PORT", "8081")
	log.Println("shard on", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}
