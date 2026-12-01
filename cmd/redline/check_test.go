package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mohith26/redline/internal/judge"
)

func writeScenarios(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "scenarios.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// fakeExp classifies by load: collapse at or above collapseAt, else STABLE.
func fakeExp(collapseAt float64, calls *[]float64) checkExperiment {
	return func(ctx context.Context, e scenarioEntry, load float64, th judge.Thresholds) (judge.Verdict, error) {
		*calls = append(*calls, load)
		if load >= collapseAt {
			return judge.Verdict{Class: judge.MetastableLoadRecover}, nil
		}
		return judge.Verdict{Class: judge.Stable}, nil
	}
}

const goodScenario = `scenarios:
  - name: s1
    target: http://127.0.0.1:1
    expect_verdict: STABLE
    baseline_rps: 50
    load: 1.2
    edge_lever: load
    edge_redline: 2.0
`

func TestCheckFailsClosedOnMissingFile(t *testing.T) {
	var buf bytes.Buffer
	var calls []float64
	err := runCheck(context.Background(), filepath.Join(t.TempDir(), "nope.yaml"), "", &buf, fakeExp(9, &calls))
	if err == nil || !strings.Contains(buf.String(), "FAIL") {
		t.Fatalf("missing file must fail; err=%v out=%s", err, buf.String())
	}
}

func TestCheckFailsClosedOnEmptyFile(t *testing.T) {
	for _, body := range []string{"", "scenarios:\n", `{"scenarios": []}`} {
		var buf bytes.Buffer
		var calls []float64
		if err := runCheck(context.Background(), writeScenarios(t, body), "", &buf, fakeExp(9, &calls)); err == nil {
			t.Fatalf("empty file %q must fail", body)
		}
	}
}

func TestCheckPassesAndProbesEdge15PctBelow(t *testing.T) {
	var buf bytes.Buffer
	var calls []float64
	err := runCheck(context.Background(), writeScenarios(t, goodScenario), "", &buf, fakeExp(1.8, &calls))
	if err != nil {
		t.Fatalf("want pass: %v\n%s", err, buf.String())
	}
	if len(calls) != 2 || calls[0] != 1.2 || calls[1] < 1.6999 || calls[1] > 1.7001 {
		t.Fatalf("calls=%v, want repro at 1.2 then edge probe at 1.7", calls)
	}
	out := buf.String()
	for _, want := range []string{"## redline check: PASS", "| s1 | repro |", "| s1 | edge |", "stable_frac=0.9", "Judge thresholds ("} {
		if !strings.Contains(out, want) {
			t.Errorf("summary missing %q:\n%s", want, out)
		}
	}
}

func TestCheckFailsWhenEdgeMovedDownMoreThan15Pct(t *testing.T) {
	var buf bytes.Buffer
	var calls []float64
	// The target now collapses at 1.6x, below the 1.7x probe (2.0 - 15%).
	if err := runCheck(context.Background(), writeScenarios(t, goodScenario), "", &buf, fakeExp(1.6, &calls)); err == nil {
		t.Fatalf("edge regression must fail:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "collapses more than 15% below") {
		t.Fatalf("summary:\n%s", buf.String())
	}
}

func TestCheckFailsWhenReproVerdictWorsened(t *testing.T) {
	var buf bytes.Buffer
	var calls []float64
	if err := runCheck(context.Background(), writeScenarios(t, goodScenario), "", &buf, fakeExp(1.0, &calls)); err == nil {
		t.Fatalf("worsened repro must fail:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "verdict worsened") {
		t.Fatalf("summary:\n%s", buf.String())
	}
}

func TestCheckReproSameBadVerdictIsNotWorse(t *testing.T) {
	body := strings.Replace(goodScenario, "expect_verdict: STABLE", "expect_verdict: METASTABLE_LOAD_RECOVERABLE", 1)
	body = strings.Replace(body, "load: 1.2", "load: 2.5", 1)
	body = strings.Replace(body, "edge_redline: 2.0", "edge_redline: 2.4", 1)
	var buf bytes.Buffer
	var calls []float64
	if err := runCheck(context.Background(), writeScenarios(t, body), "", &buf, fakeExp(2.1, &calls)); err != nil {
		t.Fatalf("unchanged bad verdict should pass: %v\n%s", err, buf.String())
	}
}

func TestCheckFailsClosedOnInconclusiveAndMissingEdge(t *testing.T) {
	inc := func(ctx context.Context, e scenarioEntry, load float64, th judge.Thresholds) (judge.Verdict, error) {
		return judge.Verdict{Class: judge.Inconclusive, Reason: "generator lag"}, nil
	}
	var buf bytes.Buffer
	if err := runCheck(context.Background(), writeScenarios(t, goodScenario), "", &buf, inc); err == nil {
		t.Fatalf("inconclusive must fail:\n%s", buf.String())
	}
	noEdge := strings.Replace(strings.Replace(goodScenario, "    edge_lever: load\n", "", 1), "    edge_redline: 2.0\n", "", 1)
	buf.Reset()
	var calls []float64
	if err := runCheck(context.Background(), writeScenarios(t, noEdge), "", &buf, fakeExp(9, &calls)); err == nil || !strings.Contains(buf.String(), "no edge probe recorded") {
		t.Fatalf("missing edge probe must fail: %v\n%s", err, buf.String())
	}
}

func TestCheckReadsJudgeConfig(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "configs"), 0o755)
	os.MkdirAll(filepath.Join(root, ".redline"), 0o755)
	os.WriteFile(filepath.Join(root, "configs", "judge.yaml"), []byte("stable_frac: 0.8 # c\ngenerator_lag_max: 0.03\n"), 0o644)
	sp := filepath.Join(root, ".redline", "scenarios.yaml")
	os.WriteFile(sp, []byte(goodScenario), 0o644)
	var seen judge.Thresholds
	exp := func(ctx context.Context, e scenarioEntry, load float64, th judge.Thresholds) (judge.Verdict, error) {
		seen = th
		return judge.Verdict{Class: judge.Stable}, nil
	}
	var buf bytes.Buffer
	if err := runCheck(context.Background(), sp, "", &buf, exp); err != nil {
		t.Fatal(err)
	}
	if seen.StableFrac != 0.8 || seen.GeneratorLagMax != 0.03 || seen.CollapseFrac != 0.5 {
		t.Fatalf("thresholds not loaded: %+v", seen)
	}
	if !strings.Contains(buf.String(), "stable_frac=0.8") || !strings.Contains(buf.String(), filepath.Join("configs", "judge.yaml")) {
		t.Fatalf("summary should print loaded thresholds and source:\n%s", buf.String())
	}
	os.WriteFile(filepath.Join(root, "configs", "judge.yaml"), []byte("stabel_frac: 0.8\n"), 0o644)
	if err := runCheck(context.Background(), sp, "", &buf, exp); err == nil {
		t.Fatal("typo key in judge.yaml must fail")
	}
}

// TestCheckEndToEndRealRLLoad runs the real experiment path (rl-load binary,
// control-endpoint rate step, judge) against two in-process HTTP targets: a
// healthy one, and one that rejects every request for a second after a
// second with more than 120 arrivals (a hard overload cliff). Scenario: baseline 60 RPS, edge redline recorded at
// 3.0x, so the probe runs at 2.55x = 153 RPS.
func TestCheckEndToEndRealRLLoad(t *testing.T) {
	if testing.Short() {
		t.Skip("real-time test: needs a quiet host; run `make test-realtime`")
	}
	if testing.Short() {
		t.Skip("runs rl-load for about 100 s")
	}
	bin := t.TempDir()
	build := exec.Command("go", "build", "-o", filepath.Join(bin, "rl-load"), "../rl-load")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build rl-load: %v\n%s", err, out)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer healthy.Close()
	var mu sync.Mutex
	var winStart time.Time
	var n, prev int
	fragile := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		now := time.Now()
		if now.Sub(winStart) >= time.Second {
			winStart, prev, n = now, n, 0
		}
		n++
		over := prev > 120
		mu.Unlock()
		if over {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(200)
	}))
	defer fragile.Close()

	mk := func(url string) string {
		return writeScenarios(t, "scenarios:\n  - name: e2e\n    target: "+url+"\n    expect_verdict: STABLE\n    baseline_rps: 60\n    load: 1.5\n    edge_lever: load\n    edge_redline: 3.0\n")
	}
	sess := &composeSessions{}
	var buf bytes.Buffer
	if err := runCheck(context.Background(), mk(healthy.URL), "", &buf, sess.experiment); err != nil {
		t.Fatalf("healthy target should pass: %v\n%s", err, buf.String())
	}
	t.Logf("healthy:\n%s", buf.String())
	buf.Reset()
	if err := runCheck(context.Background(), mk(fragile.URL), "", &buf, sess.experiment); err == nil {
		t.Fatalf("fragile target should fail the edge probe:\n%s", buf.String())
	}
	t.Logf("fragile:\n%s", buf.String())
	if !strings.Contains(buf.String(), "| e2e | repro |") || !strings.Contains(buf.String(), "15% below") {
		t.Fatalf("expected repro ok and edge failure:\n%s", buf.String())
	}
}

func TestComposeServiceNamesAndEgressOptIn(t *testing.T) {
	dir := t.TempDir()
	cf := filepath.Join(dir, "compose.yaml")
	os.WriteFile(cf, []byte("services:\n  edge:\n    build: {context: .}\n    ports: [\"8080:8080\"]\n  api:\n    image: x\nvolumes:\n  data:\n"), 0o644)
	got := composeServiceNames(cf)
	if strings.Join(got, ",") != "edge,api" {
		t.Fatalf("services=%v", got)
	}
	ty := filepath.Join(dir, "target.yaml")
	os.WriteFile(ty, []byte("name: x\nnetwork:\n  egress: true # opt in\n"), 0o644)
	if !targetAllowsEgress(ty) {
		t.Fatal("egress opt-in not detected")
	}
	os.WriteFile(ty, []byte("name: x\n"), 0o644)
	if targetAllowsEgress(ty) {
		t.Fatal("egress must default to off")
	}
}
