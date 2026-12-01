// Command numcheck verifies that every number in the public docs is backed by
// a committed result or declared as an input (spec Section 16.1).
//
//	numcheck [-root .] [-results results] [-v] [paths...]
//
// With no paths it checks README.md, docs/*.md (DEMO.md included), and the
// string values of every JSON file under web/src and web/public (web copy).
//
// Rules, in order (see check.go for the exact code):
//
//  1. A line may carry source references, `<!-- src: results/S4.json#rows[3].goodput_1_4x -->`,
//     on the same line, or alone on one of the two lines above it (a src may
//     also name a per-target file such as results/zoo_validation/x.json,
//     never results/superseded). Numbers on
//     such a line must equal one of the referenced values at the precision
//     written (0.906 matches 0.9064; 80% matches 0.8 or 80). This is the
//     strict mode; use it for every result.
//  2. Otherwise a number passes if it matches, at the precision written, any
//     numeric value in results/*.json (top level only; results/superseded is
//     not a source).
//  3. A number also passes if it is declared as an input with
//     `<!-- inputs: name=value, name=value -->`. A declaration before the
//     first heading covers the whole file; anywhere else it covers the rest
//     of its section (up to the next heading). JSON copy files declare inputs
//     in a top-level "numcheck_inputs" string with the same syntax.
//
// Not treated as numbers: fenced code blocks, inline code spans, URLs and
// link targets, HTML comments, heading section numbers, ordered-list
// markers, table separator rows, dates (2026-11-30, Nov 12, Nov 12-13),
// clock times (0:20), citation years right after a venue or month
// (HotOS 2021), section references (Section 8.3), digits inside identifiers
// (qwen2.5, p99, S1, OSDI'22, 7b), and bare single-digit integers.
//
// Exit 0: every number is backed. Exit 1: unmatched numbers or bad src
// references (listed). Exit 2: usage or IO error.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	root := flag.String("root", ".", "repository root")
	results := flag.String("results", "results", "results directory, relative to root")
	verbose := flag.Bool("v", false, "list every file checked")
	flag.Parse()

	c, err := NewChecker(*root, filepath.Join(*root, *results))
	if err != nil {
		fmt.Fprintln(os.Stderr, "numcheck:", err)
		os.Exit(2)
	}
	targets := flag.Args()
	if len(targets) == 0 {
		targets = DefaultTargets(*root)
	}
	var all []Problem
	for _, t := range targets {
		p := t
		if !filepath.IsAbs(p) {
			p = filepath.Join(*root, t)
		}
		probs, err := c.CheckFile(p)
		if err != nil {
			fmt.Fprintln(os.Stderr, "numcheck:", err)
			os.Exit(2)
		}
		if *verbose {
			fmt.Printf("checked %s (%d problems)\n", t, len(probs))
		}
		all = append(all, probs...)
	}
	for _, p := range all {
		fmt.Println(p.String())
	}
	if len(all) > 0 {
		fmt.Printf("numcheck: %d files, %d unmatched numbers\n", len(targets), len(all))
		os.Exit(1)
	}
	fmt.Printf("numcheck: OK (%d files)\n", len(targets))
}
