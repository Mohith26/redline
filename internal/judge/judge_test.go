package judge

import (
	"testing"
)

// Build a synthetic 1Hz timeseries covering baseline/trigger/recovery.
// Layout: 0..30 baseline (g=1.0), 30..60 vulnerable (g=0.95), 60..80 trigger
// (configurable), 80..140 recovery (configurable).
func synth(baseline, trigger, recovery []float64, lag float64) *Timeseries {
	ts := &Timeseries{}
	push := func(start float64, vals []float64) {
		for i, v := range vals {
			ts.Ticks = append(ts.Ticks, Tick{T: start + float64(i), OfferedRPS: 100, CompletedRPS: v * 100, Goodput: v, ErrorRate: 1 - v, P99MS: 100, ScheduleLagPct: lag, ReplicasUp: 6})
		}
	}
	// Baseline: 30 s at 1.0.
	b := make([]float64, 30)
	for i := range b {
		b[i] = 1.0
	}
	push(0, b)
	// Vulnerable: 30 s at 0.95 (not strictly needed for most tests, keeps stable).
	v := make([]float64, 30)
	for i := range v {
		v[i] = 0.95
	}
	push(30, v)
	// Trigger.
	push(60, trigger)
	// Recovery.
	push(60+float64(len(trigger)), recovery)
	_ = baseline // currently unused; we use fixed baseline above.
	return ts
}

func stdProtocol(triggerDur, recoveryDur float64) Protocol {
	return Protocol{WarmupEnd: 0, BaselineEnd: 30, VulnerableEnd: 60, TriggerEnd: 60 + triggerDur, RecoveryEnd: 60 + triggerDur + recoveryDur, LoadMultiplier: 1.0}
}

func TestStable(t *testing.T) {
	tr := make([]float64, 20)
	for i := range tr {
		tr[i] = 0.98
	}
	rec := make([]float64, 60)
	for i := range rec {
		rec[i] = 1.0
	}
	ts := synth(nil, tr, rec, 0)
	v := Classify(ts, stdProtocol(20, 60), DefaultThresholds())
	if v.Class != Stable {
		t.Fatalf("got %s want STABLE: %s", v.Class, v.Reason)
	}
}

func TestDegradedRecovered(t *testing.T) {
	tr := make([]float64, 20)
	for i := range tr {
		tr[i] = 0.7
	}
	rec := make([]float64, 60)
	for i := range rec {
		rec[i] = 1.0
	}
	ts := synth(nil, tr, rec, 0)
	v := Classify(ts, stdProtocol(20, 60), DefaultThresholds())
	if v.Class != DegradedRecovered {
		t.Fatalf("got %s: %s", v.Class, v.Reason)
	}
}

func TestCollapseRecovered(t *testing.T) {
	tr := make([]float64, 20)
	for i := range tr {
		tr[i] = 0.3
	} // deep collapse
	rec := make([]float64, 60)
	for i := range rec {
		rec[i] = 1.0
	}
	ts := synth(nil, tr, rec, 0)
	v := Classify(ts, stdProtocol(20, 60), DefaultThresholds())
	if v.Class != CollapseRecovered {
		t.Fatalf("got %s: %s", v.Class, v.Reason)
	}
}

func TestMetastableStuck(t *testing.T) {
	tr := make([]float64, 20)
	for i := range tr {
		tr[i] = 0.3
	}
	rec := make([]float64, 60)
	for i := range rec {
		rec[i] = 0.2
	} // never recovers
	ts := synth(nil, tr, rec, 0)
	v := Classify(ts, stdProtocol(20, 60), DefaultThresholds())
	if v.Class != MetastableStuck {
		t.Fatalf("got %s: %s", v.Class, v.Reason)
	}
}

func TestMetastableLoadRecoverable(t *testing.T) {
	tr := make([]float64, 20)
	for i := range tr {
		tr[i] = 0.3
	}
	rec := make([]float64, 60)
	for i := range rec {
		rec[i] = 0.2
	} // bad at L
	ts := synth(nil, tr, rec, 0)
	// Append hysteresis probe window with recovered goodput.
	for i := 0; i < 90; i++ {
		ts.Ticks = append(ts.Ticks, Tick{T: 140 + float64(i), Goodput: 1.0, OfferedRPS: 100, CompletedRPS: 100, ReplicasUp: 6})
	}
	p := stdProtocol(20, 60)
	p.HysteresisStart = 140
	p.HysteresisEnd = 230
	v := Classify(ts, p, DefaultThresholds())
	if v.Class != MetastableLoadRecover {
		t.Fatalf("got %s: %s", v.Class, v.Reason)
	}
}

func TestCrashLoop(t *testing.T) {
	tr := make([]float64, 20)
	for i := range tr {
		tr[i] = 0.2
	}
	rec := make([]float64, 60)
	for i := range rec {
		rec[i] = 0.0
	}
	ts := synth(nil, tr, rec, 0)
	ts.RestartEvents = 5
	v := Classify(ts, stdProtocol(20, 60), DefaultThresholds())
	if v.Class != CrashLoop {
		t.Fatalf("got %s", v.Class)
	}
}

func TestInconclusiveNoisyBaseline(t *testing.T) {
	// Highly variable baseline
	ts := &Timeseries{}
	for i := 0; i < 30; i++ {
		g := 0.5 + 0.5*float64(i%2) // oscillates 0.5, 1.0, 0.5, 1.0
		ts.Ticks = append(ts.Ticks, Tick{T: float64(i), Goodput: g})
	}
	tr := make([]float64, 20)
	for i := range tr {
		tr[i] = 1.0
	}
	ts2 := synth(nil, tr, tr, 0)
	ts2.Ticks = append(ts.Ticks, ts2.Ticks[30:]...)
	v := Classify(ts2, stdProtocol(20, 60), DefaultThresholds())
	if v.Class != Inconclusive {
		t.Fatalf("got %s: %s", v.Class, v.Reason)
	}
}

func TestInconclusiveGeneratorLag(t *testing.T) {
	tr := make([]float64, 20)
	for i := range tr {
		tr[i] = 1.0
	}
	ts := synth(nil, tr, tr, 0.05) // 5% lag > 2% threshold
	v := Classify(ts, stdProtocol(20, 60), DefaultThresholds())
	if v.Class != Inconclusive {
		t.Fatalf("got %s: %s", v.Class, v.Reason)
	}
}

func TestSignalsAttributionRetries(t *testing.T) {
	ts := &Timeseries{}
	for i := 0; i < 30; i++ {
		ts.Ticks = append(ts.Ticks, Tick{T: float64(i), Goodput: 1.0, RetriesInFly: 2})
	}
	for i := 0; i < 20; i++ {
		ts.Ticks = append(ts.Ticks, Tick{T: 30 + float64(i), Goodput: 0.3, RetriesInFly: 100})
	}
	seen := SignalsSeen(ts, []string{SignalRetriesAmplified}, nil)
	found := false
	for _, s := range seen {
		if s == SignalRetriesAmplified {
			found = true
		}
	}
	if !found {
		t.Fatalf("retries amplification not detected: %v", seen)
	}
}

func TestKnownSignalsIncludesAll(t *testing.T) {
	if len(KnownSignals) < 10 {
		t.Fatalf("too few signals: %d", len(KnownSignals))
	}
}

func TestLBSinkholeSignal(t *testing.T) {
	mk := func(v float64, n int) []float64 {
		s := make([]float64, n)
		for i := range s {
			s[i] = v
		}
		return s
	}
	ups := []UpstreamSeries{
		{Upstream: "a", Reqs: mk(10, 20), Errs: mk(0, 20)},
		{Upstream: "b", Reqs: mk(10, 20), Errs: mk(0, 20)},
		{Upstream: "c", Reqs: mk(10, 20), Errs: mk(0, 20)},
	}
	in := SignalInput{TS: &Timeseries{Ticks: make([]Tick, 20)}, P: Protocol{WarmupEnd: 2, BaselineEnd: 6, VulnerableEnd: 8, TriggerEnd: 12, RecoveryEnd: 20}, LBUpstreams: ups}
	if r := EvaluateSignals(in, []string{SignalLBSinkhole}); r[0].Seen {
		t.Fatalf("even spread reported as sinkhole: %+v", r)
	}
	for i := 9; i < 14; i++ {
		ups[0].Reqs[i], ups[0].Errs[i] = 80, 78
	}
	if r := EvaluateSignals(in, []string{SignalLBSinkhole}); !r[0].Seen {
		t.Fatalf("sinkhole not seen: %+v", r)
	}
	for i := 9; i < 14; i++ {
		ups[0].Errs[i] = 0 // draws traffic but serves it: not a sinkhole
	}
	if r := EvaluateSignals(in, []string{SignalLBSinkhole}); r[0].Seen {
		t.Fatalf("healthy hot upstream reported as sinkhole: %+v", r)
	}
}

func TestLockWaitSignal(t *testing.T) {
	n := 40
	ticks := make([]Tick, n)
	for i := range ticks {
		ticks[i] = Tick{T: float64(i), OfferedRPS: 100, CompletedRPS: 100, P99MS: 20}
		if i >= 20 {
			ticks[i].CompletedRPS, ticks[i].P99MS = 60, 900
		}
	}
	cpu := make([]float64, n)
	for i := range cpu {
		cpu[i] = 30 // 30% of one core
	}
	in := SignalInput{TS: &Timeseries{Ticks: ticks}, P: Protocol{WarmupEnd: 5, BaselineEnd: 15, VulnerableEnd: 20, TriggerEnd: 30, RecoveryEnd: 40},
		Containers: []ContainerSeries{{Service: "api", Entry: true, CPUPct: cpu, CPULimitCores: 1}}}
	if r := EvaluateSignals(in, []string{SignalLockWait}); !r[0].Seen {
		t.Fatalf("lock wait not seen: %+v", r)
	}
	for i := range cpu {
		cpu[i] = 98 // CPU-bound: not a wait
	}
	if r := EvaluateSignals(in, []string{SignalLockWait}); r[0].Seen {
		t.Fatalf("CPU-bound ceiling reported as lock wait: %+v", r)
	}
}

func TestDelayedCollapseIsNotStable(t *testing.T) {
	var ticks []Tick
	for i := 0; i < 60; i++ {
		g := 1.0
		if i >= 40 { // collapses after the trigger window ends at 30
			g = 0
		}
		ticks = append(ticks, Tick{T: float64(i), OfferedRPS: 100, CompletedRPS: 100 * g, Goodput: g})
	}
	p := Protocol{WarmupEnd: 5, BaselineEnd: 15, VulnerableEnd: 20, TriggerEnd: 30, RecoveryEnd: 60, RecoveryTailS: 10}
	v := Classify(&Timeseries{Ticks: ticks}, p, DefaultThresholds())
	if v.Class == Stable || !IsMetastable(v.Class) {
		t.Fatalf("delayed collapse classified %s", v.Class)
	}
}
