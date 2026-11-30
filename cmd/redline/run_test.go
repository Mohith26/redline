package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mohith26/redline/internal/agents"
	"github.com/Mohith26/redline/internal/intake"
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
	if ty.Traffic.BaselineRPS != 300 {
		t.Errorf("baseline=%v want 300", ty.Traffic.BaselineRPS)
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

func TestMinimalReplayBundleSchemaRoundTrip(t *testing.T) {
	sm := types.ServiceMap{
		Services: []types.Service{
			{Name: "edge", Replicas: 6, Port: 8080, Lang: "go", Entry: true},
			{Name: "api", Replicas: 1, Port: 8081, Lang: "go"},
		},
		Edges: []types.Edge{{From: "edge", To: "api", Proto: "http"}},
	}
	b := minimalReplayBundle("inv_test", sm, 1.4)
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

func TestIsBadMatch(t *testing.T) {
	cases := []struct {
		got, want string
		expect    bool
	}{
		{"METASTABLE_LOAD_RECOVERABLE", "METASTABLE_LOAD_RECOVERABLE", true},
		{"METASTABLE", "METASTABLE_LOAD_RECOVERABLE", true},
		{"COLLAPSE_RECOVERED", "METASTABLE_LOAD_RECOVERABLE", true},
		{"STABLE", "METASTABLE_LOAD_RECOVERABLE", false},
		{"DEGRADED_RECOVERED", "METASTABLE_LOAD_RECOVERABLE", false},
	}
	for _, c := range cases {
		if isBadMatch(c.got, c.want) != c.expect {
			t.Errorf("isBadMatch(%s, %s)=%v want %v", c.got, c.want, !c.expect, c.expect)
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

func mustAbs(t *testing.T, rel string) string {
	t.Helper()
	abs, err := filepath.Abs(rel)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}
