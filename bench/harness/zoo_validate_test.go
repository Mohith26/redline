//go:build zoovalidate

// zoo_validate_test.go drives the Section 14.1 zoo validation. Invoke with:
//
//	go test -tags=zoovalidate -run TestZooValidate -timeout 300m -v ./bench/harness/ \
//	  -args --targets=mailgate,retrystorm
//
// After every run the target's file results/zoo_validation/<t>.json is
// rewritten (so an interrupted run keeps everything finished so far) and
// results/zoo_validation.json is rebuilt from all per-target files (under a
// lock file), so processes on disjoint target lists never share a file.
package harness

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mohith26/redline/internal/judge"
)

var (
	flagTargets  = flag.String("targets", "", "comma-separated target names; empty = all 15")
	flagOutDir   = flag.String("out-dir", "results/zoo_validation", "per-target results dir (<t>.json)")
	flagAgg      = flag.String("agg", "results/zoo_validation.json", "aggregate rebuilt from --out-dir")
	flagRepeats  = flag.Int("repeats", 3, "repeats per arm")
	flagRLLoad   = flag.String("rl-load", "", "rl-load binary (default <repo>/bin/rl-load)")
	flagWork     = flag.String("work", "", "scratch dir (default <repo>/.zoo_runs)")
	flagBudget   = flag.Int("budget-min", 240, "overall deadline in minutes")
	flagCtlTrigs = flag.String("control-triggers", "dominant", "dominant | all")
	flagRebuild  = flag.Bool("rebuild-lb", false, "rebuild the rl-lb image")
	flagMaxExtra = flag.Int("max-extra", 4, "extra attempts per arm to replace INCONCLUSIVE runs")
	flagRunID    = flag.String("run-id", "", "id for the STOP-<id> stop file (default: unix time)")
)

func TestZooValidate(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	targetsRoot := filepath.Join(root, "bench", "targets")
	var names []string
	if *flagTargets == "" {
		names = ZooTargets
	} else {
		for _, n := range strings.Split(*flagTargets, ",") {
			if n = strings.TrimSpace(n); n != "" {
				names = append(names, n)
			}
		}
	}
	rlLoad := *flagRLLoad
	if rlLoad == "" {
		rlLoad = filepath.Join(root, "bin", "rl-load")
	}
	if _, err := os.Stat(rlLoad); err != nil {
		t.Fatalf("rl-load missing at %s: go build -o bin/rl-load ./cmd/rl-load", rlLoad)
	}
	work := *flagWork
	if work == "" {
		work = filepath.Join(root, ".zoo_runs")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*flagBudget)*time.Minute)
	defer cancel()
	if err := EnsureRLLBImage(ctx, root, *flagRebuild); err != nil {
		t.Fatalf("rl-lb image: %v", err)
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	linuxLoad := filepath.Join(work, "rl-load-linux")
	bc := exec.CommandContext(ctx, "go", "build", "-o", linuxLoad, "./cmd/rl-load")
	bc.Dir = root
	bc.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
	if out, err := bc.CombinedOutput(); err != nil {
		t.Fatalf("build linux rl-load: %v %s", err, out)
	}
	var bugDirs []string
	for _, n := range ZooTargets[:12] {
		bugDirs = append(bugDirs, filepath.Join(targetsRoot, n))
	}
	all := CollectKnownTriggers(bugDirs)
	ctl := all
	switch *flagCtlTrigs {
	case "dominant":
		ctl = DominantControlTriggers(all)
	case "none":
		ctl = nil
	}
	outDir, aggPath := absUnder(root, *flagOutDir), absUnder(root, *flagAgg)
	command := fmt.Sprintf("go test -tags=zoovalidate -run TestZooValidate -timeout %dm -v ./bench/harness/ -args --targets=%s --repeats=%d --max-extra=%d --control-triggers=%s --budget-min=%d --out-dir=%s --agg=%s",
		*flagBudget+10, strings.Join(names, ","), *flagRepeats, *flagMaxExtra, *flagCtlTrigs, *flagBudget, *flagOutDir, *flagAgg)
	runID := *flagRunID
	if runID == "" {
		runID = fmt.Sprint(time.Now().Unix())
	}
	opts := ValidateOptions{
		RepoRoot: root, BinaryRLLoad: rlLoad, Repeats: *flagRepeats, MaxExtra: *flagMaxExtra,
		Profile: FastProfile(), WorkRoot: work, ControlKnown: ctl, RunID: runID,
		LinuxRLLoad: linuxLoad,
	}
	fmt.Printf("run-id %s (stop with: touch %s/STOP-%s)\n", runID, work, runID)
	for _, n := range names {
		if ctx.Err() != nil || opts.Stopped() {
			break
		}
		dir := filepath.Join(targetsRoot, n)
		fmt.Printf("\n=== ZOO %s start %s\n", n, time.Now().Format(time.RFC3339))
		head, hc, tc, dirty := Provenance(root, dir)
		base := ZooTargetDoc{
			Target: n, Status: "in_progress", RedlineCommit: head, HarnessCommit: hc, TargetCommit: tc,
			DirtyPaths: dirty, Command: command, HostLoadAtStart: HostLoad(), Profile: opts.Profile,
			JudgeThresholds: judge.DefaultThresholds(), Repeats: *flagRepeats, MaxExtra: *flagMaxExtra,
			Method: MethodNote,
		}
		if len(dirty) > 0 {
			fmt.Printf("WARNING: uncommitted changes under harness/target paths: %v\n", dirty)
		}
		persist := func(r ZooResult, finished bool) error {
			d := base
			d.Result = r
			d.Pass = r.Pass
			d.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			if finished {
				d.Status = "finished"
			}
			if r.Kind == "control" {
				d.ControlTrigRule = "control-triggers=" + *flagCtlTrigs
				if *flagCtlTrigs == "dominant" {
					d.ControlTrigRule = ControlTriggerRule
				}
				d.ControlTriggers = ctl
			}
			if err := WriteTargetDoc(outDir, d); err != nil {
				return err
			}
			unlock, err := lockFile(aggPath + ".lock")
			if err != nil {
				return err
			}
			defer unlock()
			_, err = WriteAggregate(outDir, *flagOutDir, aggPath)
			return err
		}
		opts.OnRun = func(r ZooResult) {
			if err := persist(r, false); err != nil {
				fmt.Printf("[persist err %v]\n", err)
			}
			last := ""
			if len(r.TriggerRuns) > 0 {
				x := r.TriggerRuns[len(r.TriggerRuns)-1]
				last = fmt.Sprintf("trig %s G0=%.3f minG=%.3f Grec=%.3f lagmean=%.4f lagmax=%.3f cv=%.3f %s %v", x.Verdict, x.Metrics.G0, x.Metrics.MinGTrigger, x.Metrics.GRec, x.Metrics.GeneratorLagMean, x.Metrics.GeneratorLagMax, x.Metrics.BaselineCV, x.InconclusiveCause, x.LeverErrors)
			}
			fmt.Printf("[%s %s] baseline=%v trigger=%v %s\n", time.Now().Format("15:04:05"), r.Name, r.BaselineAttempts, r.TriggerAttempts, last)
		}
		r := ValidateTarget(ctx, dir, opts)
		if err := persist(r, r.FinishedAt != ""); err != nil {
			t.Errorf("persist %s: %v", n, err)
		}
		fmt.Printf("=== ZOO %s pass=%v baseline=%v trigger=%v notes=%s\n", n, r.Pass, r.BaselineVerdicts, r.TriggerVerdicts, r.Notes)
		for _, ts := range r.ControlTriggers {
			fmt.Printf("    control under %s: %v\n", ts.From, ts.Verdicts)
		}
	}
}

// DominantControlTriggers keeps every known trigger that uses a lever other
// than load, plus the single load-only trigger with the highest surge (ties:
// longest duration, then most client retries). A control that stays STABLE
// never times out, so its retries never fire, and a longer, larger surge
// offers strictly more load than every other load-only trigger.
func DominantControlTriggers(all []ZooKnown) []ZooKnown {
	var out []ZooKnown
	var best *ZooKnown
	retryMax := func(k ZooKnown) int {
		if k.Env.ClientRetry != nil {
			return k.Env.ClientRetry.Max
		}
		return 0
	}
	for i := range all {
		k := all[i]
		if !k.Trigger.LoadOnly() || k.Env.CPUCores > 0 || k.Env.LBPolicy != "" || k.Env.MemoryMB > 0 {
			out = append(out, k)
			continue
		}
		if best == nil || k.Trigger.Load > best.Trigger.Load ||
			(k.Trigger.Load == best.Trigger.Load && (k.Trigger.DurationS > best.Trigger.DurationS ||
				(k.Trigger.DurationS == best.Trigger.DurationS && retryMax(k) > retryMax(*best)))) {
			kk := k
			best = &kk
		}
	}
	if best != nil {
		out = append([]ZooKnown{*best}, out...)
	}
	return out
}

func lockFile(p string) (func(), error) {
	deadline := time.Now().Add(60 * time.Second)
	for {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			f.Close()
			return func() { os.Remove(p) }, nil
		}
		if st, serr := os.Stat(p); serr == nil && time.Since(st.ModTime()) > 2*time.Minute {
			os.Remove(p)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("lock %s: timeout", p)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func repoRoot() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for d := cwd; d != "/"; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d, nil
		}
	}
	return "", fmt.Errorf("no go.mod above %s", cwd)
}

func absUnder(root, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(root, p)
}

// TestZooAggregate rebuilds the aggregate from the per-target files (no Docker).
func TestZooAggregate(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	agg, err := WriteAggregate(absUnder(root, *flagOutDir), *flagOutDir, absUnder(root, *flagAgg))
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("%s: %s\n", agg.Status, agg.Summary["_totals"])
}

var (
	flagProbeFrom  = flag.Float64("probe-from", 10, "probe: start rps")
	flagProbeTo    = flag.Float64("probe-to", 200, "probe: end rps")
	flagProbeSecs  = flag.Int("probe-secs", 60, "probe: ramp duration")
	flagProbeRetry = flag.Int("probe-retry", 0, "probe: client retries")
)

// TestZooProbe brings up one target's fleet and runs an rl-load ramp so the
// knee (capacity) can be read off. It is a tuning aid; it writes no results.
func TestZooProbe(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	if err := EnsureRLLBImage(ctx, root, false); err != nil {
		t.Fatal(err)
	}
	name := *flagTargets
	dir := filepath.Join(root, "bench", "targets", name)
	tgt, err := loadZooTarget(dir)
	if err != nil {
		t.Fatal(err)
	}
	project := "rl-zoo2-probe-" + name
	fl, err := NewFleet(dir, filepath.Join(root, ".zoo_runs", project), project, tgt)
	if err != nil {
		t.Fatal(err)
	}
	defer fl.Down(ctx)
	if err := fl.Build(ctx); err != nil {
		t.Fatal(err)
	}
	if err := fl.Up(ctx); err != nil {
		t.Fatal(err)
	}
	agg := filepath.Join(root, ".zoo_runs", project, "probe.jsonl")
	args := []string{"--target", fl.EntryURL, "--rate", fmt.Sprint(*flagProbeFrom), "--rate-end", fmt.Sprint(*flagProbeTo),
		"--duration", fmt.Sprintf("%ds", *flagProbeSecs), "--slo-ms", fmt.Sprint(tgt.SLOMs), "--mix", mixAsFlag(tgt.Mix),
		"--retry-max", fmt.Sprint(*flagProbeRetry), "--agg-json", agg}
	if out, err := exec.CommandContext(ctx, filepath.Join(root, "bin", "rl-load"), args...).CombinedOutput(); err != nil {
		t.Fatalf("rl-load: %v %s", err, out)
	}
	ticks, err := readAgg(agg)
	if err != nil {
		t.Fatal(err)
	}
	for i, k := range ticks {
		fmt.Printf("probe %s t=%d offered=%.0f completed=%.0f G=%.3f p99=%.0f lag=%.3f\n", name, i, k.OfferedRPS, k.CompletedRPS, k.Goodput, k.P99MS, k.ScheduleLagPct)
	}
}
