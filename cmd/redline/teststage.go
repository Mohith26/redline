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
}

// levelResult is the tally at one trigger level.
type levelResult struct {
	Bad    int   `json:"bad"`
	Runs   int   `json:"runs"`
	Trials []int `json:"trials"`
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
	if budgetHit && (own.Runs < 2 || esc == nil) {
		return StatusUnresolved, "", "run budget ended before the candidate was decided"
	}
	if own.Bad == 0 && esc != nil && escBad == 0 {
		return StatusRefuted, "", fmt.Sprintf("bad 0/%d at own trigger and 0/%d at escalation", own.Runs, esc.Runs)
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

// repeatLevel runs up to len(seeds) trigger trials with early stopping.
// pre holds results already measured for this level (e.g. a sweep screen).
func (rc *runCtx) repeatLevel(ctx context.Context, h types.Hypothesis, kind string, seeds []int64, pre []trialResult) (levelResult, bool, error) {
	var lr levelResult
	for _, t := range pre {
		lr.Runs++
		lr.Trials = append(lr.Trials, t.N)
		if isBadFor(t.Verdict.Class, h.PredictedVerdict) {
			lr.Bad++
		}
	}
	for i := len(pre); i < len(seeds); i++ {
		if lr.Bad >= 2 || lr.Bad+(len(seeds)-i) < 2 {
			break
		}
		if rc.budgetLeft() <= 0 {
			return lr, true, nil
		}
		t, err := rc.runTrial(ctx, h, kind, true, seeds[i])
		if err != nil {
			return lr, false, err
		}
		lr.Runs++
		lr.Trials = append(lr.Trials, t.N)
		if t.Verdict.Class == judge.Inconclusive {
			// INCONCLUSIVE never counts; it also does not refute.
			continue
		}
		if isBadFor(t.Verdict.Class, h.PredictedVerdict) {
			lr.Bad++
		}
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
		in := judge.SignalInput{TS: t.ts, P: t.proto, G0: t.Verdict.Metrics.G0, Containers: t.containers, RestartApplied: t.restarted, CoresGoodput: cores}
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

// --- candidate generation for the search methods (M0 random, M1 sweep) ---

// leverSpace is the applicable lever space for this fleet; levers the fleet
// cannot actuate (no toxiproxy, no rl-lb, one replica, no flush command) are
// left out so search does not waste runs on no-ops.
type leverSpace struct {
	LoadMin, LoadMax float64
	DurMin, DurMax   float64
	Cores            []int
	Retries          []int
	CapacityMax      int
	RestartMax       int
	Flush            bool
}

func (rc *runCtx) space() leverSpace {
	s := leverSpace{LoadMin: 1.0, LoadMax: 3.0, DurMin: 10, DurMax: 60, Retries: []int{0, 1, 3, 5}}
	n := rc.hostCPUs(context.Background())
	for _, c := range []int{1, 2, 4, 8} {
		if float64(c) <= n {
			s.Cores = append(s.Cores, c)
		}
	}
	r := rc.entryReplicas()
	if r > 1 {
		s.CapacityMax = r - 1
		s.RestartMax = r
	}
	s.Flush = len(rc.target.FlushCmds) > 0
	return s
}

// pointHyp turns a unit-cube point u (each coordinate in [0,1)) into a
// search hypothesis. Search hypotheses carry no mechanism and claim no
// signals, so a confirmation from them is always CONFIRMED_UNEXPLAINED.
func (rc *runCtx) pointHyp(method string, k int, u []float64, sp leverSpace) types.Hypothesis {
	pick := func(x float64, n int) int {
		i := int(x * float64(n))
		if i >= n {
			i = n - 1
		}
		return i
	}
	t := types.Trigger{
		Load:      math.Round((sp.LoadMin+u[0]*(sp.LoadMax-sp.LoadMin))*100) / 100,
		DurationS: int(math.Round(sp.DurMin + u[1]*(sp.DurMax-sp.DurMin))),
	}
	env := types.HypEnv{}
	if len(sp.Cores) > 0 {
		env.CPUCores = []int{sp.Cores[pick(u[2], len(sp.Cores))]}
	}
	rm := sp.Retries[pick(u[3], len(sp.Retries))]
	env.ClientRetry = &types.ClientRetry{Max: rm, Backoff: "none", TimeoutMS: rc.target.Traffic.ClientRetry.TimeoutMS}
	if sp.CapacityMax > 0 {
		if n := pick(u[4], sp.CapacityMax+1); n > 0 {
			t.CapacityLoss = &types.CapacityLoss{N: n, Mode: "hang"}
		}
	}
	if sp.RestartMax > 0 && u[5] > 0.7 {
		t.RestartWave = 1 + pick((u[5]-0.7)/0.3, sp.RestartMax)
	}
	if sp.Flush && u[6] > 0.5 {
		t.CacheFlush = true
	}
	return types.Hypothesis{
		ID:               fmt.Sprintf("hyp_%s_%02d_%s", method, k, shortHashCmd(fmt.Sprintf("%v", u))),
		Author:           "search." + method,
		Class:            "other",
		Mechanism:        "Search point sampled from the lever space; no causal model.",
		Env:              env,
		Trigger:          t,
		PredictedVerdict: "COLLAPSE_RECOVERED", // any collapse or worse
		Falsifier:        "The point does not tip the service.",
		Prior:            0.1,
	}
}

const searchDims = 7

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

// runSearch implements M0 and M1 on top of processCandidate.
//
//	random (M0): uniform random points, each run through the full rule in
//	             order until the budget ends or one confirms.
//	sweep  (M1): a Latin hypercube of screen runs (one trial each), then active
//	             refinement: new points between the worst screened point and
//	             its nearest milder neighbor and one step harsher, where the
//	             verdict is most likely to flip; bad screens are carried into
//	             the full rule (the screen counts as the first repeat).
func (rc *runCtx) runSearch(ctx context.Context) error {
	sp := rc.space()
	rng := rand.New(rand.NewSource(rc.seed))
	method := rc.method
	if method == "random" {
		for k := 0; rc.budgetLeft() > 0; k++ {
			u := make([]float64, searchDims)
			for i := range u {
				u[i] = rng.Float64()
			}
			c := candidate{Hyp: rc.pointHyp("random", k, u, sp), Source: "search.random"}
			o, err := rc.processCandidate(ctx, c, nil)
			if err != nil {
				return err
			}
			rc.outcomes = append(rc.outcomes, o)
			if o.Status == StatusConfirmed || o.Status == StatusConfirmedUnexplained {
				return nil
			}
		}
		return nil
	}
	// sweep
	type screened struct {
		u   []float64
		c   candidate
		t   trialResult
		bad bool
		sc  float64
	}
	var pool []screened
	screen := func(u []float64, k int) error {
		c := candidate{Hyp: rc.pointHyp("sweep", k, u, sp), Source: "search.sweep"}
		if rc.inapplicable(c.Hyp) != "" {
			return nil
		}
		t, err := rc.runTrial(ctx, c.Hyp, "screen", true, 11)
		if err != nil {
			return err
		}
		pool = append(pool, screened{u: u, c: c, t: t, bad: isBadFor(t.Verdict.Class, c.Hyp.PredictedVerdict), sc: badness(t.Verdict)})
		return nil
	}
	n0 := 6
	if rc.budgetLeft() < 12 {
		n0 = rc.budgetLeft() / 2
	}
	k := 0
	for _, u := range lhs(rng, n0, searchDims) {
		if rc.budgetLeft() <= 0 {
			break
		}
		if err := screen(u, k); err != nil {
			return err
		}
		k++
	}
	confirmFrom := func() (bool, error) {
		sort.SliceStable(pool, func(i, j int) bool { return pool[i].sc > pool[j].sc })
		for i := range pool {
			if !pool[i].bad || pool[i].c.Hyp.ID == "" {
				continue
			}
			o, err := rc.processCandidate(ctx, pool[i].c, []trialResult{pool[i].t})
			if err != nil {
				return false, err
			}
			rc.outcomes = append(rc.outcomes, o)
			pool[i].c.Hyp.ID = "" // processed
			if o.Status == StatusConfirmed || o.Status == StatusConfirmedUnexplained {
				return true, nil
			}
			if rc.budgetLeft() <= 0 {
				return false, nil
			}
		}
		return false, nil
	}
	if ok, err := confirmFrom(); ok || err != nil {
		return err
	}
	// Active refinement around the frontier.
	for round := 0; rc.budgetLeft() > 0 && round < 6; round++ {
		sort.SliceStable(pool, func(i, j int) bool { return pool[i].sc > pool[j].sc })
		if len(pool) == 0 {
			return nil
		}
		worst := pool[0].u
		harsher := make([]float64, searchDims)
		for i := range harsher {
			harsher[i] = math.Min(0.999, worst[i]+0.5*(1-worst[i]))
		}
		var mid []float64
		if len(pool) > 1 {
			mid = make([]float64, searchDims)
			for i := range mid {
				mid[i] = (worst[i] + pool[1].u[i]) / 2
			}
		}
		for _, u := range [][]float64{harsher, mid} {
			if u == nil || rc.budgetLeft() <= 0 {
				continue
			}
			if err := screen(u, k); err != nil {
				return err
			}
			k++
		}
		if ok, err := confirmFrom(); ok || err != nil {
			return err
		}
	}
	return nil
}
