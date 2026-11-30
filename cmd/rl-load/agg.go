package main

import (
	"math"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Mohith26/redline/internal/probe"
)

// Aggregator buckets per-request outcomes into per-second slots.
//
// Thread model: each in-flight request worker calls RecordOffered at launch,
// RecordCompleted at finish, and RetryStarted/RetryFinished around retry
// backoff sleeps. A background ticker rotates the "current second" bucket
// and publishes a GeneratorTick for probe.
type Aggregator struct {
	Start    time.Time
	SLOMs    int
	SchedLag ScheduleLagRecorder

	mu      sync.Mutex
	current *secondBucket

	last     atomic.Pointer[probe.GeneratorTick]
	retries  atomic.Int64 // in-flight retries (currently sleeping between attempts)

	// published is a map of t_sec to the finished bucket; mainly for debug.
	completed []*secondBucket

	ticks []probe.GeneratorTick
}

// secondBucket holds one second of raw metrics; percentiles are computed on rotate.
type secondBucket struct {
	TSec int

	Offered   int64
	Completed int64
	Goodput   int64 // 2xx within SLO

	Errors map[string]int64

	// latencies in microseconds; collected only for completed requests.
	latencies []uint32

	ScheduleLagSamples int64
	ScheduleLagHits    int64 // samples where lag > threshold
}

// ScheduleLagRecorder reports per-second schedule lag as a fraction (0..1).
type ScheduleLagRecorder interface {
	ScheduleLagPct() float64
	Reset()
}

// AlwaysZero is a stub ScheduleLagRecorder.
type AlwaysZero struct{}

// ScheduleLagPct returns 0.
func (AlwaysZero) ScheduleLagPct() float64 { return 0 }

// Reset is a no-op.
func (AlwaysZero) Reset() {}

// NewAggregator creates one with the given start time and SLO.
func NewAggregator(start time.Time, sloMs int, lag ScheduleLagRecorder) *Aggregator {
	a := &Aggregator{Start: start, SLOMs: sloMs, SchedLag: lag}
	if a.SchedLag == nil {
		a.SchedLag = AlwaysZero{}
	}
	a.current = newSecondBucket(0)
	return a
}

func newSecondBucket(tsec int) *secondBucket {
	return &secondBucket{TSec: tsec, Errors: map[string]int64{}, latencies: make([]uint32, 0, 1024)}
}

// RecordOffered is called when a new request is scheduled.
func (a *Aggregator) RecordOffered(at time.Time) {
	a.mu.Lock()
	b := a.bucketFor(at)
	b.Offered++
	a.mu.Unlock()
}

// RecordCompleted is called when a request finishes (success or terminal failure).
func (a *Aggregator) RecordCompleted(at time.Time, latencyMS float64, status int, errClass string) {
	a.mu.Lock()
	b := a.bucketFor(at)
	b.Completed++
	if status >= 200 && status < 300 && latencyMS <= float64(a.SLOMs) {
		b.Goodput++
	}
	if errClass != "" {
		b.Errors[errClass]++
	}
	if latencyMS >= 0 {
		us := latencyMS * 1000
		if us > math.MaxUint32 {
			us = math.MaxUint32
		}
		b.latencies = append(b.latencies, uint32(us))
	}
	a.mu.Unlock()
}

// RetryStarted / RetryFinished track currently-sleeping retries.
func (a *Aggregator) RetryStarted()  { a.retries.Add(1) }
func (a *Aggregator) RetryFinished() { a.retries.Add(-1) }

// bucketFor returns the current bucket, rotating if at is in a new second.
// Must be called with a.mu held.
func (a *Aggregator) bucketFor(at time.Time) *secondBucket {
	tsec := int(at.Sub(a.Start) / time.Second)
	if tsec < 0 {
		tsec = 0
	}
	for a.current.TSec < tsec {
		a.rotateLocked()
	}
	return a.current
}

// Rotate rotates buckets to tsec >= current+1 even if no requests happened.
func (a *Aggregator) Rotate(now time.Time) {
	a.mu.Lock()
	tsec := int(now.Sub(a.Start) / time.Second)
	for a.current.TSec < tsec {
		a.rotateLocked()
	}
	a.mu.Unlock()
}

// rotateLocked publishes the current bucket and advances to the next.
func (a *Aggregator) rotateLocked() {
	// publish current
	tick := a.bucketToTick(a.current)
	a.last.Store(&tick)
	a.ticks = append(a.ticks, tick)
	a.completed = append(a.completed, a.current)
	// reset lag recorder for next second
	a.SchedLag.Reset()
	// advance
	next := newSecondBucket(a.current.TSec + 1)
	a.current = next
}

// bucketToTick computes a probe.GeneratorTick snapshot from a bucket.
func (a *Aggregator) bucketToTick(b *secondBucket) probe.GeneratorTick {
	errs := make(map[string]int, len(b.Errors))
	for k, v := range b.Errors {
		errs[k] = int(v)
	}
	var p50, p95, p99 float64
	if len(b.latencies) > 0 {
		s := make([]uint32, len(b.latencies))
		copy(s, b.latencies)
		sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
		p50 = float64(s[percentileIdx(len(s), 0.50)]) / 1000.0
		p95 = float64(s[percentileIdx(len(s), 0.95)]) / 1000.0
		p99 = float64(s[percentileIdx(len(s), 0.99)]) / 1000.0
	}
	goodput := 0.0
	if b.Completed > 0 {
		goodput = float64(b.Goodput) / float64(b.Completed)
	}
	return probe.GeneratorTick{
		OfferedRPS:      float64(b.Offered),
		CompletedRPS:    float64(b.Completed),
		Goodput2xxInSLO: goodput,
		ErrorsByClass:   errs,
		P50MS:           p50,
		P95MS:           p95,
		P99MS:           p99,
		RetriesInFlight: int(a.retries.Load()),
		ScheduleLagPct:  a.SchedLag.ScheduleLagPct(),
	}
}

func percentileIdx(n int, p float64) int {
	if n == 0 {
		return 0
	}
	idx := int(math.Ceil(p*float64(n))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= n {
		idx = n - 1
	}
	return idx
}

// CurrentTick returns the latest published tick (nil if none yet).
// Satisfies probe.GeneratorSource.
func (a *Aggregator) CurrentTick() *probe.GeneratorTick {
	return a.last.Load()
}

// AllTicks returns a snapshot of all published ticks (for final summary output).
func (a *Aggregator) AllTicks() []probe.GeneratorTick {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]probe.GeneratorTick, len(a.ticks))
	copy(out, a.ticks)
	return out
}
