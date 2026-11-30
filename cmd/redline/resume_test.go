package main

import (
	"path/filepath"
	"testing"

	"github.com/Mohith26/redline/internal/judge"
	"github.com/Mohith26/redline/internal/types"
)

func TestEngineStateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	rc := &runCtx{runsDir: dir, method: "team", llmMode: "cassette", profile: "fast", runBudget: 12, tokenBudget: 9}
	h := types.Hypothesis{ID: "h1", PredictedVerdict: "METASTABLE", Signals: []string{"queue_unbounded"}}
	tr := trialResult{N: 3, Kind: "trigger", HypID: "h1", Verdict: judge.Verdict{Class: judge.MetastableStuck},
		ts: &judge.Timeseries{Ticks: []judge.Tick{{T: 0, Goodput: 1}}}}
	tr.Path = filepath.Join(dir, "trials", "003-trigger.json")
	if err := writeJSON(tr.Path, trialFile{trialResult: tr, Ticks: tr.ts.Ticks}); err != nil {
		t.Fatal(err)
	}
	rc.trials = []trialResult{tr}
	rc.outcomes = []hypOutcome{{Candidate: candidate{Hyp: h}, Effective: h, Status: StatusConfirmed, Own: levelResult{Bad: 2, Runs: 2, Trials: []int{3}}}}
	rc.runsUsed, rc.trialSeq = 5, 3
	rc.saveState()

	back := &runCtx{runsDir: dir}
	if err := back.loadState(); err != nil {
		t.Fatal(err)
	}
	if back.method != "team" || back.runBudget != 12 || back.runsUsed != 5 || back.trialSeq != 3 || back.resumes != 1 {
		t.Fatalf("scalars not restored: %+v", back)
	}
	if len(back.trials) != 1 || back.trials[0].ts == nil || len(back.trials[0].ts.Ticks) != 1 {
		t.Fatalf("trial timeseries not reloaded")
	}
	if back.finding == nil || back.finding.Status != StatusConfirmed || !back.decided("h1") {
		t.Fatalf("finding/decided not restored")
	}
}
