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

	"github.com/Mohith26/redline/internal/levers"
	"github.com/Mohith26/redline/internal/types"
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
	// AllowEgress is target.yaml `allow_egress: true` (Section 7.1 opt-in).
	AllowEgress bool
	// LBPolicy and LBUpstreamTimeoutMS override the fleet's rl-lb defaults
	// (target.yaml `lb_policy:` and `lb_upstream_timeout_ms:`).
	LBPolicy            string
	LBUpstreamTimeoutMS int
}

type targetTraffic struct {
	BaselineRPS float64
	SLOMS       int
	Mix         []targetTrafficRoute
	// ClientRetry is the target's normal client policy (spec 6.4
	// traffic.client_retry). It is the default for every experiment; a
	// hypothesis's env.client_retry (L11) overrides it.
	ClientRetry clientRetryCfg
}

type clientRetryCfg struct {
	Max       int
	Backoff   string
	TimeoutMS int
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
		Traffic: targetTraffic{BaselineRPS: 100, SLOMS: 500,
			ClientRetry: clientRetryCfg{Max: 0, Backoff: "none", TimeoutMS: 1000}},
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
		case indent == 0 && strings.HasPrefix(trim, "lb_policy:"):
			ty.LBPolicy = valAfter(trim, "lb_policy:")
		case indent == 0 && strings.HasPrefix(trim, "lb_upstream_timeout_ms:"):
			ty.LBUpstreamTimeoutMS, _ = strconv.Atoi(valAfter(trim, "lb_upstream_timeout_ms:"))
		case indent == 0 && strings.HasPrefix(trim, "allow_egress:"):
			ty.AllowEgress = valAfter(trim, "allow_egress:") == "true"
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
		case section == "traffic" && strings.HasPrefix(trim, "client_retry:"):
			ty.Traffic.ClientRetry = parseInlineRetry(valAfter(trim, "client_retry:"))
		case section == "flush_commands" && indent > 0 && strings.Contains(trim, ":"):
			k, v, _ := strings.Cut(trim, ":")
			cmd := parseInlineList(strings.TrimSpace(v))
			if len(cmd) > 0 {
				if ty.FlushCmds == nil {
					ty.FlushCmds = map[string][]string{}
				}
				ty.FlushCmds[strings.TrimSpace(k)] = cmd
			}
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
	// Section 7.1 egress opt-in: `allow_egress: true` at top level, or
	// `egress: true` (top level or under network:).
	ty.AllowEgress = ty.AllowEgress || targetAllowsEgress(path)
	return ty, nil
}

// parseInlineRetry: "{max: 3, backoff: none, timeout_ms: 1000}".
func parseInlineRetry(s string) clientRetryCfg {
	c := clientRetryCfg{Backoff: "none", TimeoutMS: 1000}
	s = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(s), "{"), "}")
	for _, m := range inlinePairRe.FindAllStringSubmatch(s, -1) {
		v := strings.Trim(strings.TrimSpace(m[2]), `"`)
		switch m[1] {
		case "max":
			c.Max, _ = strconv.Atoi(v)
		case "backoff":
			c.Backoff = v
		case "timeout_ms":
			c.TimeoutMS, _ = strconv.Atoi(v)
		}
	}
	return c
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

// genConfig is the generator-side projection of a Hypothesis (SPEC L1, L10, L11).
// It is not a levers.Lever because the traffic generator (rl-load) applies these
// at process start, not against the sandbox.
type genConfig struct {
	LoadMultiplier float64              // L1: trigger-window RPS multiplier
	RetryMax       int                  // L11: client retries (0 means unset)
	RetryBackoff   string               // L11
	RetryTimeoutMS int                  // L11
	Mix            []targetTrafficRoute // L10: shifted mix (empty means keep target default)
}

// leverPlan is the output of leversFromHypothesis: a split between environment
// levers (applied for the whole experiment) and trigger levers (applied only
// during the trigger window), plus the generator-side knobs.
type leverPlan struct {
	Env       []levers.Lever
	Trigger   []levers.Lever
	Generator genConfig
}

// leversFromHypothesis turns a Hypothesis plus the target config into typed
// lever instances. SPEC Section 7.3 splits levers into environment (L3, L4,
// L11, L12) and trigger (L2, L5, L6, L7, L8, L9, L10). L1 is applied by the
// generator via its load multiplier.
//
// Apply order inside each slice is the L-number (L3 before L4 before L11 before
// L12 for env; L2 before L5 before L6 ... for trigger). Callers can rely on
// that ordering for the unit test.
func leversFromHypothesis(h types.Hypothesis, ty targetYAML) leverPlan {
	entry := ty.Entry
	var plan leverPlan
	// --- Environment levers (ordered L3, L4, L11, L12) ---
	if len(h.Env.CPUCores) > 0 {
		c := h.Env.CPUCores[0]
		if c == 1 || c == 2 || c == 4 || c == 8 {
			plan.Env = append(plan.Env, &levers.L3CPUCores{Service: entry, Cores: c})
		}
	}
	if h.Env.MemoryMB >= 64 && h.Env.MemoryMB <= 4096 {
		plan.Env = append(plan.Env, &levers.L4MemoryLimit{Service: entry, MemoryMB: h.Env.MemoryMB})
	}
	if h.Env.ClientRetry != nil {
		cr := h.Env.ClientRetry
		plan.Env = append(plan.Env, &levers.L11ClientRetry{
			Max: cr.Max, Backoff: cr.Backoff, TimeoutMS: cr.TimeoutMS,
		})
		plan.Generator.RetryMax = cr.Max
		plan.Generator.RetryBackoff = cr.Backoff
		plan.Generator.RetryTimeoutMS = cr.TimeoutMS
	}
	if h.Env.LBPolicy != "" {
		plan.Env = append(plan.Env, &levers.L12LBPolicy{
			NewConfig: []byte(fmt.Sprintf(`{"policy":%q}`, h.Env.LBPolicy)),
		})
	}
	// --- Trigger levers (ordered L2, L5, L6, L7, L8, L9, L10) ---
	if h.Trigger.CapacityLoss != nil && h.Trigger.CapacityLoss.N > 0 {
		mode := h.Trigger.CapacityLoss.Mode
		if mode != "crash" && mode != "hang" {
			mode = "hang"
		}
		plan.Trigger = append(plan.Trigger, &levers.L2CapacityLoss{
			Service: entry, N: h.Trigger.CapacityLoss.N, Mode: mode,
		})
	}
	// Dependency levers point at the toxiproxy proxy name; we use the first
	// declared dep as the proxy name, matching how the target's compose brings
	// up toxiproxy (one proxy per dep, named after the dep).
	depProxy := ""
	if len(ty.Dependencies) > 0 {
		depProxy = ty.Dependencies[0]
	}
	if h.Trigger.DepLatencyMS > 0 && depProxy != "" {
		plan.Trigger = append(plan.Trigger, &levers.L5DepLatency{
			Proxy: depProxy, LatencyMS: h.Trigger.DepLatencyMS,
		})
	}
	if h.Trigger.DepErrorsPct > 0 && depProxy != "" {
		plan.Trigger = append(plan.Trigger, &levers.L6DepErrors{
			Proxy: depProxy, Pct: h.Trigger.DepErrorsPct, Mode: "reset_peer",
		})
	}
	if h.Trigger.PartitionEdge != "" {
		plan.Trigger = append(plan.Trigger, &levers.L7Partition{Proxy: h.Trigger.PartitionEdge})
	}
	if h.Trigger.CacheFlush {
		// Cache service name is "cache" by convention; the FlushCommands map on
		// Env provides the per-target command.
		plan.Trigger = append(plan.Trigger, &levers.L8CacheFlush{Service: "cache"})
	}
	if h.Trigger.RestartWave > 0 {
		plan.Trigger = append(plan.Trigger, &levers.L9RestartWave{
			Service: entry, K: h.Trigger.RestartWave,
		})
	}
	if h.Trigger.MixShift != nil {
		mix := parseMixShift(h.Trigger.MixShift)
		if len(mix) > 0 {
			rw := make([]levers.RouteWeight, 0, len(mix))
			for _, r := range mix {
				rw = append(rw, levers.RouteWeight{Method: r.Method, Path: r.Path, Weight: r.Weight})
			}
			plan.Trigger = append(plan.Trigger, &levers.L10MixShift{Mix: rw})
			plan.Generator.Mix = mix
		}
	}
	// L1 load: keep trigger multiplier; default fallback matches old behavior.
	plan.Generator.LoadMultiplier = h.Trigger.Load
	if plan.Generator.LoadMultiplier < 0.25 {
		plan.Generator.LoadMultiplier = 1.4
	}
	return plan
}

// parseMixShift accepts the free-form mix_shift payload on a Hypothesis and
// returns a slice of targetTrafficRoute. Supported shapes:
//
//	[]any{map[string]any{"method":..., "path":..., "weight":...}, ...}
//	map[string]any{"routes": [...]}
//	[]targetTrafficRoute
func parseMixShift(v any) []targetTrafficRoute {
	if v == nil {
		return nil
	}
	if rs, ok := v.([]targetTrafficRoute); ok {
		return rs
	}
	// Unwrap {"routes":[...]}.
	if m, ok := v.(map[string]any); ok {
		if r, ok := m["routes"]; ok {
			return parseMixShift(r)
		}
	}
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]targetTrafficRoute, 0, len(list))
	for _, el := range list {
		m, ok := el.(map[string]any)
		if !ok {
			continue
		}
		r := targetTrafficRoute{Weight: 1.0}
		if s, ok := m["method"].(string); ok {
			r.Method = s
		}
		if s, ok := m["path"].(string); ok {
			r.Path = s
		}
		switch w := m["weight"].(type) {
		case float64:
			r.Weight = w
		case int:
			r.Weight = float64(w)
		}
		if r.Method != "" && r.Path != "" {
			out = append(out, r)
		}
	}
	return out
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
