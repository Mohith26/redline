// check.go implements `redline check` (spec Section 18.1).
//
// It reads .redline/scenarios.yaml, reruns each confirmed repro once with the
// fast profile, and runs the edge probe at the recorded redline tuple. It
// fails if:
//   - the scenarios file is missing, unparsable, or empty (fail closed);
//   - a repro's verdict is worse than the recorded verdict, or INCONCLUSIVE
//     (an inconclusive rerun cannot show that nothing regressed);
//   - the edge probe, run with the probed lever 15% below the recorded
//     redline, collapses (the edge moved down by more than 15%);
//   - a scenario has no edge probe recorded, or probes an unsupported lever.
//
// Judge thresholds come from configs/judge.yaml when one is found (walking
// up from the scenarios file and the working directory), else from
// judge.DefaultThresholds. Both the thresholds and their source are printed.
// The output is a markdown summary suitable for a PR comment; Redline never
// posts it.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Mohith26/redline/internal/judge"
	"github.com/Mohith26/redline/internal/sandbox"
	"github.com/Mohith26/redline/internal/types"
)

// edgeProbeMargin is the Section 18.1 tolerance: the edge may not move down
// by more than this fraction of the recorded redline.
const edgeProbeMargin = 0.15

type scenarioEntry struct {
	Name          string  `json:"name"`
	ScenarioPath  string  `json:"scenario_path,omitempty"`
	Target        string  `json:"target"`     // base URL of an already-running service (optional)
	TargetDir     string  `json:"target_dir"` // compose project to build and run (preferred)
	Entry         string  `json:"entry,omitempty"`
	ExpectVerdict string  `json:"expect_verdict"` // recorded repro verdict
	Load          float64 `json:"load"`
	BaselineRPS   float64 `json:"baseline_rps"`
	TriggerDurS   int     `json:"trigger_s"`
	Port          int     `json:"port"`
	SLOMS         int     `json:"slo_ms"`
	EdgeLever     string  `json:"edge_lever"`   // probed lever (only "load" is supported)
	EdgeRedline   float64 `json:"edge_redline"` // recorded redline value on that lever
	// Written by redline run --export-scenarios for engine-backed checks
	// (checkengine.go): the confirming hypothesis with every lever it sets,
	// the entry fleet size, and all traced lever edges.
	Hypothesis *types.Hypothesis `json:"hypothesis,omitempty"`
	Replicas   int               `json:"replicas,omitempty"`
	Edges      []scenarioEdge    `json:"edges,omitempty"`
}

type scenariosFile struct {
	Scenarios []scenarioEntry `json:"scenarios"`
}

// checkExperiment runs one fast-profile experiment for scenario e at load
// multiplier loadMult and returns the judge verdict. Tests swap it out.
type checkExperiment func(ctx context.Context, e scenarioEntry, loadMult float64, th judge.Thresholds) (judge.Verdict, error)

// checkRow is one line of the markdown summary.
type checkRow struct {
	Scenario string
	Kind     string // repro | edge
	Setting  string
	Recorded string
	Now      string
	OK       bool
	Note     string
}

func cmdCheck(args []string) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	scenariosPath := fs.String("scenarios", ".redline/scenarios.yaml", "path to scenarios file")
	judgeCfg := fs.String("judge-config", "", "path to configs/judge.yaml (default: search upward)")
	update := fs.Bool("update", false, "after an intentional change (a fix), record each repro's current verdict as the new expected verdict in the scenarios file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	sess := &composeSessions{}
	defer sess.closeAll()
	eng := &engineSessions{}
	defer eng.closeAll()
	checkUpdate = *update
	return runCheckWith(ctx, *scenariosPath, *judgeCfg, os.Stdout, sess.experiment, eng.trial)
}

// checkUpdate makes runCheckWith re-record expected repro verdicts.
var checkUpdate bool

// runCheck is the testable core of `redline check` for load-only scenarios.
func runCheck(ctx context.Context, scenariosPath, judgeCfg string, out io.Writer, exp checkExperiment) error {
	return runCheckWith(ctx, scenariosPath, judgeCfg, out, exp, nil)
}

// runCheckWith runs every scenario: those carrying a hypothesis through the
// trial engine (eng), the rest through the load-only experiment (exp).
func runCheckWith(ctx context.Context, scenariosPath, judgeCfg string, out io.Writer, exp checkExperiment, eng engineTrialFn) error {
	sf, err := loadScenarios(scenariosPath)
	if err != nil {
		fmt.Fprintf(out, "## redline check: FAIL\n\n%v\n", err)
		return err
	}
	th, thSrc, err := loadCheckThresholds(judgeCfg, filepath.Dir(scenariosPath))
	if err != nil {
		fmt.Fprintf(out, "## redline check: FAIL\n\njudge config: %v\n", err)
		return err
	}

	var rows []checkRow
	for _, e := range sf.Scenarios {
		if e.Hypothesis != nil && eng != nil {
			rows = append(rows, checkScenarioEngine(ctx, e, th, eng)...)
			continue
		}
		rows = append(rows, checkScenario(ctx, e, th, exp)...)
	}
	if checkUpdate {
		changed := 0
		for i := range sf.Scenarios {
			for _, r := range rows {
				if r.Scenario == sf.Scenarios[i].Name && r.Kind == "repro" && checkRank(r.Now) >= 0 && r.Now != sf.Scenarios[i].ExpectVerdict {
					fmt.Fprintf(out, "update: %s expected verdict %s -> %s\n", r.Scenario, sf.Scenarios[i].ExpectVerdict, r.Now)
					sf.Scenarios[i].ExpectVerdict = r.Now
					changed++
				}
			}
		}
		if changed > 0 {
			if err := writeJSON(scenariosPath, sf); err != nil {
				return err
			}
		}
		// Re-score the repro rows against the new expectations.
		for i, r := range rows {
			if r.Kind == "repro" && checkRank(r.Now) >= 0 {
				rows[i].Recorded, rows[i].OK, rows[i].Note = r.Now, true, "recorded by --update"
			}
		}
	}
	failed := 0
	for _, r := range rows {
		if !r.OK {
			failed++
		}
	}
	writeCheckSummary(out, rows, th, thSrc, failed)
	if failed > 0 {
		return fmt.Errorf("redline check: %d of %d check(s) failed", failed, len(rows))
	}
	return nil
}

// loadScenarios reads and validates the scenarios file; missing, unparsable,
// or empty files are errors.
func loadScenarios(path string) (scenariosFile, error) {
	var sf scenariosFile
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return sf, fmt.Errorf("no scenarios file at %s; run `redline run --export-scenarios` first", path)
		}
		return sf, err
	}
	if json.Valid(b) {
		if err := json.Unmarshal(b, &sf); err != nil {
			return sf, fmt.Errorf("parse %s: %w", path, err)
		}
	} else {
		sf, err = parseYAMLScenarios(string(b))
		if err != nil {
			return sf, fmt.Errorf("parse %s: %w", path, err)
		}
	}
	if len(sf.Scenarios) == 0 {
		return sf, fmt.Errorf("scenarios file %s has no scenarios", path)
	}
	base := filepath.Dir(path)
	for i := range sf.Scenarios {
		e := &sf.Scenarios[i]
		if e.Name == "" {
			e.Name = fmt.Sprintf("scenario_%d", i+1)
		}
		// target_dir is relative to the repo root, which is the parent of
		// .redline/ when the file lives there; fall back to the cwd.
		if e.TargetDir != "" && !filepath.IsAbs(e.TargetDir) {
			root := base
			if filepath.Base(base) == ".redline" {
				root = filepath.Dir(base)
			}
			if _, err := os.Stat(filepath.Join(root, e.TargetDir)); err == nil {
				e.TargetDir = filepath.Join(root, e.TargetDir)
			}
		}
	}
	return sf, nil
}

// verdictSeverity orders verdict classes from best to worst. INCONCLUSIVE
// and unknown classes return -1.
func verdictSeverity(c string) int {
	switch judge.Class(c) {
	case judge.Stable:
		return 0
	case judge.DegradedRecovered:
		return 1
	case judge.CollapseRecovered:
		return 2
	case judge.MetastableLoadRecover:
		return 3
	case judge.Metastable:
		return 4
	case judge.MetastableStuck:
		return 5
	case judge.CrashLoop:
		return 6
	}
	return -1
}

// isCollapse reports whether a verdict counts as the edge probe collapsing.
// checkRank orders verdicts for the "worsened" test. The three METASTABLE
// subclasses share one rank: on an unchanged target the same trigger lands
// in any of them from run to run (whether recovery finishes inside the
// window), so moving between them is noise, not a regression.
func checkRank(c string) int {
	switch judge.Class(c) {
	case judge.Stable:
		return 0
	case judge.DegradedRecovered:
		return 1
	case judge.CollapseRecovered:
		return 2
	case judge.MetastableLoadRecover, judge.Metastable, judge.MetastableStuck:
		return 3
	case judge.CrashLoop:
		return 4
	}
	return -1
}

func isCollapse(c judge.Class) bool {
	return verdictSeverity(string(c)) >= verdictSeverity(string(judge.CollapseRecovered))
}

// checkScenario runs the repro and the edge probe for one scenario.
func checkScenario(ctx context.Context, e scenarioEntry, th judge.Thresholds, exp checkExperiment) []checkRow {
	var rows []checkRow
	load := e.Load
	if load <= 0 {
		load = 1
	}

	// 1. Repro, once, fast profile.
	rep := checkRow{Scenario: e.Name, Kind: "repro", Setting: fmt.Sprintf("load=%.2fx", load), Recorded: e.ExpectVerdict}
	recSev := checkRank(e.ExpectVerdict)
	switch {
	case recSev < 0:
		rep.Note = fmt.Sprintf("recorded verdict %q is not a valid verdict class", e.ExpectVerdict)
	default:
		v, err := exp(ctx, e, load, th)
		if err != nil {
			rep.Now, rep.Note = "error", err.Error()
			break
		}
		rep.Now = string(v.Class)
		nowSev := checkRank(string(v.Class))
		switch {
		case nowSev < 0:
			rep.Note = "rerun INCONCLUSIVE (" + v.Reason + "); cannot show the verdict did not worsen"
		case nowSev > recSev:
			rep.Note = "verdict worsened"
		default:
			rep.OK = true
		}
	}
	rows = append(rows, rep)

	// 2. Edge probe at the recorded redline tuple, probed lever 15% below.
	edge := checkRow{Scenario: e.Name, Kind: "edge"}
	switch {
	case e.EdgeLever == "" || e.EdgeRedline <= 0:
		edge.Note = "no edge probe recorded (edge_lever, edge_redline)"
	case e.EdgeLever != "load":
		edge.Note = fmt.Sprintf("probed lever %q is not supported by redline check (supported: load)", e.EdgeLever)
	default:
		probe := e.EdgeRedline * (1 - edgeProbeMargin)
		edge.Setting = fmt.Sprintf("load=%.3fx (redline %.3fx - 15%%)", probe, e.EdgeRedline)
		edge.Recorded = fmt.Sprintf("collapse at load>=%.3fx", e.EdgeRedline)
		v, err := exp(ctx, e, probe, th)
		if err != nil {
			edge.Now, edge.Note = "error", err.Error()
			break
		}
		edge.Now = string(v.Class)
		switch {
		case v.Class == judge.Inconclusive:
			edge.Note = "edge probe INCONCLUSIVE (" + v.Reason + ")"
		case isCollapse(v.Class):
			edge.Note = "collapses more than 15% below the recorded redline"
		default:
			edge.OK = true
		}
	}
	rows = append(rows, edge)
	return rows
}

func writeCheckSummary(w io.Writer, rows []checkRow, th judge.Thresholds, src string, failed int) {
	status := "PASS"
	if failed > 0 {
		status = "FAIL"
	}
	fmt.Fprintf(w, "## redline check: %s\n\n", status)
	fmt.Fprintf(w, "%d check(s), %d failed.\n\n", len(rows), failed)
	fmt.Fprintln(w, "| scenario | check | setting | recorded | now | result |")
	fmt.Fprintln(w, "|---|---|---|---|---|---|")
	for _, r := range rows {
		res := "ok"
		if !r.OK {
			res = "FAIL"
			if r.Note != "" {
				res += ": " + r.Note
			}
		}
		fmt.Fprintf(w, "| %s | %s | %s | %s | %s | %s |\n", r.Scenario, r.Kind, dashIfEmpty(r.Setting), dashIfEmpty(r.Recorded), dashIfEmpty(r.Now), res)
	}
	fmt.Fprintf(w, "\nJudge thresholds (%s): stable_frac=%g collapse_frac=%g collapse_win_s=%g recovery_frac=%g baseline_cv_max=%g generator_lag_max=%g hysteresis_frac=%g\n",
		src, th.StableFrac, th.CollapseFrac, th.CollapseWinS, th.RecoveryFrac, th.BaselineCVMax, th.GeneratorLagMax, th.HysteresisFrac)
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// loadCheckThresholds finds configs/judge.yaml (explicit path, else upward
// from dir, else upward from the cwd) and loads it with judge.LoadThresholds,
// the same loader `redline run` uses, so check and run classify with one
// source of truth. With no file it returns judge.DefaultThresholds.
func loadCheckThresholds(explicit, dir string) (judge.Thresholds, string, error) {
	path := explicit
	if path == "" {
		path = judge.FindConfig(dir)
	}
	if path == "" {
		if wd, err := os.Getwd(); err == nil {
			path = judge.FindConfig(wd)
		}
	}
	if path == "" {
		return judge.DefaultThresholds(), "internal/judge defaults", nil
	}
	th, err := judge.LoadThresholds(path)
	if err != nil {
		return th, path, err
	}
	return th, path, nil
}

// composeSessions brings each target_dir up once (shared by its repro and
// edge probe) and tears everything down at the end.
type composeSessions struct {
	up    map[string]string // target_dir -> base URL
	downs []func()
}

func (cs *composeSessions) closeAll() {
	for i := len(cs.downs) - 1; i >= 0; i-- {
		cs.downs[i]()
	}
}

// experiment is the real checkExperiment. Fast-profile phases (warmup 2 s,
// baseline 6 s, trigger 8 s, recovery 8 s). The load lever is treated as an
// L1 surge (a trigger lever, Section 7.3): rl-load offers baseline_rps
// through warmup and baseline, is switched to loadMult x baseline_rps for the
// trigger window through its control endpoint, and back to baseline_rps for
// recovery. The surge must be separated from the baseline window: with a
// constant rate the baseline itself is overloaded and a load collapse shows
// up as a low G0 instead of a drop. Classification uses thresholds th.
func (cs *composeSessions) experiment(ctx context.Context, e scenarioEntry, loadMult float64, th judge.Thresholds) (judge.Verdict, error) {
	base, err := cs.baseURL(ctx, e)
	if err != nil {
		return judge.Verdict{}, err
	}
	if e.BaselineRPS <= 0 {
		return judge.Verdict{}, errors.New("scenario has no baseline_rps")
	}
	v, _, err := runLoadExperiment(ctx, loadExperiment{
		Base: base, BaselineRPS: e.BaselineRPS, LoadMult: loadMult, SLOMS: e.SLOMS,
		Phases: checkPhases,
	}, th)
	return v, err
}

// loadPhases are the seconds of each experiment window.
type loadPhases struct{ Warmup, Baseline, Trigger, Recovery int }

func (p loadPhases) total() int { return p.Warmup + p.Baseline + p.Trigger + p.Recovery }

// checkPhases is the fast profile used by `redline check`.
var checkPhases = loadPhases{Warmup: 2, Baseline: 6, Trigger: 8, Recovery: 8}

// loadExperiment is one rl-load run with an L1 surge in the trigger window.
type loadExperiment struct {
	Base        string
	BaselineRPS float64
	LoadMult    float64
	SLOMS       int
	Phases      loadPhases
	// ExtraArgs are appended to the rl-load command line (URL mode passes
	// --url-mode, --ownership-token, --max-rps, --i-own-this).
	ExtraArgs []string
}

// runLoadExperiment drives rl-load against x.Base and classifies the result.
// It returns the verdict and the measured per-second rows.
func runLoadExperiment(ctx context.Context, x loadExperiment, th judge.Thresholds) (judge.Verdict, []aggTick, error) {
	rlLoad := findRLLoad()
	if rlLoad == "" {
		return judge.Verdict{}, nil, errors.New("rl-load binary not found; build it with: go build -o bin/rl-load ./cmd/rl-load")
	}
	ph := x.Phases
	warmup, baselineS, triggerS, recoveryS := ph.Warmup, ph.Baseline, ph.Trigger, ph.Recovery
	totalS := ph.total()
	rate := x.BaselineRPS
	slo := x.SLOMS
	if slo <= 0 {
		slo = 500
	}
	aggPath := filepath.Join(os.TempDir(), fmt.Sprintf("rl-check-%d.jsonl", time.Now().UnixNano()))
	defer os.Remove(aggPath)
	ctlAddr, err := freeLocalAddr()
	if err != nil {
		return judge.Verdict{}, nil, err
	}
	args := []string{
		"--target", x.Base,
		"--control", ctlAddr,
		"--rate", fmt.Sprintf("%.1f", rate),
		"--duration", fmt.Sprintf("%ds", totalS-warmup),
		"--warmup", fmt.Sprintf("%ds", warmup),
		"--slo-ms", strconv.Itoa(slo),
		"--retry-max", "0",
		"--arrival-seed", "42",
		"--template-seed", "43",
		"--agg-json", aggPath,
	}
	args = append(args, x.ExtraArgs...)
	rlCtx, cancel := context.WithTimeout(ctx, time.Duration(totalS+30)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(rlCtx, rlLoad, args...)
	cmd.Stdout = io.Discard
	var stderr strings.Builder
	cmd.Stderr = io.MultiWriter(os.Stderr, &stderr)
	if err := cmd.Start(); err != nil {
		return judge.Verdict{}, nil, fmt.Errorf("rl-load: %w", err)
	}
	t0 := time.Now()
	stepErr := stepRate(rlCtx, ctlAddr, t0.Add(time.Duration(warmup+baselineS)*time.Second), rate*x.LoadMult)
	if stepErr == nil {
		stepErr = stepRate(rlCtx, ctlAddr, t0.Add(time.Duration(warmup+baselineS+triggerS)*time.Second), rate)
	}
	if err := cmd.Wait(); err != nil {
		return judge.Verdict{}, nil, fmt.Errorf("rl-load: %w: %s", err, tail(stderr.String(), 600))
	}
	if stepErr != nil {
		return judge.Verdict{}, nil, fmt.Errorf("rl-load rate step: %w", stepErr)
	}
	ticks, err := readAggJSON(aggPath)
	if err != nil {
		return judge.Verdict{}, nil, fmt.Errorf("agg: %w", err)
	}
	ts := &judge.Timeseries{}
	for i, t := range ticks {
		ts.Ticks = append(ts.Ticks, judge.Tick{
			T: float64(i), OfferedRPS: t.OfferedRPS, CompletedRPS: t.CompletedRPS,
			Goodput: t.Goodput2xxInSLO, P99MS: t.P99MS, ScheduleLagPct: t.ScheduleLagPct,
		})
	}
	pb := float64(warmup + baselineS)
	p := judge.Protocol{
		WarmupEnd: float64(warmup), BaselineEnd: pb, VulnerableEnd: pb,
		TriggerEnd: pb + float64(triggerS), RecoveryEnd: pb + float64(triggerS+recoveryS),
		LoadMultiplier: x.LoadMult,
	}
	return judge.Classify(ts, p, th), ticks, nil
}

// composeServiceNames lists the top-level service names in a compose file
// (two-space indented keys under "services:").
func composeServiceNames(path string) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	in := false
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if !strings.HasPrefix(line, " ") {
			in = strings.HasPrefix(line, "services:")
			continue
		}
		if in && strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") {
			if k, _, ok := strings.Cut(strings.TrimSpace(line), ":"); ok {
				out = append(out, k)
			}
		}
	}
	return out
}

// targetAllowsEgress reports the target.yaml opt-in for outbound internet:
// a line "egress: true" (top level or under network:).
func targetAllowsEgress(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if ok && strings.TrimSpace(k) == "egress" {
			v = strings.TrimSpace(v)
			if i := strings.Index(v, "#"); i >= 0 {
				v = strings.TrimSpace(v[:i])
			}
			return v == "true"
		}
	}
	return false
}

// findRepoRoot walks up from dir to the directory holding cmd/rl-lb/Dockerfile.
func findRepoRoot(dir string) string {
	d, _ := filepath.Abs(dir)
	for {
		if _, err := os.Stat(filepath.Join(d, "cmd", "rl-lb", "Dockerfile")); err == nil {
			return d
		}
		p := filepath.Dir(d)
		if p == d {
			return ""
		}
		d = p
	}
}

// freeLocalAddr returns a free 127.0.0.1 TCP address for rl-load's control endpoint.
func freeLocalAddr() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer ln.Close()
	return ln.Addr().String(), nil
}

// stepRate waits until at, then sets rl-load's rate via its control endpoint,
// retrying briefly while the endpoint comes up.
func stepRate(ctx context.Context, addr string, at time.Time, rate float64) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Until(at)):
	}
	body := fmt.Sprintf(`{"rate": %.3f}`, rate)
	var last error
	for i := 0; i < 20; i++ {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/_rl/rate", strings.NewReader(body))
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			err = fmt.Errorf("status %d", resp.StatusCode)
		}
		last = err
		time.Sleep(50 * time.Millisecond)
	}
	return last
}

// baseURL returns the entry URL for e, bringing up its compose project on
// first use. Scenarios with only a Target URL use it directly.
func (cs *composeSessions) baseURL(ctx context.Context, e scenarioEntry) (string, error) {
	if e.TargetDir == "" {
		if strings.HasPrefix(e.Target, "http://") || strings.HasPrefix(e.Target, "https://") {
			return e.Target, nil
		}
		return "", errors.New("scenario needs target_dir (compose project) or target (base URL)")
	}
	if cs.up == nil {
		cs.up = map[string]string{}
	}
	if u, ok := cs.up[e.TargetDir]; ok {
		return u, nil
	}
	targetDir, err := filepath.Abs(e.TargetDir)
	if err != nil {
		return "", err
	}
	composeFile := filepath.Join(targetDir, "compose.yaml")
	if _, err := os.Stat(composeFile); err != nil {
		return "", fmt.Errorf("compose.yaml missing in %s", targetDir)
	}
	entry, port := e.Entry, e.Port
	var services []string
	allowEgress := false
	if ty, err := readTargetYAML(filepath.Join(targetDir, "target.yaml")); err == nil {
		if entry == "" {
			entry = ty.Entry
		}
		if port == 0 {
			port = ty.Port
		}
		services = append(services, ty.Dependencies...)
		allowEgress = ty.AllowEgress
	}
	if entry == "" {
		entry = "edge"
	}
	if port == 0 {
		port = 8080
	}
	services = append(services, composeServiceNames(composeFile)...)
	id := fmt.Sprintf("check-%d", time.Now().UnixNano())
	project := "rl-" + id
	// Section 7.1: internal project network, no target ports, rl-lb ingress
	// on 127.0.0.1 is the only way in.
	override := filepath.Join(os.TempDir(), project+".override.yaml")
	writeOv := func(salt int) error {
		used, err := sandbox.UsedSubnets(ctx)
		if err != nil {
			return err
		}
		subnets, err := sandbox.AllocSubnets(fmt.Sprintf("%s#%d", id, salt), []string{"default", sandbox.ComposeIngressService}, used)
		if err != nil {
			return err
		}
		ov, err := sandbox.ComposeOverride(sandbox.ComposeSpec{
			InvestigationID: id, Entry: entry, Port: port, Services: services,
			AllowEgress: allowEgress, IngressBuildContext: findRepoRoot(targetDir), Subnets: subnets,
		})
		if err != nil {
			return err
		}
		return os.WriteFile(override, []byte(ov), 0o644)
	}
	if err := writeOv(0); err != nil {
		return "", err
	}
	composeArgs := func(sub ...string) []string {
		return append([]string{"compose", "-f", composeFile, "-f", override, "--project-name", project}, sub...)
	}
	cs.downs = append(cs.downs, func() {
		tctx, tc := context.WithTimeout(context.Background(), 90*time.Second)
		defer tc()
		_ = exec.CommandContext(tctx, "docker", composeArgs("down", "-v", "--remove-orphans")...).Run()
		_, _ = sandbox.Reap(tctx, id)
		os.Remove(override)
	})
	cctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	for attempt := 1; ; attempt++ {
		out, err := exec.CommandContext(cctx, "docker", composeArgs("up", "-d", "--build", "--remove-orphans")...).CombinedOutput()
		if err == nil {
			break
		}
		if !sandbox.IsSubnetError(string(out)) || attempt >= 4 {
			return "", fmt.Errorf("compose up: %w: %s", err, out)
		}
		_ = exec.CommandContext(cctx, "docker", composeArgs("down", "--remove-orphans")...).Run()
		if err := writeOv(attempt); err != nil {
			return "", err
		}
	}
	portOut, err := exec.CommandContext(cctx, "docker", composeArgs("port", sandbox.ComposeIngressService, strconv.Itoa(port))...).Output()
	if err != nil {
		return "", fmt.Errorf("compose port: %w", err)
	}
	hostPort := parseHostPort(string(portOut))
	if hostPort == 0 {
		return "", fmt.Errorf("could not parse host port from %q", portOut)
	}
	if err := waitTCP(cctx, fmt.Sprintf("127.0.0.1:%d", hostPort), 60*time.Second); err != nil {
		return "", fmt.Errorf("entry not ready: %w", err)
	}
	u := fmt.Sprintf("http://127.0.0.1:%d", hostPort)
	cs.up[e.TargetDir] = u
	return u, nil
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
//
//	scenarios:
//	  - name: example_repro
//	    target_dir: bench/targets/example
//	    expect_verdict: STABLE
//	    baseline_rps: 50
//	    load: 1.6
//	    edge_lever: load
//	    edge_redline: 2.4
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
		case "entry":
			cur.Entry = val
		case "edge_lever":
			cur.EdgeLever = val
		case "edge_redline":
			fmt.Sscanf(val, "%f", &cur.EdgeRedline)
		}
	}
	if cur != nil {
		out.Scenarios = append(out.Scenarios, *cur)
	}
	return out, nil
}
