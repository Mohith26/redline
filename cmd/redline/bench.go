// bench.go implements `redline bench`.
//
// A thin driver that invokes bench/harness.RunCell for each
// (target, method, seed) in the cross product named by flags. Results append
// to --out as a flat JSON array of Cell records.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Mohith26/redline/bench/harness"
)

func cmdBenchImpl(args []string) error {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	targetsFlag := fs.String("targets", "", "comma-separated target names under bench/targets/ (default: every subdir with a target.yaml)")
	methodsFlag := fs.String("methods", "team", "comma-separated method names: random, sweep, single_agent, team")
	seedsFlag := fs.String("seeds", "1", "comma-separated seeds")
	outFlag := fs.String("out", "results/S1.json", "results path; cells are appended as JSON array")
	timeoutFlag := fs.Duration("timeout", 20*time.Minute, "per-cell timeout")
	runsDirFlag := fs.String("runs-dir", "runs", "per-cell runs root")
	binaryFlag := fs.String("binary", "./bin/redline", "redline binary to invoke")
	benchRoot := fs.String("targets-root", "bench/targets", "directory with target subdirs")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	absBin, err := filepath.Abs(*binaryFlag)
	if err != nil {
		return err
	}
	absRunsDir, err := filepath.Abs(*runsDirFlag)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(absRunsDir, 0o755); err != nil {
		return err
	}
	targets := splitCSV(*targetsFlag)
	if len(targets) == 0 {
		// Default: enumerate every subdirectory of benchRoot that has a
		// target.yaml. This replaces a hard-coded list of names so bench.go
		// stays target-name-agnostic (Section 0A.8 integrity rule).
		targets = discoverTargets(*benchRoot)
	}
	methods := splitCSV(*methodsFlag)
	seeds := splitInts(*seedsFlag)

	fmt.Printf("bench: %d targets x %d methods x %d seeds = %d cells\n", len(targets), len(methods), len(seeds), len(targets)*len(methods)*len(seeds))

	// Load existing results so we can append.
	cells, _ := loadCells(*outFlag)

	for _, t := range targets {
		tPath := filepath.Join(*benchRoot, t)
		if _, err := os.Stat(tPath); err != nil {
			fmt.Printf("bench: skipping %s (no such dir)\n", t)
			continue
		}
		for _, m := range methods {
			for _, s := range seeds {
				fmt.Printf("bench: >>> %s/%s seed=%d\n", t, m, s)
				cell, err := harness.RunCell(ctx, absBin, tPath, harness.Method(m), s, *timeoutFlag, absRunsDir)
				if err != nil {
					fmt.Printf("bench: %s: %v\n", t, err)
					cell.Target = t
					cell.Method = harness.Method(m)
					cell.Seed = s
				}
				cells = append(cells, cell)
				// Save incrementally so a crash keeps the completed cells.
				if err := saveCells(*outFlag, cells); err != nil {
					fmt.Printf("bench: save: %v\n", err)
				}
				fmt.Printf("bench: <<< %s/%s seed=%d found=%v class=%s wall=%.1fs\n",
					t, m, s, cell.Found, cell.ConfirmedClass, cell.WallS)
			}
		}
	}
	fmt.Printf("bench: done; %d cells written to %s\n", len(cells), *outFlag)
	return nil
}

// discoverTargets returns every subdirectory of root that has a target.yaml.
// The list is sorted lexicographically for determinism.
func discoverTargets(root string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, e.Name(), "target.yaml")); err == nil {
			out = append(out, e.Name())
		}
	}
	return out
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func splitInts(s string) []int {
	var out []int
	for _, p := range splitCSV(s) {
		n, err := strconv.Atoi(p)
		if err == nil {
			out = append(out, n)
		}
	}
	return out
}

func loadCells(path string) ([]harness.Cell, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// S1.json has two shapes in this repo: a bare array or {study, cells: [...]}.
	var bare []harness.Cell
	if err := json.Unmarshal(b, &bare); err == nil && bare != nil {
		return bare, nil
	}
	var wrapped struct {
		Cells []harness.Cell `json:"cells"`
	}
	_ = json.Unmarshal(b, &wrapped)
	return wrapped.Cells, nil
}

func saveCells(path string, cells []harness.Cell) error {
	type wrap struct {
		Study string          `json:"study"`
		Title string          `json:"title"`
		Cells []harness.Cell  `json:"cells"`
		TS    string          `json:"ts"`
	}
	b, err := json.MarshalIndent(wrap{Study: "S1", Title: "Main bench table (cells)", Cells: cells, TS: time.Now().UTC().Format(time.RFC3339)}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}
