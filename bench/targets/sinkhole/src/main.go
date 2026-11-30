package main

import (
	"log"
	"math/rand"
	"net/http"
	"os"
	"sync/atomic"
	"time"
)

var maintenance atomic.Bool

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// handle performs the main work for an incoming request. During
// maintenance the service returns a 503 immediately so operators can
// drain it without disturbing in-flight traffic.
func handle(w http.ResponseWriter, r *http.Request) {
	if maintenance.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"error":"maintenance"}`))
		return
	}
	// normal path: some work
	time.Sleep(time.Duration(5+rand.Intn(20)) * time.Millisecond)
	w.Write([]byte(`{"ok":true}`))
}

// healthz is the liveness probe. It answers quickly and always reflects
// that the process is up - even while maintenance mode is draining data
// traffic. That mismatch (healthz green while data path fails fast) is
// the sinkhole bug: an LB keeps routing to a replica that can't serve.
func healthz(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte(`{"ok":true}`))
}

// admin toggles the maintenance flag at runtime. GET /admin/maintenance?on=1
// turns it on; on=0 turns it off. This is the trigger lever the harness
// uses to simulate a drained replica.
func admin(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Query().Get("on") {
	case "1", "true":
		maintenance.Store(true)
	case "0", "false":
		maintenance.Store(false)
	}
	w.Write([]byte(`{"maintenance":`))
	if maintenance.Load() {
		w.Write([]byte(`true}`))
	} else {
		w.Write([]byte(`false}`))
	}
}

func main() {
	if os.Getenv("MAINTENANCE") == "1" {
		maintenance.Store(true)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", healthz)
	mux.HandleFunc("/admin/maintenance", admin)
	mux.HandleFunc("/", handle)
	addr := ":" + env("PORT", "8080")
	log.Println("sinkhole on", addr, "maintenance=", maintenance.Load())
	log.Fatal(http.ListenAndServe(addr, mux))
}
