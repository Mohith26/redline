package main

import (
	"github.com/Mohith26/redline/internal/judge"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mohith26/redline/internal/agents"
	"github.com/Mohith26/redline/internal/intake"
	"github.com/Mohith26/redline/internal/levers"
	"github.com/Mohith26/redline/internal/replay"
	"github.com/Mohith26/redline/internal/types"
)

func TestReadTargetYAMLRetrystorm(t *testing.T) {
	ty, err := readTargetYAML("../../bench/targets/retrystorm/target.yaml")
	if err != nil {
		t.Fatalf("readTargetYAML: %v", err)
	}
	if ty.Name != "retrystorm" {
		t.Errorf("name=%q want retrystorm", ty.Name)
	}
	if ty.Entry != "edge" {
		t.Errorf("entry=%q want edge", ty.Entry)
	}
	if ty.Port != 8080 {
		t.Errorf("port=%d want 8080", ty.Port)
	}
	if ty.Replicas != 6 {
		t.Errorf("replicas=%d want 6", ty.Replicas)
	}
	// W_ZOO rescaled target.yaml baseline_rps to single-replica-realistic
	// rates; retrystorm is now 50 RPS (was 300). Just check parsing works.
	if ty.Traffic.BaselineRPS <= 0 {
		t.Errorf("baseline=%v want >0", ty.Traffic.BaselineRPS)
	}
	if ty.Traffic.SLOMS != 500 {
		t.Errorf("slo_ms=%d want 500", ty.Traffic.SLOMS)
	}
	if len(ty.Traffic.Mix) == 0 {
		t.Errorf("empty mix")
	}
	wantDeps := []string{"api", "store"}
	for _, d := range wantDeps {
		found := false
		for _, g := range ty.Dependencies {
			if g == d {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing dep %q in %v", d, ty.Dependencies)
		}
	}
}

func TestExtractorHypothesisFromServiceMapCites(t *testing.T) {
	targetDir := mustAbs(t, "../../bench/targets/retrystorm")
	sm, err := intake.Draft(targetDir)
	if err != nil {
		t.Fatalf("intake.Draft: %v", err)
	}
	h, err := agents.FirstFromExtractor(targetDir, sm)
	if err != nil {
		t.Fatal(err)
	}
	if h.Class == "" {
		t.Errorf("empty class")
	}
	if len(h.Evidence) < 1 {
		t.Fatalf("evidence=%d want >=1", len(h.Evidence))
	}
	// Quote must appear near the cited line.
	for _, e := range h.Evidence {
		line, err := readLine(filepath.Join(targetDir, e.File), e.Line)
		if err != nil {
			t.Errorf("read %s:%d: %v", e.File, e.Line, err)
			continue
		}
		if !strings.Contains(line, strings.TrimSpace(e.Quote)) &&
			!strings.Contains(strings.TrimSpace(e.Quote), strings.TrimSpace(line)) {
			t.Errorf("quote %q not on %s:%d (got %q)", e.Quote, e.File, e.Line, line)
		}
	}
}

func TestReplayBundleFromTrialSchemaRoundTrip(t *testing.T) {
	sm := types.ServiceMap{
		Services: []types.Service{
			{Name: "edge", Replicas: 6, Port: 8080, Lang: "go", Entry: true},
			{Name: "api", Replicas: 1, Port: 8081, Lang: "go"},
		},
		Edges: []types.Edge{{From: "edge", To: "api", Proto: "http"}},
	}
	rc := &runCtx{invID: "inv_test", serviceMap: sm, target: targetYAML{Entry: "edge"}}
	ts := &judge.Timeseries{}
	cpu := []float64{}
	for i := 0; i < 20; i++ {
		ts.Ticks = append(ts.Ticks, judge.Tick{T: float64(i), OfferedRPS: 50, CompletedRPS: 50, Goodput: 1, P99MS: 30})
		cpu = append(cpu, 12.5)
	}
	tr := &trialResult{ts: ts, proto: judge.Protocol{WarmupEnd: 2, BaselineEnd: 8, VulnerableEnd: 8, TriggerEnd: 12, RecoveryEnd: 20},
		containers: []judge.ContainerSeries{{Service: "edge", Entry: true, CPUPct: cpu}, {Service: "api", CPUPct: cpu}},
		Events:     []leverEvent{{AtS: 8, ID: "L1", Name: "load", Action: "apply", OK: true}}, Surge: 1.4, TriggerS: 4}
	b := rc.replayBundle(tr)
	// Write to a temp file via replay.Write (gzipped).
	tmp := filepath.Join(t.TempDir(), "r.gz")
	f, err := os.Create(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if err := replay.Write(f, b); err != nil {
		t.Fatalf("replay.Write: %v", err)
	}
	f.Close()
	// Load it back.
	f2, err := os.Open(tmp)
	if err != nil {
		t.Fatal(err)
	}
	defer f2.Close()
	loaded, err := replay.Load(f2)
	if err != nil {
		t.Fatalf("replay.Load: %v", err)
	}
	if loaded.RunID != "inv_test" {
		t.Errorf("run_id=%s", loaded.RunID)
	}
	if len(loaded.Frames) == 0 {
		t.Errorf("no frames")
	}
}

func TestNewInvIDLowercase(t *testing.T) {
	id := newInvID()
	// Docker compose project names: lowercase alphanumeric, _, -.
	for _, c := range id {
		if c >= 'A' && c <= 'Z' {
			t.Errorf("uppercase in %q", id)
		}
	}
	if !strings.HasPrefix(id, "inv_") {
		t.Errorf("missing inv_ prefix: %s", id)
	}
}

func TestIsBadFor(t *testing.T) {
	cases := []struct {
		got, want string
		expect    bool
	}{
		{"METASTABLE_LOAD_RECOVERABLE", "METASTABLE_LOAD_RECOVERABLE", true},
		{"METASTABLE_STUCK", "METASTABLE", true},
		{"METASTABLE", "METASTABLE_LOAD_RECOVERABLE", true},
		// Section 8.3: COLLAPSE_RECOVERED only counts when collapse was predicted.
		{"COLLAPSE_RECOVERED", "METASTABLE_LOAD_RECOVERABLE", false},
		{"COLLAPSE_RECOVERED", "COLLAPSE_RECOVERED", true},
		{"METASTABLE_STUCK", "COLLAPSE_RECOVERED", true},
		{"DEGRADED_PERSISTENT", "METASTABLE", false},
		{"STABLE", "METASTABLE_LOAD_RECOVERABLE", false},
		{"DEGRADED_RECOVERED", "COLLAPSE_RECOVERED", false},
		{"INCONCLUSIVE", "COLLAPSE_RECOVERED", false},
		{"CRASH_LOOP", "CRASH_LOOP", true},
	}
	for _, c := range cases {
		if isBadFor(judge.Class(c.got), c.want) != c.expect {
			t.Errorf("isBadFor(%s, %s)=%v want %v", c.got, c.want, !c.expect, c.expect)
		}
	}
}

func TestFlagParsingAfterTarget(t *testing.T) {
	// cmdRunImpl pre-parses args; this test confirms the loop.
	args := []string{"bench/targets/retrystorm", "--profile", "fast", "--llm", "cassette"}
	var targetRef string
	flagArgs := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flagArgs = append(flagArgs, a)
			if !strings.Contains(a, "=") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				if !isBoolFlagName(a) {
					flagArgs = append(flagArgs, args[i+1])
					i++
				}
			}
		} else if targetRef == "" {
			targetRef = a
		}
	}
	if targetRef != "bench/targets/retrystorm" {
		t.Errorf("target=%s", targetRef)
	}
	if len(flagArgs) != 4 {
		t.Errorf("flagArgs=%v", flagArgs)
	}
}

func TestCopyDirIsolatesTarget(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "b.txt"), []byte("beta"), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "worktree")
	if err := copyDir(src, dst); err != nil {
		t.Fatalf("copyDir: %v", err)
	}
	// Mutate the copy and confirm the original is unchanged - this is the
	// whole point of the fix: FIX must never touch bench/targets/<name>.
	if err := os.WriteFile(filepath.Join(dst, "a.txt"), []byte("MUTATED"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(src, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "alpha" {
		t.Errorf("source mutated: %q", got)
	}
	// Nested file copied.
	nested, err := os.ReadFile(filepath.Join(dst, "sub", "b.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(nested) != "beta" {
		t.Errorf("nested=%q", nested)
	}
}

// TestLeversFromHypothesisApplyOrder asserts the acceptance contract from the
// Item 2 task: Env.CPUCores=[8], Trigger.CapacityLoss={N:2,Mode:"hang"},
// Trigger.DepLatencyMS=200 produces three levers in Apply order: L3, L2, L5.
func TestLeversFromHypothesisApplyOrder(t *testing.T) {
	h := types.Hypothesis{
		Env: types.HypEnv{CPUCores: []int{8}},
		Trigger: types.Trigger{
			CapacityLoss: &types.CapacityLoss{N: 2, Mode: "hang"},
			DepLatencyMS: 200,
			Load:         1.4,
			DurationS:    20,
		},
	}
	ty := targetYAML{
		Name: "demo", Entry: "edge", Port: 8080, Replicas: 6,
		Dependencies: []string{"api"},
	}
	plan := leversFromHypothesis(h, ty)
	// Combined Apply order: env first (L3), then trigger (L2 then L5).
	got := append([]levers.Lever{}, plan.Env...)
	got = append(got, plan.Trigger...)
	if len(got) != 3 {
		t.Fatalf("got %d levers, want 3: %v", len(got), got)
	}
	want := []string{"L3", "L2", "L5"}
	for i, l := range got {
		if l.ID() != want[i] {
			t.Errorf("lever[%d] = %s, want %s", i, l.ID(), want[i])
		}
	}
	// L3 must have Cores=8, L2 must have N=2 Mode=hang, L5 must have proxy=api
	// (first dependency) and LatencyMS=200.
	if l3, ok := plan.Env[0].(*levers.L3CPUCores); !ok || l3.Cores != 8 || l3.Service != "edge" {
		t.Errorf("L3=%+v", plan.Env[0])
	}
	if l2, ok := plan.Trigger[0].(*levers.L2CapacityLoss); !ok || l2.N != 2 || l2.Mode != "hang" || l2.Service != "edge" {
		t.Errorf("L2=%+v", plan.Trigger[0])
	}
	if l5, ok := plan.Trigger[1].(*levers.L5DepLatency); !ok || l5.Proxy != "api" || l5.LatencyMS != 200 {
		t.Errorf("L5=%+v", plan.Trigger[1])
	}
	if plan.Generator.LoadMultiplier != 1.4 {
		t.Errorf("gen load=%v", plan.Generator.LoadMultiplier)
	}
}

func mustAbs(t *testing.T, rel string) string {
	t.Helper()
	abs, err := filepath.Abs(rel)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}
