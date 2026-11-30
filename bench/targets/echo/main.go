// Package main is a tiny echo service used by Redline integration tests.
// It returns 200 OK with "echo <name> <timestamp>\n" and exposes /healthz.
package main

import (
	"fmt"
	"net/http"
	"os"
	"time"
)

func main() {
	name := os.Getenv("ECHO_NAME")
	if name == "" {
		name = "echo"
	}
	addr := os.Getenv("ECHO_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	http.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "echo %s %d\n", name, time.Now().UnixNano())
	})
	if err := http.ListenAndServe(addr, nil); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
