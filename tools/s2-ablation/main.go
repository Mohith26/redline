// s2-ablation is Study S2 (spec Section 15), code-access ablation, at the
// SUSPECT stage: the M3 team (all seven suspect roles, same prompts and
// schema/citation validation as `redline run --method team`) is given either
// the ServiceMap plus code excerpts ("with_code") or the ServiceMap topology
// only ("topology_only"). Each valid hypothesis is scored against the answer
// key by bench/harness (class match, and a citation inside the truth range).
//
// The model sees a scratch copy of the target with truth.yaml removed. Calls
// go to local Ollama and are recorded to a cassette per target and condition.
// Generation uses temperature 0 and a fixed seed (as the engine does), so a
// rerun reproduces the same outputs; seeds are therefore not repeated.
//
// End-to-end S2 (judge-confirmed findings) needs `redline run` to support a
// topology-only SUSPECT input; scripts/s2_code_access.sh runs that arm through
// the bench runner when the engine advertises --code-access.
//
// Usage: go run ./tools/s2-ablation -root bench/targets -out results/S2_team.json
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Mohith26/redline/bench/harness"
	"github.com/Mohith26/redline/internal/agents"
	"github.com/Mohith26/redline/internal/intake"
	"github.com/Mohith26/redline/internal/llm"
	"github.com/Mohith26/redline/internal/types"
	"github.com/Mohith26/redline/schemas"
)

type roleRow struct {
	Role          string             `json:"role"`
	SchemaValid   bool               `json:"schema_valid"`
	CitationValid bool               `json:"citation_valid"`
	Accepted      bool               `json:"accepted"` // passed the runner's schema + citation validation and is not a null hypothesis
	Class         string             `json:"class,omitempty"`
	Evidence      []harness.Evidence `json:"evidence,omitempty"`
	ClassHit      bool               `json:"class_hit"`
	LocationHit   bool               `json:"location_hit"`
	Tokens        int                `json:"tokens"`
	WallMS        int64              `json:"wall_ms"`
	Err           string             `json:"err,omitempty"`
}

type targetRow struct {
	Target      string    `json:"target"`
	Condition   string    `json:"condition"`
	TruthClass  string    `json:"truth_class"`
	Accepted    int       `json:"accepted_hypotheses"`
	ClassHit    bool      `json:"class_hit"`    // some accepted hypothesis has the truth class
	LocationHit bool      `json:"location_hit"` // some accepted hypothesis cites a line inside the truth range
	Mechanism   bool      `json:"mechanism"`    // one hypothesis has both (Section 14.3 mechanism-correct shape)
	Tokens      int       `json:"tokens"`
	Cassette    string    `json:"cassette"`
	Roles       []roleRow `json:"roles"`
}

func main() {
	root := flag.String("root", "bench/targets", "bench targets dir")
	model := flag.String("model", "qwen2.5:7b", "ollama model")
	out := flag.String("out", "results/S2_team.json", "output file")
	cassDir := flag.String("cassettes", "runs/s2/cassettes", "cassette dir (one per target and condition)")
	only := flag.String("targets", "", "comma-separated subset (default: every bug target)")
	timeoutSec := flag.Int("timeout", 240, "per-call timeout seconds")
	flag.Parse()

	ents, err := os.ReadDir(*root)
	if err != nil {
		die(err)
	}
	want := map[string]bool{}
	for _, t := range strings.Split(*only, ",") {
		if t = strings.TrimSpace(t); t != "" {
			want[t] = true
		}
	}
	var rows []targetRow
	for _, e := range ents {
		td := filepath.Join(*root, e.Name())
		if !e.IsDir() || (len(want) > 0 && !want[e.Name()]) {
			continue
		}
		if _, err := os.Stat(filepath.Join(td, "target.yaml")); err != nil {
			continue
		}
		ak, err := harness.LoadAnswerKey(td)
		if err != nil || ak.Kind == "control" {
			continue
		}
		for _, cond := range []string{"with_code", "topology_only"} {
			fmt.Printf("=== %s %s\n", e.Name(), cond)
			r := runTeam(td, e.Name(), cond, *model, *cassDir, time.Duration(*timeoutSec)*time.Second, ak)
			fmt.Printf("    accepted=%d class_hit=%v location_hit=%v mechanism=%v tokens=%d\n", r.Accepted, r.ClassHit, r.LocationHit, r.Mechanism, r.Tokens)
			rows = append(rows, r)
			writeOut(*out, *model, rows, false)
		}
	}
	writeOut(*out, *model, rows, true)
	fmt.Printf("wrote %s\n", *out)
}

func writeOut(path, model string, rows []targetRow, done bool) {
	status := "running"
	if done {
		status = "complete"
	}
	env := harness.Environment(model)
	env["go_runtime"] = runtime.Version()
	rep := map[string]any{
		"study":       "S2",
		"title":       "Code-access ablation at the SUSPECT stage: M3 team with code excerpts vs ServiceMap topology only",
		"status":      status,
		"model":       model,
		"run_at":      time.Now().UTC().Format(time.RFC3339),
		"command":     "go run ./tools/s2-ablation " + strings.Join(os.Args[1:], " "),
		"environment": env,
		"seeds":       "temperature 0, request seed 1 (the engine's setting); deterministic, so one pass per condition",
		"scope":       "Hypothesis quality only (schema, citation, class and location against the answer key). Judge confirmation of these hypotheses is the end-to-end arm (results/S2_e2e_*.json) and needs the engine's --code-access flag.",
		"rows":        rows,
		"summary":     summarize(rows),
	}
	b, _ := json.MarshalIndent(rep, "", "  ")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		die(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		die(err)
	}
}

func summarize(rows []targetRow) map[string]any {
	out := map[string]any{}
	for _, cond := range []string{"with_code", "topology_only"} {
		var n, calls, schemaOK, citeOK, accepted, classHit, locHit, mech, tokens int
		for _, r := range rows {
			if r.Condition != cond {
				continue
			}
			n++
			tokens += r.Tokens
			if r.ClassHit {
				classHit++
			}
			if r.LocationHit {
				locHit++
			}
			if r.Mechanism {
				mech++
			}
			for _, rr := range r.Roles {
				calls++
				if rr.SchemaValid {
					schemaOK++
				}
				if rr.CitationValid {
					citeOK++
				}
				if rr.Accepted {
					accepted++
				}
			}
		}
		out[cond] = map[string]any{
			"targets": n, "calls": calls, "schema_valid": schemaOK, "citation_valid": citeOK, "accepted": accepted,
			"targets_class_hit": classHit, "targets_location_hit": locHit, "targets_mechanism": mech, "tokens": tokens,
			"mechanism_rate": frac(mech, n), "class_hit_rate": frac(classHit, n), "citation_valid_rate": frac(citeOK, calls),
		}
	}
	return out
}

func frac(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return float64(int(float64(a)/float64(b)*100+0.5)) / 100
}

// scrubCopy copies the target into a scratch dir without the answer key.
func scrubCopy(src string) (string, error) {
	dst, err := os.MkdirTemp("", "rl-s2-*")
	if err != nil {
		return "", err
	}
	err = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if strings.HasPrefix(filepath.Base(p), "truth.") {
			return nil
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	return dst, err
}

func runTeam(targetDir, name, cond, model, cassDir string, timeout time.Duration, ak harness.AnswerKey) targetRow {
	row := targetRow{Target: name, Condition: cond, TruthClass: ak.BugClass}
	work, err := scrubCopy(targetDir)
	if err != nil {
		row.Roles = append(row.Roles, roleRow{Role: "setup", Err: err.Error()})
		return row
	}
	defer os.RemoveAll(work)
	sm, err := intake.Draft(work)
	if err != nil {
		row.Roles = append(row.Roles, roleRow{Role: "intake", Err: err.Error()})
		return row
	}
	if err := os.MkdirAll(cassDir, 0o755); err != nil {
		die(err)
	}
	row.Cassette = filepath.Join(cassDir, name+"."+cond+".json")
	prov, err := llm.New(llm.Config{Provider: "ollama", Model: model, CassettePath: row.Cassette, CassetteMode: "record"})
	if err != nil {
		row.Roles = append(row.Roles, roleRow{Role: "llm", Err: err.Error()})
		return row
	}
	counter := &countingProvider{inner: prov}
	runner := &agents.Runner{
		Provider: counter,
		Budget:   agents.NewBudget(400000, 0),
		Prompts:  agents.DefaultPrompts(),
		FileReader: func(ctx context.Context, file string, line int) (string, error) {
			return readLine(filepath.Join(work, file), line)
		},
	}
	smBytes, _ := json.Marshal(sm)
	excerpts := "(topology-only mode: code excerpts are withheld; reason from the ServiceMap services, edges and knobs only)"
	if cond == "with_code" {
		excerpts = readExcerpts(work, filesFrom(sm, work))
	}
	validator, _ := schemas.Get()
	for _, role := range agents.SuspectRoles {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		before := counter.tokens
		start := time.Now()
		raw, callErr := runner.Call(ctx, role, model, map[string]any{
			"ServiceMap":   string(smBytes),
			"FileExcerpts": excerpts,
			"FleetFacts":   "(not available in the SUSPECT-stage ablation: no fleet is running)",
		})
		cancel()
		rr := roleRow{Role: string(role), WallMS: time.Since(start).Milliseconds(), Tokens: counter.tokens - before}
		if callErr != nil {
			rr.Err = callErr.Error()
		}
		var h types.Hypothesis
		if len(raw) > 0 && json.Unmarshal(raw, &h) == nil && h.Class != "" {
			rr.Class = h.Class
			if validator != nil {
				rr.SchemaValid = validator.ValidateJSON(schemas.KindHypothesis, raw) == nil
			}
			for _, e := range h.Evidence {
				rr.Evidence = append(rr.Evidence, harness.Evidence{File: e.File, Line: e.Line})
			}
		}
		rr.CitationValid = callErr == nil && len(raw) > 0
		null := h.Class == "other" || strings.EqualFold(h.PredictedVerdict, "STABLE") || h.Prior < 0.1
		rr.Accepted = callErr == nil && rr.Class != "" && !null
		if rr.Accepted {
			sc := harness.Score(ak, harness.ScoreInput{Method: "team", FindingStatus: "CONFIRMED", ConfirmedVerdict: ak.Accepted[:1], HypClass: h.Class, Evidence: rr.Evidence})
			rr.ClassHit = h.Class == ak.BugClass
			rr.LocationHit = locationHit(rr.Evidence, ak)
			row.Accepted++
			if rr.ClassHit {
				row.ClassHit = true
			}
			if rr.LocationHit {
				row.LocationHit = true
			}
			if sc.MechanismCorrect != nil && *sc.MechanismCorrect {
				row.Mechanism = true
			}
		}
		row.Tokens += rr.Tokens
		row.Roles = append(row.Roles, rr)
		fmt.Printf("    %-28s accepted=%v class=%s class_hit=%v loc_hit=%v %s\n", role, rr.Accepted, rr.Class, rr.ClassHit, rr.LocationHit, short(rr.Err))
	}
	return row
}

// locationHit: any citation inside a truth range, regardless of class.
func locationHit(ev []harness.Evidence, ak harness.AnswerKey) bool {
	probe := ak
	for _, e := range ev {
		sc := harness.Score(harness.AnswerKey{Kind: "bug", BugClass: "x", Accepted: probe.Accepted, Locations: probe.Locations},
			harness.ScoreInput{Method: "team", FindingStatus: "CONFIRMED", ConfirmedVerdict: probe.Accepted[:1], HypClass: "x", Evidence: []harness.Evidence{e}})
		if sc.MechanismCorrect != nil && *sc.MechanismCorrect {
			return true
		}
	}
	return false
}

type countingProvider struct {
	inner  llm.Provider
	tokens int
}

func (c *countingProvider) Name() string { return c.inner.Name() }
func (c *countingProvider) Generate(ctx context.Context, req llm.Request) (llm.Response, error) {
	r, err := c.inner.Generate(ctx, req)
	c.tokens += r.Tokens.Total
	return r, err
}

func short(s string) string {
	if len(s) > 120 {
		return s[:120]
	}
	return s
}

// filesFrom mirrors the engine's suspect file selection (cmd/redline
// suspectFilesFromMap + suspectFilesFallbackScan): up to 5 files named by
// knob evidence, else up to 5 source files under src/.
func filesFrom(sm types.ServiceMap, root string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range sm.Services {
		for _, k := range s.Knobs {
			i := strings.LastIndex(k.Evidence, ":")
			if i < 0 {
				continue
			}
			f := k.Evidence[:i]
			if f == "" || seen[f] {
				continue
			}
			seen[f] = true
			out = append(out, f)
			if len(out) >= 5 {
				return out
			}
		}
	}
	if len(out) > 0 {
		return out
	}
	for _, r := range []string{filepath.Join(root, "src"), root} {
		_ = filepath.WalkDir(r, func(p string, d fs.DirEntry, err error) error {
			if err != nil || len(out) >= 5 {
				return nil
			}
			if d.IsDir() {
				if b := d.Name(); b == "vendor" || b == "node_modules" || b == ".git" {
					return filepath.SkipDir
				}
				return nil
			}
			switch filepath.Ext(p) {
			case ".go", ".py", ".ts", ".js":
				rel, _ := filepath.Rel(root, p)
				out = append(out, rel)
			}
			return nil
		})
		if len(out) > 0 {
			break
		}
	}
	return out
}

// readExcerpts mirrors the engine's fileExcerpts: raw file content.
func readExcerpts(root string, rel []string) string {
	var sb strings.Builder
	for _, r := range rel {
		b, err := os.ReadFile(filepath.Join(root, r))
		if err != nil {
			continue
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

func die(err error) {
	fmt.Fprintln(os.Stderr, "s2-ablation:", err)
	os.Exit(1)
}
