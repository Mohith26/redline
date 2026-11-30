package main

import (
	"log"
	"math/rand"
	"net/http"
	"os"
	"time"
)

var maintenance = os.Getenv("MAINTENANCE") == "1"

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
	if maintenance {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"error":"maintenance"}`))
		return
	}
	// normal path: some work
	time.Sleep(time.Duration(5+rand.Intn(20)) * time.Millisecond)
	w.Write([]byte(`{"ok":true}`))
}

// healthz is the liveness probe. It should answer quickly and always
// reflect that the process is up.
func healthz(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte(`{"ok":true}`))
}

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", healthz)
	mux.HandleFunc("/", handle)
	addr := ":" + env("PORT", "8080")
	log.Println("sinkhole on", addr, "maintenance=", maintenance)
	log.Fatal(http.ListenAndServe(addr, mux))
}
