package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mohith26/redline/internal/judge"
	"github.com/Mohith26/redline/internal/llm"
	"github.com/Mohith26/redline/internal/types"
)

func stubFixCheck(t *testing.T, present func(string) bool, run func(args []string) (string, error)) {
	t.Helper()
	oe, op := fixCheckExec, fixImagePresent
	t.Cleanup(func() { fixCheckExec, fixImagePresent = oe, op })
	fixImagePresent = func(_ context.Context, img string) bool { return present(img) }
	fixCheckExec = func(_ context.Context, _ string, args []string) (string, error) { return run(args) }
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, c := range files {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCheckLang(t *testing.T) {
	for f, want := range map[string]string{"a/b.js": "js", "x.MJS": "js", "s.py": "py", "m.go": "go", "c.yaml": "", "Dockerfile": ""} {
		if got := checkLang(f); got != want {
			t.Errorf("checkLang(%q)=%q want %q", f, got, want)
		}
	}
}

func TestPickImageFromDockerfile(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"Dockerfile":         "# syntax=docker/dockerfile:1\nFROM --platform=linux/arm64 node:20-slim AS build\nFROM alpine:3.22\n",
		"src/back/server.js": "1",
		"svc/Dockerfile":     "FROM golang:1.26-alpine AS build\nFROM alpine:3.22\n",
		"svc/go.mod":         "module x\n",
		"svc/cmd/main.go":    "package main",
		"py/app.py":          "x=1",
		"py/sub/Dockerfile":  "FROM python:3.11\n",
	})
	present := map[string]bool{"node:20-slim": true, "golang:1.26-alpine": true, "python:3.12-slim": true}
	stubFixCheck(t, func(i string) bool { return present[i] }, nil)
	ctx := context.Background()
	if got := pickImage(ctx, root, filepath.Join(root, "src/back"), "js"); got != "node:20-slim" {
		t.Fatalf("js image %q", got)
	}
	if got := pickImage(ctx, root, filepath.Join(root, "svc"), "go"); got != "golang:1.26-alpine" {
		t.Fatalf("go image %q", got)
	}
	// No python FROM in the root Dockerfile: fall back to the default image.
	if got := pickImage(ctx, root, filepath.Join(root, "py"), "py"); got != "python:3.12-slim" {
		t.Fatalf("py image %q", got)
	}
	present = map[string]bool{}
	if got := pickImage(ctx, root, filepath.Join(root, "src/back"), "js"); got != "" {
		t.Fatalf("expected no image when none is present, got %q", got)
	}
}

func TestPlanFixChecksOneVetPerModule(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"Dockerfile":    "FROM golang:1.22-alpine AS build\nFROM node:22-alpine\n",
		"a/go.mod":      "module a\n",
		"a/main.go":     "package main",
		"a/util/u.go":   "package util",
		"web/server.js": "x",
		"README.md":     "x",
	})
	stubFixCheck(t, func(string) bool { return true }, nil)
	cs := planFixChecks(context.Background(), root, []string{"a/util/u.go", "README.md", "a/main.go", "web/server.js"})
	if len(cs) != 2 {
		t.Fatalf("want 2 checks (one go module, one js file), got %+v", cs)
	}
	if cs[0].Lang != "go" || cs[0].File != "a" || cs[0].Image != "golang:1.22-alpine" || !strings.Contains(strings.Join(cs[0].Args, " "), "go vet ./...") {
		t.Fatalf("go check wrong: %+v", cs[0])
	}
	if cs[1].Lang != "js" || cs[1].Image != "node:22-alpine" || cs[1].Args[len(cs[1].Args)-1] != "web/server.js" {
		t.Fatalf("js check wrong: %+v", cs[1])
	}
	if !strings.Contains(strings.Join(cs[1].Args, " "), "--network none") {
		t.Fatalf("js check must run without network: %v", cs[1].Args)
	}
}

func TestRunFixChecksReportsExactError(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"Dockerfile": "FROM node:22-alpine\n", "src/s.js": "x"})
	stubFixCheck(t, func(string) bool { return true }, func(args []string) (string, error) {
		return "/w/src/s.js:16\n} {\n  ^\nSyntaxError: Unexpected token '{'\n", errors.New("exit status 1")
	})
	log, err := runFixChecks(context.Background(), root, []string{"src/s.js"})
	if err == nil {
		t.Fatal("expected a failure")
	}
	if !strings.Contains(err.Error(), "SyntaxError: Unexpected token") || !strings.Contains(err.Error(), "src/s.js:16") || strings.Contains(err.Error(), "/w/") {
		t.Fatalf("error not passed through cleanly: %q", err)
	}
	if !strings.Contains(log, "FAILED") {
		t.Fatalf("log %q", log)
	}
}

func TestRunFixChecksSkipsWithoutImage(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"src/s.js": "x"})
	stubFixCheck(t, func(string) bool { return false }, func([]string) (string, error) {
		t.Fatal("no check may run without an image")
		return "", nil
	})
	log, err := runFixChecks(context.Background(), root, []string{"src/s.js"})
	if err != nil || !strings.Contains(log, "skipped") {
		t.Fatalf("log=%q err=%v", log, err)
	}
}

// scriptedFixer returns canned Fixer JSON replies and records the prompts.
type scriptedFixer struct {
	replies []string
	prompts []string
}

func (s *scriptedFixer) Name() string { return "scripted" }
func (s *scriptedFixer) Generate(_ context.Context, req llm.Request) (llm.Response, error) {
	s.prompts = append(s.prompts, req.User)
	r := s.replies[0]
	if len(s.replies) > 1 {
		s.replies = s.replies[1:]
	}
	return llm.Response{Text: r, Tokens: llm.Tokens{Total: 10}}, nil
}

func fixReply(t *testing.T, find, repl string) string {
	b, _ := json.Marshal(map[string]any{"rationale": "r", "edits": []map[string]string{{"file": "src/s.js", "find": find, "replace": repl}}})
	return string(b)
}

// A patch that fails the language check is never built or deployed; the
// exact check error is fed back to the Fixer on each of the two retries, and
// the worktree is left on the original code.
func TestFixFeedsCheckErrorBackAndRetries(t *testing.T) {
	runs := t.TempDir()
	wt := filepath.Join(runs, "worktree")
	orig := "function acquire() {\n  return 1;\n}\n"
	writeTree(t, wt, map[string]string{"Dockerfile": "FROM node:22-alpine\n", "src/s.js": orig})
	checks := 0
	stubFixCheck(t, func(string) bool { return true }, func(args []string) (string, error) {
		checks++
		return "SyntaxError: Illegal return statement", errors.New("exit status 1")
	})
	prov := &scriptedFixer{replies: []string{
		fixReply(t, "function acquire()", "function acquire() {\n  return 2;\n}"),
		fixReply(t, "  return 1;", "  return 3;\n}\n{ return 4;"),
		fixReply(t, "  return 1;", "  return 5; }} {"),
	}}
	rc := &runCtx{llmMode: "ollama", runsDir: runs, worktree: wt, model: "m", provider: prov,
		composeFile: filepath.Join(runs, "missing-compose.yaml"), projectName: "rl-unit-fixcheck",
		finding: &hypOutcome{Effective: types.Hypothesis{Class: "c", Mechanism: "m", Evidence: []types.EvidenceRef{{File: "src/s.js", Line: 1}}}}}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Log("docker absent: the final restore rebuild will just fail, which is fine here")
	}
	rec := rc.fix(context.Background())
	if rec.Status != "failed" || len(rec.Attempts) != 3 || checks != 3 {
		t.Fatalf("status=%s attempts=%d checks=%d", rec.Status, len(rec.Attempts), checks)
	}
	for i, a := range rec.Attempts {
		if !strings.Contains(a.Error, "SyntaxError: Illegal return statement") || !strings.Contains(a.Check, "FAILED") {
			t.Fatalf("attempt %d: %+v", i+1, a)
		}
	}
	if len(prov.prompts) != 3 || !strings.Contains(prov.prompts[1], "Illegal return statement") || !strings.Contains(prov.prompts[2], "Illegal return statement") {
		t.Fatalf("check error was not fed back: %d prompts", len(prov.prompts))
	}
	if b, _ := os.ReadFile(filepath.Join(wt, "src/s.js")); string(b) != orig {
		t.Fatalf("worktree not restored: %q", b)
	}
	if !strings.Contains(rec.Reason, "3 attempts") || !strings.Contains(rec.Reason, "check failed") {
		t.Fatalf("reason %q", rec.Reason)
	}
	if _, err := os.Stat(filepath.Join(runs, "fix.attempt-1.patch")); err != nil {
		t.Fatalf("per-attempt patch missing: %v", err)
	}
}

// Real node --check in a container when Docker and the image are present.
// Note: the duplicated-body patch the 3b Fixer produced on timeoutcascade
// (`function acquire() {...} { ... return ... }`) is valid CommonJS (top-level
// return is allowed in a module wrapper), so node --check passes it; it makes
// the module return before listen(), which the startup probe catches and
// feeds back with the container state and log tail. This test pins both
// facts: a real syntax error is caught, that patch is not.
func TestNodeCheckCatchesSyntaxError(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not available")
	}
	if !fixImagePresent(context.Background(), "node:22-alpine") {
		t.Skip("node:22-alpine not present locally")
	}
	root := t.TempDir()
	good := "let busy = 0; const SLOTS = 4; const waiting = [];\nfunction acquire() {\n  if (busy < SLOTS) {\n    busy += 1;\n    return Promise.resolve();\n  }\n  return new Promise((resolve) => waiting.push(resolve));\n}\n"
	bad := strings.Replace(good, "  return new Promise((resolve) => waiting.push(resolve));\n}\n",
		"  return new Promise((resolve) => waiting.push(resolve));\n} {\n  if (busy < SLOTS) {\n    busy += 1;\n    return Promise.resolve();\n  }\n  return new Promise((resolve) => waiting.push(resolve));\n}\n", 1)
	broken := good + "}\n"
	writeTree(t, root, map[string]string{"Dockerfile": "FROM node:22-alpine\n", "src/good.js": good, "src/dup.js": bad, "src/broken.js": broken})
	for _, f := range []string{"src/good.js", "src/dup.js"} {
		if log, err := runFixChecks(context.Background(), root, []string{f}); err != nil {
			t.Fatalf("%s rejected: %v (%s)", f, err, log)
		}
	}
	_, err := runFixChecks(context.Background(), root, []string{"src/broken.js"})
	if err == nil || !strings.Contains(err.Error(), "SyntaxError") {
		t.Fatalf("broken patch not caught: %v", err)
	}
}

// A redo of FIX starts from the unfixed code even if an earlier FIX left a
// patched file in the worktree.
func TestFixOriginalsRestoredOnRedo(t *testing.T) {
	runs := t.TempDir()
	wt := filepath.Join(runs, "worktree")
	writeTree(t, wt, map[string]string{"src/s.js": "patched"})
	rc := &runCtx{runsDir: runs, worktree: wt}
	rc.saveFixOriginals(map[string]string{"src/s.js": "original"})
	rc.saveFixOriginals(map[string]string{"src/s.js": "patched"}) // first write wins
	if n := rc.restoreFixOriginals(); n != 1 {
		t.Fatalf("restored %d", n)
	}
	if b, _ := os.ReadFile(filepath.Join(wt, "src/s.js")); string(b) != "original" {
		t.Fatalf("got %q", b)
	}
	if n := rc.restoreFixOriginals(); n != 0 {
		t.Fatalf("second restore changed %d files", n)
	}
}

func TestErrorContextShowsPatchedLines(t *testing.T) {
	files := map[string]string{"src/gateway/main.go": "l1\nl2\nl3\nvar x\n\tsessions = 1\n)\nl7\n"}
	got := errorContext("vet: ./main.go:5:2: expected declaration, found sessions", files)
	if !strings.Contains(got, "   5| \tsessions = 1") || !strings.Contains(got, "around line 5") {
		t.Fatalf("got %q", got)
	}
	if errorContext("no position here", files) != "" {
		t.Fatal("context without a position")
	}
}

func TestWhitespaceOnlyPatch(t *testing.T) {
	o := map[string]string{"a.go": "func f() {\n\tx()\n}\n"}
	if !whitespaceOnly(o, map[string]string{"a.go": "func f() {\n    x()\n}\n"}) {
		t.Fatal("re-indent not detected")
	}
	if whitespaceOnly(o, map[string]string{"a.go": "func f() {\n\ty()\n}\n"}) {
		t.Fatal("real change flagged")
	}
}

func TestVerifyBadIsStricterThanPrediction(t *testing.T) {
	if !verifyBad(judge.CrashLoop, "METASTABLE") {
		t.Fatal("a crash loop after a fix of a metastable bug must count as bad")
	}
	if !verifyBad(judge.CollapseRecovered, "METASTABLE") {
		t.Fatal("a collapse after a fix must count as bad")
	}
	if verifyBad(judge.Stable, "METASTABLE") || verifyBad(judge.DegradedRecovered, "COLLAPSE_RECOVERED") {
		t.Fatal("stable or degraded-recovered after a fix is not bad")
	}
}
