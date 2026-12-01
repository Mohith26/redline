package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repo builds a scratch repo with results/a.json, results/superseded/old.json,
// and the given files.
func repo(t *testing.T, files map[string]string) (string, *Checker) {
	t.Helper()
	dir := t.TempDir()
	base := map[string]string{
		"results/a.json":            `{"goodput": 0.9064, "rows": [{"cores": 8, "g": 0.0}, {"cores": 2, "g": 1.0}], "pct": 80, "frac": 0.66, "big": 14713, "by": {"two words": 41.2}}`,
		"results/superseded/x.json": `{"old": 777}`,
	}
	for k, v := range files {
		base[k] = v
	}
	for name, body := range base {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c, err := NewChecker(dir, filepath.Join(dir, "results"))
	if err != nil {
		t.Fatal(err)
	}
	return dir, c
}

func check(t *testing.T, md string) []Problem {
	t.Helper()
	dir, c := repo(t, map[string]string{"doc.md": md})
	probs, err := c.CheckFile(filepath.Join(dir, "doc.md"))
	if err != nil {
		t.Fatal(err)
	}
	return probs
}

func nums(ps []Problem) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Number)
	}
	return out
}

func TestUnmatchedNumberFails(t *testing.T) {
	ps := check(t, "Goodput was 0.42 after the fix.\n")
	if len(ps) != 1 || ps[0].Number != "0.42" || ps[0].Line != 1 {
		t.Fatalf("want one problem for 0.42 on line 1, got %v", ps)
	}
}

func TestDisplayedPrecision(t *testing.T) {
	// 0.906 and 0.91 both round 0.9064; 0.907 does not.
	ps := check(t, "A 0.906 B 0.91 C 0.907\n")
	if got := nums(ps); len(got) != 1 || got[0] != "0.907" {
		t.Fatalf("want only 0.907 flagged, got %v", got)
	}
}

func TestPercentMatchesFractionOrPercent(t *testing.T) {
	// 66% matches 0.66; 80% matches 80; 81% matches neither.
	ps := check(t, "citation accuracy 66% vs 80% vs 81%\n")
	if got := nums(ps); len(got) != 1 || got[0] != "81%" {
		t.Fatalf("want only 81%% flagged, got %v", got)
	}
}

func TestThousandsSeparator(t *testing.T) {
	if ps := check(t, "It sent 14,713 requests.\n"); len(ps) != 0 {
		t.Fatalf("14,713 should match 14713: %v", ps)
	}
}

func TestSupersededIsNotASource(t *testing.T) {
	if ps := check(t, "Old value 777.\n"); len(ps) != 1 {
		t.Fatalf("results/superseded must not back numbers: %v", ps)
	}
}

func TestInputsFileScopeAndSectionScope(t *testing.T) {
	md := `<!-- inputs: port=7070 -->
# Title
Serve on 7070.
## A
<!-- inputs: budget=30 -->
Budget 30 runs, port 7070.
## B
Budget 30 again.
`
	ps := check(t, md)
	if len(ps) != 1 || ps[0].Number != "30" || ps[0].Line != 8 {
		t.Fatalf("want only line 8 '30' flagged (section scope ended), got %v", ps)
	}
}

func TestInputsApplyFromDeclarationOn(t *testing.T) {
	md := "# T\nValue 30 here.\n<!-- inputs: n=30 -->\nValue 30 here.\n"
	ps := check(t, md)
	if len(ps) != 1 || ps[0].Line != 2 {
		t.Fatalf("a declaration covers the rest of its section only: %v", ps)
	}
}

func TestSrcStrictMode(t *testing.T) {
	md := `# R
<!-- src: results/a.json#goodput -->
At 8 cores goodput was 0.906 and 14713 requests ran.
`
	// 8 is bare single digit (exempt). 0.906 matches the src. 14713 is in
	// results but NOT in the src list, so strict mode flags it.
	ps := check(t, md)
	if got := nums(ps); len(got) != 1 || got[0] != "14713" {
		t.Fatalf("strict src mode should flag 14713 only, got %v", ps)
	}
}

func TestSrcOnProseLineDoesNotLeakDown(t *testing.T) {
	md := "# R\nGoodput 0.906 <!-- src: results/a.json#goodput -->\nThere were 14713 requests.\n"
	if ps := check(t, md); len(ps) != 0 {
		t.Fatalf("a src on a prose line covers only that line: %v", ps)
	}
}

func TestSrcPathSyntax(t *testing.T) {
	md := "# R\nCores <!-- src: results/a.json#rows[1].cores, results/a.json#by[\"two words\"] --> 2.0 and 41.2.\n"
	if ps := check(t, md); len(ps) != 0 {
		t.Fatalf("index and quoted-key paths should resolve: %v", ps)
	}
}

func TestBadSrcReported(t *testing.T) {
	for _, md := range []string{
		"x <!-- src: results/a.json#nope --> 5.5\n",
		"x <!-- src: results/superseded/x.json#old --> 777\n",
		"x <!-- src: results/missing.json#a --> 5.5\n",
	} {
		ps := check(t, md)
		found := false
		for _, p := range ps {
			if strings.HasPrefix(p.Reason, "bad src reference") {
				found = true
			}
		}
		if !found {
			t.Fatalf("%q: want a bad src problem, got %v", md, ps)
		}
	}
}

func TestExemptions(t *testing.T) {
	md := "<!-- inputs: x=1 -->\n" + strings.Join([]string{
		"## 3.1 Section heading",
		"1. first item",
		"| --- | --- |",
		"See Section 8.2 and 8.3, constraint 9.",
		"Run `redline serve --port 7391` or see [docs](https://example.com/a/123).",
		"Model qwen2.5:7b, p99, S1, M3, G0, OSDI'22, GPT-4, 64x64 grid, 2D map.",
		"Bronson et al., HotOS 2021. Reported Nov 12-13, 2026 and on 2026-11-30 at 0:20.",
		"A file results/S4.json and web/public/bundles/retrystorm-agg-100-1796031468067608000.replay.json.gz.",
		"Single digits 2 of 3 are exempt.",
		"```",
		"code block 12345",
		"```",
		"inv_20261130092945_46346 is an id.",
	}, "\n")
	if ps := check(t, md); len(ps) != 0 {
		t.Fatalf("all of these should be exempt, got %v", ps)
	}
}

func TestRangeIsChecked(t *testing.T) {
	// 0.25x-4x is a range of two numbers; both are checked.
	ps := check(t, "load 0.25x-4x\n")
	if got := nums(ps); len(got) != 2 {
		t.Fatalf("want both range ends flagged, got %v", got)
	}
}

func TestUnitsAndRatios(t *testing.T) {
	md := "<!-- inputs: a=500ms, b=1.4x, c=15% -->\nTimeout 500ms, 500 ms, surge 1.4x, margin 15% and 15 percent.\n"
	if ps := check(t, md); len(ps) != 0 {
		t.Fatalf("declared values with units should match: %v", ps)
	}
	if ps := check(t, "Surge 3x.\n"); len(ps) != 1 {
		t.Fatalf("single-digit ratio 3x must be checked: %v", ps)
	}
}

func TestJSONCopy(t *testing.T) {
	dir, c := repo(t, map[string]string{
		"web/public/copy.json": `{"numcheck_inputs": "dur=60", "samples": [{"title": "run at 1.99x", "detail": "60 s recorded, goodput 0.906, file a-100-200.json.gz", "n": 12345}]}`,
	})
	ps, err := c.CheckFile(filepath.Join(dir, "web/public/copy.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 1 || ps[0].Number != "1.99x" || ps[0].Where != "samples[0].title" {
		t.Fatalf("want only 1.99x in samples[0].title flagged (numeric JSON values are data), got %v", ps)
	}
}

func TestDefaultTargets(t *testing.T) {
	dir, _ := repo(t, map[string]string{
		"README.md":               "x",
		"docs/DESIGN.md":          "x",
		"docs/img/README.md":      "x",
		"web/src/copy.json":       "{}",
		"web/public/b/i.json":     "{}",
		"web/src/a.replay.gz":     "",
		"web/node_modules/x.json": "{}",
	})
	got := strings.Join(DefaultTargets(dir), ",")
	for _, want := range []string{"README.md", "docs/DESIGN.md", "web/src/copy.json", "web/public/b/i.json"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s in %s", want, got)
		}
	}
	if strings.Contains(got, "docs/img") || strings.Contains(got, "node_modules") {
		t.Fatalf("unexpected target in %s", got)
	}
}

func TestSrcSubdirAllowedSupersededNot(t *testing.T) {
	dir, c := repo(t, map[string]string{
		"results/zoo_validation/m.json": `{"result": {"baseline_rps": 130}}`,
		"doc.md": "# R\nBaseline <!-- src: results/zoo_validation/m.json#result.baseline_rps --> 130 rps.\nOnly by reference: 130.\n",
	})
	probs, err := c.CheckFile(filepath.Join(dir, "doc.md"))
	if err != nil {
		t.Fatal(err)
	}
	// Line 2 is backed by the src reference; line 3 is not, because
	// subdirectory files are sources only through an explicit src reference.
	if len(probs) != 1 || probs[0].Line != 3 {
		t.Fatalf("want only line 3 flagged, got %v", probs)
	}
	for _, f := range []string{"results/superseded/x.json", "results/a/b/c.json", "results/../x.json", "other/a.json"} {
		if srcFileOK(f) {
			t.Errorf("srcFileOK(%q) = true, want false", f)
		}
	}
}
