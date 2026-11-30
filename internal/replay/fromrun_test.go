package replay

import (
	"path/filepath"
	"strings"
	"testing"
)

// The fixture under testdata/runs is a copy of a real `redline run`
// investigation directory (retrystorm, Nov 30 2026). Tests assert the
// bundle mirrors the recorded rows exactly.
const fixtureRun = "testdata/runs/inv_20261130092945_46346"

func realBundle(t *testing.T) *Bundle {
	t.Helper()
	top, err := TopologyFromRunDir(fixtureRun)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := ReadAgg(filepath.Join(fixtureRun, "agg-100-1796031468067608000.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return BuildFromAgg(top, rows, BuildOptions{RunID: "fixture", SLOMS: 500, BaselineRPS: 300})
}

func TestTopologyFromComposeDependsOn(t *testing.T) {
	top, err := TopologyFromRunDir(fixtureRun)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"gen->edge": false, "edge->api": false, "api->store": false}
	for _, e := range top.Edges {
		k := e.From + "->" + e.To
		if _, ok := want[k]; !ok {
			t.Fatalf("unexpected edge %s", k)
		}
		want[k] = true
	}
	for k, seen := range want {
		if !seen {
			t.Fatalf("missing edge %s", k)
		}
	}
	for _, n := range top.Nodes {
		if n.X <= 0 || n.X >= 1 || n.Y <= 0 || n.Y >= 1 {
			t.Fatalf("node %s not laid out: %+v", n.ID, n)
		}
	}
}

func TestBundleMirrorsMeasuredRows(t *testing.T) {
	rows, err := ReadAgg(filepath.Join(fixtureRun, "agg-100-1796031468067608000.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 60 {
		t.Fatalf("expected 60 rows after dropping the shutdown row, got %d", len(rows))
	}
	b := realBundle(t)
	if err := validate(b); err != nil {
		t.Fatalf("schema: %v", err)
	}
	for i, r := range rows {
		if got, want := b.Goodput[i][1], clamp01(r.Goodput); got != round3(want) {
			t.Fatalf("goodput[%d] = %v, want %v", i, got, want)
		}
		if f := *b.Frames[i].Edges["gen->edge"].Flow; f != round3(r.OfferedRPS) {
			t.Fatalf("flow[%d] = %v, want %v", i, f, r.OfferedRPS)
		}
	}
	// This run held load constant (the engine runs one rl-load invocation),
	// and the bundle must say so rather than imply the trigger was removed.
	var note string
	for _, e := range b.Events {
		if e.Kind == "load_note" {
			note = e.Label
		}
	}
	if !strings.Contains(note, "held constant") {
		t.Fatalf("load note should state load was held constant, got %q", note)
	}
	s := Stats(rows)
	if s.GoodputTail != 0 || s.FirstCollapseT < 0 {
		t.Fatalf("expected a collapse that stays down, got %+v", s)
	}
}

func TestInferWindows(t *testing.T) {
	if w := InferWindows(60); w.TriggerEnd != 40 || w.RecoveryEnd != 60 {
		t.Fatalf("standard windows wrong: %+v", w)
	}
	if w := InferWindows(24); w.BaselineEnd != 8 || w.TriggerEnd != 16 {
		t.Fatalf("fast windows wrong: %+v", w)
	}
}
