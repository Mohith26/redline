// trace.go is TRACE and VERIFY (Sections 12.2 and 13).
//
// TRACE, only for a CONFIRMED (or CONFIRMED_UNEXPLAINED) finding:
//  1. Start at the confirming experiment (the effective hypothesis).
//  2. For each numeric trigger lever it sets (load surge, duration, capacity
//     loss, restart wave), bisect toward the benign end holding the others
//     fixed: 3 probes per lever, then one repeat at the final boundary.
//  3. The redline tuple is the minimal bad value per lever plus the fixed
//     environment; the safe neighbor is the largest benign value seen.
//  4. A 2D edge map over the two levers with the widest benign margin: every
//     cell applies BOTH lever values; bounds come from the lever range
//     (benign end to one escalation step past the confirming value). Cells
//     the deadline did not allow are "UNMEASURED", never guessed.
//
// VERIFY, only when the Fixer's patch applied and built:
//   - rerun the confirming experiment 3 times (accept needs 0 of 3 bad);
//   - baseline goodput and p99 come from the baseline windows of those runs
//     versus the baseline windows of the confirming runs before the fix;
//   - re-trace the most sensitive lever on the fixed fleet: probe one step
//     past the confirming value; the edge moved if that point is not bad.
package main

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/Mohith26/redline/internal/judge"
	"github.com/Mohith26/redline/internal/types"
)

// traceLever is one numeric trigger lever of a hypothesis.
type traceLever struct {
	Name    string  `json:"lever"`
	Benign  float64 `json:"benign_end"`
	Confirm float64 `json:"confirming_value"`
	Max     float64 `json:"range_max"`
	Integer bool    `json:"integer"`
}

func get(h types.Hypothesis, lever string) float64 {
	switch lever {
	case "load":
		if h.Trigger.Load < 1 {
			return 1
		}
		return h.Trigger.Load
	case "duration_s":
		return float64(h.Trigger.DurationS)
	case "capacity_loss":
		if h.Trigger.CapacityLoss == nil {
			return 0
		}
		return float64(h.Trigger.CapacityLoss.N)
	case "restart_wave":
		return float64(h.Trigger.RestartWave)
	}
	return 0
}

func set(h types.Hypothesis, lever string, v float64) types.Hypothesis {
	t := h.Trigger
	switch lever {
	case "load":
		t.Load = math.Round(v*100) / 100
	case "duration_s":
		t.DurationS = int(math.Round(v))
	case "capacity_loss":
		n := int(math.Round(v))
		if n <= 0 {
			t.CapacityLoss = nil
		} else {
			mode := "hang"
			if h.Trigger.CapacityLoss != nil {
				mode = h.Trigger.CapacityLoss.Mode
			}
			t.CapacityLoss = &types.CapacityLoss{N: n, Mode: mode}
		}
	case "restart_wave":
		t.RestartWave = int(math.Round(v))
	}
	h.Trigger = t
	return h
}

// traceLevers lists the numeric trigger levers worth tracing, load first.
func (rc *runCtx) traceLevers(h types.Hypothesis) []traceLever {
	var out []traceLever
	if get(h, "load") > 1.0 {
		out = append(out, traceLever{Name: "load", Benign: 1.0, Confirm: get(h, "load"), Max: 4})
	}
	if d := get(h, "duration_s"); d > 5 {
		out = append(out, traceLever{Name: "duration_s", Benign: 5, Confirm: d, Max: 120, Integer: true})
	}
	if n := get(h, "capacity_loss"); n > 0 {
		out = append(out, traceLever{Name: "capacity_loss", Benign: 0, Confirm: n, Max: float64(rc.entryReplicas() - 1), Integer: true})
	}
	if k := get(h, "restart_wave"); k > 0 {
		out = append(out, traceLever{Name: "restart_wave", Benign: 0, Confirm: k, Max: float64(rc.entryReplicas()), Integer: true})
	}
	return out
}

type leverEdge struct {
	traceLever
	Edge       float64 `json:"edge"` // minimal value that still gave the bad verdict
	SafeNeigh  float64 `json:"safe_neighbor"`
	Margin     float64 `json:"margin"` // (confirm-edge)/(confirm-benign): share of the range not needed
	Runs       int     `json:"runs"`
	BoundaryOK bool    `json:"boundary_repeat_bad"`
}

func (rc *runCtx) bad(ctx context.Context, h types.Hypothesis, kind string, seed int64) (bool, judge.Class, error) {
	t, err := rc.runTrial(ctx, h, kind, true, seed)
	if err != nil {
		return false, "", err
	}
	return isBadFor(t.Verdict.Class, h.PredictedVerdict), t.Verdict.Class, nil
}

func (rc *runCtx) stepTrace(ctx context.Context) error {
	if rc.finding == nil {
		fmt.Println("[TRACE] skipped: no confirmed finding")
		return rc.putArtifact(ctx, "edge_trace.json", map[string]any{"skipped": true, "reason": "no confirmed finding"})
	}
	if rc.detectOnly {
		fmt.Println("[TRACE] skipped: --detect-only")
		return rc.putArtifact(ctx, "edge_trace.json", map[string]any{"skipped": true, "reason": "--detect-only"})
	}
	h := rc.finding.Effective
	seed := int64(100)
	var edges []leverEdge
	tuple := map[string]any{}
	safe := map[string]any{}
	for _, tl := range rc.traceLevers(h) {
		le := leverEdge{traceLever: tl, Edge: tl.Confirm, SafeNeigh: tl.Benign}
		lo, hi := tl.Benign, tl.Confirm
		for i := 0; i < 3 && ctx.Err() == nil; i++ {
			mid := (lo + hi) / 2
			if tl.Integer {
				mid = math.Floor(mid)
				if mid <= lo || mid >= hi {
					break
				}
			}
			isBad, cls, err := rc.bad(ctx, set(h, tl.Name, mid), "trace", seed)
			seed++
			le.Runs++
			if err != nil {
				return err
			}
			fmt.Printf("[TRACE] %s=%.2f -> %s\n", tl.Name, mid, cls)
			if isBad {
				hi = mid
			} else {
				lo = mid
			}
		}
		le.Edge, le.SafeNeigh = hi, lo
		if hi != tl.Confirm {
			// Section 12.2: the decisive boundary point is repeated.
			isBad, _, err := rc.bad(ctx, set(h, tl.Name, hi), "trace", seed)
			seed++
			le.Runs++
			if err != nil {
				return err
			}
			le.BoundaryOK = isBad
			if !isBad {
				// Boundary did not repeat: report the confirming value as the edge.
				le.Edge = tl.Confirm
			}
		} else {
			le.BoundaryOK = true
		}
		if tl.Confirm > tl.Benign {
			le.Margin = (tl.Confirm - le.Edge) / (tl.Confirm - tl.Benign)
		}
		edges = append(edges, le)
		tuple[tl.Name] = le.Edge
		safe[tl.Name] = le.SafeNeigh
	}
	if len(h.Env.CPUCores) > 0 {
		tuple["cpu_cores"] = maxInt(h.Env.CPUCores)
	}
	if h.Env.ClientRetry != nil {
		tuple["client_retry_max"] = h.Env.ClientRetry.Max
	} else {
		tuple["client_retry_max"] = rc.target.Traffic.ClientRetry.Max
	}
	if h.Trigger.CacheFlush {
		tuple["cache_flush"] = true
	}
	rc.edges = edges
	rc.tuple = tuple
	rc.safeNeighbor = safe
	if len(edges) > 0 {
		rc.edgeMinLoad = edges[0].Edge
	}
	if err := rc.putArtifact(ctx, "edge_trace.json", map[string]any{
		"hypothesis_id": h.ID, "levers": edges, "redline_tuple": tuple, "safe_neighbor": safe,
	}); err != nil {
		return err
	}
	return rc.edgeMap(ctx, h, edges)
}

// edgeMap fills the 2D grid. Grid size: 5x5 on the standard profile, 3x3 on
// fast (each cell is a full trial).
func (rc *runCtx) edgeMap(ctx context.Context, h types.Hypothesis, edges []leverEdge) error {
	levs := append([]leverEdge(nil), edges...)
	sort.SliceStable(levs, func(i, j int) bool { return levs[i].Margin > levs[j].Margin })
	var axes []traceLever
	for _, l := range levs {
		if len(axes) < 2 {
			axes = append(axes, l.traceLever)
		}
	}
	if len(axes) < 2 {
		// One numeric lever only: duration is always meaningful as the 2nd axis.
		for _, cand := range []traceLever{
			{Name: "duration_s", Benign: 5, Confirm: get(h, "duration_s"), Max: 120, Integer: true},
			{Name: "load", Benign: 1, Confirm: get(h, "load"), Max: 4},
		} {
			if len(axes) < 2 && (len(axes) == 0 || axes[0].Name != cand.Name) {
				if cand.Confirm <= cand.Benign {
					cand.Confirm = cand.Benign * 2
					if cand.Name == "load" {
						cand.Confirm = 1.5
					}
				}
				axes = append(axes, cand)
			}
		}
	}
	steps := 5
	if rc.profile == "fast" {
		steps = 3
	}
	vals := func(tl traceLever) []float64 {
		hi := math.Min(tl.Max, tl.Confirm*1.25)
		if hi <= tl.Benign {
			hi = tl.Confirm
		}
		out := make([]float64, steps)
		for i := range out {
			v := tl.Benign + (hi-tl.Benign)*float64(i)/float64(steps-1)
			if tl.Integer {
				v = math.Round(v)
			}
			out[i] = math.Round(v*100) / 100
		}
		return out
	}
	av, bv := vals(axes[0]), vals(axes[1])
	grid := make([][]string, steps)
	runIDs := make([][]string, steps)
	measured := 0
	seed := int64(300)
	deadline, hasDL := ctx.Deadline()
	for i := range grid {
		grid[i] = make([]string, steps)
		runIDs[i] = make([]string, steps)
		for j := range grid[i] {
			grid[i][j] = "UNMEASURED"
			// Leave room for FIX and VERIFY (about 6 trials) before the deadline.
			if hasDL && time.Until(deadline) < 12*time.Minute {
				continue
			}
			if ctx.Err() != nil {
				continue
			}
			cell := set(set(h, axes[0].Name, av[i]), axes[1].Name, bv[j])
			t, err := rc.runTrial(ctx, cell, "edgemap", true, seed)
			seed++
			if err != nil {
				grid[i][j] = "ERROR"
				continue
			}
			grid[i][j] = string(t.Verdict.Class)
			runIDs[i][j] = fmt.Sprintf("%s/trial/%d", rc.invID, t.N)
			measured++
		}
	}
	// Frontier: for each row, the first column whose verdict is bad.
	frontier := make([]any, steps)
	for i := range grid {
		frontier[i] = nil
		for j := range grid[i] {
			if isBadFor(judge.Class(grid[i][j]), h.PredictedVerdict) {
				frontier[i] = bv[j]
				break
			}
		}
	}
	doc := map[string]any{
		"axes": []map[string]any{
			{"lever": axes[0].Name, "min": av[0], "max": av[steps-1], "steps": steps, "values": av},
			{"lever": axes[1].Name, "min": bv[0], "max": bv[steps-1], "steps": steps, "values": bv},
		},
		"grid":           grid,
		"run_ids":        runIDs,
		"ts":             time.Now().UTC().Format(time.RFC3339),
		"target":         rc.targetName,
		"frontier_load":  rc.edgeMinLoad,
		"frontier":       frontier,
		"frontier_axis":  axes[1].Name,
		"cells_measured": measured,
		"cells_total":    steps * steps,
		"profile":        rc.profile,
		"hypothesis_id":  h.ID,
		"note":           "each cell is one trial with both lever values applied; UNMEASURED cells were not run (deadline)",
	}
	rc.edgeMapPath = rc.runsDir + "/edge_map.json"
	rc.edgeMapGridRows, rc.edgeMapGridCols = steps, steps
	fmt.Printf("[TRACE] edge map %dx%d over [%s, %s], %d cells measured\n", steps, steps, axes[0].Name, axes[1].Name, measured)
	return rc.putArtifactAt(ctx, "edge_map.json", doc)
}

func maxInt(xs []int) int {
	m := 0
	for _, x := range xs {
		if x > m {
			m = x
		}
	}
	return m
}

// -------- VERIFY --------

type verifyRecord struct {
	Accepted            bool               `json:"accepted"`
	Reason              string             `json:"reason"`
	FixStatus           string             `json:"fix_status"`
	BadRepeats          int                `json:"bad_repeats"`
	Repeats             int                `json:"repeats"`
	Trials              []int              `json:"trials,omitempty"`
	Before              map[string]float64 `json:"before,omitempty"`
	After               map[string]float64 `json:"after,omitempty"`
	RetraceLever        string             `json:"retrace_lever,omitempty"`
	RetraceProbe        float64            `json:"retrace_probe,omitempty"`
	RetraceVerdict      string             `json:"retrace_verdict,omitempty"`
	EdgeBefore          float64            `json:"edge_before,omitempty"`
	EdgeAfterLowerBound float64            `json:"edge_after_lower_bound,omitempty"`
	EdgeMoved           bool               `json:"edge_moved"`
}

func (rc *runCtx) stepVerify(ctx context.Context) error {
	vr := rc.verify(ctx)
	rc.verifyRec = vr
	rc.verifyAccepted = vr.Accepted
	rc.verifyReason = vr.Reason
	fmt.Printf("[VERIFY] accepted=%v reason=%s\n", vr.Accepted, vr.Reason)
	return rc.putArtifact(ctx, "verify.json", vr)
}

func (rc *runCtx) verify(ctx context.Context) verifyRecord {
	if rc.finding == nil {
		return verifyRecord{Reason: "no confirmed finding", FixStatus: "skipped"}
	}
	if rc.detectOnly {
		return verifyRecord{Reason: "--detect-only", FixStatus: "skipped"}
	}
	if !rc.fixApplied {
		st := "none"
		if rc.fixRec.Status != "" {
			st = rc.fixRec.Status
		}
		return verifyRecord{Reason: "no fix applied (" + st + "): " + rc.fixRec.Reason, FixStatus: st}
	}
	h := rc.finding.Effective
	vr := verifyRecord{FixStatus: "applied", Repeats: 3}
	var g0s, p0s []float64
	for i := 0; i < 3; i++ {
		t, err := rc.runTrial(ctx, h, "verify_trigger", true, int64(201+i))
		if err != nil {
			vr.Reason = "verify run failed: " + err.Error()
			return vr
		}
		vr.Trials = append(vr.Trials, t.N)
		g0s = append(g0s, t.Verdict.Metrics.G0)
		p0s = append(p0s, t.Verdict.Metrics.P0MS)
		if isBadFor(t.Verdict.Class, h.PredictedVerdict) {
			vr.BadRepeats++
			break // one bad repeat already rejects
		}
	}
	// Before: the baseline windows of the confirming trials.
	var bg, bp []float64
	lvl := rc.finding.Own
	if rc.finding.ConfirmedAt == "escalation" && rc.finding.Escalation != nil {
		lvl = *rc.finding.Escalation
	}
	for _, t := range rc.trials {
		for _, n := range lvl.Trials {
			if t.N == n && t.Verdict.Class != judge.Inconclusive {
				bg = append(bg, t.Verdict.Metrics.G0)
				bp = append(bp, t.Verdict.Metrics.P0MS)
			}
		}
	}
	vr.Before = map[string]float64{"baseline_goodput": median(bg), "baseline_p99_ms": median(bp)}
	vr.After = map[string]float64{"baseline_goodput": median(g0s), "baseline_p99_ms": median(p0s)}
	if vr.BadRepeats > 0 {
		vr.Reason = fmt.Sprintf("bad verdict still in %d of %d repeats", vr.BadRepeats, len(vr.Trials))
		return vr
	}
	// Re-trace on the most sensitive lever: one step past the confirming value.
	if len(rc.edges) > 0 {
		e := rc.edges[0]
		step := (e.Confirm - e.Benign) / 4
		if e.Integer && step < 1 {
			step = 1
		}
		probe := math.Min(e.Max, e.Confirm+step)
		vr.RetraceLever, vr.RetraceProbe, vr.EdgeBefore = e.Name, probe, e.Edge
		if probe > e.Confirm {
			t, err := rc.runTrial(ctx, set(h, e.Name, probe), "verify_retrace", true, 250)
			if err == nil {
				vr.Trials = append(vr.Trials, t.N)
				vr.RetraceVerdict = string(t.Verdict.Class)
				if !isBadFor(t.Verdict.Class, h.PredictedVerdict) {
					vr.EdgeAfterLowerBound = probe
				} else {
					vr.EdgeAfterLowerBound = e.Confirm
				}
			}
		} else {
			vr.EdgeAfterLowerBound = e.Confirm
		}
		// The 0/3 result at the confirming value already places the new edge
		// above it; moved means at least one bisection step past the old edge.
		vr.EdgeMoved = vr.EdgeAfterLowerBound >= e.Edge+step-1e-9
	}
	gReg := 0.0
	if vr.Before["baseline_goodput"] > 0 {
		gReg = (vr.Before["baseline_goodput"] - vr.After["baseline_goodput"]) / vr.Before["baseline_goodput"]
	}
	pReg := 0.0
	if vr.Before["baseline_p99_ms"] > 0 {
		pReg = (vr.After["baseline_p99_ms"] - vr.Before["baseline_p99_ms"]) / vr.Before["baseline_p99_ms"]
	}
	switch {
	case gReg > 0.02:
		vr.Reason = fmt.Sprintf("baseline goodput regressed by %.1f%% (limit 2%%)", gReg*100)
	case pReg > 0.10:
		vr.Reason = fmt.Sprintf("baseline p99 regressed by %.1f%% (limit 10%%)", pReg*100)
	case !vr.EdgeMoved:
		vr.Reason = "edge did not move by one step toward harsher conditions"
	default:
		vr.Accepted = true
		vr.Reason = fmt.Sprintf("0 of %d bad after fix; baseline goodput change %.1f%%, p99 change %+.1f%%; %s edge now above %.2f (was %.2f)",
			vr.Repeats, -gReg*100, pReg*100, vr.RetraceLever, vr.EdgeAfterLowerBound, vr.EdgeBefore)
	}
	return vr
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	c := append([]float64(nil), xs...)
	sort.Float64s(c)
	return c[len(c)/2]
}
