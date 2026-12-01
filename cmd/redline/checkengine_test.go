package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mohith26/redline/internal/judge"
	"github.com/Mohith26/redline/internal/types"
)

// fakeFleet answers like a fleet whose collapse edge on capacity_loss is
// edgeN: at or above it the hypothesis's predicted verdict, below it STABLE.
func fakeFleet(edgeN int, calls *[]string) engineTrialFn {
	return func(ctx context.Context, e scenarioEntry, h types.Hypothesis, kind string, th judge.Thresholds) (judge.Verdict, error) {
		*calls = append(*calls, kind+":"+triggerString(h))
		if int(get(h, "capacity_loss")) >= edgeN {
			return judge.Verdict{Class: judge.Metastable}, nil
		}
		return judge.Verdict{Class: judge.Stable}, nil
	}
}

func engineScenario(t *testing.T, entries string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "scenarios.yaml")
	os.WriteFile(p, []byte(entries), 0o644)
	return p
}

const engineHyp = `{"id":"h1","class":"lock_contention","predicted_verdict":"METASTABLE","trigger":{"load":1.5,"duration_s":20,"capacity_loss":{"n":2,"mode":"hang"}}}`

func TestCheckEngineBuggyFixedReverted(t *testing.T) {
	// Exported from a run: the buggy repro (METASTABLE at n=2) plus the fixed
	// worktree scenario (STABLE at n=2, edge lower bound n=3).
	sp := engineScenario(t, `{"scenarios":[
 {"name":"buggy","target_dir":"/tmp/x","expect_verdict":"METASTABLE","edge_lever":"capacity_loss","edge_redline":2,"hypothesis":`+engineHyp+`},
 {"name":"buggy_fixed","target_dir":"/tmp/x-fixed","expect_verdict":"STABLE","edge_lever":"capacity_loss","edge_redline":3,"hypothesis":`+engineHyp+`}]}`)
	var calls []string
	exp := func(ctx context.Context, e scenarioEntry, load float64, th judge.Thresholds) (judge.Verdict, error) {
		t.Fatal("hypothesis scenarios must not use the load-only path")
		return judge.Verdict{}, nil
	}
	// The buggy fleet tips at n=2; the fixed fleet never tips within range.
	both := func(ctx context.Context, e scenarioEntry, h types.Hypothesis, kind string, th judge.Thresholds) (judge.Verdict, error) {
		if strings.HasSuffix(e.TargetDir, "-fixed") {
			return fakeFleet(99, &calls)(ctx, e, h, kind, th)
		}
		return fakeFleet(2, &calls)(ctx, e, h, kind, th)
	}
	var buf bytes.Buffer
	if err := runCheckWith(context.Background(), sp, "", &buf, exp, both); err != nil {
		t.Fatalf("unchanged buggy target plus fixed worktree must pass: %v\n%s", err, buf.String())
	}
	// Edge probe on capacity_loss: 15% below 2 rounds down to 1; below 3 to 2.
	if !strings.Contains(buf.String(), "capacity_loss=1 (redline 2 - 15%)") || !strings.Contains(buf.String(), "capacity_loss=2 (redline 3 - 15%)") {
		t.Fatalf("edge probe settings:\n%s", buf.String())
	}
	// Revert the fix: the fixed worktree now behaves like the buggy fleet.
	buf.Reset()
	reverted := func(ctx context.Context, e scenarioEntry, h types.Hypothesis, kind string, th judge.Thresholds) (judge.Verdict, error) {
		return fakeFleet(2, &calls)(ctx, e, h, kind, th)
	}
	err := runCheckWith(context.Background(), sp, "", &buf, exp, reverted)
	if err == nil {
		t.Fatalf("reverted fix must fail:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "verdict worsened") || !strings.Contains(buf.String(), "bad more than 15% below") {
		t.Fatalf("expected repro worsened and edge failure on the fixed scenario:\n%s", buf.String())
	}
}

func TestEnrichScenariosAddsHypothesisAndFixed(t *testing.T) {
	dir := t.TempDir()
	sp := filepath.Join(dir, ".redline", "scenarios.yaml")
	os.MkdirAll(filepath.Dir(sp), 0o755)
	os.WriteFile(sp, []byte(`{"scenarios":[{"name":"t_h1","target_dir":"/abs/t","entry":"api","expect_verdict":"METASTABLE","load":1.5,"baseline_rps":100,"port":8080,"slo_ms":500}]}`), 0o644)
	h := types.Hypothesis{ID: "h1", PredictedVerdict: "METASTABLE", Trigger: types.Trigger{Load: 1.5, DurationS: 20, CapacityLoss: &types.CapacityLoss{N: 2, Mode: "hang"}}}
	rc := &runCtx{
		exportScenarios: sp, target: targetYAML{Replicas: 6}, worktree: filepath.Join(dir, "wt"),
		finding:    &hypOutcome{Effective: h},
		edges:      []leverEdge{{traceLever: traceLever{Name: "capacity_loss"}, Edge: 2}, {traceLever: traceLever{Name: "duration_s"}, Edge: 10}},
		fixApplied: true,
		verifyRec:  verifyRecord{Accepted: true, Trials: []int{7, 8, 9}, RetraceLever: "capacity_loss", EdgeAfterLowerBound: 3},
		trials: []trialResult{
			{N: 7, Verdict: judge.Verdict{Class: judge.Stable}},
			{N: 8, Verdict: judge.Verdict{Class: judge.DegradedRecovered}},
			{N: 9, Verdict: judge.Verdict{Class: judge.Stable}},
		},
	}
	if err := rc.enrichScenarios(); err != nil {
		t.Fatal(err)
	}
	sf, err := loadScenarios(sp)
	if err != nil {
		t.Fatal(err)
	}
	if len(sf.Scenarios) != 2 {
		t.Fatalf("want buggy + fixed scenarios, got %d", len(sf.Scenarios))
	}
	b, f := sf.Scenarios[0], sf.Scenarios[1]
	if b.Hypothesis == nil || b.Hypothesis.ID != "h1" || b.Replicas != 6 || b.EdgeLever != "capacity_loss" || b.EdgeRedline != 2 || len(b.Edges) != 2 || b.Entry != "api" {
		t.Fatalf("buggy scenario: %+v", b)
	}
	if f.Name != "t_h1_fixed" || f.TargetDir != rc.worktree || f.ExpectVerdict != string(judge.DegradedRecovered) || f.EdgeLever != "capacity_loss" || f.EdgeRedline != 3 {
		t.Fatalf("fixed scenario: %+v", f)
	}
}

func TestCheckUpdateRecordsFixedVerdictThenRevertFails(t *testing.T) {
	sp := engineScenario(t, `{"scenarios":[{"name":"s","target_dir":"/tmp/x","expect_verdict":"METASTABLE_LOAD_RECOVERABLE","edge_lever":"capacity_loss","edge_redline":2,"hypothesis":`+engineHyp+`}]}`)
	var calls []string
	stuck := func(ctx context.Context, e scenarioEntry, h types.Hypothesis, kind string, th judge.Thresholds) (judge.Verdict, error) {
		if int(get(h, "capacity_loss")) >= 2 {
			return judge.Verdict{Class: judge.MetastableStuck}, nil
		}
		return judge.Verdict{Class: judge.Stable}, nil
	}
	var buf bytes.Buffer
	// Unchanged buggy target: another METASTABLE subclass is not a regression.
	if err := runCheckWith(context.Background(), sp, "", &buf, nil, stuck); err != nil {
		t.Fatalf("METASTABLE_STUCK vs METASTABLE_LOAD_RECOVERABLE must pass: %v\n%s", err, buf.String())
	}
	// A fix lands; --update records STABLE.
	checkUpdate = true
	defer func() { checkUpdate = false }()
	buf.Reset()
	if err := runCheckWith(context.Background(), sp, "", &buf, nil, fakeFleet(99, &calls)); err != nil {
		t.Fatalf("update: %v\n%s", err, buf.String())
	}
	sf, _ := loadScenarios(sp)
	if sf.Scenarios[0].ExpectVerdict != "STABLE" || sf.Scenarios[0].Hypothesis == nil {
		t.Fatalf("not recorded: %+v", sf.Scenarios[0])
	}
	checkUpdate = false
	// Fixed target passes; reverting the fix fails.
	buf.Reset()
	if err := runCheckWith(context.Background(), sp, "", &buf, nil, fakeFleet(99, &calls)); err != nil {
		t.Fatalf("fixed must pass: %v", err)
	}
	buf.Reset()
	if err := runCheckWith(context.Background(), sp, "", &buf, nil, stuck); err == nil || !strings.Contains(buf.String(), "verdict worsened") {
		t.Fatalf("revert must fail:\n%s", buf.String())
	}
}
