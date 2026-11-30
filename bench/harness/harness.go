// Package harness coordinates the Redline bench (spec Section 14).
//
// A bench run is a cross product of (target, method, seed). Each cell runs a
// Redline investigation on the target with the given method and budget, then
// reports Found/Mechanism/Runs/Time/Tokens/USD.
//
// The harness is deliberately skinny: it defers to the real engine (cmd/redline
// run) when configured, so the harness can also be used for one-off reruns.
package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Target is the parsed target.yaml.
type Target struct {
	Name         string   `yaml:"name" json:"name"`
	Entry        string   `yaml:"entry" json:"entry"`
	Port         int      `yaml:"port" json:"port"`
	Replicas     int      `yaml:"replicas" json:"replicas"`
	Dependencies []string `yaml:"dependencies" json:"dependencies"`
	Traffic      struct {
		BaselineRPS int `yaml:"baseline_rps" json:"baseline_rps"`
	} `yaml:"traffic" json:"traffic"`
}

// Truth is the parsed truth.yaml.
type Truth struct {
	BugClass        string   `yaml:"bug_class" json:"bug_class"`
	Location        string   `yaml:"location" json:"location"`
	LocationFrom    int      `yaml:"location_from" json:"location_from"`
	LocationTo      int      `yaml:"location_to" json:"location_to"`
	ExpectedVerdict string   `yaml:"expected_verdict" json:"expected_verdict"`
	Signals         []string `yaml:"signals" json:"signals"`
}

// LoadTargets scans a bench/targets directory for target.yaml files.
func LoadTargets(root string) ([]Target, error) {
	var out []Target
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		path := filepath.Join(root, e.Name(), "target.yaml")
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		t, err := parseTarget(b)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if t.Name == "" {
			t.Name = e.Name()
		}
		out = append(out, t)
	}
	return out, nil
}

// LoadTruth parses a truth.yaml for one target. Agents MUST NOT see this.
func LoadTruth(dir string) (Truth, error) {
	b, err := os.ReadFile(filepath.Join(dir, "truth.yaml"))
	if err != nil {
		return Truth{}, err
	}
	return parseTruth(b)
}

// Method is one of the bench arms.
type Method string

const (
	MethodRandom      Method = "random"
	MethodSweep       Method = "sweep"
	MethodSingleAgent Method = "single_agent"
	MethodTeam        Method = "team"
)

// Cell is one bench cell result.
type Cell struct {
	Target             string  `json:"target"`
	Method             Method  `json:"method"`
	Seed               int     `json:"seed"`
	Found              bool    `json:"found"`
	MechanismCorrect   bool    `json:"mechanism_correct"`
	RunsToFirstConf    int     `json:"runs_to_first_confirmation"`
	WallS              float64 `json:"wall_s"`
	Tokens             int     `json:"tokens"`
	USD                float64 `json:"usd"`
	FalsePositives     int     `json:"false_positives"`
	ConfirmedClass     string  `json:"confirmed_class"`
	HypothesisCitation string  `json:"hypothesis_citation"`
}

// WriteResults saves cells to results/<id>.json.
func WriteResults(path string, cells []Cell) error {
	b, err := json.MarshalIndent(cells, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// --- tiny YAML subset parser: only key: value and top-level nesting we need ---
//
// The bench targets' target.yaml and truth.yaml have a very small shape; we
// avoid pulling in a YAML library for the bootstrap. If targets grow more
// complex later, swap this for gopkg.in/yaml.v3.

func parseTarget(b []byte) (Target, error) {
	m := parseFlatYAML(b)
	t := Target{}
	t.Name = m["name"]
	t.Entry = m["entry"]
	t.Port = atoi(m["port"])
	t.Replicas = atoi(m["replicas"])
	if v, ok := m["baseline_rps"]; ok {
		t.Traffic.BaselineRPS = atoi(v)
	}
	if deps, ok := m["dependencies_list"]; ok && deps != "" {
		for _, d := range strings.Split(deps, ",") {
			d = strings.TrimSpace(d)
			if d != "" {
				t.Dependencies = append(t.Dependencies, d)
			}
		}
	}
	return t, nil
}

func parseTruth(b []byte) (Truth, error) {
	m := parseFlatYAML(b)
	tr := Truth{
		BugClass:        m["bug_class"],
		Location:        m["location"],
		LocationFrom:    atoi(m["location_from"]),
		LocationTo:      atoi(m["location_to"]),
		ExpectedVerdict: m["expected_verdict"],
	}
	if sigs, ok := m["signals_list"]; ok && sigs != "" {
		for _, s := range strings.Split(sigs, ",") {
			s = strings.TrimSpace(s)
			if s != "" {
				tr.Signals = append(tr.Signals, s)
			}
		}
	}
	if tr.BugClass == "" {
		return tr, errors.New("truth.yaml: bug_class required")
	}
	return tr, nil
}

// parseFlatYAML extracts top-level key: value pairs AND flattens one-level
// nesting (traffic:\n  baseline_rps: 400) and simple list items under a key
// (dependencies:\n  - a\n  - b) into "<key>_list" with comma-separated values.
func parseFlatYAML(b []byte) map[string]string {
	out := map[string]string{}
	lines := strings.Split(string(b), "\n")
	var listKey string
	var listVals []string
	flushList := func() {
		if listKey != "" {
			out[listKey+"_list"] = strings.Join(listVals, ",")
			listKey = ""
			listVals = nil
		}
	}
	for _, raw := range lines {
		line := strings.TrimRight(raw, " \t\r")
		if line == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		// list item: "  - foo"
		if strings.HasPrefix(line, "  - ") || strings.HasPrefix(line, "    - ") {
			val := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(line), "- "), "-"))
			listVals = append(listVals, val)
			continue
		}
		flushList()
		idx := strings.Index(line, ":")
		if idx == -1 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		val := strings.TrimSpace(line[idx+1:])
		if val == "" {
			// opens either a nested block or a list.
			listKey = key
			continue
		}
		// unquote
		val = strings.Trim(val, `"'`)
		out[key] = val
	}
	flushList()
	return out
}

func atoi(s string) int {
	n := 0
	neg := false
	for i, c := range s {
		if i == 0 && c == '-' {
			neg = true
			continue
		}
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	if neg {
		n = -n
	}
	return n
}
