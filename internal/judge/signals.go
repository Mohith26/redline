package judge

// Signals are the mechanism attribution checks in Section 8.4. A hypothesis
// claims one or more of these; a confirmed verdict is attributed to the
// hypothesis only if at least one named signal appears in the data.
//
// Signal IDs are stable strings; agents emit them verbatim in a Hypothesis.

// Signal names.
const (
	SignalThroughputFallsWithCores = "throughput_falls_with_cores"
	SignalCPUSaturated             = "cpu_saturated"
	SignalRetriesAmplified         = "retries_amplified"
	SignalDepQPSSpikeAfterFlush    = "dep_qps_spike_after_flush"
	SignalQueueUnbounded           = "queue_unbounded"
	SignalPoolExhausted            = "pool_exhausted"
	SignalLockWait                 = "lock_wait"
	SignalLBSinkhole               = "lb_sinkhole"
	SignalBacklogAfterRestart      = "backlog_after_restart"
	SignalGCThrash                 = "gc_thrash"
	SignalWedgedReplicaHealthy     = "wedged_replica_healthy"
	SignalCoreScalingReverses      = "core_scaling_reverses"
)

// KnownSignals is the full allowlist.
var KnownSignals = []string{
	SignalThroughputFallsWithCores,
	SignalCPUSaturated,
	SignalRetriesAmplified,
	SignalDepQPSSpikeAfterFlush,
	SignalQueueUnbounded,
	SignalPoolExhausted,
	SignalLockWait,
	SignalLBSinkhole,
	SignalBacklogAfterRestart,
	SignalGCThrash,
	SignalWedgedReplicaHealthy,
	SignalCoreScalingReverses,
}

// SignalsSeen inspects the timeseries plus optional side-channel data and
// returns a set of observed signals. The caller tells us the hypothesis's
// claimed signals so we can emit any that match. Unclaimed signals are not
// reported; we don't guess at mechanisms.
//
// Side channels are a free-form map so callers can pass (for example) per-tick
// dep QPS, per-tick container CPU, per-tick retries-in-flight.
func SignalsSeen(ts *Timeseries, claimed []string, channels map[string]any) []string {
	out := make([]string, 0, len(claimed))
	claimSet := map[string]bool{}
	for _, c := range claimed {
		claimSet[c] = true
	}
	// Retries amplified: look at RetriesInFly over trigger ticks.
	if claimSet[SignalRetriesAmplified] {
		base := median(retries(ts.Ticks[:min_(len(ts.Ticks), 30)]))
		peak := maxInt(retries(ts.Ticks))
		if base > 0 && float64(peak) > 2*base {
			out = append(out, SignalRetriesAmplified)
		} else if peak > 50 && base == 0 {
			out = append(out, SignalRetriesAmplified)
		}
	}
	// CPU saturated: channels["container_cpu_pct_series"] is []float64 if provided.
	if claimSet[SignalCPUSaturated] {
		if s, ok := channels["container_cpu_pct_series"].([]float64); ok {
			// Define saturated as >95% for >5 seconds.
			cnt := 0
			for _, v := range s {
				if v > 95 {
					cnt++
				}
			}
			if cnt >= 5 {
				out = append(out, SignalCPUSaturated)
			}
		}
	}
	// Dep QPS spike after flush.
	if claimSet[SignalDepQPSSpikeAfterFlush] {
		if s, ok := channels["dep_qps_series"].([]float64); ok {
			if spikeAfterTrigger(s) {
				out = append(out, SignalDepQPSSpikeAfterFlush)
			}
		}
	}
	// Queue unbounded.
	if claimSet[SignalQueueUnbounded] {
		if s, ok := channels["queue_depth_series"].([]float64); ok {
			if monotonicRise(s) {
				out = append(out, SignalQueueUnbounded)
			}
		}
	}
	// Backlog after restart.
	if claimSet[SignalBacklogAfterRestart] {
		if ts.RestartEvents > 0 {
			out = append(out, SignalBacklogAfterRestart)
		}
	}
	// Wedged replica healthy.
	if claimSet[SignalWedgedReplicaHealthy] {
		if _, ok := channels["wedged_replica_200s"]; ok {
			out = append(out, SignalWedgedReplicaHealthy)
		}
	}
	return out
}

// Helpers.

func retries(ts []Tick) []int {
	out := make([]int, len(ts))
	for i, t := range ts {
		out[i] = t.RetriesInFly
	}
	return out
}

func maxInt(a []int) int {
	m := 0
	for _, v := range a {
		if v > m {
			m = v
		}
	}
	return m
}

func median(a []int) float64 {
	if len(a) == 0 {
		return 0
	}
	b := append([]int(nil), a...)
	// insertion sort is fine for n<=30.
	for i := 1; i < len(b); i++ {
		for j := i; j > 0 && b[j-1] > b[j]; j-- {
			b[j-1], b[j] = b[j], b[j-1]
		}
	}
	return float64(b[len(b)/2])
}

func spikeAfterTrigger(s []float64) bool {
	if len(s) < 10 {
		return false
	}
	base := 0.0
	for _, v := range s[:10] {
		base += v
	}
	base /= 10
	peak := 0.0
	for _, v := range s[10:] {
		if v > peak {
			peak = v
		}
	}
	return base > 0 && peak > 3*base
}

func monotonicRise(s []float64) bool {
	if len(s) < 5 {
		return false
	}
	rises := 0
	for i := 1; i < len(s); i++ {
		if s[i] > s[i-1] {
			rises++
		}
	}
	return rises >= len(s)*3/4 && s[len(s)-1] > s[0]*2
}

func min_(a, b int) int {
	if a < b {
		return a
	}
	return b
}
