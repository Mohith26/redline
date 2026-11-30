// checkengine.go runs `redline check` scenarios that carry the confirmed
// hypothesis (written by `redline run --export-scenarios`) through the same
// trial engine `redline run` uses: the Section 7.2 fleet from target.yaml,
// every environment and trigger lever of the hypothesis, and the judge.
// Scenarios without a hypothesis keep the load-only path in check.go.
//
// Each scenario gets one fast-profile repro trial at the recorded trigger,
// and one edge probe with the recorded edge lever set 15% below the recorded
// redline (integer levers round down). The check fails if the repro verdict
// is worse than recorded or INCONCLUSIVE, or if the edge probe gives the
// predicted bad verdict (or any collapse).
package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/Mohith26/redline/internal/judge"
	"github.com/Mohith26/redline/internal/types"
)

// scenarioEdge is one traced lever edge in a scenario.
type scenarioEdge struct {
	Lever string  `json:"lever"`
	Edge  float64 `json:"edge"`
}

// engineTrialFn runs hypothesis h once against the scenario's target and
// returns the verdict. Tests swap it.
type engineTrialFn func(ctx context.Context, e scenarioEntry, h types.Hypothesis, kind string, th judge.Thresholds) (judge.Verdict, error)

// integerLever reports whether a traced lever takes integer values.
func integerLever(l string) bool {
	return l == "duration_s" || l == "capacity_loss" || l == "restart_wave"
}

// engineLevers are the levers trace.go can set on a hypothesis.
var engineLevers = map[string]bool{"load": true, "duration_s": true, "capacity_loss": true, "restart_wave": true}

func checkScenarioEngine(ctx context.Context, e scenarioEntry, th judge.Thresholds, run engineTrialFn) []checkRow {
	h := *e.Hypothesis
	var rows []checkRow
	rep := checkRow{Scenario: e.Name, Kind: "repro", Setting: triggerString(h), Recorded: e.ExpectVerdict}
	recSev := verdictSeverity(e.ExpectVerdict)
	if recSev < 0 {
		rep.Note = fmt.Sprintf("recorded verdict %q is not a valid verdict class", e.ExpectVerdict)
	} else if v, err := run(ctx, e, h, "check_repro", th); err != nil {
		rep.Now, rep.Note = "error", err.Error()
	} else {
		rep.Now = string(v.Class)
		nowSev := verdictSeverity(string(v.Class))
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

	edge := checkRow{Scenario: e.Name, Kind: "edge"}
	switch {
	case e.EdgeLever == "" || e.EdgeRedline <= 0:
		edge.Note = "no edge probe recorded (edge_lever, edge_redline)"
	case !engineLevers[e.EdgeLever]:
		edge.Note = fmt.Sprintf("probed lever %q is not supported (supported: load, duration_s, capacity_loss, restart_wave)", e.EdgeLever)
	default:
		probe := e.EdgeRedline * (1 - edgeProbeMargin)
		if integerLever(e.EdgeLever) {
			probe = math.Floor(probe)
		}
		hp := set(h, e.EdgeLever, probe)
		hp.ID = h.ID + "_edgeprobe"
		edge.Setting = fmt.Sprintf("%s=%g (redline %g - 15%%)", e.EdgeLever, probe, e.EdgeRedline)
		edge.Recorded = fmt.Sprintf("bad at %s>=%g", e.EdgeLever, e.EdgeRedline)
		v, err := run(ctx, e, hp, "check_edge", th)
		if err != nil {
			edge.Now, edge.Note = "error", err.Error()
			break
		}
		edge.Now = string(v.Class)
		switch {
		case v.Class == judge.Inconclusive:
			edge.Note = "edge probe INCONCLUSIVE (" + v.Reason + ")"
		case isCollapse(v.Class) || isBadFor(v.Class, h.PredictedVerdict):
			edge.Note = "bad more than 15% below the recorded redline"
		default:
			edge.OK = true
		}
	}
	return append(rows, edge)
}

func triggerString(h types.Hypothesis) string {
	s := fmt.Sprintf("load=%gx T=%ds", get(h, "load"), h.Trigger.DurationS)
	if n := get(h, "capacity_loss"); n > 0 {
		s += fmt.Sprintf(" capacity_loss=%g", n)
	}
	if k := get(h, "restart_wave"); k > 0 {
		s += fmt.Sprintf(" restart_wave=%g", k)
	}
	return s
}

// engineSessions keeps one investigation-style fleet per target_dir.
type engineSessions struct {
	rcs map[string]*runCtx
}

func (es *engineSessions) closeAll() {
	for _, rc := range es.rcs {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		rc.cleanup(ctx)
		cancel()
		rc.close()
		os.RemoveAll(filepath.Dir(rc.runsDir))
	}
}

// trial builds (once per target_dir) a sandboxed fleet exactly as `redline
// run` does, then runs one fast-profile trial of h on it.
func (es *engineSessions) trial(ctx context.Context, e scenarioEntry, h types.Hypothesis, kind string, th judge.Thresholds) (judge.Verdict, error) {
	if e.TargetDir == "" {
		return judge.Verdict{}, fmt.Errorf("scenario %s has a hypothesis but no target_dir", e.Name)
	}
	if es.rcs == nil {
		es.rcs = map[string]*runCtx{}
	}
	rc, ok := es.rcs[e.TargetDir]
	if !ok {
		tmp, err := os.MkdirTemp("", "rl-check-runs-")
		if err != nil {
			return judge.Verdict{}, err
		}
		rc, err = newRunCtx(ctx, e.TargetDir, "fast", "none", "", tmp)
		if err != nil {
			return judge.Verdict{}, err
		}
		rc.method, rc.seed, rc.runBudget, rc.startedAt = "check", 1, 1<<20, time.Now()
		if e.Replicas > 0 {
			rc.target.Replicas = e.Replicas
		}
		rc.thresholds, rc.thresholdsSrc = th, "redline check"
		es.rcs[e.TargetDir] = rc
		fmt.Fprintf(os.Stderr, "redline check: bringing up %s (replicas=%d) as %s\n", e.TargetDir, rc.target.Replicas, rc.invID)
		if err := rc.stepBuild(ctx); err != nil {
			return judge.Verdict{}, err
		}
		if err := rc.stepFleetUp(ctx); err != nil {
			return judge.Verdict{}, err
		}
	}
	rc.thresholds = th
	t, err := rc.runTrial(ctx, h, kind, true, 11)
	if err != nil {
		return judge.Verdict{}, err
	}
	return t.Verdict, nil
}

// enrichScenarios adds what the engine-backed check needs to the scenarios
// file REPORT wrote: the confirming hypothesis, the fleet size, every traced
// lever edge, and, when VERIFY accepted a fix, a second scenario for the
// fixed worktree (expected verdict from the verify trials, edge at the
// fixed fleet's measured lower bound). Reverting the fix makes that second
// scenario fail.
func (rc *runCtx) enrichScenarios() error {
	if rc.exportScenarios == "" || rc.finding == nil {
		return nil
	}
	sf, err := loadScenarios(rc.exportScenarios)
	if err != nil {
		return err
	}
	h := rc.finding.Effective
	var edges []scenarioEdge
	for _, le := range rc.edges {
		edges = append(edges, scenarioEdge{Lever: le.Name, Edge: le.Edge})
	}
	base := sf.Scenarios[0]
	base.Hypothesis = &h
	base.Replicas = rc.target.Replicas
	base.Edges = edges
	if base.EdgeLever == "" && len(edges) > 0 {
		base.EdgeLever, base.EdgeRedline = edges[0].Lever, edges[0].Edge
	}
	out := []scenarioEntry{base}
	if rc.fixApplied && rc.verifyRec.Accepted && rc.worktree != "" {
		wt, _ := filepath.Abs(rc.worktree)
		fx := base
		fx.Name = base.Name + "_fixed"
		fx.TargetDir = wt
		fx.Edges = nil
		worst := ""
		for _, t := range rc.trials {
			for _, n := range rc.verifyRec.Trials {
				if t.N == n && (worst == "" || verdictSeverity(string(t.Verdict.Class)) > verdictSeverity(worst)) {
					worst = string(t.Verdict.Class)
				}
			}
		}
		if worst == "" {
			worst = string(judge.Stable)
		}
		fx.ExpectVerdict = worst
		fx.EdgeLever, fx.EdgeRedline = "", 0
		if rc.verifyRec.RetraceLever != "" && rc.verifyRec.EdgeAfterLowerBound > 0 {
			fx.EdgeLever, fx.EdgeRedline = rc.verifyRec.RetraceLever, rc.verifyRec.EdgeAfterLowerBound
		}
		out = append(out, fx)
	}
	sf.Scenarios = out
	return writeJSON(rc.exportScenarios, sf)
}
