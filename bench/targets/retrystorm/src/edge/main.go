package main

import (
	"io"
	"log"
	"net/http"
	"os"
	"time"
)

var apiURL = env("API_URL", "http://api:8081")

var httpClient = &http.Client{
	Timeout: 1500 * time.Millisecond,
	Transport: &http.Transport{
		MaxIdleConns:        256,
		MaxIdleConnsPerHost: 64,
	},
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// callAPI forwards to the API service. Transient errors are retried up to
// three times so the edge can survive a single unlucky packet drop.
func callAPI(path string) (*http.Response, error) {
	var lastErr error
	for i := 0; i < 3; i++ {
		resp, err := httpClient.Get(apiURL + path)
		if err == nil && resp.StatusCode < 500 {
			return resp, nil
		}
		if resp != nil {
			resp.Body.Close()
		}
		lastErr = err
	}
	return nil, lastErr
}

func handle(w http.ResponseWriter, r *http.Request) {
	resp, err := callAPI(r.URL.RequestURI())
	if err != nil || resp == nil {
		http.Error(w, "upstream", 502)
		return
	}
	defer resp.Body.Close()
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}

func health(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"ok":true}`)) }

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", health)
	mux.HandleFunc("/", handle)
	addr := ":" + env("PORT", "8080")
	log.Println("edge on", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}
