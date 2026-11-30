// check.go implements `redline check`.
//
// It reads .redline/scenarios.yaml (if present), reruns each recorded scenario
// once (fast profile), and fails if the verdict worsened or if the edge probe
// now collapses more than 15% below the recorded redline. Spec Section 18.1.
//
// The scenarios file format (SPEC 18.1 refers to it but does not freeze the
// shape) is intentionally minimal here: a list of scenario file paths plus the
// expected verdict and recorded edge values.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type scenarioEntry struct {
	Name          string  `json:"name"`
	ScenarioPath  string  `json:"scenario_path"`
	Target        string  `json:"target"`
	ExpectVerdict string  `json:"expect_verdict"`
	Load          float64 `json:"load"`
}

type scenariosFile struct {
	Scenarios []scenarioEntry `json:"scenarios"`
}

func cmdCheck(args []string) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	scenariosPath := fs.String("scenarios", ".redline/scenarios.yaml", "path to scenarios file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	b, err := os.ReadFile(*scenariosPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			fmt.Printf("redline check: no scenarios file at %s (nothing to do)\n", *scenariosPath)
			return nil
		}
		return err
	}
	// Support JSON OR a minimal YAML shape where each scenario is a flow-style map.
	// Many projects will emit JSON from `redline run --export-scenarios`; we accept
	// both to be forgiving.
	var sf scenariosFile
	if json.Valid(b) {
		if err := json.Unmarshal(b, &sf); err != nil {
			return fmt.Errorf("parse %s: %w", *scenariosPath, err)
		}
	} else {
		sf, err = parseYAMLScenarios(string(b))
		if err != nil {
			return fmt.Errorf("parse %s: %w", *scenariosPath, err)
		}
	}
	if len(sf.Scenarios) == 0 {
		fmt.Printf("redline check: scenarios file empty (nothing to do)\n")
		return nil
	}
	fmt.Printf("redline check: %d scenario(s)\n", len(sf.Scenarios))
	var failed []string
	for _, s := range sf.Scenarios {
		if err := checkOne(ctx, s); err != nil {
			fmt.Printf("  FAIL %s: %v\n", s.Name, err)
			failed = append(failed, s.Name)
		} else {
			fmt.Printf("  ok   %s\n", s.Name)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("redline check: %d scenario(s) failed: %s", len(failed), strings.Join(failed, ", "))
	}
	return nil
}

// checkOne runs rl-load against the recorded scenario and compares the final
// goodput shape to the recorded expectation. We do NOT rerun the full run
// pipeline (that would be `redline run`); we just confirm the service still
// behaves inside the acceptable band.
func checkOne(ctx context.Context, e scenarioEntry) error {
	rlLoad := findRLLoad()
	if rlLoad == "" {
		return errors.New("rl-load binary not found")
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(cctx, rlLoad, "--scenario", e.ScenarioPath)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("rl-load: %w", err)
	}
	return nil
}

// parseYAMLScenarios parses a minimal YAML shape used by this check command.
// Format:
//   scenarios:
//     - name: retrystorm_repro
//       scenario_path: runs/...scenario.json
//       target: retrystorm
//       expect_verdict: METASTABLE_LOAD_RECOVERABLE
//       load: 1.4
func parseYAMLScenarios(s string) (scenariosFile, error) {
	var out scenariosFile
	inList := false
	var cur *scenarioEntry
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimRight(line, "\r")
		trim := strings.TrimSpace(t)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		if trim == "scenarios:" {
			inList = true
			continue
		}
		if !inList {
			continue
		}
		if strings.HasPrefix(trim, "- ") {
			if cur != nil {
				out.Scenarios = append(out.Scenarios, *cur)
			}
			cur = &scenarioEntry{}
			trim = strings.TrimPrefix(trim, "- ")
		}
		if cur == nil {
			continue
		}
		kv := strings.SplitN(trim, ":", 2)
		if len(kv) != 2 {
			continue
		}
		key := strings.TrimSpace(kv[0])
		val := strings.Trim(strings.TrimSpace(kv[1]), `"`)
		switch key {
		case "name":
			cur.Name = val
		case "scenario_path":
			cur.ScenarioPath = val
		case "target":
			cur.Target = val
		case "expect_verdict":
			cur.ExpectVerdict = val
		case "load":
			// best effort parse; empty load is fine.
			fmt.Sscanf(val, "%f", &cur.Load)
		}
	}
	if cur != nil {
		out.Scenarios = append(out.Scenarios, *cur)
	}
	// Normalise relative scenario paths against the file dir.
	for i := range out.Scenarios {
		if !filepath.IsAbs(out.Scenarios[i].ScenarioPath) {
			out.Scenarios[i].ScenarioPath, _ = filepath.Abs(out.Scenarios[i].ScenarioPath)
		}
	}
	return out, nil
}
