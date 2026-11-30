// teststage.go is the TEST stage: it takes the candidate hypotheses (from
// agents, the extractor baseline, or the search methods) and runs the
// Section 8.3 confirmation rule on each, within the investigation's run
// budget.
//
// Per candidate:
//
//  1. Trigger repeats at the hypothesis's own trigger, distinct seeds, up to 3.
//     Stops early once the outcome is decided (2 bad, or 2 cannot be reached).
//  2. If fewer than 2 were bad: the escalation step (one louder trigger, see
//     escalate) with up to 3 repeats, same early stop.
//  3. If either level reached 2 bad: up to 3 control trials (same env, trigger
//     off), stop at 2 STABLE or 2 non-STABLE.
//  4. Status: CONFIRMED (2 bad + 2 stable controls + a claimed mechanism signal
//     seen, Section 8.4), CONFIRMED_UNEXPLAINED (same, no signal seen), REFUTED
//     (0 bad at the own trigger and 0 bad at the escalation step), UNRESOLVED
//     otherwise (including "ran out of run budget").
//
// Early stopping means a REFUTED candidate can rest on 0 of 2 rather than 0 of
// 3 at each level; the counts are recorded so readers can see exactly what ran.
package main

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"

	"github.com/Mohith26/redline/internal/judge"
	"github.com/Mohith26/redline/internal/types"
)

const (
	StatusConfirmed            = "CONFIRMED"
	StatusConfirmedUnexplained = "CONFIRMED_UNEXPLAINED"
	StatusRefuted              = "REFUTED"
	StatusUnresolved           = "UNRESOLVED"
	StatusInapplicable         = "INAPPLICABLE"
)

// candidate is one hypothesis plus where it came from.
type candidate struct {
	Hyp    types.Hypothesis `json:"hypothesis"`
	Source string           `json:"source"` // team.ollama | single_agent.cassette | deterministic.extractor | search.sweep ...
	// PlannerAdded lists the levers the deterministic Planner filled in
	// because the hypothesis left them unset (see completeLevers).
	PlannerAdded []string `json:"planner_added,omitempty"`
}

// levelResult is the tally at one trigger level.
type levelResult struct {
	Bad          int   `json:"bad"`
	Runs         int   `json:"runs"`
	Conclusive   int   `json:"conclusive"` // runs whose verdict was not INCONCLUSIVE
	Inconclusive int   `json:"inconclusive"`
	Trials       []int `json:"trials"`
}

// hypOutcome is the TEST result for one candidate.
type hypOutcome struct {
	Candidate     candidate            `json:"candidate"`
	Effective     types.Hypothesis     `json:"effective_hypothesis"` // escalated copy when confirmed at escalation
	Status        string               `json:"status"`
	Reason        string               `json:"reason"`
	Own           levelResult          `json:"own_trigger"`
	Escalation    *levelResult         `json:"escalation,omitempty"`
	EscalatedTo   *types.Trigger       `json:"escalated_trigger,omitempty"`
	ControlStable int                  `json:"control_stable"`
	ControlRuns   int                  `json:"control_runs"`
	ControlTrials []int                `json:"control_trials"`
	ConfirmedAt   string               `json:"confirmed_at,omitempty"` // own | escalation
	Signals       []judge.SignalResult `json:"signals,omitempty"`
	FirstRunIndex int                  `json:"runs_used_before"`
}

// isBadFor is the Section 8.3 "predicted bad verdict" match.
//
//	predicted METASTABLE*     -> any of METASTABLE, METASTABLE_LOAD_RECOVERABLE, METASTABLE_STUCK
//	predicted CRASH_LOOP      -> CRASH_LOOP
//	predicted COLLAPSE*       -> COLLAPSE_RECOVERED, or anything worse (METASTABLE*, CRASH_LOOP)
//
// COLLAPSE_RECOVERED never satisfies a METASTABLE prediction (the service
// recovered, which is exactly what metastability denies).
func isBadFor(got judge.Class, predicted string) bool {
	p := strings.ToUpper(strings.TrimSpace(predicted))
	switch {
	case strings.HasPrefix(p, "METASTABLE"):
		return judge.IsMetastable(got)
	case p == string(judge.CrashLoop):
		return got == judge.CrashLoop
	case strings.HasPrefix(p, "COLLAPSE"):
		return got == judge.CollapseRecovered || got == judge.CrashLoop || judge.IsMetastable(got)
	default:
		// No usable prediction: the strictest reading, metastable only.
		return judge.IsMetastable(got)
	}
}

// decideStatus applies the confirmation rule to tallies. signalSeen is the
// Section 8.4 attribution outcome for the confirming level.
func decideStatus(own levelResult, esc *levelResult, ctrlStable, ctrlRuns int, signalSeen bool, budgetHit bool) (status, confirmedAt, reason string) {
	escBad := 0
	if esc != nil {
		escBad = esc.Bad
	}
	switch {
	case own.Bad >= 2:
		confirmedAt = "own"
	case esc != nil && escBad >= 2:
		confirmedAt = "escalation"
	}
	if confirmedAt != "" {
		if ctrlStable >= 2 {
			if signalSeen {
				return StatusConfirmed, confirmedAt, fmt.Sprintf("bad %d/%d at %s trigger, control STABLE %d/%d, mechanism signal seen", maxBad(own, esc, confirmedAt), maxRuns(own, esc, confirmedAt), confirmedAt, ctrlStable, ctrlRuns)
			}
			return StatusConfirmedUnexplained, confirmedAt, fmt.Sprintf("bad %d/%d at %s trigger, control STABLE %d/%d, no claimed mechanism signal in the data", maxBad(own, esc, confirmedAt), maxRuns(own, esc, confirmedAt), confirmedAt, ctrlStable, ctrlRuns)
		}
		if budgetHit && ctrlRuns < 3 && ctrlRuns-ctrlStable < 2 {
			return StatusUnresolved, "", "trigger reproduced but run budget ended before the controls finished"
		}
		return StatusUnresolved, "", fmt.Sprintf("trigger reproduced but control STABLE only %d/%d", ctrlStable, ctrlRuns)
	}
	if budgetHit && (own.Conclusive < 3 || esc == nil || esc.Conclusive < 3) && own.Bad < 2 && escBad < 2 {
		return StatusUnresolved, "", "run budget ended before the candidate was decided"
	}
	// Section 8.3: REFUTED needs the bad verdict in 0 of 3 conclusive repeats
	// at the hypothesis's own trigger AND 0 of 3 at one escalation step.
	if own.Bad == 0 && own.Conclusive >= 3 && esc != nil && escBad == 0 && esc.Conclusive >= 3 {
		return StatusRefuted, "", fmt.Sprintf("bad 0/%d at own trigger and 0/%d at escalation", own.Conclusive, esc.Conclusive)
	}
	return StatusUnresolved, "", fmt.Sprintf("bad %d/%d at own trigger, %d/%d at escalation", own.Bad, own.Runs, escBad, runsOf(esc))
}

func runsOf(l *levelResult) int {
	if l == nil {
		return 0
	}
	return l.Runs
}
func maxBad(own levelResult, esc *levelResult, at string) int {
	if at == "escalation" {
		return esc.Bad
	}
	return own.Bad
}
func maxRuns(own levelResult, esc *levelResult, at string) int {
	if at == "escalation" {
		return esc.Runs
	}
	return own.Runs
}

// escalate returns the hypothesis with one louder trigger step: surge x1.25
// (at least 1.25x), duration x1.5, one more replica lost or restarted, double
// dependency latency/errors. Ranges are clamped to Section 7.3.
func (rc *runCtx) escalate(h types.Hypothesis) types.Hypothesis {
	e := h
	t := h.Trigger
	if t.CapacityLoss != nil {
		cl := *t.CapacityLoss
		t.CapacityLoss = &cl
	}
	load := t.Load
	if load < 1 {
		load = 1
	}
	t.Load = math.Min(4, math.Max(1.25, load*1.25))
	d := t.DurationS
	if d < 5 {
		d = 20
	}
	t.DurationS = int(math.Min(120, math.Round(float64(d)*1.5)))
	if t.CapacityLoss != nil && t.CapacityLoss.N+1 < rc.entryReplicas() {
		t.CapacityLoss.N++
	}
	if t.RestartWave > 0 && t.RestartWave < rc.entryReplicas() {
		t.RestartWave++
	}
	if t.DepLatencyMS > 0 {
		t.DepLatencyMS = int(math.Min(2000, float64(t.DepLatencyMS*2)))
	}
	if t.DepErrorsPct > 0 {
		t.DepErrorsPct = math.Min(100, t.DepErrorsPct*2)
	}
	e.Trigger = t
	e.ID = h.ID + "_esc"
	return e
}

func (rc *runCtx) entryReplicas() int {
	if rc.leversEnv != nil {
		if cs := rc.leversEnv.env.Fleet[rc.target.Entry]; len(cs) > 0 {
			return len(cs)
		}
	}
	return 1
}

func (rc *runCtx) budgetLeft() int { return rc.runBudget - rc.runsUsed }

// repeatLevel runs up to 3 conclusive trigger trials (distinct seeds) at one
// level. It stops early only when the outcome is already decided: 2 bad
// (reproduced), or 1 bad with no way left to reach 2 (neither reproduced nor
// refutable). With 0 bad it runs all 3, because REFUTED needs 0 of 3
// (Section 8.3). An INCONCLUSIVE trial counts for nothing and is replaced by
// one extra seed (at most 2 extras). pre holds results already measured for
// this level (e.g. a sweep screen).
func (rc *runCtx) repeatLevel(ctx context.Context, h types.Hypothesis, kind string, seeds []int64, pre []trialResult) (levelResult, bool, error) {
	var lr levelResult
	tally := func(t trialResult) {
		lr.Runs++
		lr.Trials = append(lr.Trials, t.N)
		if t.Verdict.Class == judge.Inconclusive {
			lr.Inconclusive++
			return
		}
		lr.Conclusive++
		if isBadFor(t.Verdict.Class, h.PredictedVerdict) {
			lr.Bad++
		}
	}
	for _, t := range pre {
		tally(t)
	}
	extra := int64(0)
	for i := len(pre); ; i++ {
		left := 3 - lr.Conclusive
		if lr.Bad >= 2 || left <= 0 || (lr.Bad > 0 && lr.Bad+left < 2) || lr.Inconclusive > 2 {
			break
		}
		if rc.budgetLeft() <= 0 {
			return lr, true, nil
		}
		seed := seeds[len(seeds)-1] + 10 + extra
		if i < len(seeds) {
			seed = seeds[i]
		} else {
			extra++
		}
		t, err := rc.runTrial(ctx, h, kind, true, seed)
		if err != nil {
			return lr, false, err
		}
		tally(t)
	}
	return lr, false, nil
}

// processCandidate runs the full confirmation rule for one candidate.
func (rc *runCtx) processCandidate(ctx context.Context, c candidate, pre []trialResult) (hypOutcome, error) {
	out := hypOutcome{Candidate: c, Effective: c.Hyp, FirstRunIndex: rc.runsUsed}
	if reason := rc.inapplicable(c.Hyp); reason != "" {
		out.Status, out.Reason = StatusInapplicable, reason
		return out, nil
	}
	own, hit, err := rc.repeatLevel(ctx, c.Hyp, "trigger", []int64{11, 12, 13}, pre)
	if err != nil {
		return out, err
	}
	out.Own = own
	var esc *levelResult
	effective := c.Hyp
	if own.Bad < 2 && !hit {
		eh := rc.escalate(c.Hyp)
		lr, h2, err := rc.repeatLevel(ctx, eh, "escalation", []int64{21, 22, 23}, nil)
		if err != nil {
			return out, err
		}
		esc = &lr
		out.Escalation = esc
		et := eh.Trigger
		out.EscalatedTo = &et
		hit = hit || h2
		if lr.Bad >= 2 {
			effective = eh
		}
	}
	ctrlStable, ctrlRuns := 0, 0
	signalSeen := false
	if own.Bad >= 2 || (esc != nil && esc.Bad >= 2) {
		for _, seed := range []int64{1, 2, 3} {
			if ctrlStable >= 2 || ctrlRuns-ctrlStable >= 2 {
				break
			}
			if rc.budgetLeft() <= 0 {
				hit = true
				break
			}
			t, err := rc.runTrial(ctx, effective, "control", false, seed)
			if err != nil {
				return out, err
			}
			ctrlRuns++
			out.ControlTrials = append(out.ControlTrials, t.N)
			if t.Verdict.Class == judge.Stable {
				ctrlStable++
			}
		}
		lvl := own
		if own.Bad < 2 {
			lvl = *esc
		}
		cores := rc.coresComparison(ctx, effective, lvl)
		out.Signals = rc.attribute(effective, lvl, cores)
		signalSeen = judge.AnySeen(out.Signals)
	}
	out.ControlStable, out.ControlRuns = ctrlStable, ctrlRuns
	out.Status, out.ConfirmedAt, out.Reason = decideStatus(own, esc, ctrlStable, ctrlRuns, signalSeen, hit)
	out.Effective = effective
	return out, nil
}

// attribute evaluates the hypothesis's claimed signals on the bad trials of
// the confirming level; a signal counts if it appears in any of them.
func (rc *runCtx) attribute(h types.Hypothesis, lvl levelResult, cores map[int]float64) []judge.SignalResult {
	byN := map[int]trialResult{}
	for _, t := range rc.trials {
		byN[t.N] = t
	}
	merged := map[string]judge.SignalResult{}
	for _, n := range lvl.Trials {
		t, ok := byN[n]
		if !ok || !isBadFor(t.Verdict.Class, h.PredictedVerdict) {
			continue
		}
		in := judge.SignalInput{TS: t.ts, P: t.proto, G0: t.Verdict.Metrics.G0, Containers: t.containers, RestartApplied: t.restarted, CoresGoodput: cores, LBUpstreams: t.lbUps}
		for _, r := range judge.EvaluateSignals(in, h.Signals) {
			if prev, ok := merged[r.Signal]; !ok || (!prev.Seen && r.Seen) {
				merged[r.Signal] = r
			}
		}
	}
	var out []judge.SignalResult
	for _, s := range h.Signals {
		if r, ok := merged[s]; ok {
			out = append(out, r)
		}
	}
	return out
}

// coresComparison measures the core-scaling signals (Section 8.4 example:
// "throughput drops as cores rise"): when a confirmed hypothesis claims them
// and sets cpu_cores, one extra trigger trial runs at a lower core count and
// the median goodput over trigger+recovery is compared with the confirming
// trials. Returns nil when not claimed or not measurable.
func (rc *runCtx) coresComparison(ctx context.Context, h types.Hypothesis, lvl levelResult) map[int]float64 {
	claimed := false
	for _, s := range h.Signals {
		if s == judge.SignalThroughputFallsWithCores || s == judge.SignalCoreScalingReverses {
			claimed = true
		}
	}
	if !claimed || len(h.Env.CPUCores) == 0 || rc.budgetLeft() <= 0 {
		return nil
	}
	hi := 0
	for _, c := range h.Env.CPUCores {
		if c > hi {
			hi = c
		}
	}
	lo := 2
	if hi <= 2 {
		lo = 1
	}
	if hi <= 1 {
		return nil
	}
	tailG := func(t trialResult) float64 {
		var g []float64
		for _, tk := range t.ts.Ticks {
			if tk.T >= t.proto.VulnerableEnd && tk.T < t.proto.RecoveryEnd {
				g = append(g, tk.Goodput)
			}
		}
		sort.Float64s(g)
		if len(g) == 0 {
			return 0
		}
		return g[len(g)/2]
	}
	var his []float64
	for _, t := range rc.trials {
		for _, n := range lvl.Trials {
			if t.N == n && t.ts != nil {
				his = append(his, tailG(t))
			}
		}
	}
	if len(his) == 0 {
		return nil
	}
	sort.Float64s(his)
	low := h
	low.Env.CPUCores = []int{lo}
	low.ID = h.ID + "_cores"
	t, err := rc.runTrial(ctx, low, "cores_compare", true, 31)
	if err != nil || t.Verdict.Class == judge.Inconclusive {
		return nil
	}
	return map[int]float64{hi: his[len(his)/2], lo: tailG(t)}
}

// inapplicable says why a hypothesis cannot produce any trigger in this
// fleet ("" means at least one trigger lever or a load surge is usable).
func (rc *runCtx) inapplicable(h types.Hypothesis) string {
	plan := leversFromHypothesis(h, rc.target)
	if plan.Generator.LoadMultiplier > 1.0 {
		return ""
	}
	env := rc.leversEnv.env
	var reasons []string
	for _, l := range plan.Trigger {
		r := skipReason(l, env)
		if r == "" {
			return ""
		}
		reasons = append(reasons, l.Name()+": "+r)
	}
	if len(reasons) == 0 {
		return "hypothesis has no trigger levers and no load surge"
	}
	return "no applicable trigger lever (" + strings.Join(reasons, "; ") + ")"
}

// --- search arms (M0 random, M1 sweep) ---
//
// M0 random and M1 sweep. Both draw experiments from the same applicable
// lever space and push every promising point through the same Section 8.3
// confirmation rule (processCandidate) as the agent methods.
//
// The lever space is stratified by trigger family (load surge, capacity loss
// hang, capacity loss crash, restart wave, cache flush, dependency latency,
// dependency errors, partition), so a run budget of 30 covers every trigger
// lever the fleet can actuate instead of leaving whole families to chance
// in a 10-dimensional cube. Families the fleet cannot actuate are left out.
//
// Load range. Section 7.3 allows 0.25x-4x, but search samples L (and load
// surges) only in [1, 2]. Reason: the baseline is STABLE at 1x, so capacity
// is at least 1x; a work-conserving service offered s x baseline then still
// completes at least 1/s of it, which is >= 0.5 for s <= 2. A goodput
// fraction below 0.5 at s <= 2 (the collapse threshold, Section 8.2) is
// therefore wasted work or a stuck state, not plain overload. Above 2x every
// finite-capacity service can "collapse" and the result says nothing about a
// bug. Hypotheses from agents may still use the full range.

// leverSpace is the applicable lever space for this fleet.
type leverSpace struct {
	LoadMin, LoadMax float64
	DurMin, DurMax   float64
	Cores            []int
	Retries          []int
	CapacityMax      int
	RestartMax       int
	Flush            bool
	Policies         []string // rl-lb policies, ordered by sensitivity to fast-failing upstreams
	DepProxy         string   // toxiproxy name of the first dependency edge, "" if none
	Families         []string
}

const (
	famSurge         = "load_surge"
	famCapacityHang  = "capacity_loss_hang"
	famCapacityCrash = "capacity_loss_crash"
	famRestart       = "restart_wave"
	famFlush         = "cache_flush"
	famDepLatency    = "dep_latency"
	famDepErrors     = "dep_errors"
	famPartition     = "partition"
)

func (rc *runCtx) space() leverSpace {
	s := leverSpace{LoadMin: 1.0, LoadMax: 2.0, DurMin: 10, DurMax: 60, Retries: []int{0, 1, 3, 5}}
	n := rc.hostCPUs(context.Background())
	for _, c := range []int{1, 2, 4, 8} {
		if float64(c) <= n {
			s.Cores = append(s.Cores, c)
		}
	}
	s.Families = []string{famSurge}
	r := rc.entryReplicas()
	if r > 1 {
		s.CapacityMax = r - 1
		s.RestartMax = r - 1
		s.Families = append(s.Families, famCapacityHang, famCapacityCrash, famRestart)
	}
	if len(rc.target.FlushCmds) > 0 {
		s.Flush = true
		s.Families = append(s.Families, famFlush)
	}
	env := rc.leversEnv
	if env != nil && env.env != nil {
		if env.env.LBControlURL != "" {
			// Ordered from least to most sensitive to a replica that fails
			// fast: least_conn sends the most traffic to the upstream with the
			// fewest requests in flight, which a fast-failing replica always is.
			s.Policies = []string{"round_robin", "random", "least_conn"}
		}
		if env.env.Toxiproxy != "" && len(rc.target.Dependencies) > 0 {
			s.DepProxy = rc.target.Dependencies[0]
			s.Families = append(s.Families, famDepLatency, famDepErrors, famPartition)
		}
	}
	return s
}

// searchDims: 0 load, 1 duration, 2 cores, 3 retries, 4 intensity (replicas
// lost/restarted), 5 lb policy, 6 dependency fault magnitude.
const searchDims = 7

func pickIdx(x float64, n int) int {
	i := int(x * float64(n))
	if i >= n {
		i = n - 1
	}
	if i < 0 {
		i = 0
	}
	return i
}

// pointHyp turns a family plus a unit-cube point u into a search hypothesis.
// Search hypotheses carry no mechanism and claim no signals, so a
// confirmation from them is always CONFIRMED_UNEXPLAINED.
func (rc *runCtx) pointHyp(method string, k int, fam string, u []float64, sp leverSpace) types.Hypothesis {
	t := types.Trigger{
		Load:      math.Round((sp.LoadMin+u[0]*(sp.LoadMax-sp.LoadMin))*100) / 100,
		DurationS: int(math.Round(sp.DurMin + u[1]*(sp.DurMax-sp.DurMin))),
	}
	env := types.HypEnv{}
	if len(sp.Cores) > 0 {
		env.CPUCores = []int{sp.Cores[pickIdx(u[2], len(sp.Cores))]}
	}
	rm := sp.Retries[pickIdx(u[3], len(sp.Retries))]
	env.ClientRetry = &types.ClientRetry{Max: rm, Backoff: "none", TimeoutMS: rc.target.Traffic.ClientRetry.TimeoutMS}
	if len(sp.Policies) > 0 {
		env.LBPolicy = sp.Policies[pickIdx(u[5], len(sp.Policies))]
	}
	switch fam {
	case famSurge:
		if t.Load < 1.2 {
			t.Load = 1.2 // a 1.0x "surge" is a no-op trial
		}
	case famCapacityHang, famCapacityCrash:
		mode := "hang"
		if fam == famCapacityCrash {
			mode = "crash"
		}
		t.CapacityLoss = &types.CapacityLoss{N: 1 + pickIdx(u[4], sp.CapacityMax), Mode: mode}
	case famRestart:
		t.RestartWave = 1 + pickIdx(u[4], sp.RestartMax)
	case famFlush:
		t.CacheFlush = true
	case famDepLatency:
		t.DepLatencyMS = int(math.Round(100 + u[6]*1900))
	case famDepErrors:
		t.DepErrorsPct = math.Round(10 + u[6]*90)
	case famPartition:
		t.PartitionEdge = sp.DepProxy
	}
	return types.Hypothesis{
		ID:               fmt.Sprintf("hyp_%s_%02d_%s", method, k, shortHashCmd(fmt.Sprintf("%s%v", fam, u))),
		Author:           "search." + method,
		Class:            "other",
		Mechanism:        "Search point sampled from the " + fam + " region of the lever space; no causal model.",
		Env:              env,
		Trigger:          t,
		PredictedVerdict: "COLLAPSE_RECOVERED", // any collapse or worse
		Falsifier:        "The point does not tip the service.",
		Prior:            0.1,
	}
}

// lhs returns n Latin-hypercube points in [0,1)^d.
func lhs(rng *rand.Rand, n, d int) [][]float64 {
	pts := make([][]float64, n)
	for i := range pts {
		pts[i] = make([]float64, d)
	}
	for j := 0; j < d; j++ {
		perm := rng.Perm(n)
		for i := 0; i < n; i++ {
			pts[i][j] = (float64(perm[i]) + rng.Float64()) / float64(n)
		}
	}
	return pts
}

// badness scores a screen trial: 0 for no dip, up to 3 for full collapse
// that never recovers.
func badness(v judge.Verdict) float64 {
	g0 := v.Metrics.G0
	if g0 <= 0 || v.Class == judge.Inconclusive {
		return 0
	}
	dip := 1 - math.Min(1, v.Metrics.MinGTrigger/g0)
	rec := 1 - math.Min(1, v.Metrics.GRec/g0)
	return dip + 2*rec
}

// vulnerableHeld is the median goodput fraction over the vulnerable window
// (environment levers and load L set, trigger not yet on) relative to G0. A
// point whose service already sags there is overloaded by L itself: its
// control will not be STABLE, so confirming it would waste runs.
func vulnerableHeld(t trialResult) float64 {
	if t.ts == nil || t.Verdict.Metrics.G0 <= 0 {
		return 1
	}
	var g []float64
	for _, tk := range t.ts.Ticks {
		if tk.T >= t.proto.BaselineEnd && tk.T < t.proto.VulnerableEnd {
			g = append(g, tk.Goodput)
		}
	}
	if len(g) == 0 {
		return 1
	}
	sort.Float64s(g)
	return g[len(g)/2] / t.Verdict.Metrics.G0
}

// features is the logistic-model input for a screened point.
func features(fam string, u []float64, fams []string) []float64 {
	x := append([]float64{1}, u...)
	for _, f := range fams {
		if f == fam {
			x = append(x, 1)
		} else {
			x = append(x, 0)
		}
	}
	return x
}

// fitLogistic fits p(bad | x) with soft labels y in [0,1] by gradient
// descent with a small L2 penalty (Section 12.1: "fit a simple logistic
// classifier on verdict badness").
func fitLogistic(X [][]float64, y []float64) []float64 {
	if len(X) == 0 {
		return nil
	}
	w := make([]float64, len(X[0]))
	for it := 0; it < 2000; it++ {
		g := make([]float64, len(w))
		for i, x := range X {
			p := sigmoid(dot(w, x))
			for j := range w {
				g[j] += (p - y[i]) * x[j]
			}
		}
		for j := range w {
			w[j] -= 0.1 * (g[j]/float64(len(X)) + 0.01*w[j])
		}
	}
	return w
}

func sigmoid(z float64) float64 { return 1 / (1 + math.Exp(-z)) }
func dot(a, b []float64) float64 {
	s := 0.0
	for i := range a {
		s += a[i] * b[i]
	}
	return s
}

// runSearch implements M0 and M1 on top of processCandidate.
//
//	random (M0): uniform random family and point, each run through the full
//	             rule in order until the budget ends or one confirms.
//	sweep  (M1): a stratified Latin hypercube screen (one trial per point,
//	             families round-robin), then active refinement: fit a
//	             logistic model of badness over the screened points and
//	             screen the candidate whose predicted probability is closest
//	             to 0.5, alternating with one step harsher than the worst
//	             point in its own family. Bad screens are carried into the
//	             full rule (the screen counts as the first repeat), mildest
//	             load first and skipping points already sagging at L.
func (rc *runCtx) runSearch(ctx context.Context) error {
	sp := rc.space()
	rng := rand.New(rand.NewSource(rc.seed))
	method := rc.method
	fmt.Printf("[SEARCH] families=%v policies=%v cores=%v load=[%.1f,%.1f]\n", sp.Families, sp.Policies, sp.Cores, sp.LoadMin, sp.LoadMax)
	if method == "random" {
		for k := 0; rc.budgetLeft() > 0; k++ {
			u := make([]float64, searchDims)
			for i := range u {
				u[i] = rng.Float64()
			}
			fam := sp.Families[rng.Intn(len(sp.Families))]
			c := candidate{Hyp: rc.pointHyp("random", k, fam, u, sp), Source: "search.random"}
			o, err := rc.processCandidate(ctx, c, nil)
			if err != nil {
				return err
			}
			rc.outcomes = append(rc.outcomes, o)
			rc.saveState()
			if o.Status == StatusConfirmed || o.Status == StatusConfirmedUnexplained {
				return nil
			}
		}
		return nil
	}
	// sweep
	type screened struct {
		fam  string
		u    []float64
		c    candidate
		t    trialResult
		bad  bool
		sc   float64
		held float64
		done bool
	}
	var pool []*screened
	k := 0
	screen := func(fam string, u []float64) error {
		c := candidate{Hyp: rc.pointHyp("sweep", k, fam, u, sp), Source: "search.sweep"}
		k++
		if rc.inapplicable(c.Hyp) != "" {
			return nil
		}
		t, err := rc.runTrial(ctx, c.Hyp, "screen", true, 11)
		if err != nil {
			return err
		}
		s := &screened{fam: fam, u: u, c: c, t: t, bad: isBadFor(t.Verdict.Class, c.Hyp.PredictedVerdict), sc: badness(t.Verdict), held: vulnerableHeld(t)}
		pool = append(pool, s)
		fmt.Printf("[SEARCH] screen %s %s badness=%.2f held_at_L=%.2f\n", fam, t.Verdict.Class, s.sc, s.held)
		return nil
	}
	confirmFrom := func() (bool, error) {
		var cands []*screened
		for _, s := range pool {
			if s.bad && !s.done && s.held >= rc.thresholds.StableFrac {
				cands = append(cands, s)
			}
		}
		// Mildest first: the lowest held load, then the shortest trigger.
		sort.SliceStable(cands, func(i, j int) bool {
			a, b := cands[i].c.Hyp.Trigger, cands[j].c.Hyp.Trigger
			if a.Load != b.Load {
				return a.Load < b.Load
			}
			return a.DurationS < b.DurationS
		})
		for _, s := range cands {
			if rc.budgetLeft() < 3 {
				return false, nil // cannot finish 1 more repeat + 2 controls
			}
			s.done = true
			o, err := rc.processCandidate(ctx, s.c, []trialResult{s.t})
			if err != nil {
				return false, err
			}
			rc.outcomes = append(rc.outcomes, o)
			rc.saveState()
			fmt.Printf("[SEARCH] %s -> %s (%s)\n", s.c.Hyp.ID, o.Status, o.Reason)
			if o.Status == StatusConfirmed || o.Status == StatusConfirmedUnexplained {
				return true, nil
			}
		}
		return false, nil
	}
	// Screen: two points per family (stratified LHS), at most 40% of budget.
	perFam := 2
	n0 := perFam * len(sp.Families)
	if lim := rc.budgetLeft() * 2 / 5; n0 > lim {
		n0 = lim
	}
	pts := lhs(rng, n0, searchDims)
	for i := 0; i < n0 && rc.budgetLeft() > 0; i++ {
		if err := screen(sp.Families[i%len(sp.Families)], pts[i]); err != nil {
			return err
		}
		// Confirm as soon as a clean bad point shows up: the budget is shared.
		if ok, err := confirmFrom(); ok || err != nil {
			return err
		}
	}
	// Active refinement.
	for round := 0; rc.budgetLeft() > 0 && round < 12; round++ {
		if len(pool) == 0 {
			return nil
		}
		var u []float64
		var fam string
		if round%2 == 0 {
			// Logistic pick: closest predicted probability to 0.5.
			var X [][]float64
			var y []float64
			for _, s := range pool {
				X = append(X, features(s.fam, s.u, sp.Families))
				lab := math.Min(1, s.sc/1.5)
				if s.bad {
					lab = 1
				}
				y = append(y, lab)
			}
			w := fitLogistic(X, y)
			best := math.Inf(1)
			for j := 0; j < 300; j++ {
				cu := make([]float64, searchDims)
				for i := range cu {
					cu[i] = rng.Float64()
				}
				cf := sp.Families[rng.Intn(len(sp.Families))]
				d := math.Abs(sigmoid(dot(w, features(cf, cu, sp.Families))) - 0.5)
				if d < best {
					best, u, fam = d, cu, cf
				}
			}
		} else {
			// One step harsher than the worst screened point, same family.
			sort.SliceStable(pool, func(i, j int) bool { return pool[i].sc > pool[j].sc })
			w := pool[0]
			fam = w.fam
			u = make([]float64, searchDims)
			for i := range u {
				u[i] = math.Min(0.999, w.u[i]+0.5*(1-w.u[i]))
			}
			if w.held < rc.thresholds.StableFrac {
				u[0] = w.u[0] / 2 // it sagged at L: back the held load off instead
			}
		}
		if err := screen(fam, u); err != nil {
			return err
		}
		if ok, err := confirmFrom(); ok || err != nil {
			return err
		}
	}
	return nil
}

// --- Planner lever completion (Section 11.1.3, deterministic) ---

// hasNonLoadTrigger reports whether h sets any trigger lever besides load.
func hasNonLoadTrigger(t types.Trigger) bool {
	return (t.CapacityLoss != nil && t.CapacityLoss.N > 0) || t.DepLatencyMS > 0 || t.DepErrorsPct > 0 ||
		t.PartitionEdge != "" || t.CacheFlush || t.RestartWave > 0 || t.MixShift != nil
}

// completeLevers is the Planner's lever mapping from a hypothesis's failure
// class to an experiment. Local models often name the right class and cite
// the right code but leave the experiment generic ("load 1.4, nothing
// else"), which cannot exercise most mechanisms. For each class the table
// below names the levers that class's mechanism needs; the Planner fills in
// only levers the hypothesis left unset and only ones this fleet can
// actuate, and records every addition. It never overrides a value the agent
// set, never reads the target's identity, and never adds signals (Section
// 8.4 attribution still rests on the agent's own claims).
//
//	lock_contention_core_scaling  cpu_cores = most available (contention grows with cores);
//	                              capacity_loss hang of a third of the replicas at L = 1.5
//	                              (survivors pushed past the lock's throughput ceiling)
//	retry_timeout, pools_queues,  load surge 1.6 (a queue or timeout needs arrivals above
//	memory_gc                     service rate; <= 2x keeps the test meaningful, see space())
//	lb_failover                   lb_policy = least_conn (the policy most exposed to a
//	                              fast-failing replica); restart_wave 1 (a replica comes back
//	                              cold), else capacity_loss crash 1
//	recovery_backlog              restart_wave of half the replicas
//	cache_stampede                cache_flush when declared, else restart_wave of half the replicas
func (rc *runCtx) completeLevers(h types.Hypothesis) (types.Hypothesis, []string) {
	sp := rc.space()
	var added []string
	t := h.Trigger
	other := hasNonLoadTrigger(t)
	replicas := rc.entryReplicas()
	third := (replicas + 2) / 3
	half := (replicas + 1) / 2
	surge := func() {
		if !other && t.Load < 1.5 {
			t.Load = 1.6
			added = append(added, "trigger.load=1.6 (surge)")
		}
	}
	switch h.Class {
	case "lock_contention_core_scaling":
		if len(h.Env.CPUCores) == 0 && len(sp.Cores) > 0 {
			h.Env.CPUCores = []int{sp.Cores[len(sp.Cores)-1]}
			added = append(added, fmt.Sprintf("env.cpu_cores=%d", sp.Cores[len(sp.Cores)-1]))
		}
		if !other && sp.CapacityMax >= third && third > 0 {
			t.CapacityLoss = &types.CapacityLoss{N: third, Mode: "hang"}
			added = append(added, fmt.Sprintf("trigger.capacity_loss=%d hang", third))
			if t.Load < 1.2 || t.Load > 2 {
				t.Load = 1.5
				added = append(added, "trigger.load=1.5 (held L)")
			}
		} else {
			surge()
		}
	case "retry_timeout", "pools_queues", "memory_gc":
		surge()
	case "lb_failover":
		if h.Env.LBPolicy == "" && len(sp.Policies) > 0 {
			h.Env.LBPolicy = "least_conn"
			added = append(added, "env.lb_policy=least_conn")
		}
		if !other {
			if sp.RestartMax > 0 {
				t.RestartWave = 1
				added = append(added, "trigger.restart_wave=1")
			} else if sp.CapacityMax > 0 {
				t.CapacityLoss = &types.CapacityLoss{N: 1, Mode: "crash"}
				added = append(added, "trigger.capacity_loss=1 crash")
			} else {
				surge()
			}
		}
	case "recovery_backlog", "cache_stampede":
		if !other {
			switch {
			case h.Class == "cache_stampede" && sp.Flush:
				t.CacheFlush = true
				added = append(added, "trigger.cache_flush")
			case sp.RestartMax > 0:
				t.RestartWave = half
				if t.RestartWave > sp.RestartMax {
					t.RestartWave = sp.RestartMax
				}
				added = append(added, fmt.Sprintf("trigger.restart_wave=%d", t.RestartWave))
			default:
				surge()
			}
		}
	}
	if t.DurationS < 10 {
		t.DurationS = 20
		added = append(added, "trigger.duration_s=20")
	}
	h.Trigger = t
	return h, added
}
