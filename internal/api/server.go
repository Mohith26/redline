// Package api is the HTTP + SSE API Redline's web app talks to.
// It also serves the embedded Vite build on every non-API path so
// `redline serve` is a single binary with no external assets.
//
// The handlers in this file return fixtures for the demo investigation
// and dynamically-discovered data for the bench pages. Nothing in this
// file hard-codes a zoo target name: the `/api/examples` endpoint walks
// the bench/targets directory on disk, and `/api/bench/results` streams
// whatever JSON lives in the results tree. This keeps the Section 0A.8
// integrity rule intact.
package api

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Mohith26/redline/internal/replay"
)

// Dependency is a placeholder for stores the api will eventually
// consume (store, orchestrator, event bus). Keeping it open-ended
// means `redline serve` can call Start(addr, deps...) today without
// forcing a concrete interface here.
type Dependency any

// Options tunes the server behaviour. All fields are optional; zero
// values give the demo-fixture behaviour the existing tests depend on.
type Options struct {
	// RootDir is the Redline checkout root. Used to find bench/targets
	// (for /api/examples) and results/ (for /api/bench/results). If empty
	// the current working directory is used.
	RootDir string
	// RunsDir is where per-investigation finding bundles are written.
	// The /api/runs/{inv-id} endpoint reads from here. Empty disables it.
	RunsDir string
}

// Start runs the HTTP server at addr. It blocks until the server
// returns an error. The deps slice is accepted but ignored today;
// handlers return fixtures. This matches the W6 spec: "stubs that
// return fixtures are fine."
func Start(addr string, deps ...Dependency) error {
	return StartWith(addr, Options{}, deps...)
}

// StartWith is like Start but takes explicit Options so `redline serve`
// can pass --runs-dir and the server knows where to find bench targets.
func StartWith(addr string, opts Options, deps ...Dependency) error {
	srv := NewServerWith(opts, deps...)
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
	opts Options
	deps []Dependency

	// createdMu guards createdInvs. POST /api/investigations appends a
	// synthetic summary here so a fresh paste on StartPage can round-trip
	// through GET /api/investigations/{id} before the real orchestrator
	// is wired in.
	createdMu   sync.Mutex
	createdInvs map[string]map[string]any
}

// NewServer builds the handler without starting a listener. Tests
// use httptest.NewServer(srv) directly. Backwards-compatible shim that
// defers to NewServerWith with zero Options.
func NewServer(deps ...Dependency) *Server {
	return NewServerWith(Options{}, deps...)
}

// NewServerWith is the explicit constructor; takes Options.
func NewServerWith(opts Options, deps ...Dependency) *Server {
	s := &Server{
		mux:         http.NewServeMux(),
		opts:        opts,
		deps:        deps,
		createdInvs: map[string]map[string]any{},
	}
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
	s.mux.HandleFunc("/api/events", s.handleEvents)
	s.mux.HandleFunc("/api/examples", s.handleExamples)
	s.mux.HandleFunc("/api/bench/results", s.handleBenchResults)
	s.mux.HandleFunc("/api/runs/", s.handleRuns)
	s.mux.HandleFunc("/api/hypotheses/", s.handleHypotheses)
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

// demoHypotheses returns the case-board cards for the demo investigation.
// Kept here (not on the client) so the Case Board shows the same shape a
// real orchestrator would stream over SSE. Each entry mirrors the
// hypothesis schema: class, claim, evidence (file:line), state, verdict.
func demoHypotheses() []map[string]any {
	return []map[string]any{
		{
			"id":       "H0",
			"class":    "lock_contention",
			"title":    "Package mutex taken on every request",
			"claim":    "The gateway holds a package-level mutex on the request hot path; throughput falls as cores rise.",
			"evidence": map[string]any{"file": "gateway/session.go", "line": 88, "quote": "sessionsMu.Lock()"},
			"state":    "confirmed",
			"verdict":  "metastable",
			"finding":  "demo",
		},
		{
			"id":       "H1",
			"class":    "retry_amplification",
			"title":    "Client retries x3 with no backoff",
			"claim":    "The client retries 3 times with no backoff and a 1s timeout; during recovery this pins load above the cliff.",
			"evidence": map[string]any{"file": "gateway/client.go", "line": 21, "quote": "retries=3, backoff=none, timeout_ms=1000"},
			"state":    "testing",
			"verdict":  "",
		},
		{
			"id":       "H2",
			"class":    "pool_exhaustion",
			"title":    "Downstream pool size 4, 30 s acquire timeout",
			"claim":    "The mailbox connection pool is small and the acquire timeout is long enough to stall the whole fleet.",
			"evidence": map[string]any{"file": "mailbox/db.go", "line": 14, "quote": "maxOpen=4, timeout=30s"},
			"state":    "suspected",
			"verdict":  "",
		},
		{
			"id":       "H3",
			"class":    "cache_stampede",
			"title":    "Cold cache rebuild under load",
			"claim":    "On cache flush all N requests miss simultaneously; the rebuild work serializes on the same lock.",
			"evidence": map[string]any{"file": "gateway/cache.go", "line": 45, "quote": "if _, ok := cache.Get(k); !ok { rebuild(k) }"},
			"state":    "refuted",
			"verdict":  "",
		},
	}
}

// --- handlers ---

func (s *Server) handleInvestigations(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.createdMu.Lock()
		extras := make([]map[string]any, 0, len(s.createdInvs))
		for _, v := range s.createdInvs {
			extras = append(extras, v)
		}
		s.createdMu.Unlock()
		out := []map[string]any{demoInvestigation()}
		out = append(out, extras...)
		writeJSON(w, http.StatusOK, map[string]any{"investigations": out})
	case http.MethodPost:
		// Accept a JSON body of the shape {"target": "<path-or-url>"} and
		// synthesize an investigation summary. The real orchestrator is a
		// separate workstream; we just want StartPage to be able to pretend
		// it kicked off an investigation and route to /investigation/:id.
		var body struct {
			Target  string `json:"target"`
			Profile string `json:"profile"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil && err != io.EOF {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		id := fmt.Sprintf("inv-%d", time.Now().UnixNano())
		if body.Profile == "" {
			body.Profile = "fast"
		}
		inv := map[string]any{
			"id":         id,
			"target":     map[string]any{"kind": "link", "ref": body.Target},
			"profile":    body.Profile,
			"state":      "RUNNING",
			"created_at": time.Now().UTC().Format(time.RFC3339),
			"budget":     map[string]any{"runs": 30, "llm_tokens": 400000, "llm_usd": 0},
			"phase":      "Map",
			"elapsed_s":  0,
			"runs_used":  0,
			"tokens":     0,
			"dollars":    0.0,
		}
		s.createdMu.Lock()
		s.createdInvs[id] = inv
		s.createdMu.Unlock()
		writeJSON(w, http.StatusCreated, inv)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleInvestigationDetail(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/investigations/")
	if id == "" || strings.Contains(id, "/") {
		http.Error(w, "bad investigation id", http.StatusBadRequest)
		return
	}
	if id == "demo" {
		writeJSON(w, http.StatusOK, demoInvestigation())
		return
	}
	s.createdMu.Lock()
	inv, ok := s.createdInvs[id]
	s.createdMu.Unlock()
	if !ok {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, inv)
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
	// Every unknown replay id falls back to the demo bundle today. That
	// lets a freshly-created investigation render its live view even
	// before any real frames are recorded.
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
	s.streamInvestigation(w, r, id)
}

// handleEvents is the SSE stream aliased by query (`?inv=<id>`). The
// SPEC Section 17 asks for `/api/events?inv=<id>`; this matches that
// name while the path-style /api/live/{id} keeps working.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("inv")
	if id == "" {
		http.Error(w, "missing ?inv=", http.StatusBadRequest)
		return
	}
	s.streamInvestigation(w, r, id)
}

// streamInvestigation writes an SSE stream of topology + per-frame
// events, optionally followed by hypothesis and phase events so the
// Case Board + Phase Rail animate. On an unknown id the demo bundle
// is used so SPA deep-links do not 404 the live view.
func (s *Server) streamInvestigation(w http.ResponseWriter, r *http.Request, id string) {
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
	writeSSE(w, flusher, "topology", bundle.Topology)
	// Initial hypothesis set + initial phase so the UI paints before frames.
	writeSSE(w, flusher, "hypotheses", demoHypotheses())
	writeSSE(w, flusher, "phase", map[string]any{"name": "Map", "elapsed_s": 0, "runs_used": 0, "tokens": 0, "dollars": 0.0})

	tick := time.NewTicker(100 * time.Millisecond) // 10 Hz
	defer tick.Stop()
	// phasePlan walks the six phases over the demo bundle timeline.
	phases := []string{"Map", "Suspect", "Test", "Trace", "Fix", "Verify"}
	phaseTs := []float64{0, 3, 8, 18, 24, 28}
	lastPhase := -1
	for i := 0; i < len(bundle.Frames); i++ {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			f := bundle.Frames[i]
			writeSSE(w, flusher, "frame", f)
			pi := currentPhase(f.T, phaseTs)
			if pi != lastPhase {
				lastPhase = pi
				writeSSE(w, flusher, "phase", map[string]any{
					"name":      phases[pi],
					"elapsed_s": f.T,
					"runs_used": 1 + pi*2,
					"tokens":    pi * 3100,
					"dollars":   0.0,
				})
			}
		}
	}
	writeSSE(w, flusher, "done", map[string]any{"run_id": id})
}

// currentPhase picks the phase index whose start time is the greatest
// start time <= t. phaseTs must be sorted ascending.
func currentPhase(t float64, phaseTs []float64) int {
	idx := 0
	for i, ts := range phaseTs {
		if t >= ts {
			idx = i
		}
	}
	return idx
}

// handleExamples scans the bench/targets directory and returns the
// list of discovered targets (one per subdir with a target.yaml inside).
// Importantly, this handler does not hard-code any target names; it
// trusts whatever the filesystem says. This preserves Section 0A.8.
func (s *Server) handleExamples(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	root := s.opts.RootDir
	if root == "" {
		if wd, err := os.Getwd(); err == nil {
			root = wd
		}
	}
	// Walk up looking for a directory containing bench/targets to be
	// friendly to `redline serve` launched from a nested directory.
	targetsDir := findBenchTargets(root)
	examples := []map[string]any{}
	if targetsDir != "" {
		entries, err := os.ReadDir(targetsDir)
		if err == nil {
			for _, e := range entries {
				if !e.IsDir() {
					continue
				}
				name := e.Name()
				if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
					continue
				}
				yamlPath := filepath.Join(targetsDir, name, "target.yaml")
				st, err := os.Stat(yamlPath)
				if err != nil || st.IsDir() {
					continue
				}
				description := readTargetDescription(filepath.Join(targetsDir, name))
				examples = append(examples, map[string]any{
					"name":        name,
					"path":        filepath.Join("bench", "targets", name),
					"yaml":        yamlPath,
					"description": description,
				})
			}
		}
	}
	sort.Slice(examples, func(i, j int) bool { return examples[i]["name"].(string) < examples[j]["name"].(string) })
	writeJSON(w, http.StatusOK, map[string]any{"examples": examples})
}

// readTargetDescription returns a short description for a target; the
// first non-empty heading line in README.md or an empty string.
func readTargetDescription(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "README.md"))
	if err != nil {
		return ""
	}
	lines := strings.Split(string(data), "\n")
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		t = strings.TrimLeft(t, "# ")
		if t == "" {
			continue
		}
		if len(t) > 160 {
			t = t[:160] + "..."
		}
		return t
	}
	return ""
}

// findBenchTargets walks up from start looking for a `bench/targets`
// directory. Returns the absolute path or "" if not found.
func findBenchTargets(start string) string {
	dir := start
	for {
		candidate := filepath.Join(dir, "bench", "targets")
		if st, err := os.Stat(candidate); err == nil && st.IsDir() {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// handleBenchResults streams the latest bench matrix (results/S1.json)
// back to the client. If the file is missing it falls back to the
// pre-integrity-fix snapshot in results/superseded so the bench page
// always has something to render. Finally, if neither exists, a
// synthetic empty-but-valid matrix is returned so the UI can show a
// "no runs yet" message without crashing.
func (s *Server) handleBenchResults(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	root := s.opts.RootDir
	if root == "" {
		if wd, err := os.Getwd(); err == nil {
			root = wd
		}
	}
	resultsDir := findResultsDir(root)
	candidates := []string{}
	if resultsDir != "" {
		candidates = append(candidates,
			filepath.Join(resultsDir, "S1.json"),
			filepath.Join(resultsDir, "superseded", "S1.json.premature-1"),
		)
	}
	var raw []byte
	for _, p := range candidates {
		b, err := os.ReadFile(p)
		if err == nil {
			raw = b
			break
		}
	}
	if raw == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"study": "S1",
			"title": "No bench results on disk yet",
			"cells": []any{},
			"note":  "Place results/S1.json in the project root to populate this view.",
		})
		return
	}
	// Return the raw JSON verbatim so the client sees whatever shape
	// exists on disk (results/S1.json can grow fields over time).
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		http.Error(w, "bench results: "+err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

// findResultsDir walks up from start looking for a `results` directory
// alongside a go.mod. Returns absolute path or "" if not found.
func findResultsDir(start string) string {
	dir := start
	for {
		resDir := filepath.Join(dir, "results")
		goMod := filepath.Join(dir, "go.mod")
		stRes, errRes := os.Stat(resDir)
		_, errMod := os.Stat(goMod)
		if errRes == nil && stRes.IsDir() && errMod == nil {
			return resDir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// handleRuns returns a stub list of run entries for an investigation.
// If RunsDir is configured and an inv-id subdir exists, the directory
// listing is used; otherwise a demo payload describing the one-run
// demo investigation is returned so the UI can show a Runs tab.
func (s *Server) handleRuns(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/runs/")
	if id == "" || strings.Contains(id, "/") {
		http.Error(w, "bad investigation id", http.StatusBadRequest)
		return
	}
	runs := []map[string]any{}
	if s.opts.RunsDir != "" {
		invDir := filepath.Join(s.opts.RunsDir, id)
		if entries, err := os.ReadDir(invDir); err == nil {
			for _, e := range entries {
				if !e.IsDir() {
					continue
				}
				runs = append(runs, map[string]any{
					"run_id": e.Name(),
					"path":   filepath.Join(invDir, e.Name()),
				})
			}
		}
	}
	if len(runs) == 0 && id == "demo" {
		// Synthesise two runs for the demo so the page has content.
		runs = []map[string]any{
			{"run_id": "r1", "profile": "fast", "verdict": "stable", "goodput": 1.00, "load": 1.0},
			{"run_id": "r2", "profile": "fast", "verdict": "metastable", "goodput": 0.21, "load": 1.4},
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"investigation_id": id, "runs": runs})
}

// handleHypotheses returns the current Case-Board content for a given
// investigation id. Today the demo investigation always returns the
// same fixture; a future orchestrator would mutate this per step.
func (s *Server) handleHypotheses(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/hypotheses/")
	if id == "" || strings.Contains(id, "/") {
		http.Error(w, "bad investigation id", http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"investigation_id": id, "hypotheses": demoHypotheses()})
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
