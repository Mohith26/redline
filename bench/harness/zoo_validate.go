// Package harness: zoo_validate.go is the Section 14.1 zoo validator.
//
// For each target it brings up the Section 7.2 fleet (entry x N behind
// rl-lb, see zoo_validate_fleet.go), runs the Section 8.1 protocol with the
// "fast" profile (all window durations x 0.4), applies the truth.yaml known
// trigger through the engine's own lever implementations (internal/levers),
// and classifies each run with internal/judge using judge.DefaultThresholds()
// unchanged. Every repeat gets a fresh fleet (compose down -v, then up), so
// no queue or cache state leaks between repeats.
//
// Bug targets: 3 control runs (same environment levers and load profile,
// trigger levers off) must be STABLE, and 3 trigger runs must give an
// accepted bad verdict. Controls: 3 plain baseline runs, then 3 runs under
// every applicable known trigger collected from the bug targets.
//
// It is driven by zoo_validate_test.go under the `zoovalidate` build tag so
// `go test ./...` never starts Docker.
package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Mohith26/redline/internal/judge"
	"github.com/Mohith26/redline/internal/levers"
)

// Profile holds the Section 8.1 window durations in seconds.
type Profile struct {
	Name      string  `json:"name"`
	Scale     float64 `json:"scale"`
	WarmupS   int     `json:"warmup_s"`
	BaselineS int     `json:"baseline_s"`
	VulnS     int     `json:"vulnerable_s"`
	HystDropS int     `json:"hysteresis_drop_s"`
	HystBackS int     `json:"hysteresis_back_s"`
	MinRecS   int     `json:"min_recovery_s"`
}

// FastProfile is spec 8.1 scaled by 0.4: warmup 30->12, baseline 30->12,
// vulnerable 30->12, recovery max(60,4T)->max(24,1.6T), hysteresis 30+60 -> 12+24.
// The trigger duration T is the truth.yaml duration_s, unscaled.
func FastProfile() Profile {
	return Profile{Name: "fast", Scale: 0.4, WarmupS: 12, BaselineS: 12, VulnS: 12, HystDropS: 12, HystBackS: 24, MinRecS: 24}
}

// RecoveryS returns W for trigger duration T.
func (p Profile) RecoveryS(t int) int {
	w := int(math.Ceil(p.Scale * math.Max(60, 4*float64(t))))
	if w < p.MinRecS {
		w = p.MinRecS
	}
	return w
}

// RunRecord is one experiment (one rl-load session on a fresh fleet).
type RunRecord struct {
	Kind        string `json:"kind"` // control | trigger
	TriggerFrom string `json:"trigger_from,omitempty"`
	Seed        int64  `json:"seed"`
	Verdict     string `json:"verdict"`
	Reason      string `json:"reason"`
	// InconclusiveCause names the Section 8.2 gate that made the run
	// unmeasurable (generator lag or baseline CV) with its value.
	InconclusiveCause string        `json:"inconclusive_cause,omitempty"`
	Metrics           judge.Metrics `json:"metrics"`
	LoadL             float64       `json:"load_L"`
	SurgeX            float64       `json:"surge_x"`
	Levers            []string      `json:"levers"`
	LeverErrors       []string      `json:"lever_errors,omitempty"`
	RestartEvt        int           `json:"restart_events"`
	AllDownEnd        bool          `json:"all_upstreams_down_at_end"`
	G                 []float64     `json:"goodput_series"`
	Offered           []float64     `json:"offered_series"`
	Completed         []float64     `json:"completed_series"`
	P99               []float64     `json:"p99_ms_series"`
	Lag               []float64     `json:"lag_series"`
	Err               string        `json:"error,omitempty"`
	WallS             float64       `json:"wall_s"`
}

// TriggerSet is a control's verdicts under one applicable known trigger.
type TriggerSet struct {
	From     string      `json:"from"`
	Known    ZooKnown    `json:"known_trigger"`
	Verdicts []string    `json:"verdicts"`
	Attempts []string    `json:"attempts"`
	Stable   int         `json:"stable_count"`
	Runs     []RunRecord `json:"runs"`
}

// ZooResult is one target's validation outcome.
type ZooResult struct {
	Name             string       `json:"name"`
	Kind             string       `json:"kind"` // bug | control
	BugClass         string       `json:"bug_class,omitempty"`
	ExpectedVerdict  string       `json:"expected_verdict"`
	AcceptedVerdicts []string     `json:"accepted_verdicts"`
	Replicas         int          `json:"replicas"`
	BaselineRPS      float64      `json:"baseline_rps"`
	LB               LBDefaults   `json:"lb"`
	Known            *ZooKnown    `json:"known_trigger,omitempty"`
	BaselineVerdicts []string     `json:"baseline_verdicts"` // conclusive verdicts, in order
	BaselineAttempts []string     `json:"baseline_attempts"` // every attempt incl. INCONCLUSIVE
	BaselineStable   int          `json:"baseline_stable_count"`
	TriggerVerdicts  []string     `json:"trigger_verdicts,omitempty"`
	TriggerAttempts  []string     `json:"trigger_attempts,omitempty"`
	TriggerMatched   int          `json:"trigger_matched_count"`
	ControlTriggers  []TriggerSet `json:"control_triggers,omitempty"`
	Pass             bool         `json:"pass"`
	BaselineRuns     []RunRecord  `json:"baseline_runs"`
	TriggerRuns      []RunRecord  `json:"trigger_runs,omitempty"`
	Notes            string       `json:"notes"`
	StartedAt        string       `json:"started_at"`
	FinishedAt       string       `json:"finished_at"`
}

// ValidateOptions controls the validator.
type ValidateOptions struct {
	RepoRoot     string
	BinaryRLLoad string
	Repeats      int
	MaxExtra     int // extra attempts per arm to replace INCONCLUSIVE / ERROR runs
	Profile      Profile
	WorkRoot     string // scratch dir for overrides and agg files
	ControlKnown []ZooKnown
	LinuxRLLoad  string            // linux rl-load binary mounted into the generator container
	OnRun        func(r ZooResult) // called after every run with the partial result
	RunID        string            // stop switch: <WorkRoot>/STOP or <WorkRoot>/STOP-<RunID>
}

// Stopped reports whether a stop file for this validator process exists.
func (o ValidateOptions) Stopped() bool {
	for _, n := range []string{"STOP", "STOP-" + o.RunID} {
		if _, err := os.Stat(filepath.Join(o.WorkRoot, n)); err == nil {
			return true
		}
	}
	return false
}

// ValidateTarget runs the full protocol for one target.
func ValidateTarget(ctx context.Context, dir string, opts ValidateOptions) ZooResult {
	name := filepath.Base(dir)
	res := ZooResult{Name: name, StartedAt: time.Now().UTC().Format(time.RFC3339)}
	tgt, err := loadZooTarget(dir)
	if err != nil {
		res.Notes = "target.yaml: " + err.Error()
		return res
	}
	truth, err := loadZooTruth(dir)
	if err != nil {
		res.Notes = "truth.yaml: " + err.Error()
		return res
	}
	res.Kind = "bug"
	if truth.Kind == "control" {
		res.Kind = "control"
		res.ExpectedVerdict = "STABLE"
		res.AcceptedVerdicts = []string{"STABLE"}
	} else {
		res.BugClass = truth.BugClass
		res.ExpectedVerdict = truth.ExpectedVerdict
		res.AcceptedVerdicts = truth.AcceptedVerdicts()
		k := truth.Known
		res.Known = &k
	}
	res.Replicas = tgt.Replicas
	res.BaselineRPS = tgt.BaselineRPS

	project := "rl-zoo2-" + name
	fl, err := NewFleet(dir, filepath.Join(opts.WorkRoot, project), project, tgt)
	if err != nil {
		res.Notes = "fleet: " + err.Error()
		return res
	}
	res.LB = fl.LB
	_ = fl.Down(ctx) // leftovers from an interrupted run
	if err := fl.Build(ctx); err != nil {
		res.Notes = "build: " + err.Error()
		return res
	}
	notify := func() {
		if opts.OnRun != nil {
			opts.OnRun(res)
		}
	}

	// arm runs one arm until it has opts.Repeats conclusive runs (any
	// verdict other than INCONCLUSIVE or ERROR) or runs out of attempts.
	// Every attempt is recorded; INCONCLUSIVE means the judge could not
	// measure the run (generator lag or noisy baseline) and never counts
	// as a verdict either way, so it is re-run with the next seed.
	arm := func(k ZooKnown, triggerOn bool, seed0 int64, add func(RunRecord)) (conclusive []string) {
		for a := 0; a < opts.Repeats+opts.MaxExtra && len(conclusive) < opts.Repeats; a++ {
			r := runRepeat(ctx, fl, k, triggerOn, seed0+int64(a), opts)
			add(r)
			if r.Verdict != string(judge.Inconclusive) && r.Verdict != "ERROR" {
				conclusive = append(conclusive, r.Verdict)
			}
			notify()
			if opts.Stopped() || ctx.Err() != nil {
				break
			}
		}
		return conclusive
	}
	if res.Kind == "bug" {
		res.BaselineVerdicts = arm(truth.Known, false, 1, func(r RunRecord) {
			res.BaselineRuns = append(res.BaselineRuns, r)
			res.BaselineAttempts = append(res.BaselineAttempts, r.Verdict)
		})
		for _, v := range res.BaselineVerdicts {
			if v == string(judge.Stable) {
				res.BaselineStable++
			}
		}
		res.TriggerVerdicts = arm(truth.Known, true, 11, func(r RunRecord) {
			res.TriggerRuns = append(res.TriggerRuns, r)
			res.TriggerAttempts = append(res.TriggerAttempts, r.Verdict)
		})
		for _, v := range res.TriggerVerdicts {
			if verdictIn(v, res.AcceptedVerdicts) {
				res.TriggerMatched++
			}
		}
		res.Pass = len(res.BaselineVerdicts) == opts.Repeats && res.BaselineStable == opts.Repeats &&
			len(res.TriggerVerdicts) == opts.Repeats && res.TriggerMatched == opts.Repeats
	} else {
		plain := ZooKnown{From: "baseline", Trigger: ZooTrigger{Load: 1, DurationS: 20}}
		if tgt.ClientRetry != nil {
			plain.Env.ClientRetry = tgt.ClientRetry
		}
		res.BaselineVerdicts = arm(plain, false, 1, func(r RunRecord) {
			res.BaselineRuns = append(res.BaselineRuns, r)
			res.BaselineAttempts = append(res.BaselineAttempts, r.Verdict)
		})
		for _, v := range res.BaselineVerdicts {
			if v == string(judge.Stable) {
				res.BaselineStable++
			}
		}
		pass := len(res.BaselineVerdicts) == opts.Repeats && res.BaselineStable == opts.Repeats
		for _, k := range opts.ControlKnown {
			if why := applicable(k, fl); why != "" {
				res.ControlTriggers = append(res.ControlTriggers, TriggerSet{From: k.From, Known: k, Verdicts: []string{"N/A: " + why}})
				continue
			}
			ts := TriggerSet{From: k.From, Known: k}
			ts.Verdicts = arm(k, true, 11, func(r RunRecord) {
				ts.Runs = append(ts.Runs, r)
				ts.Attempts = append(ts.Attempts, r.Verdict)
				res.ControlTriggers = upsertTS(res.ControlTriggers, ts)
			})
			for _, v := range ts.Verdicts {
				if v == string(judge.Stable) {
					ts.Stable++
				}
			}
			res.ControlTriggers = upsertTS(res.ControlTriggers, ts)
			if len(ts.Verdicts) < opts.Repeats || ts.Stable < opts.Repeats {
				pass = false
			}
		}
		res.Pass = pass
	}
	res.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	notify()
	return res
}

func upsertTS(list []TriggerSet, ts TriggerSet) []TriggerSet {
	for i := range list {
		if list[i].From == ts.From {
			list[i] = ts
			return list
		}
	}
	return append(list, ts)
}

// applicable returns "" if every lever of k has what it needs in the fleet.
func applicable(k ZooKnown, fl *Fleet) string {
	if k.Trigger.CacheFlush {
		if _, ok := fl.Containers["cache"]; !ok {
			if err := fl.discover(context.Background()); err == nil {
				if _, ok := fl.Containers["cache"]; ok {
					return ""
				}
			}
			if !composeHasService(fl.ComposeFile, "cache") {
				return "no cache service to flush"
			}
		}
	}
	return ""
}

func composeHasService(composeFile, svc string) bool {
	b, err := os.ReadFile(composeFile)
	if err != nil {
		return false
	}
	return strings.Contains(string(b), "\n  "+svc+":")
}

// runRepeat brings up a fresh fleet, runs one experiment, and tears it down.
func runRepeat(ctx context.Context, fl *Fleet, k ZooKnown, triggerOn bool, seed int64, opts ValidateOptions) RunRecord {
	start := time.Now()
	rec := RunRecord{Kind: "control", Seed: seed, TriggerFrom: k.From}
	if triggerOn {
		rec.Kind = "trigger"
	}
	if opts.Stopped() {
		rec.Verdict, rec.Err = "ERROR", "stopped by stop file"
		return rec
	}
	defer func() { _ = fl.Down(ctx); rec.WallS = time.Since(start).Seconds() }()
	if err := fl.Up(ctx); err != nil {
		rec.Verdict = "ERROR"
		rec.Err = err.Error()
		return rec
	}
	runExperiment(ctx, fl, k, triggerOn, seed, opts, &rec)
	return rec
}

// timedAction is one scheduled step relative to rl-load start.
type timedAction struct {
	at   time.Duration
	name string
	fn   func(context.Context) error
}

// runExperiment runs the Section 8.1 protocol on a running fleet.
//
// Load: the baseline window runs at 1.0x. If the known trigger has levers
// other than load, its load multiplier is the experiment load L, held from
// the vulnerable window through recovery (control runs use the same L). If
// the trigger is load-only, the multiplier is an L1 surge during the trigger
// window only and L = 1.0 (the control run is then a plain baseline run).
// Environment levers (L3, L4, L11 at the generator, L12) are applied before
// the run and kept for the whole run in both control and trigger runs, as
// `redline run` does for its TEST stage.
func runExperiment(ctx context.Context, fl *Fleet, k ZooKnown, triggerOn bool, seed int64, opts ValidateOptions, rec *RunRecord) {
	p := opts.Profile
	tgt := fl.Target
	T := k.Trigger.DurationS
	W := p.RecoveryS(T)
	L, surge := 1.0, 1.0
	if k.Trigger.LoadOnly() {
		surge = k.Trigger.Load
	} else {
		L = k.Trigger.Load
	}
	rec.LoadL, rec.SurgeX = L, surge
	base := tgt.BaselineRPS

	warmEnd := p.WarmupS
	baseEnd := warmEnd + p.BaselineS
	vulnEnd := baseEnd + p.VulnS
	trigEnd := vulnEnd + T
	recEnd := trigEnd + W
	hystStart, hystEnd := 0, 0
	total := recEnd
	if triggerOn {
		hystStart = recEnd
		hystEnd = recEnd + p.HystDropS + p.HystBackS
		total = hystEnd
	}

	env := fl.LeverEnv()
	var envLevers []levers.Lever
	if k.Env.CPUCores > 0 {
		envLevers = append(envLevers, &levers.L3CPUCores{Service: tgt.Entry, Cores: k.Env.CPUCores})
	}
	if k.Env.MemoryMB > 0 {
		envLevers = append(envLevers, &levers.L4MemoryLimit{Service: tgt.Entry, MemoryMB: k.Env.MemoryMB})
	}
	if k.Env.LBPolicy != "" {
		envLevers = append(envLevers, &levers.L12LBPolicy{
			NewConfig:      fl.lbConfigJSON(k.Env.LBPolicy),
			PreviousConfig: fl.lbConfigJSON(fl.LB.Policy),
		})
	}
	var trigLevers []levers.Lever
	if triggerOn {
		if k.Trigger.CapacityLossN > 0 {
			trigLevers = append(trigLevers, &levers.L2CapacityLoss{Service: tgt.Entry, N: k.Trigger.CapacityLossN, Mode: k.Trigger.CapacityLossMode})
		}
		if k.Trigger.CacheFlush {
			trigLevers = append(trigLevers, &levers.L8CacheFlush{Service: "cache"})
		}
		if k.Trigger.RestartWaveK > 0 {
			trigLevers = append(trigLevers, &levers.L9RestartWave{Service: tgt.Entry, K: k.Trigger.RestartWaveK})
		}
	}
	var mu sync.Mutex
	leverErr := func(what string, err error) {
		if err != nil {
			mu.Lock()
			rec.LeverErrors = append(rec.LeverErrors, what+": "+err.Error())
			mu.Unlock()
		}
	}
	for _, l := range envLevers {
		rec.Levers = append(rec.Levers, l.ID()+":"+l.Name()+"(env)")
		leverErr("apply "+l.ID(), l.Apply(ctx, env))
	}
	defer func() {
		for i := len(envLevers) - 1; i >= 0; i-- {
			_ = envLevers[i].Revert(context.Background(), env)
		}
	}()
	for _, l := range trigLevers {
		rec.Levers = append(rec.Levers, l.ID()+":"+l.Name()+"(trigger)")
	}
	retry := k.Env.ClientRetry
	if retry == nil {
		retry = tgt.ClientRetry
	}
	if retry != nil {
		rec.Levers = append(rec.Levers, fmt.Sprintf("L11:client_retry(max=%d,backoff=%s,timeout_ms=%d)", retry.Max, retry.Backoff, retry.TimeoutMS))
	}
	if triggerOn && surge != 1 {
		rec.Levers = append(rec.Levers, fmt.Sprintf("L1:load_surge(%.2fx)", surge))
	}
	if L != 1 {
		rec.Levers = append(rec.Levers, fmt.Sprintf("L1:load_L(%.2fx)", L))
	}
	restarts0 := fl.RestartCounts(ctx)

	// rl-load runs as a container on the fleet's own network and talks to
	// rl-lb directly, so the measured path does not include Docker
	// Desktop's host port forwarder. Its control endpoint is published on
	// an ephemeral 127.0.0.1 port for the rate changes.
	runDir := filepath.Join(opts.WorkRoot, fl.Project)
	aggName := fmt.Sprintf("agg-%s-%d-%d.jsonl", rec.Kind, seed, time.Now().UnixNano())
	aggPath := filepath.Join(runDir, aggName)
	defer os.Remove(aggPath)
	loadName := fl.Project + "-load"
	_ = exec.Command("docker", "rm", "-f", loadName).Run()
	args := []string{"run", "--rm", "--name", loadName,
		"--network", fl.Project + "_default",
		"--label", "redline.managed=true", "--label", "redline.investigation=" + fl.Project,
		"--cpus", "4", "-e", "GOMAXPROCS=4", "--memory", "512m",
		"-v", opts.LinuxRLLoad + ":/rl-load:ro",
		"-v", runDir + ":/work",
		"-p", "127.0.0.1::7070",
		"alpine:3.22", "/rl-load",
		"--target", fmt.Sprintf("http://rl-lb:8080"),
		"--rate", fmt.Sprintf("%.3f", base),
		"--duration", fmt.Sprintf("%ds", total-warmEnd),
		"--warmup", fmt.Sprintf("%ds", warmEnd),
		"--slo-ms", strconv.Itoa(tgt.SLOMs),
		"--arrival-seed", strconv.FormatInt(seed, 10),
		"--template-seed", strconv.FormatInt(seed^0xdead, 10),
		"--agg-json", "/work/" + aggName,
		"--control", "0.0.0.0:7070",
		"--mix", mixAsFlag(tgt.Mix),
	}
	if retry != nil {
		args = append(args, "--retry-max", strconv.Itoa(retry.Max))
		if retry.Backoff != "" {
			args = append(args, "--backoff", retry.Backoff)
		}
		if retry.TimeoutMS > 0 {
			args = append(args, "--timeout-ms", strconv.Itoa(retry.TimeoutMS))
		}
	}
	var controlAddr string
	setRate := func(x float64) func(context.Context) error {
		return func(context.Context) error { return setRLRate(controlAddr, base*x) }
	}
	sec := func(s int) time.Duration { return time.Duration(s) * time.Second }
	var plan []timedAction
	if L != 1 {
		plan = append(plan, timedAction{sec(baseEnd), "load L", setRate(L)})
	}
	if triggerOn {
		for _, l := range trigLevers {
			l := l
			plan = append(plan, timedAction{sec(vulnEnd), "apply " + l.ID(), func(c context.Context) error { return l.Apply(c, env) }})
		}
		if surge != 1 {
			plan = append(plan, timedAction{sec(vulnEnd), "surge", setRate(L * surge)})
			plan = append(plan, timedAction{sec(trigEnd), "surge off", setRate(L)})
		}
		for i := len(trigLevers) - 1; i >= 0; i-- {
			l := trigLevers[i]
			plan = append(plan, timedAction{sec(trigEnd), "revert " + l.ID(), func(c context.Context) error { return l.Revert(c, env) }})
		}
		plan = append(plan, timedAction{sec(hystStart), "hysteresis drop", setRate(0.5)})
		plan = append(plan, timedAction{sec(hystStart + p.HystDropS), "hysteresis back", setRate(L)})
	}

	loadCtx, cancel := context.WithTimeout(ctx, sec(total+90))
	defer cancel()
	defer exec.Command("docker", "rm", "-f", loadName).Run()
	cmd := exec.CommandContext(loadCtx, "docker", args...)
	logPath := aggPath + ".log"
	lf, _ := os.Create(logPath)
	if lf != nil {
		cmd.Stdout, cmd.Stderr = lf, lf
		defer func() { lf.Close(); os.Remove(logPath) }()
	}
	if err := cmd.Start(); err != nil {
		rec.Verdict, rec.Err = "ERROR", "rl-load start: "+err.Error()
		return
	}
	// t0 is when the generator's control endpoint first answers; rl-load
	// starts its clock right after binding it.
	t0, cerr := waitLoadControl(loadCtx, loadName, &controlAddr, 30*time.Second)
	if cerr != nil {
		_ = cmd.Wait()
		rec.Verdict, rec.Err = "ERROR", "rl-load control: "+cerr.Error()
		return
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	for _, a := range plan {
		a := a
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case <-time.After(time.Until(t0.Add(a.at))):
			case <-done:
				return
			}
			leverErr(a.name, a.fn(loadCtx))
		}()
	}
	// Sample CRASH_LOOP inputs just before the end of W.
	var allDown bool
	wg.Add(1)
	go func() {
		defer wg.Done()
		select {
		case <-time.After(time.Until(t0.Add(sec(recEnd) - 500*time.Millisecond))):
			allDown = fl.AllUpstreamsDown(loadCtx)
		case <-done:
		}
	}()
	werr := cmd.Wait()
	close(done)
	wg.Wait()
	// Make sure every trigger lever is reverted even if a step was skipped.
	for i := len(trigLevers) - 1; i >= 0; i-- {
		_ = trigLevers[i].Revert(context.Background(), env)
	}
	if werr != nil {
		rec.Verdict, rec.Err = "ERROR", "rl-load: "+werr.Error()
		return
	}
	ticks, err := readAgg(aggPath)
	if err != nil {
		rec.Verdict, rec.Err = "ERROR", "agg: "+err.Error()
		return
	}
	rec.RestartEvt = fl.RestartCounts(ctx) - restarts0
	rec.AllDownEnd = allDown
	ts := &judge.Timeseries{RestartEvents: rec.RestartEvt, AllUpstreamsDownAtEnd: allDown}
	for i, t := range ticks {
		ts.Ticks = append(ts.Ticks, judge.Tick{
			T: float64(i), OfferedRPS: t.OfferedRPS, CompletedRPS: t.CompletedRPS,
			Goodput: t.Goodput, P99MS: t.P99MS, ScheduleLagPct: t.ScheduleLagPct,
		})
		rec.G = append(rec.G, round3(t.Goodput))
		rec.Offered = append(rec.Offered, round3(t.OfferedRPS))
		rec.Completed = append(rec.Completed, round3(t.CompletedRPS))
		rec.P99 = append(rec.P99, math.Round(t.P99MS))
		rec.Lag = append(rec.Lag, round3(t.ScheduleLagPct))
	}
	jp := judge.Protocol{
		WarmupEnd:     float64(warmEnd),
		BaselineEnd:   float64(baseEnd),
		VulnerableEnd: float64(vulnEnd),
		TriggerEnd:    float64(trigEnd),
		RecoveryEnd:   float64(recEnd),
		LoadMultiplier: func() float64 {
			if triggerOn {
				return L * surge
			}
			return L
		}(),
	}
	if triggerOn {
		jp.HysteresisStart = float64(hystStart)
		jp.HysteresisEnd = float64(hystEnd)
	}
	v := judge.Classify(ts, jp, judge.DefaultThresholds())
	rec.Verdict = string(v.Class)
	rec.Reason = v.Reason
	rec.Metrics = v.Metrics
	if v.Class == judge.Inconclusive {
		rec.InconclusiveCause = InconclusiveCause(v.Metrics, judge.DefaultThresholds(), v.Reason)
	}
}

// waitLoadControl discovers the generator container's published control
// port and waits until it answers. It returns the time it first answered.
func waitLoadControl(ctx context.Context, name string, addr *string, timeout time.Duration) (time.Time, error) {
	deadline := time.Now().Add(timeout)
	client := &http.Client{Timeout: 300 * time.Millisecond}
	for time.Now().Before(deadline) {
		if *addr == "" {
			out, err := exec.CommandContext(ctx, "docker", "port", name, "7070").Output()
			if err == nil {
				line := strings.TrimSpace(strings.Split(strings.TrimSpace(string(out)), "\n")[0])
				if line != "" {
					*addr = line
				}
			}
		}
		if *addr != "" {
			resp, err := client.Get("http://" + *addr + "/_rl/rate")
			if err == nil {
				resp.Body.Close()
				return time.Now(), nil
			}
		}
		select {
		case <-ctx.Done():
			return time.Time{}, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return time.Time{}, fmt.Errorf("control endpoint of %s not reachable", name)
}

func round3(f float64) float64 { return math.Round(f*1000) / 1000 }

// setRLRate POSTs {"rate": r} to the rl-load control endpoint.
func setRLRate(controlAddr string, r float64) error {
	body := fmt.Sprintf(`{"rate": %.3f}`, r)
	req, err := http.NewRequest("POST", "http://"+controlAddr+"/_rl/rate", strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("rl-load control: %s", resp.Status)
	}
	return nil
}

type aggTick struct {
	OfferedRPS     float64 `json:"offered_rps"`
	CompletedRPS   float64 `json:"completed_rps"`
	Goodput        float64 `json:"goodput_2xx_within_slo"`
	P99MS          float64 `json:"p99_ms"`
	ScheduleLagPct float64 `json:"schedule_lag_pct"`
}

func readAgg(path string) ([]aggTick, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	var out []aggTick
	for dec.More() {
		var t aggTick
		if err := dec.Decode(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

func mixAsFlag(routes []MixRoute) string {
	parts := make([]string, 0, len(routes))
	for _, r := range routes {
		parts = append(parts, fmt.Sprintf("%s:%s:%.3f", r.Method, r.Path, r.Weight))
	}
	return strings.Join(parts, ",")
}

// CollectKnownTriggers returns the known triggers of every bug target dir.
func CollectKnownTriggers(dirs []string) []ZooKnown {
	var out []ZooKnown
	for _, d := range dirs {
		tr, err := loadZooTruth(d)
		if err != nil || tr.Kind == "control" {
			continue
		}
		out = append(out, tr.Known)
	}
	return out
}
