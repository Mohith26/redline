package judge

import "testing"

func attrTS() (*Timeseries, Protocol) {
	ts := &Timeseries{}
	for i := 0; i < 60; i++ {
		t := Tick{T: float64(i), OfferedRPS: 50, Goodput: 1, P50MS: 20, P99MS: 30, RetriesInFly: 0}
		if i >= 20 {
			t.Goodput = 0.1
			t.RetriesInFly = 40
			t.P99MS = 900
			t.P50MS = 400
		}
		ts.Ticks = append(ts.Ticks, t)
	}
	return ts, Protocol{WarmupEnd: 5, BaselineEnd: 20, VulnerableEnd: 20, TriggerEnd: 30, RecoveryEnd: 60}
}

func TestEvaluateSignalsRetries(t *testing.T) {
	ts, p := attrTS()
	rs := EvaluateSignals(SignalInput{TS: ts, P: p, G0: 1}, []string{SignalRetriesAmplified, SignalLBSinkhole})
	if !rs[0].Seen || rs[1].Seen {
		t.Fatalf("got %+v", rs)
	}
}

func TestEvaluateSignalsPoolExhaustedNeedsIdleCPU(t *testing.T) {
	ts, p := attrTS()
	cpu := make([]float64, 60)
	for i := range cpu {
		cpu[i] = 10
	}
	in := SignalInput{TS: ts, P: p, G0: 1, Containers: []ContainerSeries{{Service: "api", Entry: true, CPUPct: cpu, CPULimitCores: 2}}}
	if rs := EvaluateSignals(in, []string{SignalPoolExhausted}); !rs[0].Seen {
		t.Fatalf("idle CPU + p99 blowup should be pool_exhausted: %+v", rs)
	}
	for i := range cpu {
		cpu[i] = 199
	}
	if rs := EvaluateSignals(in, []string{SignalPoolExhausted}); rs[0].Seen {
		t.Fatalf("busy CPU must not be pool_exhausted: %+v", rs)
	}
	if rs := EvaluateSignals(in, []string{SignalCPUSaturated}); !rs[0].Seen {
		t.Fatalf("expected cpu_saturated: %+v", rs)
	}
}

func TestEvaluateSignalsNoClaimNoCredit(t *testing.T) {
	ts, p := attrTS()
	if rs := EvaluateSignals(SignalInput{TS: ts, P: p}, nil); AnySeen(rs) {
		t.Fatal("no claimed signals must never be seen")
	}
}
