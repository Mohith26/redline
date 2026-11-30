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

// Store simulates a modest datastore. Per-request service time grows
// mildly with concurrency, as real datastores do under contention.
func store(w http.ResponseWriter, r *http.Request) {
	n := atomic.AddInt64(&inFlight, 1)
	defer atomic.AddInt64(&inFlight, -1)
	lat := 20*time.Millisecond + time.Duration(n)*5*time.Millisecond
	if lat > 2*time.Second {
		lat = 2 * time.Second
	}
	time.Sleep(lat)
	w.Write([]byte(`{"ok":true}`))
}

func health(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"ok":true}`)) }

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", health)
	mux.HandleFunc("/", store)
	addr := ":" + env("PORT", "8082")
	log.Println("store on", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}
