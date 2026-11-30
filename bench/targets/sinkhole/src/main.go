package main

import (
	"log"
	"math/rand"
	"net/http"
	"os"
	"strconv"
	"sync/atomic"
	"time"
)

// index is the product index this node serves from. It is fetched from
// object storage in the background after start so the listener comes up
// right away.
var index atomic.Pointer[map[int]string]

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func loadIndex() {
	ms, _ := strconv.Atoi(env("INDEX_FETCH_MS", "15000"))
	// fetch from object storage
	time.Sleep(time.Duration(ms) * time.Millisecond)
	m := make(map[int]string, 5000)
	for i := 0; i < 5000; i++ {
		m[i] = "sku-" + strconv.Itoa(i)
	}
	index.Store(&m)
	log.Println("index loaded:", len(m), "entries")
}

func handle(w http.ResponseWriter, r *http.Request) {
	m := index.Load()
	if m == nil {
		http.Error(w, `{"error":"index not loaded"}`, http.StatusServiceUnavailable)
		return
	}
	time.Sleep(time.Duration(80+rand.Intn(40)) * time.Millisecond)
	_ = (*m)[rand.Intn(5000)]
	w.Write([]byte(`{"ok":true}`))
}

func healthz(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte(`{"ok":true}`))
}

func main() {
	go loadIndex()
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", healthz)
	mux.HandleFunc("/", handle)
	addr := ":" + env("PORT", "8080")
	log.Println("node on", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}
