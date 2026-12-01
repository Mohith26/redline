// stages.go holds BASELINE, SUSPECT, PLAN, TEST and REPORT.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Mohith26/redline/internal/agents"
	"github.com/Mohith26/redline/internal/judge"
	"github.com/Mohith26/redline/internal/levers"
	"github.com/Mohith26/redline/internal/llm"
	"github.com/Mohith26/redline/internal/replay"
	"github.com/Mohith26/redline/internal/report"
	"github.com/Mohith26/redline/internal/sandbox"
	"github.com/Mohith26/redline/internal/types"
)

type sandboxContainer = sandbox.Container

// modelCall records one agent call, including failures (Section 0A.8: a
// method's result counts only if the model actually ran).
type modelCall struct {
	Role       string `json:"role"`
	OK         bool   `json:"ok"`
	Error      string `json:"error,omitempty"`
	Hypothesis string `json:"hypothesis_id,omitempty"`
	Class      string `json:"class,omitempty"`
	Dropped    string `json:"dropped,omitempty"`
	SchemaOK   bool   `json:"schema_ok"`
	CitationOK bool   `json:"citation_ok"`
	// CitationExact: every quote was within 3 lines of its cited line as
	// emitted; CitationRepaired: how many line numbers were corrected to the
	// unique line holding the quote (CitationOK then means valid after repair).
	CitationExact    bool   `json:"citation_exact"`
	CitationRepaired int    `json:"citation_repaired,omitempty"`
	Raw              string `json:"raw_tail,omitempty"`    // tail of a rejected output, for diagnosis
	Recorded         string `json:"recorded_at,omitempty"` // set when replayed from the hypotheses cache
}

// putArtifactAt is putArtifact for documents other code reads by path.
func (rc *runCtx) putArtifactAt(ctx context.Context, name string, v any) error {
	return rc.putArtifact(ctx, name, v)
}

// -------- BASELINE --------

func (rc *runCtx) stepBaseline(ctx context.Context) error {
	fmt.Println("[BASELINE] baseline trial (no levers)")
	fleet, err := rc.discoverFleet(ctx)
	if err != nil {
		return err
	}
	rc.leversEnv = &leverEnvState{env: rc.leverEnv(ctx, fleet)}
	h := types.Hypothesis{ID: "baseline", Trigger: types.Trigger{DurationS: 30}}
	t, err := rc.runTrial(ctx, h, "baseline", false, 1)
	if err != nil {
		return err
	}
	rc.runsUsed-- // the baseline does not count against the TEST budget
	rc.confirmBaselineGoodput = t.Verdict.Metrics.G0
	rc.confirmBaselineP99MS = t.Verdict.Metrics.P0MS
	fmt.Printf("[BASELINE] verdict=%s G0=%.3f P0=%.1fms\n", t.Verdict.Class, t.Verdict.Metrics.G0, t.Verdict.Metrics.P0MS)
	return rc.putArtifact(ctx, "baseline_verdict.json", t.Verdict)
}

// -------- SUSPECT --------

// fleetFacts is the agent-visible description of what Redline can actuate in
// this fleet. It is derived from the running fleet and target.yaml traffic
// config only (never from the answer key or the README).
func (rc *runCtx) fleetFacts() string {
	env := rc.leversEnv.env
	var svcs []string
	for s := range env.Fleet {
		svcs = append(svcs, s)
	}
	return factsText(rc.target, len(env.Fleet[rc.target.Entry]), svcs, env.Toxiproxy != "", env.LBControlURL != "", rc.lbPolicy(), rc.hostCPUs(context.Background()))
}

// factsText renders the fleet facts from plain inputs (also used by the
// offline agent-quality harness).
func factsText(ty targetYAML, entryReplicas int, services []string, toxiproxy, lb bool, lbPolicy string, hostCPUs float64) string {
	var b strings.Builder
	sort.Strings(services)
	fmt.Fprintf(&b, "entry service: %s, running replicas: %d\n", ty.Entry, entryReplicas)
	fmt.Fprintf(&b, "services: %s\n", strings.Join(services, ", "))
	fmt.Fprintf(&b, "baseline load: %.0f requests/s, SLO %d ms, client retry max=%d backoff=%s timeout=%dms\n",
		ty.Traffic.BaselineRPS, ty.Traffic.SLOMS, ty.Traffic.ClientRetry.Max,
		ty.Traffic.ClientRetry.Backoff, ty.Traffic.ClientRetry.TimeoutMS)
	if len(ty.FlushCmds) > 0 {
		var fs []string
		for k := range ty.FlushCmds {
			fs = append(fs, k)
		}
		sort.Strings(fs)
		fmt.Fprintf(&b, "cache flush available for: %s\n", strings.Join(fs, ", "))
	} else {
		b.WriteString("cache flush: not available\n")
	}
	if !toxiproxy {
		b.WriteString("network proxy: none (dep_latency_ms, dep_errors_pct, partition_edge cannot run)\n")
	}
	if entryReplicas <= 1 {
		b.WriteString("capacity_loss: not possible with one entry replica\n")
	}
	if lb {
		fmt.Fprintf(&b, "load balancer: rl-lb in front of the %d entry replicas, policy %s by default (env.lb_policy can set round_robin, least_conn or random), active /healthz checks every 1 s, one retry on the next replica for connection errors\n", entryReplicas, lbPolicy)
	} else {
		b.WriteString("load balancer: none (env.lb_policy cannot run)\n")
	}
	fmt.Fprintf(&b, "host CPU cores available: %.0f\n", hostCPUs)
	return b.String()
}

func (rc *runCtx) stepSuspect(ctx context.Context) error {
	fmt.Printf("[SUSPECT] method=%s\n", rc.method)
	switch rc.method {
	case "random", "sweep":
		// Search methods generate their points adaptively in TEST.
	case "extractor":
		for _, h := range agents.FromExtractor(rc.targetDir, rc.serviceMap) {
			rc.candidates = append(rc.candidates, candidate{Hyp: h, Source: "deterministic.extractor"})
		}
	case "single_agent", "team":
		rc.agentSuspects(ctx)
	}
	for i := range rc.candidates {
		rc.candidates[i].Hyp = rc.normalize(rc.candidates[i].Hyp)
	}
	fmt.Printf("[SUSPECT] %d candidate hypotheses\n", len(rc.candidates))
	for _, c := range rc.candidates {
		fmt.Printf("[SUSPECT]   %s class=%s source=%s prior=%.2f trigger=%+v\n", c.Hyp.ID, c.Hyp.Class, c.Source, c.Hyp.Prior, c.Hyp.Trigger)
	}
	if err := rc.putArtifact(ctx, "model_calls.json", rc.modelLog); err != nil {
		return err
	}
	if len(rc.candidates) > 0 {
		rc.hypothesis = rc.candidates[0].Hyp
		rc.hypothesisSource = rc.candidates[0].Source
		_ = rc.putArtifact(ctx, "hypothesis.json", rc.hypothesis)
	}
	return rc.putArtifact(ctx, "hypotheses.json", rc.candidates)
}

// codeAccess is the agents' view of the target (BENCH study S2): "full"
// (numbered source excerpts, file:line citations) or "topology" (ServiceMap
// topology and deterministic knob facts only, knob citations). Set by
// REDLINE_CODE_ACCESS (or setCodeAccess from a --code-access flag).
var codeAccessMode = ""

func setCodeAccess(m string) { codeAccessMode = m }

func codeAccess() string {
	m := codeAccessMode
	if m == "" {
		m = os.Getenv("REDLINE_CODE_ACCESS")
	}
	if m == "topology" {
		return "topology"
	}
	return "full"
}

// suspectInput is what every suspect agent sees.
type suspectInput struct {
	TargetDir   string
	ServiceMap  types.ServiceMap
	Facts       string
	CodeAccess  string
	TokenBudget int
}

// runSuspects calls each role once and returns the valid, non-null
// hypotheses as candidates, one log record per call, and the files shown.
func runSuspects(ctx context.Context, p llm.Provider, model string, in suspectInput, roles []agents.Role, source string) ([]candidate, []modelCall, []string) {
	var excerpts string
	var shown []string
	reader := func(ctx context.Context, file string, line int) (string, error) {
		return readLine(filepath.Join(in.TargetDir, file), line)
	}
	if in.CodeAccess == "topology" {
		excerpts, shown = knobFacts(in.ServiceMap)
		reader = knobReader(in.ServiceMap)
	} else {
		excerpts, shown = numberedExcerpts(in.TargetDir, suspectFilesFromMap(in.ServiceMap), excerptBudget())
	}
	runner := &agents.Runner{Provider: p, Budget: agents.NewBudget(in.TokenBudget, 0), Prompts: agents.DefaultPrompts(), FileReader: reader, RepairCitations: true, Files: shown}
	smBytes, _ := json.Marshal(in.ServiceMap)
	var cands []candidate
	var calls []modelCall
	for _, role := range roles {
		raw, err := runner.Call(withRole(ctx, string(role)), role, model, map[string]any{
			"ServiceMap":   string(smBytes),
			"FileExcerpts": excerpts,
			"FleetFacts":   in.Facts,
		})
		mc := modelCall{Role: string(role), SchemaOK: true, CitationOK: true, CitationExact: runner.LastExact, CitationRepaired: runner.LastRepaired}
		if err != nil {
			mc.Error = err.Error()
			switch {
			case strings.Contains(mc.Error, "citation check"):
				mc.CitationOK = false
				mc.Dropped = "invalid output dropped (citation check)"
			case strings.Contains(mc.Error, "schema"):
				mc.SchemaOK, mc.CitationOK = false, false
				mc.Dropped = "invalid output dropped (schema)"
			default:
				mc.SchemaOK, mc.CitationOK = false, false // no output at all
			}
			mc.Raw = tailStr(string(raw), 600)
			calls = append(calls, mc)
			continue
		}
		h, err := extractHypothesis(raw)
		if err != nil {
			mc.Error, mc.SchemaOK = err.Error(), false
			calls = append(calls, mc)
			continue
		}
		mc.OK = true
		mc.Hypothesis = h.ID
		mc.Class = h.Class
		if h.Class == "other" || h.Prior < 0.1 {
			mc.Dropped = "null hypothesis (agent found nothing)"
			calls = append(calls, mc)
			continue
		}
		if pv := strings.ToUpper(h.PredictedVerdict); pv == "STABLE" || pv == "DEGRADED_RECOVERED" {
			// A failure class with cited evidence but a "no failure"
			// prediction is a malformed prediction, not a null hypothesis:
			// it is treated as unset, which normalize() turns into the
			// strictest bad verdict (METASTABLE).
			mc.Dropped = "predicted_verdict " + pv + " contradicts a failure hypothesis; treated as unset (METASTABLE)"
			h.PredictedVerdict = ""
		}
		calls = append(calls, mc)
		if h.ID == "" {
			h.ID = "hyp_" + string(role)
		}
		h.ID = fmt.Sprintf("%s_%s", h.ID, shortHashCmd(string(role)))
		cands = append(cands, candidate{Hyp: h, Source: source})
	}
	return cands, calls, shown
}

// knobFacts renders the deterministic knob facts (topology mode): one line
// per knob, "file:line kind name value", with no source text.
func knobFacts(sm types.ServiceMap) (string, []string) {
	var b strings.Builder
	b.WriteString("No source code is available in this run. Cite knobs instead: evidence.file and evidence.line are the knob's file and line below, evidence.quote is the knob name.\n")
	var refs []string
	for _, s := range sm.Services {
		for _, k := range s.Knobs {
			v := ""
			if k.ValueMS > 0 {
				v = fmt.Sprintf(" value_ms=%.0f", k.ValueMS)
			} else if k.Value != nil {
				v = fmt.Sprintf(" value=%v", k.Value)
			}
			fmt.Fprintf(&b, "%s: service=%s kind=%s name=%s scope=%s%s\n", k.Evidence, s.Name, k.Kind, k.Name, k.Scope, v)
			refs = append(refs, k.Evidence)
		}
	}
	return b.String(), refs
}

// knobReader is the citation validator's line source in topology mode: the
// "line" at a knob's file:line is the knob's name.
func knobReader(sm types.ServiceMap) func(ctx context.Context, file string, line int) (string, error) {
	at := map[string]string{}
	for _, s := range sm.Services {
		for _, k := range s.Knobs {
			f, l := splitEvidenceFilePath(k.Evidence)
			key := fmt.Sprintf("%s:%d", f, l)
			at[key] = strings.TrimSpace(at[key] + " " + k.Name + " " + k.Kind)
		}
	}
	return func(ctx context.Context, file string, line int) (string, error) {
		return at[fmt.Sprintf("%s:%d", file, line)], nil
	}
}

// normalize clamps a hypothesis into the Section 7.3 lever ranges so a model
// typo (load 140 instead of 1.4) cannot crash a trial. It never adds levers.
func (rc *runCtx) normalize(h types.Hypothesis) types.Hypothesis {
	t := h.Trigger
	if t.Load > 4 && t.Load <= 400 {
		t.Load = t.Load / 100 // percent written as a number
	}
	t.Load = math.Max(0, math.Min(4, t.Load))
	if t.DurationS <= 0 {
		t.DurationS = 20
	}
	if t.DurationS > 120 {
		t.DurationS = 120
	}
	if t.CapacityLoss != nil && t.CapacityLoss.N <= 0 {
		t.CapacityLoss = nil
	}
	if t.RestartWave < 0 {
		t.RestartWave = 0
	}
	h.Trigger = t
	// cpu_cores must be one of 1,2,4,8 (L3); a model asking for "all 18
	// cores" gets the largest allowed value not above it.
	var cores []int
	for _, c := range h.Env.CPUCores {
		v := 0
		for _, a := range []int{1, 2, 4, 8} {
			if a <= c {
				v = a
			}
		}
		if v > 0 {
			cores = append(cores, v)
		}
	}
	h.Env.CPUCores = cores
	if h.PredictedVerdict == "" {
		h.PredictedVerdict = string(judge.Metastable)
	}
	return h
}

// -------- PLAN --------

// stepPlan is the deterministic Planner (Section 11.1.3): dedupe by class,
// evidence and trigger, drop nothing else, order by prior.
func (rc *runCtx) stepPlan(ctx context.Context) error {
	seen := map[string]bool{}
	var out []candidate
	for i := range rc.candidates {
		if rc.candidates[i].PlannerAdded != nil {
			continue // already completed (resume)
		}
		h, added := rc.completeLevers(rc.candidates[i].Hyp)
		rc.candidates[i].Hyp = h
		rc.candidates[i].PlannerAdded = append([]string{}, added...)
		if len(added) > 0 {
			fmt.Printf("[PLAN] %s: planner filled %s\n", h.ID, strings.Join(added, ", "))
		}
	}
	for _, c := range rc.candidates {
		ev := ""
		if len(c.Hyp.Evidence) > 0 {
			ev = fmt.Sprintf("%s:%d", c.Hyp.Evidence[0].File, c.Hyp.Evidence[0].Line)
		}
		tb, _ := json.Marshal(c.Hyp.Trigger)
		eb, _ := json.Marshal(c.Hyp.Env)
		k := c.Hyp.Class + "|" + ev + "|" + string(tb) + "|" + string(eb)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Hyp.Prior > out[j].Hyp.Prior })
	rc.candidates = out
	// LLM ranking by expected information per run (Section 11.1.3), only
	// after the deterministic dedupe and only when there is a choice to make.
	if order := planOrders[rc]; len(order) > 0 && len(out) > 1 {
		pos := map[string]int{}
		for k, id := range order {
			pos[id] = k
		}
		sort.SliceStable(out, func(i, j int) bool {
			pi, iok := pos[out[i].Hyp.ID]
			pj, jok := pos[out[j].Hyp.ID]
			if iok != jok {
				return iok
			}
			return iok && pi < pj
		})
		rc.candidates = out
		fmt.Printf("[PLAN] LLM Planner order applied (%d ids)\n", len(order))
	}
	out = rc.candidates
	fmt.Printf("[PLAN] %d candidates after dedupe; run budget %d\n", len(out), rc.runBudget)
	return rc.putArtifact(ctx, "plan.json", map[string]any{"method": rc.method, "run_budget": rc.runBudget, "candidates": out})
}

// -------- TEST --------

func (rc *runCtx) stepTest(ctx context.Context) error {
	fmt.Printf("[TEST] method=%s budget=%d runs\n", rc.method, rc.runBudget)
	if rc.method == "random" || rc.method == "sweep" {
		if err := rc.runSearch(ctx); err != nil {
			return err
		}
	} else {
		for _, c := range rc.candidates {
			if rc.decided(c.Hyp.ID) {
				continue // decided before a resume
			}
			if rc.budgetLeft() <= 0 {
				rc.outcomes = append(rc.outcomes, hypOutcome{Candidate: c, Effective: c.Hyp, Status: StatusUnresolved, Reason: "not tested: run budget exhausted"})
				continue
			}
			if rc.finding != nil && rc.finding.Status == StatusConfirmed {
				rc.outcomes = append(rc.outcomes, hypOutcome{Candidate: c, Effective: c.Hyp, Status: StatusUnresolved, Reason: "not tested: an earlier candidate was confirmed"})
				continue
			}
			o, err := rc.processCandidate(ctx, c, nil)
			if err != nil {
				return err
			}
			fmt.Printf("[TEST] %s -> %s (%s)\n", c.Hyp.ID, o.Status, o.Reason)
			rc.outcomes = append(rc.outcomes, o)
			rc.pickFinding()
			rc.saveState()
		}
	}
	rc.pickFinding()
	if rc.finding != nil {
		rc.proposeEarly(ctx)
		rc.hypothesis = rc.finding.Effective
		rc.hypothesisSource = rc.finding.Candidate.Source
		rc.triggerLoadMultiplier = rc.finding.Effective.Trigger.Load
		rc.confirmVerdictCount = 2
		rc.confirmControlStable = rc.finding.ControlStable
		fmt.Printf("[TEST] FINDING %s %s: %s\n", rc.finding.Status, rc.finding.Effective.ID, rc.finding.Reason)
	} else {
		fmt.Println("[TEST] no hypothesis confirmed")
	}
	if err := rc.putArtifact(ctx, "test_outcomes.json", rc.outcomes); err != nil {
		return err
	}
	return rc.putArtifact(ctx, "levers_applied.json", rc.leverRecord())
}

// pickFinding prefers CONFIRMED over CONFIRMED_UNEXPLAINED, earliest first.
func (rc *runCtx) pickFinding() {
	for _, want := range []string{StatusConfirmed, StatusConfirmedUnexplained} {
		for i := range rc.outcomes {
			if rc.outcomes[i].Status == want {
				o := rc.outcomes[i]
				rc.finding = &o
				if rc.firstConfirmRun == 0 {
					rc.firstConfirmRun = rc.runsUsed
				}
				return
			}
		}
	}
}

// leverRecord summarizes every lever action across trials.
func (rc *runCtx) leverRecord() map[string]any {
	type row struct {
		Trial int          `json:"trial"`
		Kind  string       `json:"kind"`
		Hyp   string       `json:"hypothesis_id"`
		Ev    []leverEvent `json:"events"`
	}
	var rows []row
	applied := map[string]int{}
	skipped := map[string]string{}
	for _, t := range rc.trials {
		rows = append(rows, row{t.N, t.Kind, t.HypID, t.Events})
		for _, e := range t.Events {
			switch e.Action {
			case "apply", "rate":
				if e.OK {
					applied[e.ID+" "+e.Name]++
				}
			case "skip":
				skipped[e.ID+" "+e.Name] = e.Detail
			}
		}
	}
	return map[string]any{"applied_counts": applied, "skipped": skipped, "trials": rows}
}

// -------- REPORT --------

func (rc *runCtx) stepReport(ctx context.Context) error {
	fmt.Println("[REPORT] writing summary, finding, repro and replay bundle")
	sum := rc.summary()
	if rc.finding != nil {
		if err := rc.writeFinding(ctx, sum); err != nil {
			fmt.Fprintf(os.Stderr, "[REPORT] finding: %v\n", err)
		}
	}
	// Ledgers after the Analyst and Reporter calls.
	calls, tot := rc.llmLedger()
	_ = rc.putArtifact(ctx, "llm_calls.json", map[string]any{"investigation_id": rc.invID, "totals": tot, "calls": calls})
	sum["llm_totals"], sum["model_calls"] = tot, rc.modelLog
	sum["llm_calls"], sum["llm_tokens"], sum["llm_errors"] = rc.llmCalls, rc.llmTokens, rc.llmErrors
	_ = rc.putArtifact(ctx, "model_calls.json", rc.modelLog)
	if rc.finding != nil && rc.exportScenarios != "" {
		if err := rc.writeScenarios(rc.exportScenarios); err != nil {
			fmt.Fprintf(os.Stderr, "[REPORT] export scenarios: %v\n", err)
		} else {
			sum["scenarios_path"] = rc.exportScenarios
		}
	}
	sum["finding_path"] = rc.findingPath
	sum["replay_path"] = rc.replayPath
	return rc.putArtifact(ctx, "summary.json", sum)
}

func (rc *runCtx) summary() map[string]any {
	outs := []map[string]any{}
	for _, o := range rc.outcomes {
		outs = append(outs, map[string]any{
			"hypothesis_id": o.Candidate.Hyp.ID, "class": o.Candidate.Hyp.Class, "source": o.Candidate.Source,
			"status": o.Status, "reason": o.Reason, "own_bad": o.Own.Bad, "own_runs": o.Own.Runs,
			"escalation_bad": badOf(o.Escalation), "escalation_runs": runsOf(o.Escalation),
			"control_stable": o.ControlStable, "control_runs": o.ControlRuns, "signals": o.Signals,
		})
	}
	verdicts := []map[string]any{}
	for _, t := range rc.trials {
		verdicts = append(verdicts, map[string]any{"n": t.N, "kind": t.Kind, "hypothesis_id": t.HypID, "seed": t.Seed,
			"verdict": t.Verdict.Class, "g0": round3(t.Verdict.Metrics.G0), "min_g_trigger": round3(t.Verdict.Metrics.MinGTrigger),
			"g_rec": round3(t.Verdict.Metrics.GRec), "surge": t.Surge, "trigger_s": t.TriggerS, "wall_s": t.WallS})
	}
	_, llmTot := rc.llmLedger()
	status := "NO_FINDING"
	var fhyp any
	if rc.finding != nil {
		status = rc.finding.Status
		fhyp = rc.finding.Effective
	}
	return map[string]any{
		"investigation_id":           rc.invID,
		"target":                     rc.targetName,
		"method":                     rc.method,
		"llm":                        rc.llmMode,
		"model":                      rc.model,
		"post_model":                 rc.postModel(),
		"profile":                    rc.profile,
		"seed":                       rc.seed,
		"status":                     status,
		"finding_hypothesis":         fhyp,
		"candidates":                 len(rc.candidates),
		"model_calls":                rc.modelLog,
		"llm_totals":                 llmTot,
		"llm_calls":                  rc.llmCalls,
		"llm_tokens":                 rc.llmTokens,
		"llm_errors":                 rc.llmErrors,
		"test_runs_used":             rc.runsUsed,
		"inconclusive_trials":        inconclusiveTrials[rc],
		"run_budget":                 rc.runBudget,
		"runs_to_first_confirmation": rc.firstConfirmRun,
		"total_trials":               len(rc.trials),
		"wall_s":                     math.Round(time.Since(rc.startedAt).Seconds()),
		"outcomes":                   outs,
		"trials":                     verdicts,
		"redline_tuple":              rc.tuple,
		"safe_neighbor":              rc.safeNeighbor,
		"edge_map":                   rc.edgeMapPath,
		"fix":                        rc.fixRec,
		"verify":                     rc.verifyRec,
		"security_notes":             rc.securityNotes(),
		"code_access":                codeAccess(),
		"suspect_prompt_version":     agents.SuspectPromptVersion,
		"num_ctx":                    llm.NumCtx(),
		"thresholds":                 rc.thresholds,
		"thresholds_source":          rc.thresholdsSrc,
	}
}

func badOf(l *levelResult) int {
	if l == nil {
		return 0
	}
	return l.Bad
}

func round3(x float64) float64 { return math.Round(x*1000) / 1000 }

func (rc *runCtx) writeFinding(ctx context.Context, sum map[string]any) error {
	o := rc.finding
	h := o.Effective
	findingID := "find_" + rc.invID
	rc.findingID = findingID
	// Confirming trials.
	lvl := o.Own
	if o.ConfirmedAt == "escalation" && o.Escalation != nil {
		lvl = *o.Escalation
	}
	var conf []map[string]any
	var best *trialResult
	for i := range rc.trials {
		t := &rc.trials[i]
		for _, n := range lvl.Trials {
			if t.N == n && isBadFor(t.Verdict.Class, h.PredictedVerdict) {
				conf = append(conf, map[string]any{"run_id": fmt.Sprintf("%s/trial/%d", rc.invID, t.N), "verdict_class": t.Verdict.Class, "seed": t.Seed, "timeseries": t.Path})
				if best == nil {
					best = t
				}
			}
		}
	}
	reproPath := filepath.Join(rc.runsDir, "repro.json")
	if err := rc.writeRepro(reproPath, h, best); err != nil {
		return err
	}
	headline := rc.headline(h)
	finding := map[string]any{
		"id":                   findingID,
		"investigation_id":     rc.invID,
		"hypothesis_id":        h.ID,
		"status":               o.Status,
		"confirmed":            true,
		"mechanism_attributed": o.Status == StatusConfirmed,
		"confirmed_at":         o.ConfirmedAt,
		"confirmations":        conf,
		"control_stable":       o.ControlStable,
		"control_runs":         o.ControlRuns,
		"signals":              o.Signals,
		"headline":             headline,
		"redline_tuple":        rc.tuple,
		"safe_neighbor":        rc.safeNeighbor,
		"edge_trace":           rc.edges,
		"repro_scenario":       reproPath,
		"edge_map":             rc.edgeMapPath,
		"fix":                  rc.fixRec,
		"verify":               rc.verifyRec,
		"hypothesis":           h,
		"hypothesis_source":    o.Candidate.Source,
		"mechanism_paragraph":  h.Mechanism,
		"method":               rc.method,
	}
	// Analyst (Section 11.1.5; normally run right after TEST) and Reporter
	// (11.1.7) for agent findings: the Analyst's paragraph replaces the
	// hypothesis text only if it adds no number absent from its inputs; the
	// Reporter writes number-free intro prose. Failures are recorded.
	if (rc.method == "team" || rc.method == "single_agent") && rc.llmMode != "none" {
		if p, err := rc.llmProvider(); err == nil {
			if _, done := earlyAnalyst[rc]; !done {
				rc.analystEarly(ctx, p)
			}
			a := earlyAnalyst[rc]
			if a.err == nil && a.text != "" {
				finding["mechanism_paragraph"] = a.text
				finding["mechanism_paragraph_source"] = "analyst." + rc.llmMode + " " + a.model
			} else {
				finding["mechanism_paragraph_source"] = "hypothesis (analyst failed: " + errStr(a.err) + ")"
			}
			intro, _, err := agents.ReporterProse(withRole(ctx, "reporter"), p, rc.postModel(), headline, fmt.Sprint(finding["mechanism_paragraph"]))
			rc.modelLog = append(rc.modelLog, modelCall{Role: "reporter", OK: err == nil, Error: errStr(err), SchemaOK: err == nil, CitationOK: err == nil})
			if err == nil {
				finding["intro"] = intro
			}
		}
	}
	rc.findingPath = filepath.Join(rc.runsDir, "finding-"+findingID+".json")
	if err := writeJSON(rc.findingPath, finding); err != nil {
		return err
	}
	fb, _ := json.Marshal(finding)
	_ = rc.store.PutArtifact(ctx, rc.invID, "finding."+findingID, "application/json", fb)
	if best != nil {
		b := rc.replayBundle(best)
		rc.replayPath = filepath.Join(rc.runsDir, "finding-"+findingID+".replay.json.gz")
		f, err := os.Create(rc.replayPath)
		if err != nil {
			return err
		}
		defer f.Close()
		if err := replay.Write(f, b); err != nil {
			return err
		}
	}
	return nil
}

// headline renders the redline sentence from tuple numbers only.
func (rc *runCtx) headline(h types.Hypothesis) string {
	// Numbers come only from the traced tuple and the confirmed experiment
	// (Section 12.2 step 5); the sentence template is internal/report.
	num := func(k string, def float64) float64 {
		switch v := rc.tuple[k].(type) {
		case float64:
			return v
		case int:
			return float64(v)
		}
		return def
	}
	plan := leversFromHypothesis(h, rc.target)
	var env *levers.Env
	if rc.leversEnv != nil {
		env = rc.leversEnv.env
	}
	_, surge := experimentLoad(h, plan, env)
	t := report.RedlineTuple{
		Target:         rc.targetName,
		Load:           num("load", get(h, "load")),
		DurationS:      int(num("duration_s", float64(h.Trigger.DurationS))),
		CapacityLossN:  int(num("capacity_loss", get(h, "capacity_loss"))),
		RestartWave:    int(num("restart_wave", get(h, "restart_wave"))),
		CacheFlush:     h.Trigger.CacheFlush,
		DepLatencyMS:   float64(h.Trigger.DepLatencyMS),
		DepErrorsPct:   h.Trigger.DepErrorsPct,
		Replicas:       rc.entryReplicas(),
		LoadSurge:      surge != 1.0,
		LBPolicy:       h.Env.LBPolicy,
		ClientRetryMax: int(num("client_retry_max", -1)),
	}
	if h.Trigger.CapacityLoss != nil {
		t.CapacityMode = h.Trigger.CapacityLoss.Mode
	}
	if len(h.Env.CPUCores) > 0 {
		t.CPUCores = maxInt(h.Env.CPUCores)
	}
	return report.Headline(t, rc.confirmedClass())
}

// confirmedClass is the most common bad verdict class among the confirming
// level's trials (the verdict the finding is about).
func (rc *runCtx) confirmedClass() string {
	if rc.finding == nil {
		return ""
	}
	lvl := rc.finding.Own
	if rc.finding.ConfirmedAt == "escalation" && rc.finding.Escalation != nil {
		lvl = *rc.finding.Escalation
	}
	count := map[judge.Class]int{}
	best, bn := judge.Class(""), 0
	for _, t := range rc.trials {
		for _, n := range lvl.Trials {
			if t.N == n && isBadFor(t.Verdict.Class, rc.finding.Effective.PredictedVerdict) {
				count[t.Verdict.Class]++
				if count[t.Verdict.Class] > bn {
					best, bn = t.Verdict.Class, count[t.Verdict.Class]
				}
			}
		}
	}
	return string(best)
}

// writeRepro writes the repro: the rl-load scenario at baseline plus the
// exact trigger schedule and lever settings of a confirming trial.
func (rc *runCtx) writeRepro(path string, h types.Hypothesis, t *trialResult) error {
	g := rc.genFor(h)
	ph := rc.phasePlan(h.Trigger.DurationS)
	routes := []map[string]any{}
	for _, r := range rc.target.Traffic.Mix {
		routes = append(routes, map[string]any{"method": r.Method, "path": r.Path, "weight": r.Weight})
	}
	seed := int64(11)
	if t != nil {
		seed = t.Seed
	}
	doc := map[string]any{
		"scenario": map[string]any{
			"target":        "http://127.0.0.1:<entry port>",
			"duration":      fmt.Sprintf("%ds", ph.Warmup+ph.Baseline+ph.Trigger+ph.Recovery),
			"rate":          map[string]any{"kind": "constant", "start": rc.target.Traffic.BaselineRPS},
			"mix":           map[string]any{"routes": routes},
			"client_retry":  map[string]any{"max": g.RetryMax, "backoff": g.RetryBackoff, "timeout_ms": g.RetryTimeoutMS},
			"slo_ms":        rc.target.Traffic.SLOMS,
			"arrival_seed":  seed,
			"template_seed": seed ^ 0xdead,
		},
		"schedule": map[string]any{
			"trigger_on_at_s":   ph.Warmup + ph.Baseline,
			"trigger_off_at_s":  ph.Warmup + ph.Baseline + ph.Trigger,
			"surge_rate_rps":    rc.target.Traffic.BaselineRPS * leversFromHypothesis(h, rc.target).Generator.LoadMultiplier,
			"recovery_rate_rps": rc.target.Traffic.BaselineRPS,
			"profile":           rc.profile,
		},
		"env":              h.Env,
		"trigger":          h.Trigger,
		"expected_verdict": h.PredictedVerdict,
		"confirming_trial": t,
		"how_to_rerun":     fmt.Sprintf("redline run %s --profile %s --method %s (the trigger above is applied by TEST)", rc.targetDir, rc.profile, rc.method),
	}
	return writeJSON(path, doc)
}

// replayBundle builds the replay bundle from a real confirming trial: one
// frame per second with measured per-container CPU, goodput series, and the
// lever events as bands.
func (rc *runCtx) replayBundle(t *trialResult) *replay.Bundle {
	top := replay.Topology{Nodes: []replay.Node{{ID: "gen", Service: "rl-load", Role: "generator"}}, Edges: []replay.Edge{}}
	ids := map[string]string{}
	for _, c := range t.containers {
		id := c.Service
		if _, dup := ids[id]; dup {
			id = fmt.Sprintf("%s-%d", c.Service, len(ids))
		}
		ids[id] = c.Service
		role := "dependency"
		if c.Entry {
			role = "entry"
		}
		top.Nodes = append(top.Nodes, replay.Node{ID: id, Service: c.Service, Role: role})
	}
	top.Edges = append(top.Edges, replay.Edge{From: "gen", To: rc.target.Entry, Proto: "http"})
	for _, e := range rc.serviceMap.Edges {
		top.Edges = append(top.Edges, replay.Edge{From: e.From, To: e.To, Proto: e.Proto})
	}
	var frames []replay.Frame
	var gp [][]float64
	for i, tk := range t.ts.Ticks {
		f := replay.Frame{T: float64(i), Nodes: map[string]replay.NodeState{}, Edges: map[string]replay.EdgeState{}}
		for j, c := range t.containers {
			id := top.Nodes[j+1].ID
			if i < len(c.CPUPct) {
				v := math.Round(c.CPUPct[i]*10) / 10
				f.Nodes[id] = replay.NodeState{State: "up", CPU: &v}
			}
		}
		flow := tk.CompletedRPS
		lat := tk.P99MS
		er := math.Round(tk.ErrorRate*1000) / 10
		f.Edges["gen->"+rc.target.Entry] = replay.EdgeState{Flow: &flow, LatencyMS: &lat, ErrPct: &er}
		frames = append(frames, f)
		gp = append(gp, []float64{float64(i), round3(tk.Goodput)})
	}
	var evs []replay.Event
	p := t.proto
	evs = append(evs, replay.Event{T: p.VulnerableEnd, Kind: "trigger_on", BandEndT: p.TriggerEnd, Label: fmt.Sprintf("surge %.2fx for %d s", t.Surge, t.TriggerS)})
	evs = append(evs, replay.Event{T: p.TriggerEnd, Kind: "trigger_off"})
	if p.HysteresisStart > 0 {
		evs = append(evs, replay.Event{T: p.HysteresisStart, Kind: "hysteresis_probe", BandEndT: p.HysteresisEnd, Label: "load dropped to 0.5x then back"})
	}
	for _, e := range t.Events {
		if e.Action == "apply" && e.OK {
			evs = append(evs, replay.Event{T: e.AtS, Kind: "lever", Label: e.ID + " " + e.Name})
		}
	}
	return &replay.Bundle{Version: 1, RunID: rc.invID, Topology: top, TickHz: 1, Frames: frames, Goodput: gp, Events: evs}
}

// writeScenarios writes the `redline check` scenarios file (Section 18.1)
// for the confirmed finding: the repro at the confirming trigger plus the
// traced load edge. check only probes load, so a finding without a traced
// load edge is exported without an edge probe and check fails closed on it.
func (rc *runCtx) writeScenarios(path string) error {
	o := rc.finding
	h := o.Effective
	lvl := o.Own
	if o.ConfirmedAt == "escalation" && o.Escalation != nil {
		lvl = *o.Escalation
	}
	verdict := h.PredictedVerdict
	for _, t := range rc.trials {
		for _, n := range lvl.Trials {
			if t.N == n && isBadFor(t.Verdict.Class, h.PredictedVerdict) {
				verdict = string(t.Verdict.Class)
			}
		}
	}
	e := map[string]any{
		"name":           rc.targetName + "_" + h.ID,
		"target_dir":     rc.targetDir,
		"entry":          rc.target.Entry,
		"expect_verdict": verdict,
		"load":           leversFromHypothesis(h, rc.target).Generator.LoadMultiplier,
		"baseline_rps":   rc.target.Traffic.BaselineRPS,
		"trigger_s":      rc.phasePlan(h.Trigger.DurationS).Trigger,
		"port":           rc.target.Port,
		"slo_ms":         rc.target.Traffic.SLOMS,
	}
	for _, le := range rc.edges {
		if le.Name == "load" {
			e["edge_lever"] = "load"
			e["edge_redline"] = le.Edge
		}
	}
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return writeJSON(path, map[string]any{"scenarios": []any{e}})
}

// excerptBudget caps the source shown to a suspect agent (bytes) so the
// whole prompt fits the model's context window (llm.NumCtx): about 3.3 bytes
// of numbered source per token, minus room for the system prompt (about 1,600
// tokens), the facts, and the answer (about 600 tokens).
func excerptBudget() int {
	b := (llm.NumCtx() - 2600) * 3
	if b < 3000 {
		b = 3000
	}
	return b
}

// numberedExcerpts returns the target's source files with line numbers
// ("  45| text"), so agents can cite file:line exactly (Section 11.2). Files
// the ServiceMap marked relevant come first, then every other source file
// (Go, Python, JavaScript, TypeScript; no tests, vendored code, or answer
// key) until the byte budget is used. It returns the excerpt text and the
// files included.
func numberedExcerpts(root string, preferred []string, budget int) (string, []string) {
	var all []string
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil
		}
		base := info.Name()
		if info.IsDir() {
			if base == "vendor" || base == "node_modules" || base == ".git" || base == "__pycache__" || base == ".redline" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil || isAnswerKey(rel) {
			return nil
		}
		switch filepath.Ext(base) {
		case ".go", ".py", ".js", ".ts", ".mjs":
		default:
			return nil
		}
		if strings.HasSuffix(base, "_test.go") || strings.HasPrefix(base, "test_") || strings.Contains(base, ".test.") {
			return nil
		}
		all = append(all, rel)
		return nil
	})
	sort.Strings(all)
	order := []string{}
	seen := map[string]bool{}
	for _, f := range append(append([]string{}, preferred...), all...) {
		if f == "" || seen[f] || isAnswerKey(f) {
			continue
		}
		seen[f] = true
		order = append(order, f)
	}
	var sb strings.Builder
	var used []string
	for _, f := range order {
		b, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			continue
		}
		var fb strings.Builder
		fb.WriteString("=== file: " + f + " ===\n")
		for i, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
			fmt.Fprintf(&fb, "%4d| %s\n", i+1, line)
		}
		if sb.Len()+fb.Len() > budget && len(used) > 0 {
			continue
		}
		sb.WriteString(fb.String())
		used = append(used, f)
	}
	return sb.String(), used
}

// securityNotes scans every source file an agent could be shown for
// instruction-like text (Section 11.2) and returns it as report notes.
func (rc *runCtx) securityNotes() []agents.SecurityNote {
	_, files := numberedExcerpts(rc.targetDir, nil, 1<<30)
	m := map[string]string{}
	for _, f := range files {
		if b, err := os.ReadFile(filepath.Join(rc.targetDir, f)); err == nil {
			m[f] = string(b)
		}
	}
	notes := agents.ScanForInjection(m)
	if notes == nil {
		notes = []agents.SecurityNote{}
	}
	sort.Slice(notes, func(i, j int) bool {
		if notes[i].File != notes[j].File {
			return notes[i].File < notes[j].File
		}
		return notes[i].Line < notes[j].Line
	})
	return notes
}

// --- agent SUSPECT phase (live or recorded) ---

// suspectRecord is everything the agent SUSPECT phase produced: the
// ServiceMap after the Cartographer, the valid candidates, one log entry per
// model call, the LLM Planner's order, and the per-call ledger. It is what the
// hypothesis cache stores, so a recorded run reuses real model output.
type suspectRecord struct {
	Key           string           `json:"key"`
	TreeHash      string           `json:"tree_hash"`
	Method        string           `json:"method"`
	Model         string           `json:"model"`
	CodeAccess    string           `json:"code_access"`
	PromptVersion string           `json:"prompt_version"`
	RecordedAt    string           `json:"recorded_at"`
	ServiceMap    types.ServiceMap `json:"servicemap"`
	FleetFacts    string           `json:"fleet_facts"`
	FilesShown    []string         `json:"files_shown"`
	Candidates    []candidate      `json:"candidates"`
	Calls         []modelCall      `json:"model_calls"`
	PlannerOrder  []string         `json:"planner_order,omitempty"`
	Ledger        []llmCallRec     `json:"llm_calls"`
	Totals        map[string]any   `json:"llm_totals"`
}

// planOrders carries the LLM Planner order from SUSPECT to PLAN.
var planOrders = map[*runCtx][]string{}

func (rc *runCtx) agentSuspects(ctx context.Context) {
	in := suspectInput{TargetDir: rc.targetDir, ServiceMap: rc.serviceMap, Facts: rc.fleetFacts(), CodeAccess: codeAccess(), TokenBudget: rc.tokenBudget}
	key, tree := suspectCacheKey(rc.targetDir, rc.method, rc.model, in.CodeAccess)
	var rec suspectRecord
	if dir := hypothesesCacheDir(); dir != "" {
		if b, err := os.ReadFile(filepath.Join(dir, key+".json")); err == nil && json.Unmarshal(b, &rec) == nil {
			fmt.Printf("[SUSPECT] using recorded %s output from %s (hypotheses cache %s)\n", rec.Model, rec.RecordedAt, key)
			for i := range rec.Candidates {
				rec.Candidates[i].Source = fmt.Sprintf("%s.recorded %s %s", rc.method, rec.Model, rec.RecordedAt)
			}
			for i := range rec.Calls {
				rec.Calls[i].Recorded = rec.RecordedAt
			}
			rc.applySuspectRecord(ctx, rec)
			return
		}
	}
	p, err := rc.llmProvider()
	if err != nil {
		rc.modelLog = append(rc.modelLog, modelCall{Role: "provider", Error: err.Error()})
		return
	}
	rec = agentSuspectPhase(ctx, p, rc.model, rc.method, in, rc.target.Entry, rc.method+"."+rc.llmMode, rc.runBudget)
	rec.Key, rec.TreeHash = key, tree
	if dir := hypothesesCacheDir(); dir != "" && rc.llmMode == "ollama" {
		_ = os.MkdirAll(dir, 0o755)
		_ = writeJSON(filepath.Join(dir, key+".json"), rec)
	}
	rc.applySuspectRecord(ctx, rec)
}

func (rc *runCtx) applySuspectRecord(ctx context.Context, rec suspectRecord) {
	if len(rec.ServiceMap.Services) > 0 {
		rc.serviceMap = rec.ServiceMap
		_ = rc.putArtifact(ctx, "servicemap.json", rc.serviceMap)
	}
	rc.modelLog = append(rc.modelLog, rec.Calls...)
	rc.candidates = append(rc.candidates, rec.Candidates...)
	planOrders[rc] = rec.PlannerOrder
	_ = rc.putArtifact(ctx, "agent_context.json", map[string]any{"code_access": rec.CodeAccess, "files_shown": rec.FilesShown,
		"fleet_facts": rec.FleetFacts, "num_ctx": llm.NumCtx(), "prompt_version": rec.PromptVersion, "cache_key": rec.Key,
		"recorded_at": rec.RecordedAt, "recorded_llm_totals": rec.Totals})
	_ = rc.putArtifact(ctx, "suspect_record.json", rec)
}

// agentSuspectPhase runs the agent side of SUSPECT for M2 (one call for all
// classes) or M3 (Cartographer, the seven class hunters, then the LLM Planner
// ranking of the valid candidates). It needs no running fleet.
func agentSuspectPhase(ctx context.Context, p llm.Provider, model, method string, in suspectInput, entry, source string, runs int) suspectRecord {
	rp := &recordingProvider{inner: p}
	rec := suspectRecord{Method: method, Model: model, CodeAccess: in.CodeAccess, PromptVersion: agents.SuspectPromptVersion,
		RecordedAt: time.Now().Format(time.RFC3339), FleetFacts: in.Facts}
	roles := []agents.Role{agents.RoleSuspectAll}
	if method == "team" {
		roles = agents.SuspectRoles
		if in.CodeAccess != "topology" {
			sm, mc := cartographerPhase(ctx, rp, model, in, entry)
			in.ServiceMap = sm
			rec.Calls = append(rec.Calls, mc)
		}
	}
	rec.ServiceMap = in.ServiceMap
	cands, calls, shown := runSuspects(ctx, rp, model, in, roles, source)
	rec.Candidates, rec.FilesShown = cands, shown
	rec.Calls = append(rec.Calls, calls...)
	if len(cands) > 1 {
		var pc []agents.PlanCandidate
		for _, c := range cands {
			pc = append(pc, agents.PlanCandidate{ID: c.Hyp.ID, Class: c.Hyp.Class, Mechanism: c.Hyp.Mechanism, Env: c.Hyp.Env, Trigger: c.Hyp.Trigger, Prior: c.Hyp.Prior})
		}
		order, _, err := agents.RankCandidates(withRole(ctx, "planner"), rp, model, pc, runs)
		rec.Calls = append(rec.Calls, modelCall{Role: "planner", OK: err == nil, Error: errStr(err), SchemaOK: err == nil, CitationOK: err == nil})
		if err == nil {
			rec.PlannerOrder = order
		}
	}
	rec.Ledger = rp.calls
	_, rec.Totals = ledgerTotals(rp.calls)
	return rec
}

// cartographerPhase merges the Cartographer's cited knobs into the ServiceMap
// (Section 11.1.1); nothing is removed.
func cartographerPhase(ctx context.Context, p llm.Provider, model string, in suspectInput, entry string) (types.ServiceMap, modelCall) {
	sm := in.ServiceMap
	b, _ := json.Marshal(sm)
	_ = json.Unmarshal(b, &sm) // deep copy
	ex, _ := numberedExcerpts(in.TargetDir, suspectFilesFromMap(sm), excerptBudget())
	read := func(ctx context.Context, file string, line int) (string, error) {
		return readLine(filepath.Join(in.TargetDir, file), line)
	}
	ks, _, err := agents.CartographerKnobs(withRole(ctx, "cartographer"), p, model, sm, ex, read)
	mc := modelCall{Role: "cartographer", OK: err == nil, Error: errStr(err), SchemaOK: err == nil, CitationOK: err == nil}
	if err != nil {
		return sm, mc
	}
	added := 0
	for _, k := range ks {
		ev := fmt.Sprintf("%s:%d", k.File, k.Line)
		idx := -1
		for i, s := range sm.Services {
			if s.Name == k.Service {
				idx = i
			}
		}
		if idx < 0 {
			for i, s := range sm.Services {
				if s.Name == entry {
					idx = i
				}
			}
		}
		if idx < 0 {
			continue
		}
		dup := false
		for _, e := range sm.Services[idx].Knobs {
			if e.Evidence == ev || e.Name == k.Name {
				dup = true
			}
		}
		if !dup {
			sm.Services[idx].Knobs = append(sm.Services[idx].Knobs, types.Knob{Kind: k.Kind, Name: k.Name, Evidence: ev, Scope: "cartographer"})
			added++
		}
	}
	mc.Dropped = fmt.Sprintf("cartographer added %d knob(s)", added)
	return sm, mc
}

// hypothesesCacheDir is the hypothesis cache (REDLINE_HYPOTHESES_CACHE, or
// setHypothesesCache from a --hypotheses-cache flag). "" disables it.
var hypothesesCacheFlag = ""

func setHypothesesCache(d string) { hypothesesCacheFlag = d }

func hypothesesCacheDir() string {
	if hypothesesCacheFlag != "" {
		return hypothesesCacheFlag
	}
	return os.Getenv("REDLINE_HYPOTHESES_CACHE")
}

// suspectCacheKey keys recorded agent output by everything that changes it:
// the agent-visible source tree (plus target.yaml), method, model, code
// access and prompt version.
func suspectCacheKey(targetDir, method, model, access string) (key, tree string) {
	_, files := numberedExcerpts(targetDir, nil, 1<<30)
	h := sha256.New()
	for _, f := range append([]string{"target.yaml"}, files...) {
		b, _ := os.ReadFile(filepath.Join(targetDir, f))
		fmt.Fprintf(h, "%s\x00%d\x00", f, len(b))
		h.Write(b)
	}
	tree = hex.EncodeToString(h.Sum(nil))[:16]
	k := sha256.Sum256([]byte(strings.Join([]string{tree, method, model, access, agents.SuspectPromptVersion}, "|")))
	return filepath.Base(targetDir) + "-" + method + "-" + access + "-" + hex.EncodeToString(k[:])[:12], tree
}

type analystOut struct {
	text, model string
	err         error
}

var earlyAnalyst = map[*runCtx]analystOut{}

// analystEarly writes the mechanism paragraph from the confirming trials.
func (rc *runCtx) analystEarly(ctx context.Context, p llm.Provider) {
	o := rc.finding
	if o == nil {
		return
	}
	h := o.Effective
	var best *trialResult
	lvl := o.Own
	if o.ConfirmedAt == "escalation" && o.Escalation != nil {
		lvl = *o.Escalation
	}
	for i := range rc.trials {
		for _, n := range lvl.Trials {
			if rc.trials[i].N == n && best == nil && isBadFor(rc.trials[i].Verdict.Class, h.PredictedVerdict) {
				best = &rc.trials[i]
			}
		}
	}
	hb, _ := json.Marshal(h)
	vb, _ := json.Marshal(map[string]any{"status": o.Status, "verdict": rc.confirmedClass(), "signals": o.Signals, "control_stable": o.ControlStable, "control_runs": o.ControlRuns})
	ser := ""
	if best != nil {
		ser = fmt.Sprintf("baseline goodput %.3f; min goodput in trigger %.3f; goodput at end of recovery %.3f; trigger %d s", best.Verdict.Metrics.G0, best.Verdict.Metrics.MinGTrigger, best.Verdict.Metrics.GRec, best.TriggerS)
	}
	m := rc.postModel()
	para, _, err := agents.AnalystParagraph(withRole(ctx, "analyst"), p, m, string(hb), string(vb), ser)
	rc.modelLog = append(rc.modelLog, modelCall{Role: "analyst", OK: err == nil, Error: errStr(err), SchemaOK: err == nil, CitationOK: err == nil})
	earlyAnalyst[rc] = analystOut{text: para, model: m, err: err}
}
