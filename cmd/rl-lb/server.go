package main

import (
	"bytes"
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

	// transport is shared by every proxied request so upstream connections
	// are pooled and reused. A Transport per request leaks a connection pool
	// per request and exhausts sockets within a minute at 100 RPS.
	transport *http.Transport
	proxy     *httputil.ReverseProxy
}

// newUpstreamTransport returns the shared upstream transport. Per-request
// deadlines come from the request context (cfg.UpstreamTimeout), so the
// transport itself only bounds dialing and idle connections and can stay the
// same across config reloads.
func newUpstreamTransport() *http.Transport {
	return &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:        2048,
		MaxIdleConnsPerHost: 512,
		IdleConnTimeout:     60 * time.Second,
		DisableCompression:  true,
		ForceAttemptHTTP2:   false,
	}
}

func newServer(cfg *Config) (*lbServer, error) {
	bal, err := newBalancer(cfg)
	if err != nil {
		return nil, err
	}
	s := &lbServer{cfg: cfg, bal: bal, transport: newUpstreamTransport()}
	s.proxy = &httputil.ReverseProxy{
		// Requests arrive fully rewritten by proxyOnce.
		Director:  func(*http.Request) {},
		Transport: s.transport,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			// Record the transport error and leave the response unwritten so
			// handleProxy can retry on the next upstream or answer 502.
			if cw, ok := w.(*captureWriter); ok {
				cw.err = err
			}
		},
	}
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
	s.transport.CloseIdleConnections()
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
		ok, wrote := s.proxyOnce(w, r, body, u, cfg)
		s.bal.recordResult(u, ok)
		if ok || wrote {
			// Success, or an upstream 5xx already relayed to the client: a
			// response has been written and cannot be retried.
			return
		}
		skip[u] = true
	}
	http.Error(w, "all upstreams failed", http.StatusBadGateway)
}

// proxyOnce forwards one request to u through the shared reverse proxy with
// a per-request upstream timeout. It returns ok (a response with status < 500
// was relayed) and wrote (any response was written to the client). A
// transport error or timeout writes nothing, so the caller may retry.
func (s *lbServer) proxyOnce(w http.ResponseWriter, r *http.Request, body []byte, u *upstream, cfg *Config) (ok, wrote bool) {
	u.inFlight.Add(1)
	defer u.inFlight.Add(-1)

	ctx, cancel := context.WithTimeout(r.Context(), cfg.UpstreamTimeout)
	defer cancel()
	outReq := r.Clone(ctx)
	if body != nil {
		outReq.Body = io.NopCloser(bytes.NewReader(body))
		outReq.ContentLength = int64(len(body))
	}
	outReq.URL.Scheme = u.url.Scheme
	outReq.URL.Host = u.url.Host
	outReq.URL.Path = singleJoiningSlash(u.url.Path, r.URL.Path)
	outReq.Host = u.url.Host
	outReq.RequestURI = ""

	rw := &captureWriter{ResponseWriter: w}
	s.proxy.ServeHTTP(rw, outReq)
	if rw.err != nil {
		return false, rw.wrote
	}
	// A 5xx counts as a failure for outlier tracking.
	return rw.status < 500, rw.wrote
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
