package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mohith26/redline/bench/harness"
)

func ip(n int) *int   { return &n }
func bp(b bool) *bool { return &b }

func fixture() *harness.BenchFile {
	f := &harness.BenchFile{Study: "S1", PlanKeyInfo: map[string]any{"engine_tree": "tree1"}}
	add := func(t, kind, m string, seed int, found bool, mech *bool, fp int, runs *int, wall float64, tok int, status string) {
		st := "NO_FINDING"
		if found || fp > 0 {
			st = "CONFIRMED"
		}
		f.Cells = append(f.Cells, harness.CellResult{Target: t, Kind: kind, Method: m, Seed: seed, Status: status, EngineTree: "tree1",
			FindingStatus: st, Found: found, MechanismCorrect: mech, FalsePositives: fp, RunsToFirstConf: runs, WallS: wall, Tokens: tok})
	}
	for s := 1; s <= 3; s++ {
		add("mailgate", "bug", "sweep", s, s != 2, nil, 0, ip(4+s), 1800+float64(s)*60, 0, "done")
		add("mailgate", "bug", "team", s, true, bp(s == 1), 0, ip(3), 2400, 5000+s, "done")
		add("retrystorm", "bug", "sweep", s, false, nil, 0, nil, 3700, 0, "timeout")
		add("retrystorm", "bug", "team", s, s == 3, bp(false), 0, ip(9), 2000, 7000, "done")
	}
	add("clean-go", "control", "sweep", 1, false, nil, 0, nil, 3000, 0, "done")
	add("clean-go", "control", "team", 1, false, bp(false), 1, nil, 2500, 6000, "done")
	// An errored cell and a stale-engine cell must be ignored.
	f.Cells = append(f.Cells, harness.CellResult{Target: "clean-go", Kind: "control", Method: "random", Seed: 1, Status: "error", EngineTree: "tree1"})
	f.Cells = append(f.Cells, harness.CellResult{Target: "mailgate", Kind: "bug", Method: "random", Seed: 1, Status: "done", EngineTree: "old", Found: true})
	return f
}

func TestReportNumbersPassNumcheck(t *testing.T) {
	f := fixture()
	cells := selectCells(f, false)
	if len(cells) != 14 {
		t.Fatalf("selected %d cells, want 14 (error and stale-engine cells excluded)", len(cells))
	}
	rep := build(f, cells, "results/S1.json")
	md := render(rep, "docs/figures/bench_s1_dotplot.svg")
	for _, want := range []string{"| mailgate | found 2 of 3, runs 5 to 7", "mech 1", "false positives 1 of 1", "timeouts 3", "0.00 to 0.50"} {
		if !strings.Contains(md, want) {
			t.Fatalf("missing %q in\n%s", want, md)
		}
	}
	for _, a := range rep.Aggregate {
		if a.Method == "team" && (a.FalsePositives != 1 || a.Precision != 0.8) {
			t.Fatalf("team aggregate %+v", a)
		}
	}
	svg := dotPlot(rep, cells)
	if strings.Count(svg, "<circle") != 14+3 {
		t.Fatalf("dot plot has %d circles", strings.Count(svg, "<circle"))
	}
	// numcheck must accept the generated tables against the summary JSON.
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "results"), 0o755)
	os.MkdirAll(filepath.Join(dir, "docs"), 0o755)
	writeJSON(filepath.Join(dir, "results", "S1_summary.json"), rep)
	os.WriteFile(filepath.Join(dir, "docs", "BENCH.md"), []byte("# Bench\n\n"+md), 0o644)
	cmd := exec.Command("go", "run", "../numcheck", "-root", dir, "docs/BENCH.md")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("numcheck rejected the generated report: %v\n%s\n%s", err, out, md)
	}
}
