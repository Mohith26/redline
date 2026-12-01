// Command sregym-driver runs one Section 8.1 trial against an already running
// target (here: SREGym's Blueprint Hotel Reservation inside the rl-sregym kind
// cluster) and classifies it with Redline's judge (internal/judge).
//
// It is the "rl-load + judge directly" adapter for targets that `redline run`
// cannot build or fleet itself. The phases match cmd/redline/protocol.go:
// warmup, baseline, trigger (L1 surge: rate x --surge for --trigger), recovery
// at baseline load, then (always recorded, used only when G_rec < 0.5 x G0) a
// hysteresis probe at 0.5x for --hyst-low and back at 1x for --hyst-back.
//
// Optional trigger hooks: at trigger start the driver creates <out>/TRIGGER_ON
// and at trigger end <out>/TRIGGER_OFF, so a host-side script can apply an
// infrastructure lever (for example a CPU cap on the kind node) in lockstep.
//
// Nothing here knows anything about the target beyond its URL and mix.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Mohith26/redline/internal/judge"
)

type aggTick struct {
	OfferedRPS      float64        `json:"offered_rps"`
	CompletedRPS    float64        `json:"completed_rps"`
	Goodput2xxInSLO float64        `json:"goodput_2xx_within_slo"`
	P50MS           float64        `json:"p50_ms"`
	P99MS           float64        `json:"p99_ms"`
	RetriesInFlight int            `json:"retries_in_flight"`
	ScheduleLagPct  float64        `json:"schedule_lag_pct"`
	ErrorsByClass   map[string]int `json:"errors_by_class"`
}

type phases struct {
	Warmup, Baseline, Trigger, Recovery, RecoveryTail, HystLow, HystBack int
}

type event struct {
	AtS    float64 `json:"at_s"`
	Action string  `json:"action"`
	Detail string  `json:"detail"`
}

type trialOut struct {
	Label      string            `json:"label"`
	Target     string            `json:"target"`
	BaseRPS    float64           `json:"base_rps"`
	Surge      float64           `json:"surge"`
	Seed       uint64            `json:"seed"`
	SLOMS      int               `json:"slo_ms"`
	TimeoutMS  int               `json:"client_timeout_ms"`
	Phases     phases            `json:"phases"`
	Protocol   judge.Protocol    `json:"protocol"`
	Verdict    judge.Verdict     `json:"verdict"`
	PreHyst    judge.Verdict     `json:"verdict_without_hysteresis"`
	Events     []event           `json:"events"`
	Ticks      []judge.Tick      `json:"ticks"`
	Errors     []map[string]int  `json:"errors_by_class_per_tick"`
	Thresholds string            `json:"thresholds_source"`
	RLLoadArgs []string          `json:"rl_load_args"`
	Extra      map[string]string `json:"extra,omitempty"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "sregym-driver:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		target    = flag.String("target", "", "base URL of the running target")
		rlLoad    = flag.String("rl-load", "rl-load", "path to rl-load")
		mixFile   = flag.String("mix-file", "", "file holding an rl-load --mix string")
		base      = flag.Float64("base-rps", 300, "baseline RPS (load L = 1x)")
		surge     = flag.Float64("surge", 3, "L1 trigger: rate multiplier during the trigger window (1 = no surge)")
		seed      = flag.Uint64("seed", 1, "arrival seed")
		slo       = flag.Int("slo-ms", 500, "goodput SLO")
		timeout   = flag.Int("timeout-ms", 1000, "client per-attempt timeout")
		outDir    = flag.String("out", "out/trial", "output directory")
		label     = flag.String("label", "trial", "label for this trial")
		thrPath   = flag.String("judge-config", "", "configs/judge.yaml (empty: spec defaults)")
		hooks     = flag.Bool("hooks", false, "write TRIGGER_ON / TRIGGER_OFF marker files")
		hookDir   = flag.String("hook-dir", "", "directory for the hook marker files (default: --out)")
		warmup    = flag.Int("warmup", 30, "warmup seconds")
		baseline  = flag.Int("baseline", 30, "baseline seconds")
		trigger   = flag.Int("trigger", 30, "trigger seconds")
		recovery  = flag.Int("recovery", 0, "recovery seconds (0: max(60, 4T))")
		recTail   = flag.Int("recovery-tail", 30, "tail of recovery used for G_rec")
		hystLow   = flag.Int("hyst-low", 30, "hysteresis: seconds at 0.5x")
		hystBack  = flag.Int("hyst-back", 60, "hysteresis: seconds back at 1x")
		maxWallS  = flag.Int("max-wall", 900, "hard wall-clock limit in seconds")
		postStopS = flag.Int("post", 0, "extra seconds at 1x after the hysteresis probe (diagnostic only)")
	)
	flag.Parse()
	if *target == "" {
		return fmt.Errorf("--target required")
	}
	mix := ""
	if *mixFile != "" {
		b, err := os.ReadFile(*mixFile)
		if err != nil {
			return err
		}
		mix = strings.TrimSpace(string(b))
	}
	ph := phases{Warmup: *warmup, Baseline: *baseline, Trigger: *trigger, Recovery: *recovery,
		RecoveryTail: *recTail, HystLow: *hystLow, HystBack: *hystBack}
	if ph.Recovery == 0 {
		ph.Recovery = 4 * ph.Trigger
		if ph.Recovery < 60 {
			ph.Recovery = 60
		}
	}
	th := judge.DefaultThresholds()
	thrSrc := "spec defaults"
	if *thrPath != "" {
		t, err := judge.LoadThresholds(*thrPath)
		if err != nil {
			return err
		}
		th, thrSrc = t, *thrPath
	}
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		return err
	}
	if *hookDir == "" {
		*hookDir = *outDir
	}
	for _, f := range []string{"TRIGGER_ON", "TRIGGER_OFF"} {
		_ = os.Remove(filepath.Join(*hookDir, f))
	}
	mainS := ph.Warmup + ph.Baseline + ph.Trigger + ph.Recovery
	total := mainS + ph.HystLow + ph.HystBack + *postStopS

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*maxWallS)*time.Second)
	defer cancel()

	ctl, err := freeAddr()
	if err != nil {
		return err
	}
	aggPath := filepath.Join(*outDir, "agg.jsonl")
	recPath := filepath.Join(*outDir, "agg.rec")
	args := []string{"--target", *target, "--rate", fmt.Sprint(*base), "--duration", fmt.Sprintf("%ds", total),
		"--slo-ms", fmt.Sprint(*slo), "--timeout-ms", fmt.Sprint(*timeout), "--arrival-seed", fmt.Sprint(*seed),
		"--template-seed", fmt.Sprint(*seed + 1), "--control", ctl, "--agg-json", aggPath, "--record-log", recPath}
	if mix != "" {
		args = append(args, "--mix", mix)
	}
	cmd := exec.CommandContext(ctx, *rlLoad, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	t0 := time.Now()
	if err := cmd.Start(); err != nil {
		return err
	}
	var events []event
	ev := func(a, d string) {
		events = append(events, event{AtS: float64(time.Since(t0).Milliseconds()) / 1000, Action: a, Detail: d})
		fmt.Printf("[%6.1fs] %s %s\n", time.Since(t0).Seconds(), a, d)
	}
	at := func(s int) { time.Sleep(time.Until(t0.Add(time.Duration(s) * time.Second))) }
	go func() {
		trigStart := ph.Warmup + ph.Baseline
		at(trigStart)
		if *surge != 1 {
			ev("rate", fmt.Sprintf("%.0f rps (%.2fx surge)", *base**surge, *surge))
			_ = postRate(ctl, *base**surge)
		}
		if *hooks {
			_ = os.WriteFile(filepath.Join(*hookDir, "TRIGGER_ON"), []byte(time.Now().Format(time.RFC3339Nano)), 0o644)
			ev("hook", "TRIGGER_ON")
		}
		at(trigStart + ph.Trigger)
		if *surge != 1 {
			ev("rate", fmt.Sprintf("%.0f rps (1x)", *base))
			_ = postRate(ctl, *base)
		}
		if *hooks {
			_ = os.WriteFile(filepath.Join(*hookDir, "TRIGGER_OFF"), []byte(time.Now().Format(time.RFC3339Nano)), 0o644)
			ev("hook", "TRIGGER_OFF")
		}
		at(mainS)
		ev("rate", fmt.Sprintf("%.0f rps (hysteresis 0.5x)", *base*0.5))
		_ = postRate(ctl, *base*0.5)
		at(mainS + ph.HystLow)
		ev("rate", fmt.Sprintf("%.0f rps (hysteresis back to 1x)", *base))
		_ = postRate(ctl, *base)
	}()
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("rl-load: %v: %s", err, tail(stderr.String(), 400))
	}
	ticks, errs, err := readTicks(aggPath)
	if err != nil {
		return err
	}
	enrichFromRecords(ticks, recPath)

	p := judge.Protocol{
		WarmupEnd: float64(ph.Warmup), BaselineEnd: float64(ph.Warmup + ph.Baseline),
		VulnerableEnd: float64(ph.Warmup + ph.Baseline), TriggerEnd: float64(ph.Warmup + ph.Baseline + ph.Trigger),
		RecoveryEnd: float64(mainS), LoadMultiplier: 1, RecoveryTailS: float64(ph.RecoveryTail),
	}
	pre := judge.Classify(&judge.Timeseries{Ticks: cut(ticks, mainS)}, p, th)
	v := pre
	if pre.Class != judge.Inconclusive && pre.Metrics.GRec < th.CollapseFrac*pre.Metrics.G0 {
		p.HysteresisStart = float64(mainS)
		p.HysteresisEnd = float64(mainS + ph.HystLow + ph.HystBack)
		p.HysteresisTailS = float64(ph.HystBack)
		v = judge.Classify(&judge.Timeseries{Ticks: cut(ticks, mainS+ph.HystLow+ph.HystBack)}, p, th)
	}
	out := trialOut{Label: *label, Target: *target, BaseRPS: *base, Surge: *surge, Seed: *seed, SLOMS: *slo,
		TimeoutMS: *timeout, Phases: ph, Protocol: p, Verdict: v, PreHyst: pre, Events: events, Ticks: ticks,
		Errors: errs, Thresholds: thrSrc, RLLoadArgs: args}
	b, _ := json.MarshalIndent(out, "", " ")
	if err := os.WriteFile(filepath.Join(*outDir, "trial.json"), b, 0o644); err != nil {
		return err
	}
	fmt.Printf("VERDICT %s %s G0=%.3f minG=%.3f G_rec=%.3f hystRecovered=%v lagMean=%.4f cv=%.4f\n", *label, v.Class,
		v.Metrics.G0, v.Metrics.MinGTrigger, v.Metrics.GRec, v.Metrics.HysteresisRecovered,
		v.Metrics.GeneratorLagMean, v.Metrics.BaselineCV)
	return nil
}

func cut(t []judge.Tick, n int) []judge.Tick {
	if len(t) > n {
		return t[:n]
	}
	return t
}

func freeAddr() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer l.Close()
	return l.Addr().String(), nil
}

func postRate(addr string, rate float64) error {
	cl := &http.Client{Timeout: 2 * time.Second}
	var err error
	for i := 0; i < 5; i++ {
		var resp *http.Response
		resp, err = cl.Post("http://"+addr+"/_rl/rate", "application/json", strings.NewReader(fmt.Sprintf(`{"rate":%.3f}`, rate)))
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return nil
			}
			err = fmt.Errorf("status %d", resp.StatusCode)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return err
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// readTicks mirrors cmd/redline/protocol.go readTicks.
func readTicks(path string) ([]judge.Tick, []map[string]int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	var out []judge.Tick
	var errs []map[string]int
	for dec.More() {
		var a aggTick
		if err := dec.Decode(&a); err != nil {
			return nil, nil, err
		}
		n := 0
		for _, c := range a.ErrorsByClass {
			n += c
		}
		er := 0.0
		if a.CompletedRPS > 0 {
			er = float64(n) / a.CompletedRPS
		}
		out = append(out, judge.Tick{T: float64(len(out)), OfferedRPS: a.OfferedRPS, CompletedRPS: a.CompletedRPS,
			Goodput: a.Goodput2xxInSLO, ErrorRate: er, P99MS: a.P99MS, P50MS: a.P50MS,
			ScheduleLagPct: a.ScheduleLagPct, RetriesInFly: a.RetriesInFlight})
		errs = append(errs, a.ErrorsByClass)
	}
	return out, errs, nil
}

// enrichFromRecords mirrors cmd/redline/protocol.go enrichFromRecords: it fills
// the per-second schedule-lag fraction (the Section 8.2 generator gate) from
// rl-load's 42-byte per-request records.
func enrichFromRecords(ticks []judge.Tick, path string) {
	b, err := os.ReadFile(path)
	if err != nil || len(b) < 42 || len(ticks) == 0 {
		return
	}
	n := len(ticks)
	sched := make([]float64, n)
	late := make([]float64, n)
	le64 := func(x []byte) int64 {
		var v uint64
		for i := 7; i >= 0; i-- {
			v = v<<8 | uint64(x[i])
		}
		return int64(v)
	}
	type rec struct {
		schedNS int64
		lagUS   uint32
	}
	recs := make([]rec, 0, len(b)/42)
	for off := 0; off+42 <= len(b); off += 42 {
		r := b[off : off+42]
		lag := uint32(r[32]) | uint32(r[33])<<8 | uint32(r[34])<<16 | uint32(r[35])<<24
		recs = append(recs, rec{schedNS: le64(r[4:12]), lagUS: lag})
	}
	for _, r := range recs {
		if i := int(r.schedNS / 1e9); i >= 0 && i < n {
			sched[i]++
		}
	}
	for _, r := range recs {
		i := int(r.schedNS / 1e9)
		if i < 0 || i >= n || sched[i] == 0 {
			continue
		}
		if float64(r.lagUS) > 1e6/sched[i] {
			late[i]++
		}
	}
	for i := range ticks {
		if sched[i] > 0 {
			ticks[i].ScheduleLagPct = late[i] / sched[i]
		}
	}
}
