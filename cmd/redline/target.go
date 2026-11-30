// target.go reads the target.yaml file next to the target's compose.yaml.
// Spec Section 6.4 defines the fields; we parse a minimal subset with a
// tiny YAML decoder so we do not pull in a new module just for one file.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// targetYAML mirrors the SPEC Section 6.4 config, minus fields the engine
// does not need yet.
type targetYAML struct {
	Name         string
	Entry        string
	Port         int
	Replicas     int
	Dependencies []string
	Traffic      targetTraffic
	FlushCmds    map[string][]string
}

type targetTraffic struct {
	BaselineRPS float64
	SLOMS       int
	Mix         []targetTrafficRoute
}

type targetTrafficRoute struct {
	Method string
	Path   string
	Weight float64
}

// readTargetYAML parses enough of SPEC 6.4 to drive run.go. It intentionally
// avoids pulling in a YAML parser; the shape is predictable across the zoo.
func readTargetYAML(path string) (targetYAML, error) {
	ty := targetYAML{
		Port:     8080,
		Replicas: 1,
		Traffic:  targetTraffic{BaselineRPS: 100, SLOMS: 500},
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ty, err
	}
	lines := strings.Split(string(b), "\n")
	section := "" // "" | "traffic" | "mix" | "flush_commands"
	for _, raw := range lines {
		line := strings.TrimRight(raw, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		indent := countLead(line)
		trim := strings.TrimSpace(line)
		switch {
		case indent == 0 && strings.HasPrefix(trim, "name:"):
			ty.Name = valAfter(trim, "name:")
		case indent == 0 && strings.HasPrefix(trim, "entry:"):
			ty.Entry = valAfter(trim, "entry:")
		case indent == 0 && strings.HasPrefix(trim, "port:"):
			ty.Port, _ = strconv.Atoi(valAfter(trim, "port:"))
		case indent == 0 && strings.HasPrefix(trim, "replicas:"):
			ty.Replicas, _ = strconv.Atoi(valAfter(trim, "replicas:"))
		case indent == 0 && strings.HasPrefix(trim, "dependencies:"):
			v := valAfter(trim, "dependencies:")
			ty.Dependencies = parseInlineList(v)
		case indent == 0 && strings.HasPrefix(trim, "traffic:"):
			section = "traffic"
		case indent == 0 && strings.HasPrefix(trim, "flush_commands:"):
			section = "flush_commands"
		case indent == 0:
			section = ""
		case section == "traffic" && strings.HasPrefix(trim, "baseline_rps:"):
			ty.Traffic.BaselineRPS, _ = strconv.ParseFloat(valAfter(trim, "baseline_rps:"), 64)
		case section == "traffic" && strings.HasPrefix(trim, "slo_ms:"):
			ty.Traffic.SLOMS, _ = strconv.Atoi(valAfter(trim, "slo_ms:"))
		case section == "traffic" && strings.HasPrefix(trim, "mix:"):
			// handled by the "- {...}" lines below
		case section == "traffic" && strings.HasPrefix(trim, "- "):
			// inline flow object, e.g. - {method: GET, path: "/", weight: 1.0}
			r := parseInlineRoute(trim[2:])
			if r.Method != "" {
				ty.Traffic.Mix = append(ty.Traffic.Mix, r)
			}
		}
	}
	if ty.Name == "" {
		ty.Name = filepath.Base(filepath.Dir(path))
	}
	if ty.Entry == "" {
		return ty, fmt.Errorf("target.yaml missing entry")
	}
	if len(ty.Traffic.Mix) == 0 {
		ty.Traffic.Mix = []targetTrafficRoute{{Method: "GET", Path: "/", Weight: 1.0}}
	}
	return ty, nil
}

func countLead(s string) int {
	n := 0
	for _, c := range s {
		if c == ' ' {
			n++
			continue
		}
		break
	}
	return n
}

func valAfter(s, prefix string) string {
	v := strings.TrimSpace(strings.TrimPrefix(s, prefix))
	return strings.Trim(v, `"`)
}

// parseInlineList: "[a, b, c]" -> []string{"a","b","c"}.
func parseInlineList(s string) []string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		p = strings.Trim(p, `"`)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

var inlinePairRe = regexp.MustCompile(`([a-zA-Z_]+):\s*("[^"]*"|[^,{}]+)`)

func parseInlineRoute(s string) targetTrafficRoute {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "{")
	s = strings.TrimSuffix(s, "}")
	r := targetTrafficRoute{Weight: 1.0}
	for _, m := range inlinePairRe.FindAllStringSubmatch(s, -1) {
		k := m[1]
		v := strings.Trim(strings.TrimSpace(m[2]), `"`)
		switch k {
		case "method":
			r.Method = v
		case "path":
			r.Path = v
		case "weight":
			r.Weight, _ = strconv.ParseFloat(v, 64)
		}
	}
	return r
}

// resolveTarget turns `bench/targets/retrystorm` into an absolute path and
// verifies the directory exists.
func resolveTarget(ref string) (string, error) {
	abs, err := filepath.Abs(ref)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("target %q: %w", ref, err)
	}
	if !st.IsDir() {
		return "", fmt.Errorf("target %q is not a directory", ref)
	}
	return abs, nil
}
