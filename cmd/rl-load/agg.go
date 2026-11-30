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
	Start time.Time
	SLOMs int

	// LagThreshold returns the lateness bound for one arrival: a request
	// whose actual send time trails its scheduled time by more than this is
	// "behind schedule". Phase 0 (notes/phase0.md #5) fixed the practical
	// bound at one mean inter-arrival (1/rate). When nil the aggregator has
	// no way to measure lag and fails closed: every tick reports
	// ScheduleLagPct = 1 and ScheduleLagMeasured = false, so the judge's
	// INCONCLUSIVE generator-lag gate (Section 8.2) fires instead of
	// silently passing.
	LagThreshold func() time.Duration

	// Pending reports the arrival loop's cursor: the scheduled time of the
	// next arrival it has not dispatched yet, and whether the loop is still
	// running. It lets a tick count arrivals that were due inside the second
	// but never sent at all (a stalled sender), which per-sample lag alone
	// cannot see. Optional.
	Pending func() (cursor time.Time, active bool)

	mu      sync.Mutex
	current *secondBucket

	last    atomic.Pointer[probe.GeneratorTick]
	retries atomic.Int64 // retry attempts in backoff or in flight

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

	ScheduleLagSamples int64 // arrivals dispatched and attributed to this second
	ScheduleLagHits    int64 // of those, sent later than LagThreshold after schedule
	ScheduleBacklog    int64 // arrivals due in this second still unsent at rotation
}

// NewAggregator creates one with the given start time and SLO. lagThreshold
// may be nil, in which case schedule lag is reported as unavailable and
// fails closed (see Aggregator.LagThreshold).
func NewAggregator(start time.Time, sloMs int, lagThreshold func() time.Duration) *Aggregator {
	a := &Aggregator{Start: start, SLOMs: sloMs, LagThreshold: lagThreshold}
	a.current = newSecondBucket(0)
	return a
}

// FixedLagThreshold is a convenience LagThreshold for tests and fixed-rate use.
func FixedLagThreshold(d time.Duration) func() time.Duration {
	return func() time.Duration { return d }
}

func newSecondBucket(tsec int) *secondBucket {
	return &secondBucket{TSec: tsec, Errors: map[string]int64{}, latencies: make([]uint32, 0, 1024)}
}

// RecordOffered is called when a scheduled arrival is actually sent.
// sched is the arrival's scheduled send time, sent the actual send time.
// The sample is attributed to the second of its scheduled time (or the
// current second, if that one has already been published).
func (a *Aggregator) RecordOffered(sched, sent time.Time) {
	var thr time.Duration
	if a.LagThreshold != nil {
		thr = a.LagThreshold()
	}
	a.mu.Lock()
	b := a.bucketFor(sched)
	b.Offered++
	b.ScheduleLagSamples++
	if a.LagThreshold != nil && sent.Sub(sched) > thr {
		b.ScheduleLagHits++
	}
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

// RetryStarted / RetryFinished bracket one retry attempt (attempt > 1):
// started when the retry is decided, finished when that attempt's response
// or error arrives, so the gauge covers backoff waits and in-flight retries.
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
	a.countBacklogLocked(a.current)
	tick := a.bucketToTick(a.current)
	a.last.Store(&tick)
	a.ticks = append(a.ticks, tick)
	a.completed = append(a.completed, a.current)
	a.current = newSecondBucket(a.current.TSec + 1)
}

// countBacklogLocked estimates how many arrivals scheduled inside bucket b
// were still unsent when b is published. If the arrival loop's cursor sits
// inside or before b's second and is already more than one threshold late,
// every arrival between the cursor and the end of the second is late.
func (a *Aggregator) countBacklogLocked(b *secondBucket) {
	if a.Pending == nil || a.LagThreshold == nil {
		return
	}
	cursor, active := a.Pending()
	if !active || cursor.IsZero() {
		return
	}
	bStart := a.Start.Add(time.Duration(b.TSec) * time.Second)
	bEnd := bStart.Add(time.Second)
	if !cursor.Before(bEnd) {
		return
	}
	thr := a.LagThreshold()
	if time.Since(cursor) <= thr {
		return
	}
	from := cursor
	if from.Before(bStart) {
		from = bStart
	}
	n := int64(1)
	if thr > 0 {
		// thr is one mean inter-arrival, so window/thr estimates the count.
		if est := int64(bEnd.Sub(from) / thr); est > n {
			n = est
		}
	}
	b.ScheduleBacklog += n
}

// ScheduleLagFraction returns the fraction of a second's scheduled
// arrivals that were sent late or not at all, and whether it was measurable.
func (a *Aggregator) scheduleLag(b *secondBucket) (float64, bool) {
	if a.LagThreshold == nil {
		return 1, false
	}
	den := b.ScheduleLagSamples + b.ScheduleBacklog
	if den == 0 {
		return 0, true
	}
	return float64(b.ScheduleLagHits+b.ScheduleBacklog) / float64(den), true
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
	lagPct, measured := a.scheduleLag(b)
	goodput := 0.0
	if b.Completed > 0 {
		goodput = float64(b.Goodput) / float64(b.Completed)
	}
	return probe.GeneratorTick{
		OfferedRPS:          float64(b.Offered),
		CompletedRPS:        float64(b.Completed),
		Goodput2xxInSLO:     goodput,
		ErrorsByClass:       errs,
		P50MS:               p50,
		P95MS:               p95,
		P99MS:               p99,
		RetriesInFlight:     int(a.retries.Load()),
		ScheduleLagPct:      lagPct,
		ScheduleLagMeasured: measured,
		ScheduledArrivals:   b.ScheduleLagSamples + b.ScheduleBacklog,
		LateArrivals:        b.ScheduleLagHits + b.ScheduleBacklog,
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
