package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sync"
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

// getSession returns the user's session with a freshly rotated nonce. The
// new nonce is registered with the mailbox before it is handed out, so the
// mailbox never sees a nonce it does not know about and nonces stay ordered.
func getSession(user string) (*Session, error) {
	sessionsMu.Lock()
	defer sessionsMu.Unlock()
	s, ok := sessions[user]
	if !ok || time.Now().After(s.Expires) {
		s = &Session{User: user, Expires: time.Now().Add(5 * time.Minute)}
		sessions[user] = s
	}
	next := nonceCtr + 1
	if err := registerNonce(user, next); err != nil {
		return nil, err
	}
	nonceCtr = next
	s.Nonce = next
	return s, nil
}

func registerNonce(user string, nonce uint64) error {
	resp, err := httpClient.Post(fmt.Sprintf("%s/session?user=%s&nonce=%d", mailboxURL, user, nonce), "application/json", nil)
	if err != nil {
		return err
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("mailbox session: %s", resp.Status)
	}
	return nil
}

func inbox(w http.ResponseWriter, r *http.Request) {
	user := r.URL.Query().Get("user")
	if user == "" {
		http.Error(w, "user required", 400)
		return
	}
	s, err := getSession(user)
	if err != nil {
		http.Error(w, "session", 502)
		return
	}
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
	s, err := getSession(user)
	if err != nil {
		http.Error(w, "session", 502)
		return
	}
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
	s, err := getSession(user)
	if err != nil {
		http.Error(w, "session", 502)
		return
	}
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
