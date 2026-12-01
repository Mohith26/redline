// protocol.go runs ONE experiment ("trial") under the Section 8.1 protocol:
//
//	warmup (discarded) -> baseline window at baseline load (G0, P0)
//	-> vulnerable window: environment levers set, load at L
//	-> trigger window: trigger levers ON for T seconds (load at L, or a
//	   surge of the baseline when load is the only trigger lever)
//	-> recovery window W = max(60 s, 4T): trigger levers OFF, load held at L
//	-> hysteresis probe (only if G_rec < 0.5 x G0): 0.5 x baseline for 30 s,
//	   then back to L for 60 s.
//
// L, the experiment load (Section 8.1 step 3), is the hypothesis's
// trigger.load when the trigger has at least one applicable lever other than
// load: the load is raised to L before the trigger and held at L after the
// trigger is removed, which is exactly the metastability question ("does it
// recover at the same load once the trigger is gone?"). When load is the only
// trigger lever, trigger.load is an L1 surge during the trigger window and L
// is the baseline load. The matching control trial runs the same env and the
// same L with the trigger levers off.
//
// The fast profile scales the protocol windows (warmup, baseline, vulnerable,
// recovery, hysteresis) by 0.4. The trigger duration T is a lever value of
// the experiment, so it is applied as stated and never scaled: an edge tuple
// that says "20 s" means 20 s were applied.
//
// Environment levers (L3 cores, L4 memory, L11 client retry, L12 LB policy)
// are set before the warmup, so G0 is measured with them already in place;
// the matching control trial (same env, trigger off) is what isolates the
// trigger. Every trial starts from a freshly restarted fleet so state from
// one trial (queues, caches, stuck goroutines) cannot leak into the next.
//
// Load is driven by one open-loop rl-load process whose rate is switched
// through its control endpoint at the window boundaries; trigger levers are
// applied and reverted at the same instants.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Mohith26/redline/internal/judge"
	"github.com/Mohith26/redline/internal/levers"
	"github.com/Mohith26/redline/internal/sandbox"
	"github.com/Mohith26/redline/internal/types"
)

// phases holds the protocol window lengths in whole seconds.
type phases struct {
	Warmup, Baseline, Vulnerable, Trigger, Recovery int
	RecoveryTail                                    int
	HystLow, HystBack                               int
	Scale                                           float64
}

func (rc *runCtx) phasePlan(triggerDurS int) phases {
	scale := 1.0
	if rc.profile == "fast" {
		scale = 0.4
	}
	T := triggerDurS
	if T < 5 {
		T = 5
	}
	if T > 120 {
		T = 120
	}
	sc := func(s float64) int {
		v := int(math.Round(s * scale))
		if v < 1 {
			v = 1
		}
		return v
	}
	W := 4 * float64(T)
	if W < 60 {
		W = 60
	}
	return phases{
		Warmup: sc(30), Baseline: sc(30), Vulnerable: sc(30), Trigger: T, Recovery: int(math.Ceil(W * scale)),
		RecoveryTail: sc(30), HystLow: sc(30), HystBack: sc(60), Scale: scale,
	}
}

// leverEvent records one lever action inside a trial, with its offset from
// the start of the load stream.
type leverEvent struct {
	AtS     float64 `json:"at_s"`
	Wall    string  `json:"wall_time"` // RFC3339Nano wall clock of the action
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Action  string  `json:"action"` // apply | revert | skip | rate
	OK      bool    `json:"ok"`
	Detail  string  `json:"detail,omitempty"`
	Detail2 string  `json:"error,omitempty"`
}

// trialResult is one experiment run: what was applied, the verdict, and where
// its timeseries lives.
type trialResult struct {
	N           int                  `json:"n"`
	Kind        string               `json:"kind"` // baseline|trigger|escalation|control|trace|edgemap|verify_*
	HypID       string               `json:"hypothesis_id"`
	Seed        int64                `json:"seed"`
	TriggerOn   bool                 `json:"trigger_on"`
	Surge       float64              `json:"surge"`
	LoadL       float64              `json:"load_L"`
	StartedAt   string               `json:"started_at"`
	LoadT0      string               `json:"load_t0"`
	TriggerS    int                  `json:"trigger_s"`
	Trigger     types.Trigger        `json:"trigger"`
	Env         types.HypEnv         `json:"env"`
	Verdict     judge.Verdict        `json:"verdict"`
	Signals     []judge.SignalResult `json:"signals,omitempty"`
	Events      []leverEvent         `json:"events"`
	Path        string               `json:"timeseries"`
	WallS       float64              `json:"wall_s"`
	Hysteresis  bool                 `json:"hysteresis_probe"`
	RestartsObs int                  `json:"entry_restarts"`
	OOMs        []oomEvent           `json:"oom_events,omitempty"`
	LoadWaitS   float64              `json:"host_load_wait_s,omitempty"`
	HostLoad    float64              `json:"host_load_at_start"`

	ts         *judge.Timeseries
	proto      judge.Protocol
	containers []judge.ContainerSeries
	lbUps      []judge.UpstreamSeries
	restarted  bool
}

// trialFile is the on-disk timeseries document for one trial.
type trialFile struct {
	trialResult
	Phases     phases                  `json:"phases"`
	Protocol   judge.Protocol          `json:"protocol"`
	Ticks      []judge.Tick            `json:"ticks"`
	Containers []judge.ContainerSeries `json:"containers"`
	LB         []judge.UpstreamSeries  `json:"lb_upstreams,omitempty"`
}

// genFor returns the generator config for a hypothesis: the target's normal
// client policy unless the hypothesis sets L11.
func (rc *runCtx) genFor(h types.Hypothesis) genConfig {
	plan := leversFromHypothesis(h, rc.target)
	g := plan.Generator
	if h.Env.ClientRetry == nil {
		g.RetryMax = rc.target.Traffic.ClientRetry.Max
		g.RetryBackoff = rc.target.Traffic.ClientRetry.Backoff
		g.RetryTimeoutMS = rc.target.Traffic.ClientRetry.TimeoutMS
	}
	if g.RetryBackoff == "" {
		g.RetryBackoff = "none"
	}
	if g.RetryTimeoutMS <= 0 {
		g.RetryTimeoutMS = 1000
	}
	return g
}

// runTrial executes one experiment for hypothesis h. kind labels the trial in
// artifacts; triggerOn=false gives the control experiment (same env, trigger
// levers off, no surge).
func (rc *runCtx) runTrial(ctx context.Context, h types.Hypothesis, kind string, triggerOn bool, seed int64) (trialResult, error) {
	started := time.Now()
	rc.trialSeq++
	tr := trialResult{N: rc.trialSeq, Kind: kind, HypID: h.ID, Seed: seed, TriggerOn: triggerOn, Trigger: h.Trigger, Env: h.Env,
		StartedAt: started.UTC().Format(time.RFC3339Nano)}
	ph := rc.phasePlan(h.Trigger.DurationS)
	tr.TriggerS = ph.Trigger
	plan := leversFromHypothesis(h, rc.target)
	for _, l := range plan.Env {
		if lb, ok := l.(*levers.L12LBPolicy); ok && rc.fleetMode() {
			// rl-lb /config replaces the whole config; send it complete.
			lb.NewConfig = rc.lbConfig(policyOf(h))
			lb.PreviousConfig = rc.lbConfig("")
		}
	}
	gen := rc.genFor(h)
	baseRPS := rc.target.Traffic.BaselineRPS

	// 0. Measurement hygiene: wait for the host to be quiet enough that the
	// open-loop generator can keep its schedule (Section 8.2 INCONCLUSIVE).
	tr.LoadWaitS, tr.HostLoad = waitHostLoad(ctx)
	// 1. Fresh fleet.
	if err := rc.resetFleet(ctx); err != nil {
		return tr, fmt.Errorf("reset fleet: %w", err)
	}
	fleet, err := rc.discoverFleet(ctx)
	if err != nil {
		return tr, err
	}
	env := rc.leverEnv(ctx, fleet)
	restartsBefore := rc.entryRestartCount(ctx, fleet)
	L, surge := experimentLoad(h, plan, env)
	if !triggerOn {
		surge = 1.0
	}
	tr.Surge = surge
	tr.LoadL = L

	var evMu sync.Mutex
	t0 := time.Now()
	addEv := func(e leverEvent) {
		evMu.Lock()
		defer evMu.Unlock()
		now := time.Now()
		e.AtS = math.Round(now.Sub(t0).Seconds()*10) / 10
		e.Wall = now.UTC().Format(time.RFC3339Nano)
		tr.Events = append(tr.Events, e)
	}

	// 2. Environment levers for the whole trial.
	for _, l := range plan.Env {
		if reason := skipReason(l, env); reason != "" {
			addEv(leverEvent{ID: l.ID(), Name: l.Name(), Action: "skip", Detail: reason})
			continue
		}
		err := l.Apply(ctx, env)
		addEv(leverEvent{ID: l.ID(), Name: l.Name(), Action: "apply", OK: err == nil, Detail: errStr(err)})
	}
	defer func() {
		for i := len(plan.Env) - 1; i >= 0; i-- {
			_ = plan.Env[i].Revert(context.Background(), env)
		}
	}()

	// 3. Container stats stream for the whole trial (Section 7.5 probe data).
	statsCtx, stopStats := context.WithCancel(ctx)
	stats := rc.startStats(statsCtx, fleet)

	// 4. Load stream with control endpoint.
	total := ph.Warmup + ph.Baseline + ph.Vulnerable + ph.Trigger + ph.Recovery
	aggPath := filepath.Join(rc.runsDir, "trials", fmt.Sprintf("%03d-%s-a.jsonl", tr.N, kind))
	_ = os.MkdirAll(filepath.Dir(aggPath), 0o755)
	ctl, err := freeLocalAddr()
	if err != nil {
		stopStats()
		return tr, err
	}
	proc, err := rc.startLoad(ctx, baseRPS, total, gen, seed, aggPath, ctl)
	if err != nil {
		stopStats()
		return tr, err
	}
	_ = waitControl(ctx, ctl, 5*time.Second)
	// The trial clock starts when the generator's control endpoint answers
	// (rl-load starts its own clock right after binding it).
	t0 = time.Now()
	tr.LoadT0 = t0.UTC().Format(time.RFC3339Nano)
	stats.setT0(t0)
	lbPoll := startLBPoll(statsCtx, env.LBControlURL, t0)

	// 5. Window switches.
	vulnStart := time.Duration(ph.Warmup+ph.Baseline) * time.Second
	trigStart := vulnStart + time.Duration(ph.Vulnerable)*time.Second
	trigEnd := trigStart + time.Duration(ph.Trigger)*time.Second
	done := make(chan struct{})
	var swWG sync.WaitGroup
	swWG.Add(1)
	go func() {
		defer swWG.Done()
		if !sleepUntil(ctx, done, t0.Add(vulnStart)) {
			return
		}
		if L != 1.0 {
			err := postRate(ctl, baseRPS*L)
			addEv(leverEvent{ID: "L1", Name: "load", Action: "rate", OK: err == nil, Detail: fmt.Sprintf("L %.2fx (vulnerable window)", L), Detail2: errStr(err)})
		}
		if !sleepUntil(ctx, done, t0.Add(trigStart)) {
			return
		}
		var applyWG sync.WaitGroup
		if triggerOn {
			if surge != 1.0 {
				err := postRate(ctl, baseRPS*L*surge)
				addEv(leverEvent{ID: "L1", Name: "load", Action: "rate", OK: err == nil, Detail: fmt.Sprintf("surge %.2fx", L*surge), Detail2: errStr(err)})
			}
			for _, l := range plan.Trigger {
				l := l
				if reason := skipReason(l, env); reason != "" {
					addEv(leverEvent{ID: l.ID(), Name: l.Name(), Action: "skip", Detail: reason})
					continue
				}
				applyWG.Add(1)
				go func() {
					defer applyWG.Done()
					err := l.Apply(ctx, env)
					addEv(leverEvent{ID: l.ID(), Name: l.Name(), Action: "apply", OK: err == nil, Detail: errStr(err)})
					if err == nil && l.ID() == "L9" {
						tr.restarted = true
					}
				}()
			}
		}
		sleepUntil(ctx, done, t0.Add(trigEnd))
		applyWG.Wait()
		if triggerOn {
			for i := len(plan.Trigger) - 1; i >= 0; i-- {
				err := plan.Trigger[i].Revert(context.Background(), env)
				addEv(leverEvent{ID: plan.Trigger[i].ID(), Name: plan.Trigger[i].Name(), Action: "revert", OK: err == nil, Detail: errStr(err)})
			}
			if surge != 1.0 {
				err := postRate(ctl, baseRPS*L)
				addEv(leverEvent{ID: "L1", Name: "load", Action: "rate", OK: err == nil, Detail: fmt.Sprintf("back to L %.2fx", L), Detail2: errStr(err)})
			}
		}
	}()
	loadErr := proc.Wait()
	close(done)
	swWG.Wait()
	// End of W: are all entry replicas down (Section 8.2 CRASH_LOOP input)?
	allDown := rc.allEntryDown(ctx, fleet)
	if loadErr != nil {
		stopStats()
		return tr, fmt.Errorf("rl-load: %v (%s)", loadErr, tailStr(proc.stderr.String(), 300))
	}
	ticks, err := readTicks(aggPath)
	if err != nil {
		stopStats()
		return tr, err
	}
	enrichFromRecords(ticks, strings.TrimSuffix(aggPath, ".jsonl")+".rec")
	p := judge.Protocol{
		WarmupEnd:      float64(ph.Warmup),
		BaselineEnd:    float64(ph.Warmup + ph.Baseline),
		VulnerableEnd:  float64(ph.Warmup + ph.Baseline + ph.Vulnerable),
		TriggerEnd:     float64(ph.Warmup + ph.Baseline + ph.Vulnerable + ph.Trigger),
		RecoveryEnd:    float64(total),
		LoadMultiplier: L,
		RecoveryTailS:  float64(ph.RecoveryTail),
	}
	ts := &judge.Timeseries{Ticks: ticks, AllUpstreamsDownAtEnd: allDown}
	v := judge.Classify(ts, p, rc.thresholds)

	// 6. Hysteresis probe when not recovered at L.
	if v.Class != judge.Inconclusive && v.Metrics.GRec < rc.thresholds.CollapseFrac*v.Metrics.G0 {
		tr.Hysteresis = true
		aggB := strings.TrimSuffix(aggPath, "-a.jsonl") + "-b.jsonl"
		ctl2, err := freeLocalAddr()
		if err == nil {
			hs := len(ticks)
			proc2, err := rc.startLoad(ctx, baseRPS*0.5, ph.HystLow+ph.HystBack, gen, seed+7919, aggB, ctl2)
			if err == nil {
				tB := time.Now()
				addEv(leverEvent{ID: "L1", Name: "load", Action: "rate", OK: true, Detail: "hysteresis 0.50x"})
				_ = waitControl(ctx, ctl2, 5*time.Second)
				d2 := make(chan struct{})
				go func() {
					if sleepUntil(ctx, d2, tB.Add(time.Duration(ph.HystLow)*time.Second)) {
						_ = postRate(ctl2, baseRPS*L)
						addEv(leverEvent{ID: "L1", Name: "load", Action: "rate", OK: true, Detail: "hysteresis back to L"})
					}
				}()
				err = proc2.Wait()
				close(d2)
				if err == nil {
					if tb, err := readTicks(aggB); err == nil {
						enrichFromRecords(tb, strings.TrimSuffix(aggB, ".jsonl")+".rec")
						for i := range tb {
							tb[i].T = float64(hs + i)
						}
						ts.Ticks = append(ts.Ticks, tb...)
						p.HysteresisStart = float64(hs)
						p.HysteresisEnd = float64(hs + len(tb))
						p.HysteresisTailS = float64(ph.HystBack)
						v = judge.Classify(ts, p, rc.thresholds)
					}
				}
			}
		}
	}
	stopStats()
	restartsAfter := rc.entryRestartCount(context.Background(), fleet)
	tr.RestartsObs = restartsAfter - restartsBefore
	if tr.RestartsObs > 0 && !tr.restarted {
		ts.RestartEvents = tr.RestartsObs
		v = judge.Classify(ts, p, rc.thresholds)
	}
	// OOM kills during the trial: an OOM of Redline's own infrastructure
	// (rl-lb, ingress, toxiproxy) invalidates the trial; a target-service
	// OOM is a real failure mode and is kept as evidence.
	if ooms, err := rc.oomEvents(context.Background(), started, time.Now()); err == nil {
		tr.OOMs = ooms
		for _, o := range ooms {
			if o.Infra {
				v.Class = judge.Inconclusive
				v.Reason = "infra_oom: " + o.Service + " was OOM-killed during the trial; " + v.Reason
				break
			}
		}
	}
	tr.Verdict = v
	tr.ts = ts
	tr.proto = p
	tr.containers = stats.series(fleet, rc.target.Entry, len(ts.Ticks))
	tr.lbUps = lbPoll.series(len(ts.Ticks))
	tr.WallS = math.Round(time.Since(started).Seconds())
	// INCONCLUSIVE trials (host noise, generator lag, infra OOM) say nothing
	// about the target and do not count against the run budget; they are
	// still recorded (trials, experiments.jsonl) and counted separately.
	if v.Class == judge.Inconclusive {
		inconclusiveTrials[rc]++
	} else {
		rc.runsUsed++
	}

	path := filepath.Join(rc.runsDir, "trials", fmt.Sprintf("%03d-%s.json", tr.N, kind))
	tr.Path = path
	_ = writeJSON(path, trialFile{trialResult: tr, Phases: ph, Protocol: p, Ticks: ts.Ticks, Containers: tr.containers, LB: tr.lbUps})
	rc.appendExperiment(tr)
	fmt.Printf("[RUN %d] %s hyp=%s seed=%d surge=%.2fx T=%ds -> %s G0=%.3f minG=%.3f G_rec=%.3f%s (%.0fs)\n",
		tr.N, kind, h.ID, seed, surge, ph.Trigger, v.Class, v.Metrics.G0, v.Metrics.MinGTrigger, v.Metrics.GRec,
		map[bool]string{true: " +hysteresis", false: ""}[tr.Hysteresis], tr.WallS)
	rc.trials = append(rc.trials, tr)
	rc.saveState()
	return tr, nil
}

func policyOf(h types.Hypothesis) string {
	switch h.Env.LBPolicy {
	case "round_robin", "least_conn", "random":
		return h.Env.LBPolicy
	}
	return ""
}

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func tailStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// skipReason says why a lever cannot run in this fleet ("" means it can).
func skipReason(l levers.Lever, env *levers.Env) string {
	switch l.ID() {
	case "L5", "L6", "L7":
		if env.Toxiproxy == "" {
			return "no toxiproxy in fleet"
		}
	case "L12":
		if env.LBControlURL == "" {
			return "no rl-lb in fleet"
		}
	}
	svc := ""
	switch v := l.(type) {
	case *levers.L2CapacityLoss:
		svc = v.Service
		if cs, ok := env.Fleet[svc]; ok && v.N >= len(cs) {
			return fmt.Sprintf("capacity_loss n=%d needs more than %d replica(s) of %s", v.N, len(cs), svc)
		}
	case *levers.L3CPUCores:
		svc = v.Service
	case *levers.L4MemoryLimit:
		svc = v.Service
	case *levers.L8CacheFlush:
		svc = v.Service
		if _, ok := env.FlushCommands[svc]; !ok {
			return "no flush command declared for " + svc
		}
	case *levers.L9RestartWave:
		svc = v.Service
	}
	if svc != "" {
		if _, ok := env.Fleet[svc]; !ok {
			return "service " + svc + " not in fleet"
		}
	}
	return ""
}

// leverEnv builds the levers.Env for the current fleet, including the rl-lb
// control URL in fleet mode.
func (rc *runCtx) leverEnv(ctx context.Context, fleet map[string][]*sandboxContainer) *levers.Env {
	env := &levers.Env{Fleet: fleet, FlushCommands: rc.target.FlushCmds, Toxiproxy: rc.toxiproxyURL(ctx)}
	if rc.fleetMode() {
		if out, err := runCmdOut(ctx, "docker", rc.composeArgs("port", "rl-lb", "9090"), 15*time.Second); err == nil {
			if line := strings.TrimSpace(strings.Split(strings.TrimSpace(out), "\n")[0]); line != "" {
				env.LBControlURL = "http://" + line
			}
		}
	}
	// rl-lb and the ingress are infrastructure, not target services levers
	// may act on.
	delete(env.Fleet, "rl-lb")
	delete(env.Fleet, toxiproxyService)
	delete(env.Fleet, sandbox.ComposeIngressService)
	return env
}

// resetFleet restarts every service of the investigation and waits until the
// entry answers HTTP again.
func (rc *runCtx) resetFleet(ctx context.Context) error {
	if err := runCmd(ctx, "docker", rc.composeArgs("restart", "-t", "1"), nil, 2*time.Minute); err != nil {
		// A restart re-binds the previous ephemeral host port, which another
		// process may have taken meanwhile; recreating picks a fresh port.
		fmt.Printf("[RESET] restart failed (%v); recreating the fleet on new host ports\n", err)
		var err2 error
		for i := 0; i < 3; i++ {
			if err2 = rc.rebindPorts(); err2 != nil {
				continue
			}
			if err2 = runCmd(ctx, "docker", rc.composeArgs("up", "-d", "--no-build", "--force-recreate"), nil, 4*time.Minute); err2 == nil {
				break
			}
		}
		if err2 != nil {
			return err2
		}
	}
	port, err := rc.discoverEntryPort(ctx)
	if err == nil {
		rc.entryHostPort = port
	}
	return rc.waitEntryHTTP(ctx, 60*time.Second)
}

// waitEntryHTTP polls the first mix route until any non-5xx HTTP response.
func (rc *runCtx) waitEntryHTTP(ctx context.Context, d time.Duration) error {
	path := "/"
	if len(rc.target.Traffic.Mix) > 0 {
		path = fillTemplate(rc.target.Traffic.Mix[0].Path)
	}
	url := fmt.Sprintf("http://127.0.0.1:%d%s", rc.entryHostPort, path)
	cl := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(d)
	ok := 0
	need := 2
	if rc.fleetMode() {
		need = 4 * rc.target.Replicas // round robin touches every replica
	}
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		method := "GET"
		if len(rc.target.Traffic.Mix) > 0 && rc.target.Traffic.Mix[0].Method != "" {
			method = rc.target.Traffic.Mix[0].Method
		}
		req, _ := http.NewRequestWithContext(ctx, method, url, nil)
		resp, err := cl.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode < 500 {
				ok++
				if ok >= need {
					return nil
				}
				continue
			}
		}
		ok = 0
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("entry did not answer at %s within %s", url, d)
}

func fillTemplate(p string) string {
	r := strings.NewReplacer("{user}", "1", "{word}", "a", "{int}", "1")
	return r.Replace(p)
}

// entryRestartCount sums Docker's RestartCount over the entry replicas.
func (rc *runCtx) entryRestartCount(ctx context.Context, fleet map[string][]*sandboxContainer) int {
	n := 0
	for _, c := range fleet[rc.target.Entry] {
		out, err := runCmdOut(ctx, "docker", []string{"inspect", "--format", "{{.RestartCount}}", c.ID}, 10*time.Second)
		if err == nil {
			k, _ := strconv.Atoi(strings.TrimSpace(out))
			n += k
		}
	}
	return n
}

// --- rl-load process ---

type loadProc struct {
	cmd    *exec.Cmd
	stderr *bytes.Buffer
	cancel context.CancelFunc
}

func (p *loadProc) Wait() error {
	defer p.cancel()
	return p.cmd.Wait()
}

func (rc *runCtx) startLoad(ctx context.Context, rate float64, durS int, g genConfig, seed int64, aggPath, ctl string) (*loadProc, error) {
	if generatorInFleet() {
		return rc.startLoadInFleet(ctx, rate, durS, g, seed, aggPath, ctl)
	}
	_ = writeJSON(generatorRecordPath(aggPath), generatorRecord{Where: "host", Target: fmt.Sprintf("http://127.0.0.1:%d", rc.entryHostPort), Control: ctl})
	rlLoad := findRLLoad()
	if rlLoad == "" {
		return nil, fmt.Errorf("rl-load binary not found; build it with: go build -o bin/rl-load ./cmd/rl-load")
	}
	mixSlice := rc.target.Traffic.Mix
	if len(g.Mix) > 0 {
		mixSlice = g.Mix
	}
	args := []string{
		"--target", fmt.Sprintf("http://127.0.0.1:%d", rc.entryHostPort),
		"--rate", fmt.Sprintf("%.2f", rate),
		"--duration", fmt.Sprintf("%ds", durS),
		"--warmup", "0s",
		"--slo-ms", strconv.Itoa(rc.target.Traffic.SLOMS),
		"--retry-max", strconv.Itoa(g.RetryMax),
		"--backoff", g.RetryBackoff,
		"--timeout-ms", strconv.Itoa(g.RetryTimeoutMS),
		"--arrival-seed", fmt.Sprintf("%d", uint64(seed)),
		"--template-seed", fmt.Sprintf("%d", uint64(seed^0xdead)),
		"--agg-json", aggPath,
		"--record-log", strings.TrimSuffix(aggPath, ".jsonl") + ".rec",
		"--control", ctl,
	}
	if mix := mixAsFlag(mixSlice); mix != "" {
		args = append(args, "--mix", mix)
	}
	cctx, cancel := context.WithTimeout(ctx, time.Duration(durS+60)*time.Second)
	cmd := exec.CommandContext(cctx, rlLoad, args...)
	var eb bytes.Buffer
	cmd.Stderr = &eb
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	return &loadProc{cmd: cmd, stderr: &eb, cancel: cancel}, nil
}

func waitControl(ctx context.Context, addr string, d time.Duration) error {
	cl := &http.Client{Timeout: 500 * time.Millisecond}
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		resp, err := cl.Get("http://" + addr + "/_rl/rate")
		if err == nil {
			resp.Body.Close()
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("rl-load control %s not ready", addr)
}

func postRate(addr string, rate float64) error {
	cl := &http.Client{Timeout: 2 * time.Second}
	body := fmt.Sprintf(`{"rate":%.3f}`, rate)
	var err error
	for i := 0; i < 3; i++ {
		var resp *http.Response
		resp, err = cl.Post("http://"+addr+"/_rl/rate", "application/json", strings.NewReader(body))
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return nil
			}
			err = fmt.Errorf("status %d", resp.StatusCode)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return err
}

// sleepUntil waits for t; false if ctx ended or done closed first.
func sleepUntil(ctx context.Context, done <-chan struct{}, t time.Time) bool {
	d := time.Until(t)
	if d <= 0 {
		return true
	}
	select {
	case <-time.After(d):
		return true
	case <-done:
		return false
	case <-ctx.Done():
		return false
	}
}

type aggTickFull struct {
	OfferedRPS      float64        `json:"offered_rps"`
	CompletedRPS    float64        `json:"completed_rps"`
	Goodput2xxInSLO float64        `json:"goodput_2xx_within_slo"`
	P50MS           float64        `json:"p50_ms"`
	P99MS           float64        `json:"p99_ms"`
	RetriesInFlight int            `json:"retries_in_flight"`
	ScheduleLagPct  float64        `json:"schedule_lag_pct"`
	ErrorsByClass   map[string]int `json:"errors_by_class"`
}

// readTicks converts an rl-load agg-json stream to judge ticks. rl-load's
// goodput_2xx_within_slo is already the per-second fraction of completed
// requests that were 2xx within the SLO.
func readTicks(path string) ([]judge.Tick, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	var out []judge.Tick
	for dec.More() {
		var a aggTickFull
		if err := dec.Decode(&a); err != nil {
			return nil, err
		}
		errs := 0
		for _, n := range a.ErrorsByClass {
			errs += n
		}
		er := 0.0
		if a.CompletedRPS > 0 {
			er = float64(errs) / a.CompletedRPS
		}
		out = append(out, judge.Tick{
			T: float64(len(out)), OfferedRPS: a.OfferedRPS, CompletedRPS: a.CompletedRPS,
			Goodput: a.Goodput2xxInSLO, ErrorRate: er, P99MS: a.P99MS, P50MS: a.P50MS,
			ScheduleLagPct: a.ScheduleLagPct, RetriesInFly: a.RetriesInFlight,
		})
	}
	return out, nil
}

// enrichFromRecords fills two per-second fields from rl-load's per-request
// binary log (42-byte records, see cmd/rl-load/record.go), because the agg
// stream does not carry them yet:
//
//   - ScheduleLagPct: the fraction of arrivals scheduled in that second that
//     started more than one mean interarrival late (Section 8.2's generator
//     health gate; the agg field is always 0 today).
//   - RetriesInFly: client retry attempts in flight, counting a request's
//     retry phase (after its first attempt) in every second it spans. The
//     agg field only counts retries sleeping in backoff, so it stays 0 when
//     the client retries without backoff.
//
// If the log is missing the ticks are left unchanged.
func enrichFromRecords(ticks []judge.Tick, path string) {
	b, err := os.ReadFile(path)
	if err != nil || len(b) < 42 || len(ticks) == 0 {
		return
	}
	n := len(ticks)
	sched := make([]float64, n)
	late := make([]float64, n)
	retry := make([]int, n)
	type rec struct {
		schedNS, startNS, endNS int64
		lagUS                   uint32
		attempts                uint8
	}
	var recs []rec
	for off := 0; off+42 <= len(b); off += 42 {
		r := b[off : off+42]
		le64 := func(x []byte) int64 {
			var v uint64
			for i := 7; i >= 0; i-- {
				v = v<<8 | uint64(x[i])
			}
			return int64(v)
		}
		lag := uint32(r[32]) | uint32(r[33])<<8 | uint32(r[34])<<16 | uint32(r[35])<<24
		recs = append(recs, rec{schedNS: le64(r[4:12]), startNS: le64(r[12:20]), endNS: le64(r[20:28]), lagUS: lag, attempts: r[38]})
	}
	for _, r := range recs {
		if i := int(r.schedNS / 1e9); i >= 0 && i < n {
			sched[i]++
		}
	}
	for _, r := range recs {
		i := int(r.schedNS / 1e9)
		if i < 0 || i >= n || sched[i] == 0 {
			continue
		}
		interarrivalUS := 1e6 / sched[i]
		if float64(r.lagUS) > interarrivalUS {
			late[i]++
		}
		if r.attempts > 1 && r.endNS > r.startNS {
			first := r.startNS + (r.endNS-r.startNS)/int64(r.attempts)
			for s := int(first / 1e9); s <= int(r.endNS/1e9) && s < n; s++ {
				if s >= 0 {
					retry[s]++
				}
			}
		}
	}
	for i := range ticks {
		if sched[i] > 0 {
			ticks[i].ScheduleLagPct = late[i] / sched[i]
		}
		ticks[i].RetriesInFly = retry[i]
	}
}

// --- container stats (docker stats stream) ---

type statSample struct {
	at  float64
	cpu float64
	mem float64
	lim float64
}

type statsCollector struct {
	mu     sync.Mutex
	t0     time.Time
	byName map[string][]statSample
	limits map[string]float64 // CPU limit in cores per container name
}

func (s *statsCollector) setT0(t time.Time) {
	s.mu.Lock()
	s.t0 = t
	s.mu.Unlock()
}

// startStats streams `docker stats` for every container in the fleet.
func (rc *runCtx) startStats(ctx context.Context, fleet map[string][]*sandboxContainer) *statsCollector {
	sc := &statsCollector{t0: time.Now(), byName: map[string][]statSample{}, limits: map[string]float64{}}
	var ids []string
	ncpu := rc.hostCPUs(ctx)
	for _, cs := range fleet {
		for _, c := range cs {
			ids = append(ids, c.ID)
			lim := ncpu
			out, err := runCmdOut(ctx, "docker", []string{"inspect", "--format", "{{.HostConfig.NanoCpus}}", c.ID}, 10*time.Second)
			if err == nil {
				if n, _ := strconv.ParseFloat(strings.TrimSpace(out), 64); n > 0 {
					lim = n / 1e9
				}
			}
			sc.limits[strings.TrimPrefix(c.Name, "/")] = lim
		}
	}
	if len(ids) == 0 {
		return sc
	}
	args := append([]string{"stats", "--format", "{{json .}}"}, ids...)
	cmd := exec.CommandContext(ctx, "docker", args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return sc
	}
	if err := cmd.Start(); err != nil {
		return sc
	}
	go func() {
		defer cmd.Wait()
		r := bufio.NewReader(out)
		for {
			line, err := r.ReadString('\n')
			if i := strings.Index(line, "{"); i >= 0 {
				var raw struct {
					Name     string `json:"Name"`
					CPUPerc  string `json:"CPUPerc"`
					MemUsage string `json:"MemUsage"`
				}
				js := line[i:]
				if k := strings.LastIndex(js, "}"); k >= 0 {
					js = js[:k+1] // docker stats appends ANSI clear codes
				}
				if json.Unmarshal([]byte(js), &raw) == nil && raw.Name != "" {
					mem, lim := parseMemPair(raw.MemUsage)
					sc.mu.Lock()
					at := time.Since(sc.t0).Seconds()
					sc.byName[raw.Name] = append(sc.byName[raw.Name], statSample{at: at, cpu: parsePct(raw.CPUPerc), mem: mem, lim: lim})
					sc.mu.Unlock()
				}
			}
			if err != nil {
				return
			}
		}
	}()
	return sc
}

// series returns per-second series aligned to tick indexes [0, n).
func (s *statsCollector) series(fleet map[string][]*sandboxContainer, entry string, n int) []judge.ContainerSeries {
	s.mu.Lock()
	defer s.mu.Unlock()
	var svcs []string
	for k := range fleet {
		svcs = append(svcs, k)
	}
	sort.Strings(svcs)
	var out []judge.ContainerSeries
	for _, svc := range svcs {
		for _, c := range fleet[svc] {
			name := strings.TrimPrefix(c.Name, "/")
			samples := s.byName[name]
			cs := judge.ContainerSeries{Service: svc, Entry: svc == entry, CPULimitCores: s.limits[name],
				CPUPct: make([]float64, n), MemBytes: make([]float64, n)}
			j := 0
			var last statSample
			for i := 0; i < n; i++ {
				for j < len(samples) && samples[j].at < float64(i+1) {
					last = samples[j]
					j++
				}
				cs.CPUPct[i] = last.cpu
				cs.MemBytes[i] = last.mem
				if last.lim > 0 {
					cs.MemLimitBytes = last.lim
				}
			}
			out = append(out, cs)
		}
	}
	return out
}

func parsePct(s string) float64 {
	v, _ := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(s), "%"), 64)
	return v
}

// parseMemPair parses "12.3MiB / 7.6GiB".
func parseMemPair(s string) (float64, float64) {
	a, b, _ := strings.Cut(s, "/")
	return parseBytes(a), parseBytes(b)
}

func parseBytes(s string) float64 {
	s = strings.TrimSpace(s)
	units := []struct {
		suf string
		m   float64
	}{{"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}, {"GB", 1e9}, {"MB", 1e6}, {"kB", 1e3}, {"B", 1}}
	for _, u := range units {
		if strings.HasSuffix(s, u.suf) {
			v, _ := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(s, u.suf)), 64)
			return v * u.m
		}
	}
	v, _ := strconv.ParseFloat(s, 64)
	return v
}

func (rc *runCtx) hostCPUs(ctx context.Context) float64 {
	if rc.ncpu > 0 {
		return rc.ncpu
	}
	out, err := runCmdOut(ctx, "docker", []string{"info", "--format", "{{.NCPU}}"}, 15*time.Second)
	if err == nil {
		if n, _ := strconv.ParseFloat(strings.TrimSpace(out), 64); n > 0 {
			rc.ncpu = n
			return n
		}
	}
	return 1
}

// experimentLoad returns the experiment load L and the trigger-window surge
// (both multiples of baseline load) for hypothesis h in this fleet, per the
// rule in the file comment: a trigger with at least one applicable non-load
// lever holds L = trigger.load from the vulnerable window through recovery
// (surge 1); a load-only trigger is a surge of trigger.load over L = 1.
func experimentLoad(h types.Hypothesis, plan leverPlan, env *levers.Env) (L, surge float64) {
	other := false
	for _, l := range plan.Trigger {
		if env == nil || skipReason(l, env) == "" {
			other = true
		}
	}
	if !other {
		return 1.0, plan.Generator.LoadMultiplier
	}
	L = h.Trigger.Load
	if L < 0.25 {
		L = 1.0
	}
	return L, 1.0
}

// --- rl-lb per-upstream counters (Section 7.5 "rl-lb per-upstream in-flight
// counts"), polled once per second during a trial ---

type lbSample struct {
	at   float64
	reqs map[string]float64
	errs map[string]float64
}

type lbPoller struct {
	mu      sync.Mutex
	samples []lbSample
	order   []string
}

func startLBPoll(ctx context.Context, base string, t0 time.Time) *lbPoller {
	p := &lbPoller{}
	if base == "" {
		return p
	}
	cl := &http.Client{Timeout: 800 * time.Millisecond}
	go func() {
		tk := time.NewTicker(time.Second)
		defer tk.Stop()
		for {
			var st struct {
				Upstreams []struct {
					URL  string  `json:"url"`
					Reqs float64 `json:"total_requests"`
					Errs float64 `json:"total_errors"`
				} `json:"upstreams"`
			}
			if resp, err := cl.Get(base + "/_lb/stats"); err == nil {
				if json.NewDecoder(resp.Body).Decode(&st) == nil {
					sm := lbSample{at: time.Since(t0).Seconds(), reqs: map[string]float64{}, errs: map[string]float64{}}
					p.mu.Lock()
					for _, u := range st.Upstreams {
						if _, ok := sm.reqs[u.URL]; !ok && len(p.samples) == 0 {
							p.order = append(p.order, u.URL)
						}
						sm.reqs[u.URL], sm.errs[u.URL] = u.Reqs, u.Errs
					}
					p.samples = append(p.samples, sm)
					p.mu.Unlock()
				}
				resp.Body.Close()
			}
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
			}
		}
	}()
	return p
}

// series turns cumulative counters into per-second deltas aligned to tick
// indexes [0, n) (tick i covers seconds [i, i+1) after t0).
func (p *lbPoller) series(n int) []judge.UpstreamSeries {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.samples) < 2 || n <= 0 {
		return nil
	}
	// cumulative value at time x: last sample at or before x
	at := func(name string, x float64, errs bool) float64 {
		v := 0.0
		for _, s := range p.samples {
			if s.at > x {
				break
			}
			if errs {
				v = s.errs[name]
			} else {
				v = s.reqs[name]
			}
		}
		return v
	}
	var out []judge.UpstreamSeries
	for _, name := range p.order {
		u := judge.UpstreamSeries{Upstream: name, Reqs: make([]float64, n), Errs: make([]float64, n)}
		for i := 0; i < n; i++ {
			u.Reqs[i] = math.Max(0, at(name, float64(i+1), false)-at(name, float64(i), false))
			u.Errs[i] = math.Max(0, at(name, float64(i+1), true)-at(name, float64(i), true))
		}
		out = append(out, u)
	}
	return out
}

// experimentRecord is the compact per-experiment record appended to
// runs/<inv>/experiments.jsonl after every trial (Section 9.4 Experiment +
// Verdict): lever settings, lever on/off times, seeds, verdict and metrics.
type experimentRecord struct {
	InvestigationID string         `json:"investigation_id"`
	N               int            `json:"n"`
	Kind            string         `json:"kind"`
	HypothesisID    string         `json:"hypothesis_id"`
	Seed            int64          `json:"seed"`
	ArrivalSeed     int64          `json:"arrival_seed"`
	TemplateSeed    int64          `json:"template_seed"`
	TriggerOn       bool           `json:"trigger_on"`
	Env             types.HypEnv   `json:"env"`
	Trigger         types.Trigger  `json:"trigger"`
	LoadL           float64        `json:"load_L"`
	Surge           float64        `json:"surge"`
	TriggerS        int            `json:"trigger_s"`
	Profile         string         `json:"profile"`
	StartedAt       string         `json:"started_at"`
	LoadT0          string         `json:"load_t0"`
	WallS           float64        `json:"wall_s"`
	Events          []leverEvent   `json:"lever_events"`
	Verdict         judge.Verdict  `json:"verdict"`
	Protocol        judge.Protocol `json:"protocol"`
	Timeseries      string         `json:"timeseries"`
	OOMs            []oomEvent     `json:"oom_events,omitempty"`
}

func (rc *runCtx) appendExperiment(tr trialResult) {
	rec := experimentRecord{InvestigationID: rc.invID, N: tr.N, Kind: tr.Kind, HypothesisID: tr.HypID, Seed: tr.Seed,
		ArrivalSeed: tr.Seed, TemplateSeed: tr.Seed ^ 0xdead, TriggerOn: tr.TriggerOn, Env: tr.Env, Trigger: tr.Trigger,
		LoadL: tr.LoadL, Surge: tr.Surge, TriggerS: tr.TriggerS, Profile: rc.profile, StartedAt: tr.StartedAt,
		LoadT0: tr.LoadT0, WallS: tr.WallS, Events: tr.Events, Verdict: tr.Verdict, Protocol: tr.proto, Timeseries: tr.Path, OOMs: tr.OOMs}
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(rc.runsDir, "experiments.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}

// allEntryDown reports whether no entry replica is running (exited, dead,
// restarting, or paused) right now. Used at the end of the recovery window.
func (rc *runCtx) allEntryDown(ctx context.Context, fleet map[string][]*sandboxContainer) bool {
	cs := fleet[rc.target.Entry]
	if len(cs) == 0 {
		return false
	}
	for _, c := range cs {
		out, err := runCmdOut(ctx, "docker", []string{"inspect", "--format", "{{.State.Running}} {{.State.Paused}} {{.State.Restarting}}", c.ID}, 10*time.Second)
		if err != nil {
			continue // unknown counts as down
		}
		if strings.TrimSpace(out) == "true false false" {
			return false
		}
	}
	return true
}

// inconclusiveTrials counts INCONCLUSIVE trials per investigation (they do
// not consume the run budget).
var inconclusiveTrials = map[*runCtx]int{}

// waitHostLoad blocks until the host 1-minute load average is below
// REDLINE_MAX_HOST_LOAD (default 12) or REDLINE_MAX_LOAD_WAIT_S (default
// 1200 s) passes; it returns the wait and the load at start.
func waitHostLoad(ctx context.Context) (float64, float64) {
	max := 12.0
	if v, err := strconv.ParseFloat(os.Getenv("REDLINE_MAX_HOST_LOAD"), 64); err == nil && v > 0 {
		max = v
	}
	limit := 1200.0
	if v, err := strconv.ParseFloat(os.Getenv("REDLINE_MAX_LOAD_WAIT_S"), 64); err == nil && v >= 0 {
		limit = v
	}
	waitNoLLM(ctx)
	t0 := time.Now()
	for {
		l := hostLoad1()
		if l < 0 || l < max || time.Since(t0).Seconds() >= limit || ctx.Err() != nil {
			w := math.Round(time.Since(t0).Seconds())
			if w > 0 {
				fmt.Printf("[RUN] waited %.0fs for host load %.1f < %.0f\n", w, l, max)
			}
			return w, l
		}
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
		}
	}
}

func hostLoad1() float64 {
	out, err := exec.Command("uptime").Output()
	if err != nil {
		return -1
	}
	s := string(out)
	i := strings.Index(s, "load average")
	if i < 0 {
		return -1
	}
	s = s[i:]
	if j := strings.Index(s, ":"); j >= 0 {
		s = s[j+1:]
	}
	f := strings.Fields(strings.ReplaceAll(s, ",", " "))
	if len(f) == 0 {
		return -1
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return -1
	}
	return v
}
