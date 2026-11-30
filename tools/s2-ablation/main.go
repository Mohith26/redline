// s2-ablation measures the delta in schema validity + citation accuracy when
// the agent is given ONLY the ServiceMap topology (no code excerpts) vs the
// usual full excerpts. This answers "do the agents actually benefit from
// code access, or is the deterministic extractor doing the work?" (Study S2
// in notes/SPEC.md Section 15).
//
// Usage: go run ./tools/s2-ablation -root bench/targets -model qwen2.5:7b
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Mohith26/redline/internal/agents"
	"github.com/Mohith26/redline/internal/intake"
	"github.com/Mohith26/redline/internal/llm"
	"github.com/Mohith26/redline/internal/types"
	"github.com/Mohith26/redline/schemas"
)

func main() {
	root := flag.String("root", "bench/targets", "bench targets dir")
	model := flag.String("model", "qwen2.5:7b", "ollama model")
	out := flag.String("out", "results/S2.json", "output file")
	timeoutSec := flag.Int("timeout", 180, "per-call timeout seconds")
	flag.Parse()

	entries, err := os.ReadDir(*root)
	if err != nil {
		die(err)
	}
	var rows []row
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		td := filepath.Join(*root, e.Name())
		if _, err := os.Stat(filepath.Join(td, "target.yaml")); err != nil {
			continue
		}
		fmt.Printf("=== %s ===\n", e.Name())
		rowCode := runOne(td, *model, time.Duration(*timeoutSec)*time.Second, true)
		rowCode.Target = e.Name()
		rowCode.Condition = "with_code"
		rows = append(rows, rowCode)
		rowNoCode := runOne(td, *model, time.Duration(*timeoutSec)*time.Second, false)
		rowNoCode.Target = e.Name()
		rowNoCode.Condition = "topology_only"
		rows = append(rows, rowNoCode)
		fmt.Printf("  with_code     schema=%v cite=%v wall=%s\n", rowCode.SchemaValid, rowCode.CitationValid, rowCode.Wall)
		fmt.Printf("  topology_only schema=%v cite=%v wall=%s\n", rowNoCode.SchemaValid, rowNoCode.CitationValid, rowNoCode.Wall)
	}
	s := summary(rows)
	rep := map[string]any{
		"study":   "S2",
		"title":   "Code-access ablation: with code excerpts vs ServiceMap topology only",
		"model":   *model,
		"run_at":  time.Now().UTC().Format(time.RFC3339),
		"rows":    rows,
		"summary": s,
	}
	b, _ := json.MarshalIndent(rep, "", "  ")
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		die(err)
	}
	if err := os.WriteFile(*out, b, 0o644); err != nil {
		die(err)
	}
	fmt.Printf("wrote %s\n", *out)
	fmt.Printf("summary: %+v\n", s)
}

type row struct {
	Target        string        `json:"target"`
	Condition     string        `json:"condition"`
	SchemaValid   bool          `json:"schema_valid"`
	CitationValid bool          `json:"citation_valid"`
	Wall          time.Duration `json:"wall_ms"`
	HypClass      string        `json:"class,omitempty"`
	Err           string        `json:"err,omitempty"`
}

func runOne(targetDir, model string, timeout time.Duration, withCode bool) row {
	r := row{}
	sm, err := intake.Draft(targetDir)
	if err != nil {
		r.Err = "intake: " + err.Error()
		return r
	}
	ollama, err := llm.New(llm.Config{Provider: "ollama", Model: model})
	if err != nil {
		r.Err = "llm.New: " + err.Error()
		return r
	}
	runner := &agents.Runner{
		Provider: ollama,
		Budget:   agents.NewBudget(60000, 0),
		Prompts:  agents.DefaultPrompts(),
		FileReader: func(ctx context.Context, file string, line int) (string, error) {
			return readLine(filepath.Join(targetDir, file), line)
		},
	}
	role := dominantRole(sm)
	smBytes, _ := json.Marshal(sm)
	var excerpts string
	if withCode {
		excerpts = readExcerpts(targetDir, filesFrom(sm))
	} else {
		excerpts = "(topology-only mode; code excerpts withheld on purpose)"
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	start := time.Now()
	raw, err := runner.Call(ctx, role, model, map[string]any{
		"ServiceMap":   string(smBytes),
		"FileExcerpts": excerpts,
	})
	r.Wall = time.Since(start) / time.Millisecond

	validator, _ := schemas.Get()
	if validator != nil && len(raw) > 0 {
		var h types.Hypothesis
		if json.Unmarshal(raw, &h) == nil && h.Class != "" {
			r.SchemaValid = validator.ValidateJSON(schemas.KindHypothesis, raw) == nil
			r.HypClass = h.Class
		}
	}
	r.CitationValid = citationsOK(targetDir, raw)
	if err != nil {
		r.Err = err.Error()
	}
	return r
}

func dominantRole(sm types.ServiceMap) agents.Role {
	seen := map[string]int{}
	for _, s := range sm.Services {
		for _, k := range s.Knobs {
			seen[k.Kind]++
		}
	}
	order := []string{"lock", "queue", "retry", "pool", "cache", "timeout", "memory", "fan_out", "lb_policy", "health", "recovery"}
	for _, k := range order {
		if seen[k] == 0 {
			continue
		}
		switch k {
		case "lock":
			return agents.RoleSuspectLockCore
		case "queue", "pool", "fan_out":
			return agents.RoleSuspectPoolsQueues
		case "retry", "timeout":
			return agents.RoleSuspectRetryTimeout
		case "cache":
			return agents.RoleSuspectCacheStampede
		case "memory":
			return agents.RoleSuspectMemoryGC
		case "lb_policy", "health":
			return agents.RoleSuspectLBFailover
		case "recovery":
			return agents.RoleSuspectRecovery
		}
	}
	return agents.RoleSuspectRetryTimeout
}

func filesFrom(sm types.ServiceMap) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range sm.Services {
		for _, k := range s.Knobs {
			i := strings.LastIndex(k.Evidence, ":")
			if i < 0 {
				continue
			}
			f := k.Evidence[:i]
			if seen[f] {
				continue
			}
			seen[f] = true
			out = append(out, f)
			if len(out) >= 4 {
				return out
			}
		}
	}
	return out
}

func readExcerpts(root string, rel []string) string {
	var sb strings.Builder
	for _, r := range rel {
		b, err := os.ReadFile(filepath.Join(root, r))
		if err != nil {
			continue
		}
		if len(b) > 6000 {
			b = b[:6000]
		}
		sb.WriteString("// " + r + "\n")
		sb.Write(b)
		sb.WriteString("\n")
	}
	return sb.String()
}

func readLine(path string, n int) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	lines := strings.Split(string(b), "\n")
	if n < 1 || n > len(lines) {
		return "", fmt.Errorf("line out of range")
	}
	return lines[n-1], nil
}

func citationsOK(targetDir string, raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	var h struct {
		Evidence []struct {
			File  string `json:"file"`
			Line  int    `json:"line"`
			Quote string `json:"quote"`
		} `json:"evidence"`
	}
	if json.Unmarshal(raw, &h) != nil {
		return false
	}
	if len(h.Evidence) == 0 {
		return false
	}
	for _, e := range h.Evidence {
		if e.File == "" || e.Line < 1 || e.Quote == "" {
			return false
		}
		found := false
		for _, d := range []int{0, -1, 1, -2, 2, -3, 3} {
			line, err := readLine(filepath.Join(targetDir, e.File), e.Line+d)
			if err != nil {
				continue
			}
			lo := strings.ToLower(strings.TrimSpace(line))
			q := strings.ToLower(strings.TrimSpace(e.Quote))
			if strings.Contains(lo, q) || strings.Contains(q, lo) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func summary(rows []row) map[string]any {
	stats := map[string][2]int{} // condition -> [schema_ok, cite_ok]
	count := map[string]int{}
	for _, r := range rows {
		s := stats[r.Condition]
		if r.SchemaValid {
			s[0]++
		}
		if r.CitationValid {
			s[1]++
		}
		stats[r.Condition] = s
		count[r.Condition]++
	}
	out := map[string]any{}
	for k, s := range stats {
		n := count[k]
		out[k] = map[string]int{
			"n":                 n,
			"schema_valid":      s[0],
			"citation_valid":    s[1],
			"schema_valid_pct":  pct(s[0], n),
			"citation_valid_pct": pct(s[1], n),
		}
	}
	return out
}

func pct(a, b int) int {
	if b == 0 {
		return 0
	}
	return (a * 100) / b
}

func die(err error) {
	fmt.Fprintln(os.Stderr, "s2-ablation:", err)
	os.Exit(1)
}

// Keep fs imported for a future walker.
var _ fs.FileInfo
