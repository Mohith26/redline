// Package probe collects per-1s timeseries from three sources and writes
// them to a gzipped JSONL file whose path becomes Run.timeseries_path (see
// schemas/run.schema.json).
//
// Sources (per tick):
//
//  1. Generator: offered_rps, completed_rps, goodput, p50/p95/p99 latency,
//     retries_in_flight, schedule_lag_pct. Supplied either in-process via
//     SetGenerator (from rl-load's internal aggregator) or by polling
//     a generator HTTP endpoint (GET /_rl/tick).
//
//  2. rl-lb: GET http://<lb>/_lb/stats (optional). JSON object; stored as-is.
//
//  3. Docker: `docker stats --no-stream --format json --filter label=<label>`
//     for all containers with a given label. Shell-outs; optional.
//
// Each tick is one JSON object on its own line; the file is gzipped.
package probe

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Tick is one per-second record written to the timeseries.
type Tick struct {
	// RunID identifies the parent run so timeseries files remain readable
	// when concatenated.
	RunID string `json:"run_id"`
	// T is the wall-clock timestamp of the tick (UTC, RFC3339Nano).
	T time.Time `json:"t"`
	// TSec is the integer second offset from Probe.Start.
	TSec int `json:"t_sec"`
	// Phase is "warmup", "baseline", "trigger", "recovery", or custom tags.
	Phase string `json:"phase,omitempty"`

	Generator *GeneratorTick    `json:"generator,omitempty"`
	LB        map[string]any    `json:"lb,omitempty"`
	Docker    []DockerContainer `json:"docker,omitempty"`
}

// GeneratorTick is the per-1s aggregate the traffic generator produces.
// It matches the shape rl-load writes to its aggregate output.
type GeneratorTick struct {
	OfferedRPS      float64        `json:"offered_rps"`
	CompletedRPS    float64        `json:"completed_rps"`
	Goodput2xxInSLO float64        `json:"goodput_2xx_within_slo"`
	ErrorsByClass   map[string]int `json:"errors_by_class,omitempty"`
	P50MS           float64        `json:"p50_ms"`
	P95MS           float64        `json:"p95_ms"`
	P99MS           float64        `json:"p99_ms"`
	RetriesInFlight int            `json:"retries_in_flight"`
	ScheduleLagPct  float64        `json:"schedule_lag_pct"`
	// ScheduleLagMeasured is false when the generator could not measure
	// schedule lag; ScheduleLagPct is then 1 (fail closed).
	ScheduleLagMeasured bool `json:"schedule_lag_measured"`
	// ScheduledArrivals and LateArrivals are the raw counts behind
	// ScheduleLagPct (late = sent more than one inter-arrival after its
	// scheduled time, or not sent by the end of the second).
	ScheduledArrivals int64 `json:"scheduled_arrivals"`
	LateArrivals      int64 `json:"late_arrivals"`
}

// DockerContainer is one row of `docker stats`.
type DockerContainer struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	CPUPct   float64 `json:"cpu_pct"`
	MemBytes uint64  `json:"mem_bytes"`
	MemLimit uint64  `json:"mem_limit,omitempty"`
	MemPct   float64 `json:"mem_pct,omitempty"`
	NetIn    uint64  `json:"net_in,omitempty"`
	NetOut   uint64  `json:"net_out,omitempty"`
}

// GeneratorSource provides generator ticks. Either SetGenerator supplies them
// directly (in-process from rl-load), or an HTTPGeneratorSource polls a URL.
type GeneratorSource interface {
	CurrentTick() *GeneratorTick
}

// FuncGenerator adapts a func to GeneratorSource.
type FuncGenerator func() *GeneratorTick

// CurrentTick calls the func.
func (f FuncGenerator) CurrentTick() *GeneratorTick { return f() }

// HTTPGeneratorSource polls a /_rl/tick URL that returns GeneratorTick JSON.
type HTTPGeneratorSource struct {
	URL    string
	Client *http.Client
}

// CurrentTick fetches the current tick. Errors return nil (silently skipped).
func (h *HTTPGeneratorSource) CurrentTick() *GeneratorTick {
	c := h.Client
	if c == nil {
		c = &http.Client{Timeout: 250 * time.Millisecond}
	}
	resp, err := c.Get(h.URL)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil
	}
	var t GeneratorTick
	if err := json.NewDecoder(resp.Body).Decode(&t); err != nil {
		return nil
	}
	return &t
}

// LBSource fetches rl-lb stats, or nil if not configured.
type LBSource struct {
	URL    string
	Client *http.Client
}

// CurrentStats returns the LB stats, or nil on error.
func (l *LBSource) CurrentStats() map[string]any {
	if l == nil || l.URL == "" {
		return nil
	}
	c := l.Client
	if c == nil {
		c = &http.Client{Timeout: 250 * time.Millisecond}
	}
	resp, err := c.Get(l.URL)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil
	}
	return out
}

// DockerSource shells out to `docker stats` for containers with a label.
// If Label is empty the docker source is disabled.
type DockerSource struct {
	// Label filter, e.g. "redline.investigation=inv_01H..." or "redline.managed=true".
	Label string
	// DockerBin is the docker binary path; default "docker".
	DockerBin string
	// Runner for tests; if nil, exec.CommandContext is used.
	Runner func(ctx context.Context, name string, args ...string) ([]byte, error)
}

// CurrentStats runs `docker stats --no-stream`.
func (d *DockerSource) CurrentStats(ctx context.Context) []DockerContainer {
	if d == nil || d.Label == "" {
		return nil
	}
	bin := d.DockerBin
	if bin == "" {
		bin = "docker"
	}
	// Request JSON (one object per line).
	args := []string{"stats", "--no-stream", "--format", "{{json .}}", "--filter", "label=" + d.Label}
	// Also need to know which containers match. docker stats filter takes label too.
	var out []byte
	var err error
	if d.Runner != nil {
		out, err = d.Runner(ctx, bin, args...)
	} else {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cctx, bin, args...)
		out, err = cmd.Output()
	}
	if err != nil {
		return nil
	}
	var rows []DockerContainer
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var raw struct {
			ID       string `json:"ID"`
			Name     string `json:"Name"`
			CPUPerc  string `json:"CPUPerc"`
			MemPerc  string `json:"MemPerc"`
			MemUsage string `json:"MemUsage"`
			NetIO    string `json:"NetIO"`
		}
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			continue
		}
		mem, limit := parseMemUsage(raw.MemUsage)
		inB, outB := parseNetIO(raw.NetIO)
		rows = append(rows, DockerContainer{
			ID:       raw.ID,
			Name:     raw.Name,
			CPUPct:   parsePercent(raw.CPUPerc),
			MemPct:   parsePercent(raw.MemPerc),
			MemBytes: mem,
			MemLimit: limit,
			NetIn:    inB,
			NetOut:   outB,
		})
	}
	return rows
}

// Probe orchestrates per-1s ticks and writes them to a gzipped JSONL file.
type Probe struct {
	RunID string
	Start time.Time
	Gen   GeneratorSource
	LB    *LBSource
	Doc   *DockerSource

	// PhaseFn returns the phase tag for a given elapsed duration. Optional.
	PhaseFn func(elapsed time.Duration) string

	// Interval between ticks (default 1 s).
	Interval time.Duration

	w        io.Writer
	gz       *gzip.Writer
	file     *os.File
	enc      *json.Encoder
	mu       sync.Mutex
	nTicks   int
	writeErr error
}

// Open creates the timeseries file (gzipped JSONL). The file path is returned
// so the caller can store it as Run.timeseries_path.
func (p *Probe) Open(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("probe: create %q: %w", path, err)
	}
	gz := gzip.NewWriter(f)
	enc := json.NewEncoder(gz)
	p.file = f
	p.gz = gz
	p.w = gz
	p.enc = enc
	if p.Interval == 0 {
		p.Interval = time.Second
	}
	if p.Start.IsZero() {
		p.Start = time.Now()
	}
	return nil
}

// WriteTick builds and writes a single tick at the current time.
// Called by Run every Interval. Safe to call standalone from tests.
func (p *Probe) WriteTick(ctx context.Context, now time.Time) error {
	if p.enc == nil {
		return errors.New("probe: not open")
	}
	elapsed := now.Sub(p.Start)
	t := Tick{
		RunID: p.RunID,
		T:     now.UTC(),
		TSec:  int(elapsed / time.Second),
	}
	if p.PhaseFn != nil {
		t.Phase = p.PhaseFn(elapsed)
	}
	if p.Gen != nil {
		t.Generator = p.Gen.CurrentTick()
	}
	if p.LB != nil {
		t.LB = p.LB.CurrentStats()
	}
	if p.Doc != nil {
		t.Docker = p.Doc.CurrentStats(ctx)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.enc.Encode(&t); err != nil {
		p.writeErr = err
		return err
	}
	p.nTicks++
	return nil
}

// Run blocks, writing one tick every Interval until ctx is cancelled.
func (p *Probe) Run(ctx context.Context) error {
	tk := time.NewTicker(p.Interval)
	defer tk.Stop()
	// Emit one tick immediately so the file is non-empty.
	if err := p.WriteTick(ctx, time.Now()); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-tk.C:
			if err := p.WriteTick(ctx, now); err != nil {
				return err
			}
		}
	}
}

// Close flushes and closes the output file.
func (p *Probe) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	var firstErr error
	if p.gz != nil {
		if err := p.gz.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		p.gz = nil
	}
	if p.file != nil {
		if err := p.file.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		p.file = nil
	}
	return firstErr
}

// NTicks returns the number of ticks written so far (for diagnostics).
func (p *Probe) NTicks() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.nTicks
}
