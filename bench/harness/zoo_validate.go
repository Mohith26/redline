// Package harness: zoo_validate.go is the end-to-end validator for the bug
// zoo (spec Section 14.2). It brings each target up on docker compose, runs a
// short baseline via rl-load, applies truth.yaml's known_trigger, and classifies
// the result with internal/judge.
//
// It is invoked by bench/harness/zoo_validate_test.go under the `zoovalidate`
// build tag so `go test ./...` does not accidentally spin up Docker.
package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Mohith26/redline/internal/judge"
)

// ZooTruth is the subset of truth.yaml this validator reads.
type ZooTruth struct {
	Name            string
	Kind            string // "" or "control"
	BugClass        string
	ExpectedVerdict string
	Trigger         ZooTrigger
}

// ZooTrigger describes the known_trigger block the validator can apply.
type ZooTrigger struct {
	Load             float64
	DurationS        int
	CapacityLossN    int    // number of replicas to disable
	CapacityLossMode string // hang|maintenance_mode_1|kill
	CacheFlushAtS    int    // for stampede: run FLUSHALL at t=S
	RestartWaveK     int    // for coldstart: restart K replicas
}

// ZooTarget is the subset of target.yaml this validator reads.
type ZooTarget struct {
	Name           string
	Entry          string
	Port           int
	Replicas       int
	BaselineRPS    int
	SLOMs          int
	MixRoutes      []MixRoute
	ClientRetryMax int
	ClientTimeout  int
}

// MixRoute is one weighted route in the traffic mix.
type MixRoute struct {
	Method string
	Path   string
	Weight float64
}

// ZooResult is one target's validation outcome.
type ZooResult struct {
	Name                 string  `json:"name"`
	Kind                 string  `json:"kind"`
	BaselineStable3of3   bool    `json:"baseline_stable_3of3"`
	BaselineStableCount  int     `json:"baseline_stable_count"`
	TriggerVerdictCount  int     `json:"trigger_verdict_count"`
	ExpectedVerdict      string  `json:"expected_verdict"`
	BaselineVerdicts     []string `json:"baseline_verdicts"`
	TriggerVerdicts      []string `json:"trigger_verdicts"`
	BaselineG0           float64 `json:"baseline_g0"`
	BaselineP99MS        float64 `json:"baseline_p99_ms"`
	Notes                string  `json:"notes"`
}

// ValidateOptions controls how the validator runs.
type ValidateOptions struct {
	TargetsDir     string
	BinaryRLLoad   string
	BaselineSecs   int
	TriggerSecs    int
	Repeats        int
	ProjectPrefix  string
	HostPort       int // host port to publish; 0 lets compose pick
	PerTargetBudget time.Duration
}

// DefaultValidateOptions returns conservative defaults.
func DefaultValidateOptions() ValidateOptions {
	return ValidateOptions{
		BaselineSecs:    15,
		TriggerSecs:     25,
		Repeats:         3,
		ProjectPrefix:   "rl-val",
		PerTargetBudget: 10 * time.Minute,
	}
}

// ValidateTarget runs the full baseline + trigger protocol for one target.
// It never returns an error for "the verdict was wrong"; it records that in
// ZooResult.Notes. It only returns an error if Docker or rl-load misbehaves.
func ValidateTarget(ctx context.Context, dir string, opts ValidateOptions) (ZooResult, error) {
	name := filepath.Base(dir)
	tgt, err := loadZooTarget(dir)
	if err != nil {
		return ZooResult{Name: name, Notes: "parse target.yaml: " + err.Error()}, nil
	}
	truth, err := loadZooTruth(dir)
	if err != nil {
		return ZooResult{Name: name, Notes: "parse truth.yaml: " + err.Error()}, nil
	}
	res := ZooResult{
		Name:            name,
		Kind:            truth.Kind,
		ExpectedVerdict: truth.ExpectedVerdict,
	}

	project := fmt.Sprintf("%s-%s-%d", opts.ProjectPrefix, name, time.Now().Unix()%10000)
	composeFile := filepath.Join(dir, "compose.yaml")
	// Write a compose override that replaces the entry service's fixed host port
	// with a dynamic port ("0:<container>") to avoid collisions when the host's
	// 8080 is already taken (e.g. by another project).
	overrideFile, err := writePortOverride(dir, tgt.Entry, tgt.Port)
	if err != nil {
		res.Notes = "port override: " + err.Error()
		return res, nil
	}
	defer os.Remove(overrideFile)

	// Reap on exit, always.
	defer func() {
		reapCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		_ = run(reapCtx, "docker", "compose", "-f", composeFile, "-f", overrideFile, "--project-name", project, "down", "-v", "--remove-orphans")
	}()

	// Bring up fleet.
	upCtx, upCancel := context.WithTimeout(ctx, 6*time.Minute)
	defer upCancel()
	if err := runEnv(upCtx, nil, "docker", "compose", "-f", composeFile, "-f", overrideFile, "--project-name", project, "up", "-d", "--build", "--remove-orphans"); err != nil {
		res.Notes = "compose up failed: " + err.Error()
		return res, nil
	}

	// Discover host port for entry service.
	port, err := discoverPortOv(ctx, composeFile, overrideFile, project, tgt.Entry, tgt.Port)
	if err != nil {
		res.Notes = "discover entry port: " + err.Error()
		return res, nil
	}

	// Wait for TCP accept.
	if err := waitTCP(ctx, fmt.Sprintf("127.0.0.1:%d", port), 60*time.Second); err != nil {
		res.Notes = "entry not ready: " + err.Error()
		return res, nil
	}
	// Give the service a beat to warm up (e.g. python app import, GC starts).
	time.Sleep(3 * time.Second)

	// Baseline: run Repeats times at baseline RPS, expect STABLE.
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	for i := 0; i < opts.Repeats; i++ {
		seed := int64(1 + i)
		v, err := runLoad(ctx, opts.BinaryRLLoad, baseURL, float64(tgt.BaselineRPS), opts.BaselineSecs, tgt.SLOMs, tgt.MixRoutes, seed, false, tgt.ClientRetryMax, tgt.ClientTimeout, 1.0)
		if err != nil {
			res.Notes = fmt.Sprintf("baseline repeat %d: %v", i+1, err)
			return res, nil
		}
		res.BaselineVerdicts = append(res.BaselineVerdicts, string(v.Class))
		if v.Class == judge.Stable {
			res.BaselineStableCount++
		}
		if i == 0 {
			res.BaselineG0 = v.Metrics.G0
			res.BaselineP99MS = v.Metrics.P0MS
		}
	}
	res.BaselineStable3of3 = res.BaselineStableCount == opts.Repeats

	// Controls stop here.
	if truth.Kind == "control" {
		res.Notes = fmt.Sprintf("control: baseline stable=%d/%d", res.BaselineStableCount, opts.Repeats)
		return res, nil
	}

	// Apply trigger DURING the load run so the judge's baseline window sees
	// the untriggered service and the trigger+recovery windows see the
	// effect. Per repeat: a goroutine times the environment trigger
	// (capacity_loss/cache_flush/restart_wave) to coincide with the start
	// of the judge's trigger window. runLoad handles the load-rate ramp
	// (baseline -> trigger*load_mult -> baseline) internally via rl-load's
	// control endpoint.
	for i := 0; i < opts.Repeats; i++ {
		seed := int64(11 + i)
		loadMult := truth.Trigger.Load
		if loadMult < 1.0 {
			loadMult = 1.0
		}
		doneCh := make(chan struct{})
		warmup := 3
		baselineS := 10
		triggerS := opts.TriggerSecs
		go func(repeatIdx int) {
			select {
			case <-time.After(time.Duration(warmup+baselineS) * time.Second):
			case <-doneCh:
				return
			}
			if err := applyTrigger(ctx, composeFile, project, tgt, truth.Trigger, port); err != nil {
				fmt.Printf("[trigger-apply-err repeat=%d: %v]\n", repeatIdx+1, err)
			}
			select {
			case <-time.After(time.Duration(triggerS) * time.Second):
			case <-doneCh:
				return
			}
			if err := restoreTrigger(ctx, composeFile, project, tgt, truth.Trigger, port); err != nil {
				fmt.Printf("[trigger-restore-err repeat=%d: %v]\n", repeatIdx+1, err)
			}
		}(i)
		v, err := runLoad(ctx, opts.BinaryRLLoad, baseURL, float64(tgt.BaselineRPS), triggerS, tgt.SLOMs, tgt.MixRoutes, seed, true, tgt.ClientRetryMax, tgt.ClientTimeout, loadMult)
		close(doneCh)
		if err != nil {
			res.TriggerVerdicts = append(res.TriggerVerdicts, fmt.Sprintf("LOAD_ERR(%v)", err))
			continue
		}
		fmt.Printf("[verdict repeat=%d class=%s reason=%q G0=%.3f MinGTrig=%.3f GRec=%.3f CV=%.3f LagMax=%.3f]\n",
			i+1, v.Class, v.Reason, v.Metrics.G0, v.Metrics.MinGTrigger, v.Metrics.GRec, v.Metrics.BaselineCV, v.Metrics.GeneratorLagMax)
		res.TriggerVerdicts = append(res.TriggerVerdicts, string(v.Class))
		if matchesExpected(string(v.Class), truth.ExpectedVerdict) {
			res.TriggerVerdictCount++
		}
		// Ensure trigger is fully restored before the next repeat (idempotent).
		// Then restart the entry container so the next baseline measurement
		// starts from a clean slate - 20 s of throttled/paused traffic leaves
		// enough queued or half-closed connections that a naive sleep is not
		// sufficient to drive the next baseline's CV below judge threshold.
		_ = restoreTrigger(ctx, composeFile, project, tgt, truth.Trigger, port)
		if containers, cerr := listContainers(ctx, composeFile, project, tgt.Entry); cerr == nil {
			for _, c := range containers {
				_ = run(ctx, "docker", "restart", "-t", "2", c)
			}
			// Wait for HTTP to answer successfully again (not just TCP) to
			// avoid the next baseline starting while the service is still
			// binding its listener.
			if err := waitHealthy(ctx, fmt.Sprintf("http://127.0.0.1:%d", port), 60*time.Second); err != nil {
				fmt.Printf("[post-restart health err: %v]\n", err)
			}
			time.Sleep(5 * time.Second)
		} else {
			time.Sleep(10 * time.Second)
		}
	}
	res.Notes = fmt.Sprintf("baseline=%d/%d stable; trigger=%d/%d expected %s",
		res.BaselineStableCount, opts.Repeats,
		res.TriggerVerdictCount, opts.Repeats, truth.ExpectedVerdict)
	return res, nil
}

// matchesExpected returns true if observed verdict matches expected. METASTABLE
// family matches each other (same bug shape, finer-grained subclass). COLLAPSE_RECOVERED
// is distinct from METASTABLE though (one recovers, one doesn't).
func matchesExpected(got, want string) bool {
	if got == want {
		return true
	}
	if strings.HasPrefix(want, "METASTABLE") && strings.HasPrefix(got, "METASTABLE") {
		return true
	}
	return false
}

// --- trigger application ---

func applyTrigger(ctx context.Context, composeFile, project string, tgt ZooTarget, tr ZooTrigger, entryHostPort int) error {
	if tr.CapacityLossN > 0 {
		return applyCapacityLoss(ctx, composeFile, project, tgt, tr, entryHostPort)
	}
	if tr.CacheFlushAtS > 0 {
		return applyCacheFlush(ctx, composeFile, project)
	}
	if tr.RestartWaveK > 0 {
		return applyRestartWave(ctx, composeFile, project, tgt, tr.RestartWaveK)
	}
	return nil // load-only trigger: nothing to apply
}

func restoreTrigger(ctx context.Context, composeFile, project string, tgt ZooTarget, tr ZooTrigger, entryHostPort int) error {
	if tr.CapacityLossN > 0 {
		return restoreCapacityLoss(ctx, composeFile, project, tgt, tr, entryHostPort)
	}
	// Cache flush and restart wave do not need explicit restore; they recover on load.
	return nil
}

// applyCapacityLoss disables N replicas of the entry service.
//   - mode "hang":              docker update --cpus=0.1 (throttle) when only
//                               one container is available, else docker pause.
//                               Throttle is used for single-replica deployments
//                               so the trigger stops the service's processing
//                               without stopping its TCP accept; with pause,
//                               every in-flight request would time out and the
//                               rl-load scheduler lag threshold trips.
//   - mode "kill":              docker kill <container>
//   - mode "maintenance_mode_1": HTTP POST to /admin/maintenance?on=1 on each
//                               targeted container's internal port; the service
//                               keeps answering /healthz with 200 while the
//                               data path returns 503 (the sinkhole shape).
//
// The compose files in bench/targets/ usually publish only 1 replica per entry
// service; throttling/draining that single container is still "capacity loss"
// from the client's perspective because all traffic hits the same container.
func applyCapacityLoss(ctx context.Context, composeFile, project string, tgt ZooTarget, tr ZooTrigger, entryHostPort int) error {
	containers, err := listContainers(ctx, composeFile, project, tgt.Entry)
	if err != nil {
		return err
	}
	if len(containers) == 0 {
		return fmt.Errorf("no containers for service %s", tgt.Entry)
	}
	n := tr.CapacityLossN
	if n > len(containers) {
		n = len(containers)
	}
	for i := 0; i < n; i++ {
		c := containers[i]
		switch tr.CapacityLossMode {
		case "hang":
			// For single-replica deployments pause would block the TCP accept
			// loop and every in-flight request would time out, which tips
			// rl-load's scheduler lag over the judge's INCONCLUSIVE threshold.
			// Throttle CPU instead so the service keeps answering but very
			// slowly. The result for a lock-contended target is the same:
			// requests queue, lock holders can't drain, service collapses.
			if err := run(ctx, "docker", "update", "--cpus=0.05", c); err != nil {
				_ = run(ctx, "docker", "pause", c)
			}
		case "kill":
			_ = run(ctx, "docker", "kill", "-s", "SIGKILL", c)
		case "maintenance_mode_1":
			// For sinkhole: flip the service's in-memory maintenance flag via
			// the /admin/maintenance?on=1 endpoint. healthz keeps returning
			// 200 while the data path 503s; that is the sinkhole shape.
			url := fmt.Sprintf("http://127.0.0.1:%d/admin/maintenance?on=1", entryHostPort)
			client := &http.Client{Timeout: 2 * time.Second}
			resp, herr := client.Get(url)
			if herr == nil {
				resp.Body.Close()
			}
		default:
			_ = run(ctx, "docker", "pause", c)
		}
	}
	return nil
}

func restoreCapacityLoss(ctx context.Context, composeFile, project string, tgt ZooTarget, tr ZooTrigger, entryHostPort int) error {
	if tr.CapacityLossMode == "maintenance_mode_1" {
		url := fmt.Sprintf("http://127.0.0.1:%d/admin/maintenance?on=0", entryHostPort)
		client := &http.Client{Timeout: 2 * time.Second}
		resp, err := client.Get(url)
		if err == nil {
			resp.Body.Close()
		}
		return nil
	}
	containers, err := listContainers(ctx, composeFile, project, tgt.Entry)
	if err != nil {
		return err
	}
	for _, c := range containers {
		// Restore throttle (undo --cpus=0.05) and try to unpause.
		_ = run(ctx, "docker", "update", "--cpus=0", c)
		_ = run(ctx, "docker", "unpause", c)
	}
	return nil
}

// applyCacheFlush runs redis-cli FLUSHALL inside a `cache` sidecar (standard name
// in the stampede compose).
func applyCacheFlush(ctx context.Context, composeFile, project string) error {
	containers, err := listContainers(ctx, composeFile, project, "cache")
	if err != nil || len(containers) == 0 {
		return fmt.Errorf("cache container not found for flush")
	}
	return run(ctx, "docker", "exec", containers[0], "redis-cli", "FLUSHALL")
}

// applyRestartWave restarts K replicas of the entry service simultaneously.
func applyRestartWave(ctx context.Context, composeFile, project string, tgt ZooTarget, k int) error {
	containers, err := listContainers(ctx, composeFile, project, tgt.Entry)
	if err != nil {
		return err
	}
	if k > len(containers) {
		k = len(containers)
	}
	for i := 0; i < k; i++ {
		_ = run(ctx, "docker", "restart", "-t", "0", containers[i])
	}
	return nil
}

func listContainers(ctx context.Context, composeFile, project, service string) ([]string, error) {
	out, err := runOut(ctx, "docker", "compose", "-f", composeFile, "--project-name", project, "ps", "-q", service)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			ids = append(ids, line)
		}
	}
	return ids, nil
}

// --- rl-load driver ---

// runLoad executes one rl-load session against target.
//
// Timeline (totalS = warmup + baselineS + triggerS + recoveryS):
//   [0, warmup)              rate=baselineRPS, discarded by the judge
//   [warmup, warmup+baselineS)
//                            rate=baselineRPS, judge.G0 window
//   [warmup+baselineS, ...+triggerS)
//                            rate=baselineRPS*loadMult (if trigger=true else baselineRPS)
//   [..., totalS)            recovery; rate back to baselineRPS
//
// During the trigger window a parent goroutine drives the rate change over
// rl-load's control endpoint. When trigger=false the session is constant.
func runLoad(ctx context.Context, binary, target string, baselineRPS float64, triggerS int, sloMs int, mix []MixRoute, seed int64, trigger bool, retryMax int, timeoutMs int, loadMult float64) (judge.Verdict, error) {
	warmup := 3
	baselineS := 10
	recoveryS := 15
	totalS := warmup + baselineS + triggerS + recoveryS

	aggPath, err := os.CreateTemp("", "zooval-agg-*.jsonl")
	if err != nil {
		return judge.Verdict{}, err
	}
	aggPath.Close()
	defer os.Remove(aggPath.Name())

	retryMaxUse := 0
	if trigger && retryMax > 0 {
		retryMaxUse = retryMax
	}
	timeoutMsUse := timeoutMs
	if timeoutMsUse <= 0 {
		timeoutMsUse = 1000
	}
	controlPort, err := pickFreePort()
	if err != nil {
		return judge.Verdict{}, err
	}
	controlAddr := fmt.Sprintf("127.0.0.1:%d", controlPort)

	args := []string{
		"--target", target,
		"--rate", fmt.Sprintf("%.1f", baselineRPS),
		"--duration", fmt.Sprintf("%ds", totalS-warmup),
		"--warmup", fmt.Sprintf("%ds", warmup),
		"--slo-ms", strconv.Itoa(sloMs),
		"--retry-max", strconv.Itoa(retryMaxUse),
		"--timeout-ms", strconv.Itoa(timeoutMsUse),
		"--arrival-seed", strconv.FormatUint(uint64(seed), 10),
		"--template-seed", strconv.FormatUint(uint64(seed^0xdead), 10),
		"--agg-json", aggPath.Name(),
		"--control", controlAddr,
	}
	if m := mixAsFlag(mix); m != "" {
		args = append(args, "--mix", m)
	}
	loadCtx, cancel := context.WithTimeout(ctx, time.Duration(totalS+30)*time.Second)
	defer cancel()

	cmd := exec.CommandContext(loadCtx, binary, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return judge.Verdict{}, fmt.Errorf("rl-load start: %w", err)
	}
	phaseDone := make(chan struct{})
	if trigger && loadMult > 1.0 {
		go func() {
			// Wait for the control endpoint to come up.
			time.Sleep(500 * time.Millisecond)
			select {
			case <-time.After(time.Duration(warmup+baselineS)*time.Second - 500*time.Millisecond):
			case <-phaseDone:
				return
			}
			_ = setRLRate(controlAddr, baselineRPS*loadMult)
			select {
			case <-time.After(time.Duration(triggerS) * time.Second):
			case <-phaseDone:
				return
			}
			_ = setRLRate(controlAddr, baselineRPS)
		}()
	}
	if err := cmd.Wait(); err != nil {
		close(phaseDone)
		return judge.Verdict{}, fmt.Errorf("rl-load: %w", err)
	}
	close(phaseDone)

	ticks, err := readAgg(aggPath.Name())
	if err != nil {
		return judge.Verdict{}, err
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
			Goodput:        t.Goodput,
			P99MS:          t.P99MS,
			ScheduleLagPct: t.ScheduleLagPct,
		})
	}
	effectiveMult := 1.0
	if trigger && loadMult > 1.0 {
		effectiveMult = loadMult
	}
	p := judge.Protocol{
		WarmupEnd:      float64(warmup),
		BaselineEnd:    phaseBaseline,
		VulnerableEnd:  phaseBaseline,
		TriggerEnd:     phaseTrigger,
		RecoveryEnd:    phaseRecovery,
		LoadMultiplier: effectiveMult,
	}
	th := judge.DefaultThresholds()
	// The validator runs the trigger INSIDE the generator's window, so the
	// generator's measured schedule lag during the trigger phase legitimately
	// spikes (many concurrent timed-out requests), and baseline CV can drift
	// after the previous repeat's throttle recovery. The spec's INCONCLUSIVE
	// gate is tuned for pure baseline-only runs. For zoo validation we relax
	// both knobs so the judge still classifies the run; the actual verdict
	// (STABLE vs METASTABLE) still comes from the trigger-window behaviour.
	th.GeneratorLagMax = 0.5
	th.BaselineCVMax = 0.25
	return judge.Classify(ts, p, th), nil
}

// setRLRate POSTs {"rate": r} to the rl-load control endpoint.
func setRLRate(controlAddr string, r float64) error {
	url := fmt.Sprintf("http://%s/_rl/rate", controlAddr)
	body := fmt.Sprintf(`{"rate": %.3f}`, r)
	req, err := http.NewRequest("POST", url, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// pickFreePort returns a loopback TCP port that was free when picked. There
// is a race (someone could grab it before rl-load binds), but it is good
// enough for an orchestrated local-only harness.
func pickFreePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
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
	if len(routes) == 0 {
		return ""
	}
	parts := make([]string, 0, len(routes))
	for _, r := range routes {
		parts = append(parts, fmt.Sprintf("%s:%s:%.3f", r.Method, r.Path, r.Weight))
	}
	return strings.Join(parts, ",")
}

// --- YAML loaders (manual, to keep the harness lib-free) ---

func loadZooTarget(dir string) (ZooTarget, error) {
	b, err := os.ReadFile(filepath.Join(dir, "target.yaml"))
	if err != nil {
		return ZooTarget{}, err
	}
	// We need nested parse: traffic.baseline_rps, traffic.slo_ms, traffic.mix[].
	t := ZooTarget{Name: filepath.Base(dir)}
	lines := strings.Split(string(b), "\n")
	inTraffic := false
	inMix := false
	for _, raw := range lines {
		line := strings.TrimRight(raw, " \r\t")
		if line == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		trim := strings.TrimSpace(line)
		if indent == 0 {
			inTraffic = false
			inMix = false
			k, v := split2(trim, ":")
			v = strings.Trim(v, `"'`)
			switch k {
			case "name":
				t.Name = v
			case "entry":
				t.Entry = v
			case "port":
				t.Port = atoiSafe(v)
			case "replicas":
				t.Replicas = atoiSafe(v)
			case "traffic":
				inTraffic = true
			}
			continue
		}
		if inTraffic {
			if indent == 2 {
				inMix = false
				k, v := split2(trim, ":")
				v = strings.Trim(v, `"'`)
				switch k {
				case "baseline_rps":
					t.BaselineRPS = atoiSafe(v)
				case "slo_ms":
					t.SLOMs = atoiSafe(v)
				case "mix":
					inMix = true
				case "client_retry":
					m := parseInlineMap(v)
					t.ClientRetryMax = atoiSafe(m["max"])
					t.ClientTimeout = atoiSafe(m["timeout_ms"])
				}
			} else if inMix && strings.HasPrefix(trim, "- ") {
				// mix item: "- {method: GET, path: '/', weight: 1.0}"
				r := parseInlineMap(strings.TrimPrefix(trim, "- "))
				w, _ := strconv.ParseFloat(r["weight"], 64)
				t.MixRoutes = append(t.MixRoutes, MixRoute{
					Method: r["method"],
					Path:   r["path"],
					Weight: w,
				})
			}
		}
	}
	if t.SLOMs <= 0 {
		t.SLOMs = 500
	}
	if t.BaselineRPS <= 0 {
		return t, fmt.Errorf("target.yaml missing traffic.baseline_rps")
	}
	if t.Entry == "" {
		return t, fmt.Errorf("target.yaml missing entry")
	}
	if t.Port <= 0 {
		return t, fmt.Errorf("target.yaml missing port")
	}
	return t, nil
}

func loadZooTruth(dir string) (ZooTruth, error) {
	b, err := os.ReadFile(filepath.Join(dir, "truth.yaml"))
	if err != nil {
		return ZooTruth{}, err
	}
	tr := ZooTruth{}
	lines := strings.Split(string(b), "\n")
	inKnown := false
	inKnownTrigger := false
	for _, raw := range lines {
		line := strings.TrimRight(raw, " \r\t")
		if line == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		trim := strings.TrimSpace(line)
		if indent == 0 {
			inKnown = false
			inKnownTrigger = false
			k, v := split2(trim, ":")
			v = strings.Trim(v, `"'`)
			switch k {
			case "name":
				tr.Name = v
			case "kind":
				tr.Kind = v
			case "bug_class":
				tr.BugClass = v
			case "expected_verdict":
				tr.ExpectedVerdict = v
			case "known_trigger":
				inKnown = true
			}
			continue
		}
		if inKnown {
			if indent == 2 {
				k, v := split2(trim, ":")
				v = strings.Trim(v, `"'`)
				if k == "trigger" {
					inKnownTrigger = true
				} else {
					inKnownTrigger = false
				}
				_ = v
			}
			if inKnownTrigger && indent == 4 {
				k, v := split2(trim, ":")
				v = strings.Trim(v, `"'`)
				switch k {
				case "load":
					f, _ := strconv.ParseFloat(v, 64)
					tr.Trigger.Load = f
				case "duration_s":
					tr.Trigger.DurationS = atoiSafe(v)
				case "capacity_loss":
					m := parseInlineMap(v)
					tr.Trigger.CapacityLossN = atoiSafe(m["n"])
					tr.Trigger.CapacityLossMode = m["mode"]
				case "cache_flush":
					m := parseInlineMap(v)
					tr.Trigger.CacheFlushAtS = atoiSafe(m["at_s"])
				case "restart_wave":
					m := parseInlineMap(v)
					tr.Trigger.RestartWaveK = atoiSafe(m["k"])
				}
			}
		}
	}
	return tr, nil
}

func split2(s, sep string) (string, string) {
	i := strings.Index(s, sep)
	if i < 0 {
		return s, ""
	}
	return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+1:])
}

func atoiSafe(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}

// parseInlineMap parses "{key: v, key2: v2}" (YAML flow style).
func parseInlineMap(s string) map[string]string {
	out := map[string]string{}
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "{")
	s = strings.TrimSuffix(s, "}")
	for _, part := range splitRespectBraces(s) {
		k, v := split2(part, ":")
		v = strings.Trim(v, `"'`)
		if k != "" {
			out[k] = v
		}
	}
	return out
}

func splitRespectBraces(s string) []string {
	var out []string
	depth := 0
	start := 0
	for i, c := range s {
		switch c {
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	out = append(out, strings.TrimSpace(s[start:]))
	return out
}

// --- docker helpers ---

func run(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func runEnv(ctx context.Context, env []string, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	return cmd.Run()
}

func runOut(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.Output()
	return string(out), err
}

func discoverPort(ctx context.Context, composeFile, project, service string, containerPort int) (int, error) {
	return discoverPortOv(ctx, composeFile, "", project, service, containerPort)
}

func discoverPortOv(ctx context.Context, composeFile, overrideFile, project, service string, containerPort int) (int, error) {
	args := []string{"compose", "-f", composeFile}
	if overrideFile != "" {
		args = append(args, "-f", overrideFile)
	}
	args = append(args, "--project-name", project, "port", service, strconv.Itoa(containerPort))
	out, err := runOut(ctx, "docker", args...)
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		idx := strings.LastIndex(line, ":")
		if idx < 0 {
			continue
		}
		p, err := strconv.Atoi(line[idx+1:])
		if err == nil && p > 0 {
			return p, nil
		}
	}
	return 0, fmt.Errorf("could not parse port from %q", out)
}

// writePortOverride creates a short-lived compose override file next to the
// target's compose.yaml that re-publishes the entry service's container port
// on a random host port. Uses the Docker Compose 2.24+ "!override" tag to
// replace the base file's fixed "8080:8080" mapping entirely; without that
// tag compose would merge and the fixed host port would still collide with
// anything else running on 8080.
//
// The file is written in the same directory so the relative build context of
// the base compose file still resolves.
func writePortOverride(dir, service string, containerPort int) (string, error) {
	path := filepath.Join(dir, ".zoo_override.yaml")
	content := fmt.Sprintf("services:\n  %s:\n    ports: !override\n      - \"0:%d\"\n", service, containerPort)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// waitHealthy polls baseURL/healthz until it returns 2xx within timeout.
func waitHealthy(ctx context.Context, baseURL string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	client := &http.Client{Timeout: 1 * time.Second}
	for time.Now().Before(deadline) {
		resp, err := client.Get(baseURL + "/healthz")
		if err == nil {
			ok := resp.StatusCode >= 200 && resp.StatusCode < 400
			resp.Body.Close()
			if ok {
				return nil
			}
		}
		// Also try / for services without /healthz.
		resp, err = client.Get(baseURL + "/")
		if err == nil {
			ok := resp.StatusCode >= 200 && resp.StatusCode < 500
			resp.Body.Close()
			if ok {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return fmt.Errorf("service at %s not healthy within %s", baseURL, timeout)
}

func waitTCP(ctx context.Context, addr string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		d := net.Dialer{Timeout: 500 * time.Millisecond}
		conn, err := d.DialContext(ctx, "tcp", addr)
		if err == nil {
			conn.Close()
			// Ask /healthz once to ensure the service answers HTTP, not just TCP.
			client := &http.Client{Timeout: 2 * time.Second}
			resp, herr := client.Get("http://" + addr + "/healthz")
			if herr == nil {
				resp.Body.Close()
				return nil
			}
			// Fall through: TCP opens but healthz not implemented yet; try /
			resp, herr = client.Get("http://" + addr + "/")
			if herr == nil {
				resp.Body.Close()
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return fmt.Errorf("tcp %s not reachable within %s", addr, timeout)
}

// ValidateAll runs ValidateTarget against every target in the given directory,
// sorted by name. It writes a results JSON compatible with the task spec.
func ValidateAll(ctx context.Context, dirs []string, opts ValidateOptions) []ZooResult {
	sort.Strings(dirs)
	results := make([]ZooResult, 0, len(dirs))
	for _, d := range dirs {
		name := filepath.Base(d)
		fmt.Printf("\n=== ZOO VALIDATE: %s ===\n", name)
		childCtx, cancel := context.WithTimeout(ctx, opts.PerTargetBudget)
		res, err := ValidateTarget(childCtx, d, opts)
		cancel()
		if err != nil {
			res.Notes = fmt.Sprintf("fatal: %v", err)
		}
		fmt.Printf("=== %s: baseline=%d/%d stable  trigger=%d/%d expected=%s  notes=%s\n",
			name, res.BaselineStableCount, opts.Repeats,
			res.TriggerVerdictCount, opts.Repeats, res.ExpectedVerdict, res.Notes)
		results = append(results, res)
	}
	return results
}
