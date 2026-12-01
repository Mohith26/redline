package judge

import (
	"fmt"
	"sort"
)

// Section 8.4 mechanism attribution. EvaluateSignals checks each signal a
// hypothesis claims against the measured data of one run and says, for every
// claimed signal, whether it appeared and why. The rules are fixed and
// documented here; nothing depends on the target.
//
//   retries_amplified       client retries in flight (rl-load) over trigger and
//                           recovery peak above 2x the baseline median (or at
//                           least max(3, 5% of offered RPS) when baseline is 0).
//   cpu_saturated           some container's CPU is >= 95% of its CPU limit for
//                           >= 5 s during trigger or recovery.
//   dep_qps_spike_after_flush
//                           without toxiproxy there is no per-edge QPS, so the
//                           proxy is dependency CPU: a non-entry container's CPU
//                           in the trigger window or the 10 s after it peaks
//                           above 3x its baseline median (baseline >= 0.5%).
//   queue_unbounded         memory of the entry or of a dependency grows to
//                           >= 1.5x its baseline median
//                           by the end of recovery, or p50 latency in the last
//                           third of recovery is >= 3x baseline and >= 2x the
//                           first third (work keeps aging in a queue).
//   pool_exhausted          p99 during trigger >= 5x baseline p99 while the
//                           entry container's median CPU stays below 50% of
//                           its limit (requests wait, they do not work).
//   lock_wait               requests queue on a shared resource the entry
//                           holds while it waits (a lock held across I/O, a
//                           semaphore, a tiny pool): during trigger and
//                           recovery the fleet completes at most 80% of the
//                           offered load and p99 is >= 5x baseline while the
//                           entry tier's median CPU stays below 50% of its
//                           limit (a throughput ceiling that is not CPU).
//                           pool_exhausted and lock_wait describe the same
//                           measurable shape; either name is accepted for
//                           either mechanism.
//   backlog_after_restart   a restart lever fired in the trigger window and
//                           goodput fell below 0.5 x G0 after it.
//   gc_thrash               entry memory >= 90% of its limit while its CPU is
//                           >= 80% of its limit for >= 3 s.
//   throughput_falls_with_cores / core_scaling_reverses
//                           needs a cores comparison (CoresGoodput): goodput at
//                           the highest core count is lower than at a lower one.
//   lb_sinkhole             needs rl-lb per-upstream counters (LBUpstreams):
//                           for >= 3 s during trigger or recovery, one
//                           upstream draws >= 50% of the balancer's requests
//                           and >= 2x its fair share (1/N), with >= 10
//                           requests that second, and answers >= 50% of
//                           them with errors (5xx or transport errors).
//   wedged_replica_healthy  needs a per-replica health probe; never reported
//                           seen (no rule in this version).

// ContainerSeries is per-second docker stats for one container, aligned to
// the run's tick index (index i is second i of the run).
type ContainerSeries struct {
	Service       string
	Entry         bool
	CPUPct        []float64 // docker stats CPU% (100 = one core)
	MemBytes      []float64
	MemLimitBytes float64
	CPULimitCores float64
}

// SignalInput is everything the attribution rules can look at for one run.
type SignalInput struct {
	TS             *Timeseries
	P              Protocol
	G0             float64
	Containers     []ContainerSeries
	RestartApplied bool
	// CoresGoodput maps a core count to the median goodput measured at the
	// same load (optional; only filled when the experiment compared cores).
	CoresGoodput map[int]float64
	// LBUpstreams is per-second rl-lb traffic per upstream, aligned to tick
	// indexes (optional; only in fleets behind rl-lb).
	LBUpstreams []UpstreamSeries
}

// UpstreamSeries is the per-second request and error count rl-lb recorded
// for one upstream.
type UpstreamSeries struct {
	Upstream string    `json:"upstream"`
	Reqs     []float64 `json:"reqs"`
	Errs     []float64 `json:"errs"`
}

// SignalResult is one claimed signal and whether it showed up.
type SignalResult struct {
	Signal string `json:"signal"`
	Seen   bool   `json:"seen"`
	Detail string `json:"detail"`
}

// EvaluateSignals returns one result per claimed signal, in claim order.
func EvaluateSignals(in SignalInput, claimed []string) []SignalResult {
	out := make([]SignalResult, 0, len(claimed))
	for _, c := range claimed {
		seen, detail := evalOne(in, c)
		out = append(out, SignalResult{Signal: c, Seen: seen, Detail: detail})
	}
	return out
}

// AnySeen is true if at least one result was seen.
func AnySeen(rs []SignalResult) bool {
	for _, r := range rs {
		if r.Seen {
			return true
		}
	}
	return false
}

func evalOne(in SignalInput, sig string) (bool, string) {
	ts := in.TS
	if ts == nil {
		return false, "no timeseries"
	}
	base := slice(ts.Ticks, in.P.WarmupEnd, in.P.BaselineEnd)
	after := slice(ts.Ticks, in.P.VulnerableEnd, in.P.RecoveryEnd)
	trig := slice(ts.Ticks, in.P.VulnerableEnd, in.P.TriggerEnd)
	rec := slice(ts.Ticks, in.P.TriggerEnd, in.P.RecoveryEnd)
	bi, ti, ri := int(in.P.WarmupEnd), int(in.P.VulnerableEnd), int(in.P.TriggerEnd)
	be, re := int(in.P.BaselineEnd), int(in.P.RecoveryEnd)
	switch sig {
	case SignalRetriesAmplified:
		b := medianF(fieldRetries(base))
		pk := maxF(fieldRetries(after))
		off := medianF(fieldOffered(base))
		if b > 0 && pk > 2*b {
			return true, fmt.Sprintf("retries in flight peak %.0f vs baseline median %.0f", pk, b)
		}
		floor := 3.0
		if 0.05*off > floor {
			floor = 0.05 * off
		}
		if b == 0 && pk >= floor {
			return true, fmt.Sprintf("retries in flight peak %.0f from baseline 0", pk)
		}
		return false, fmt.Sprintf("retries in flight peak %.0f vs baseline median %.0f", pk, b)
	case SignalCPUSaturated:
		for _, c := range in.Containers {
			if c.CPULimitCores <= 0 {
				continue
			}
			lim := 0.95 * 100 * c.CPULimitCores
			n := 0
			for _, v := range window(c.CPUPct, ti, re) {
				if v >= lim {
					n++
				}
			}
			if n >= 5 {
				return true, fmt.Sprintf("%s CPU >= 95%% of %.1f cores for %d s", c.Service, c.CPULimitCores, n)
			}
		}
		return false, "no container at >= 95% of its CPU limit for 5 s"
	case SignalDepQPSSpikeAfterFlush:
		for _, c := range in.Containers {
			if c.Entry {
				continue
			}
			b := medianF(window(c.CPUPct, bi, be))
			if b < 0.5 {
				b = 0.5
			}
			pk := maxF(window(c.CPUPct, ti, ri+10))
			if pk > 3*b {
				return true, fmt.Sprintf("dependency %s CPU (QPS proxy) peak %.1f%% vs baseline %.1f%%", c.Service, pk, b)
			}
		}
		return false, "no dependency CPU spike above 3x baseline (QPS proxy; no toxiproxy)"
	case SignalQueueUnbounded:
		// Any service on the path may hold the queue (the entry or a
		// dependency it waits on).
		for _, c := range in.Containers {
			b := medianF(window(c.MemBytes, bi, be))
			end := window(c.MemBytes, re-3, re)
			if b > 0 && len(end) > 0 && medianF(end) >= 1.5*b {
				return true, fmt.Sprintf("%s memory %.0f MB -> %.0f MB", c.Service, b/1e6, medianF(end)/1e6)
			}
		}
		bp := medianF(fieldP50(base))
		if n := len(rec); n >= 6 && bp > 0 {
			first := medianF(fieldP50(rec[:n/3]))
			last := medianF(fieldP50(rec[n-n/3:]))
			if last >= 3*bp && last >= 2*first {
				return true, fmt.Sprintf("p50 keeps rising in recovery: %.0f -> %.0f ms (baseline %.0f)", first, last, bp)
			}
		}
		return false, "no entry memory growth or rising recovery latency"
	case SignalLockWait:
		return lockWait(in, base, after)
	case SignalPoolExhausted:
		bp := medianF(fieldP99(base))
		tp := medianF(fieldP99(trig))
		if bp <= 0 || tp < 5*bp {
			return false, fmt.Sprintf("trigger p99 %.0f ms vs baseline %.0f ms (< 5x)", tp, bp)
		}
		for _, c := range in.Containers {
			if !c.Entry || c.CPULimitCores <= 0 {
				continue
			}
			cpu := medianF(window(c.CPUPct, ti, ri))
			if cpu < 50*c.CPULimitCores {
				return true, fmt.Sprintf("p99 %.0f ms vs %.0f ms while %s CPU median %.0f%% of %.1f cores", tp, bp, c.Service, cpu, c.CPULimitCores)
			}
			return false, fmt.Sprintf("p99 rose but %s CPU %.0f%% (busy, not waiting)", c.Service, cpu)
		}
		return false, "no entry CPU data"
	case SignalBacklogAfterRestart:
		if !in.RestartApplied {
			return false, "no restart lever fired"
		}
		if secondsBelow(rec, 0.5*in.G0) > 0 || secondsBelow(trig, 0.5*in.G0) > 0 {
			return true, "restart lever fired and goodput fell below 0.5 x G0"
		}
		return false, "restart fired but goodput held"
	case SignalGCThrash:
		for _, c := range in.Containers {
			if !c.Entry || c.MemLimitBytes <= 0 || c.CPULimitCores <= 0 {
				continue
			}
			n := 0
			for i := ti; i < re && i < len(c.CPUPct) && i < len(c.MemBytes); i++ {
				if i >= 0 && c.MemBytes[i] >= 0.9*c.MemLimitBytes && c.CPUPct[i] >= 80*c.CPULimitCores {
					n++
				}
			}
			if n >= 3 {
				return true, fmt.Sprintf("%s near memory limit and CPU-bound for %d s", c.Service, n)
			}
		}
		return false, "entry never near memory limit while CPU-bound"
	case SignalThroughputFallsWithCores, SignalCoreScalingReverses:
		if len(in.CoresGoodput) < 2 {
			return false, "no cores comparison measured"
		}
		ks := make([]int, 0, len(in.CoresGoodput))
		for k := range in.CoresGoodput {
			ks = append(ks, k)
		}
		sort.Ints(ks)
		hi := in.CoresGoodput[ks[len(ks)-1]]
		for _, k := range ks[:len(ks)-1] {
			if in.CoresGoodput[k] > hi+0.05 {
				return true, fmt.Sprintf("goodput %.2f at %d cores vs %.2f at %d cores", in.CoresGoodput[k], k, hi, ks[len(ks)-1])
			}
		}
		return false, "more cores did not lower goodput"
	case SignalLBSinkhole:
		return lbSinkhole(in.LBUpstreams, ti, re)
	case SignalWedgedReplicaHealthy:
		return false, "needs a per-replica health probe (not measured in this version)"
	}
	return false, "unknown signal"
}

func window(s []float64, a, b int) []float64 {
	if a < 0 {
		a = 0
	}
	if b > len(s) {
		b = len(s)
	}
	if a >= b {
		return nil
	}
	return s[a:b]
}

func fieldRetries(ts []Tick) []float64 {
	o := make([]float64, len(ts))
	for i, t := range ts {
		o[i] = float64(t.RetriesInFly)
	}
	return o
}
func fieldOffered(ts []Tick) []float64 {
	o := make([]float64, len(ts))
	for i, t := range ts {
		o[i] = t.OfferedRPS
	}
	return o
}
func fieldP50(ts []Tick) []float64 {
	o := make([]float64, len(ts))
	for i, t := range ts {
		o[i] = t.P50MS
	}
	return o
}
func fieldP99(ts []Tick) []float64 {
	o := make([]float64, len(ts))
	for i, t := range ts {
		o[i] = t.P99MS
	}
	return o
}

func medianF(a []float64) float64 {
	if len(a) == 0 {
		return 0
	}
	b := append([]float64(nil), a...)
	sort.Float64s(b)
	return b[len(b)/2]
}

func maxF(a []float64) float64 {
	m := 0.0
	for _, v := range a {
		if v > m {
			m = v
		}
	}
	return m
}

// lbSinkhole applies the lb_sinkhole rule over tick indexes [a, b).
func lbSinkhole(ups []UpstreamSeries, a, b int) (bool, string) {
	if len(ups) < 2 {
		return false, "no rl-lb per-upstream data"
	}
	fair := 1.0 / float64(len(ups))
	n, best := 0, ""
	for i := a; i < b; i++ {
		tot, top, topErr, topName := 0.0, 0.0, 0.0, ""
		for _, u := range ups {
			if i < 0 || i >= len(u.Reqs) || i >= len(u.Errs) {
				continue
			}
			tot += u.Reqs[i]
			if u.Reqs[i] > top {
				top, topErr, topName = u.Reqs[i], u.Errs[i], u.Upstream
			}
		}
		if tot < 10 || top <= 0 {
			continue
		}
		share := top / tot
		if share >= 0.5 && share >= 2*fair && topErr/top >= 0.5 {
			n++
			if best == "" {
				best = fmt.Sprintf("%s drew %.0f%% of requests (fair share %.0f%%) with %.0f%% errors", topName, 100*share, 100*fair, 100*topErr/top)
			}
		}
	}
	if n >= 3 {
		return true, fmt.Sprintf("%d s of sinkholing; first: %s", n, best)
	}
	return false, fmt.Sprintf("%d s where one upstream drew >= 50%% of requests while failing them (need 3)", n)
}

// lockWait applies the lock_wait rule (see the table above).
func lockWait(in SignalInput, base, after []Tick) (bool, string) {
	bp := medianF(fieldP99(base))
	ap := medianF(fieldP99(after))
	if bp <= 0 || ap < 5*bp {
		return false, fmt.Sprintf("p99 after trigger start %.0f ms vs baseline %.0f ms (< 5x)", ap, bp)
	}
	off := medianF(fieldOffered(after))
	var done []float64
	for _, t := range after {
		done = append(done, t.CompletedRPS)
	}
	comp := medianF(done)
	if off <= 0 || comp > 0.8*off {
		return false, fmt.Sprintf("completed %.0f of %.0f offered req/s (no throughput ceiling)", comp, off)
	}
	ti, re := int(in.P.VulnerableEnd), int(in.P.RecoveryEnd)
	var cpus []float64
	for _, c := range in.Containers {
		if !c.Entry || c.CPULimitCores <= 0 {
			continue
		}
		cpus = append(cpus, medianF(window(c.CPUPct, ti, re))/(100*c.CPULimitCores))
	}
	if len(cpus) == 0 {
		return false, "no entry CPU data"
	}
	cpu := medianF(cpus)
	if cpu >= 0.5 {
		return false, fmt.Sprintf("entry CPU at %.0f%% of its limit (busy, not waiting)", 100*cpu)
	}
	return true, fmt.Sprintf("completed %.0f of %.0f offered req/s, p99 %.0f ms vs %.0f ms, entry CPU %.0f%% of limit", comp, off, ap, bp, 100*cpu)
}
