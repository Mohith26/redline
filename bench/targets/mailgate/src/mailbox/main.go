package main

import (
	"encoding/json"
	"log"
	"math/rand"
	"net/http"
	"os"
	"time"
)

type Msg struct {
	ID      string `json:"id"`
	From    string `json:"from"`
	Subject string `json:"subject"`
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func listInbox(w http.ResponseWriter, r *http.Request) {
	// simulate datastore lookup
	time.Sleep(time.Duration(2+rand.Intn(5)) * time.Millisecond)
	msgs := []Msg{
		{"m1", "alice@example.com", "lunch?"},
		{"m2", "bob@example.com", "report draft"},
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(msgs)
}

func send(w http.ResponseWriter, r *http.Request) {
	time.Sleep(time.Duration(3+rand.Intn(8)) * time.Millisecond)
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"ok":true}`))
}

func search(w http.ResponseWriter, r *http.Request) {
	time.Sleep(time.Duration(5+rand.Intn(15)) * time.Millisecond)
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"hits":[]}`))
}

func session(w http.ResponseWriter, r *http.Request) {
	// session write to the datastore
	time.Sleep(time.Duration(20+rand.Intn(6)) * time.Millisecond)
	w.Write([]byte(`{"ok":true}`))
}

func health(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte(`{"ok":true}`))
}

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/inbox", listInbox)
	mux.HandleFunc("/send", send)
	mux.HandleFunc("/search", search)
	mux.HandleFunc("/session", session)
	mux.HandleFunc("/healthz", health)
	addr := ":" + env("PORT", "8081")
	log.Println("mailbox on", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}
