package harness

import (
	"os"
	"path/filepath"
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

func TestAggregateZooReadsRunFilesAndStubs(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// run file (--out): file status "partial" describes the 15-target run
	write("liarhealth", `{"status":"partial","redline_commit":"abc","status_note":"PASS. note","targets":[{"name":"liarhealth","kind":"bug","pass":true,"trigger_matched_count":3,"baseline_stable_count":3,"baseline_verdicts":["STABLE","STABLE","STABLE"],"finished_at":"2026-12-01T00:02:16Z"}]}`)
	write("herdlock", `{"status":"partial","targets":[{"name":"herdlock","kind":"bug","pass":false,"finished_at":"x"}]}`)
	write("coldstart", `{"status":"partial","targets":[{"name":"coldstart","kind":"bug","pass":false,"finished_at":""}]}`)
	write("fanout", `{"name":"fanout","status":"NOT_RUN","status_note":"never validated"}`)
	write("stampede", `{"status":"partial","targets":[{"name":"other","pass":true,"finished_at":"x"}]}`)
	agg := AggregateZoo(dir, "results/zoo_validation")
	got := map[string]ZooAggEntry{}
	for _, e := range agg.Targets {
		got[e.Target] = e
	}
	if e := got["liarhealth"]; e.State != "PASS" || !e.Pass || e.Name != "liarhealth" || e.Format != "run_file" || e.TriggerMatched != 3 || e.RedlineCommit != "abc" || e.Note != "PASS. note" {
		t.Fatalf("liarhealth %+v", e)
	}
	if e := got["herdlock"]; e.State != "FAIL" || e.Pass {
		t.Fatalf("herdlock %+v", e)
	}
	if e := got["coldstart"]; e.State != "IN_PROGRESS" {
		t.Fatalf("coldstart %+v", e)
	}
	if e := got["fanout"]; e.State != "NOT_RUN" || e.Note != "never validated" || !strings.Contains(agg.Summary["fanout"], "never validated") {
		t.Fatalf("fanout %+v %q", e, agg.Summary["fanout"])
	}
	if e := got["stampede"]; e.State != "MISSING" {
		t.Fatalf("stampede (no entry for it) %+v", e)
	}
	if agg.Totals["PASS"] != 1 || agg.Totals["NOT_RUN"] != 1 || agg.Status != "partial" {
		t.Fatalf("totals %v", agg.Totals)
	}
}

func TestAggregateFeedsValidationGate(t *testing.T) {
	dir := t.TempDir()
	r := ZooResult{Name: "mailgate", Kind: "bug", Pass: true, TriggerMatched: 3, BaselineStable: 3, FinishedAt: "x"}
	if err := WriteTargetDoc(dir, ZooTargetDoc{Target: "mailgate", Status: "finished", Pass: true, Result: r}); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "agg.json")
	if _, err := WriteAggregate(dir, "x", out); err != nil {
		t.Fatal(err)
	}
	gate, err := ValidationGate(out)
	if err != nil {
		t.Fatal(err)
	}
	if ok, why := gate("mailgate", AnswerKey{Kind: "bug"}); !ok {
		t.Fatalf("mailgate gated out: %s", why)
	}
	if ok, _ := gate("retrystorm", AnswerKey{Kind: "bug"}); ok {
		t.Fatal("missing target passed the gate")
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
