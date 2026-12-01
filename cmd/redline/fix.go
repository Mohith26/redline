// fix.go is the FIX stage (Section 13 steps 1-3): the Fixer agent proposes
// exact edits for the confirmed hypothesis, Redline applies them to the
// investigation's private copy of the target (runs/<inv>/worktree), writes the
// unified diff it applied as fix.patch, runs a language check on the changed
// files (fixcheck.go), rebuilds, and waits for the entry to answer. If
// applying, checking, building, or starting fails, the exact error (with a
// container log tail for a failed start) goes back to the Fixer, up to two
// retries. Target-local fix.patch files
// in bench/targets are never used: they are test fixtures, not Redline output.
package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Mohith26/redline/internal/agents"
	"github.com/Mohith26/redline/internal/llm"
	"github.com/Mohith26/redline/internal/types"
)

type fixAttempt struct {
	N         int              `json:"n"`
	Rationale string           `json:"rationale,omitempty"`
	Edits     []agents.FixEdit `json:"edits,omitempty"`
	Check     string           `json:"check,omitempty"`
	Error     string           `json:"error,omitempty"`
	Tokens    int              `json:"tokens"`
}

type fixRecord struct {
	EarlyProposal string       `json:"early_proposal_at,omitempty"`
	Status        string       `json:"status"` // applied | failed | skipped | no_fixer
	Reason        string       `json:"reason,omitempty"`
	Source        string       `json:"source"`
	Patch         string       `json:"patch,omitempty"`
	Files         []string     `json:"files,omitempty"`
	Attempts      []fixAttempt `json:"attempts,omitempty"`
	BuildWall     float64      `json:"build_wall_s,omitempty"`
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

// countingProvider tallies calls and tokens for the run summary and keeps a
// per-call ledger (role, tokens, wall time) that REPORT writes to
// llm_calls.json. USD is 0 for local models.
type countingProvider struct {
	inner llm.Provider
	rc    *runCtx
	mu    sync.Mutex
	calls []llmCallRec
}

// llmCallRec is one model call as persisted for the web app and the bench.
type llmCallRec struct {
	Seq              int     `json:"seq"`
	Role             string  `json:"role"`
	Provider         string  `json:"provider"`
	Model            string  `json:"model"`
	StartedAt        string  `json:"started_at"`
	WallMS           int64   `json:"wall_ms"`
	ModelMS          int64   `json:"model_ms"`
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	TotalTokens      int     `json:"total_tokens"`
	USD              float64 `json:"usd"`
	OK               bool    `json:"ok"`
	Error            string  `json:"error,omitempty"`
}

type roleKey struct{}

// withRole tags a context with the agent role making the next model call.
func withRole(ctx context.Context, role string) context.Context {
	return context.WithValue(ctx, roleKey{}, role)
}

func (c *countingProvider) Name() string { return c.inner.Name() }
func (c *countingProvider) Generate(ctx context.Context, req llm.Request) (llm.Response, error) {
	if c.rc.llmMode != "cassette" {
		defer enterLLM(ctx)()
	}
	start := time.Now()
	r, err := c.inner.Generate(ctx, req)
	c.rc.llmCalls++
	c.rc.llmTokens += r.Tokens.Total
	if err != nil {
		c.rc.llmErrors++
	}
	role, _ := ctx.Value(roleKey{}).(string)
	c.mu.Lock()
	c.calls = append(c.calls, llmCallRec{
		Seq: len(c.calls) + 1, Role: role, Provider: c.inner.Name(), Model: req.Model,
		StartedAt: start.UTC().Format(time.RFC3339Nano), WallMS: time.Since(start).Milliseconds(), ModelMS: r.Elapsed,
		PromptTokens: r.Tokens.Prompt, CompletionTokens: r.Tokens.Completion, TotalTokens: r.Tokens.Total,
		USD: r.Usd, OK: err == nil, Error: errStr(err),
	})
	c.mu.Unlock()
	return r, err
}

// llmLedger returns the per-call ledger and its totals.
func (rc *runCtx) llmLedger() ([]llmCallRec, map[string]any) {
	var calls []llmCallRec
	if cp, ok := rc.provider.(*countingProvider); ok {
		cp.mu.Lock()
		calls = append(calls, cp.calls...)
		cp.mu.Unlock()
	}
	return ledgerTotals(calls)
}

func ledgerTotals(calls []llmCallRec) ([]llmCallRec, map[string]any) {
	var tok, ptok, ctok int
	var wall int64
	usd := 0.0
	for _, c := range calls {
		tok += c.TotalTokens
		ptok += c.PromptTokens
		ctok += c.CompletionTokens
		wall += c.WallMS
		usd += c.USD
	}
	return calls, map[string]any{"calls": len(calls), "prompt_tokens": ptok, "completion_tokens": ctok,
		"total_tokens": tok, "wall_ms": wall, "usd": usd}
}

// recordingProvider keeps a per-call ledger without touching run counters
// (used by the agent SUSPECT phase, live or offline).
type recordingProvider struct {
	inner llm.Provider
	mu    sync.Mutex
	calls []llmCallRec
}

func (r *recordingProvider) Name() string { return r.inner.Name() }
func (r *recordingProvider) Generate(ctx context.Context, req llm.Request) (llm.Response, error) {
	if !strings.HasPrefix(r.inner.Name(), "cassette") {
		defer enterLLM(ctx)()
	}
	start := time.Now()
	resp, err := r.inner.Generate(ctx, req)
	role, _ := ctx.Value(roleKey{}).(string)
	r.mu.Lock()
	r.calls = append(r.calls, llmCallRec{Seq: len(r.calls) + 1, Role: role, Provider: r.inner.Name(), Model: req.Model,
		StartedAt: start.UTC().Format(time.RFC3339Nano), WallMS: time.Since(start).Milliseconds(), ModelMS: resp.Elapsed,
		PromptTokens: resp.Tokens.Prompt, CompletionTokens: resp.Tokens.Completion, TotalTokens: resp.Tokens.Total,
		USD: resp.Usd, OK: err == nil, Error: errStr(err)})
	r.mu.Unlock()
	return resp, err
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
	// A redo of FIX must start from the unfixed code: put back any file an
	// earlier FIX attempt wrote (originals are kept in runs/<inv>/fix.orig).
	if n := rc.restoreFixOriginals(); n > 0 {
		fmt.Printf("[FIX] restored %d file(s) an earlier FIX had patched\n", n)
	}
	// Patches from an earlier FIX run are stale now (earlier fix.json
	// copies keep the history).
	for _, f := range append([]string{filepath.Join(rc.runsDir, "fix.patch")}, globOrNil(filepath.Join(rc.runsDir, "fix.attempt-*.patch"))...) {
		_ = os.Remove(f)
	}
	paths, orig, ferr := rc.fixInputs(h)
	if ferr != "" {
		st := "failed"
		if len(paths) == 0 {
			st = "skipped"
		}
		return fixRecord{Status: st, Source: "none", Reason: ferr}
	}
	p, err := rc.llmProvider()
	if err != nil {
		return fixRecord{Status: "failed", Source: "llm", Reason: err.Error()}
	}
	rec := fixRecord{Source: "llm." + rc.llmMode, Files: paths}
	restore := func() {
		for f, c := range orig {
			_ = os.WriteFile(filepath.Join(rc.worktree, f), []byte(c), 0o644)
		}
	}
	prevErr := ""
	lastFail := ""
	for attempt := 1; attempt <= fixMaxAttempts; attempt++ {
		var fp agents.FixProposal
		var tok llm.Tokens
		var err error
		if early, ok := earlyFix[rc]; ok && attempt == 1 {
			// Proposed right after TEST (inside the model window); the
			// apply, check, and build steps below still run now.
			fp, tok, err = early.fp, early.tok, early.err
			rec.EarlyProposal = early.at
		} else {
			fp, tok, err = agents.ProposeFix(withRole(ctx, "fixer"), p, rc.postModel(), h, orig, prevErr)
		}
		at := fixAttempt{N: attempt, Rationale: fp.Rationale, Edits: fp.Edits, Tokens: tok.Total}
		fail := func(msg string) {
			at.Error = msg
			rec.Attempts = append(rec.Attempts, at)
			prevErr = msg
			lastFail = msg
		}
		if err != nil {
			fail(err.Error())
			continue
		}
		newFiles, err := agents.ApplyEdits(orig, fp.Edits)
		if err != nil {
			fail("apply: " + err.Error())
			continue
		}
		patch, err := unifiedDiff(rc.runsDir, orig, newFiles)
		if err != nil || strings.TrimSpace(patch) == "" {
			fail("edits produced no change")
			continue
		}
		if whitespaceOnly(orig, newFiles) {
			fail("your edit changed only whitespace or indentation, which does not change behavior; change the code that causes the mechanism")
			continue
		}
		_ = os.WriteFile(filepath.Join(rc.runsDir, fmt.Sprintf("fix.attempt-%d.patch", attempt)), []byte(patch), 0o644)
		rc.saveFixOriginals(orig)
		var changed []string
		for f, c := range newFiles {
			if c != orig[f] {
				changed = append(changed, f)
			}
			_ = os.WriteFile(filepath.Join(rc.worktree, f), []byte(c), 0o644)
		}
		clog, cerr := runFixChecks(ctx, rc.worktree, changed)
		at.Check = clog
		fmt.Printf("[FIX] attempt %d check: %s\n", attempt, clog)
		if cerr != nil {
			msg := cerr.Error() + errorContext(cerr.Error(), newFiles)
			restore()
			fail(msg)
			continue
		}
		t0 := time.Now()
		out, berr := rc.composeBuild(ctx)
		rec.BuildWall = time.Since(t0).Seconds()
		if berr != nil {
			restore()
			fail("build: " + tailStr(out, 1200))
			continue
		}
		pp := filepath.Join(rc.runsDir, "fix.patch")
		_ = os.WriteFile(pp, []byte(patch), 0o644)
		rec.Patch = pp
		if err := runCmd(ctx, "docker", rc.composeArgs("up", "-d", "--force-recreate"), nil, 5*time.Minute); err != nil {
			restore()
			fail("compose up after fix: " + err.Error() + "\n" + rc.fleetLogsTail(ctx))
			continue
		}
		if port, err := rc.discoverEntryPort(ctx); err == nil {
			rc.entryHostPort = port
		}
		if err := rc.waitEntryHTTP(ctx, 90*time.Second); err != nil {
			logs := rc.fleetLogsTail(ctx)
			restore()
			fail("the patched service did not come up (" + err.Error() + "). Container logs tail:\n" + logs)
			continue
		}
		rec.Attempts = append(rec.Attempts, at)
		rec.Status = "applied"
		rec.Reason = fp.Rationale
		return rec
	}
	// Leave the fleet on the unfixed code so later steps measure the
	// original service.
	restore()
	if _, err := rc.composeBuild(ctx); err == nil {
		_ = runCmd(ctx, "docker", rc.composeArgs("up", "-d", "--force-recreate"), nil, 5*time.Minute)
	}
	rec.Status = "failed"
	rec.Reason = fmt.Sprintf("Fixer did not produce a patch that applies, passes the language check, builds, and comes up in %d attempts; last error: %s", fixMaxAttempts, firstLine(lastFail))
	return rec
}

// saveFixOriginals keeps the unpatched contents of the files FIX is about to
// write (first write wins, so a redo never snapshots patched code).
func (rc *runCtx) saveFixOriginals(orig map[string]string) {
	root := filepath.Join(rc.runsDir, "fix.orig")
	for f, c := range orig {
		dst := filepath.Join(root, f)
		if fileExists(dst) {
			continue
		}
		_ = os.MkdirAll(filepath.Dir(dst), 0o755)
		_ = os.WriteFile(dst, []byte(c), 0o644)
	}
}

// restoreFixOriginals writes every snapshotted original back into the
// worktree and returns how many files differed.
func (rc *runCtx) restoreFixOriginals() int {
	root := filepath.Join(rc.runsDir, "fix.orig")
	n := 0
	_ = filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		want, _ := os.ReadFile(p)
		dst := filepath.Join(rc.worktree, rel)
		if have, _ := os.ReadFile(dst); string(have) != string(want) {
			_ = os.WriteFile(dst, want, 0o644)
			n++
		}
		return nil
	})
	return n
}

func globOrNil(p string) []string {
	m, _ := filepath.Glob(p)
	return m
}

// whitespaceOnly reports whether every changed file differs from the
// original only in whitespace.
func whitespaceOnly(orig, after map[string]string) bool {
	squash := func(s string) string { return strings.Join(strings.Fields(s), "") }
	changed := false
	for f, c := range after {
		if c == orig[f] {
			continue
		}
		changed = true
		if squash(c) != squash(orig[f]) {
			return false
		}
	}
	return changed
}

var errPosRe = regexp.MustCompile(`([\w./-]+\.(?:go|js|mjs|cjs|py)):(\d+)`)

// errorContext appends the numbered lines around the first file:line in a
// check error, from the patched file, so the Fixer sees what it produced.
func errorContext(msg string, files map[string]string) string {
	m := errPosRe.FindStringSubmatch(msg)
	if m == nil {
		return ""
	}
	line, _ := strconv.Atoi(m[2])
	for f, c := range files {
		if f != m[1] && !strings.HasSuffix(f, "/"+strings.TrimPrefix(m[1], "./")) {
			continue
		}
		ls := strings.Split(c, "\n")
		lo, hi := line-7, line+6
		if lo < 1 {
			lo = 1
		}
		if hi > len(ls) {
			hi = len(ls)
		}
		var b strings.Builder
		fmt.Fprintf(&b, "\nYour patched %s around line %d (numbered):\n", f, line)
		for i := lo; i <= hi; i++ {
			fmt.Fprintf(&b, "%4d| %s\n", i, ls[i-1])
		}
		return b.String()
	}
	return ""
}

// fixMaxAttempts is one proposal plus two retries with the error fed back.
const fixMaxAttempts = 3

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

// fleetLogsTail returns the last log lines of the fleet's containers (for the
// Fixer when a patched service fails to come up).
func (rc *runCtx) fleetLogsTail(ctx context.Context) string {
	ps, _ := runCmdCombinedQuiet(ctx, "docker", rc.composeArgs("ps", "-a", "--format", "{{.Service}}: {{.Status}}"), time.Minute)
	out, _ := runCmdCombinedQuiet(ctx, "docker", rc.composeArgs("logs", "--no-color", "--tail", "12"), time.Minute)
	logs := strings.TrimSpace(out)
	if logs == "" {
		logs = "(no output; the process printed nothing before stopping or hanging)"
	}
	return "container status:\n" + tailStr(strings.TrimSpace(ps), 400) + "\nlogs:\n" + tailStr(logs, 900)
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

// postModel is the model for the roles that run after a confirmation
// (Analyst, Reporter, Fixer). REDLINE_POST_MODEL overrides --model. With
// REDLINE_MODEL_WINDOWS ("20:30-22:00,02:00-03:30", local time) and
// REDLINE_POST_FALLBACK set, --model is used inside a window and the
// fallback model outside it (the shared Ollama host can only serve the larger
// model in agreed windows). Every call's model is in llm_calls.json.
//
// With a window and a fallback set, REDLINE_POST_MODEL is the in-window
// model (so a resumed run recorded with a small model can use the larger
// one inside the window); without them it overrides --model outright.
func (rc *runCtx) postModel() string {
	return postModelAt(rc.model, time.Now())
}

func postModelAt(model string, now time.Time) string {
	if m := os.Getenv("REDLINE_POST_MODEL"); m != "" {
		model = m
	}
	if w, fb := os.Getenv("REDLINE_MODEL_WINDOWS"), os.Getenv("REDLINE_POST_FALLBACK"); w != "" && fb != "" && !inWindows(w, now) {
		return fb
	}
	return model
}

func inWindows(spec string, now time.Time) bool {
	cur := now.Hour()*60 + now.Minute()
	for _, part := range strings.Split(spec, ",") {
		var h1, m1, h2, m2 int
		if _, err := fmt.Sscanf(strings.TrimSpace(part), "%d:%d-%d:%d", &h1, &m1, &h2, &m2); err != nil {
			continue
		}
		a, b := h1*60+m1, h2*60+m2
		if (a <= b && cur >= a && cur < b) || (a > b && (cur >= a || cur < b)) {
			return true
		}
	}
	return false
}

// fixInputs returns the (at most 3) source files the confirmed hypothesis
// cites, with their contents from the investigation worktree.
func (rc *runCtx) fixInputs(h types.Hypothesis) ([]string, map[string]string, string) {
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
		return nil, nil, "confirmed hypothesis cites no source file (search methods carry no mechanism)"
	}
	sort.Strings(paths)
	orig := map[string]string{}
	for _, p := range paths {
		b, err := os.ReadFile(filepath.Join(rc.worktree, p))
		if err != nil {
			return paths, nil, err.Error()
		}
		orig[p] = string(b)
	}
	return paths, orig, ""
}

// checkInWorktree writes newFiles into the worktree, runs the language
// checks on the changed ones, and restores the original contents.
func (rc *runCtx) checkInWorktree(ctx context.Context, orig, newFiles map[string]string) error {
	var changed []string
	for f, c := range newFiles {
		if c == orig[f] {
			continue
		}
		changed = append(changed, f)
		_ = os.WriteFile(filepath.Join(rc.worktree, f), []byte(c), 0o644)
	}
	defer func() {
		for _, f := range changed {
			_ = os.WriteFile(filepath.Join(rc.worktree, f), []byte(orig[f]), 0o644)
		}
	}()
	_, err := runFixChecks(ctx, rc.worktree, changed)
	return err
}

// earlyProposal is a Fixer proposal made right after TEST confirmed, so the
// model call happens while the model is available; FIX applies it later.
type earlyProposal struct {
	fp       agents.FixProposal
	tok      llm.Tokens
	err      error
	checkErr string // the last early language-check failure, if any
	at       string
}

var earlyFix = map[*runCtx]earlyProposal{}

// proposeEarly runs the Fixer (with one retry fed the apply error) and the
// Analyst as soon as a hypothesis is confirmed (agent methods only).
func (rc *runCtx) proposeEarly(ctx context.Context) {
	if rc.finding == nil || rc.detectOnly || rc.llmMode == "none" || (rc.method != "team" && rc.method != "single_agent") {
		return
	}
	p, err := rc.llmProvider()
	if err != nil {
		return
	}
	h := rc.finding.Effective
	if _, orig, ferr := rc.fixInputs(h); ferr == "" {
		prev := ""
		var ep earlyProposal
		for attempt := 1; attempt <= fixMaxAttempts; attempt++ {
			fp, tok, err := agents.ProposeFix(withRole(ctx, "fixer"), p, rc.postModel(), h, orig, prev)
			ep = earlyProposal{fp: fp, tok: tok, err: err, at: time.Now().Format(time.RFC3339)}
			if err != nil {
				prev = err.Error()
				continue
			}
			nf, aerr := agents.ApplyEdits(orig, fp.Edits)
			if aerr != nil {
				prev = "apply: " + aerr.Error()
				continue
			}
			// Language check now too, so a retry can use the model while
			// it is available; FIX re-checks before deploying.
			if cerr := rc.checkInWorktree(ctx, orig, nf); cerr != nil {
				prev = cerr.Error()
				ep.err = nil
				ep.checkErr = cerr.Error()
				continue
			}
			ep.checkErr = ""
			break
		}
		earlyFix[rc] = ep
		fmt.Printf("[TEST] fixer proposal recorded early (err=%v)\n", ep.err)
	}
	rc.analystEarly(ctx, p)
}
