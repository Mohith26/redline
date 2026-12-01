//go:build agentsllm

// Offline agent-quality harness (no Docker): runs the suspect agents against
// every zoo target's source exactly as SUSPECT does (same prompts, inputs,
// schema and citation validation) and writes a report. It never reads the
// answer key: schema validity and citation accuracy are measured against
// the source itself.
//
//	REDLINE_AGENTS_MODEL=qwen2.5:3b REDLINE_AGENTS_ROLES=single|team|both \
//	REDLINE_AGENTS_OUT=results/agents_llm_report_3b.json \
//	go test -tags agentsllm -run TestAgentsLLMReport -timeout 120m ./cmd/redline/
package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Mohith26/redline/internal/agents"
	"github.com/Mohith26/redline/internal/intake"
	"github.com/Mohith26/redline/internal/llm"
)

type ledgerProvider struct {
	inner llm.Provider
	last  llm.Response
	wall  time.Duration
}

func (l *ledgerProvider) Name() string { return l.inner.Name() }
func (l *ledgerProvider) Generate(ctx context.Context, r llm.Request) (llm.Response, error) {
	t0 := time.Now()
	resp, err := l.inner.Generate(ctx, r)
	l.last, l.wall = resp, time.Since(t0)
	return resp, err
}

func TestAgentsLLMReport(t *testing.T) {
	model := os.Getenv("REDLINE_AGENTS_MODEL")
	if model == "" {
		model = "qwen2.5:3b"
	}
	out := os.Getenv("REDLINE_AGENTS_OUT")
	if out == "" {
		out = "../../results/agents_llm_report_" + strings.ReplaceAll(strings.TrimPrefix(model, "qwen2.5:"), ":", "_") + ".json"
	}
	mode := os.Getenv("REDLINE_AGENTS_ROLES")
	var roles []agents.Role
	if mode == "" || mode == "single" || mode == "both" {
		roles = append(roles, agents.RoleSuspectAll)
	}
	if mode == "team" || mode == "both" {
		roles = append(roles, agents.SuspectRoles...)
	}
	cas := filepath.Join("..", "..", "cassettes", "agents_"+strings.ReplaceAll(model, ":", "_")+".json")
	base, err := llm.New(llm.Config{Provider: "ollama", Model: model, CassettePath: cas, CassetteMode: "record"})
	if err != nil {
		t.Fatal(err)
	}
	lp := &ledgerProvider{inner: base}
	root := filepath.Join("..", "..", "bench", "targets")
	ents, _ := os.ReadDir(root)
	var dirs []string
	for _, e := range ents {
		if _, err := os.Stat(filepath.Join(root, e.Name(), "target.yaml")); err == nil && e.IsDir() {
			if _, err := os.Stat(filepath.Join(root, e.Name(), "src")); err == nil {
				dirs = append(dirs, e.Name())
			}
		}
	}
	sort.Strings(dirs)
	type rec struct {
		Dir        string   `json:"target_dir"`
		Role       string   `json:"role"`
		SchemaOK   bool     `json:"schema_ok"`
		CitationOK bool     `json:"citation_ok"`
		Exact      bool     `json:"citation_exact"`
		Repaired   int      `json:"citation_repaired"`
		Null       bool     `json:"null_hypothesis"`
		Class      string   `json:"class,omitempty"`
		Error      string   `json:"error,omitempty"`
		Files      []string `json:"files_shown"`
		Prompt     int      `json:"prompt_tokens"`
		Completion int      `json:"completion_tokens"`
		WallMS     int64    `json:"wall_ms"`
		Hypothesis any      `json:"hypothesis,omitempty"`
	}
	var recs []rec
	ctx := context.Background()
	for _, d := range dirs {
		dir, _ := filepath.Abs(filepath.Join(root, d))
		ty, err := readTargetYAML(filepath.Join(dir, "target.yaml"))
		if err != nil {
			t.Logf("%s: %v", d, err)
			continue
		}
		sm, err := intake.Draft(dir)
		if err != nil {
			t.Logf("%s: draft: %v", d, err)
			continue
		}
		svcs := append([]string{ty.Entry}, ty.Dependencies...)
		facts := factsText(ty, ty.Replicas, svcs, false, ty.Replicas > 1, "least_conn", 18)
		for _, role := range roles {
			in := suspectInput{TargetDir: dir, ServiceMap: sm, Facts: facts, CodeAccess: codeAccess(), TokenBudget: 0}
			cands, calls, shown := runSuspects(ctx, lp, model, in, []agents.Role{role}, "harness")
			r := rec{Dir: d, Role: string(role), Files: shown, Prompt: lp.last.Tokens.Prompt, Completion: lp.last.Tokens.Completion, WallMS: lp.wall.Milliseconds()}
			if len(calls) > 0 {
				c := calls[0]
				r.SchemaOK, r.CitationOK, r.Error, r.Class = c.SchemaOK, c.CitationOK, c.Error, c.Class
				r.Exact, r.Repaired = c.CitationExact, c.CitationRepaired
				r.Null = c.OK && len(cands) == 0
			}
			if len(cands) > 0 {
				r.Hypothesis = cands[0].Hyp
			}
			recs = append(recs, r)
			t.Logf("%s %s schema=%v cite=%v null=%v class=%s err=%s (%d+%d tok, %d ms)", d, role, r.SchemaOK, r.CitationOK, r.Null, r.Class, r.Error, r.Prompt, r.Completion, r.WallMS)
		}
	}
	n, sOK, cOK, nulls, exact := len(recs), 0, 0, 0, 0
	classes := map[string]int{}
	for _, r := range recs {
		if r.Exact {
			exact++
		}
		if r.Class != "" && !r.Null {
			classes[r.Role+" "+r.Class]++
		}
		if r.SchemaOK {
			sOK++
		}
		if r.CitationOK {
			cOK++
		}
		if r.Null {
			nulls++
		}
	}
	doc := map[string]any{
		"id": "agents_llm_report", "model": model, "prompt_version": agents.SuspectPromptVersion, "roles": mode, "code_access": codeAccess(), "num_ctx": llm.NumCtx(),
		"calls": n, "schema_valid": sOK, "citation_valid": cOK, "null_hypotheses": nulls,
		"schema_validity": frac(sOK, n), "citation_accuracy": frac(cOK, n),
		"citation_exact": exact, "citation_accuracy_exact": frac(exact, n), "classes_by_role": classes,
		"definition": "schema_valid: output parsed and matched schemas/hypothesis.schema.json; citation_exact: every evidence quote appears within 3 non-blank lines of the cited file:line as emitted; citation_valid: the same after the engine's repair (a quote of >= 12 chars that matches exactly one line of the cited file gets that line number); no answer key is read",
		"command":    "REDLINE_AGENTS_MODEL=" + model + " REDLINE_AGENTS_ROLES=" + mode + " go test -tags agentsllm -run TestAgentsLLMReport -timeout 120m ./cmd/redline/",
		"cassette":   strings.TrimPrefix(cas, "../../"),
		"updated_at": time.Now().Format(time.RFC3339),
		"records":    recs,
	}
	b, _ := json.MarshalIndent(doc, "", "  ")
	if err := os.WriteFile(out, b, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("calls=%d schema_valid=%d citation_valid=%d nulls=%d -> %s", n, sOK, cOK, nulls, out)
}

func frac(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return float64(a) / float64(b)
}

// TestHypothesisPrepass records the agent SUSPECT phase (Cartographer, class
// hunters, single agent, LLM Planner ranking) for every zoo target with no
// fleet, into the hypotheses cache that `redline run` reuses
// (REDLINE_HYPOTHESES_CACHE). Work order: team/full, single_agent/full,
// team/topology, single_agent/topology; 2 workers (at most 2 concurrent
// Ollama requests). Progress is logged per entry, so a cut-short window
// shows exactly what was covered.
//
//	REDLINE_AGENTS_MODEL=qwen2.5:7b REDLINE_PREPASS_DIR=cassettes/hypotheses \
//	go test -tags agentsllm -run TestHypothesisPrepass -timeout 100m -v ./cmd/redline/
func TestHypothesisPrepass(t *testing.T) {
	model := os.Getenv("REDLINE_AGENTS_MODEL")
	if model == "" {
		model = "qwen2.5:7b"
	}
	dir := os.Getenv("REDLINE_PREPASS_DIR")
	if dir == "" {
		dir = "../../cassettes/hypotheses"
	}
	only := os.Getenv("REDLINE_PREPASS_TARGETS") // comma list of target dir names; empty = all
	plan := os.Getenv("REDLINE_PREPASS_PLAN")    // e.g. "team/full,single_agent/full"; empty = all four
	if plan == "" {
		plan = "team/full,single_agent/full,team/topology,single_agent/topology"
	}
	cas := filepath.Join("..", "..", "cassettes", "prepass_"+strings.ReplaceAll(model, ":", "_")+".json")
	base, err := llm.New(llm.Config{Provider: "ollama", Model: model, CassettePath: cas, CassetteMode: "record"})
	if err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(dir, 0o755)
	root := filepath.Join("..", "..", "bench", "targets")
	ents, _ := os.ReadDir(root)
	var targets []string
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, e.Name(), "src")); err != nil {
			continue
		}
		if only != "" && !strings.Contains(","+only+",", ","+e.Name()+",") {
			continue
		}
		targets = append(targets, e.Name())
	}
	sort.Strings(targets)
	ctx := context.Background()
	host := (&runCtx{}).hostCPUs(ctx)
	type job struct{ target, method, access string }
	var jobs []job
	for _, step := range strings.Split(plan, ",") {
		ma := strings.SplitN(strings.TrimSpace(step), "/", 2)
		if len(ma) != 2 {
			continue
		}
		for _, tg := range targets {
			jobs = append(jobs, job{tg, ma[0], ma[1]})
		}
	}
	ch := make(chan job)
	type done struct {
		J     job
		Key   string
		Cands int
		Calls int
		OK    int
		WallS float64
		Err   string
	}
	res := make(chan done)
	worker := func() {
		for j := range ch {
			t0 := time.Now()
			d := done{J: j}
			tdir, _ := filepath.Abs(filepath.Join(root, j.target))
			ty, err := readTargetYAML(filepath.Join(tdir, "target.yaml"))
			if err != nil {
				d.Err = err.Error()
				res <- d
				continue
			}
			sm, err := intake.Draft(tdir)
			if err != nil {
				d.Err = err.Error()
				res <- d
				continue
			}
			key, tree := suspectCacheKey(tdir, j.method, model, j.access)
			d.Key = key
			if _, err := os.Stat(filepath.Join(dir, key+".json")); err == nil {
				d.Err = "already recorded"
				res <- d
				continue
			}
			svcs := composeServices(tdir, ty)
			facts := factsText(ty, ty.Replicas, svcs, len(ty.Dependencies) > 0, ty.Replicas > 1, (&runCtx{target: ty}).lbPolicy(), host)
			in := suspectInput{TargetDir: tdir, ServiceMap: sm, Facts: facts, CodeAccess: j.access}
			rec := agentSuspectPhase(ctx, base, model, j.method, in, ty.Entry, j.method+".ollama", 30)
			rec.Key, rec.TreeHash = key, tree
			for _, c := range rec.Calls {
				d.Calls++
				if c.OK {
					d.OK++
				}
			}
			d.Cands = len(rec.Candidates)
			if err := writeJSON(filepath.Join(dir, key+".json"), rec); err != nil {
				d.Err = err.Error()
			}
			d.WallS = time.Since(t0).Seconds()
			res <- d
		}
	}
	go worker()
	go worker()
	go func() {
		for _, j := range jobs {
			ch <- j
		}
		close(ch)
	}()
	var all []done
	for range jobs {
		d := <-res
		all = append(all, d)
		t.Logf("%s PREPASS %d/%d %s %s/%s key=%s calls=%d ok=%d candidates=%d %.0fs %s", time.Now().Format("15:04:05"), len(all), len(jobs), d.J.target, d.J.method, d.J.access, d.Key, d.Calls, d.OK, d.Cands, d.WallS, d.Err)
	}
	b, _ := json.MarshalIndent(map[string]any{"model": model, "prompt_version": agents.SuspectPromptVersion, "finished_at": time.Now().Format(time.RFC3339), "entries": all}, "", "  ")
	_ = os.WriteFile(filepath.Join(dir, "_prepass_"+strings.ReplaceAll(model, ":", "_")+"_"+time.Now().Format("20060102T150405")+".json"), b, 0o644)
}

// composeServices lists the target's compose services (what the running
// fleet would show), falling back to entry + dependencies.
func composeServices(dir string, ty targetYAML) []string {
	out, err := runCmdOut(context.Background(), "docker", []string{"compose", "-f", filepath.Join(dir, "compose.yaml"), "config", "--services"}, 30*time.Second)
	if err == nil {
		var s []string
		for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
			if l = strings.TrimSpace(l); l != "" {
				s = append(s, l)
			}
		}
		if len(s) > 0 {
			return s
		}
	}
	return append([]string{ty.Entry}, ty.Dependencies...)
}
