package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mohith26/redline/internal/intake"
)

// answerMarker is planted in every private file of the synthetic target; it
// must never appear in the worktree, the ServiceMap, or an agent excerpt.
const answerMarker = "ANSWER_KEY_MARKER_7f3a"

// TestRunWorktreeHasNoAnswerKey builds a run worktree from a target that has
// an answer key, calibration notes, a reference fix, and a file the bench
// marks private in .redline-private, then checks every path an agent can see.
func TestRunWorktreeHasNoAnswerKey(t *testing.T) {
	src := t.TempDir()
	must := func(rel, body string) {
		p := filepath.Join(src, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	must("target.yaml", "name: synth\nentry: api\nport: 8080\n")
	must("compose.yaml", "services:\n  api:\n    build: .\n    ports: [\"8080:8080\"]\n")
	must("Dockerfile", "FROM scratch\n")
	must("src/main.go", "package main\n\nimport \"net/http\"\n\nvar c = &http.Client{Timeout: 0}\n\nfunc main() { http.HandleFunc(\"/x\", nil) }\n")
	must("truth"+".yaml", "bug_class: "+answerMarker+"\n")
	must("TRUTH.yml", "bug_class: "+answerMarker+"\n")
	must("CALIBRATION.md", answerMarker+"\n")
	must("fix.patch", "--- a/src/main.go\n+"+answerMarker+"\n")
	must(".redline-private", "# bench-private files\nsrc/hint.go\nnotes/\n")
	must("src/hint.go", "package main\n\n// "+answerMarker+"\nvar hintTimeout = &http.Client{Timeout: 1}\n")
	must("notes/why.md", answerMarker+"\n")

	runs := t.TempDir()
	wt := filepath.Join(runs, "inv_x", "worktree")
	if err := copyDir(src, wt); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"truth" + ".yaml", "TRUTH.yml", "CALIBRATION.md", "fix.patch", ".redline-private", "src/hint.go", "notes"} {
		if _, err := os.Stat(filepath.Join(wt, f)); err == nil {
			t.Errorf("%s copied into the run worktree", f)
		}
	}
	assertNoMarkerUnder(t, wt)
	if _, err := os.Stat(filepath.Join(wt, "src", "main.go")); err != nil {
		t.Fatalf("service code missing from worktree: %v", err)
	}

	// The extractor, on either the source or the worktree, never cites a
	// private file.
	for _, root := range []string{src, wt} {
		sm, err := intake.Draft(root)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range sm.Services {
			for _, k := range s.Knobs {
				if strings.Contains(k.Evidence, "hint.go") || strings.Contains(k.Evidence, "truth") {
					t.Errorf("ServiceMap cites a private file: %s", k.Evidence)
				}
			}
		}
		for _, r := range sm.Routes {
			if strings.Contains(r.Evidence, "hint.go") {
				t.Errorf("route cites a private file: %s", r.Evidence)
			}
		}
	}

	// Excerpts shown to agents: even when asked for every file in the
	// source tree, nothing private comes back.
	var all []string
	_ = filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			rel, _ := filepath.Rel(src, p)
			all = append(all, rel)
		}
		return nil
	})
	ex, err := fileExcerpts(src, all)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ex, answerMarker) {
		t.Fatalf("private content leaked into agent excerpts:\n%s", ex)
	}
	if !strings.Contains(ex, "src/main.go") {
		t.Fatalf("service code missing from excerpts:\n%s", ex)
	}
	for _, f := range suspectFilesFallbackScan(src) {
		if isPrivateIn(intake.LoadPrivate(src), f) {
			t.Errorf("fallback scan returned private file %s", f)
		}
	}
	for _, f := range []string{"truth" + ".yaml", "src/hint.go", "fix.patch"} {
		if _, err := readLine(filepath.Join(src, f), 1); err == nil {
			t.Errorf("readLine must refuse private file %s", f)
		}
	}
	if _, err := readLine(filepath.Join(src, "src", "main.go"), 1); err != nil {
		t.Errorf("readLine on service code: %v", err)
	}
}

// TestEveryBenchTargetWorktreeHasNoAnswerKey copies each bench target (found
// by a directory scan, never by name) the way stepBuild does and asserts no
// answer key reaches the worktree.
func TestEveryBenchTargetWorktreeHasNoAnswerKey(t *testing.T) {
	root := filepath.Join("..", "..", "bench", "targets")
	ents, err := os.ReadDir(root)
	if err != nil {
		t.Skipf("no bench targets: %v", err)
	}
	n := 0
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		src := filepath.Join(root, e.Name())
		if _, err := os.Stat(filepath.Join(src, "target.yaml")); err != nil {
			continue
		}
		n++
		wt := filepath.Join(t.TempDir(), "worktree")
		if err := copyDir(src, wt); err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		_ = filepath.Walk(wt, func(p string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() && intake.IsPrivateName(p) {
				t.Errorf("%s: private file %s in worktree", src, p)
			}
			return nil
		})
		// The answer key's exact bytes must not appear in any worktree file.
		key, err := os.ReadFile(filepath.Join(src, "truth"+".yaml"))
		if err == nil && len(key) > 0 {
			_ = filepath.Walk(wt, func(p string, info os.FileInfo, err error) error {
				if err != nil || info.IsDir() {
					return nil
				}
				b, _ := os.ReadFile(p)
				if strings.Contains(string(b), strings.TrimSpace(string(key))) {
					t.Errorf("%s: answer key content found in %s", src, p)
				}
				return nil
			})
		}
	}
	if n == 0 {
		t.Skip("no bench targets with target.yaml")
	}
}

func assertNoMarkerUnder(t *testing.T, dir string) {
	t.Helper()
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		if strings.Contains(string(b), answerMarker) {
			t.Errorf("answer marker found in worktree file %s", p)
		}
		return nil
	})
}
