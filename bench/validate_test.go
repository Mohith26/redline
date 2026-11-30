package bench_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Validate every target's target.yaml and truth.yaml.
//
// target.yaml required fields (zoo and controls):
//   name, entry, port, replicas, traffic (with baseline_rps + slo_ms)
// truth.yaml required fields:
//   name, expected_verdict
//   for zoo targets (kind != "control"): bug_class, location (with at
//   least one file+line_start+line_end), known_trigger
//   for controls: kind: control, bug_class: none
//
// External OSDI'22 adapters under bench/external/osdi22/<x>/:
//   must have target.yaml (kind: external, adapter: ...) and truth.yaml.

type targetYAML struct {
	Name     string `yaml:"name"`
	Entry    string `yaml:"entry"`
	Kind     string `yaml:"kind"`
	Adapter  string `yaml:"adapter"`
	Port     int    `yaml:"port"`
	Replicas int    `yaml:"replicas"`
	Traffic  struct {
		BaselineRPS int `yaml:"baseline_rps"`
		SLOMs       int `yaml:"slo_ms"`
	} `yaml:"traffic"`
}

type truthLoc struct {
	File      string `yaml:"file"`
	LineStart int    `yaml:"line_start"`
	LineEnd   int    `yaml:"line_end"`
}

type truthYAML struct {
	Name            string      `yaml:"name"`
	Kind            string      `yaml:"kind"`
	BugClass        string      `yaml:"bug_class"`
	ExpectedVerdict string      `yaml:"expected_verdict"`
	Location        *rawNode    `yaml:"location"`
	KnownTrigger    *rawNode    `yaml:"known_trigger"`
}

type rawNode struct{ yaml.Node }

func (r *rawNode) UnmarshalYAML(n *yaml.Node) error {
	r.Node = *n
	return nil
}

func targetDirs(t *testing.T) []string {
	t.Helper()
	root, err := repoRoot()
	if err != nil {
		t.Fatalf("repoRoot: %v", err)
	}
	var out []string
	for _, p := range []string{"bench/targets", "bench/external/osdi22"} {
		full := filepath.Join(root, p)
		ents, err := os.ReadDir(full)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			d := filepath.Join(full, e.Name())
			if _, err := os.Stat(filepath.Join(d, "target.yaml")); err == nil {
				out = append(out, d)
			}
		}
	}
	return out
}

func repoRoot() (string, error) {
	// Walk up from CWD looking for go.mod.
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for d := cwd; d != "/"; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d, nil
		}
	}
	return "", os.ErrNotExist
}

func TestTargetYAMLParses(t *testing.T) {
	dirs := targetDirs(t)
	if len(dirs) == 0 {
		t.Fatal("no targets found")
	}
	for _, d := range dirs {
		name := filepath.Base(d)
		t.Run(name, func(t *testing.T) {
			b, err := os.ReadFile(filepath.Join(d, "target.yaml"))
			if err != nil {
				t.Fatalf("read target.yaml: %v", err)
			}
			var ty targetYAML
			if err := yaml.Unmarshal(b, &ty); err != nil {
				t.Fatalf("parse target.yaml: %v", err)
			}
			if ty.Name == "" {
				t.Fatal("name is required")
			}
			if ty.Kind == "external" {
				if ty.Adapter == "" {
					t.Fatal("external target.yaml must declare adapter")
				}
				return
			}
			if ty.Entry == "" {
				t.Fatal("entry is required")
			}
			if ty.Port == 0 {
				t.Fatal("port is required")
			}
			if ty.Replicas <= 0 {
				t.Fatal("replicas must be > 0")
			}
			if ty.Traffic.BaselineRPS <= 0 {
				t.Fatal("traffic.baseline_rps must be > 0")
			}
			if ty.Traffic.SLOMs <= 0 {
				t.Fatal("traffic.slo_ms must be > 0")
			}
		})
	}
}

func TestTruthYAMLRequiredFields(t *testing.T) {
	dirs := targetDirs(t)
	for _, d := range dirs {
		name := filepath.Base(d)
		t.Run(name, func(t *testing.T) {
			// Require DO NOT SHOW AGENTS header.
			raw, err := os.ReadFile(filepath.Join(d, "truth.yaml"))
			if err != nil {
				t.Fatalf("read truth.yaml: %v", err)
			}
			first := strings.SplitN(string(raw), "\n", 2)[0]
			if !strings.Contains(strings.ToUpper(first), "DO NOT SHOW AGENTS") {
				t.Fatalf("truth.yaml header missing 'DO NOT SHOW AGENTS': first line was %q", first)
			}
			var ty truthYAML
			if err := yaml.Unmarshal(raw, &ty); err != nil {
				t.Fatalf("parse truth.yaml: %v", err)
			}
			if ty.Name == "" {
				t.Fatal("name is required")
			}
			if ty.ExpectedVerdict == "" {
				t.Fatal("expected_verdict is required")
			}
			if ty.Kind == "control" {
				if ty.BugClass != "none" {
					t.Fatalf("control bug_class must be 'none', got %q", ty.BugClass)
				}
				if ty.ExpectedVerdict != "STABLE" {
					t.Fatalf("control expected_verdict must be STABLE, got %q", ty.ExpectedVerdict)
				}
				return
			}
			if ty.BugClass == "" {
				t.Fatal("bug_class is required for non-control targets")
			}
			if ty.Location == nil {
				t.Fatal("location is required for non-control targets")
			}
			if ty.KnownTrigger == nil {
				t.Fatal("known_trigger is required for non-control targets")
			}
			// location may be a single map or a map with files: [...]
			var loc truthLoc
			if err := ty.Location.Decode(&loc); err == nil && loc.File != "" {
				if loc.LineStart <= 0 || loc.LineEnd < loc.LineStart {
					t.Fatalf("invalid line range %d..%d", loc.LineStart, loc.LineEnd)
				}
			} else {
				var multi struct {
					Files []truthLoc `yaml:"files"`
				}
				if err := ty.Location.Decode(&multi); err != nil {
					t.Fatalf("location shape: %v", err)
				}
				if len(multi.Files) == 0 {
					t.Fatal("location requires file or files[]")
				}
				for i, f := range multi.Files {
					if f.File == "" || f.LineStart <= 0 || f.LineEnd < f.LineStart {
						t.Fatalf("files[%d] invalid", i)
					}
				}
			}
		})
	}
}

// TestTargetsCoveredBySpec: every target named in Section 14.1 must exist.
func TestZooCoverage(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Fatalf("repoRoot: %v", err)
	}
	required := []string{
		"mailgate", "retrystorm", "stampede", "poolhog", "unboundq",
		"sinkhole", "coldstart", "timeoutcascade", "gcspiral",
		"liarhealth", "fanout", "herdlock",
		"clean-go", "clean-py", "clean-node",
	}
	for _, name := range required {
		d := filepath.Join(root, "bench/targets", name)
		if _, err := os.Stat(filepath.Join(d, "target.yaml")); err != nil {
			t.Errorf("missing target %s: %v", name, err)
		}
	}
}
