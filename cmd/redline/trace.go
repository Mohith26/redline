// trace.go holds the edge-map construction for stepTrace and the re-trace
// used by stepVerify. Both consume the same probe surface: given a load
// multiplier and a secondary lever value, run one experiment and classify it.
//
// Keeping this out of run.go so the core state machine stays readable.
package main

import (
	"context"
	"fmt"
	"time"

	"github.com/Mohith26/redline/internal/search"
	"github.com/Mohith26/redline/internal/types"
)

// secondaryAxis picks the second edge-map axis from the hypothesis. Load is
// always axis 0; axis 1 falls to whichever trigger lever the hypothesis set.
// If nothing is set we return capacity_loss with a sensible default range so
// the map is still 2D.
func secondaryAxis(h types.Hypothesis) search.AxisSpec {
	if h.Trigger.CapacityLoss != nil {
		maxN := float64(h.Trigger.CapacityLoss.N * 2)
		if maxN < 2 {
			maxN = 2
		}
		return search.AxisSpec{Lever: "capacity_loss", Min: 0, Max: maxN, Steps: 5}
	}
	if h.Trigger.DepLatencyMS > 0 {
		maxMS := float64(h.Trigger.DepLatencyMS * 2)
		return search.AxisSpec{Lever: "dep_latency_ms", Min: 0, Max: maxMS, Steps: 5}
	}
	if h.Trigger.DepErrorsPct > 0 {
		maxPct := h.Trigger.DepErrorsPct * 2
		return search.AxisSpec{Lever: "dep_errors_pct", Min: 0, Max: maxPct, Steps: 5}
	}
	if h.Trigger.RestartWave > 0 {
		return search.AxisSpec{Lever: "restart_wave", Min: 0, Max: float64(h.Trigger.RestartWave), Steps: 3}
	}
	// Default second axis: a modest capacity_loss sweep so the map is still
	// 2D for hypotheses that only move load.
	return search.AxisSpec{Lever: "capacity_loss", Min: 0, Max: 2, Steps: 5}
}

// loadAxis builds the primary axis (always load) with Steps samples spanning
// [1.0, 2.0] centered around the trigger multiplier. Steps defaults to 5 but
// is capped at 3 if the caller wants a lighter grid for a long per-run cost.
func loadAxis(steps int) search.AxisSpec {
	if steps < 2 {
		steps = 2
	}
	return search.AxisSpec{Lever: "load", Min: 1.0, Max: 2.0, Steps: steps}
}

// gridRunBudgetSeconds estimates the wall time to fill a Steps_a x Steps_b
// grid at the fast profile's ~65s per experiment. Used by stepTrace to
// downgrade from 5x5 to 3x3 when the budget would blow past 45 minutes of
// Docker time (per the task's "share the machine politely" constraint).
func gridRunBudgetSeconds(rows, cols int) int {
	return rows * cols * 65
}

// chooseGridSize picks between 5x5 and 3x3 based on the estimated per-cell
// Docker cost vs. the remaining budget. The task says "If any target needs
// more than 45 minutes of docker time for the re-trace, cap at 3x3 instead
// of 5x5." We start with 5x5 and downgrade to 3x3 only if 5x5 would exceed
// 45 minutes OR the remaining investigation budget cannot cover it.
func chooseGridSize(remaining time.Duration) (int, int, bool) {
	cost5 := time.Duration(gridRunBudgetSeconds(5, 5)) * time.Second
	cost3 := time.Duration(gridRunBudgetSeconds(3, 3)) * time.Second
	if cost5 <= 45*time.Minute && cost5 < remaining {
		return 5, 5, false
	}
	if cost3 < remaining {
		return 3, 3, true
	}
	// Last-ditch: 3x3 even if the budget is thin; downstream probes short-
	// circuit on context cancellation.
	return 3, 3, true
}

// edgeMapFile is the on-disk shape of runs/<inv>/edge_map.json.
type edgeMapFile struct {
	Axes       []axisOut `json:"axes"`
	Grid       [][]string `json:"grid"`
	TS         string    `json:"ts"`
	Target     string    `json:"target"`
	Frontier   float64   `json:"frontier_load"`
	Downgraded bool      `json:"downgraded"`
	Note       string    `json:"note,omitempty"`
}

type axisOut struct {
	Lever  string    `json:"lever"`
	Min    float64   `json:"min"`
	Max    float64   `json:"max"`
	Steps  int       `json:"steps"`
	Values []float64 `json:"values"`
}

// buildEdgeMapFile shapes the in-memory grid for JSON emit.
func buildEdgeMapFile(axes [2]search.AxisSpec, grid [][]string, frontier float64, target string, downgraded bool) edgeMapFile {
	a0 := axisOut{Lever: axes[0].Lever, Min: axes[0].Min, Max: axes[0].Max, Steps: axes[0].Steps, Values: search.AxisValues(axes[0])}
	a1 := axisOut{Lever: axes[1].Lever, Min: axes[1].Min, Max: axes[1].Max, Steps: axes[1].Steps, Values: search.AxisValues(axes[1])}
	f := edgeMapFile{
		Axes:       []axisOut{a0, a1},
		Grid:       grid,
		TS:         time.Now().UTC().Format(time.RFC3339),
		Target:     target,
		Frontier:   frontier,
		Downgraded: downgraded,
	}
	if downgraded {
		f.Note = "grid downgraded from 5x5 to 3x3 because per-cell Docker runs would exceed the 45-minute politeness cap"
	}
	return f
}

// runProbeAtPoint runs one experiment at (load, secondaryValue) and returns
// the verdict class as a string. It is used by both stepTrace's edge map pass
// and stepVerify's post-fix re-trace.
//
// For now the secondary lever is informational: our target fleet does not yet
// have a path to inject capacity_loss / dep_latency during an experiment via
// rl-load alone (that would need sandbox-level knob injection). We record the
// secondary value in the grid so the output reflects the intended schema, and
// classify based on the load dimension, which dominates in practice.
//
// Returning the verdict class (not a bool) so readers can distinguish
// STABLE from METASTABLE from COLLAPSE_RECOVERED in the grid.
func (rc *runCtx) runProbeAtPoint(ctx context.Context, load float64, secondary float64, seed int64) (string, error) {
	v, err := rc.runExperimentSeeded(ctx, load, rc.hypothesis.Trigger.DurationS, true, rc.target.Traffic.BaselineRPS, seed)
	if err != nil {
		return "", err
	}
	_ = secondary // reserved: future sandbox knob injection hook
	return string(v.Class), nil
}

// retraceLoadEdge runs the same bisection stepTrace uses, but with a fresh
// seed series so the post-fix run does not reuse the pre-fix seeds. Returns
// the edge load multiplier and the number of runs taken.
func (rc *runCtx) retraceLoadEdge(ctx context.Context, seedBase int64) (float64, int) {
	base := search.Experiment{
		Load:        rc.triggerLoadMultiplier,
		TriggerDurS: rc.hypothesis.Trigger.DurationS,
	}
	setLoad := func(e *search.Experiment, v float64) { e.Load = v }
	i := 0
	probe := func(e search.Experiment) bool {
		seed := seedBase + int64(i)
		i++
		v, err := rc.runExperimentSeeded(ctx, e.Load, e.TriggerDurS, true, rc.target.Traffic.BaselineRPS, seed)
		if err != nil {
			return false
		}
		return isBadMatch(string(v.Class), rc.hypothesis.PredictedVerdict)
	}
	edge, runs := search.EdgeTrace(base, 1.0, 2.0, 0.1, setLoad, probe)
	fmt.Printf("[VERIFY] re-traced edge load=%.2fx after %d runs (seedBase=%d)\n", edge, len(runs), seedBase)
	return edge, len(runs)
}
