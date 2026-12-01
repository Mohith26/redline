// bench-report regenerates the S1 tables in docs/BENCH.md (between
// <!-- BENCH_RESULTS_BEGIN --> and <!-- BENCH_RESULTS_END -->), a compact dot
// plot (one dot per seed, per target x method) as SVG, and
// results/S1_summary.json holding every number the tables print, so
// tools/numcheck can match each displayed number to a results file.
//
// Input is the runner's results file (bench/harness BenchFile). Only finished
// cells (status done or timeout) are used, the latest per (target, method,
// seed); by default only cells from the plan's engine tree, so a matrix that
// straddles an engine change never mixes engines silently.
//
// Usage: go run ./tools/bench-report -in results/S1.json -out docs/BENCH.md \
//
//	-svg docs/figures/bench_s1_dotplot.svg -summary results/S1_summary.json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Mohith26/redline/bench/harness"
)

var methodOrder = []string{"random", "sweep", "single_agent", "team", "extractor"}
var methodLabel = map[string]string{"random": "M0 random", "sweep": "M1 sweep", "single_agent": "M2 single agent", "team": "M3 team", "extractor": "extractor (baseline)"}

func main() {
	in := flag.String("in", "results/S1.json", "S1 results file")
	out := flag.String("out", "docs/BENCH.md", "markdown file to patch ('' = print to stdout)")
	svg := flag.String("svg", "docs/figures/bench_s1_dotplot.svg", "dot plot output ('' = skip)")
	summaryOut := flag.String("summary", "results/S1_summary.json", "summary JSON with every displayed number ('' = skip)")
	allEngines := flag.Bool("all-engines", false, "include finished cells from other engine trees")
	flag.Parse()

	f, err := harness.LoadBenchFile(*in)
	if err != nil {
		die(err)
	}
	cells := selectCells(f, *allEngines)
	if len(cells) == 0 {
		if *out == "" {
			die(fmt.Errorf("no finished cells in %s", *in))
		}
		// No S1 data yet: replace any stale table with a number-free note so
		// docs never show results that no committed results file backs.
		doc, err := os.ReadFile(*out)
		if err != nil {
			die(err)
		}
		note := "<!-- BENCH_RESULTS_BEGIN -->\n## S1 results\n\nNot run yet on the validated zoo and the current engine. `scripts/s1_bench.sh` writes " + *in + " and `go run ./tools/bench-report` regenerates this section from it.\n<!-- BENCH_RESULTS_END -->\n"
		if err := os.WriteFile(*out, []byte(replaceSection(string(doc), "BENCH_RESULTS_BEGIN", "BENCH_RESULTS_END", note)), 0o644); err != nil {
			die(err)
		}
		fmt.Printf("patched %s: no finished cells in %s, wrote the not-run note\n", *out, *in)
		return
	}
	rep := build(f, cells, *in)
	md := render(rep, *svg)
	if *summaryOut != "" {
		writeJSON(*summaryOut, rep)
	}
	if *svg != "" {
		if err := os.MkdirAll(filepath.Dir(*svg), 0o755); err != nil {
			die(err)
		}
		if err := os.WriteFile(*svg, []byte(dotPlot(rep, cells)), 0o644); err != nil {
			die(err)
		}
	}
	if *out == "" {
		fmt.Print(md)
		return
	}
	doc, err := os.ReadFile(*out)
	if err != nil {
		die(err)
	}
	if err := os.WriteFile(*out, []byte(replaceSection(string(doc), "BENCH_RESULTS_BEGIN", "BENCH_RESULTS_END", md)), 0o644); err != nil {
		die(err)
	}
	fmt.Printf("patched %s (%d cells, %d targets, %d methods)\n", *out, len(cells), len(rep.Targets), len(rep.Methods))
}

func selectCells(f *harness.BenchFile, all bool) []harness.CellResult {
	tree := ""
	if f.PlanKeyInfo != nil && !all {
		tree = fmt.Sprint(f.PlanKeyInfo["engine_tree"])
	}
	type k struct {
		t, m string
		s    int
	}
	latest := map[k]harness.CellResult{}
	var order []k
	for _, c := range f.Cells {
		if !c.Finished() || (tree != "" && c.EngineTree != tree) {
			continue
		}
		key := k{c.Target, c.Method, c.Seed}
		if _, ok := latest[key]; !ok {
			order = append(order, key)
		}
		latest[key] = c
	}
	var out []harness.CellResult
	for _, key := range order {
		out = append(out, latest[key])
	}
	return out
}

// Pair holds a target x method entry.
type Pair struct {
	Target         string    `json:"target"`
	Kind           string    `json:"kind"`
	Method         string    `json:"method"`
	N              int       `json:"n"`
	Found          int       `json:"found"`
	Mechanism      int       `json:"mechanism_correct"`
	MechanismN     int       `json:"mechanism_scored"`
	FalsePositives int       `json:"false_positives"`
	Timeouts       int       `json:"timeouts"`
	RunsToFirst    []float64 `json:"runs_to_first_confirmation"`
	RunsMin        float64   `json:"runs_to_first_min"`
	RunsMax        float64   `json:"runs_to_first_max"`
	WallMinMin     float64   `json:"wall_min_minutes"`
	WallMaxMin     float64   `json:"wall_max_minutes"`
	TokensMedian   float64   `json:"tokens_median"`
	Seeds          []int     `json:"seeds"`
}

// MethodAgg is one method's aggregate with min-max across seeds.
type MethodAgg struct {
	Method           string    `json:"method"`
	Seeds            []int     `json:"seeds"`
	NSeeds           int       `json:"n_seeds"`
	BugCells         int       `json:"bug_cells"`
	ControlCells     int       `json:"control_cells"`
	Found            int       `json:"found"`
	Mechanism        int       `json:"mechanism_correct"`
	MechanismN       int       `json:"mechanism_scored"`
	FalsePositives   int       `json:"false_positives"`
	Confirmed        int       `json:"confirmed_total"`
	RecallPerSeed    []float64 `json:"recall_per_seed"`
	RecallMin        float64   `json:"recall_min"`
	RecallMax        float64   `json:"recall_max"`
	MechPerSeed      []float64 `json:"mechanism_accuracy_per_seed,omitempty"`
	MechMin          float64   `json:"mechanism_accuracy_min"`
	MechMax          float64   `json:"mechanism_accuracy_max"`
	Precision        float64   `json:"precision"`
	MedianRunsToConf float64   `json:"median_runs_to_first_confirmation"`
	MedianWallMin    float64   `json:"median_wall_minutes"`
	MedianTokens     float64   `json:"median_tokens"`
	USD              float64   `json:"usd_total"`
}

// Report is results/S1_summary.json.
type Report struct {
	Study       string         `json:"study"`
	Source      string         `json:"source"`
	EngineTree  string         `json:"engine_tree"`
	Cells       int            `json:"cells"`
	BugTargets  int            `json:"bug_targets"`
	Controls    int            `json:"controls"`
	Targets     []string       `json:"targets"`
	Methods     []string       `json:"methods"`
	Pairs       []Pair         `json:"pairs"`
	Aggregate   []MethodAgg    `json:"aggregate"`
	Environment map[string]any `json:"environment"`
}

func build(f *harness.BenchFile, cells []harness.CellResult, src string) Report {
	rep := Report{Study: f.Study, Source: src, Cells: len(cells), Environment: f.Environment}
	if f.PlanKeyInfo != nil {
		rep.EngineTree = fmt.Sprint(f.PlanKeyInfo["engine_tree"])
	}
	kind := map[string]string{}
	methods := map[string]bool{}
	for _, c := range cells {
		kind[c.Target] = c.Kind
		methods[c.Method] = true
	}
	var ctl []string
	for t, k := range kind {
		if k == "control" {
			ctl = append(ctl, t)
		} else {
			rep.Targets = append(rep.Targets, t)
		}
	}
	sort.Strings(rep.Targets)
	sort.Strings(ctl)
	rep.BugTargets, rep.Controls = len(rep.Targets), len(ctl)
	rep.Targets = append(rep.Targets, ctl...)
	for _, m := range methodOrder {
		if methods[m] {
			rep.Methods = append(rep.Methods, m)
		}
	}
	for _, t := range rep.Targets {
		for _, m := range rep.Methods {
			p := Pair{Target: t, Kind: kind[t], Method: m}
			var walls, toks []float64
			for _, c := range cells {
				if c.Target != t || c.Method != m {
					continue
				}
				p.N++
				p.Seeds = append(p.Seeds, c.Seed)
				if c.Found {
					p.Found++
				}
				if c.MechanismCorrect != nil && c.Kind == "bug" {
					p.MechanismN++
					if *c.MechanismCorrect {
						p.Mechanism++
					}
				}
				p.FalsePositives += c.FalsePositives
				if c.Status == "timeout" {
					p.Timeouts++
				}
				if c.Found && c.RunsToFirstConf != nil {
					p.RunsToFirst = append(p.RunsToFirst, float64(*c.RunsToFirstConf))
				}
				walls = append(walls, round(c.WallS/60, 0))
				toks = append(toks, float64(c.Tokens))
			}
			if p.N == 0 {
				continue
			}
			p.RunsMin, p.RunsMax = minMax(p.RunsToFirst)
			p.WallMinMin, p.WallMaxMin = minMax(walls)
			p.TokensMedian = median(toks)
			rep.Pairs = append(rep.Pairs, p)
		}
	}
	for _, m := range rep.Methods {
		rep.Aggregate = append(rep.Aggregate, aggregate(m, cells))
	}
	return rep
}

func aggregate(m string, cells []harness.CellResult) MethodAgg {
	a := MethodAgg{Method: m}
	seedSet := map[int]bool{}
	var runs, walls, toks []float64
	for _, c := range cells {
		if c.Method != m {
			continue
		}
		seedSet[c.Seed] = true
		walls = append(walls, round(c.WallS/60, 0))
		toks = append(toks, float64(c.Tokens))
		a.USD += c.USD
		if c.Kind == "control" {
			a.ControlCells++
			a.FalsePositives += c.FalsePositives
			a.Confirmed += c.FalsePositives
			continue
		}
		a.BugCells++
		if strings.HasPrefix(c.FindingStatus, "CONFIRMED") {
			a.Confirmed++
		}
		if c.Found {
			a.Found++
			if c.RunsToFirstConf != nil {
				runs = append(runs, float64(*c.RunsToFirstConf))
			}
		}
		if c.MechanismCorrect != nil {
			a.MechanismN++
			if *c.MechanismCorrect {
				a.Mechanism++
			}
		}
	}
	for s := range seedSet {
		a.Seeds = append(a.Seeds, s)
	}
	sort.Ints(a.Seeds)
	a.NSeeds = len(a.Seeds)
	for _, s := range a.Seeds {
		var bug, found, mech, mechN int
		for _, c := range cells {
			if c.Method != m || c.Seed != s || c.Kind == "control" {
				continue
			}
			bug++
			if c.Found {
				found++
			}
			if c.MechanismCorrect != nil {
				mechN++
				if *c.MechanismCorrect {
					mech++
				}
			}
		}
		if bug > 0 {
			a.RecallPerSeed = append(a.RecallPerSeed, round(float64(found)/float64(bug), 2))
		}
		if mechN > 0 {
			a.MechPerSeed = append(a.MechPerSeed, round(float64(mech)/float64(mechN), 2))
		}
	}
	a.RecallMin, a.RecallMax = minMax(a.RecallPerSeed)
	a.MechMin, a.MechMax = minMax(a.MechPerSeed)
	if a.Confirmed > 0 {
		a.Precision = round(float64(a.Found)/float64(a.Confirmed), 2)
	}
	a.MedianRunsToConf = median(runs)
	a.MedianWallMin = round(median(walls), 0)
	a.MedianTokens = median(toks)
	return a
}

func render(r Report, svgPath string) string {
	var b strings.Builder
	b.WriteString("<!-- BENCH_RESULTS_BEGIN -->\n")
	b.WriteString("## S1 results (generated by tools/bench-report from " + r.Source + ")\n\n")
	fmt.Fprintf(&b, "Cells: %d. Bug targets: %d. Controls: %d. Engine tree `%s`. Every number below is in results/S1_summary.json.\n\n", r.Cells, r.BugTargets, r.Controls, shortHash(r.EngineTree))
	b.WriteString("Per target and method: found k of n seeds (controls: false positives k of n), then runs to first confirmation over found seeds and wall minutes, each as min to max. Agent methods add mech k (mechanism correct).\n\n")
	if svgPath != "" {
		b.WriteString("![S1 dot plot](figures/" + filepath.Base(svgPath) + ")\n\n")
	}
	b.WriteString("| target |")
	for _, m := range r.Methods {
		b.WriteString(" " + methodLabel[m] + " |")
	}
	b.WriteString("\n|---|")
	for range r.Methods {
		b.WriteString("---|")
	}
	b.WriteString("\n")
	for _, t := range r.Targets {
		b.WriteString("| " + t + " |")
		for _, m := range r.Methods {
			p, ok := findPair(r, t, m)
			if !ok {
				b.WriteString(" not run |")
				continue
			}
			var cell string
			if p.Kind == "control" {
				cell = fmt.Sprintf("false positives %d of %d", p.FalsePositives, p.N)
			} else {
				cell = fmt.Sprintf("found %d of %d", p.Found, p.N)
				if len(p.RunsToFirst) > 0 {
					cell += ", runs " + rangeStr(p.RunsMin, p.RunsMax, 0)
				}
				if p.MechanismN > 0 {
					cell += fmt.Sprintf(", mech %d", p.Mechanism)
				}
			}
			cell += ", " + rangeStr(p.WallMinMin, p.WallMaxMin, 0) + " min"
			if p.Timeouts > 0 {
				cell += fmt.Sprintf(", timeouts %d", p.Timeouts)
			}
			b.WriteString(" " + cell + " |")
		}
		b.WriteString("\n")
	}
	b.WriteString("\n### Aggregate (min to max across seeds)\n\n")
	b.WriteString("| method | seeds | recall | mechanism accuracy | precision | control false positives | median runs to first confirmation | median wall min | median tokens | USD |\n|---|---|---|---|---|---|---|---|---|---|\n")
	for _, a := range r.Aggregate {
		mech := "n/a (no mechanism)"
		if a.MechanismN > 0 {
			mech = rangeStr(a.MechMin, a.MechMax, 2)
		}
		prec := "no confirmations"
		if a.Confirmed > 0 {
			prec = fmt.Sprintf("%.2f", a.Precision)
		}
		runs := "none found"
		if a.Found > 0 {
			runs = fmt.Sprintf("%g", a.MedianRunsToConf)
		}
		recall := "no bug cells"
		if a.BugCells > 0 {
			recall = rangeStr(a.RecallMin, a.RecallMax, 2)
		}
		fmt.Fprintf(&b, "| %s | %d | %s | %s | %s | %d | %s | %g | %g | %g |\n", methodLabel[a.Method], a.NSeeds, recall, mech, prec, a.FalsePositives, runs, a.MedianWallMin, a.MedianTokens, a.USD)
	}
	b.WriteString("\nRecall is found bug cells over bug cells for one seed. Precision is found over all confirmed findings, controls included. Agent methods call a local model through Ollama, so dollars are zero.\n")
	b.WriteString("<!-- BENCH_RESULTS_END -->\n")
	return b.String()
}

func findPair(r Report, t, m string) (Pair, bool) {
	for _, p := range r.Pairs {
		if p.Target == t && p.Method == m {
			return p, true
		}
	}
	return Pair{}, false
}

func rangeStr(lo, hi float64, prec int) string {
	f := fmt.Sprintf("%%.%df", prec)
	if lo == hi {
		return fmt.Sprintf(f, lo)
	}
	return fmt.Sprintf(f+" to "+f, lo, hi)
}

// dotPlot draws targets (rows) x methods (columns), one dot per seed. Bug
// targets: filled red = found, hollow = not found. Controls: filled black =
// false positive, hollow = clean. Dashed outline = cell timed out.
func dotPlot(r Report, cells []harness.CellResult) string {
	const rowH, colW, left, top = 22, 120, 130, 46
	w := left + colW*len(r.Methods) + 20
	if w < 640 {
		w = 640
	}
	h := top + rowH*len(r.Targets) + 40
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" font-family="Helvetica,Arial,sans-serif" font-size="12">`+"\n", w, h, w, h)
	b.WriteString(`<rect width="100%" height="100%" fill="#ffffff"/>` + "\n")
	for i, m := range r.Methods {
		x := left + colW*i + colW/2
		fmt.Fprintf(&b, `<text x="%d" y="%d" text-anchor="middle" font-weight="600">%s</text>`+"\n", x, top-18, methodLabel[m])
	}
	for j, t := range r.Targets {
		y := top + rowH*j + rowH/2
		if j%2 == 0 {
			fmt.Fprintf(&b, `<rect x="0" y="%d" width="%d" height="%d" fill="#f4f4f4"/>`+"\n", y-rowH/2, w, rowH)
		}
		fmt.Fprintf(&b, `<text x="%d" y="%d" text-anchor="end" dominant-baseline="middle">%s</text>`+"\n", left-12, y, t)
		for i, m := range r.Methods {
			var cs []harness.CellResult
			for _, c := range cells {
				if c.Target == t && c.Method == m {
					cs = append(cs, c)
				}
			}
			sort.Slice(cs, func(a, b int) bool { return cs[a].Seed < cs[b].Seed })
			x0 := left + colW*i + colW/2 - (len(cs)-1)*7
			for k, c := range cs {
				x := x0 + k*14
				fill, stroke := "#ffffff", "#666666"
				switch {
				case c.Kind == "control" && c.FalsePositives > 0:
					fill, stroke = "#111111", "#111111"
				case c.Kind != "control" && c.Found:
					fill, stroke = "#d62828", "#d62828"
				}
				dash := ""
				if c.Status == "timeout" {
					dash = ` stroke-dasharray="2,2"`
				}
				fmt.Fprintf(&b, `<circle cx="%d" cy="%d" r="5" fill="%s" stroke="%s" stroke-width="1.5"%s><title>%s %s seed %d: %s</title></circle>`+"\n", x, y, fill, stroke, dash, t, m, c.Seed, c.FindingStatus)
			}
		}
	}
	ly := top + rowH*len(r.Targets) + 22
	fmt.Fprintf(&b, `<circle cx="%d" cy="%d" r="5" fill="#d62828"/><text x="%d" y="%d" dominant-baseline="middle">found</text>`+"\n", 20, ly, 30, ly)
	fmt.Fprintf(&b, `<circle cx="%d" cy="%d" r="5" fill="#fff" stroke="#666" stroke-width="1.5"/><text x="%d" y="%d" dominant-baseline="middle">not found, or clean control</text>`+"\n", 90, ly, 100, ly)
	fmt.Fprintf(&b, `<circle cx="%d" cy="%d" r="5" fill="#111"/><text x="%d" y="%d" dominant-baseline="middle">control false positive; one dot per seed; dashed = timeout</text>`+"\n", 270, ly, 280, ly)
	b.WriteString("</svg>\n")
	return b.String()
}

func minMax(xs []float64) (float64, float64) {
	if len(xs) == 0 {
		return 0, 0
	}
	lo, hi := xs[0], xs[0]
	for _, x := range xs {
		lo, hi = math.Min(lo, x), math.Max(hi, x)
	}
	return lo, hi
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

func round(x float64, p int) float64 {
	m := math.Pow(10, float64(p))
	return math.Round(x*m) / m
}

func shortHash(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func writeJSON(p string, v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		die(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		die(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		die(err)
	}
}

// replaceSection replaces everything between <!-- begin --> and <!-- end -->
// in src with replacement. If the markers are not present, appends to the end.
func replaceSection(src, begin, end, replacement string) string {
	beginMarker := "<!-- " + begin + " -->"
	endMarker := "<!-- " + end + " -->"
	bi := strings.Index(src, beginMarker)
	ei := strings.Index(src, endMarker)
	if bi < 0 || ei < 0 || ei < bi {
		return src + "\n\n" + replacement
	}
	return src[:bi] + strings.TrimSuffix(replacement, "\n") + src[ei+len(endMarker):]
}

func die(err error) {
	fmt.Fprintln(os.Stderr, "bench-report:", err)
	os.Exit(1)
}
