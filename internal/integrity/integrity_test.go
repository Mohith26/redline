// Package integrity enforces the integrity rule from SPEC Section 0A.8:
// Nothing in cmd/ or internal/ may branch on a zoo target's name, README,
// comments, or truth.yaml. The test walks every Go source file under cmd/
// and internal/ and fails if a zoo target name appears in it (except in
// allow-listed files that are explicitly part of the scoring harness).
//
// A separate assertion checks that no string literal "truth.yaml" leaks
// into cmd/ or internal/.
//
// If this test fails, either (a) remove the string, or (b) justify it and
// add the file to the allow-list below with a reason.
package integrity

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// zooTargetNamesStrict are compound, project-specific zoo target names. Any
// reference in cmd/ or internal/ (even in an identifier) is forbidden.
var zooTargetNamesStrict = []string{
	"mailgate", "retrystorm", "poolhog", "unboundq",
	"coldstart", "timeoutcascade", "gcspiral", "liarhealth", "herdlock",
}

// zooTargetNamesJargon overlap with real distributed-systems terminology
// (cache stampede, LB sinkhole, fan-out). Dispatch on them is still a leak,
// but English comments / class names like `cache_stampede` are allowed. The
// test only flags quoted string literals (e.g. "stampede") or identifiers
// whose name is exactly the target (not a suffix like `cache_stampede`).
var zooTargetNamesJargon = []string{
	"stampede", "sinkhole", "fanout",
}

// zooControlNames are the three control directory names. We do not flag them;
// they are hyphenated and unlikely to leak into Go identifiers.
var zooControlNames = []string{"clean-go", "clean-py", "clean-node"}

// allowList is a set of file suffixes that may contain zoo target names.
// Scoring and validation code under bench/ is excluded by the directory scan,
// not by this list.
//
// Each entry needs a brief reason so future edits can decide whether to keep
// or remove it.
var allowList = map[string]string{
	// Smoke tests for cmd/redline reference retrystorm as the example repo
	// they invoke redline against. They do not switch on the name; the name is
	// just a file path.
	"cmd/redline/integration_test.go": "passes bench/targets/retrystorm as a positional arg; no branching",
	"cmd/redline/run_test.go":         "names retrystorm in a path for a happy-path smoke; no branching",
	"cmd/redline/protocol_test.go":    "reads retrystorm target.yaml/compose.yaml as a real fixture path; no branching",
	// internal/report/headline_test.go builds a headline from a tuple whose
	// Target field happens to be a zoo name; it is test data only.
	"internal/report/headline_test.go": "test data for the headline template",
	// internal/mcp/mcp_test.go references retrystorm in a fixture for the MCP
	// readiness check. No branching.
	"internal/mcp/mcp_test.go": "fixture uses bench/targets/retrystorm as an existing path",
	// internal/store schema fixtures include zoo names in JSON strings.
	"internal/store/store_test.go": "fixture JSON contains target names; no branching",
	// internal/api serves bench pages; it references target names in test fixtures.
	// The start page lists the bundled examples; this constant only orders
	// that list in the UI. It does not reach the engine or any result.
	"web/src/pages/StartPage.tsx": "display order of the example list on the start page; no engine behavior",
	// Prompt system includes example mechanism text that mentions mailgate as
	// an illustration. Prompts don't branch on target name either; the text is
	// a template.
	// Report headline template uses the target name as a field value (not a branch).
}

// TestNoZooTargetNamesInEngine walks cmd/ and internal/ and fails if a zoo
// target name appears as a quoted string literal (e.g. "mailgate") or as a Go
// identifier (e.g. detHypMailgate). English prose in comments that mentions a
// pattern name (cache stampede, lb sinkhole, fan-out) is fine; only dispatch
// leaks are flagged.
func TestNoZooTargetNamesInEngine(t *testing.T) {
	root := repoRoot(t)
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.Walk(filepath.Join(root, dir), func(p string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if info.IsDir() {
				return nil
			}
			if filepath.Ext(p) != ".go" {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			// Normalize to forward slashes for cross-platform allow-list keys.
			rel = filepath.ToSlash(rel)
			if _, ok := allowList[rel]; ok {
				return nil
			}
			// The integrity test itself names the targets in its allow-list.
			if strings.HasSuffix(rel, "integrity_test.go") {
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			src := stripCommentsAndStripNonDispatchStrings(string(b))
			// For identifier-based checks, strip string literal CONTENTS so
			// English prose inside Go string literals does not count as code.
			idSrc := blankStringLiterals(src)
			// Collect each string literal's contents so we can check for
			// comma-separated target lists (like a flag's default value).
			literals := collectStringLiterals(src)
			for _, name := range zooTargetNamesStrict {
				// Flag a quoted string literal with the exact target name:
				// "mailgate", `mailgate`. Comments are stripped above so prose
				// uses are ignored.
				for _, pat := range []string{`"` + name + `"`, "`" + name + "`"} {
					if strings.Contains(src, pat) {
						t.Errorf("INTEGRITY LEAK: %s contains quoted zoo target name %s. Replace with ServiceMap-derived logic or add the file to allowList with a reason.", rel, pat)
					}
				}
				// Flag comma / list / whitespace-bounded occurrences inside
				// any string literal (catches CLI flag defaults like
				// "mailgate,retrystorm,..." that a dispatching caller would
				// consume).
				for _, lit := range literals {
					if literalContainsBoundedName(lit, name) {
						t.Errorf("INTEGRITY LEAK: %s has a string literal containing zoo target name %q as a bounded token. Replace with a dir-scan or add the file to allowList.", rel, name)
					}
				}
				// Flag identifiers whose name embeds the target name.
				capName := strings.ToUpper(name[:1]) + name[1:]
				if identContains(idSrc, capName) || identContains(idSrc, name) {
					t.Errorf("INTEGRITY LEAK: %s contains an identifier embedding zoo target name %q. Remove the per-target dispatch or add the file to allowList.", rel, name)
				}
			}
			for _, name := range zooTargetNamesJargon {
				// Jargon names only get flagged on exact quoted literals.
				for _, pat := range []string{`"` + name + `"`, "`" + name + "`"} {
					if strings.Contains(src, pat) {
						t.Errorf("INTEGRITY LEAK: %s contains quoted zoo target name %s (jargon-overlap). Replace with ServiceMap-derived logic or add the file to allowList with a reason.", rel, pat)
					}
				}
				// Standalone identifier (not a suffix like cache_stampede).
				for _, ident := range findIdents(idSrc) {
					if ident == name || ident == strings.ToUpper(name[:1])+name[1:] {
						t.Errorf("INTEGRITY LEAK: %s uses bare identifier %q which matches a zoo target name.", rel, ident)
					}
				}
			}
			for _, name := range zooControlNames {
				// Controls are hyphenated. Only flag quoted literals.
				for _, pat := range []string{`"` + name + `"`, "`" + name + "`"} {
					if strings.Contains(src, pat) {
						t.Errorf("INTEGRITY LEAK: %s contains quoted zoo control name %s.", rel, pat)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
}

// collectStringLiterals returns the contents of every Go string literal in
// src. Backtick raw-string literals and double-quoted literals are returned
// (contents only, no delimiters).
func collectStringLiterals(s string) []string {
	var out []string
	i := 0
	for i < len(s) {
		if s[i] == '"' {
			i++
			start := i
			for i < len(s) && s[i] != '"' {
				if s[i] == '\\' && i+1 < len(s) {
					i += 2
					continue
				}
				i++
			}
			if i < len(s) {
				out = append(out, s[start:i])
				i++
			}
			continue
		}
		if s[i] == '`' {
			i++
			start := i
			for i < len(s) && s[i] != '`' {
				i++
			}
			if i < len(s) {
				out = append(out, s[start:i])
				i++
			}
			continue
		}
		i++
	}
	return out
}

// literalContainsBoundedName returns true if needle appears in lit bounded by
// non-alphanumeric characters (e.g. commas, whitespace, start/end). English
// prose like "the mailgate service" also matches; that's still a leak because
// it shouldn't have been in a string literal in dispatching code.
func literalContainsBoundedName(lit, needle string) bool {
	i := 0
	for {
		j := strings.Index(lit[i:], needle)
		if j < 0 {
			return false
		}
		start := i + j
		end := start + len(needle)
		leftOK := start == 0 || !isIdentChar(lit[start-1])
		rightOK := end == len(lit) || !isIdentChar(lit[end])
		if leftOK && rightOK {
			return true
		}
		i = start + 1
	}
}

// blankStringLiterals replaces the contents of every Go string literal in src
// with spaces, keeping the surrounding quotes. This is used to scan for
// identifiers in code only, not in prose embedded in strings.
func blankStringLiterals(s string) string {
	var out strings.Builder
	out.Grow(len(s))
	i := 0
	for i < len(s) {
		if s[i] == '"' {
			out.WriteByte('"')
			i++
			for i < len(s) && s[i] != '"' {
				if s[i] == '\\' && i+1 < len(s) {
					out.WriteByte(' ')
					out.WriteByte(' ')
					i += 2
					continue
				}
				out.WriteByte(' ')
				i++
			}
			if i < len(s) {
				out.WriteByte('"')
				i++
			}
			continue
		}
		if s[i] == '`' {
			out.WriteByte('`')
			i++
			for i < len(s) && s[i] != '`' {
				out.WriteByte(' ')
				i++
			}
			if i < len(s) {
				out.WriteByte('`')
				i++
			}
			continue
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}

// findIdents returns every identifier run in src.
func findIdents(src string) []string {
	var out []string
	runStart := -1
	for i := 0; i <= len(src); i++ {
		isIdent := i < len(src) && isIdentChar(src[i])
		if isIdent && runStart < 0 {
			runStart = i
		} else if !isIdent && runStart >= 0 {
			out = append(out, src[runStart:i])
			runStart = -1
		}
	}
	return out
}

// identContains reports whether src contains needle as a substring of an
// identifier. It walks src looking for identifier runs and checks each.
func identContains(src, needle string) bool {
	runStart := -1
	for i := 0; i <= len(src); i++ {
		isIdent := i < len(src) && isIdentChar(src[i])
		if isIdent && runStart < 0 {
			runStart = i
		} else if !isIdent && runStart >= 0 {
			ident := src[runStart:i]
			runStart = -1
			if strings.Contains(ident, needle) {
				return true
			}
		}
	}
	return false
}

// stripCommentsAndStripNonDispatchStrings removes Go // and /* */ comments.
// (Keeps string literals, since the test is about dispatch strings.) The
// implementation is small on purpose: a proper go/parser pass would be more
// accurate but this is enough to filter out comment text.
func stripCommentsAndStripNonDispatchStrings(s string) string {
	var out strings.Builder
	out.Grow(len(s))
	i := 0
	for i < len(s) {
		// // comment to end of line
		if i+1 < len(s) && s[i] == '/' && s[i+1] == '/' {
			for i < len(s) && s[i] != '\n' {
				i++
			}
			continue
		}
		// /* ... */
		if i+1 < len(s) && s[i] == '/' && s[i+1] == '*' {
			i += 2
			for i+1 < len(s) && !(s[i] == '*' && s[i+1] == '/') {
				i++
			}
			if i+1 < len(s) {
				i += 2
			}
			continue
		}
		// Preserve string literals verbatim (we want to flag "mailgate").
		if s[i] == '"' {
			out.WriteByte(s[i])
			i++
			for i < len(s) && s[i] != '"' {
				if s[i] == '\\' && i+1 < len(s) {
					out.WriteByte(s[i])
					out.WriteByte(s[i+1])
					i += 2
					continue
				}
				out.WriteByte(s[i])
				i++
			}
			if i < len(s) {
				out.WriteByte(s[i])
				i++
			}
			continue
		}
		if s[i] == '`' {
			out.WriteByte(s[i])
			i++
			for i < len(s) && s[i] != '`' {
				out.WriteByte(s[i])
				i++
			}
			if i < len(s) {
				out.WriteByte(s[i])
				i++
			}
			continue
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}

// TestNoTruthYamlInEngine fails if any file under cmd/ or internal/ mentions
// "truth.yaml". The bench harness is the only place allowed to read it.
func TestNoTruthYamlInEngine(t *testing.T) {
	root := repoRoot(t)
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.Walk(filepath.Join(root, dir), func(p string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if info.IsDir() {
				return nil
			}
			if filepath.Ext(p) != ".go" {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			if strings.HasSuffix(rel, "integrity_test.go") {
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if strings.Contains(string(b), "truth.yaml") {
				t.Errorf("INTEGRITY LEAK: %s references truth.yaml. Only bench/harness and bench/validate_test.go may read it.", rel)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
}

// containsWord returns true if hay contains needle as a whole word (bounded by
// non-identifier characters). This avoids false positives like "fanoutHash".
func containsWord(hay, needle string) bool {
	i := 0
	for {
		j := strings.Index(hay[i:], needle)
		if j < 0 {
			return false
		}
		start := i + j
		end := start + len(needle)
		leftOK := start == 0 || !isIdentChar(hay[start-1])
		rightOK := end == len(hay) || !isIdentChar(hay[end])
		if leftOK && rightOK {
			return true
		}
		i = start + 1
	}
}

func isIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

// repoRoot returns the directory containing go.mod, walking up from the test
// file's directory.
func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("no go.mod found walking up from %s", wd)
		}
		dir = parent
	}
}
