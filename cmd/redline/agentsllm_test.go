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
		"id": "agents_llm_report", "model": model, "roles": mode, "code_access": codeAccess(), "num_ctx": llm.NumCtx(),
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
