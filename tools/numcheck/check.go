package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Problem is one number that no source backs.
type Problem struct {
	File   string
	Line   int // 0 for JSON copy (Where says which key)
	Where  string
	Number string
	Reason string
}

func (p Problem) String() string {
	loc := fmt.Sprintf("%s:%d", p.File, p.Line)
	if p.Line == 0 {
		loc = p.File + " " + p.Where
	}
	return fmt.Sprintf("%s: %q %s", loc, p.Number, p.Reason)
}

// Checker holds every numeric value in results/*.json plus a cache of parsed
// result documents for src references.
type Checker struct {
	root    string
	values  []float64
	docs    map[string]any
	docErrs map[string]error
}

// NewChecker loads every numeric value from the top-level *.json files in
// resultsDir. Subdirectories (results/superseded) are not sources.
func NewChecker(root, resultsDir string) (*Checker, error) {
	c := &Checker{root: root, docs: map[string]any{}, docErrs: map[string]error{}}
	ents, err := os.ReadDir(resultsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return c, nil
		}
		return nil, err
	}
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		p := filepath.Join(resultsDir, e.Name())
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		var v any
		if err := json.Unmarshal(b, &v); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		collectNumbers(v, &c.values)
	}
	return c, nil
}

// DefaultTargets lists README.md, docs/*.md, and JSON copy under web/src and
// web/public, relative to root.
func DefaultTargets(root string) []string {
	out := []string{"README.md"}
	mds, _ := filepath.Glob(filepath.Join(root, "docs", "*.md"))
	sort.Strings(mds)
	for _, m := range mds {
		rel, _ := filepath.Rel(root, m)
		out = append(out, rel)
	}
	for _, dir := range []string{"web/src", "web/public"} {
		_ = filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() && d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			if !d.IsDir() && strings.HasSuffix(p, ".json") {
				rel, _ := filepath.Rel(root, p)
				out = append(out, rel)
			}
			return nil
		})
	}
	return out
}

// CheckFile checks one Markdown or JSON file. A missing file is an error.
func (c *Checker) CheckFile(path string) ([]Problem, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(path, ".json") {
		return c.checkJSON(path, b)
	}
	return c.checkMarkdown(path, string(b)), nil
}

var (
	inputsRE    = regexp.MustCompile(`<!--\s*inputs:\s*(.*?)\s*-->`)
	srcRE       = regexp.MustCompile(`<!--\s*src:\s*(.*?)\s*-->`)
	commentRE   = regexp.MustCompile(`<!--.*?-->`)
	fenceRE     = regexp.MustCompile("^\\s*(```|~~~)")
	headingRE   = regexp.MustCompile(`^\s{0,3}#{1,6}\s+`)
	headNumRE   = regexp.MustCompile(`^\s{0,3}#{1,6}\s+\d+(\.\d+)*\.?\s+`)
	tableSepRE  = regexp.MustCompile(`^\s*\|?\s*:?-{3,}`)
	olMarkerRE  = regexp.MustCompile(`^\s*\d+[.)]\s`)
	codeSpanRE  = regexp.MustCompile("`[^`]*`")
	linkDestRE  = regexp.MustCompile(`\]\([^)]*\)`)
	urlRE       = regexp.MustCompile(`(?i)\bhttps?://[^\s)>\]]+|<https?://[^>]*>`)
	fileNameRE  = regexp.MustCompile(`[\w./-]+\.(?:json|gz|go|md|yaml|yml|png|ts|tsx|py|js|mjs|csv|jsonl|sh|txt|db|patch|html|css)\b`)
	isoDateRE   = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}(?:T[\d:.]+Z?)?\b`)
	monthDateRE = regexp.MustCompile(`\b(?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Sept|Oct|Nov|Dec)[a-z]*\.?\s+\d{1,4}(?:\s*-\s*\d{1,2})?(?:,\s*\d{4})?\b`)
	clockRE     = regexp.MustCompile(`\b\d{1,2}:\d{2}(?::\d{2})?\b`)
	venueYearRE = regexp.MustCompile(`\b(?:HotOS|OSDI|SOSP|EuroSys|NSDI|ATC|SIGCOMM|VLDB|SIGMOD|ICSE|FSE|ASPLOS|arXiv)\s*'?\s*\d{2,4}\b`)
	sectionRE   = regexp.MustCompile(`(?i)\b(?:sections?|constraints?|§)\s*\d+(?:\.\d+)*(?:\s*(?:,|and|or|to)\s*\d+(?:\.\d+)*)*`)
	numberRE    = regexp.MustCompile(`\d+(?:,\d{3})*(?:\.\d+)?`)
)

// units that may follow a number directly ("500ms", "1.4x").
var units = []string{"GiB", "MiB", "ms", "us", "ns", "min", "MB", "GB", "KB", "rps", "RPS", "fps", "Hz", "x", "s", "h"}

type num struct {
	raw     string
	val     float64
	dec     int
	pct     bool
	checked bool // false for exempt bare single-digit integers
}

// scanNumbers returns the numbers in an already-cleaned line of prose.
func scanNumbers(text string) []num {
	var out []num
	for _, loc := range numberRE.FindAllStringIndex(text, -1) {
		s, e := loc[0], loc[1]
		if s > 0 {
			p := text[s-1]
			if isWordByte(p) || p == '.' || p == '\'' || p == '#' || p == '/' {
				continue
			}
			if p == '-' && hyphenName(text, s-1) {
				continue
			}
		}
		raw := text[s:e]
		end := e
		pct, ratio := false, false
		rest := text[e:]
		switch {
		case strings.HasPrefix(rest, "%"):
			pct, end = true, e+1
		case strings.HasPrefix(rest, " percent"):
			pct, end = true, e+len(" percent")
		default:
			for _, u := range units {
				if strings.HasPrefix(rest, u) && (len(rest) == len(u) || !isWordByte(rest[len(u)])) {
					end = e + len(u)
					ratio = u == "x"
					break
				}
			}
		}
		if end < len(text) && isWordByte(text[end]) {
			continue // part of an identifier: 7b, 2D, 64x64, 3rd
		}
		v, err := strconv.ParseFloat(strings.ReplaceAll(raw, ",", ""), 64)
		if err != nil {
			continue
		}
		dec := 0
		if i := strings.IndexByte(raw, '.'); i >= 0 {
			dec = len(raw) - i - 1
		}
		bare := !pct && !ratio && dec == 0 && len(raw) == 1
		out = append(out, num{raw: text[s:end], val: v, dec: dec, pct: pct, checked: !bare})
	}
	return out
}

func isWordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// hyphenName reports whether the '-' at i ends a token that starts with a
// letter (GPT-2, agg-100), as opposed to a range such as 0.25x-4x.
func hyphenName(text string, i int) bool {
	j := i
	for j > 0 && (isWordByte(text[j-1]) || text[j-1] == '.' || text[j-1] == '-') {
		j--
	}
	if j == i {
		return false
	}
	c := text[j]
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
}

// clean removes everything that is not prose numbers.
func clean(line string) string {
	line = commentRE.ReplaceAllString(line, " ")
	line = codeSpanRE.ReplaceAllString(line, " ")
	line = linkDestRE.ReplaceAllString(line, "] ")
	line = urlRE.ReplaceAllString(line, " ")
	line = fileNameRE.ReplaceAllString(line, " ")
	line = isoDateRE.ReplaceAllString(line, " ")
	line = monthDateRE.ReplaceAllString(line, " ")
	line = clockRE.ReplaceAllString(line, " ")
	line = venueYearRE.ReplaceAllString(line, " ")
	line = sectionRE.ReplaceAllString(line, " ")
	return line
}

// parseInputs reads "name=value, name=value" into values (units stripped;
// a percent stays in percent units).
func parseInputs(body string) []float64 {
	var out []float64
	for _, part := range strings.Split(body, ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		v := strings.TrimSpace(kv[1])
		v = strings.TrimSuffix(v, "%")
		for _, u := range units {
			if strings.HasSuffix(v, u) {
				v = strings.TrimSuffix(v, u)
				break
			}
		}
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			out = append(out, f)
		}
	}
	return out
}

// matches applies the displayed-precision rule: the written number equals the
// value rounded to the decimals written. Percent numbers also match a
// fraction (80% matches 0.8).
func matches(n num, vals []float64) bool {
	tol := 0.5*math.Pow(10, -float64(n.dec)) + 1e-9
	w := math.Abs(n.val)
	for _, v := range vals {
		v = math.Abs(v)
		if math.Abs(v-w) <= tol {
			return true
		}
		if n.pct && math.Abs(v*100-w) <= tol {
			return true
		}
	}
	return false
}

func (c *Checker) checkMarkdown(path, text string) []Problem {
	lines := strings.Split(text, "\n")
	var probs []Problem
	var fileIn, secIn []float64
	seenHeading := false
	inFence := false
	for i, line := range lines {
		if fenceRE.MatchString(line) {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if headingRE.MatchString(line) {
			seenHeading = true
			secIn = nil
			line = headNumRE.ReplaceAllString(line, "# ")
		}
		for _, m := range inputsRE.FindAllStringSubmatch(line, -1) {
			if seenHeading {
				secIn = append(secIn, parseInputs(m[1])...)
			} else {
				fileIn = append(fileIn, parseInputs(m[1])...)
			}
		}
		if tableSepRE.MatchString(line) {
			continue
		}
		line = olMarkerRE.ReplaceAllString(line, " ")
		// src references on this line or the two above.
		var srcVals []float64
		strict := false
		for k := i - 2; k <= i; k++ {
			if k < 0 || (k < i && !commentOnly(lines[k:i])) {
				continue
			}
			for _, m := range srcRE.FindAllStringSubmatch(lines[k], -1) {
				strict = true
				vals, err := c.resolveRefs(m[1])
				if err != nil {
					if k == i {
						probs = append(probs, Problem{File: path, Line: i + 1, Number: m[1], Reason: "bad src reference: " + err.Error()})
					}
					continue
				}
				srcVals = append(srcVals, vals...)
			}
		}
		inputs := append(append([]float64(nil), fileIn...), secIn...)
		for _, n := range scanNumbers(clean(line)) {
			if !n.checked {
				continue
			}
			if matches(n, inputs) {
				continue
			}
			if strict {
				if !matches(n, srcVals) {
					probs = append(probs, Problem{File: path, Line: i + 1, Number: n.raw, Reason: fmt.Sprintf("does not match its src reference values %v or a declared input", trimVals(srcVals))})
				}
				continue
			}
			if !matches(n, c.values) {
				probs = append(probs, Problem{File: path, Line: i + 1, Number: n.raw, Reason: "is not in results/*.json and is not a declared <!-- inputs --> value"})
			}
		}
	}
	return probs
}

// commentOnly reports whether every line is blank or only HTML comments, so a
// src comment on its own line applies to the prose line below it.
func commentOnly(ls []string) bool {
	for _, l := range ls {
		if strings.TrimSpace(commentRE.ReplaceAllString(l, "")) != "" {
			return false
		}
	}
	return true
}

func trimVals(v []float64) []float64 {
	if len(v) > 6 {
		return v[:6]
	}
	return v
}

// checkJSON scans the string values of a JSON copy file. Numeric JSON values
// are data, not copy, and are not checked. Inputs come from a top-level
// "numcheck_inputs" string.
func (c *Checker) checkJSON(path string, b []byte) ([]Problem, error) {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var inputs []float64
	if m, ok := v.(map[string]any); ok {
		if s, ok := m["numcheck_inputs"].(string); ok {
			inputs = parseInputs(s)
		}
	}
	var probs []Problem
	var walk func(x any, where string)
	walk = func(x any, where string) {
		switch t := x.(type) {
		case map[string]any:
			keys := make([]string, 0, len(t))
			for k := range t {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if k == "numcheck_inputs" {
					continue
				}
				walk(t[k], where+"."+k)
			}
		case []any:
			for i, e := range t {
				walk(e, fmt.Sprintf("%s[%d]", where, i))
			}
		case string:
			for _, n := range scanNumbers(clean(t)) {
				if !n.checked || matches(n, inputs) || matches(n, c.values) {
					continue
				}
				probs = append(probs, Problem{File: path, Where: strings.TrimPrefix(where, "."), Number: n.raw, Reason: "is not in results/*.json and is not in numcheck_inputs"})
			}
		}
	}
	walk(v, "")
	return probs, nil
}

// srcFileOK reports whether a src reference may name file: results/X.json,
// or a per-target file one directory down (results/zoo_validation/X.json).
// results/superseded holds retracted results and is never a source.
func srcFileOK(file string) bool {
	if !strings.HasPrefix(file, "results/") || !strings.HasSuffix(file, ".json") || strings.Contains(file, "..") {
		return false
	}
	parts := strings.Split(file, "/")
	switch len(parts) {
	case 2:
		return true
	case 3:
		return parts[1] != "superseded" && parts[1] != ""
	}
	return false
}

// resolveRefs resolves "results/X.json#path[, results/Y.json#path]" into the
// numeric values they name. Sources are results/*.json and, by explicit src
// reference only, results/<dir>/*.json (never results/superseded).
func (c *Checker) resolveRefs(body string) ([]float64, error) {
	var out []float64
	for _, ref := range strings.FieldsFunc(body, func(r rune) bool { return r == ',' || r == ';' }) {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue
		}
		file, p, ok := strings.Cut(ref, "#")
		if !ok {
			return nil, fmt.Errorf("%q has no #path", ref)
		}
		if !srcFileOK(file) {
			return nil, fmt.Errorf("%q is not a results/*.json or results/<dir>/*.json file (results/superseded is never a source)", file)
		}
		doc, err := c.doc(file)
		if err != nil {
			return nil, err
		}
		val, err := resolvePath(doc, p)
		if err != nil {
			return nil, fmt.Errorf("%s#%s: %w", file, p, err)
		}
		var nums []float64
		collectNumbers(val, &nums)
		if len(nums) == 0 {
			return nil, fmt.Errorf("%s#%s is not numeric", file, p)
		}
		out = append(out, nums...)
	}
	return out, nil
}

func (c *Checker) doc(file string) (any, error) {
	if d, ok := c.docs[file]; ok {
		return d, nil
	}
	if err, ok := c.docErrs[file]; ok {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(c.root, file))
	if err == nil {
		var v any
		if err = json.Unmarshal(b, &v); err == nil {
			c.docs[file] = v
			return v, nil
		}
	}
	c.docErrs[file] = err
	return nil, err
}

var pathPartRE = regexp.MustCompile(`\["[^"]*"\]|\[\d+\]|[^.\[\]]+`)

// resolvePath walks a.b[2]["key with spaces"] through decoded JSON.
func resolvePath(v any, p string) (any, error) {
	for _, part := range pathPartRE.FindAllString(p, -1) {
		switch {
		case strings.HasPrefix(part, `["`):
			m, ok := v.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("%s: not an object", part)
			}
			k := part[2 : len(part)-2]
			if v, ok = m[k]; !ok {
				return nil, fmt.Errorf("no key %q", k)
			}
		case strings.HasPrefix(part, "["):
			a, ok := v.([]any)
			if !ok {
				return nil, fmt.Errorf("%s: not an array", part)
			}
			i, _ := strconv.Atoi(part[1 : len(part)-1])
			if i < 0 || i >= len(a) {
				return nil, fmt.Errorf("index %d out of range", i)
			}
			v = a[i]
		default:
			m, ok := v.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("%s: not an object", part)
			}
			if v, ok = m[part]; !ok {
				return nil, fmt.Errorf("no key %q", part)
			}
		}
	}
	return v, nil
}

func collectNumbers(v any, out *[]float64) {
	switch x := v.(type) {
	case float64:
		*out = append(*out, x)
	case map[string]any:
		for _, vv := range x {
			collectNumbers(vv, out)
		}
	case []any:
		for _, vv := range x {
			collectNumbers(vv, out)
		}
	}
}
