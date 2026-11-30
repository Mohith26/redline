package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"time"
)

// StartControl starts the HTTP control endpoint on addr.
//
// Routes:
//
//	POST /_rl/rate   body: {"rate": N}   update the current rate.
//	GET  /_rl/rate                       returns the current rate.
//	GET  /_rl/tick                       returns the current GeneratorTick JSON.
//
// It returns the server so the caller can Shutdown on context cancel.
func StartControl(ctx context.Context, addr string, r *Runner) (*http.Server, string, error) {
	mux := http.NewServeMux()
	mux.HandleFunc("/_rl/rate", func(w http.ResponseWriter, req *http.Request) {
		switch req.Method {
		case http.MethodGet:
			json.NewEncoder(w).Encode(map[string]any{"rate": r.GetRate()})
		case http.MethodPost:
			var body struct {
				Rate float64 `json:"rate"`
			}
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if body.Rate < 0 {
				http.Error(w, "rate must be >= 0", http.StatusBadRequest)
				return
			}
			if r.MaxRate > 0 && body.Rate > r.MaxRate {
				http.Error(w, fmt.Sprintf("rate %.1f above the URL-mode cap of %.0f RPS", body.Rate, r.MaxRate), http.StatusBadRequest)
				return
			}
			r.SetRate(body.Rate)
			json.NewEncoder(w).Encode(map[string]any{"rate": r.GetRate()})
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
	mux.HandleFunc("/_rl/tick", func(w http.ResponseWriter, req *http.Request) {
		tick := r.Agg.CurrentTick()
		if tick == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_ = json.NewEncoder(w).Encode(tick)
	})

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, "", err
	}
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 2 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	return srv, ln.Addr().String(), nil
}
