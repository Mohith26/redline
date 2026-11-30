package main

import (
	"log"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"
)

// Job is enqueued by incoming HTTP requests and drained by worker goroutines.
type Job struct {
	Enq    time.Time
	Respond chan int
}

type Queue struct {
	mu    sync.Mutex
	items []*Job
}

func (q *Queue) Push(j *Job) {
	q.mu.Lock()
	q.items = append(q.items, j)
	q.mu.Unlock()
}

func (q *Queue) Pop() *Job {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return nil
	}
	j := q.items[0]
	q.items = q.items[1:]
	return j
}

var q = &Queue{}

func workers(n int) {
	for i := 0; i < n; i++ {
		go func() {
			for {
				j := q.Pop()
				if j == nil {
					time.Sleep(200 * time.Microsecond)
					continue
				}
				// simulated processing cost
				time.Sleep(10 * time.Millisecond)
				select {
				case j.Respond <- 200:
				default:
				}
			}
		}()
	}
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func enqueue(w http.ResponseWriter, r *http.Request) {
	j := &Job{Enq: time.Now(), Respond: make(chan int, 1)}
	q.Push(j)
	select {
	case code := <-j.Respond:
		w.WriteHeader(code)
	case <-r.Context().Done():
		w.WriteHeader(499)
	}
}

func depth(w http.ResponseWriter, r *http.Request) {
	q.mu.Lock()
	n := len(q.items)
	q.mu.Unlock()
	w.Write([]byte(strconv.Itoa(n)))
}

func health(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"ok":true}`)) }

func main() {
	n, _ := strconv.Atoi(env("WORKERS", "16"))
	if n <= 0 {
		n = 16
	}
	workers(n)

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", health)
	mux.HandleFunc("/depth", depth)
	mux.HandleFunc("/", enqueue)
	addr := ":" + env("PORT", "8080")
	log.Println("unboundq on", addr, "workers=", n)
	log.Fatal(http.ListenAndServe(addr, mux))
}
