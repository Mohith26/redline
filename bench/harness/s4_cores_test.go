//go:build s4cores

// s4_cores_test.go is Study S4 (spec Section 15): mailgate on the Section 7.2
// fleet (entry replicas behind rl-lb) at 1, 2, 4 and 8 cores per replica.
// For each core count it measures baseline throughput (no trigger, 1.0x) and
// the edge position: the smallest experiment load L at which the known
// trigger (truth.yaml env + capacity loss) gives a bad verdict, over a grid of
// load multipliers. Every run uses the same Section 8.1 protocol, judge and
// fleet as the zoo validation (zoo_validate*.go), with cpu_cores overridden.
//
// Run through scripts/s4_mailgate_cores.sh (holds a sandbox slot). Directly:
//
//	go test -tags=s4cores -run TestS4Cores -timeout 240m -v ./bench/harness/ \
//	  -args --s4-out=results/S4_fleet.json
package harness

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

var (
	s4Target = flag.String("s4-target", "mailgate", "target dir name under bench/targets")
	s4Cores  = flag.String("s4-cores", "1,2,4,8", "cores per entry replica")
	s4Loads  = flag.String("s4-loads", "1.0,1.25,1.5,1.75,2.0", "experiment load multipliers for the edge sweep")
	s4Out    = flag.String("s4-out", "results/S4_fleet.json", "results JSON")
	s4Budget = flag.Int("s4-budget-min", 220, "overall deadline in minutes")
	s4Seed   = flag.Int64("s4-seed", 4000, "base seed")
	s4Early  = flag.Bool("s4-early-stop", true, "stop a core count's sweep after two consecutive bad verdicts above the edge")
)

type s4Run struct {
	Load        float64  `json:"load"`
	Seed        int64    `json:"seed"`
	Verdict     string   `json:"verdict"`
	Bad         bool     `json:"bad"`
	G0          float64  `json:"g0"`
	MinGTrigger float64  `json:"min_g_trigger"`
	GRec        float64  `json:"g_rec"`
	LagMax      float64  `json:"generator_lag_max"`
	Levers      []string `json:"levers"`
	Error       string   `json:"error,omitempty"`
	WallS       float64  `json:"wall_s"`
}

type s4Row struct {
	Cores               int      `json:"cores"`
	BaselineVerdict     string   `json:"baseline_verdict"`
	BaselineCompletedRP float64  `json:"baseline_completed_rps"`
	BaselineOfferedRPS  float64  `json:"baseline_offered_rps"`
	BaselineGoodput     float64  `json:"baseline_goodput"`
	BaselineP99MS       float64  `json:"baseline_p99_ms"`
	EdgeLoad            *float64 `json:"edge_load"` // smallest L with a bad verdict; null = no bad verdict on the grid
	Sweep               []s4Run  `json:"sweep"`
}

func s4RepoRoot() (string, error) {
	d, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d, nil
		}
		p := filepath.Dir(d)
		if p == d {
			return "", fmt.Errorf("no go.mod above %s", d)
		}
		d = p
	}
}

func s4Floats(s string) []float64 {
	var out []float64
	for _, p := range splitList(s) {
		if v, err := strconv.ParseFloat(p, 64); err == nil {
			out = append(out, v)
		}
	}
	return out
}

func meanWindow(xs []float64, from, to int) float64 {
	if from < 0 {
		from = 0
	}
	if to > len(xs) {
		to = len(xs)
	}
	if to <= from {
		return 0
	}
	s := 0.0
	for _, x := range xs[from:to] {
		s += x
	}
	return round3(s / float64(to-from))
}

func TestS4Cores(t *testing.T) {
	root, err := s4RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "bench", "targets", *s4Target)
	tgt, err := loadZooTarget(dir)
	if err != nil {
		t.Fatal(err)
	}
	truth, err := loadZooTruth(dir) // the known trigger only; S4 is a study, not a detection run
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*s4Budget)*time.Minute)
	defer cancel()
	work := filepath.Join(os.TempDir(), "rl-s4-work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	rlLoad := filepath.Join(work, "rl-load")
	linuxLoad := filepath.Join(work, "rl-load-linux")
	for _, b := range []struct {
		out string
		env []string
	}{{rlLoad, nil}, {linuxLoad, []string{"GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0"}}} {
		c := exec.CommandContext(ctx, "go", "build", "-o", b.out, "./cmd/rl-load")
		c.Dir = root
		c.Env = append(os.Environ(), b.env...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("build rl-load: %v %s", err, out)
		}
	}
	if err := EnsureRLLBImage(ctx, root, false); err != nil {
		t.Fatalf("rl-lb image: %v", err)
	}
	opts := ValidateOptions{RepoRoot: root, BinaryRLLoad: rlLoad, LinuxRLLoad: linuxLoad, Repeats: 1, Profile: FastProfile(), WorkRoot: work, RunID: "s4"}
	accepted := truth.AcceptedVerdicts()
	project := "rl-s4-" + *s4Target
	fl, err := NewFleet(dir, filepath.Join(work, project), project, tgt)
	if err != nil {
		t.Fatal(err)
	}
	_ = fl.Down(ctx)
	if err := fl.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	defer fl.Down(context.Background())

	doc := map[string]any{
		"study":          "S4",
		"title":          "Core-count study on the fleet: baseline throughput and edge position at 1, 2, 4, 8 cores per replica",
		"target":         *s4Target,
		"run_at":         time.Now().UTC().Format(time.RFC3339),
		"redline_commit": strings.TrimSpace(gitOut(root, "rev-parse", "HEAD")),
		"target_tree":    gitOut(root, "rev-parse", "HEAD:bench/targets/"+*s4Target),
		"command":        "scripts/s4_mailgate_cores.sh (go test -tags=s4cores -run TestS4Cores ./bench/harness/ -args --s4-cores=" + *s4Cores + " --s4-loads=" + *s4Loads + " --s4-seed=" + strconv.FormatInt(*s4Seed, 10) + ")",
		"environment":    Environment(""),
		"profile":        opts.Profile,
		"replicas":       tgt.Replicas,
		"baseline_rps":   tgt.BaselineRPS,
		"lb":             fl.LB,
		"known_trigger":  truth.Known,
		"accepted_bad":   accepted,
		"seeds":          fmt.Sprintf("seed = %d + 100*cores + index", *s4Seed),
		"method":         "Fresh fleet per run. Baseline: control run (no trigger) at 1.0x with cpu_cores=c and the known trigger's client retry. Edge sweep: the known trigger (capacity loss + client retry) at experiment load L, cpu_cores=c. Edge = smallest L on the grid with a verdict in accepted_bad. INCONCLUSIVE runs are retried once with the next seed.",
	}
	var rows []s4Row
	save := func(status string) {
		doc["rows"] = rows
		doc["status"] = status
		doc["updated_at"] = time.Now().UTC().Format(time.RFC3339)
		b, _ := json.MarshalIndent(doc, "", "  ")
		out := *s4Out
		if !filepath.IsAbs(out) {
			out = filepath.Join(root, out)
		}
		_ = os.WriteFile(out, b, 0o644)
	}
	runOne := func(k ZooKnown, trig bool, seed int64) RunRecord {
		var r RunRecord
		for attempt := 0; attempt < 2; attempt++ {
			r = runRepeat(ctx, fl, k, trig, seed+int64(attempt), opts)
			if r.Verdict != "INCONCLUSIVE" && r.Verdict != "ERROR" {
				break
			}
		}
		return r
	}
	for _, cores := range s4Floats(*s4Cores) {
		c := int(cores)
		if ctx.Err() != nil {
			break
		}
		row := s4Row{Cores: c}
		base := truth.Known
		base.Env.CPUCores = c
		base.Trigger = ZooTrigger{Load: 1.0, DurationS: truth.Known.Trigger.DurationS}
		seed := *s4Seed + int64(100*c)
		br := runOne(base, false, seed)
		p := opts.Profile
		row.BaselineVerdict = br.Verdict
		row.BaselineCompletedRP = meanWindow(br.Completed, p.WarmupS, p.WarmupS+p.BaselineS)
		row.BaselineOfferedRPS = meanWindow(br.Offered, p.WarmupS, p.WarmupS+p.BaselineS)
		row.BaselineGoodput = round3(br.Metrics.G0)
		row.BaselineP99MS = round3(br.Metrics.P0MS)
		fmt.Printf("[S4] cores=%d baseline %s completed=%.1f rps goodput=%.3f p99=%.1fms\n", c, br.Verdict, row.BaselineCompletedRP, row.BaselineGoodput, row.BaselineP99MS)
		rows = append(rows, row)
		save("running")
		bad := 0
		for i, L := range s4Floats(*s4Loads) {
			if ctx.Err() != nil {
				break
			}
			k := truth.Known
			k.Env.CPUCores = c
			k.Trigger.Load = L
			s := seed + int64(10*(i+1))
			r := runOne(k, true, s)
			isBad := verdictIn(r.Verdict, accepted)
			sr := s4Run{Load: L, Seed: s, Verdict: r.Verdict, Bad: isBad, G0: round3(r.Metrics.G0), MinGTrigger: round3(r.Metrics.MinGTrigger),
				GRec: round3(r.Metrics.GRec), LagMax: round3(r.Metrics.GeneratorLagMax), Levers: r.Levers, Error: r.Err, WallS: round3(r.WallS)}
			row.Sweep = append(row.Sweep, sr)
			if isBad && row.EdgeLoad == nil {
				l := L
				row.EdgeLoad = &l
			}
			if isBad {
				bad++
			} else {
				bad = 0
			}
			rows[len(rows)-1] = row
			save("running")
			fmt.Printf("[S4] cores=%d L=%.2f %s minG=%.3f Grec=%.3f\n", c, L, r.Verdict, sr.MinGTrigger, sr.GRec)
			if *s4Early && bad >= 2 {
				break
			}
		}
	}
	status := "complete"
	if ctx.Err() != nil {
		status = "partial (deadline)"
	}
	save(status)
}
