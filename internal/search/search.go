// Package search plans experiments and traces edges (spec Section 12).
//
// Three agent-free methods and the shared edge tracer:
//
//   M0 random:  uniform random over lever ranges within the run budget.
//   M1 sweep:   Latin hypercube over environment+trigger levers, then active
//               refinement near boundary points via a simple logistic classifier.
//   edge trace: for one confirmed experiment, bisect along each numeric
//               trigger lever to find the minimal value that still yields
//               the bad verdict.
//
// All methods produce ExperimentPlan values that the orchestrator feeds to
// the executor; the executor and judge are shared.
package search

import (
	"math"
	"math/rand/v2"
	"sort"
)

// Range is a numeric lever range with a step hint.
type Range struct {
	Min, Max float64
	// Step is advisory; samplers may ignore.
	Step float64
}

// Space defines the joint lever space.
type Space struct {
	Load          Range   // L1
	CapacityLoss  []int   // L2 values (e.g. {0,1,2})
	CPUCores      []int   // L3 values (e.g. {1,2,4,8})
	MemoryMB      []int   // L4 values
	DepLatencyMS  Range   // L5
	DepErrorsPct  Range   // L6
	TriggerDurS   []int   // valid durations
	CacheFlush    []bool  // L8
	RestartWave   []int   // L9
	ClientRetries []int   // L11 max retries
	LBPolicies    []string
}

// Experiment is one point in the space.
type Experiment struct {
	ID            string
	Load          float64
	CapacityLoss  int
	CPUCores      int
	MemoryMB      int
	DepLatencyMS  float64
	DepErrorsPct  float64
	TriggerDurS   int
	CacheFlush    bool
	RestartWave   int
	ClientRetries int
	LBPolicy      string
}

// Planner produces an ordered list of experiments within a run budget.
type Planner interface {
	Plan(space Space, budget int, seed int64) []Experiment
}

// M0 random.
type RandomPlanner struct{}

// Plan samples uniformly.
func (RandomPlanner) Plan(s Space, budget int, seed int64) []Experiment {
	rng := newRng(seed)
	out := make([]Experiment, 0, budget)
	for i := 0; i < budget; i++ {
		out = append(out, samplePoint(rng, s, i))
	}
	return out
}

// M1 sweep: Latin hypercube over continuous levers, Cartesian over small discrete.
type SweepPlanner struct {
	// ActiveRefine true makes callers call Refine with observed verdicts to
	// produce extra boundary points after the initial Latin hypercube.
	ActiveRefine bool
}

// Plan returns a Latin hypercube over continuous levers; discrete levers sampled uniformly.
func (SweepPlanner) Plan(s Space, budget int, seed int64) []Experiment {
	rng := newRng(seed)
	n := budget
	// Latin hypercube over the continuous levers (Load, DepLatency, DepErrors).
	// Build 3 permutations of [0..n-1].
	permLoad := permute(rng, n)
	permDepL := permute(rng, n)
	permDepE := permute(rng, n)

	out := make([]Experiment, 0, n)
	for i := 0; i < n; i++ {
		ex := Experiment{ID: fmtID("sweep", i)}
		ex.Load = s.Load.Min + (s.Load.Max-s.Load.Min)*(float64(permLoad[i])+rng.Float64())/float64(n)
		ex.DepLatencyMS = s.DepLatencyMS.Min + (s.DepLatencyMS.Max-s.DepLatencyMS.Min)*(float64(permDepL[i])+rng.Float64())/float64(n)
		ex.DepErrorsPct = s.DepErrorsPct.Min + (s.DepErrorsPct.Max-s.DepErrorsPct.Min)*(float64(permDepE[i])+rng.Float64())/float64(n)
		ex.CapacityLoss = pickInt(rng, s.CapacityLoss)
		ex.CPUCores = pickInt(rng, s.CPUCores)
		ex.MemoryMB = pickInt(rng, s.MemoryMB)
		ex.TriggerDurS = pickInt(rng, s.TriggerDurS)
		ex.CacheFlush = pickBool(rng, s.CacheFlush)
		ex.RestartWave = pickInt(rng, s.RestartWave)
		ex.ClientRetries = pickInt(rng, s.ClientRetries)
		ex.LBPolicy = pickString(rng, s.LBPolicies)
		out = append(out, ex)
	}
	return out
}

// Refine runs a simple logistic classifier on the (ex, verdict_bad) pairs to
// predict bad probability at new points, then returns additional experiments
// sampled where predicted probability is closest to 0.5 (boundary).
//
// This is a minimal 1D model over two of the continuous levers; it is not
// intended to replace a real classifier, just to prefer boundary samples.
func (SweepPlanner) Refine(space Space, history []Observed, want int, seed int64) []Experiment {
	rng := newRng(seed)
	if len(history) < 4 || want <= 0 {
		return nil
	}
	// Fit a very small logistic on (Load, VerdictBad): logit = a*Load + b.
	a, b := fitLogistic1D(history)
	// For `want` new points, sample Load around the midpoint where logit ~ 0.5
	// i.e. Load* = -b/a; if a~=0 we sample uniformly.
	target := space.Load.Min + 0.5*(space.Load.Max-space.Load.Min)
	if math.Abs(a) > 1e-6 {
		target = -b / a
	}
	out := make([]Experiment, 0, want)
	for i := 0; i < want; i++ {
		ex := samplePoint(rng, space, 1000+i)
		ex.ID = fmtID("sweep-refine", i)
		jitter := (rng.Float64() - 0.5) * (space.Load.Max - space.Load.Min) / 8
		ex.Load = clamp(target+jitter, space.Load.Min, space.Load.Max)
		out = append(out, ex)
	}
	return out
}

// Observed is a point plus whether the verdict was bad.
type Observed struct {
	Ex        Experiment
	VerdictBad bool
}

// fitLogistic1D does a tiny gradient descent for logistic regression on Load.
func fitLogistic1D(hist []Observed) (a, b float64) {
	a, b = 0, 0
	lr := 0.1
	for it := 0; it < 200; it++ {
		var da, db float64
		for _, h := range hist {
			z := a*h.Ex.Load + b
			p := 1 / (1 + math.Exp(-z))
			y := 0.0
			if h.VerdictBad {
				y = 1.0
			}
			da += (p - y) * h.Ex.Load
			db += (p - y)
		}
		a -= lr * da / float64(len(hist))
		b -= lr * db / float64(len(hist))
	}
	return a, b
}

// EdgeTrace bisects along one numeric trigger lever to find the minimal value
// that still yields the bad verdict.
//
// The caller provides a probe function that runs an Experiment and returns
// whether the verdict was bad, plus a "lever" accessor on Experiment.
//
// The result is the smallest value in [minV, maxV] producing badVerdict within
// `tol` of the true boundary.
func EdgeTrace(base Experiment, minV, maxV, tol float64, setLever func(*Experiment, float64), probe func(Experiment) bool) (float64, []Experiment) {
	runs := []Experiment{}
	// If bad at min, the whole range is bad; return min.
	exMin := base
	setLever(&exMin, minV)
	runs = append(runs, exMin)
	if probe(exMin) {
		return minV, runs
	}
	exMax := base
	setLever(&exMax, maxV)
	runs = append(runs, exMax)
	if !probe(exMax) {
		return maxV, runs
	}
	lo, hi := minV, maxV
	for hi-lo > tol {
		mid := (lo + hi) / 2
		ex := base
		setLever(&ex, mid)
		runs = append(runs, ex)
		if probe(ex) {
			hi = mid
		} else {
			lo = mid
		}
	}
	return hi, runs
}

// --- helpers ---

func newRng(seed int64) *rand.Rand {
	s1 := uint64(seed)
	s2 := s1 ^ uint64(0x9E3779B97F4A7C15)
	return rand.New(rand.NewPCG(s1, s2))
}

func samplePoint(rng *rand.Rand, s Space, idx int) Experiment {
	return Experiment{
		ID:            fmtID("rand", idx),
		Load:          s.Load.Min + rng.Float64()*(s.Load.Max-s.Load.Min),
		CapacityLoss:  pickInt(rng, s.CapacityLoss),
		CPUCores:      pickInt(rng, s.CPUCores),
		MemoryMB:      pickInt(rng, s.MemoryMB),
		DepLatencyMS:  s.DepLatencyMS.Min + rng.Float64()*(s.DepLatencyMS.Max-s.DepLatencyMS.Min),
		DepErrorsPct:  s.DepErrorsPct.Min + rng.Float64()*(s.DepErrorsPct.Max-s.DepErrorsPct.Min),
		TriggerDurS:   pickInt(rng, s.TriggerDurS),
		CacheFlush:    pickBool(rng, s.CacheFlush),
		RestartWave:   pickInt(rng, s.RestartWave),
		ClientRetries: pickInt(rng, s.ClientRetries),
		LBPolicy:      pickString(rng, s.LBPolicies),
	}
}

func permute(rng *rand.Rand, n int) []int {
	out := make([]int, n)
	for i := range out { out[i] = i }
	rng.Shuffle(n, func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

func pickInt(rng *rand.Rand, xs []int) int {
	if len(xs) == 0 { return 0 }
	return xs[rng.IntN(len(xs))]
}

func pickBool(rng *rand.Rand, xs []bool) bool {
	if len(xs) == 0 { return false }
	return xs[rng.IntN(len(xs))]
}

func pickString(rng *rand.Rand, xs []string) string {
	if len(xs) == 0 { return "" }
	return xs[rng.IntN(len(xs))]
}

func clamp(x, lo, hi float64) float64 {
	if x < lo { return lo }
	if x > hi { return hi }
	return x
}

func fmtID(prefix string, i int) string {
	return prefix + "-" + itoa(i)
}

func itoa(i int) string {
	if i == 0 { return "0" }
	var buf [20]byte
	n := len(buf)
	neg := false
	if i < 0 { neg = true; i = -i }
	for i > 0 {
		n--
		buf[n] = byte('0' + i%10)
		i /= 10
	}
	if neg { n--; buf[n] = '-' }
	return string(buf[n:])
}

// SortByLoad is a tiny helper for tests.
func SortByLoad(exps []Experiment) { sort.Slice(exps, func(i, j int) bool { return exps[i].Load < exps[j].Load }) }
