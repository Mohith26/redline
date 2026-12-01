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
	"os"
	"sort"
	"strconv"
	"time"

	"github.com/Mohith26/redline/internal/fixer"
	"github.com/Mohith26/redline/internal/judge"
	"github.com/Mohith26/redline/internal/search"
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
			// Section 12.2: the decisive boundary point is held to the
			// Section 8.3 rule: bad in at least 2 of 3 repeats (the bisection
			// run counts as the first).
			badN, okN := 1, 0
			for badN < 2 && okN < 2 && ctx.Err() == nil {
				isBad, _, err := rc.bad(ctx, set(h, tl.Name, hi), "trace", seed)
				seed++
				le.Runs++
				if err != nil {
					return err
				}
				if isBad {
					badN++
				} else {
					okN++
				}
			}
			le.BoundaryOK = badN >= 2
			if !le.BoundaryOK {
				// Boundary did not reproduce 2 of 3: report the confirming value as the edge.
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
	// Section 12.2 step 4: 5 x 5 on every profile. Cells that would not
	// leave room for FIX and VERIFY before the deadline are left UNMEASURED
	// and reported as such.
	steps := 5
	if v, err := strconv.Atoi(os.Getenv("REDLINE_EDGEMAP_STEPS")); err == nil && v >= 2 && v <= 9 {
		steps = v // smaller grids only when the time budget forces it; recorded below
	}
	span := func(tl traceLever) search.AxisSpec {
		hi := math.Min(tl.Max, tl.Confirm*1.25)
		if hi <= tl.Benign {
			hi = tl.Confirm
		}
		return search.AxisSpec{Lever: tl.Name, Min: tl.Benign, Max: hi, Steps: steps}
	}
	round := func(tl traceLever, v float64) float64 {
		if tl.Integer {
			v = math.Round(v)
		}
		return math.Round(v*100) / 100
	}
	axA, axB := span(axes[0]), span(axes[1])
	var av, bv []float64
	for _, v := range search.AxisValues(axA) {
		av = append(av, round(axes[0], v))
	}
	for _, v := range search.AxisValues(axB) {
		bv = append(bv, round(axes[1], v))
	}
	runIDs := make([][]string, steps)
	for i := range runIDs {
		runIDs[i] = make([]string, steps)
	}
	measured := 0
	seed := int64(300)
	deadline, hasDL := ctx.Deadline()
	cellN := 0
	grid := search.EdgeMap2D([2]search.AxisSpec{axA, axB}, func(a, b float64) string {
		i, j := cellN/steps, cellN%steps
		cellN++
		_, _ = a, b // values come from av/bv, rounded for integer levers
		// Leave room for FIX and VERIFY (about 6 trials) before the deadline.
		if hasDL && time.Until(deadline) < 15*time.Minute || ctx.Err() != nil {
			return "UNMEASURED"
		}
		cell := set(set(h, axes[0].Name, av[i]), axes[1].Name, bv[j])
		t, err := rc.runTrial(ctx, cell, "edgemap", true, seed)
		seed++
		if err != nil {
			return "ERROR"
		}
		runIDs[i][j] = fmt.Sprintf("%s/trial/%d", rc.invID, t.N)
		measured++
		return string(t.Verdict.Class)
	})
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
		"grid_steps":     steps,
		"note":           fmt.Sprintf("%dx%d grid (default 5x5; smaller only via REDLINE_EDGEMAP_STEPS for time); each cell is one trial with both lever values applied; UNMEASURED cells were not run (investigation deadline)", steps, steps),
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
		if t.Verdict.Class == judge.Inconclusive {
			vr.Reason = fmt.Sprintf("verify repeat %d was INCONCLUSIVE (measurement not trustworthy); fix not accepted", i+1)
			return vr
		}
		if verifyBad(t.Verdict.Class, h.PredictedVerdict) {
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
	// Re-trace along the most sensitive lever (the one with the largest
	// margin: the smallest share of its range already tips the service), up
	// to two steps past the confirming value on the fixed fleet.
	ev := fixer.Evidence{BadRepeats: vr.BadRepeats, Repeats: len(vr.Trials),
		BeforeGoodput: vr.Before["baseline_goodput"], AfterGoodput: vr.After["baseline_goodput"],
		BeforeP99MS: vr.Before["baseline_p99_ms"], AfterP99MS: vr.After["baseline_p99_ms"]}
	if e, ok := mostSensitive(rc.edges); ok {
		step := (e.Confirm - e.Benign) / 4
		if e.Integer && step < 1 {
			step = 1
		}
		vr.RetraceLever, vr.EdgeBefore = e.Name, e.Edge
		vr.EdgeAfterLowerBound = e.Confirm // 0 of 3 bad at the confirming value
		for k := 1; k <= 2; k++ {
			probe := math.Min(e.Max, e.Confirm+float64(k)*step)
			if probe <= vr.EdgeAfterLowerBound {
				break
			}
			t, err := rc.runTrial(ctx, set(h, e.Name, probe), "verify_retrace", true, int64(250+k))
			if err != nil {
				break
			}
			vr.Trials = append(vr.Trials, t.N)
			vr.RetraceProbe, vr.RetraceVerdict = probe, string(t.Verdict.Class)
			if t.Verdict.Class == judge.Inconclusive || verifyBad(t.Verdict.Class, h.PredictedVerdict) {
				break
			}
			vr.EdgeAfterLowerBound = probe
		}
		ev.EdgeMeasured, ev.EdgeBefore, ev.EdgeAfterLower, ev.EdgeStep = true, e.Edge, vr.EdgeAfterLowerBound, step
		vr.EdgeMoved = vr.EdgeAfterLowerBound >= e.Edge+step-1e-9
	}
	ev.Repeats = vr.Repeats
	vr.Accepted, vr.Reason = fixer.Decide(ev, fixer.DefaultLimits())
	return vr
}

// verifyBad is stricter than the TEST match: after a fix, the service must
// not fail at all at the confirming trigger, so any failure class (collapse,
// crash loop, metastable) counts, not only the predicted one. A fix that
// turns a metastable failure into a crash loop is not a fix.
func verifyBad(got judge.Class, predicted string) bool {
	return isBadFor(got, predicted) || got == judge.CollapseRecovered || got == judge.CrashLoop || judge.IsMetastable(got)
}

// mostSensitive returns the traced lever with the largest margin.
func mostSensitive(edges []leverEdge) (leverEdge, bool) {
	if len(edges) == 0 {
		return leverEdge{}, false
	}
	best := edges[0]
	for _, e := range edges[1:] {
		if e.Margin > best.Margin {
			best = e
		}
	}
	return best, true
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	c := append([]float64(nil), xs...)
	sort.Float64s(c)
	return c[len(c)/2]
}
