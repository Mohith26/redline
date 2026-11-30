// cassette-gen drives real Ollama calls across every zoo target (or a single
// target with -target) and records the responses as cassette entries that the
// run.go SUSPECT step can replay later.
//
// It also measures:
//
//   - schema validity rate (did the model emit valid JSON matching the
//     Hypothesis schema?),
//   - citation accuracy (did the quoted line exist near the cited line in the
//     actual source file?).
//
// All metrics flow to results/agents_llm_report.json. This is how Item 4 from
// notes/run/INBOX.md gets evidence.
//
// Usage:
//
//	go run ./tools/cassette-gen -all -model qwen2.5:7b -out cassettes/
//	go run ./tools/cassette-gen -target bench/targets/retrystorm
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Mohith26/redline/internal/agents"
	"github.com/Mohith26/redline/internal/intake"
	"github.com/Mohith26/redline/internal/llm"
	"github.com/Mohith26/redline/internal/types"
	"github.com/Mohith26/redline/schemas"
)

func main() {
	target := flag.String("target", "", "single target directory (overrides -all)")
	all := flag.Bool("all", false, "run across every bench/targets/* with a target.yaml")
	root := flag.String("root", "bench/targets", "root dir for -all")
	outDir := flag.String("out", "cassettes", "output directory for cassettes")
	model := flag.String("model", "qwen2.5:7b", "ollama model name")
	report := flag.String("report", "results/agents_llm_report.json", "output JSON report path")
	timeoutSec := flag.Int("timeout", 180, "per-call ollama timeout in seconds")
	flag.Parse()

	var targets []string
	switch {
	case *target != "":
		targets = []string{*target}
	case *all:
		entries, err := os.ReadDir(*root)
		if err != nil {
			die(err)
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			tp := filepath.Join(*root, e.Name())
			if _, err := os.Stat(filepath.Join(tp, "target.yaml")); err == nil {
				targets = append(targets, tp)
			}
		}
	default:
		fmt.Fprintln(os.Stderr, "usage: cassette-gen (-target <dir> | -all) [flags]")
		os.Exit(2)
	}

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		die(err)
	}

	rows := []reportRow{}
	for _, tp := range targets {
		row := runOne(tp, *outDir, *model, time.Duration(*timeoutSec)*time.Second)
		rows = append(rows, row)
		fmt.Printf("[%s] schema_ok=%v citation_ok=%v wall=%s err=%v\n",
			row.Target, row.SchemaValid, row.CitationValid, row.Wall, row.Err)
	}

	// Aggregate numbers (rates).
	n := len(rows)
	okSchema := 0
	okCite := 0
	for _, r := range rows {
		if r.SchemaValid {
			okSchema++
		}
		if r.CitationValid {
			okCite++
		}
	}
	rep := reportFile{
		Study:               "agents_llm",
		Title:               "Real Ollama agent runs across the zoo (schema validity + citation accuracy)",
		Model:               *model,
		RunAt:               time.Now().UTC().Format(time.RFC3339),
		Rows:                rows,
		N:                   n,
		SchemaValidityPct:   pct(okSchema, n),
		CitationAccuracyPct: pct(okCite, n),
	}
	if err := writeJSON(*report, rep); err != nil {
		die(err)
	}
	fmt.Printf("summary: n=%d schema_ok=%d (%d%%) citation_ok=%d (%d%%)\nreport=%s\n",
		n, okSchema, rep.SchemaValidityPct, okCite, rep.CitationAccuracyPct, *report)
}

type reportFile struct {
	Study               string      `json:"study"`
	Title               string      `json:"title"`
	Model               string      `json:"model"`
	RunAt               string      `json:"run_at"`
	N                   int         `json:"n"`
	SchemaValidityPct   int         `json:"schema_validity_pct"`
	CitationAccuracyPct int         `json:"citation_accuracy_pct"`
	Rows                []reportRow `json:"rows"`
}

type reportRow struct {
	Target        string        `json:"target"`
	Role          string        `json:"role"`
	SchemaValid   bool          `json:"schema_valid"`
	CitationValid bool          `json:"citation_valid"`
	Wall          time.Duration `json:"wall_ms"`
	TokensIn      int           `json:"tokens_in"`
	TokensOut     int           `json:"tokens_out"`
	Err           string        `json:"err,omitempty"`
	CassetteFile  string        `json:"cassette_file"`
	HypothesisID  string        `json:"hypothesis_id,omitempty"`
	HypClass      string        `json:"class,omitempty"`
}

func runOne(targetDir, outDir, model string, timeout time.Duration) reportRow {
	name := filepath.Base(targetDir)
	cassette := filepath.Join(outDir, name+".json")
	row := reportRow{Target: name, CassetteFile: cassette}

	sm, err := intake.Draft(targetDir)
	if err != nil {
		row.Err = "intake.Draft: " + err.Error()
		return row
	}

	// Choose role by dominant knob kind. Duplicates the small helper in
	// cmd/redline/run.go; we don't import that package because it is a main.
	role := dominantSuspectRole(sm)
	row.Role = string(role)

	// Pick files from the ServiceMap's cited evidence. Falls back to a scan.
	files := suspectFilesFromMap(sm)
	if len(files) == 0 {
		files = fallbackScan(targetDir)
	}
	smBytes, _ := json.Marshal(sm)
	excerpts := readExcerpts(targetDir, files)

	// Wrap an Ollama provider in a record-mode cassette so the first run
	// records, subsequent runs replay without hitting the model.
	ollama, err := llm.New(llm.Config{Provider: "ollama", Model: model})
	if err != nil {
		row.Err = "llm.New ollama: " + err.Error()
		return row
	}
	cass, err := llm.WrapCassette(ollama, cassette, "record")
	if err != nil {
		row.Err = "cassette wrap: " + err.Error()
		return row
	}

	runner := &agents.Runner{
		Provider: cass,
		Budget:   agents.NewBudget(60000, 0),
		Prompts:  agents.DefaultPrompts(),
		FileReader: func(ctx context.Context, file string, line int) (string, error) {
			return readLine(filepath.Join(targetDir, file), line)
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	start := time.Now()
	raw, err := runner.Call(ctx, role, model, map[string]any{
		"ServiceMap":   string(smBytes),
		"FileExcerpts": excerpts,
	})
	row.Wall = time.Since(start) / time.Millisecond

	// Schema validity: Runner.Call returns the raw bytes even when the schema
	// check fails, so we evaluate separately. Citation validity bubbles up as
	// a Runner error AFTER schema succeeds; we distinguish both.
	validator, verr := schemas.Get()
	if verr == nil && len(raw) > 0 {
		// Accept either a bare Hypothesis or {"hypotheses":[...]}.
		var hyp types.Hypothesis
		if json.Unmarshal(raw, &hyp) == nil && hyp.Class != "" {
			row.SchemaValid = validator.ValidateJSON(schemas.KindHypothesis, raw) == nil
			row.HypothesisID = hyp.ID
			row.HypClass = hyp.Class
		} else {
			var wrap struct{ Hypotheses []json.RawMessage `json:"hypotheses"` }
			if json.Unmarshal(raw, &wrap) == nil && len(wrap.Hypotheses) > 0 {
				row.SchemaValid = validator.ValidateJSON(schemas.KindHypothesis, wrap.Hypotheses[0]) == nil
				var first types.Hypothesis
				if json.Unmarshal(wrap.Hypotheses[0], &first) == nil {
					row.HypothesisID = first.ID
					row.HypClass = first.Class
				}
			}
		}
	}

	// Citation accuracy: Runner.Call surfaces citation errors; we run our own
	// pass so we get a boolean even if the schema failed.
	row.CitationValid = citationsOK(targetDir, raw)

	if err != nil {
		row.Err = err.Error()
	}
	return row
}

// dominantSuspectRole mirrors cmd/redline/run.go.suspectRoleFromServiceMap.
// Priority order: lock > queue > retry > pool > cache > timeout > memory >
// fan_out > lb_policy > health > recovery.
func dominantSuspectRole(sm types.ServiceMap) agents.Role {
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

func suspectFilesFromMap(sm types.ServiceMap) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range sm.Services {
		for _, k := range s.Knobs {
			file, _ := splitEvidence(k.Evidence)
			if file == "" || seen[file] {
				continue
			}
			seen[file] = true
			out = append(out, file)
			if len(out) >= 4 {
				return out
			}
		}
	}
	return out
}

func splitEvidence(ev string) (string, int) {
	i := strings.LastIndex(ev, ":")
	if i < 0 {
		return "", 0
	}
	n := 0
	for _, c := range ev[i+1:] {
		if c < '0' || c > '9' {
			return "", 0
		}
		n = n*10 + int(c-'0')
	}
	if n == 0 {
		return "", 0
	}
	return ev[:i], n
}

func fallbackScan(targetDir string) []string {
	var out []string
	roots := []string{filepath.Join(targetDir, "src"), targetDir}
	for _, root := range roots {
		_ = filepath.Walk(root, func(p string, info fs.FileInfo, err error) error {
			if err != nil || info == nil {
				return nil
			}
			if info.IsDir() {
				base := filepath.Base(p)
				if base == "vendor" || base == "node_modules" || base == ".git" {
					return filepath.SkipDir
				}
				return nil
			}
			ext := filepath.Ext(p)
			if ext == ".go" || ext == ".py" || ext == ".ts" || ext == ".js" {
				rel, _ := filepath.Rel(targetDir, p)
				out = append(out, rel)
			}
			if len(out) >= 4 {
				return filepath.SkipAll
			}
			return nil
		})
		if len(out) > 0 {
			return out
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
		// Cap per-file size so we don't blow the context budget. 6 KB is
		// enough to see the relevant knobs.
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
		return "", errors.New("line out of range")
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
		// Try wrapped form.
		var w struct {
			Hypotheses []struct {
				Evidence []struct {
					File  string `json:"file"`
					Line  int    `json:"line"`
					Quote string `json:"quote"`
				} `json:"evidence"`
			} `json:"hypotheses"`
		}
		if json.Unmarshal(raw, &w) != nil || len(w.Hypotheses) == 0 {
			return false
		}
		h.Evidence = w.Hypotheses[0].Evidence
	}
	if len(h.Evidence) == 0 {
		return false
	}
	for _, e := range h.Evidence {
		if e.File == "" || e.Line < 1 || e.Quote == "" {
			return false
		}
		// Look near the cited line (+-3).
		found := false
		for _, delta := range []int{0, -1, 1, -2, 2, -3, 3} {
			line, err := readLine(filepath.Join(targetDir, e.File), e.Line+delta)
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

func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func pct(num, denom int) int {
	if denom == 0 {
		return 0
	}
	return (num * 100) / denom
}

func die(err error) {
	fmt.Fprintln(os.Stderr, "cassette-gen:", err)
	os.Exit(1)
}

// Keep sort import used so go vet stays happy if we add ordering later.
var _ = sort.Strings
