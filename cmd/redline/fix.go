// fix.go is the FIX stage (Section 13 steps 1-3): the Fixer agent proposes
// exact edits for the confirmed hypothesis, Redline applies them to the
// investigation's private copy of the target (runs/<inv>/worktree), writes the
// unified diff it applied as fix.patch, and rebuilds. If applying or building
// fails, the error goes back to the Fixer once. Target-local fix.patch files
// in bench/targets are never used: they are test fixtures, not Redline output.
package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Mohith26/redline/internal/agents"
	"github.com/Mohith26/redline/internal/llm"
)

type fixAttempt struct {
	N         int              `json:"n"`
	Rationale string           `json:"rationale,omitempty"`
	Edits     []agents.FixEdit `json:"edits,omitempty"`
	Error     string           `json:"error,omitempty"`
	Tokens    int              `json:"tokens"`
}

type fixRecord struct {
	Status    string       `json:"status"` // applied | failed | skipped | no_fixer
	Reason    string       `json:"reason,omitempty"`
	Source    string       `json:"source"`
	Patch     string       `json:"patch,omitempty"`
	Files     []string     `json:"files,omitempty"`
	Attempts  []fixAttempt `json:"attempts,omitempty"`
	BuildWall float64      `json:"build_wall_s,omitempty"`
}

// llmProvider returns the provider for agent calls. Live Ollama calls are
// recorded into runs/<inv>/cassette.json so the run can be replayed with
// --llm cassette --cassette <that file>.
func (rc *runCtx) llmProvider() (llm.Provider, error) {
	if rc.provider != nil {
		return rc.provider, nil
	}
	cfg := llm.Config{Provider: rc.llmMode, Model: rc.model}
	switch rc.llmMode {
	case "cassette":
		if _, err := os.Stat(rc.cassettePath); err != nil {
			return nil, fmt.Errorf("cassette %s missing", rc.cassettePath)
		}
		cfg.CassettePath = rc.cassettePath
	case "ollama":
		cfg.CassettePath = filepath.Join(rc.runsDir, "cassette.json")
		cfg.CassetteMode = "record"
	case "none", "":
		return nil, fmt.Errorf("llm disabled (--llm none)")
	}
	p, err := llm.New(cfg)
	if err != nil {
		return nil, err
	}
	rc.provider = &countingProvider{inner: p, rc: rc}
	return rc.provider, nil
}

// countingProvider tallies calls and tokens for the run summary.
type countingProvider struct {
	inner llm.Provider
	rc    *runCtx
}

func (c *countingProvider) Name() string { return c.inner.Name() }
func (c *countingProvider) Generate(ctx context.Context, req llm.Request) (llm.Response, error) {
	r, err := c.inner.Generate(ctx, req)
	c.rc.llmCalls++
	c.rc.llmTokens += r.Tokens.Total
	if err != nil {
		c.rc.llmErrors++
	}
	return r, err
}

func (rc *runCtx) stepFix(ctx context.Context) error {
	rec := rc.fix(ctx)
	rc.fixRec = rec
	rc.fixApplied = rec.Status == "applied"
	rc.fixSource = rec.Source
	rc.fixPatchPath = rec.Patch
	fmt.Printf("[FIX] status=%s %s\n", rec.Status, rec.Reason)
	return rc.putArtifact(ctx, "fix.json", rec)
}

func (rc *runCtx) fix(ctx context.Context) fixRecord {
	if rc.finding == nil {
		return fixRecord{Status: "skipped", Source: "none", Reason: "no confirmed finding"}
	}
	if rc.detectOnly {
		return fixRecord{Status: "skipped", Source: "none", Reason: "--detect-only"}
	}
	h := rc.finding.Effective
	if rc.llmMode == "none" {
		return fixRecord{Status: "no_fixer", Source: "none", Reason: "the Fixer is an LLM role and --llm none was set"}
	}
	var paths []string
	seen := map[string]bool{}
	for _, e := range h.Evidence {
		if seen[e.File] || len(paths) >= 3 {
			continue
		}
		if _, err := os.Stat(filepath.Join(rc.worktree, e.File)); err == nil {
			seen[e.File] = true
			paths = append(paths, e.File)
		}
	}
	if len(paths) == 0 {
		return fixRecord{Status: "skipped", Source: "none", Reason: "confirmed hypothesis cites no source file (search methods carry no mechanism)"}
	}
	sort.Strings(paths)
	orig := map[string]string{}
	for _, p := range paths {
		b, err := os.ReadFile(filepath.Join(rc.worktree, p))
		if err != nil {
			return fixRecord{Status: "failed", Source: "llm", Reason: err.Error()}
		}
		orig[p] = string(b)
	}
	p, err := rc.llmProvider()
	if err != nil {
		return fixRecord{Status: "failed", Source: "llm", Reason: err.Error()}
	}
	rec := fixRecord{Source: "llm." + rc.llmMode, Files: paths}
	prevErr := ""
	for attempt := 1; attempt <= 2; attempt++ {
		fp, tok, err := agents.ProposeFix(ctx, p, rc.model, h, orig, prevErr)
		at := fixAttempt{N: attempt, Rationale: fp.Rationale, Edits: fp.Edits, Tokens: tok.Total}
		if err != nil {
			at.Error = err.Error()
			rec.Attempts = append(rec.Attempts, at)
			prevErr = err.Error()
			continue
		}
		newFiles, err := agents.ApplyEdits(orig, fp.Edits)
		if err != nil {
			at.Error = "apply: " + err.Error()
			rec.Attempts = append(rec.Attempts, at)
			prevErr = at.Error
			continue
		}
		patch, err := unifiedDiff(rc.runsDir, orig, newFiles)
		if err != nil || strings.TrimSpace(patch) == "" {
			at.Error = "edits produced no change"
			rec.Attempts = append(rec.Attempts, at)
			prevErr = at.Error
			continue
		}
		for f, c := range newFiles {
			_ = os.WriteFile(filepath.Join(rc.worktree, f), []byte(c), 0o644)
		}
		t0 := time.Now()
		out, berr := rc.composeBuild(ctx)
		rec.BuildWall = time.Since(t0).Seconds()
		if berr != nil {
			for f, c := range orig {
				_ = os.WriteFile(filepath.Join(rc.worktree, f), []byte(c), 0o644)
			}
			at.Error = "build: " + tailStr(out, 1200)
			rec.Attempts = append(rec.Attempts, at)
			prevErr = at.Error
			continue
		}
		rec.Attempts = append(rec.Attempts, at)
		pp := filepath.Join(rc.runsDir, "fix.patch")
		_ = os.WriteFile(pp, []byte(patch), 0o644)
		rec.Patch = pp
		if err := runCmd(ctx, "docker", rc.composeArgs("up", "-d", "--force-recreate"), nil, 5*time.Minute); err != nil {
			rec.Status, rec.Reason = "failed", "compose up after fix: "+err.Error()
			return rec
		}
		if port, err := rc.discoverEntryPort(ctx); err == nil {
			rc.entryHostPort = port
		}
		if err := rc.waitEntryHTTP(ctx, 90*time.Second); err != nil {
			rec.Status, rec.Reason = "failed", "fixed service did not come up: "+err.Error()
			return rec
		}
		rec.Status = "applied"
		rec.Reason = fp.Rationale
		return rec
	}
	rec.Status = "failed"
	rec.Reason = "Fixer did not produce an applicable, building patch in 2 attempts"
	return rec
}

func (rc *runCtx) composeBuild(ctx context.Context) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(cctx, "docker", rc.composeArgs("build")...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return buf.String(), err
}

// unifiedDiff writes a/ and b/ trees under runs/<inv>/fixdiff and returns
// `diff -u` output with a/ b/ path labels (applies with patch -p1).
func unifiedDiff(runsDir string, before, after map[string]string) (string, error) {
	root := filepath.Join(runsDir, "fixdiff")
	_ = os.RemoveAll(root)
	var names []string
	for f := range after {
		names = append(names, f)
	}
	sort.Strings(names)
	var out strings.Builder
	for _, f := range names {
		if before[f] == after[f] {
			continue
		}
		a := filepath.Join(root, "a", f)
		b := filepath.Join(root, "b", f)
		_ = os.MkdirAll(filepath.Dir(a), 0o755)
		_ = os.MkdirAll(filepath.Dir(b), 0o755)
		if err := os.WriteFile(a, []byte(before[f]), 0o644); err != nil {
			return "", err
		}
		if err := os.WriteFile(b, []byte(after[f]), 0o644); err != nil {
			return "", err
		}
		cmd := exec.Command("diff", "-u", "-L", "a/"+f, "-L", "b/"+f, a, b)
		o, _ := cmd.Output() // exit 1 means "differs"
		out.Write(o)
	}
	return out.String(), nil
}
