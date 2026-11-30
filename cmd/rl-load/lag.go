package main

import (
	"sync"
	"sync/atomic"
	"time"
)

// LagCounter keeps whole-run lag statistics (mean, peak) for the final
// summary and supplies the per-arrival lateness threshold. Per-tick lag
// fractions are computed by the Aggregator. It is based on a configurable per-sample
// threshold. For each sample it compares the delay to the threshold (which
// may be a function of the current target rate) and increments either the
// total or the hit counter.
//
// The spec defines schedule_lag as the fraction of arrivals that fell behind
// schedule by more than some bound. We use the practical definition from
// Phase 0: "delay > one mean interarrival" (lag_frac_1interval). That is,
// we consider a request late if its start lagged its scheduled time by more
// than the current mean interarrival (1/rate).
type LagCounter struct {
	total atomic.Int64
	hits  atomic.Int64

	// MeanInterarrivalFn returns the threshold at the time of Observe.
	MeanInterarrivalFn func() time.Duration

	// Mean of absolute lag over the window, computed on ScheduleLagPct call.
	mu      sync.Mutex
	sumLag  time.Duration
	nSample int64
	peak    time.Duration
}

// NewLagCounter returns a LagCounter.
func NewLagCounter(meanIntervalFn func() time.Duration) *LagCounter {
	return &LagCounter{MeanInterarrivalFn: meanIntervalFn}
}

// Observe records one scheduling delay sample.
func (c *LagCounter) Observe(delay time.Duration) {
	c.total.Add(1)
	threshold := time.Microsecond
	if c.MeanInterarrivalFn != nil {
		threshold = c.MeanInterarrivalFn()
	}
	if delay > threshold {
		c.hits.Add(1)
	}
	c.mu.Lock()
	c.sumLag += delay
	c.nSample++
	if delay > c.peak {
		c.peak = delay
	}
	c.mu.Unlock()
}

// MeanAbsLag returns the mean absolute delay (debug).
func (c *LagCounter) MeanAbsLag() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.nSample == 0 {
		return 0
	}
	return time.Duration(int64(c.sumLag) / c.nSample)
}

// Peak returns the worst delay observed (debug).
func (c *LagCounter) Peak() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peak
}

// Reset zeros the window.
func (c *LagCounter) Reset() {
	c.total.Store(0)
	c.hits.Store(0)
	c.mu.Lock()
	c.sumLag = 0
	c.nSample = 0
	c.peak = 0
	c.mu.Unlock()
}
