//go:build integration

// Integration test: full end-to-end run of `redline run bench/targets/retrystorm`.
// Requires Docker Desktop running and the rl-load binary built next to
// bin/redline. Gated by the `integration` build tag so plain `go test ./...`
// stays fast and Docker-free.
//
// Run with: go test -tags integration ./cmd/redline/
package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestRunRetrystormE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	// Ensure docker is reachable.
	if err := exec.Command("docker", "info").Run(); err != nil {
		t.Skipf("docker not available: %v", err)
	}

	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	// Build binaries if missing.
	build := exec.Command("go", "build", "-o", "bin/redline", "./cmd/redline")
	build.Dir = repo
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build redline: %v: %s", err, out)
	}
	build = exec.Command("go", "build", "-o", "bin/rl-load", "./cmd/rl-load")
	build.Dir = repo
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build rl-load: %v: %s", err, out)
	}

	outDir := t.TempDir()
	cmd := exec.Command(filepath.Join(repo, "bin", "redline"),
		"run", "bench/targets/retrystorm",
		"--profile", "fast",
		"--llm", "cassette",
		"--runs-dir", outDir,
	)
	cmd.Dir = repo
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("redline run: %v", err)
		}
	case <-time.After(25 * time.Minute):
		t.Fatal("timed out after 25 minutes")
	}

	// Verify artifacts exist.
	dirs, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) == 0 {
		t.Fatal("no run dir created")
	}
	runDir := filepath.Join(outDir, dirs[0].Name())
	mustHave := []string{"state.db", "baseline_verdict.json", "servicemap.json", "hypothesis.json"}
	for _, f := range mustHave {
		if _, err := os.Stat(filepath.Join(runDir, f)); err != nil {
			t.Errorf("missing %s: %v", f, err)
		}
	}
	// A finding file and replay bundle should also be present.
	ents, _ := os.ReadDir(runDir)
	var sawFinding, sawReplay bool
	for _, e := range ents {
		if filepath.Ext(e.Name()) == ".json" && len(e.Name()) > 8 && e.Name()[:8] == "finding-" {
			sawFinding = true
		}
		if filepath.Ext(e.Name()) == ".gz" {
			sawReplay = true
		}
	}
	if !sawFinding {
		t.Error("no finding-*.json produced")
	}
	if !sawReplay {
		t.Error("no replay bundle produced")
	}
}
