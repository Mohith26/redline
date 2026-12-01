//go:build wildvalidate

// baseline_validate_test.go checks that each wild target runs as a Redline
// fleet and is STABLE at its baseline rate in 3 of 3 runs (spec Section 15,
// S6). It reuses the zoo validation harness in control mode with no triggers,
// so the fleet shape, lb defaults, fast profile and judge are identical to the
// zoo. The harness reads a truth.yaml; for wild targets the test writes a
// baseline-only stub (kind: control, gitignored) and removes it afterwards.
// There is no answer key for wild targets.
//
//	go test -tags=wildvalidate -run TestWildBaseline -timeout 120m -v ./bench/wild/ \
//	  -args --targets=openfga,dex --out=results/S6_baseline.json
package wild

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mohith26/redline/bench/harness"
)

var (
	flagTargets = flag.String("targets", "openfga,dex,postgrest,memos,hasura", "comma-separated wild target names")
	flagOut     = flag.String("out", "results/S6_baseline.json", "results JSON (upserted per target)")
	flagRepeats = flag.Int("repeats", 3, "baseline repeats")
	flagBudget  = flag.Int("budget-min", 100, "overall deadline in minutes")
)

func repoRoot() (string, error) {
	d, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(d, "cmd", "rl-lb", "Dockerfile")); err == nil {
			return d, nil
		}
		p := filepath.Dir(d)
		if p == d {
			return "", fmt.Errorf("repo root not found")
		}
		d = p
	}
}

type baselineDoc struct {
	Study     string                       `json:"study"`
	Command   string                       `json:"command"`
	EngineSHA string                       `json:"engine_commit"`
	Profile   string                       `json:"profile"`
	Targets   map[string]harness.ZooResult `json:"targets"`
	UpdatedAt string                       `json:"updated_at"`
}

func gitHead(root string) string {
	out, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func TestWildBaseline(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	outPath := *flagOut
	if !filepath.IsAbs(outPath) {
		outPath = filepath.Join(root, outPath)
	}
	work := filepath.Join(root, "bench", "wild", ".runs")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*flagBudget)*time.Minute)
	defer cancel()
	if err := harness.EnsureRLLBImage(ctx, root, false); err != nil {
		t.Fatalf("rl-lb image: %v", err)
	}
	rlLoad := filepath.Join(work, "rl-load")
	linuxLoad := filepath.Join(work, "rl-load-linux")
	for _, b := range []struct{ out, goos string }{{rlLoad, ""}, {linuxLoad, "linux"}} {
		c := exec.CommandContext(ctx, "go", "build", "-o", b.out, "./cmd/rl-load")
		c.Dir = root
		c.Env = os.Environ()
		if b.goos != "" {
			c.Env = append(c.Env, "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
		}
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("build rl-load: %v %s", err, out)
		}
	}
	doc := baselineDoc{Targets: map[string]harness.ZooResult{}}
	if b, err := os.ReadFile(outPath); err == nil {
		_ = json.Unmarshal(b, &doc)
		if doc.Targets == nil {
			doc.Targets = map[string]harness.ZooResult{}
		}
	}
	doc.Study = "S6 wild run: baseline STABLE check under the Redline fleet"
	doc.Command = fmt.Sprintf("go test -tags=wildvalidate -run TestWildBaseline -timeout 120m -v ./bench/wild/ -args --targets=%s --repeats=%d --out=%s", *flagTargets, *flagRepeats, *flagOut)
	doc.EngineSHA = gitHead(root)
	doc.Profile = "fast"
	save := func() {
		doc.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		b, _ := json.MarshalIndent(doc, "", "  ")
		if err := os.WriteFile(outPath, append(b, '\n'), 0o644); err != nil {
			t.Errorf("write %s: %v", outPath, err)
		}
	}
	opts := harness.ValidateOptions{
		RepoRoot: root, BinaryRLLoad: rlLoad, Repeats: *flagRepeats, MaxExtra: 3,
		Profile: harness.FastProfile(), WorkRoot: work, RunID: fmt.Sprint(time.Now().Unix()),
		LinuxRLLoad: linuxLoad,
	}
	for _, n := range strings.Split(*flagTargets, ",") {
		n = strings.TrimSpace(n)
		if n == "" || ctx.Err() != nil {
			continue
		}
		dir := filepath.Join(root, "bench", "wild", n)
		stub := filepath.Join(dir, "truth.yaml")
		stubBody := "# Baseline-only validation stub for a wild target. Not an answer key.\nname: " + n + "\nkind: control\nexpected_verdict: STABLE\n"
		if err := os.WriteFile(stub, []byte(stubBody), 0o644); err != nil {
			t.Fatal(err)
		}
		opts.OnRun = func(r harness.ZooResult) {
			fmt.Printf("[%s %s] baseline attempts=%v\n", time.Now().Format("15:04:05"), r.Name, r.BaselineAttempts)
			if len(r.BaselineRuns) > 0 {
				x := r.BaselineRuns[len(r.BaselineRuns)-1]
				fmt.Printf("    G0=%.3f minG=%.3f Grec=%.3f cv=%.3f lag=%.3f err=%s\n", x.Metrics.G0, x.Metrics.MinGTrigger, x.Metrics.GRec, x.Metrics.BaselineCV, x.Metrics.GeneratorLagMax, x.Err)
			}
			doc.Targets[n] = r
			save()
		}
		fmt.Printf("=== WILD %s start %s\n", n, time.Now().Format(time.RFC3339))
		r := harness.ValidateTarget(ctx, dir, opts)
		r.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		doc.Targets[n] = r
		save()
		_ = os.Remove(stub)
		fmt.Printf("=== WILD %s pass=%v baseline=%v notes=%s\n", n, r.Pass, r.BaselineVerdicts, r.Notes)
	}
}
