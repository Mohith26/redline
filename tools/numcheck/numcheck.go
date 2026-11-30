// Command numcheck verifies that every number in README.md, docs/*.md, web
// copy JSON, and docs/DEMO.md is backed by a value in results/*.json or an
// inline declaration (spec Section 16.1).
//
//   numcheck [-root .] [-results results] [-tol 0.01] <paths...>
//
// Exit 0: all numbers match. Exit 1: unmatched. Exit 2: usage/IO error.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

func main() {
	root := flag.String("root", ".", "repo root")
	results := flag.String("results", "results", "results dir (JSON)")
	tol := flag.Float64("tol", 0.01, "relative tolerance for displayed precision")
	flag.Parse()
	targets := flag.Args()
	if len(targets) == 0 {
		targets = defaultTargets(*root)
	}
	values, err := loadResults(filepath.Join(*root, *results))
	if err != nil {
		fmt.Fprintln(os.Stderr, "numcheck: results:", err)
		os.Exit(2)
	}
	var unmatched []finding
	for _, t := range targets {
		path := t
		if !filepath.IsAbs(path) {
			path = filepath.Join(*root, t)
		}
		ums, err := scan(path, values, *tol)
		if err != nil {
			fmt.Fprintln(os.Stderr, "numcheck: scan:", err)
			os.Exit(2)
		}
		unmatched = append(unmatched, ums...)
	}
	if len(unmatched) == 0 {
		fmt.Println("numcheck: OK")
		return
	}
	for _, u := range unmatched {
		fmt.Printf("%s:%d: %q is not in results/*.json or <!-- inputs --> declaration\n", u.File, u.Line, u.Number)
	}
	os.Exit(1)
}

type finding struct {
	File   string
	Line   int
	Number string
}

func defaultTargets(root string) []string {
	out := []string{"README.md"}
	_ = filepath.WalkDir(filepath.Join(root, "docs"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(p, ".md") {
			rel, _ := filepath.Rel(root, p)
			out = append(out, rel)
		}
		return nil
	})
	_ = filepath.WalkDir(filepath.Join(root, "web/src"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(p, ".json") {
			rel, _ := filepath.Rel(root, p)
			out = append(out, rel)
		}
		return nil
	})
	return out
}

func loadResults(dir string) ([]float64, error) {
	var out []float64
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(p, ".json") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		var v any
		if err := json.Unmarshal(b, &v); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		collect(v, &out)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return out, nil
}

func collect(v any, out *[]float64) {
	switch x := v.(type) {
	case float64:
		*out = append(*out, x)
	case map[string]any:
		for _, vv := range x {
			collect(vv, out)
		}
	case []any:
		for _, vv := range x {
			collect(vv, out)
		}
	}
}

var (
	numberRE = regexp.MustCompile(`\b-?\d+(?:\.\d+)?%?(?:x|ms|s|us|ns|MB|KB|GB|GiB|RPS|rps)?\b`)
	// inputs declaration: <!-- inputs: name=value[, name=value...] -->
	inputRE = regexp.MustCompile(`<!--\s*inputs:\s*(.*?)\s*-->`)
	// Skip URL numbers and version strings like v1.2, ISO dates, nav ordinals.
	skipLine = regexp.MustCompile(`https?://|golang\.org|github\.com|www\.|^\s*\d+\.\s`)
	dateRE   = regexp.MustCompile(`\d{4}-\d{2}-\d{2}|\d{2}:\d{2}|Nov\s+\d+|Dec\s+\d+`)
	// Ignore section numbers in headings like "## 3." or "### 3.1".
	headingNum = regexp.MustCompile(`^\s*#{1,6}\s+\d+(\.\d+)*(\s|$)`)
)

func scan(path string, values []float64, tol float64) ([]finding, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	// Collect inline inputs declarations across the whole file.
	inlined := collectInlined(string(b))
	var out []finding
	lines := strings.Split(string(b), "\n")
	for i, line := range lines {
		if skipLine.MatchString(line) || dateRE.MatchString(line) || headingNum.MatchString(line) {
			continue
		}
		// Inputs declaration lines count as data, not prose.
		if strings.Contains(line, "<!-- inputs:") || strings.Contains(line, "<!--inputs:") {
			continue
		}
		for _, m := range numberRE.FindAllString(line, -1) {
			raw := m
			// Normalise: drop trailing % x unit, parse fraction.
			normalized, ok := normalise(raw)
			if !ok {
				continue
			}
			if existsIn(inlined, normalized, tol) {
				continue
			}
			if existsIn(values, normalized, tol) {
				continue
			}
			// Permit 0 and 1 (binary flags, counts).
			if normalized == 0 || normalized == 1 {
				continue
			}
			out = append(out, finding{File: path, Line: i + 1, Number: raw})
		}
	}
	return out, nil
}

func collectInlined(s string) []float64 {
	var out []float64
	for _, m := range inputRE.FindAllStringSubmatch(s, -1) {
		parts := strings.Split(m[1], ",")
		for _, p := range parts {
			kv := strings.SplitN(strings.TrimSpace(p), "=", 2)
			if len(kv) != 2 {
				continue
			}
			v, ok := normalise(strings.TrimSpace(kv[1]))
			if ok {
				out = append(out, v)
			}
		}
	}
	return out
}

func normalise(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, "x")
	s = strings.TrimSuffix(s, "ms")
	s = strings.TrimSuffix(s, "us")
	s = strings.TrimSuffix(s, "ns")
	s = strings.TrimSuffix(s, "GiB")
	s = strings.TrimSuffix(s, "GB")
	s = strings.TrimSuffix(s, "MB")
	s = strings.TrimSuffix(s, "KB")
	s = strings.TrimSuffix(s, "RPS")
	s = strings.TrimSuffix(s, "rps")
	s = strings.TrimSuffix(s, "s")
	pct := false
	if strings.HasSuffix(s, "%") {
		pct = true
		s = strings.TrimSuffix(s, "%")
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0, false
	}
	if pct {
		f /= 100
	}
	return f, true
}

func existsIn(xs []float64, v, tol float64) bool {
	if v == 0 {
		for _, x := range xs {
			if x == 0 {
				return true
			}
		}
		return false
	}
	for _, x := range xs {
		if math.Abs(x-v)/math.Abs(v) <= tol {
			return true
		}
	}
	return false
}
