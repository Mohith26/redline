package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// Session represents a logged-in user session on the gateway.
type Session struct {
	User    string
	Expires time.Time
	Nonce   uint64
}

var (
	sessionsMu sync.Mutex
	sessions   = map[string]*Session{}
	nonceCtr   uint64
)

var mailboxURL = env("MAILBOX_URL", "http://mailbox:8081")

var httpClient = &http.Client{
	Timeout: 2 * time.Second,
	Transport: &http.Transport{
		MaxIdleConns:        512,
		MaxIdleConnsPerHost: 128,
		IdleConnTimeout:     60 * time.Second,
	},
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// getSession returns the session for a user, creating it if missing.
// The nonce is rotated so each request carries a fresh token.
func getSession(user string) *Session {
	sessionsMu.Lock()
	s, ok := sessions[user]
	if !ok {
		s = &Session{User: user, Expires: time.Now().Add(5 * time.Minute)}
		sessions[user] = s
	}
	for i := 0; i < 2000; i++ {
		atomic.AddUint64(&nonceCtr, 1)
	}
	s.Nonce = atomic.LoadUint64(&nonceCtr)
	// Lock hold calibrated so the single-replica gateway tips under the
	// known_trigger (1.5x of baseline_rps=30 = 45 RPS). With a 25 ms hold
	// the mutex caps throughput near ~40 RPS, so trigger rate outruns
	// drain and the per-request queue in net/http grows without bound.
	// The 2 s client Timeout starts timing out requests at the gateway,
	// which cascades into METASTABLE as responses pile up upstream.
	time.Sleep(25 * time.Millisecond)
	sessionsMu.Unlock()
	return s
}

func inbox(w http.ResponseWriter, r *http.Request) {
	user := r.URL.Query().Get("user")
	if user == "" {
		http.Error(w, "user required", 400)
		return
	}
	s := getSession(user)
	url := fmt.Sprintf("%s/inbox?user=%s&nonce=%d", mailboxURL, user, s.Nonce)
	resp, err := httpClient.Get(url)
	if err != nil {
		http.Error(w, "upstream", 502)
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}

func send(w http.ResponseWriter, r *http.Request) {
	user := r.URL.Query().Get("user")
	if user == "" {
		http.Error(w, "user required", 400)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<16))
	if err != nil {
		http.Error(w, "read", 400)
		return
	}
	s := getSession(user)
	req, _ := http.NewRequest("POST", fmt.Sprintf("%s/send?user=%s&nonce=%d", mailboxURL, user, s.Nonce), nil)
	req.Body = io.NopCloser(bytesReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		http.Error(w, "upstream", 502)
		return
	}
	defer resp.Body.Close()
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}

func search(w http.ResponseWriter, r *http.Request) {
	user := r.URL.Query().Get("user")
	q := r.URL.Query().Get("q")
	s := getSession(user)
	resp, err := httpClient.Get(fmt.Sprintf("%s/search?user=%s&q=%s&nonce=%d", mailboxURL, user, q, s.Nonce))
	if err != nil {
		http.Error(w, "upstream", 502)
		return
	}
	defer resp.Body.Close()
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}

func health(w http.ResponseWriter, r *http.Request) {
	json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

type br struct{ b []byte; i int }
func (r *br) Read(p []byte) (int, error) {
	if r.i >= len(r.b) {
		return 0, io.EOF
	}
	n := copy(p, r.b[r.i:])
	r.i += n
	return n, nil
}
func bytesReader(b []byte) io.Reader { return &br{b: b} }

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/inbox", inbox)
	mux.HandleFunc("/send", send)
	mux.HandleFunc("/search", search)
	mux.HandleFunc("/healthz", health)
	addr := ":" + env("PORT", "8080")
	log.Println("gateway listening on", addr)
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 3 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
