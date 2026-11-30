// extractor_suspect.go emits Hypothesis values from a deterministic ServiceMap
// alone. It never reads the target name, its README, or the bench ground-truth
// file. The only inputs are the ServiceMap knobs produced by internal/intake
// and the file contents at the cited lines (used to build evidence quotes).
//
// For each knob kind seen in the map, we emit one Hypothesis whose class,
// trigger levers, and signals are fixed in a static table below. Evidence is
// read from the real file at the knob's declared file:line. Nothing in this
// file switches on the target name.
package agents

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Mohith26/redline/internal/types"
)

// FromExtractor returns 0..N Hypothesis values derived from a ServiceMap. The
// hypotheses are ordered by descending prior. The function reads the target's
// files (rooted at targetDir) to build evidence quotes; it never inspects the
// containing directory name.
func FromExtractor(targetDir string, sm types.ServiceMap) []types.Hypothesis {
	// Collect (service, knob) pairs so citations carry a service for debugging.
	type seenKey struct{ kind, evidence string }
	seen := map[seenKey]bool{}
	type pair struct {
		svc  string
		knob types.Knob
	}
	var pairs []pair
	for _, s := range sm.Services {
		for _, k := range s.Knobs {
			sk := seenKey{kind: k.Kind, evidence: k.Evidence}
			if seen[sk] {
				continue
			}
			seen[sk] = true
			pairs = append(pairs, pair{svc: s.Name, knob: k})
		}
	}
	// Group by knob kind; prefer the earliest-cited line as primary evidence
	// but attach all citations to the hypothesis.
	byKind := map[string][]pair{}
	for _, p := range pairs {
		byKind[p.knob.Kind] = append(byKind[p.knob.Kind], p)
	}
	var out []types.Hypothesis
	for kind, ps := range byKind {
		tmpl, ok := kindTemplate(kind)
		if !ok {
			continue
		}
		// Sort citations by file then line so the primary is stable.
		sort.Slice(ps, func(i, j int) bool { return ps[i].knob.Evidence < ps[j].knob.Evidence })
		ev := make([]types.EvidenceRef, 0, len(ps))
		for _, p := range ps {
			file, line := splitEvidence(p.knob.Evidence)
			if file == "" || line <= 0 {
				continue
			}
			quote := readEvidenceQuote(filepath.Join(targetDir, file), line)
			if quote == "" {
				quote = p.knob.Kind
			}
			ev = append(ev, types.EvidenceRef{File: file, Line: line, Quote: quote})
			if len(ev) >= 3 {
				break
			}
		}
		if len(ev) == 0 {
			continue
		}
		// Build an ID that is unique within the output but does not reveal the
		// target: hash of the first evidence file:line.
		id := "hyp_" + tmpl.class + "_" + shortHash(ev[0].File+":"+itoa(ev[0].Line))
		h := types.Hypothesis{
			ID:               id,
			Author:           "extractor." + tmpl.class,
			Class:            tmpl.class,
			Mechanism:        tmpl.mechanism,
			Evidence:         ev,
			Env:              tmpl.env,
			Trigger:          tmpl.trigger,
			PredictedVerdict: tmpl.predictedVerdict,
			Signals:          append([]string{}, tmpl.signals...),
			Falsifier:        tmpl.falsifier,
			Prior:            tmpl.prior,
		}
		out = append(out, h)
	}
	// Order by prior descending for determinism and so stepPlan picks the
	// most-likely class first.
	sort.SliceStable(out, func(i, j int) bool { return out[i].Prior > out[j].Prior })
	return out
}

// FirstFromExtractor is a convenience for callers that want a single
// hypothesis (e.g. the SUSPECT state before the planner is wired to multi-
// hypothesis selection). Returns an error if no knob kind in the ServiceMap
// has a template.
func FirstFromExtractor(targetDir string, sm types.ServiceMap) (types.Hypothesis, error) {
	hs := FromExtractor(targetDir, sm)
	if len(hs) == 0 {
		return types.Hypothesis{}, fmt.Errorf("extractor: no knobs in ServiceMap match a template")
	}
	return hs[0], nil
}

type hypoTemplate struct {
	class            string
	mechanism        string
	env              types.HypEnv
	trigger          types.Trigger
	predictedVerdict string
	signals          []string
	falsifier        string
	prior            float64
}

// kindTemplate returns the standing template for a knob kind. The templates
// encode class, trigger levers, and signals once; they do NOT reference any
// target. Priors are tuned so classes with specific evidence (lock, retry,
// pool, queue, cache) rank above weaker ones (timeout, memory, health).
func kindTemplate(kind string) (hypoTemplate, bool) {
	t, ok := templates[kind]
	return t, ok
}

var templates = map[string]hypoTemplate{
	"lock": {
		class: "lock_contention_core_scaling",
		mechanism: "A package-level sync.Mutex guards a hot path. Under load, " +
			"goroutines queue behind the lock; with more cores the queue grows " +
			"because more work arrives at the critical section per second. The " +
			"queue sustains after the trigger ends because new arrivals keep " +
			"topping it up faster than the critical section drains.",
		env: types.HypEnv{
			CPUCores: []int{8},
		},
		trigger: types.Trigger{
			Load:         1.4,
			CapacityLoss: &types.CapacityLoss{N: 2, Mode: "hang"},
			DurationS:    20,
		},
		predictedVerdict: "METASTABLE_LOAD_RECOVERABLE",
		signals:          []string{"cpu_saturated", "throughput_falls_with_cores"},
		falsifier:        "If sharding the lock (array keyed by user id) restores throughput at the same load and core count, the contention is confirmed.",
		prior:            0.80,
	},
	"retry": {
		class: "retry_timeout",
		mechanism: "A bounded retry loop with no backoff multiplies offered load " +
			"to a downstream whose latency grows past the caller's timeout. " +
			"With retries at two layers the amplification is multiplicative. The " +
			"storm sustains after the trigger because the inner layer keeps " +
			"re-sending.",
		env: types.HypEnv{
			ClientRetry: &types.ClientRetry{Max: 3, Backoff: "none", TimeoutMS: 1000},
		},
		trigger: types.Trigger{
			Load:         1.4,
			DepLatencyMS: 200,
			DurationS:    30,
		},
		predictedVerdict: "METASTABLE_LOAD_RECOVERABLE",
		signals:          []string{"retries_amplified", "cpu_saturated"},
		falsifier:        "If exponential backoff with jitter clears the storm within one recovery window at the same trigger, the retry policy is the cause.",
		prior:            0.75,
	},
	"pool": {
		class: "pools_queues",
		mechanism: "A small connection pool with a long acquire timeout blocks " +
			"handlers waiting for a connection. Under load the acquire queue " +
			"grows faster than the pool drains; p99 blows up and client " +
			"timeouts close requests before their connections are released.",
		env: types.HypEnv{},
		trigger: types.Trigger{
			Load:      1.4,
			DurationS: 30,
		},
		predictedVerdict: "COLLAPSE_RECOVERED",
		signals:          []string{"pool_exhausted"},
		falsifier:        "If raising the pool size (4->32) and halving the acquire timeout restores p99 at the same load, the pool is the bottleneck.",
		prior:            0.75,
	},
	"queue": {
		class: "pools_queues",
		mechanism: "An unbounded in-process queue (slice-backed) accepts arrivals " +
			"faster than workers drain. Request latency climbs until clients time " +
			"out, but the process keeps serving stale items from the queue head " +
			"after the trigger ends.",
		env: types.HypEnv{},
		trigger: types.Trigger{
			Load:      1.4,
			DurationS: 30,
		},
		predictedVerdict: "METASTABLE_LOAD_RECOVERABLE",
		signals:          []string{"queue_unbounded"},
		falsifier:        "If bounding the queue (e.g. 10k) and shedding on push restores stable goodput at the same load, the unbounded queue is the cause.",
		prior:            0.78,
	},
	"cache": {
		class: "cache_stampede",
		mechanism: "A lookaside cache has no single-flight coalescing. When a " +
			"popular key is flushed or expires, concurrent misses stampede the " +
			"downstream. The downstream's per-request cost explodes; the cache " +
			"fill completes seconds later, by which time the request queue is " +
			"backed up.",
		env: types.HypEnv{},
		trigger: types.Trigger{
			Load:       1.4,
			CacheFlush: true,
			DurationS:  20,
		},
		predictedVerdict: "METASTABLE_LOAD_RECOVERABLE",
		signals:          []string{"dep_qps_spike_after_flush"},
		falsifier:        "If adding single-flight coalescing on cache miss restores throughput at the same flush rate, the stampede is the cause.",
		prior:            0.72,
	},
	"timeout": {
		class: "retry_timeout",
		mechanism: "An upstream timeout is shorter than the downstream's p99 " +
			"under load. The upstream cancels, retries (if the client layer " +
			"does), the downstream keeps doing the original work, and offered " +
			"load doubles or triples. The cascade sustains after the trigger " +
			"because the downstream is still finishing cancelled work.",
		env:              types.HypEnv{},
		trigger:          types.Trigger{Load: 1.4, DepLatencyMS: 200, DurationS: 30},
		predictedVerdict: "COLLAPSE_RECOVERED",
		signals:          []string{"retries_amplified"},
		falsifier:        "If the upstream timeout is set above the downstream's p99 with a safety margin, the cascade does not fire.",
		prior:            0.60,
	},
	"memory": {
		class: "memory_gc",
		mechanism: "GOMEMLIMIT is near the working-set size; under load the GC " +
			"runs more often, stealing CPU from request handlers. The stall " +
			"causes queues to build up that do not drain within the recovery " +
			"window.",
		env:              types.HypEnv{MemoryMB: 128},
		trigger:          types.Trigger{Load: 1.4, DurationS: 30},
		predictedVerdict: "METASTABLE_LOAD_RECOVERABLE",
		signals:          []string{"gc_thrash"},
		falsifier:        "If raising GOMEMLIMIT by 4x removes the recovery dip at the same load, GC pressure was the cause.",
		prior:            0.55,
	},
	"fan_out": {
		class: "pools_queues",
		mechanism: "A fan-out request issues many concurrent calls. Any single " +
			"downstream slowdown stalls the whole fan-out; combined with per-call " +
			"retries the overall p99 explodes.",
		env:              types.HypEnv{},
		trigger:          types.Trigger{Load: 1.2, DepLatencyMS: 150, DurationS: 30},
		predictedVerdict: "METASTABLE_LOAD_RECOVERABLE",
		signals:          []string{"retries_amplified", "queue_unbounded"},
		falsifier:        "If hedging / per-shard timeouts cap the fan-out p99, the fan-out is the cause.",
		prior:            0.60,
	},
	"lb_policy": {
		class: "lb_failover",
		mechanism: "A least_conn-style LB policy sinkholes to a replica that " +
			"appears healthy but fails requests fast. The sinkhole takes a " +
			"growing share of traffic because its connection count stays low.",
		env:              types.HypEnv{LBPolicy: "least_conn"},
		trigger:          types.Trigger{Load: 1.2, CapacityLoss: &types.CapacityLoss{N: 1, Mode: "hang"}, DurationS: 30},
		predictedVerdict: "COLLAPSE_RECOVERED",
		signals:          []string{"lb_sinkhole"},
		falsifier:        "If passive outlier ejection on consecutive 5xx removes the sinkhole, the LB policy is the cause.",
		prior:            0.55,
	},
	"health": {
		class: "lb_failover",
		mechanism: "A health check returns 200 while the worker pool is wedged. " +
			"The LB keeps sending traffic to the wedged replica, which never " +
			"serves it.",
		env:              types.HypEnv{},
		trigger:          types.Trigger{Load: 1.2, CapacityLoss: &types.CapacityLoss{N: 1, Mode: "hang"}, DurationS: 30},
		predictedVerdict: "METASTABLE_LOAD_RECOVERABLE",
		signals:          []string{"wedged_replica_healthy"},
		falsifier:        "If the health check is replaced with one that exercises the real path, the wedged replica is ejected.",
		prior:            0.55,
	},
	"recovery": {
		class: "recovery",
		mechanism: "After a restart wave, the service replays a backlog while " +
			"also accepting live traffic. Without slow-start the two pile up and " +
			"never catch up within the recovery window.",
		env:              types.HypEnv{},
		trigger:          types.Trigger{Load: 1.0, RestartWave: 2, DurationS: 30},
		predictedVerdict: "METASTABLE_STUCK",
		signals:          []string{"backlog_after_restart"},
		falsifier:        "If slow-start (accept 10% traffic for 20 s after restart) clears the backlog within the recovery window, the no-slow-start hypothesis is confirmed.",
		prior:            0.60,
	},
}

// splitEvidence takes "path/to/file.go:42" and returns ("path/to/file.go", 42).
// Returns ("", 0) on malformed inputs.
func splitEvidence(ev string) (string, int) {
	i := strings.LastIndex(ev, ":")
	if i < 0 {
		return "", 0
	}
	line := 0
	for _, c := range ev[i+1:] {
		if c < '0' || c > '9' {
			return "", 0
		}
		line = line*10 + int(c-'0')
	}
	if line == 0 {
		return "", 0
	}
	return ev[:i], line
}

// readEvidenceQuote returns the trimmed contents of line n (1-indexed) in path,
// or "" if the file / line cannot be read.
func readEvidenceQuote(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(b), "\n")
	if n < 1 || n > len(lines) {
		return ""
	}
	q := strings.TrimSpace(lines[n-1])
	if len(q) > 80 {
		q = q[:80]
	}
	return q
}

// shortHash returns a stable 8-character hex digest of s. We use FNV-1a so we
// don't depend on crypto/sha256 (which would still be fine but is overkill).
func shortHash(s string) string {
	// FNV-1a 32-bit.
	const (
		offset32 uint32 = 0x811c9dc5
		prime32  uint32 = 0x01000193
	)
	h := offset32
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= prime32
	}
	const hex = "0123456789abcdef"
	var buf [8]byte
	for i := 0; i < 8; i++ {
		buf[7-i] = hex[h&0xf]
		h >>= 4
	}
	return string(buf[:])
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
