// Package fixer holds the Section 13.5 acceptance rule for a proposed fix.
// The engine (cmd/redline fix.go and trace.go) applies the Fixer agent's
// edits to the investigation's worktree, rebuilds, reruns the confirming
// experiment and the baseline window, and re-traces the most sensitive
// lever; Decide turns those measurements into ACCEPTED or REJECTED with the
// reason.
package fixer

import "fmt"

// Limits are the Section 13.5 thresholds.
type Limits struct {
	MaxGoodputRegression float64 // 0.02: baseline goodput may drop at most 2%
	MaxP99Regression     float64 // 0.10: baseline p99 may rise at most 10%
}

// DefaultLimits returns the Section 13.5 values.
func DefaultLimits() Limits { return Limits{MaxGoodputRegression: 0.02, MaxP99Regression: 0.10} }

// Evidence is what VERIFY measured.
type Evidence struct {
	BadRepeats     int     // bad verdicts among the repeats of the confirming experiment after the fix
	Repeats        int     // repeats run
	BeforeGoodput  float64 // baseline goodput of the unfixed service
	AfterGoodput   float64
	BeforeP99MS    float64
	AfterP99MS     float64
	EdgeMeasured   bool    // a re-trace ran
	EdgeBefore     float64 // traced edge on the most sensitive lever before the fix
	EdgeAfterLower float64 // the fixed service is not bad at least up to this value
	EdgeStep       float64 // one trace step on that lever
}

// Decide applies Section 13.5: accept only if the bad verdict occurs in 0 of
// the repeats, baseline goodput is within 2% and baseline p99 within 10% of
// the unfixed version (improvements never count against a fix), and the edge
// moved toward harsher conditions by at least one step.
func Decide(e Evidence, l Limits) (bool, string) {
	if e.BadRepeats > 0 {
		return false, fmt.Sprintf("bad verdict still in %d of %d repeats", e.BadRepeats, e.Repeats)
	}
	if e.Repeats < 3 {
		return false, fmt.Sprintf("only %d of 3 verify repeats ran", e.Repeats)
	}
	if g := regression(e.BeforeGoodput, e.AfterGoodput); g > l.MaxGoodputRegression {
		return false, fmt.Sprintf("baseline goodput regressed by %.1f%% (limit %.0f%%)", g*100, l.MaxGoodputRegression*100)
	}
	if p := regression(e.AfterP99MS, e.BeforeP99MS); p > l.MaxP99Regression {
		return false, fmt.Sprintf("baseline p99 regressed by %.1f%% (limit %.0f%%)", p*100, l.MaxP99Regression*100)
	}
	if !e.EdgeMeasured {
		return false, "edge not re-traced"
	}
	if e.EdgeAfterLower < e.EdgeBefore+e.EdgeStep-1e-9 {
		return false, fmt.Sprintf("edge did not move by one step toward harsher conditions (before %.2f, after >= %.2f, step %.2f)", e.EdgeBefore, e.EdgeAfterLower, e.EdgeStep)
	}
	return true, fmt.Sprintf("0 of %d bad after fix; baseline goodput %+.1f%%, p99 %+.1f%%; edge now >= %.2f (was %.2f)",
		e.Repeats, pct(e.BeforeGoodput, e.AfterGoodput), pct(e.BeforeP99MS, e.AfterP99MS), e.EdgeAfterLower, e.EdgeBefore)
}

// regression is the relative amount by which `worse` exceeds `ref`'s good
// direction: (ref - got)/ref for goodput (call as regression(before, after)),
// (after - before)/before for latency (call as regression(after, before)).
// Never negative.
func regression(ref, got float64) float64 {
	if ref <= 0 {
		return 0
	}
	r := (ref - got) / ref
	if r < 0 {
		return 0
	}
	return r
}

func pct(before, after float64) float64 {
	if before == 0 {
		return 0
	}
	return (after - before) / before * 100
}
