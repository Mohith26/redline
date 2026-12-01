// Package api is the HTTP + SSE API Redline's web app talks to.
// It also serves the embedded Vite build on every non-API path so
// `redline serve` is a single binary with no external assets.
//
// Every response is built from artifacts on disk: investigation
// directories under Options.RunsDir (written by `redline run`) and
// results/*.json under the repository root. There are no fixtures and no
// demo fallbacks: an unknown id is a 404. Nothing in this file branches on
// a zoo target name (Section 0A.8).
package api

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Dependency is accepted for API compatibility with earlier callers.
type Dependency any

// Starter launches `redline run` for a target and returns the new
// investigation id. Tests inject a fake; the default execs this binary.
type Starter func(target, profile, method string) (string, error)

// Options tunes the server behaviour.
type Options struct {
	// RootDir is the Redline checkout root, used to find bench/targets
	// (for /api/examples) and results/ (for the bench and study views).
	// Empty means the current working directory.
	RootDir string
	// RunsDir is where `redline run` writes investigation directories.
	// Empty means no investigations are served.
	RunsDir string
	// Start, when set, replaces the default exec-based starter.
	Start Starter
}

// Start runs the HTTP server at addr with default options.
func Start(addr string, deps ...Dependency) error {
	return StartWith(addr, Options{}, deps...)
}

// StartWith is like Start but takes explicit Options.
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

	startMu  sync.Mutex
	startErr map[string]string
}

// NewServer builds the handler with default options.
func NewServer(deps ...Dependency) *Server { return NewServerWith(Options{}, deps...) }

// NewServerWith builds the handler with explicit options.
func NewServerWith(opts Options, deps ...Dependency) *Server {
	if opts.RootDir == "" {
		if wd, err := os.Getwd(); err == nil {
			opts.RootDir = wd
		}
	}
	if opts.RunsDir != "" {
		if abs, err := filepath.Abs(opts.RunsDir); err == nil {
			opts.RunsDir = abs
		}
	}
	s := &Server{mux: http.NewServeMux(), opts: opts, startErr: map[string]string{}}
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
	s.mux.HandleFunc("/api/featured", s.handleFeatured)
	s.mux.HandleFunc("/api/examples", s.handleExamples)
	s.mux.HandleFunc("/api/bench/results", s.handleBenchResults)
	s.mux.HandleFunc("/api/results/", s.handleResult)
	s.mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	s.mux.Handle("/", s.spaHandler())
}

// missingWebAssets lists the /assets/ files index.html references that the
// embedded build does not contain (a `go build` without `make web`).
func missingWebAssets(dist fs.FS) []string {
	b, err := fs.ReadFile(dist, "index.html")
	if err != nil {
		return []string{"index.html"}
	}
	var missing []string
	for _, m := range assetRefRE.FindAllStringSubmatch(string(b), -1) {
		if _, err := fs.Stat(dist, m[1]); err != nil {
			missing = append(missing, m[1])
		}
	}
	return missing
}

var assetRefRE = regexp.MustCompile(`(?:src|href)="/(assets/[^"]+)"`)

// webNotBuiltPage is served instead of a blank page when the embedded web
// build has no assets.
const webNotBuiltPage = `<!doctype html><html lang="en"><head><meta charset="UTF-8"><title>Redline: web assets not built</title></head>
<body style="font-family:system-ui,sans-serif;max-width:40rem;margin:4rem auto;line-height:1.5">
<h1>Web assets not built</h1>
<p>This redline binary was built without the web app. Run <code>make web</code> (needs pnpm), then <code>go build ./cmd/redline</code> again.</p>
<p>The JSON API under <code>/api/</code> works without it.</p>
</body></html>
`

func (s *Server) spaHandler() http.Handler {
	dist := WebDist()
	// REDLINE_WEB_DIR serves a built web app from disk instead of the
	// embedded copy (development: rebuild the web app without relinking).
	if d := os.Getenv("REDLINE_WEB_DIR"); d != "" {
		if _, err := os.Stat(filepath.Join(d, "index.html")); err == nil {
			dist = os.DirFS(d)
		}
	}
	fileServer := http.FileServer(http.FS(dist))
	missing := missingWebAssets(dist)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if len(missing) > 0 && !strings.HasPrefix(p, "assets/") {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, webNotBuiltPage)
			return
		}
		if p == "" {
			p = "index.html"
		}
		if _, err := fs.Stat(dist, p); err != nil {
			r2 := *r
			r2.URL.Path = "/"
			fileServer.ServeHTTP(w, &r2)
			return
		}
		fileServer.ServeHTTP(w, r)
	})
}

// --- investigations ---

func (s *Server) listInvestigations() []*Investigation {
	var out []*Investigation
	for _, d := range scanRuns(s.opts.RunsDir) {
		if inv, err := loadInvestigation(d); err == nil {
			out = append(out, inv)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out
}

func (s *Server) loadByID(id string) (*Investigation, error) {
	id = strings.TrimPrefix(id, "find_")
	dir, err := findInvDir(s.opts.RunsDir, id)
	if err != nil {
		return nil, err
	}
	return loadInvestigation(dir)
}

func (s *Server) handleInvestigations(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		invs := s.listInvestigations()
		if invs == nil {
			invs = []*Investigation{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"investigations": invs, "runs_dir_set": s.opts.RunsDir != ""})
	case http.MethodPost:
		var body struct {
			Target  string `json:"target"`
			Profile string `json:"profile"`
			Method  string `json:"method"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil && err != io.EOF {
			writeErr(w, http.StatusBadRequest, "request body is not valid JSON")
			return
		}
		body.Target = strings.TrimSpace(body.Target)
		if body.Target == "" {
			writeErr(w, http.StatusBadRequest, "paste a repo, image, or compose path to start")
			return
		}
		if body.Profile == "" {
			body.Profile = "fast"
		}
		if body.Profile != "fast" && body.Profile != "standard" {
			writeErr(w, http.StatusBadRequest, "profile must be fast or standard")
			return
		}
		if body.Method == "" {
			body.Method = "team"
		}
		if !regexp.MustCompile(`^(random|sweep|single_agent|team)$`).MatchString(body.Method) {
			writeErr(w, http.StatusBadRequest, "method must be random, sweep, single_agent, or team")
			return
		}
		if s.opts.RunsDir == "" {
			writeErr(w, http.StatusServiceUnavailable, "this server was started without --runs-dir, so it cannot start investigations")
			return
		}
		start := s.opts.Start
		if start == nil {
			start = s.execStart
		}
		id, err := start(body.Target, body.Profile, body.Method)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"id": id})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// execStart runs `<this binary> run <target>` in the background and waits
// for its investigation directory (named inv_<ts>_<pid>) to appear.
func (s *Server) execStart(target, profile, method string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("cannot locate the redline binary: %v", err)
	}
	logPath := filepath.Join(s.opts.RunsDir, fmt.Sprintf(".serve-run-%d.log", time.Now().UnixNano()))
	logf, err := os.Create(logPath)
	if err != nil {
		return "", fmt.Errorf("cannot write run log in %s: %v", s.opts.RunsDir, err)
	}
	cmd := exec.Command(exe, "run", "--profile", profile, "--method", method, "--runs-dir", s.opts.RunsDir, target)
	cmd.Dir = s.opts.RootDir
	cmd.Stdout = logf
	cmd.Stderr = logf
	if err := cmd.Start(); err != nil {
		logf.Close()
		return "", fmt.Errorf("redline run did not start: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait(); logf.Close() }()
	suffix := fmt.Sprintf("_%d", cmd.Process.Pid)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		entries, _ := os.ReadDir(s.opts.RunsDir)
		for _, e := range entries {
			if e.IsDir() && strings.HasPrefix(e.Name(), "inv_") && strings.HasSuffix(e.Name(), suffix) {
				return e.Name(), nil
			}
		}
		select {
		case err := <-exited:
			tail := lastLines(logPath, 6)
			if err == nil {
				err = errors.New("exited before creating an investigation")
			}
			return "", fmt.Errorf("redline run failed: %v. %s", err, tail)
		case <-time.After(200 * time.Millisecond):
		}
	}
	return "", fmt.Errorf("redline run is running (pid %d) but has not created an investigation after 20 s; see %s", cmd.Process.Pid, logPath)
}

func lastLines(p string, n int) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " / ")
}

func (s *Server) handleInvestigationDetail(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/investigations/")
	inv, err := s.loadByID(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "no investigation "+id+" in the runs directory")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"investigation": inv, "cards": caseBoard(inv)})
}

func (s *Server) handleFindingDetail(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/findings/")
	inv, err := s.loadByID(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "no finding "+id)
		return
	}
	fv, err := buildFindingView(inv)
	if err != nil {
		writeErr(w, http.StatusNotFound, "investigation "+inv.ID+" has no finding yet")
		return
	}
	writeJSON(w, http.StatusOK, fv)
}

// handleReplay serves /api/replay/{inv}?run={run}. Without ?run it serves
// the investigation's key run.
func (s *Server) handleReplay(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/replay/")
	inv, err := s.loadByID(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "no investigation "+id)
		return
	}
	runID := r.URL.Query().Get("run")
	if runID == "" {
		runID = inv.KeyRun
	}
	b, err := buildBundle(inv, runID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "no run "+runID+" in "+inv.ID)
		return
	}
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", inv.ID+"-"+runID+".replay.json"))
	}
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		defer gz.Close()
		_ = json.NewEncoder(gz).Encode(b)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

// handleFeatured names the investigation the Start page offers as
// "watch a recorded investigation": the finished investigation whose key
// run shows the largest measured drop in tail goodput relative to its
// baseline runs. The choice and its reason come only from measured stats.
func (s *Server) handleFeatured(w http.ResponseWriter, r *http.Request) {
	var best *Investigation
	var bestDrop float64
	var reason string
	for _, inv := range s.listInvestigations() {
		if !inv.Done || inv.finding == nil {
			continue
		}
		kr := inv.run(inv.KeyRun)
		if kr == nil {
			continue
		}
		var base float64
		n := 0
		for _, rr := range inv.Runs {
			if rr.Baseline {
				base += rr.Stats.GoodputMedian
				n++
			}
		}
		if n == 0 {
			continue
		}
		base /= float64(n)
		drop := base - kr.Stats.GoodputTail
		// Ties (many runs drop all the way to zero) go to the investigation
		// with the most complete record: a recorded fix and verify runs.
		if fv, err := buildFindingView(inv); err == nil {
			if fv.Fix != nil {
				drop += 0.01
			}
			if fv.FixRun != "" {
				drop += 0.01
			}
		}
		if drop > bestDrop {
			best, bestDrop = inv, drop
			reason = fmt.Sprintf("baseline goodput %.2f; run %s at %.2fx ends at %.2f", base, kr.ID, kr.LoadX, kr.Stats.GoodputTail)
		}
	}
	if best == nil {
		writeErr(w, http.StatusNotFound, "no finished investigation with a measured goodput drop in the runs directory")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": best.ID, "target": best.Target, "reason": reason})
}

// --- examples, bench, results ---

func (s *Server) handleExamples(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	targetsDir := findBenchTargets(s.opts.RootDir)
	examples := []map[string]any{}
	if targetsDir != "" {
		entries, _ := os.ReadDir(targetsDir)
		for _, e := range entries {
			name := e.Name()
			if !e.IsDir() || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				continue
			}
			if st, err := os.Stat(filepath.Join(targetsDir, name, "target.yaml")); err != nil || st.IsDir() {
				continue
			}
			examples = append(examples, map[string]any{
				"name":        name,
				"path":        filepath.Join("bench", "targets", name),
				"description": readTargetDescription(filepath.Join(targetsDir, name)),
			})
		}
	}
	sort.Slice(examples, func(i, j int) bool { return examples[i]["name"].(string) < examples[j]["name"].(string) })
	writeJSON(w, http.StatusOK, map[string]any{"examples": examples})
}

// readTargetDescription returns the first prose line of README.md (not a
// heading), trimmed to one sentence-ish length.
func readTargetDescription(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "README.md"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "```") || strings.HasPrefix(t, "|") {
			continue
		}
		if len(t) > 180 {
			t = t[:180] + "..."
		}
		return t
	}
	return ""
}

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

// handleBenchResults returns results/S1.json verbatim plus a "links" map
// from cell index to the investigation that most likely produced it.
// Matching uses (target, hypothesis id) and the closest wall time; it is
// reported as a match, not a recorded link, because S1 cells do not yet
// store their investigation id.
func (s *Server) handleBenchResults(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	resultsDir := findResultsDir(s.opts.RootDir)
	raw, err := os.ReadFile(filepath.Join(resultsDir, "S1.json"))
	if resultsDir == "" || err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"study": "S1", "cells": []any{}, "missing": true})
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		writeErr(w, http.StatusInternalServerError, "results/S1.json is not valid JSON: "+err.Error())
		return
	}
	cells, _ := payload["cells"].([]any)
	links := map[string]any{}
	if len(cells) > 0 {
		invs := s.listInvestigations()
		for i, c := range cells {
			cm, _ := c.(map[string]any)
			if id, ok := cm["investigation_id"].(string); ok && id != "" {
				links[fmt.Sprint(i)] = map[string]any{"id": id, "how": "recorded"}
				continue
			}
			tgt, _ := cm["target"].(string)
			hyp, _ := cm["hypothesis_citation"].(string)
			wall, _ := cm["wall_s"].(float64)
			var best *Investigation
			bd := 1e18
			for _, inv := range invs {
				if inv.Target != tgt || inv.finding == nil {
					continue
				}
				if h, _ := inv.finding["hypothesis_id"].(string); h != hyp {
					continue
				}
				d := inv.ElapsedS - wall
				if d < 0 {
					d = -d
				}
				if d < bd {
					best, bd = inv, d
				}
			}
			if best != nil && bd <= 0.1*wall+5 {
				links[fmt.Sprint(i)] = map[string]any{"id": best.ID, "how": "matched"}
			}
		}
	}
	payload["links"] = links
	writeJSON(w, http.StatusOK, payload)
}

var resultNameRe = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// handleResult serves results/<name>.json verbatim.
func (s *Server) handleResult(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/results/"), ".json")
	resultsDir := findResultsDir(s.opts.RootDir)
	if !resultNameRe.MatchString(name) || resultsDir == "" {
		writeErr(w, http.StatusNotFound, "no result "+name)
		return
	}
	raw := rawJSONFile(filepath.Join(resultsDir, name+".json"))
	if raw == nil {
		writeErr(w, http.StatusNotFound, "no result "+name)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

func findResultsDir(start string) string {
	dir := start
	for {
		resDir := filepath.Join(dir, "results")
		stRes, errRes := os.Stat(resDir)
		_, errMod := os.Stat(filepath.Join(dir, "go.mod"))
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

// --- helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func writeSSE(w io.Writer, f http.Flusher, event string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return err
	}
	f.Flush()
	return nil
}
