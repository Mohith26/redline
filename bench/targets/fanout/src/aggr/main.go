package main

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
	"time"
)

var shardURL = env("SHARD_URL", "http://shard:8081")

const fanout = 20

var client = &http.Client{Timeout: 500 * time.Millisecond}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// callShard asks one shard for its slice of the answer. Short per-call
// retries smooth over the occasional slow shard so the aggregated
// result stays stable.
func callShard(shard int) (int, error) {
	var lastErr error
	for i := 0; i < 2; i++ {
		resp, err := client.Get(fmt.Sprintf("%s/?s=%d", shardURL, shard))
		if err == nil && resp.StatusCode == 200 {
			resp.Body.Close()
			return resp.StatusCode, nil
		}
		if resp != nil {
			resp.Body.Close()
		}
		lastErr = err
	}
	return 0, lastErr
}

func aggregate(w http.ResponseWriter, r *http.Request) {
	var wg sync.WaitGroup
	results := make([]int, fanout)
	errs := make([]error, fanout)
	for i := 0; i < fanout; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			code, err := callShard(i)
			results[i] = code
			errs[i] = err
		}(i)
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil {
			http.Error(w, "partial", 503)
			return
		}
	}
	w.Write([]byte(`{"ok":true}`))
}

func health(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"ok":true}`)) }

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", health)
	mux.HandleFunc("/", aggregate)
	addr := ":" + env("PORT", "8080")
	log.Println("aggr on", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}
