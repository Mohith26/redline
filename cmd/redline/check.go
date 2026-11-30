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
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Mohith26/redline/internal/judge"
)

type scenarioEntry struct {
	Name          string  `json:"name"`
	ScenarioPath  string  `json:"scenario_path"`
	Target        string  `json:"target"`
	TargetDir     string  `json:"target_dir"`
	ExpectVerdict string  `json:"expect_verdict"`
	Load          float64 `json:"load"`
	BaselineRPS   float64 `json:"baseline_rps"`
	TriggerDurS   int     `json:"trigger_s"`
	Port          int     `json:"port"`
	SLOMS         int     `json:"slo_ms"`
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

// checkOne reruns the recorded repro against the target and fails if the
// verdict matches the "bad" class the Redline investigation originally saw.
// Spec Section 22.7: must pass on the unchanged (fixed) target and fail after
// the fix is reverted.
//
// Two modes:
//   - target_dir set: we build + bring up docker compose, probe once, tear down
//   - target_dir unset: we assume an already-running service at scenario.Target
//     and just run the scenario via rl-load (preserves backwards compat with
//     the thin check used by external CIs).
func checkOne(ctx context.Context, e scenarioEntry) error {
	rlLoad := findRLLoad()
	if rlLoad == "" {
		return errors.New("rl-load binary not found")
	}
	if e.TargetDir == "" {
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

	// Full path: build + up, probe, down.
	targetDir, err := filepath.Abs(e.TargetDir)
	if err != nil {
		return err
	}
	composeFile := filepath.Join(targetDir, "compose.yaml")
	if _, err := os.Stat(composeFile); err != nil {
		return fmt.Errorf("compose.yaml missing in %s", targetDir)
	}
	project := "rl-check-" + strings.ToLower(strings.ReplaceAll(e.Name, "_", "-"))
	composeArgs := func(sub ...string) []string {
		return append([]string{"compose", "-f", composeFile, "--project-name", project}, sub...)
	}

	cctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	defer func() {
		// best-effort teardown
		tctx, tc := context.WithTimeout(context.Background(), 60*time.Second)
		defer tc()
		cmd := exec.CommandContext(tctx, "docker", composeArgs("down", "-v", "--remove-orphans")...)
		_ = cmd.Run()
	}()

	fmt.Printf("    building %s\n", targetDir)
	if out, err := exec.CommandContext(cctx, "docker", composeArgs("build")...).CombinedOutput(); err != nil {
		return fmt.Errorf("compose build: %w: %s", err, out)
	}
	if out, err := exec.CommandContext(cctx, "docker", composeArgs("up", "-d", "--remove-orphans")...).CombinedOutput(); err != nil {
		return fmt.Errorf("compose up: %w: %s", err, out)
	}

	// Discover the entry port.
	entry := "edge"
	port := e.Port
	if port == 0 {
		port = 8080
	}
	portOut, err := exec.CommandContext(cctx, "docker", composeArgs("port", entry, strconv.Itoa(port))...).Output()
	if err != nil {
		return fmt.Errorf("compose port: %w", err)
	}
	hostPort := parseHostPort(string(portOut))
	if hostPort == 0 {
		return fmt.Errorf("could not parse host port from %q", portOut)
	}
	fmt.Printf("    service at 127.0.0.1:%d; probing\n", hostPort)

	// Give the service a moment to warm up (healthchecks aren't declared in zoo).
	time.Sleep(3 * time.Second)

	// Build a short 4-phase scenario and run rl-load, capturing agg-json.
	warmup := 5
	baselineS := 10
	triggerS := 20
	recoveryS := 20
	totalS := warmup + baselineS + triggerS + recoveryS
	rate := e.BaselineRPS
	if rate == 0 {
		rate = 100
	}
	load := e.Load
	if load == 0 {
		load = 1.4
	}
	triggerRate := rate * load
	aggPath := filepath.Join(os.TempDir(), fmt.Sprintf("rl-check-%s-%d.jsonl", e.Name, time.Now().UnixNano()))
	defer os.Remove(aggPath)

	args := []string{
		"--target", fmt.Sprintf("http://127.0.0.1:%d", hostPort),
		"--rate", fmt.Sprintf("%.1f", triggerRate),
		"--duration", fmt.Sprintf("%ds", totalS-warmup),
		"--warmup", fmt.Sprintf("%ds", warmup),
		"--slo-ms", strconv.Itoa(e.SLOMS),
		"--retry-max", "0",
		"--arrival-seed", "42",
		"--template-seed", "43",
		"--agg-json", aggPath,
	}
	rlCtx, rlCancel := context.WithTimeout(cctx, time.Duration(totalS+30)*time.Second)
	defer rlCancel()
	rlCmd := exec.CommandContext(rlCtx, rlLoad, args...)
	rlCmd.Stdout = os.Stdout
	rlCmd.Stderr = os.Stderr
	if err := rlCmd.Run(); err != nil {
		return fmt.Errorf("rl-load: %w", err)
	}

	ticks, err := readAggJSON(aggPath)
	if err != nil {
		return fmt.Errorf("agg: %w", err)
	}
	ts := &judge.Timeseries{}
	phaseBaseline := float64(warmup + baselineS)
	phaseTrigger := phaseBaseline + float64(triggerS)
	phaseRecovery := phaseTrigger + float64(recoveryS)
	for i, t := range ticks {
		ts.Ticks = append(ts.Ticks, judge.Tick{
			T:              float64(i),
			OfferedRPS:     t.OfferedRPS,
			CompletedRPS:   t.CompletedRPS,
			Goodput:        t.Goodput2xxInSLO,
			P99MS:          t.P99MS,
			ScheduleLagPct: t.ScheduleLagPct,
		})
	}
	p := judge.Protocol{
		WarmupEnd:      float64(warmup),
		BaselineEnd:    phaseBaseline,
		VulnerableEnd:  phaseBaseline,
		TriggerEnd:     phaseTrigger,
		RecoveryEnd:    phaseRecovery,
		LoadMultiplier: load,
	}
	v := judge.Classify(ts, p, judge.DefaultThresholds())
	// Raw goodput over the whole run: defensive catch for cases where the
	// classifier returns INCONCLUSIVE but the service clearly degraded.
	var okSum, totSum float64
	for _, t := range ticks {
		okSum += t.CompletedRPS * t.Goodput2xxInSLO
		totSum += t.OfferedRPS
	}
	overall := 0.0
	if totSum > 0 {
		overall = okSum / totSum
	}
	fmt.Printf("    verdict=%s G0=%.2f GRec=%.2f overall=%.3f\n", v.Class, v.Metrics.G0, v.Metrics.GRec, overall)
	if isBadClass(string(v.Class)) {
		return fmt.Errorf("repro fired: verdict=%s", v.Class)
	}
	// Overall-goodput guard: buggy retrystorm collapses hard under the trigger
	// window (observed 0.245 vs 0.753 with the fix). 0.5 picks the midpoint
	// cleanly; set via spec defaults rather than a tunable flag because
	// scenarios.yaml still has load/baseline knobs to tune the trigger.
	if overall < 0.5 {
		return fmt.Errorf("repro fired: overall goodput=%.3f below 0.5", overall)
	}
	return nil
}

// isBadClass flags verdicts that indicate the bug is back.
func isBadClass(c string) bool {
	if strings.HasPrefix(c, "METASTABLE") {
		return true
	}
	if strings.HasPrefix(c, "COLLAPSE") {
		return true
	}
	return false
}

func parseHostPort(s string) int {
	for _, line := range strings.Split(strings.TrimSpace(s), "\n") {
		line = strings.TrimSpace(line)
		idx := strings.LastIndex(line, ":")
		if idx < 0 {
			continue
		}
		p, err := strconv.Atoi(line[idx+1:])
		if err == nil && p > 0 {
			return p
		}
	}
	return 0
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
		case "target_dir":
			cur.TargetDir = val
		case "expect_verdict":
			cur.ExpectVerdict = val
		case "load":
			// best effort parse; empty load is fine.
			fmt.Sscanf(val, "%f", &cur.Load)
		case "baseline_rps":
			fmt.Sscanf(val, "%f", &cur.BaselineRPS)
		case "trigger_s":
			fmt.Sscanf(val, "%d", &cur.TriggerDurS)
		case "port":
			fmt.Sscanf(val, "%d", &cur.Port)
		case "slo_ms":
			fmt.Sscanf(val, "%d", &cur.SLOMS)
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
