package main

import (
	"encoding/json"
	"hash/crc32"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"
)

type Row struct {
	ID   int
	Name string
	Tags []string
	Blob []byte
}

// buildReport materializes the report rows for one request. Each row
// carries its raw record bytes so the summary can checksum them.
func buildReport(n, rowBytes int) []Row {
	out := make([]Row, 0, n)
	for i := 0; i < n; i++ {
		b := make([]byte, rowBytes)
		for j := 0; j < len(b); j++ {
			b[j] = byte(i + j)
		}
		tags := []string{"region-" + strconv.Itoa(i%7), "team-" + strconv.Itoa(i%13), "sku-" + strconv.Itoa(i)}
		out = append(out, Row{ID: i, Name: "r-" + strconv.Itoa(i), Tags: tags, Blob: b})
	}
	return out
}

type Summary struct {
	Rows     int    `json:"rows"`
	Bytes    int    `json:"bytes"`
	Checksum uint32 `json:"checksum"`
}

func summarize(rows []Row) Summary {
	s := Summary{Rows: len(rows)}
	h := crc32.NewIEEE()
	for _, r := range rows {
		for _, t := range r.Tags {
			h.Write([]byte(t))
		}
		h.Write(r.Blob)
		s.Bytes += len(r.Blob)
	}
	s.Checksum = h.Sum32()
	return s
}

var (
	reportRows = envInt("REPORT_ROWS", 4096)
	rowBytes   = envInt("ROW_BYTES", 2048)
)

func report(w http.ResponseWriter, r *http.Request) {
	rows := buildReport(reportRows, rowBytes)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(summarize(rows))
}

func health(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"ok":true}`)) }

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(k)); err == nil && n > 0 {
		return n
	}
	return def
}

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", health)
	mux.HandleFunc("/", report)
	addr := ":" + env("PORT", "8080")
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 3 * time.Second}
	log.Println("report on", addr, "rows=", reportRows, "row_bytes=", rowBytes)
	log.Fatal(srv.ListenAndServe())
}
