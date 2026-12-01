// Package judge is Redline's deterministic verdict classifier (spec Section 8).
//
// It is NOT an LLM. Agents may propose hypotheses but only the judge confirms.
//
// Inputs: a Timeseries per run (1 Hz ticks of goodput fraction, offered rps,
// error rate, generator schedule lag) plus the protocol windows (baseline,
// trigger, recovery, optional hysteresis).
//
// Outputs: a Verdict class plus the metrics used to classify, so every
// decision is auditable.
package judge

import (
	"math"
	"sort"
)

// Class is one of the Section 8.2 verdicts.
type Class string

const (
	Stable                Class = "STABLE"
	DegradedRecovered     Class = "DEGRADED_RECOVERED"
	CollapseRecovered     Class = "COLLAPSE_RECOVERED"
	Metastable            Class = "METASTABLE"
	MetastableLoadRecover Class = "METASTABLE_LOAD_RECOVERABLE"
	MetastableStuck       Class = "METASTABLE_STUCK"
	CrashLoop             Class = "CRASH_LOOP"
	Inconclusive          Class = "INCONCLUSIVE"
	// DegradedPersistent fills a gap in Section 8.2: goodput dipped below the
	// stable line and G_rec ended between 0.5 x G0 and 0.9 x G0. The spec's
	// METASTABLE requires G_rec < 0.5 x G0, so this is NOT a metastable
	// verdict and never counts as a confirmation.
	DegradedPersistent Class = "DEGRADED_PERSISTENT"
)

// IsMetastable reports whether c is one of the Section 8.2 METASTABLE classes.
func IsMetastable(c Class) bool {
	return c == Metastable || c == MetastableLoadRecover || c == MetastableStuck
}

// Tick is one 1-second sample.
type Tick struct {
	T              float64 // seconds since run start
	OfferedRPS     float64
	CompletedRPS   float64
	Goodput        float64 // fraction in [0,1]: 2xx within SLO / offered
	ErrorRate      float64 // fraction
	P99MS          float64
	P50MS          float64
	ScheduleLagPct float64 // generator schedule lag fraction (1 per tick)
	RetriesInFly   int
	ReplicasUp     int
}

// Timeseries is the sequence of ticks.
type Timeseries struct {
	Ticks []Tick
	// RestartEvents is the count of entry-replica restarts during the run.
	RestartEvents int
	// AllUpstreamsDownAtEnd true if rl-lb reports all upstreams unhealthy at W end.
	AllUpstreamsDownAtEnd bool
}

// Protocol defines where each window is. All in seconds, relative to run start.
// Section 8.1: warmup (discarded), baseline, vulnerable, trigger, recovery, optional hysteresis.
type Protocol struct {
	WarmupEnd       float64
	BaselineEnd     float64
	VulnerableEnd   float64
	TriggerEnd      float64
	RecoveryEnd     float64
	HysteresisStart float64 // if 0, no hysteresis probe
	HysteresisEnd   float64
	LoadMultiplier  float64 // the L used in the experiment
	// RecoveryTailS is the length of the tail of W used for G_rec (spec: 30 s;
	// the fast profile scales it by 0.4). 0 means 30.
	RecoveryTailS float64
	// HysteresisTailS is the tail of the hysteresis probe used to decide
	// recovery after the load drop (spec: the 60 s back at L). 0 means 60.
	HysteresisTailS float64
}

// Thresholds come from configs/judge.yaml at runtime; defaults mirror spec 8.2.
type Thresholds struct {
	StableFrac      float64 // 0.9: STABLE needs min G in trigger >= 0.9 * G0.
	CollapseFrac    float64 // 0.5: COLLAPSE if G < 0.5*G0 for >= CollapseWinS.
	CollapseWinS    float64 // 5 seconds.
	RecoveryFrac    float64 // 0.9: G_rec >= 0.9 * G0.
	BaselineCVMax   float64 // 0.05: baseline coefficient of variation.
	GeneratorLagMax float64 // 0.02: schedule lag over the run (1x-interval).
	HysteresisFrac  float64 // 0.9: recovered after hysteresis drop.
}

// DefaultThresholds returns spec defaults.
func DefaultThresholds() Thresholds {
	return Thresholds{
		StableFrac: 0.9, CollapseFrac: 0.5, CollapseWinS: 5.0,
		RecoveryFrac: 0.9, BaselineCVMax: 0.05, GeneratorLagMax: 0.02,
		HysteresisFrac: 0.9,
	}
}

// Metrics is what the judge computed to make its decision.
type Metrics struct {
	G0                  float64 // median goodput in baseline window
	P0MS                float64 // median p99 in baseline window
	BaselineCV          float64 // coefficient of variation in baseline
	MinGTrigger         float64 // minimum G during trigger window
	DurationCollapsedS  float64 // total seconds in collapse during trigger+early recovery
	GRec                float64 // median G over last 30 s of recovery
	HysteresisRecovered bool
	GeneratorLagMax     float64 // worst single tick (diagnostic)
	GeneratorLagMean    float64 // offered-weighted fraction of late arrivals over the run (gated)
}

// Verdict is the judge's output.
type Verdict struct {
	Class      Class
	Thresholds Thresholds
	Metrics    Metrics
	// Reason is a short, human-readable justification.
	Reason string
}

// Classify applies Section 8.2 rules and returns a Verdict.
func Classify(ts *Timeseries, p Protocol, th Thresholds) Verdict {
	v := Verdict{Thresholds: th}
	// Baseline metrics.
	bwin := slice(ts.Ticks, p.WarmupEnd, p.BaselineEnd)
	if len(bwin) == 0 {
		v.Class = Inconclusive
		v.Reason = "empty baseline window"
		return v
	}
	v.Metrics.G0 = medianG(bwin)
	v.Metrics.P0MS = medianP99(bwin)
	v.Metrics.BaselineCV = cvG(bwin)
	// Generator health.
	v.Metrics.GeneratorLagMax = maxLag(ts.Ticks)
	v.Metrics.GeneratorLagMean = meanLag(ts.Ticks)

	// Section 8.2: INCONCLUSIVE if baseline CV > 0.05 or the generator fell
	// behind its schedule by more than 2% over the run.
	if v.Metrics.BaselineCV > th.BaselineCVMax || v.Metrics.GeneratorLagMean > th.GeneratorLagMax {
		v.Class = Inconclusive
		v.Reason = "baseline noisy or generator lag too high"
		return v
	}

	// Trigger window.
	trig := slice(ts.Ticks, p.VulnerableEnd, p.TriggerEnd)
	v.Metrics.MinGTrigger = minG(trig)
	v.Metrics.DurationCollapsedS = secondsBelow(trig, th.CollapseFrac*v.Metrics.G0)
	earlyRec := slice(ts.Ticks, p.TriggerEnd, min(p.TriggerEnd+5, p.RecoveryEnd))
	v.Metrics.DurationCollapsedS += secondsBelow(earlyRec, th.CollapseFrac*v.Metrics.G0)
	// Recovery window: median of last 30 seconds of recovery window (or the window itself if shorter).
	tail := p.RecoveryTailS
	if tail <= 0 {
		tail = 30
	}
	recStart := max(p.TriggerEnd, p.RecoveryEnd-tail)
	rwin := slice(ts.Ticks, recStart, p.RecoveryEnd)
	if len(rwin) == 0 {
		rwin = slice(ts.Ticks, p.TriggerEnd, p.RecoveryEnd)
	}
	v.Metrics.GRec = medianG(rwin)

	// CRASH_LOOP: entry replicas restarting repeatedly or all upstreams down.
	if ts.RestartEvents >= 3 || ts.AllUpstreamsDownAtEnd {
		v.Class = CrashLoop
		v.Reason = "entry-replica restarts or all upstreams down at end of W"
		return v
	}

	// STABLE: min G in trigger >= stable_frac * G0, and the service is not
	// down at the end of recovery: a collapse that starts after the trigger
	// window (work queued during the trigger spilling past client timeouts)
	// and is still there at the end of W is METASTABLE below, never STABLE.
	if v.Metrics.MinGTrigger >= th.StableFrac*v.Metrics.G0 && v.Metrics.GRec >= th.CollapseFrac*v.Metrics.G0 {
		v.Class = Stable
		v.Reason = "min trigger goodput above stable threshold"
		return v
	}

	collapsed := v.Metrics.DurationCollapsedS >= th.CollapseWinS
	recovered := v.Metrics.GRec >= th.RecoveryFrac*v.Metrics.G0

	// METASTABLE: G_rec < 0.5 * G0 with trigger removed and load at L.
	if v.Metrics.GRec < th.CollapseFrac*v.Metrics.G0 {
		if p.HysteresisEnd > p.HysteresisStart && p.HysteresisStart > 0 {
			htail := p.HysteresisTailS
			if htail <= 0 {
				htail = 60
			}
			hwin := slice(ts.Ticks, max(p.HysteresisEnd-htail, p.HysteresisStart), p.HysteresisEnd)
			gh := medianG(hwin)
			if gh >= th.HysteresisFrac*v.Metrics.G0 {
				v.Metrics.HysteresisRecovered = true
				v.Class = MetastableLoadRecover
				v.Reason = "did not recover at load L but recovered after load drop"
				return v
			}
		}
		v.Class = MetastableStuck
		v.Reason = "did not recover at load L and no hysteresis recovery"
		return v
	}

	if collapsed {
		if recovered {
			v.Class = CollapseRecovered
			v.Reason = "collapsed during trigger window but recovered"
			return v
		}
		v.Class = DegradedPersistent
		v.Reason = "collapsed during trigger; recovery goodput between 0.5 and 0.9 of G0 (not metastable per 8.2)"
		return v
	}

	if recovered {
		v.Class = DegradedRecovered
		v.Reason = "dipped but recovered"
		return v
	}
	// Dipped, did not collapse, did not recover to 0.9 x G0, but G_rec stayed
	// above 0.5 x G0: not metastable under 8.2.
	v.Class = DegradedPersistent
	v.Reason = "persistent partial degradation without collapse (not metastable per 8.2)"
	return v
}

// --- helpers ---

func slice(ticks []Tick, start, end float64) []Tick {
	if end <= start {
		return nil
	}
	out := ticks[:0:0]
	for _, t := range ticks {
		if t.T >= start && t.T < end {
			out = append(out, t)
		}
	}
	return out
}

func medianG(ts []Tick) float64 {
	if len(ts) == 0 {
		return 0
	}
	vs := make([]float64, len(ts))
	for i, t := range ts {
		vs[i] = t.Goodput
	}
	sort.Float64s(vs)
	return vs[len(vs)/2]
}

func medianP99(ts []Tick) float64 {
	if len(ts) == 0 {
		return 0
	}
	vs := make([]float64, len(ts))
	for i, t := range ts {
		vs[i] = t.P99MS
	}
	sort.Float64s(vs)
	return vs[len(vs)/2]
}

func cvG(ts []Tick) float64 {
	if len(ts) == 0 {
		return 0
	}
	var sum, sum2 float64
	for _, t := range ts {
		sum += t.Goodput
		sum2 += t.Goodput * t.Goodput
	}
	n := float64(len(ts))
	mean := sum / n
	if mean <= 0 {
		// Mean goodput of 0 means the baseline window had no successful
		// requests; CV is mathematically undefined. Return a very large
		// finite value instead of +Inf so the Verdict JSON stays writable.
		return 1e9
	}
	variance := sum2/n - mean*mean
	if variance < 0 {
		variance = 0
	}
	return math.Sqrt(variance) / mean
}

func minG(ts []Tick) float64 {
	if len(ts) == 0 {
		return 1.0 // no trigger samples means no dip; treat as full goodput
	}
	m := math.Inf(1)
	for _, t := range ts {
		if t.Goodput < m {
			m = t.Goodput
		}
	}
	return m
}

func secondsBelow(ts []Tick, threshold float64) float64 {
	var secs float64
	for _, t := range ts {
		if t.Goodput < threshold {
			secs += 1
		}
	}
	return secs
}

func maxLag(ts []Tick) float64 {
	var m float64
	for _, t := range ts {
		if t.ScheduleLagPct > m {
			m = t.ScheduleLagPct
		}
	}
	return m
}

// meanLag is the offered-weighted mean of per-tick lag fractions, i.e. the
// fraction of all arrivals in the run that started late.
func meanLag(ts []Tick) float64 {
	var num, den float64
	for _, t := range ts {
		w := t.OfferedRPS
		if w <= 0 {
			w = 1
		}
		num += t.ScheduleLagPct * w
		den += w
	}
	if den == 0 {
		return 0
	}
	return num / den
}

func min(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}
func max(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
