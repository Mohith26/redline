// bench.go implements `redline bench` (spec Sections 14.3, 14.4).
//
//	redline bench [flags]          run (or resume) a bench matrix
//	redline bench status [--out f] print progress from the results file
//
// The driver lives in bench/harness (runner.go): one `redline run` child per
// cell, each holding a machine sandbox slot, resumable by (engine tree,
// target tree) key, single driver per results file (flock), per-cell timeout.
// Scoring against the answer key happens in bench/harness after the child
// exits; nothing in this file reads it.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Mohith26/redline/bench/harness"
)

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, " ; ") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func cmdBenchImpl(args []string) error {
	if len(args) > 0 && args[0] == "status" {
		fs := flag.NewFlagSet("bench status", flag.ContinueOnError)
		out := fs.String("out", "results/S1.json", "results file")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		return harness.Status(*out, os.Stdout)
	}
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	var groups, runArgs multiFlag
	fs.Var(&runArgs, "run-arg", "extra argument passed to every `redline run` (repeatable; part of the resume key), e.g. --run-arg=--code-access=topology")
	fs.Var(&groups, "group", "cell group 'targets|methods|seeds' (repeatable); targets may be all, bugs, controls, or a comma list")
	targetsFlag := fs.String("targets", "", "comma-separated targets (shorthand for one --group with --methods and --seeds)")
	methodsFlag := fs.String("methods", "random,sweep,single_agent,team", "methods for --targets: random, sweep, single_agent, team, extractor")
	seedsFlag := fs.String("seeds", "1", "seeds for --targets")
	outFlag := fs.String("out", "results/S1.json", "results file (resumable; lock at <out>.lock, stop switch <out>.stop)")
	timeoutFlag := fs.Duration("timeout", 150*time.Minute, "per-cell timeout")
	runsDirFlag := fs.String("runs-dir", "runs/bench", "root for per-cell runs dirs")
	binaryFlag := fs.String("binary", "", "prebuilt redline binary (default: build from the repo into <runs-dir>/bin/<engine tree>)")
	benchRoot := fs.String("targets-root", "bench/targets", "directory with target subdirs")
	parallel := fs.Int("parallel", 2, "cells at once (each holds one sandbox slot)")
	slotScript := fs.String("slot-script", defaultSlotScript(), "machine slot coordinator, see notes/run/slot.sh ('' disables; env REDLINE_SLOT_SCRIPT)")
	heartbeat := fs.Duration("heartbeat", 5*time.Minute, "slot heartbeat interval")
	profile := fs.String("profile", "fast", "run profile")
	budget := fs.Int("budget-runs", 30, "experiment run budget per cell (Section 14.3)")
	agentLLM := fs.String("agent-llm", "ollama", "llm mode for single_agent and team: ollama (live, records a cassette) or cassette")
	model := fs.String("model", "", "local model for agent methods ('' = the engine's default; the cell records the model the engine reports)")
	detectOnly := fs.Bool("detect-only", true, "stop each cell after TEST (no trace/fix/verify)")
	validation := fs.String("require-validated", "", "zoo_validation.json; bug targets without pass=true are skipped")
	study := fs.String("study", "S1", "study id written into the results file")
	title := fs.String("title", "Main bench table (Section 14.3)", "study title")
	maxWall := fs.Duration("max-wall", 96*time.Hour, "hard limit for the whole driver; in-flight cells get SIGTERM and are retried on the next launch")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *targetsFlag != "" {
		groups = append(groups, *targetsFlag+"|"+*methodsFlag+"|"+*seedsFlag)
	}
	if len(groups) == 0 {
		groups = append(groups, "all|"+*methodsFlag+"|"+*seedsFlag)
	}
	repo, err := os.Getwd()
	if err != nil {
		return err
	}
	cells, err := harness.ParseGroups(groups, *benchRoot)
	if err != nil {
		return err
	}
	absOut, _ := filepath.Abs(*outFlag)
	absRuns, _ := filepath.Abs(*runsDirFlag)
	absRoot, _ := filepath.Abs(*benchRoot)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancelWall := context.WithTimeout(ctx, *maxWall)
	defer cancelWall()
	cfg := harness.BenchConfig{
		RepoRoot: repo, TargetsRoot: absRoot, Out: absOut, RunsRoot: absRuns, Cells: cells,
		Parallel: *parallel, SlotScript: *slotScript, SlotOwner: "bench", Heartbeat: *heartbeat,
		CellTimeout: *timeoutFlag, Profile: *profile, BudgetRuns: *budget, AgentLLM: *agentLLM, Model: *model,
		DetectOnly: *detectOnly, ValidationIn: *validation, Binary: *binaryFlag, Study: *study, Title: *title,
		Command: "redline bench " + strings.Join(args, " "), Log: os.Stdout, ExtraArgs: runArgs,
	}
	fmt.Printf("bench: %d cells planned, parallel %d, out %s\n", len(cells), *parallel, absOut)
	return harness.RunBench(ctx, cfg)
}

// defaultSlotScript is $REDLINE_SLOT_SCRIPT, else the coordinator in the main
// checkout's notes/run if present, else none.
func defaultSlotScript() string {
	if v := os.Getenv("REDLINE_SLOT_SCRIPT"); v != "" {
		return v
	}
	for _, p := range []string{"notes/run/slot.sh", filepath.Join(os.Getenv("HOME"), "redline", "notes", "run", "slot.sh")} {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			abs, _ := filepath.Abs(p)
			return abs
		}
	}
	return ""
}
