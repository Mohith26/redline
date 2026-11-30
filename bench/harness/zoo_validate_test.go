//go:build zoovalidate

// zoo_validate_test.go drives the Section 14.1 zoo validation. Invoke with:
//
//	go test -tags=zoovalidate -run TestZooValidate -timeout 300m -v ./bench/harness/ \
//	  -args --targets=mailgate,retrystorm --out=results/zoo_validation.json
//
// Each finished run is upserted into the output JSON (under a lock file), so
// two processes on disjoint target lists can share one results file and an
// interrupted run keeps everything finished so far.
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

	"github.com/Mohith26/redline/internal/judge"
)

var (
	flagTargets  = flag.String("targets", "", "comma-separated target names; empty = all 15")
	flagOut      = flag.String("out", "results/zoo_validation.json", "results JSON (upserted per target)")
	flagRepeats  = flag.Int("repeats", 3, "repeats per arm")
	flagRLLoad   = flag.String("rl-load", "", "rl-load binary (default <repo>/bin/rl-load)")
	flagWork     = flag.String("work", "", "scratch dir (default <repo>/.zoo_runs)")
	flagBudget   = flag.Int("budget-min", 240, "overall deadline in minutes")
	flagCtlTrigs = flag.String("control-triggers", "dominant", "dominant | all")
	flagRebuild  = flag.Bool("rebuild-lb", false, "rebuild the rl-lb image")
	flagMaxExtra = flag.Int("max-extra", 4, "extra attempts per arm to replace INCONCLUSIVE runs")
	flagRunID    = flag.String("run-id", "", "id for the STOP-<id> stop file (default: unix time)")
)

// ZooTargets is the 15-target zoo (12 bug targets + 3 controls).
var ZooTargets = []string{
	"mailgate", "retrystorm", "stampede", "poolhog", "unboundq", "sinkhole",
	"coldstart", "timeoutcascade", "gcspiral", "liarhealth", "fanout", "herdlock",
	"clean-go", "clean-node", "clean-py",
}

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
	outPath := *flagOut
	if !filepath.IsAbs(outPath) {
		outPath = filepath.Join(root, outPath)
	}
	command := fmt.Sprintf("go test -tags=zoovalidate -run TestZooValidate -timeout 300m -v ./bench/harness/ -args --targets=%s --repeats=%d --max-extra=%d --control-triggers=%s --out=%s",
		strings.Join(names, ","), *flagRepeats, *flagMaxExtra, *flagCtlTrigs, *flagOut)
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
		opts.OnRun = func(r ZooResult) {
			if err := upsertResult(outPath, r, root, command, all, ctl); err != nil {
				fmt.Printf("[persist err %v]\n", err)
			}
			last := ""
			if len(r.TriggerRuns) > 0 {
				x := r.TriggerRuns[len(r.TriggerRuns)-1]
				last = fmt.Sprintf("trig %s G0=%.3f minG=%.3f Grec=%.3f lag=%.3f cv=%.3f %v", x.Verdict, x.Metrics.G0, x.Metrics.MinGTrigger, x.Metrics.GRec, x.Metrics.GeneratorLagMax, x.Metrics.BaselineCV, x.LeverErrors)
			}
			fmt.Printf("[%s %s] baseline=%v trigger=%v %s\n", time.Now().Format("15:04:05"), r.Name, r.BaselineAttempts, r.TriggerAttempts, last)
		}
		r := ValidateTarget(ctx, dir, opts)
		if err := upsertResult(outPath, r, root, command, all, ctl); err != nil {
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

type zooDoc struct {
	Status            string            `json:"status"`
	UpdatedAt         string            `json:"updated_at"`
	RedlineCommit     string            `json:"redline_commit"`
	Command           string            `json:"command"`
	Profile           Profile           `json:"profile"`
	JudgeThresholds   judge.Thresholds  `json:"judge_thresholds"`
	Repeats           int               `json:"repeats"`
	Method            string            `json:"method"`
	AllKnownTriggers  []ZooKnown        `json:"all_known_triggers"`
	ControlTriggers   []ZooKnown        `json:"control_triggers_run"`
	ControlTrigRule   string            `json:"control_trigger_rule"`
	Summary           map[string]string `json:"summary"`
	Targets           []ZooResult       `json:"targets"`
}

const methodNote = "Fleet per spec 7.2: entry service x target.yaml replicas behind rl-lb (least_conn, 5 s per-try upstream timeout, retry-on-next-upstream 1 which fires on transport errors only because a timed-out client cancels the proxied request, active /healthz checks every 1 s, passive ejection off; rl-lb image built from cmd/rl-lb with RLLBTransportPatch), dependencies once each. Fresh fleet per repeat (compose down -v, up --force-recreate). rl-load (linux build of cmd/rl-load) runs as a container (4 CPUs, GOMAXPROCS=4 so the Go runtime is never CFS-throttled) on the fleet network and targets rl-lb directly, so Docker Desktop's host port forwarder is not in the measured path; its control endpoint is published on 127.0.0.1 for rate changes, and the run clock starts when that endpoint first answers. Protocol per spec 8.1, fast profile (x0.4): warmup 12 s, baseline 12 s at 1.0x, vulnerable 12 s, trigger T = truth duration_s, recovery W = max(24, 1.6T), and on trigger runs a hysteresis probe (12 s at 0.5x, 24 s back at L). Levers via internal/levers (L2 docker pause/kill of the last N entry replicas, L3 docker update cpus+cpuset, L8 redis FLUSHALL via docker exec, L9 parallel docker restart, L12 rl-lb POST /config) applied at the start of the trigger window and reverted at its end; L11 client retry is the rl-load retry/backoff/timeout flags; L1 via the rl-load control endpoint. Load: a load-only trigger is a surge during T; otherwise the trigger's load is L, held from the vulnerable window through recovery, and the control run uses the same L and env levers with trigger levers off. Verdicts from internal/judge.Classify with judge.DefaultThresholds() unchanged. Each arm runs until it has `repeats` conclusive runs (max repeats+max_extra attempts); an INCONCLUSIVE run (judge: generator lag > 2% in some tick or baseline CV > 0.05, i.e. the run could not be measured) is recorded in *_attempts and replaced with the next seed; it never counts toward pass or fail."

func upsertResult(outPath string, r ZooResult, root, command string, all, ctl []ZooKnown) error {
	unlock, err := lockFile(outPath + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	var doc zooDoc
	if b, err := os.ReadFile(outPath); err == nil {
		_ = json.Unmarshal(b, &doc)
	}
	// Drop entries from older harness formats.
	var kept []ZooResult
	for _, t := range doc.Targets {
		if t.Name != r.Name && t.AcceptedVerdicts != nil {
			kept = append(kept, t)
		}
	}
	kept = append(kept, r)
	order := map[string]int{}
	for i, n := range ZooTargets {
		order[n] = i
	}
	sort.Slice(kept, func(i, j int) bool { return order[kept[i].Name] < order[kept[j].Name] })
	doc.Targets = kept
	doc.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	doc.RedlineCommit = gitHead(root)
	doc.Command = command
	doc.Profile = FastProfile()
	doc.JudgeThresholds = judge.DefaultThresholds()
	doc.Repeats = *flagRepeats
	doc.Method = methodNote
	doc.AllKnownTriggers = all
	doc.ControlTriggers = ctl
	doc.ControlTrigRule = "control-triggers=" + *flagCtlTrigs + ": every non-load-only known trigger, plus the dominant load-only trigger (highest surge, then longest, then most retries); a STABLE control never times out, so retry settings of the dominated load-only triggers never fire"
	doc.Summary = map[string]string{}
	done := 0
	passed := 0
	for _, t := range doc.Targets {
		state := "FAIL"
		if t.Pass {
			state = "PASS"
			passed++
		}
		if t.FinishedAt == "" {
			state = "IN_PROGRESS"
		} else {
			done++
		}
		doc.Summary[t.Name] = fmt.Sprintf("%s baseline=%v trigger=%v (attempts: baseline=%v trigger=%v)", state, t.BaselineVerdicts, t.TriggerVerdicts, t.BaselineAttempts, t.TriggerAttempts)
	}
	doc.Status = "partial"
	if done == len(ZooTargets) {
		doc.Status = "complete"
	}
	doc.Summary["_totals"] = fmt.Sprintf("%d of %d targets finished, %d pass", done, len(ZooTargets), passed)
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	tmp := outPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, outPath)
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

func gitHead(root string) string {
	out, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}

var (
	flagProbeFrom = flag.Float64("probe-from", 10, "probe: start rps")
	flagProbeTo   = flag.Float64("probe-to", 200, "probe: end rps")
	flagProbeSecs = flag.Int("probe-secs", 60, "probe: ramp duration")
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
