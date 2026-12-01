package main

import (
	"context"
	"io"
	"log"
	"net/http"
	"os"
	"time"
)

var storeURL = env("STORE_URL", "http://store:8082")

var httpClient = &http.Client{
	Timeout: 500 * time.Millisecond,
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// callStore reaches the storage layer.
func callStore(ctx context.Context, path string) (*http.Response, error) {
	var lastErr error
	for i := 0; i < 3; i++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, storeURL+path, nil)
		if err != nil {
			return nil, err
		}
		resp, err := httpClient.Do(req)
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
	resp, err := callStore(r.Context(), r.URL.RequestURI())
	if err != nil || resp == nil {
		http.Error(w, "store", 503)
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
	addr := ":" + env("PORT", "8081")
	log.Println("api on", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}
