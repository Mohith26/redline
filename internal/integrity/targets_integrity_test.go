package integrity

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestNoTargetNamesAnywhereInProduct is the dynamic version of the 0A.8
// check: the forbidden names are every directory under bench/targets (so a
// new target is covered without editing this file), and the scan covers the
// Go engine (cmd/, internal/) and the web app (web/src). Test files and
// testdata are fixtures and are skipped; comments are stripped.
//
// Exact-name string literals are forbidden everywhere. Names that are not
// ordinary words are additionally forbidden as bounded tokens inside any
// string literal (paths like "bench/targets/<name>") and inside identifiers.
func TestNoTargetNamesAnywhereInProduct(t *testing.T) {
	root := repoRoot(t)
	ents, err := os.ReadDir(filepath.Join(root, "bench", "targets"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	if len(names) < 12 {
		t.Fatalf("expected at least 12 target dirs, found %d", len(names))
	}
	// Names that are also plain English or systems jargon: only exact quoted
	// literals count (a class called cache_stampede is fine).
	jargon := map[string]bool{"stampede": true, "sinkhole": true, "fanout": true, "echo": true}
	exts := map[string]bool{".go": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true}
	for _, dir := range []string{"cmd", "internal", filepath.Join("web", "src")} {
		base := filepath.Join(root, dir)
		if _, err := os.Stat(base); err != nil {
			continue
		}
		_ = filepath.Walk(base, func(p string, info os.FileInfo, err error) error {
			if err != nil {
				return nil
			}
			if info.IsDir() {
				n := info.Name()
				if n == "node_modules" || n == "dist" || n == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !exts[filepath.Ext(p)] || isTestFile(p) {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			if _, ok := allowList[rel]; ok {
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return nil
			}
			src := stripAllComments(string(b))
			lits := collectAnyLiterals(src)
			idSrc := blankStringLiterals(src)
			for _, name := range names {
				if jargon[name] {
					// Ordinary words may appear as data (a word list); only
					// dispatch on them is a leak.
					re := regexp.MustCompile(`(==|!=|case)\s*["'\x60]` + regexp.QuoteMeta(name) + `["'\x60]|["'\x60]` + regexp.QuoteMeta(name) + `["'\x60]\s*(==|!=|:)`)
					if re.MatchString(src) {
						t.Errorf("INTEGRITY LEAK: %s dispatches on target name %q", rel, name)
					}
				}
				for _, lit := range lits {
					if lit == name && !jargon[name] {
						t.Errorf("INTEGRITY LEAK: %s has the string literal %q (a bench target name)", rel, name)
					}
					if !jargon[name] && literalContainsBoundedName(lit, name) && lit != name {
						t.Errorf("INTEGRITY LEAK: %s has a string literal containing target name %q: %q", rel, name, lit)
					}
				}
				if !jargon[name] && !strings.Contains(name, "-") {
					capName := strings.ToUpper(name[:1]) + name[1:]
					if identContains(idSrc, name) || identContains(idSrc, capName) {
						t.Errorf("INTEGRITY LEAK: %s has an identifier embedding target name %q", rel, name)
					}
				}
			}
			if strings.Contains(src, "truth.yaml") {
				t.Errorf("INTEGRITY LEAK: %s references truth.yaml", rel)
			}
			return nil
		})
	}
}

func isTestFile(p string) bool {
	b := filepath.Base(p)
	return strings.HasSuffix(b, "_test.go") || strings.Contains(b, ".test.") || strings.Contains(b, ".spec.") || b == "test-setup.ts"
}

var blockComment = regexp.MustCompile(`(?s)/\*.*?\*/`)

// stripAllComments removes // line comments (outside string literals) and
// /* */ block comments.
func stripAllComments(s string) string {
	s = blockComment.ReplaceAllString(s, "")
	var out strings.Builder
	inStr := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr != 0 {
			out.WriteByte(c)
			if c == '\\' && inStr != '`' && i+1 < len(s) {
				out.WriteByte(s[i+1])
				i++
				continue
			}
			if c == inStr {
				inStr = 0
			}
			continue
		}
		if c == '"' || c == '`' || c == '\'' {
			inStr = c
			out.WriteByte(c)
			continue
		}
		if c == '/' && i+1 < len(s) && s[i+1] == '/' {
			for i < len(s) && s[i] != '\n' {
				i++
			}
			out.WriteByte('\n')
			continue
		}
		out.WriteByte(c)
	}
	return out.String()
}

// collectAnyLiterals returns the contents of "", '', and `` literals.
func collectAnyLiterals(s string) []string {
	var out []string
	for i := 0; i < len(s); i++ {
		q := s[i]
		if q != '"' && q != '\'' && q != '`' {
			continue
		}
		j := i + 1
		for j < len(s) && s[j] != q {
			if s[j] == '\\' && q != '`' {
				j++
			}
			if s[j] == '\n' && q != '`' {
				break
			}
			j++
		}
		if j < len(s) && s[j] == q {
			out = append(out, s[i+1:j])
			i = j
		}
	}
	return out
}
