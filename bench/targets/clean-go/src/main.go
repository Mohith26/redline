package main

import (
	"errors"
	"log"
	"math/rand"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// Sessions are sharded so no single lock serializes the hot path.
type shard struct {
	mu sync.Mutex
	m  map[string]uint64
}

var shards [64]*shard

func init() {
	for i := range shards {
		shards[i] = &shard{m: map[string]uint64{}}
	}
}

func shardFor(user string) *shard {
	var h uint32 = 2166136261
	for i := 0; i < len(user); i++ {
		h ^= uint32(user[i])
		h *= 16777619
	}
	return shards[int(h)%len(shards)]
}

// Bounded job queue with shedding under pressure.
var jobs = make(chan struct{}, 1024)
var inFlight int64

// Admission control: refuse new work when the queue is full.
func admit() bool {
	select {
	case jobs <- struct{}{}:
		return true
	default:
		return false
	}
}

func done() {
	<-jobs
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func handle(w http.ResponseWriter, r *http.Request) {
	if !admit() {
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	defer done()
	atomic.AddInt64(&inFlight, 1)
	defer atomic.AddInt64(&inFlight, -1)
	user := r.URL.Query().Get("user")
	if user == "" {
		user = "anon"
	}
	s := shardFor(user)
	s.mu.Lock()
	s.m[user]++
	n := s.m[user]
	s.mu.Unlock()
	_ = n
	time.Sleep(time.Duration(5+rand.Intn(10)) * time.Millisecond)
	w.Write([]byte(`{"ok":true}`))
}

func health(w http.ResponseWriter, r *http.Request) {
	// reflect capacity in the readiness signal
	if atomic.LoadInt64(&inFlight) > 900 {
		http.Error(w, "busy", 503)
		return
	}
	w.Write([]byte(`{"ok":true}`))
}

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", health)
	mux.HandleFunc("/", handle)
	addr := ":" + env("PORT", "8080")
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 3 * time.Second,
	}
	log.Println("clean-go on", addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
