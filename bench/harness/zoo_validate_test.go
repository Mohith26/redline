//go:build zoovalidate

// Package harness: zoo_validate_test.go runs the full zoo validation under the
// `zoovalidate` build tag. Invoke with:
//
//   go test -tags=zoovalidate -run TestZooValidateAll ./bench/harness/ -timeout 90m -v \
//     -args --targets=mailgate,retrystorm,... --out=results/zoo_validation.json
//
// Without the tag it compiles out so `go test ./...` does not touch Docker.
package harness

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

var (
	flagTargets       = flag.String("targets", "", "comma-separated target names; empty=all 15")
	flagOut           = flag.String("out", "results/zoo_validation.json", "path to write results JSON")
	flagBaselineSecs  = flag.Int("baseline-secs", 10, "duration of baseline measurement window")
	flagTriggerSecs   = flag.Int("trigger-secs", 25, "duration of trigger measurement window")
	flagRepeats       = flag.Int("repeats", 3, "number of baseline + trigger repeats per target")
	flagBinary        = flag.String("rl-load", "", "absolute path to rl-load binary (default: ./bin/rl-load from repo root)")
	flagPerTargetMin  = flag.Int("per-target-min", 10, "per-target budget in minutes")
)

func TestZooValidateAll(t *testing.T) {
	root, err := repoRootFromCWD()
	if err != nil {
		t.Fatalf("locate repo root: %v", err)
	}
	targetsRoot := filepath.Join(root, "bench", "targets")
	allDirs, err := listTargetDirs(targetsRoot)
	if err != nil {
		t.Fatalf("list targets: %v", err)
	}
	selected := allDirs
	if *flagTargets != "" {
		wanted := map[string]bool{}
		for _, n := range strings.Split(*flagTargets, ",") {
			wanted[strings.TrimSpace(n)] = true
		}
		var sel []string
		for _, d := range allDirs {
			if wanted[filepath.Base(d)] {
				sel = append(sel, d)
			}
		}
		selected = sel
	}
	if len(selected) == 0 {
		t.Fatalf("no targets selected")
	}
	rlLoad := *flagBinary
	if rlLoad == "" {
		rlLoad = filepath.Join(root, "bin", "rl-load")
	}
	if _, err := os.Stat(rlLoad); err != nil {
		t.Fatalf("rl-load binary missing at %s (build with: make build)", rlLoad)
	}
	// Verify docker is up.
	if err := exec.Command("docker", "version").Run(); err != nil {
		t.Fatalf("docker not available: %v", err)
	}

	opts := DefaultValidateOptions()
	opts.BinaryRLLoad = rlLoad
	opts.BaselineSecs = *flagBaselineSecs
	opts.TriggerSecs = *flagTriggerSecs
	opts.Repeats = *flagRepeats
	opts.PerTargetBudget = time.Duration(*flagPerTargetMin) * time.Minute

	ctx := context.Background()
	results := ValidateAll(ctx, selected, opts)

	// Compose the output JSON.
	commit := gitHead(root)
	out := struct {
		RunAt          string      `json:"run_at"`
		RedlineCommit  string      `json:"redline_commit"`
		Targets        []ZooResult `json:"targets"`
		BaselineSecs   int         `json:"baseline_secs"`
		TriggerSecs    int         `json:"trigger_secs"`
		Repeats        int         `json:"repeats"`
	}{
		RunAt:         time.Now().UTC().Format(time.RFC3339),
		RedlineCommit: commit,
		Targets:       results,
		BaselineSecs:  *flagBaselineSecs,
		TriggerSecs:   *flagTriggerSecs,
		Repeats:       *flagRepeats,
	}
	outPath := *flagOut
	if !filepath.IsAbs(outPath) {
		outPath = filepath.Join(root, outPath)
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		t.Fatalf("mkdir output: %v", err)
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatalf("marshal results: %v", err)
	}
	if err := os.WriteFile(outPath, b, 0o644); err != nil {
		t.Fatalf("write results: %v", err)
	}
	fmt.Printf("\nwrote %s with %d targets\n", outPath, len(results))

	// Fail the test if any zoo target did not meet acceptance (2-of-3 trigger + 3-of-3 baseline),
	// but only after writing the JSON so partial results are preserved.
	fails := 0
	for _, r := range results {
		if r.Kind == "control" {
			if r.BaselineStableCount < *flagRepeats {
				t.Errorf("control %s baseline STABLE=%d/%d", r.Name, r.BaselineStableCount, *flagRepeats)
				fails++
			}
			continue
		}
		if r.BaselineStableCount < *flagRepeats {
			t.Errorf("target %s baseline STABLE=%d/%d (need %d)", r.Name, r.BaselineStableCount, *flagRepeats, *flagRepeats)
			fails++
		}
		if r.TriggerVerdictCount < 2 {
			t.Errorf("target %s trigger %s=%d/%d (need >=2)", r.Name, r.ExpectedVerdict, r.TriggerVerdictCount, *flagRepeats)
			fails++
		}
	}
	if fails > 0 {
		t.Logf("%d failures across %d targets", fails, len(results))
	}
}

func repoRootFromCWD() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for d := cwd; d != "/"; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d, nil
		}
	}
	return "", fmt.Errorf("no go.mod found walking up from %s", cwd)
}

func listTargetDirs(root string) ([]string, error) {
	ents, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	// Required 15 targets only (12 zoo + 3 controls); skip "echo" etc.
	wanted := map[string]bool{
		"mailgate": true, "retrystorm": true, "stampede": true, "poolhog": true, "unboundq": true,
		"sinkhole": true, "coldstart": true, "timeoutcascade": true, "gcspiral": true,
		"liarhealth": true, "fanout": true, "herdlock": true,
		"clean-go": true, "clean-py": true, "clean-node": true,
	}
	var dirs []string
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if !wanted[e.Name()] {
			continue
		}
		dirs = append(dirs, filepath.Join(root, e.Name()))
	}
	sort.Strings(dirs)
	return dirs, nil
}

func gitHead(root string) string {
	out, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}
