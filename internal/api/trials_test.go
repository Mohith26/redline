package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The fixture is a copy of two trials of a real engine run (sinkhole,
// inv_20261130223029_52897) kept under internal/replay/testdata.
const trialFixture = "../replay/testdata/trialruns/inv_20261130223029_52897"

func TestTrialRunsLoadVerdictsAndLeverTiming(t *testing.T) {
	inv, err := loadInvestigation(trialFixture)
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Runs) != 2 {
		t.Fatalf("want 2 trial runs, got %d", len(inv.Runs))
	}
	trig := inv.run("006-trigger")
	ctrl := inv.run("007-control")
	if trig == nil || ctrl == nil || trig.Trial == nil || ctrl.Trial == nil {
		t.Fatal("trial runs not loaded")
	}
	if trig.Trial.Verdict != "COLLAPSE_RECOVERED" || ctrl.Trial.Verdict != "STABLE" {
		t.Fatalf("verdicts %q %q", trig.Trial.Verdict, ctrl.Trial.Verdict)
	}
	if trig.Trial.Band == nil || trig.Trial.Band.Source != "lever events" || ctrl.Trial.Band != nil {
		t.Fatalf("bands: %+v / %+v", trig.Trial.Band, ctrl.Trial.Band)
	}
	if trig.Trial.Replicas != 6 || trig.Stats.Rows == 0 {
		t.Fatalf("replicas %d rows %d", trig.Trial.Replicas, trig.Stats.Rows)
	}
	b, err := buildBundle(inv, "006-trigger")
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Frames) != trig.Stats.Rows {
		t.Fatalf("frames %d rows %d", len(b.Frames), trig.Stats.Rows)
	}
}

func TestEdgeMapUnmeasuredCellsAreNull(t *testing.T) {
	inv := &Investigation{Runs: []RunInfo{{ID: "009-edgemap", Trial: &TrialMeta{N: 9}}}}
	raw := json.RawMessage(`{"axes":[{"lever":"load","values":[1,2]},{"lever":"duration_s","values":[5,10]}],
	  "grid":[["STABLE","UNMEASURED"],["ERROR","METASTABLE_STUCK"]],
	  "run_ids":[["x/trial/9",""],["",""]]}`)
	var m map[string]any
	if err := json.Unmarshal(edgeMapMeasured(raw, inv), &m); err != nil {
		t.Fatal(err)
	}
	g := m["grid"].([]any)
	if g[0].([]any)[1] != nil || g[1].([]any)[0] != nil || g[1].([]any)[1] != "METASTABLE_STUCK" {
		t.Fatalf("grid %v", g)
	}
	if m["cells_measured_shown"].(float64) != 2 {
		t.Fatalf("measured %v", m["cells_measured_shown"])
	}
	if m["runs"].([]any)[0].([]any)[0] != "009-edgemap" {
		t.Fatalf("runs %v", m["runs"])
	}
}

func TestExportPackWritesStaticFiles(t *testing.T) {
	out := t.TempDir()
	root := t.TempDir()
	// Copy the fixture under a runs dir so ExportPack can find it by id.
	dst := filepath.Join(root, "inv_20261130223029_52897")
	if err := copyTree(trialFixture, dst); err != nil {
		t.Fatal(err)
	}
	s, err := ExportPack(root, "inv_20261130223029_52897", out)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"pack.json.gz", "006-trigger.replay.json.gz", "007-control.replay.json.gz"} {
		if _, err := os.Stat(filepath.Join(out, "inv_20261130223029_52897", f)); err != nil {
			t.Fatalf("missing %s: %v", f, err)
		}
	}
	if s.Run == "" || s.Values["rows"] == 0 {
		t.Fatalf("sample %+v", s)
	}
}

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if fi.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
}
