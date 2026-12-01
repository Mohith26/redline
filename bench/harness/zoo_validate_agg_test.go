package harness

import (
	"strings"
	"testing"

	"github.com/Mohith26/redline/internal/judge"
)

func TestAggregateZooStatus(t *testing.T) {
	dir := t.TempDir()
	agg := AggregateZoo(dir, "results/zoo_validation")
	if agg.Status != "partial" || agg.Totals["MISSING"] != len(ZooTargets) {
		t.Fatalf("empty dir: status %s totals %v", agg.Status, agg.Totals)
	}
	for i, n := range ZooTargets {
		r := ZooResult{Name: n, Kind: "bug", Pass: true, FinishedAt: "x",
			BaselineAttempts: []string{"STABLE", "INCONCLUSIVE", "STABLE", "STABLE"},
			BaselineRuns:     []RunRecord{{Seed: 2, Verdict: "INCONCLUSIVE", InconclusiveCause: "generator lag: mean 0.03 > 0.02"}}}
		d := ZooTargetDoc{Target: n, Status: "finished", Pass: true, HarnessCommit: "h1", Result: r}
		if i == 0 {
			d.Status, d.Result.FinishedAt = "in_progress", ""
		}
		if err := WriteTargetDoc(dir, d); err != nil {
			t.Fatal(err)
		}
	}
	agg = AggregateZoo(dir, "results/zoo_validation")
	if agg.Status != "partial" || agg.Totals["IN_PROGRESS"] != 1 || agg.Totals["PASS"] != len(ZooTargets)-1 {
		t.Fatalf("one in progress: status %s totals %v", agg.Status, agg.Totals)
	}
	d, err := ReadTargetDoc(dir, ZooTargets[0])
	if err != nil {
		t.Fatal(err)
	}
	d.Status, d.Result.FinishedAt = "finished", "x"
	if err := WriteTargetDoc(dir, d); err != nil {
		t.Fatal(err)
	}
	agg = AggregateZoo(dir, "results/zoo_validation")
	if agg.Status != "complete" || len(agg.HarnessCommits) != 1 {
		t.Fatalf("all pass: status %s commits %v", agg.Status, agg.HarnessCommits)
	}
	if c := agg.Targets[1].InconclusiveCauses; len(c) != 1 || !strings.Contains(c[0], "generator lag") {
		t.Fatalf("causes %v", c)
	}
	d.Pass = false
	if err := WriteTargetDoc(dir, d); err != nil {
		t.Fatal(err)
	}
	if agg = AggregateZoo(dir, "x"); agg.Status != "partial" || agg.Totals["FAIL"] != 1 {
		t.Fatalf("one fail: status %s totals %v", agg.Status, agg.Totals)
	}
}

func TestInconclusiveCauseNamesGate(t *testing.T) {
	th := judge.DefaultThresholds()
	c := InconclusiveCause(judge.Metrics{GeneratorLagMean: 0.05, GeneratorLagMax: 0.4}, th, "r")
	if !strings.HasPrefix(c, "generator lag: mean 0.0500 > 0.02") {
		t.Fatal(c)
	}
	c = InconclusiveCause(judge.Metrics{BaselineCV: 0.08}, th, "r")
	if !strings.HasPrefix(c, "baseline CV: 0.0800 > 0.05") {
		t.Fatal(c)
	}
	if c = InconclusiveCause(judge.Metrics{}, th, "empty baseline window"); c != "empty baseline window" {
		t.Fatal(c)
	}
}
