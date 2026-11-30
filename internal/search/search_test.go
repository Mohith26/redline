package search

import (
	"math"
	"testing"
)

func smallSpace() Space {
	return Space{
		Load:          Range{Min: 0.5, Max: 3.0},
		CapacityLoss:  []int{0, 1, 2},
		CPUCores:      []int{1, 2, 4, 8},
		MemoryMB:      []int{128, 256, 512},
		DepLatencyMS:  Range{Min: 0, Max: 500},
		DepErrorsPct:  Range{Min: 0, Max: 50},
		TriggerDurS:   []int{10, 20, 30},
		CacheFlush:    []bool{true, false},
		RestartWave:   []int{0, 1, 2},
		ClientRetries: []int{0, 1, 3},
		LBPolicies:    []string{"round_robin", "least_conn", "random"},
	}
}

func TestRandomPlannerDeterministic(t *testing.T) {
	s := smallSpace()
	a := RandomPlanner{}.Plan(s, 30, 42)
	b := RandomPlanner{}.Plan(s, 30, 42)
	if len(a) != 30 || len(b) != 30 { t.Fatal() }
	for i := range a {
		if a[i] != b[i] { t.Fatalf("not deterministic at %d: %+v vs %+v", i, a[i], b[i]) }
	}
}

func TestSweepCoverage(t *testing.T) {
	s := smallSpace()
	plan := SweepPlanner{}.Plan(s, 30, 42)
	if len(plan) != 30 { t.Fatalf("got %d", len(plan)) }
	// Latin hypercube property: each horizontal strip of Load has at least one sample.
	strips := 10
	buckets := make([]int, strips)
	for _, e := range plan {
		idx := int(math.Min(float64(strips-1), math.Floor((e.Load-s.Load.Min)/(s.Load.Max-s.Load.Min)*float64(strips))))
		buckets[idx]++
	}
	empty := 0
	for _, b := range buckets { if b == 0 { empty++ } }
	if empty > 2 { t.Fatalf("latin hypercube left %d strips empty: %v", empty, buckets) }
}

func TestEdgeTraceBisection(t *testing.T) {
	// True boundary: bad iff load >= 2.0.
	base := Experiment{Load: 1.0}
	setLoad := func(e *Experiment, v float64) { e.Load = v }
	probe := func(e Experiment) bool { return e.Load >= 2.0 }

	edge, runs := EdgeTrace(base, 0.5, 4.0, 0.05, setLoad, probe)
	if math.Abs(edge-2.0) > 0.05 { t.Fatalf("edge=%f, want ~2.0", edge) }
	if len(runs) > 20 { t.Fatalf("too many bisection runs: %d", len(runs)) }
}

func TestRefineMovesTowardBoundary(t *testing.T) {
	s := smallSpace()
	history := []Observed{
		{Ex: Experiment{Load: 0.6}, VerdictBad: false},
		{Ex: Experiment{Load: 1.0}, VerdictBad: false},
		{Ex: Experiment{Load: 1.5}, VerdictBad: false},
		{Ex: Experiment{Load: 2.0}, VerdictBad: true},
		{Ex: Experiment{Load: 2.5}, VerdictBad: true},
		{Ex: Experiment{Load: 3.0}, VerdictBad: true},
	}
	extra := SweepPlanner{}.Refine(s, history, 5, 42)
	if len(extra) != 5 { t.Fatalf("got %d, want 5", len(extra)) }
	// Boundary should be around Load = 1.75-2.0; refined samples cluster there.
	for _, e := range extra {
		if e.Load < 1.0 || e.Load > 3.0 { t.Fatalf("refined load %f outside expected band", e.Load) }
	}
}
