// mcp.go implements `redline mcp`. It starts mcp.Serve on stdio with the
// 5 Redline tools wired to a local Engine that talks to the store and the
// run pipeline in this process.
//
// Spec Section 18.2 names these tools: redline_start, redline_status,
// redline_findings, redline_replay_url, redline_check. The engine is small:
// start spawns `redline run ...` as a child so the caller gets a detached
// run; status reads from runs/<id>/state.db.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/Mohith26/redline/internal/mcp"
	"github.com/Mohith26/redline/internal/store"
)

func cmdMCP(args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	runsDir := fs.String("runs-dir", "runs", "root dir for per-investigation state")
	if err := fs.Parse(args); err != nil {
		return err
	}
	s := mcp.NewServer()
	mcp.Wire(s, &localEngine{RunsDir: *runsDir})
	return s.Serve(context.Background(), os.Stdin, os.Stdout)
}

// localEngine implements mcp.Engine against the on-disk runs/ tree.
type localEngine struct {
	RunsDir string
}

func (e *localEngine) Start(ctx context.Context, target, profile string, budgetRuns int) (string, error) {
	if target == "" {
		return "", errors.New("target required")
	}
	// Spawn `redline run <target> --profile <profile>` detached from us.
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	args := []string{"run", target, "--profile", profile}
	cmd := exec.Command(exe, args...)
	if err := cmd.Start(); err != nil {
		return "", err
	}
	// Return a placeholder id; the started process logs its real id to stdout.
	return fmt.Sprintf("spawned pid=%d", cmd.Process.Pid), nil
}

func (e *localEngine) Status(ctx context.Context, invID string) (any, error) {
	st, err := e.open(invID)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	inv, err := st.GetInvestigation(ctx, invID)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"id":    inv.ID,
		"state": inv.State,
		"profile": inv.Profile,
		"seed":  inv.Seed,
	}, nil
}

func (e *localEngine) Findings(ctx context.Context, invID string) (any, error) {
	st, err := e.open(invID)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	// Findings are stored as artifacts named "finding.<id>".
	// There is no "list artifacts" helper on the store, so we fall back to
	// scanning runs/<invID> for finding-*.json files.
	dir := filepath.Join(e.RunsDir, invID)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []any
	for _, ent := range ents {
		if ent.IsDir() {
			continue
		}
		if filepath.Ext(ent.Name()) != ".json" {
			continue
		}
		if len(ent.Name()) < 8 || ent.Name()[:8] != "finding-" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, ent.Name()))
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
	// Scan runs/*/finding-*.replay.json.gz and pick the match.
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
			abs, _ := filepath.Abs(path)
			return "file://" + abs, nil
		}
	}
	return "", fmt.Errorf("finding %q has no replay bundle", findingID)
}

func (e *localEngine) Check(ctx context.Context, scenariosPath string) (any, error) {
	// Run cmdCheck in-process by calling its implementation; keep output in
	// a return value instead of stdout.
	out := map[string]any{"scenarios_path": scenariosPath}
	if err := cmdCheck([]string{"--scenarios", scenariosPath}); err != nil {
		out["ok"] = false
		out["error"] = err.Error()
		return out, nil
	}
	out["ok"] = true
	return out, nil
}

func (e *localEngine) open(invID string) (*store.Store, error) {
	return store.Open(filepath.Join(e.RunsDir, invID, "state.db"))
}
