package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"
	"sync"
	"time"
)

// lbServer is the main reverse proxy plus the small control plane on StatsAddr.
type lbServer struct {
	mu   sync.RWMutex
	cfg  *Config
	bal  *balancer
	data *http.Server
	ctrl *http.Server
}

func newServer(cfg *Config) (*lbServer, error) {
	bal, err := newBalancer(cfg)
	if err != nil {
		return nil, err
	}
	s := &lbServer{cfg: cfg, bal: bal}
	s.data = &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           http.HandlerFunc(s.handleProxy),
		ReadHeaderTimeout: 5 * time.Second,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/config", s.handleConfig)
	mux.HandleFunc("/_lb/stats", s.handleStats)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	s.ctrl = &http.Server{
		Addr:              cfg.StatsAddr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	return s, nil
}

// start launches the data and control listeners. Returns when either stops.
func (s *lbServer) start() error {
	errCh := make(chan error, 2)
	go func() {
		log.Printf("rl-lb data plane listening on %s", s.data.Addr)
		if err := s.data.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	go func() {
		log.Printf("rl-lb control plane listening on %s", s.ctrl.Addr)
		if err := s.ctrl.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	return <-errCh
}

func (s *lbServer) shutdown(ctx context.Context) {
	s.bal.stop()
	_ = s.data.Shutdown(ctx)
	_ = s.ctrl.Shutdown(ctx)
}

// handleProxy is the main reverse proxy handler. Tries up to 1+Retry.MaxRetries
// upstreams before giving up.
func (s *lbServer) handleProxy(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	cfg := s.cfg
	s.mu.RUnlock()
	skip := map[*upstream]bool{}
	attempts := 1
	if cfg.Retry.Enabled {
		attempts = 1 + cfg.Retry.MaxRetries
	}
	// Buffer body for retries (bounded to avoid memory blow-up; most Redline
	// traffic is tiny).
	var body []byte
	if r.Body != nil && r.ContentLength >= 0 && r.ContentLength < 1<<20 {
		b, err := io.ReadAll(r.Body)
		if err == nil {
			body = b
		}
		r.Body.Close()
	}
	for i := 0; i < attempts; i++ {
		u := s.bal.pick(skip)
		if u == nil {
			http.Error(w, "no upstream available", http.StatusServiceUnavailable)
			return
		}
		ok := s.proxyOnce(w, r, body, u, cfg)
		s.bal.recordResult(u, ok)
		if ok {
			return
		}
		skip[u] = true
		// If we have already written to the client we cannot retry.
		if headersSent(w) {
			return
		}
	}
	http.Error(w, "all upstreams failed", http.StatusBadGateway)
}

// proxyOnce forwards one request to u and returns whether the response was
// successful (status < 500 and no transport error). We use httputil.ReverseProxy
// with our own Director so it respects the resolved upstream URL and a per-
// request timeout.
func (s *lbServer) proxyOnce(w http.ResponseWriter, r *http.Request, body []byte, u *upstream, cfg *Config) bool {
	u.inFlight.Add(1)
	defer u.inFlight.Add(-1)

	ctx, cancel := context.WithTimeout(r.Context(), cfg.UpstreamTimeout)
	defer cancel()
	outReq := r.Clone(ctx)
	if body != nil {
		outReq.Body = io.NopCloser(strings.NewReader(string(body)))
		outReq.ContentLength = int64(len(body))
	}
	// Rewrite target.
	outReq.URL.Scheme = u.url.Scheme
	outReq.URL.Host = u.url.Host
	outReq.URL.Path = singleJoiningSlash(u.url.Path, r.URL.Path)
	outReq.Host = u.url.Host
	outReq.RequestURI = ""

	// Capture whether we wrote to the client, so a retry loop can tell.
	rw := &captureWriter{ResponseWriter: w}

	rp := &httputil.ReverseProxy{
		Director: func(req *http.Request) {},
		Transport: &http.Transport{
			DialContext: (&net.Dialer{Timeout: cfg.UpstreamTimeout}).DialContext,
			// Keep this short; LB should move on quickly.
			ResponseHeaderTimeout: cfg.UpstreamTimeout,
			MaxIdleConnsPerHost:   32,
			IdleConnTimeout:       60 * time.Second,
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			// Only mark error on transport failures; keep response unwritten so
			// the outer loop can retry.
			rw.err = err
		},
	}
	rp.ServeHTTP(rw, outReq)
	if rw.err != nil {
		return false
	}
	// A 5xx counts as a failure for outlier tracking.
	return rw.status < 500
}

// captureWriter remembers status and whether any header was written.
type captureWriter struct {
	http.ResponseWriter
	status int
	err    error
	wrote  bool
}

func (c *captureWriter) WriteHeader(code int) {
	if c.wrote {
		return
	}
	c.wrote = true
	c.status = code
	c.ResponseWriter.WriteHeader(code)
}

func (c *captureWriter) Write(p []byte) (int, error) {
	if !c.wrote {
		c.wrote = true
		c.status = 200
	}
	return c.ResponseWriter.Write(p)
}

func headersSent(w http.ResponseWriter) bool {
	cw, ok := w.(*captureWriter)
	if !ok {
		return true
	}
	return cw.wrote
}

func singleJoiningSlash(a, b string) string {
	aslash := strings.HasSuffix(a, "/")
	bslash := strings.HasPrefix(b, "/")
	switch {
	case aslash && bslash:
		return a + b[1:]
	case !aslash && !bslash:
		return a + "/" + b
	}
	return a + b
}

// handleConfig accepts POST with a JSON Config body and reloads it.
func (s *lbServer) handleConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cfg, err := LoadConfig(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Preserve listen addresses; changing them mid-run would strand clients.
	cfg.ListenAddr = s.cfg.ListenAddr
	cfg.StatsAddr = s.cfg.StatsAddr
	if err := s.bal.applyConfig(cfg); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.cfg = cfg
	s.mu.Unlock()
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`{"ok":true}`))
}

// upstreamStat is the shape returned by /_lb/stats.
type upstreamStat struct {
	URL          string `json:"url"`
	InFlight     int64  `json:"in_flight"`
	TotalReqs    int64  `json:"total_requests"`
	TotalErrs    int64  `json:"total_errors"`
	EjectedUntil string `json:"ejected_until,omitempty"`
}

func (s *lbServer) handleStats(w http.ResponseWriter, r *http.Request) {
	ups, cfg := s.bal.snapshot()
	out := struct {
		Policy    Policy         `json:"policy"`
		Upstreams []upstreamStat `json:"upstreams"`
	}{Policy: cfg.Policy}
	now := time.Now()
	for _, u := range ups {
		stat := upstreamStat{
			URL:       u.url.String(),
			InFlight:  u.inFlight.Load(),
			TotalReqs: u.totalRequests.Load(),
			TotalErrs: u.totalErrors.Load(),
		}
		if ej := u.ejectedUntil.Load(); ej > now.UnixNano() {
			stat.EjectedUntil = time.Unix(0, ej).Format(time.RFC3339Nano)
		}
		out.Upstreams = append(out.Upstreams, stat)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

