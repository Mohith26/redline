// Package harness: zoo_validate_spec.go parses the zoo target files the
// validator needs (target.yaml, truth.yaml, compose entry limits) and decides
// which verdicts count as the expected bad verdict.
//
// Only bench/harness reads truth.yaml. Nothing under cmd/ or internal/ does.
package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ZooRetry is an L11 client_retry setting.
type ZooRetry struct {
	Max       int    `json:"max"`
	Backoff   string `json:"backoff"`
	TimeoutMS int    `json:"timeout_ms"`
}

// ZooEnv holds the environment levers (L3, L4, L11, L12) of a known trigger.
type ZooEnv struct {
	CPUCores    int       `json:"cpu_cores,omitempty"`
	MemoryMB    int       `json:"memory_mb,omitempty"`
	ClientRetry *ZooRetry `json:"client_retry,omitempty"`
	LBPolicy    string    `json:"lb_policy,omitempty"`
}

// ZooTrigger holds the trigger levers (L1 surge, L2, L8, L9) of a known trigger.
type ZooTrigger struct {
	Load             float64 `json:"load"`
	DurationS        int     `json:"duration_s"`
	CapacityLossN    int     `json:"capacity_loss_n,omitempty"`
	CapacityLossMode string  `json:"capacity_loss_mode,omitempty"`
	CacheFlush       bool    `json:"cache_flush,omitempty"`
	RestartWaveK     int     `json:"restart_wave_k,omitempty"`
}

// LoadOnly reports whether the trigger has no lever other than load. For a
// load-only trigger the load multiplier is an L1 surge applied only during
// the trigger window; otherwise it is the experiment load L held from the
// vulnerable window through recovery (spec 8.1).
func (t ZooTrigger) LoadOnly() bool {
	return t.CapacityLossN == 0 && !t.CacheFlush && t.RestartWaveK == 0
}

// ZooKnown is one named known trigger (env + trigger), with its origin.
type ZooKnown struct {
	From    string     `json:"from"`
	Env     ZooEnv     `json:"env"`
	Trigger ZooTrigger `json:"trigger"`
}

// ZooTruth is the subset of truth.yaml the validator reads.
type ZooTruth struct {
	Name            string
	Kind            string // "" for bug targets, "control" for controls
	BugClass        string
	ExpectedVerdict string
	Accepted        []string // accepted_verdicts (Section 14.1 table alternatives)
	Known           ZooKnown
}

// ZooTarget is the subset of target.yaml the validator reads.
type ZooTarget struct {
	Name          string
	Entry         string
	Port          int
	Replicas      int
	Dependencies  []string
	BaselineRPS   float64
	SLOMs         int
	Mix           []MixRoute
	ClientRetry   *ZooRetry
	FlushCommands map[string][]string
}

// MixRoute is one weighted route in the traffic mix.
type MixRoute struct {
	Method string
	Path   string
	Weight float64
}

func loadZooTarget(dir string) (ZooTarget, error) {
	b, err := os.ReadFile(filepath.Join(dir, "target.yaml"))
	if err != nil {
		return ZooTarget{}, err
	}
	t := ZooTarget{Name: filepath.Base(dir), Replicas: 1, SLOMs: 500, FlushCommands: map[string][]string{}}
	section := ""
	for _, raw := range strings.Split(string(b), "\n") {
		line := strings.TrimRight(raw, " \r\t")
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if indent == 0 {
			section = ""
			k, v := split2(trim, ":")
			v = unquote(v)
			switch k {
			case "name":
				t.Name = v
			case "entry":
				t.Entry = v
			case "port":
				t.Port = atoiSafe(v)
			case "replicas":
				t.Replicas = atoiSafe(v)
			case "dependencies":
				t.Dependencies = parseInlineList(v)
			case "traffic":
				section = "traffic"
			case "flush_commands":
				section = "flush"
			}
			continue
		}
		switch section {
		case "traffic":
			if strings.HasPrefix(trim, "- ") {
				r := parseInlineMap(strings.TrimPrefix(trim, "- "))
				w, _ := strconv.ParseFloat(r["weight"], 64)
				if w == 0 {
					w = 1
				}
				t.Mix = append(t.Mix, MixRoute{Method: r["method"], Path: r["path"], Weight: w})
				continue
			}
			k, v := split2(trim, ":")
			switch k {
			case "baseline_rps":
				t.BaselineRPS, _ = strconv.ParseFloat(unquote(v), 64)
			case "slo_ms":
				t.SLOMs = atoiSafe(unquote(v))
			case "client_retry":
				t.ClientRetry = parseRetry(v)
			}
		case "flush":
			k, v := split2(trim, ":")
			if k != "" && v != "" {
				t.FlushCommands[k] = parseInlineList(v)
			}
		}
	}
	if t.BaselineRPS <= 0 {
		return t, fmt.Errorf("target.yaml missing traffic.baseline_rps")
	}
	if t.Entry == "" || t.Port <= 0 {
		return t, fmt.Errorf("target.yaml missing entry or port")
	}
	if len(t.Mix) == 0 {
		t.Mix = []MixRoute{{Method: "GET", Path: "/", Weight: 1}}
	}
	if t.Replicas < 1 {
		t.Replicas = 1
	}
	return t, nil
}

func loadZooTruth(dir string) (ZooTruth, error) {
	b, err := os.ReadFile(filepath.Join(dir, "truth.yaml"))
	if err != nil {
		return ZooTruth{}, err
	}
	tr := ZooTruth{}
	tr.Known.From = filepath.Base(dir)
	block := "" // "", "known", "env", "trigger"
	for _, raw := range strings.Split(string(b), "\n") {
		line := strings.TrimRight(raw, " \r\t")
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if indent == 0 {
			block = ""
			k, v := split2(trim, ":")
			v = unquote(v)
			switch k {
			case "name":
				tr.Name = v
			case "kind":
				tr.Kind = v
			case "bug_class":
				tr.BugClass = v
			case "expected_verdict":
				tr.ExpectedVerdict = v
			case "accepted_verdicts":
				tr.Accepted = parseInlineList(v)
			case "known_trigger":
				block = "known"
			}
			continue
		}
		if block == "" {
			continue
		}
		k, v := split2(trim, ":")
		if indent == 2 {
			switch k {
			case "env":
				block = "env"
			case "trigger":
				block = "trigger"
			default:
				block = "known"
			}
			continue
		}
		if indent < 4 {
			continue
		}
		switch block {
		case "env":
			switch k {
			case "cpu_cores":
				tr.Known.Env.CPUCores = atoiSafe(unquote(v))
			case "memory_mb":
				tr.Known.Env.MemoryMB = atoiSafe(unquote(v))
			case "client_retry":
				tr.Known.Env.ClientRetry = parseRetry(v)
			case "lb_policy":
				tr.Known.Env.LBPolicy = unquote(v)
			}
		case "trigger":
			switch k {
			case "load":
				tr.Known.Trigger.Load, _ = strconv.ParseFloat(unquote(v), 64)
			case "duration_s":
				tr.Known.Trigger.DurationS = atoiSafe(unquote(v))
			case "capacity_loss":
				m := parseInlineMap(v)
				tr.Known.Trigger.CapacityLossN = atoiSafe(m["n"])
				tr.Known.Trigger.CapacityLossMode = m["mode"]
			case "cache_flush":
				tr.Known.Trigger.CacheFlush = true
			case "restart_wave":
				m := parseInlineMap(v)
				tr.Known.Trigger.RestartWaveK = atoiSafe(m["k"])
			}
		}
	}
	if tr.Known.Trigger.Load <= 0 {
		tr.Known.Trigger.Load = 1.0
	}
	if tr.Known.Trigger.DurationS <= 0 {
		tr.Known.Trigger.DurationS = 20
	}
	return tr, nil
}

func parseRetry(v string) *ZooRetry {
	m := parseInlineMap(v)
	if len(m) == 0 {
		return nil
	}
	return &ZooRetry{Max: atoiSafe(m["max"]), Backoff: m["backoff"], TimeoutMS: atoiSafe(m["timeout_ms"])}
}

// AcceptedVerdicts returns the verdict classes that count as the expected
// bad verdict. The truth.yaml accepted_verdicts list (the Section 14.1 table
// alternatives such as "COLLAPSE or METASTABLE") wins; otherwise
// expected_verdict alone. A generic METASTABLE accepts every METASTABLE
// subclass; a named subclass (METASTABLE_STUCK, METASTABLE_LOAD_RECOVERABLE)
// accepts only itself.
func (tr ZooTruth) AcceptedVerdicts() []string {
	base := tr.Accepted
	if len(base) == 0 {
		base = []string{tr.ExpectedVerdict}
	}
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, v := range base {
		if v == "METASTABLE" {
			add("METASTABLE")
			add("METASTABLE_STUCK")
			add("METASTABLE_LOAD_RECOVERABLE")
			continue
		}
		add(v)
	}
	return out
}

func verdictIn(v string, accepted []string) bool {
	for _, a := range accepted {
		if v == a {
			return true
		}
	}
	return false
}

func split2(s, sep string) (string, string) {
	i := strings.Index(s, sep)
	if i < 0 {
		return strings.TrimSpace(s), ""
	}
	return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+1:])
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, " #"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return strings.Trim(s, `"'`)
}

func atoiSafe(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}

// parseInlineMap parses "{key: v, key2: v2}" (YAML flow style).
func parseInlineMap(s string) map[string]string {
	out := map[string]string{}
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "{")
	s = strings.TrimSuffix(s, "}")
	for _, part := range splitRespectBraces(s) {
		k, v := split2(part, ":")
		if k != "" {
			out[k] = strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return out
}

// parseInlineList parses "[a, "b c", d]".
func parseInlineList(s string) []string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	var out []string
	for _, p := range splitRespectBraces(s) {
		p = strings.Trim(strings.TrimSpace(p), `"'`)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func splitRespectBraces(s string) []string {
	var out []string
	depth := 0
	inQ := rune(0)
	start := 0
	for i, c := range s {
		switch {
		case inQ != 0:
			if c == inQ {
				inQ = 0
			}
		case c == '"' || c == '\'':
			inQ = c
		case c == '{' || c == '[':
			depth++
		case c == '}' || c == ']':
			depth--
		case c == ',' && depth == 0:
			out = append(out, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}
	if rest := strings.TrimSpace(s[start:]); rest != "" {
		out = append(out, rest)
	}
	return out
}
