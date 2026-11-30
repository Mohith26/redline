// Package api is the HTTP + SSE API Redline's web app talks to.
// It also serves the embedded Vite build on every non-API path so
// `redline serve` is a single binary with no external assets.
//
// The handlers in this file are intentionally stubs: they return
// fixtures (a demo replay bundle, a demo investigation, a demo
// finding) so the web app can be built against the real contract
// before the orchestrator is wired in.
package api

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/Mohith26/redline/internal/replay"
)

// Dependency is a placeholder for stores the api will eventually
// consume (store, orchestrator, event bus). Keeping it open-ended
// means `redline serve` can call Start(addr, deps...) today without
// forcing a concrete interface here.
type Dependency any

// Start runs the HTTP server at addr. It blocks until the server
// returns an error. The deps slice is accepted but ignored today;
// handlers return fixtures. This matches the W6 spec: "stubs that
// return fixtures are fine."
func Start(addr string, deps ...Dependency) error {
	srv := NewServer(deps...)
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
	}
	return httpSrv.ListenAndServe()
}

// Server is the composed handler: API routes under /api/* and the
// embedded web build everywhere else.
type Server struct {
	mux  *http.ServeMux
	deps []Dependency
}

// NewServer builds the handler without starting a listener. Tests
// use httptest.NewServer(srv) directly.
func NewServer(deps ...Dependency) *Server {
	s := &Server{mux: http.NewServeMux(), deps: deps}
	s.routes()
	return s
}

// ServeHTTP satisfies http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.mux.ServeHTTP(w, r) }

func (s *Server) routes() {
	s.mux.HandleFunc("/api/investigations", s.handleInvestigations)
	s.mux.HandleFunc("/api/investigations/", s.handleInvestigationDetail)
	s.mux.HandleFunc("/api/findings/", s.handleFindingDetail)
	s.mux.HandleFunc("/api/replay/", s.handleReplay)
	s.mux.HandleFunc("/api/live/", s.handleLive)
	s.mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	// Everything else is the SPA. http.FileServer handles /, /index.html,
	// and static assets. Unknown deep-link paths also get index.html so
	// the React Router can handle them.
	s.mux.Handle("/", s.spaHandler())
}

func (s *Server) spaHandler() http.Handler {
	dist := WebDist()
	fileServer := http.FileServer(http.FS(dist))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p == "" {
			p = "index.html"
		}
		if _, err := fs.Stat(dist, p); err != nil {
			// Not a real file; fall back to index.html for SPA deep links.
			r2 := *r
			r2.URL.Path = "/"
			fileServer.ServeHTTP(w, &r2)
			return
		}
		fileServer.ServeHTTP(w, r)
	})
}

// --- fixtures (stubs) ---

// demoInvestigation is a static summary used by the list + detail handlers.
// Fields match what the web app expects; this is not schema-validated yet.
func demoInvestigation() map[string]any {
	return map[string]any{
		"id":         "demo",
		"target":     map[string]any{"kind": "repo", "ref": "bench/targets/mailgate"},
		"profile":    "fast",
		"state":      "DONE",
		"created_at": "2026-11-30T07:00:00Z",
		"budget":     map[string]any{"runs": 30, "llm_tokens": 400000, "llm_usd": 0},
		"phase":      "Verify",
		"elapsed_s":  147,
		"runs_used":  12,
		"tokens":     18420,
		"dollars":    0.0,
		"finding_id": "demo",
	}
}

func demoFinding() map[string]any {
	return map[string]any{
		"id":               "demo",
		"investigation_id": "demo",
		"headline":         "mailgate collapses and does not recover when 2 of 6 gateway replicas hang for 20 s at 1.4x normal load on 8 cores. On 2 cores it survives up to 2.1x.",
		"class":            "lock_contention_core_scaling",
		"mechanism":        "Every request takes a package-level mutex (sessionsMu). More cores means more contention and less throughput, so losing replicas at high load pushes survivors past a cliff they never recover from because client retries keep load above the cliff.",
		"evidence": []map[string]any{
			{"file": "gateway/session.go", "line": 88, "quote": "sessionsMu.Lock()"},
		},
		"repro": map[string]any{"path": ".redline/scenarios/demo.yaml"},
		"fix": map[string]any{
			"diff":     "--- a/gateway/session.go\n+++ b/gateway/session.go\n@@\n-var sessionsMu sync.Mutex\n+var sessionsMu [16]sync.Mutex\n",
			"accepted": true,
			"before":   map[string]any{"goodput": 1.00, "p99_ms": 240, "edge_load": 1.4},
			"after":    map[string]any{"goodput": 0.99, "p99_ms": 250, "edge_load": 2.4},
		},
		"edge": map[string]any{
			"load":          1.4,
			"capacity_loss": 2,
			"duration_s":    20,
			"cpu_cores":     8,
		},
		"replay_id":  "demo",
		"provenance": map[string]any{"redline_version": "0.1.0", "target_commit": "abc123", "seeds": []int{42}},
	}
}

// --- handlers ---

func (s *Server) handleInvestigations(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"investigations": []map[string]any{demoInvestigation()},
	})
}

func (s *Server) handleInvestigationDetail(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/investigations/")
	if id == "" || strings.Contains(id, "/") {
		http.Error(w, "bad investigation id", http.StatusBadRequest)
		return
	}
	if id != "demo" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, demoInvestigation())
}

func (s *Server) handleFindingDetail(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/findings/")
	if id == "" || strings.Contains(id, "/") {
		http.Error(w, "bad finding id", http.StatusBadRequest)
		return
	}
	if id != "demo" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, demoFinding())
}

func (s *Server) handleReplay(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/replay/")
	if id == "" || strings.Contains(id, "/") {
		http.Error(w, "bad replay id", http.StatusBadRequest)
		return
	}
	if id != "demo" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	bundle := replay.DemoBundle()
	// Clients that accept gzip get the compact wire format; others
	// get plain JSON so curl + the test harness stay simple.
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		defer gz.Close()
		if err := json.NewEncoder(gz).Encode(bundle); err != nil {
			// Already sent headers; log via the response writer error
			// has no place to go, so return silently.
			return
		}
		return
	}
	writeJSON(w, http.StatusOK, bundle)
}

// handleLive is the SSE stream. For the demo it emits one event per
// frame at 10 Hz, derived from the demo bundle, then closes. A real
// orchestrator would push live events here.
func (s *Server) handleLive(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/live/")
	if id == "" || strings.Contains(id, "/") {
		http.Error(w, "bad live id", http.StatusBadRequest)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	bundle := replay.DemoBundle()
	ctx := r.Context()
	// topology event first so the UI can lay out before the frames stream.
	writeSSE(w, flusher, "topology", bundle.Topology)

	tick := time.NewTicker(100 * time.Millisecond) // 10 Hz
	defer tick.Stop()
	for i := 0; i < len(bundle.Frames); i++ {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			writeSSE(w, flusher, "frame", bundle.Frames[i])
		}
	}
	writeSSE(w, flusher, "done", map[string]any{"run_id": id})
}

// --- helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeSSE(w http.ResponseWriter, f http.Flusher, event string, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
	f.Flush()
}
