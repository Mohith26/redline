package api

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// A resumed investigation (--redo-from FIX) keeps the verify trials of
// earlier rounds on disk. The finding view must separate the trials the
// recorded verify.json counts from the earlier ones, and the fix overlay
// must use a counted repeat of the confirming trigger, not an earlier
// round's run or a re-trace probe.
func TestFindingViewSeparatesEarlierVerifyRounds(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "inv_20261130223029_52897")
	if err := copyTree(trialFixture, dir); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(filepath.Join(dir, "trials", "006-trigger.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct {
		n    int
		kind string
	}{{8, "verify_trigger"}, {9, "verify_trigger"}, {10, "verify_retrace"}} {
		var doc map[string]any
		if err := json.Unmarshal(src, &doc); err != nil {
			t.Fatal(err)
		}
		doc["n"], doc["kind"] = v.n, v.kind
		b, _ := json.Marshal(doc)
		name := filepath.Join(dir, "trials", fmt.Sprintf("%03d-%s.json", v.n, v.kind))
		if err := os.WriteFile(name, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("finding-find_x.json", `{"id":"find_x","headline":"x collapses at 1.9x","confirmed":true,"status":"CONFIRMED"}`)
	write("verify.json", `{"accepted":true,"reason":"0 of 3 bad","fix_status":"applied","repeats":3,"trials":[9,10]}`)
	write("fix.patch", "--- a/f.go\n+++ b/f.go\n@@ -1 +1 @@\n-a\n+b\n")

	inv, err := loadInvestigation(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range inv.Runs {
		if r.Trial != nil && r.Trial.N >= 8 && r.Phase != "VERIFY" {
			t.Fatalf("run %s phase %q, want VERIFY from its trial kind", r.ID, r.Phase)
		}
	}
	fv, err := buildFindingView(inv)
	if err != nil {
		t.Fatal(err)
	}
	if len(fv.EarlierVerifyRuns) != 1 || fv.EarlierVerifyRuns[0] != "008-verify_trigger" {
		t.Fatalf("earlier verify runs %v", fv.EarlierVerifyRuns)
	}
	if len(fv.VerifyRuns) != 2 {
		t.Fatalf("verify runs %v", fv.VerifyRuns)
	}
	if fv.FixRun != "009-verify_trigger" {
		t.Fatalf("fix overlay run %q, want the counted verify_trigger repeat", fv.FixRun)
	}
}

const origJS = "function acquire() {\n  if (busy < SLOTS) {\n    return Promise.resolve();\n  }\n  return new Promise((resolve) => waiting.push(resolve));\n}\n"
const fixedJS = "function acquire() {\n  if (busy < SLOTS) {\n    return Promise.resolve();\n  }\n  return waiting.shift();\n}\n"
const plainPatch = "\n--- a/src/s.js\n+++ b/src/s.js\n@@ -3,3 +3,3 @@\n     return Promise.resolve();\n   }\n-  return new Promise((resolve) => waiting.push(resolve));\n+  return waiting.shift();\n"

// Cited code is shown as it was before the fix: from fix.orig when the
// engine kept it, otherwise by reversing a plain unified fix.patch.
func TestExcerptShowsPreFixCode(t *testing.T) {
	dir := t.TempDir()
	mk := func(rel, body string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mk("worktree/src/s.js", fixedJS)
	mk("fix.patch", plainPatch)
	ex := readExcerpt(dir, "src/s.js", 5, 2, "waiting.push(resolve)")
	if ex == nil || !ex.QuoteMatches || ex.Source != "pre-fix (fix.patch reversed)" {
		t.Fatalf("reversed plain patch: %+v", ex)
	}
	mk("fix.orig/src/s.js", origJS)
	ex = readExcerpt(dir, "src/s.js", 1, 4, "function acquire() {")
	if ex == nil || ex.Source != "pre-fix original (fix.orig)" || ex.Lines[4] != "  return new Promise((resolve) => waiting.push(resolve));" {
		t.Fatalf("fix.orig excerpt: %+v", ex)
	}
}
