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
	// Index scan; cost rises with the number of concurrent scans.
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
