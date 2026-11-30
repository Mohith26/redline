// Package main is rl-load, Redline's open-loop traffic generator.
//
// Usage:
//
//	rl-load --scenario scenario.json
//	rl-load --target http://127.0.0.1:8080 --rate 400 --duration 30s \
//	        --slo-ms 500 --warmup 5s --retry-max 3 --backoff exp
//
// Outputs:
//
//	--record-log <path>   compact binary per-request log (42 bytes per record)
//	--agg-csv    <path>   per-second aggregate CSV
//	--agg-json   <path>   per-second aggregate JSONL
//
// Control endpoint:
//
//	--control <addr>      HTTP control endpoint; POST /_rl/rate to change rate.
//
// Determinism: --arrival-seed and --template-seed.
package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Mohith26/redline/internal/probe"
	"github.com/Mohith26/redline/internal/safety"
	"github.com/Mohith26/redline/internal/traffic"
	"github.com/Mohith26/redline/internal/version"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "rl-load:", err)
		os.Exit(1)
	}
}

// commaRoutes parses "GET:/inbox/{user}:0.7,POST:/send:0.2,GET:/search?q={word}:0.1".
// METHOD and WEIGHT contain no colons; PATH may (e.g. template params like
// {int:1:5000}). So split off METHOD at the FIRST colon and WEIGHT at the LAST,
// keeping everything in between as PATH.
func commaRoutes(s string) ([]traffic.Route, error) {
	if s == "" {
		return nil, nil
	}
	var out []traffic.Route
	for _, part := range strings.Split(s, ",") {
		first := strings.Index(part, ":")
		last := strings.LastIndex(part, ":")
		if first < 0 || last <= first {
			return nil, fmt.Errorf("route %q: expected METHOD:PATH:WEIGHT", part)
		}
		method := part[:first]
		path := part[first+1 : last]
		weightStr := part[last+1:]
		w, err := strconv.ParseFloat(weightStr, 64)
		if err != nil {
			return nil, fmt.Errorf("route %q weight: %w", part, err)
		}
		out = append(out, traffic.Route{Method: strings.TrimSpace(method), Path: strings.TrimSpace(path), Weight: w})
	}
	return out, nil
}

func run(args []string) error {
	fs := flag.NewFlagSet("rl-load", flag.ContinueOnError)
	var (
		scenarioPath = fs.String("scenario", "", "path to scenario JSON (overrides individual flags)")
		target       = fs.String("target", "", "target base URL")
		rate         = fs.Float64("rate", 0, "constant target RPS (used if --scenario not set)")
		rateEnd      = fs.Float64("rate-end", 0, "if > 0, ramp from --rate to --rate-end over --duration")
		duration     = fs.Duration("duration", 30*time.Second, "test duration (after warmup)")
		warmup       = fs.Duration("warmup", 0, "warmup duration")
		sloMs        = fs.Int("slo-ms", 500, "SLO threshold in ms for goodput")
		retryMax     = fs.Int("retry-max", 0, "max retries per request")
		backoff      = fs.String("backoff", "none", "retry backoff: none, exp, jitter")
		timeoutMs    = fs.Int("timeout-ms", 1000, "per-attempt HTTP timeout in ms")
		arrivalSeed  = fs.Uint64("arrival-seed", 1, "RNG seed for Poisson arrivals")
		templateSeed = fs.Uint64("template-seed", 2, "RNG seed for mix sampling and template fill")
		mixFlag      = fs.String("mix", "", "mix as CSV: METHOD:PATH:WEIGHT,...")
		users        = fs.Int("users", 1000, "max user id for {user} template fill")
		control      = fs.String("control", "", "control endpoint listen address, e.g. :7071")
		recordLog    = fs.String("record-log", "", "path to per-request binary log")
		aggCSV       = fs.String("agg-csv", "", "path to per-second aggregate CSV")
		aggJSON      = fs.String("agg-json", "", "path to per-second aggregate JSONL")
		showVersion  = fs.Bool("version", false, "print version and exit")
		verbose      = fs.Bool("verbose", false, "log per-second summaries to stderr")
		urlMode      = fs.Bool("url-mode", false, "URL mode (spec 6.5): require ownership proof and enforce the hard caps")
		ownToken     = fs.String("ownership-token", "", "URL mode: the investigation's challenge token")
		maxRPS       = fs.Float64("max-rps", 0, "URL mode: raise the 50 RPS cap (up to 500, needs --i-own-this)")
		iOwnThis     = fs.Bool("i-own-this", false, "URL mode: confirm ownership to allow --max-rps above 50")
	)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *showVersion {
		fmt.Println(version.String())
		return nil
	}

	var s *traffic.Scenario
	if *scenarioPath != "" {
		var err error
		s, err = traffic.ParseScenario(*scenarioPath)
		if err != nil {
			return err
		}
	} else {
		routes, err := commaRoutes(*mixFlag)
		if err != nil {
			return err
		}
		if len(routes) == 0 {
			routes = []traffic.Route{{Method: "GET", Path: "/", Weight: 1}}
		}
		kind := "constant"
		var end float64
		var rdur time.Duration
		if *rateEnd > 0 {
			kind = "ramp"
			end = *rateEnd
			rdur = *duration
		}
		s = &traffic.Scenario{
			Target:   *target,
			Duration: *duration,
			Warmup:   *warmup,
			Rate: traffic.RateSchedule{
				Kind: kind, Start: *rate, End: end, Duration: rdur,
			},
			Mix:          traffic.Mix{Routes: routes},
			ClientRetry:  traffic.ClientRetry{Max: *retryMax, Backoff: *backoff, TimeoutMS: *timeoutMs},
			SLOMs:        *sloMs,
			ArrivalSeed:  *arrivalSeed,
			TemplateSeed: *templateSeed,
			Users:        *users,
			ControlAddr:  *control,
		}
		if err := s.Validate(); err != nil {
			return err
		}
	}

	var guard *urlGuard
	if *urlMode {
		var err error
		guard, err = prepareURLMode(context.Background(), s, *ownToken, *maxRPS, *iOwnThis, safety.Verifier{})
		if err != nil {
			return err
		}
	}

	// Record log.
	rl, err := OpenRecordLog(*recordLog)
	if err != nil {
		return err
	}
	defer rl.Close()

	runner, err := NewRunner(s, rl)
	if err != nil {
		return err
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if guard != nil {
		runner.MaxRate = guard.limits.MaxRPS
		var gcancel context.CancelFunc
		ctx, gcancel = context.WithCancel(ctx)
		defer gcancel()
		go guard.watch(ctx, runner, gcancel)
	}

	// Control endpoint.
	addr := *control
	if s.ControlAddr != "" {
		addr = s.ControlAddr
	}
	if addr != "" {
		_, bound, err := StartControl(ctx, addr, runner)
		if err != nil {
			return fmt.Errorf("control endpoint: %w", err)
		}
		if *verbose {
			log.Printf("control endpoint on %s", bound)
		}
	}

	// Verbose ticker.
	if *verbose {
		go func() {
			t := time.NewTicker(time.Second)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					log.Printf("%s", runner.LastTickSummary())
				}
			}
		}()
	}

	if err := runner.Run(ctx); err != nil {
		return err
	}
	if guard != nil {
		if err := guard.err(); err != nil {
			ticks := runner.Agg.AllTicks()
			_ = writeAggJSON(*aggJSON, ticks)
			_ = writeAggCSV(*aggCSV, ticks)
			return err
		}
	}

	// Write aggregates.
	ticks := runner.Agg.AllTicks()
	if err := writeAggJSON(*aggJSON, ticks); err != nil {
		return err
	}
	if err := writeAggCSV(*aggCSV, ticks); err != nil {
		return err
	}
	// Final summary to stdout.
	tot, good, off, comp := summary(ticks)
	fmt.Printf("ticks=%d offered=%.0f completed=%.0f goodput=%.3f mean_lag_abs=%v peak_lag=%v\n",
		len(ticks), off, comp, goodputRate(good, comp), runner.Lag.MeanAbsLag(), runner.Lag.Peak())
	_ = tot
	return nil
}

func goodputRate(good, comp float64) float64 {
	if comp == 0 {
		return 0
	}
	return good / comp
}

func summary(ticks []probe.GeneratorTick) (total, good, off, comp float64) {
	for _, t := range ticks {
		off += t.OfferedRPS
		comp += t.CompletedRPS
		good += t.Goodput2xxInSLO * t.CompletedRPS
		total += 1
	}
	return
}

func writeAggJSON(path string, ticks []probe.GeneratorTick) error {
	if path == "" {
		return nil
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, t := range ticks {
		if err := enc.Encode(t); err != nil {
			return err
		}
	}
	return nil
}

func writeAggCSV(path string, ticks []probe.GeneratorTick) error {
	if path == "" {
		return nil
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()
	_ = w.Write([]string{
		"t_sec", "offered_rps", "completed_rps", "goodput_2xx_within_slo",
		"p50_ms", "p95_ms", "p99_ms", "retries_in_flight", "schedule_lag_pct",
		"errors_total",
	})
	for i, t := range ticks {
		errTot := 0
		for _, v := range t.ErrorsByClass {
			errTot += v
		}
		_ = w.Write([]string{
			strconv.Itoa(i),
			strconv.FormatFloat(t.OfferedRPS, 'f', 2, 64),
			strconv.FormatFloat(t.CompletedRPS, 'f', 2, 64),
			strconv.FormatFloat(t.Goodput2xxInSLO, 'f', 4, 64),
			strconv.FormatFloat(t.P50MS, 'f', 3, 64),
			strconv.FormatFloat(t.P95MS, 'f', 3, 64),
			strconv.FormatFloat(t.P99MS, 'f', 3, 64),
			strconv.Itoa(t.RetriesInFlight),
			strconv.FormatFloat(t.ScheduleLagPct, 'f', 4, 64),
			strconv.Itoa(errTot),
		})
	}
	return nil
}
