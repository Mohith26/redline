// mcp.go implements `redline mcp`: an MCP server on stdio exposing the 5
// Section 18.2 tools, backed by real operations:
//
//   - redline_start spawns a detached `redline run <target> --profile P
//     --runs-dir D` (its own process group, output in D/.mcp/), waits for the
//     run to print its investigation id, and returns that id.
//   - redline_status and redline_findings read D/<id>/state.db and the
//     finding-*.json artifacts the run writes.
//   - redline_replay_url returns the file URL of D/<id>/finding-<fid>.replay.json.gz.
//   - redline_check runs `redline check --scenarios P` as a subprocess and
//     returns its exit status and markdown summary.
//
// stdout carries only JSON-RPC; every child process writes elsewhere.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Mohith26/redline/internal/mcp"
	"github.com/Mohith26/redline/internal/store"
)

func cmdMCP(args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	runsDir := fs.String("runs-dir", "runs", "root dir for per-investigation state")
	llm := fs.String("llm", "", "--llm mode passed to `redline run` (default: run's default)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	abs, err := filepath.Abs(*runsDir)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	s := mcp.NewServer()
	mcp.Wire(s, &localEngine{RunsDir: abs, Exe: exe, LLM: *llm, StartWait: 90 * time.Second})
	return s.Serve(context.Background(), os.Stdin, os.Stdout)
}

// localEngine implements mcp.Engine against the on-disk runs/ tree.
type localEngine struct {
	RunsDir   string
	Exe       string // redline binary used for run and check subprocesses
	LLM       string
	StartWait time.Duration
}

var invIDLine = regexp.MustCompile(`redline: investigation=(\S+)`)

// validID guards path joins against traversal.
var validID = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

func (e *localEngine) Start(ctx context.Context, req mcp.StartRequest) (string, error) {
	target, profile := req.Target, req.Profile
	if target == "" {
		return "", errors.New("target required")
	}
	isURL := false
	if u, err := url.Parse(target); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		// Ownership was already checked by mcp.CheckURLMode; `redline run`
		// verifies it again and rl-load a third time before any traffic.
		isURL = true
	}
	if profile != "fast" && profile != "standard" {
		return "", fmt.Errorf("profile must be fast or standard, got %q", profile)
	}
	logDir := filepath.Join(e.RunsDir, ".mcp")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return "", err
	}
	logPath := filepath.Join(logDir, fmt.Sprintf("start-%d.log", time.Now().UnixNano()))
	logf, err := os.Create(logPath)
	if err != nil {
		return "", err
	}
	defer logf.Close()
	args := []string{"run", target, "--profile", profile, "--runs-dir", e.RunsDir}
	if e.LLM != "" {
		args = append(args, "--llm", e.LLM)
	}
	if b := req.Budget.String(); b != "" {
		args = append(args, "--budget", b)
	}
	if isURL {
		if req.URL.OwnershipToken != "" {
			args = append(args, "--ownership-token", req.URL.OwnershipToken)
		}
		if req.URL.MaxRPS > 0 {
			args = append(args, "--max-rps", strconv.FormatFloat(req.URL.MaxRPS, 'f', -1, 64))
		}
		if req.URL.IOwnThis {
			args = append(args, "--i-own-this")
		}
	}
	cmd := exec.Command(e.Exe, args...)
	cmd.Stdout = logf
	cmd.Stderr = logf
	cmd.Stdin = nil
	// Own process group: the run outlives this MCP server and its signals.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	deadline := time.Now().Add(e.StartWait)
	for {
		b, _ := os.ReadFile(logPath)
		if m := invIDLine.FindSubmatch(b); m != nil {
			id := string(m[1])
			_ = os.WriteFile(filepath.Join(logDir, id+".log.path"), []byte(logPath), 0o644)
			return id, nil
		}
		select {
		case err := <-exited:
			b, _ := os.ReadFile(logPath)
			return "", fmt.Errorf("redline run exited before reporting an investigation id (%v): %s", err, tail(string(b), 800))
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("redline run (pid %d) did not report an investigation id within %s; log: %s", cmd.Process.Pid, e.StartWait, logPath)
		}
	}
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

func (e *localEngine) invDir(invID string) (string, error) {
	if !validID.MatchString(invID) {
		return "", fmt.Errorf("bad investigation id %q", invID)
	}
	d := filepath.Join(e.RunsDir, invID)
	if _, err := os.Stat(filepath.Join(d, "state.db")); err != nil {
		return "", fmt.Errorf("unknown investigation %q (no %s)", invID, filepath.Join(d, "state.db"))
	}
	return d, nil
}

func (e *localEngine) Status(ctx context.Context, invID string) (any, error) {
	dir, err := e.invDir(invID)
	if err != nil {
		return nil, err
	}
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		return nil, err
	}
	defer st.Close()
	inv, err := st.GetInvestigation(ctx, invID)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"id":       inv.ID,
		"state":    inv.State,
		"profile":  inv.Profile,
		"seed":     inv.Seed,
		"runs_dir": dir,
		"done":     inv.State == "DONE" || inv.State == "FAILED",
	}
	if evs, err := st.ListEvents(ctx, invID); err == nil {
		out["events"] = len(evs)
		var last []any
		for i := max(0, len(evs)-5); i < len(evs); i++ {
			last = append(last, evs[i])
		}
		out["last_events"] = last
	}
	if ids, err := findingIDs(dir); err == nil {
		out["findings"] = ids
	}
	if p, err := os.ReadFile(filepath.Join(e.RunsDir, ".mcp", invID+".log.path")); err == nil {
		out["log"] = string(p)
	}
	return out, nil
}

func findingIDs(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, ent := range ents {
		n := ent.Name()
		if !ent.IsDir() && strings.HasPrefix(n, "finding-") && strings.HasSuffix(n, ".json") && !strings.HasSuffix(n, ".replay.json") {
			ids = append(ids, strings.TrimSuffix(strings.TrimPrefix(n, "finding-"), ".json"))
		}
	}
	return ids, nil
}

func (e *localEngine) Findings(ctx context.Context, invID string) (any, error) {
	dir, err := e.invDir(invID)
	if err != nil {
		return nil, err
	}
	ids, err := findingIDs(dir)
	if err != nil {
		return nil, err
	}
	out := []any{}
	for _, id := range ids {
		b, err := os.ReadFile(filepath.Join(dir, "finding-"+id+".json"))
		if err != nil {
			continue
		}
		var v any
		if err := json.Unmarshal(b, &v); err == nil {
			out = append(out, v)
		}
	}
	return out, nil
}

func (e *localEngine) ReplayURL(ctx context.Context, findingID string) (string, error) {
	if !validID.MatchString(findingID) {
		return "", fmt.Errorf("bad finding id %q", findingID)
	}
	roots, err := os.ReadDir(e.RunsDir)
	if err != nil {
		return "", err
	}
	for _, r := range roots {
		if !r.IsDir() {
			continue
		}
		path := filepath.Join(e.RunsDir, r.Name(), "finding-"+findingID+".replay.json.gz")
		if _, err := os.Stat(path); err == nil {
			return (&url.URL{Scheme: "file", Path: path}).String(), nil
		}
	}
	return "", fmt.Errorf("finding %q has no replay bundle under %s", findingID, e.RunsDir)
}

func (e *localEngine) Check(ctx context.Context, scenariosPath string) (any, error) {
	if scenariosPath == "" {
		scenariosPath = ".redline/scenarios.yaml"
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(cctx, e.Exe, "check", "--scenarios", scenariosPath)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	out := map[string]any{
		"scenarios_path": scenariosPath,
		"ok":             err == nil,
		"summary":        stdout.String(),
	}
	if err != nil {
		out["error"] = err.Error()
		out["stderr_tail"] = tail(stderr.String(), 2000)
	}
	return out, nil
}
