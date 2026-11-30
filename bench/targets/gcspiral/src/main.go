package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"time"
)

type Row struct {
	ID    int    `json:"id"`
	Name  string `json:"name"`
	Blob  []byte `json:"blob"`
}

// buildReport allocates a fresh batch of rows for each call. Each row's
// Blob is a small byte slice; the total is sized so the whole working
// set lives inside the configured memory limit at light load.
func buildReport(n int) []Row {
	out := make([]Row, 0, n)
	for i := 0; i < n; i++ {
		b := make([]byte, 4096)
		for j := range b {
			b[j] = byte(i)
		}
		out = append(out, Row{ID: i, Name: "r-" + itoa(i), Blob: b})
	}
	return out
}

func itoa(x int) string {
	if x == 0 {
		return "0"
	}
	buf := make([]byte, 0, 10)
	for x > 0 {
		buf = append([]byte{byte('0' + x%10)}, buf...)
		x /= 10
	}
	return string(buf)
}

var reportSize = 256

func report(w http.ResponseWriter, r *http.Request) {
	rows := buildReport(reportSize)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rows)
}

func health(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"ok":true}`)) }

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	// tune working set via REPORT_SIZE
	if v := os.Getenv("REPORT_SIZE"); v != "" {
		var n int
		for _, c := range v {
			if c < '0' || c > '9' {
				n = 0
				break
			}
			n = n*10 + int(c-'0')
		}
		if n > 0 {
			reportSize = n
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", health)
	mux.HandleFunc("/", report)
	addr := ":" + env("PORT", "8080")
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 3 * time.Second}
	log.Println("gcspiral on", addr, "rows=", reportSize)
	log.Fatal(srv.ListenAndServe())
}
