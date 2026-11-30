package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Mohith26/redline/internal/traffic"
)

// Runner is one rl-load invocation's state.
type Runner struct {
	Scenario *traffic.Scenario
	Log      *RecordLog
	Agg      *Aggregator
	Lag      *LagCounter

	// atomics for the current rate (RPS) and mix (pointer swap).
	rate atomic.Uint64 // IEEE 754 bits of float64

	mixMu sync.RWMutex
	mix   *traffic.Mix
	words []string
	users int

	client *http.Client

	// arrival and template RNGs (separate).
	arrivalRNG  *rand.Rand
	templateMu  sync.Mutex
	templateRNG *rand.Rand

	// seq counter.
	seq atomic.Uint32

	// request lifecycle for wait-on-shutdown.
	inFlight sync.WaitGroup

	// Start and End times.
	Start time.Time
	End   time.Time

	// cursorNs is the scheduled time (unix ns) of the next arrival the loop
	// has not dispatched yet; 0 when no arrival is pending (paused or done).
	cursorNs atomic.Int64

	// MaxRate, when > 0, caps every rate change (URL mode).
	MaxRate float64

	// beforeSend, when set, runs in the arrival loop just before each
	// dispatch. Tests use it to simulate a slow sender.
	beforeSend func()
}

// NewRunner creates a Runner from a validated scenario.
func NewRunner(s *traffic.Scenario, log *RecordLog) (*Runner, error) {
	if s == nil {
		return nil, errors.New("nil scenario")
	}
	r := &Runner{
		Scenario:    s,
		Log:         log,
		arrivalRNG:  traffic.NewArrivalRNG(s.ArrivalSeed),
		templateRNG: traffic.NewTemplateRNG(s.TemplateSeed),
		mix:         &s.Mix,
		words:       s.Words,
		users:       s.Users,
	}
	r.setRate(s.Rate.Start)
	// HTTP client with per-request timeout and its own transport sized for high concurrency.
	transport := &http.Transport{
		MaxIdleConns:        4096,
		MaxIdleConnsPerHost: 2048,
		MaxConnsPerHost:     0, // unlimited
		IdleConnTimeout:     30 * time.Second,
		DisableCompression:  true,
		DialContext: (&net.Dialer{
			Timeout:   time.Duration(s.ClientRetry.TimeoutMS) * time.Millisecond,
			KeepAlive: 30 * time.Second,
		}).DialContext,
	}
	r.client = &http.Client{
		Timeout:   time.Duration(s.ClientRetry.TimeoutMS) * time.Millisecond,
		Transport: transport,
	}
	r.Lag = NewLagCounter(func() time.Duration {
		rate := r.getRate()
		if rate <= 0 {
			return time.Second
		}
		return time.Duration(float64(time.Second) / rate)
	})
	r.Agg = NewAggregator(time.Time{}, s.SLOMs, r.Lag.MeanInterarrivalFn)
	r.Agg.Pending = r.pending
	return r, nil
}

func (r *Runner) setRate(v float64) {
	if v < 0 {
		v = 0
	}
	if r.MaxRate > 0 && v > r.MaxRate {
		v = r.MaxRate
	}
	r.rate.Store(math.Float64bits(v))
}

func (r *Runner) getRate() float64 {
	return math.Float64frombits(r.rate.Load())
}

// SetRate updates the current rate (used by the control endpoint).
func (r *Runner) SetRate(v float64) {
	r.setRate(v)
}

// GetRate returns the current rate.
func (r *Runner) GetRate() float64 { return r.getRate() }

// pending reports the arrival loop's cursor for backlog accounting.
func (r *Runner) pending() (time.Time, bool) {
	ns := r.cursorNs.Load()
	if ns == 0 {
		return time.Time{}, false
	}
	return time.Unix(0, ns), true
}

// Run drives arrivals until the scenario Duration elapses or ctx cancels.
// Blocks the caller.
func (r *Runner) Run(ctx context.Context) error {
	r.Start = time.Now()
	r.Agg.Start = r.Start
	r.End = r.Start.Add(r.Scenario.Warmup + r.Scenario.Duration)
	deadline := r.End

	// Second-rotator: forces the aggregator to tick every second even when
	// requests are sparse.
	rotatorCtx, cancelRotator := context.WithCancel(ctx)
	defer cancelRotator()
	go r.rotator(rotatorCtx)

	// Arrival loop. Poisson: next = cur + Exp(1/rate(t)).
	cur := r.Start
	for {
		// Stop at the deadline in wall time too: a generator that has fallen
		// behind must not keep sending its backlog after the run ends.
		if !deadline.After(cur) || !deadline.After(time.Now()) {
			break
		}
		// Determine rate at this instant (schedule or dynamic override).
		rate := r.rateAt(cur.Sub(r.Start))
		if rate <= 0 {
			// pause: sleep a bit and continue, re-reading rate.
			r.cursorNs.Store(0)
			time.Sleep(50 * time.Millisecond)
			cur = time.Now()
			continue
		}
		u := r.arrivalRNG.Float64()
		if u <= 0 {
			u = 1e-12
		}
		gap := time.Duration(-math.Log(u) / rate * float64(time.Second))
		next := cur.Add(gap)
		if !deadline.After(next) {
			break
		}
		r.cursorNs.Store(next.UnixNano())

		// Hybrid sleep: time.Sleep down to within 200us of target, then
		// busy-wait (runtime.Gosched) the last window. macOS time.Sleep
		// wake-up jitter is 100-500us; without the busy-wait tail, per-sec
		// schedule-lag-pct hangs at 1-3% at 2kRPS.
		for {
			remain := next.Sub(time.Now())
			if remain <= 0 {
				break
			}
			if remain > 200*time.Microsecond {
				time.Sleep(remain - 150*time.Microsecond)
				continue
			}
			runtime.Gosched()
		}
		select {
		case <-ctx.Done():
			goto shutdown
		default:
		}

		if r.beforeSend != nil {
			r.beforeSend()
		}
		seq := r.seq.Add(1)
		route, path := r.pickRequest()
		sched := next
		r.inFlight.Add(1)
		go r.doRequest(ctx, seq, sched, route, path)

		cur = next
	}

shutdown:
	r.cursorNs.Store(0)
	// Wait for in-flight requests to drain, bounded by one HTTP timeout.
	done := make(chan struct{})
	go func() { r.inFlight.Wait(); close(done) }()
	drainTimeout := time.Duration(r.Scenario.ClientRetry.TimeoutMS)*time.Millisecond + 2*time.Second
	select {
	case <-done:
	case <-time.After(drainTimeout):
	}
	// Flush any remaining seconds.
	r.Agg.Rotate(time.Now().Add(time.Second))
	return nil
}

// rateAt returns the current target rate, preferring dynamic override.
func (r *Runner) rateAt(elapsed time.Duration) float64 {
	// Dynamic rate is stored in r.rate; it overrides the scenario schedule.
	// We seed r.rate from scenario at startup and update it each loop iteration
	// if the schedule says something different AND no manual override has been
	// set. For simplicity, the runner always treats r.rate as current truth:
	// callers (and the scenario ramp) are responsible for updating it.
	// The scenario ramp update is driven by the rotator goroutine.
	return r.getRate()
}

// rotator advances the aggregator one second at a time and also updates
// the rate from the scenario schedule.
func (r *Runner) rotator(ctx context.Context) {
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			elapsed := now.Sub(r.Start)
			// Update rate from schedule only if we're still inside the ramp
			// window. Manual overrides via SetRate win because they set
			// r.rate directly between rotator ticks; the rotator just writes
			// the scheduled value, which is intentional: ramps are a schedule,
			// not a one-shot override.
			if r.Scenario.Rate.Kind == "ramp" {
				r.setRate(r.Scenario.Rate.RateAt(elapsed))
			}
			r.Agg.Rotate(now)
		}
	}
}

// pickRequest samples a route and expands its path. Deterministic given
// TemplateSeed.
func (r *Runner) pickRequest() (traffic.Route, string) {
	r.mixMu.RLock()
	mix := r.mix
	users := r.users
	words := r.words
	r.mixMu.RUnlock()

	r.templateMu.Lock()
	rt := mix.Sample(r.templateRNG)
	path := traffic.Expand(rt.Path, users, words, r.templateRNG)
	r.templateMu.Unlock()
	return rt, path
}

// routeIndex returns the index of rt in the current mix, or 0 on miss.
func (r *Runner) routeIndex(rt traffic.Route) int {
	r.mixMu.RLock()
	defer r.mixMu.RUnlock()
	for i, x := range r.mix.Routes {
		if x.Method == rt.Method && x.Path == rt.Path {
			return i
		}
	}
	return 0
}

// doRequest executes one request with the configured retry policy.
// Runs in its own goroutine.
func (r *Runner) doRequest(ctx context.Context, seq uint32, sched time.Time, route traffic.Route, path string) {
	defer r.inFlight.Done()

	start := time.Now()
	r.Agg.RecordOffered(sched, start)
	lag := start.Sub(sched)
	if lag < 0 {
		lag = 0
	}
	r.Lag.Observe(lag)

	urlStr, err := buildURL(r.Scenario.Target, path)
	if err != nil {
		// Malformed URL means configuration is wrong; count as error class "other"
		r.Agg.RecordCompleted(time.Now(), 0, 0, "other")
		return
	}

	retry := r.Scenario.ClientRetry
	var status int
	var attempts int
	var errClass string
	// A per-request jitter rng for backoff.
	jrng := rand.New(rand.NewPCG(uint64(seq), uint64(r.Scenario.TemplateSeed)^0xABCDEF))

	// retries_in_flight counts retry attempts (attempt number > 1) from the
	// moment the retry is decided, through its backoff wait, until that
	// attempt's response or error arrives.
	inRetry := false
	endRetry := func() {
		if inRetry {
			r.Agg.RetryFinished()
			inRetry = false
		}
	}
	defer endRetry()

	for a := 0; a <= retry.Max; a++ {
		attempts = a + 1
		req, rerr := http.NewRequestWithContext(ctx, route.Method, urlStr, nil)
		if rerr != nil {
			errClass = "other"
			break
		}
		resp, rerr := r.client.Do(req)
		if rerr != nil {
			if isTimeoutErr(rerr) {
				errClass = "timeout"
			} else if isConnRefused(rerr) {
				errClass = "connrefused"
			} else {
				errClass = "other"
			}
			status = 0
		} else {
			status = resp.StatusCode
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if status >= 500 {
				errClass = "5xx"
			} else if status >= 400 {
				errClass = "4xx"
			} else {
				errClass = ""
			}
		}
		endRetry()

		// Decide whether to retry.
		if errClass == "" || a == retry.Max {
			break
		}
		// Only retry 5xx and transport-level errors; 4xx is not retried.
		if errClass == "4xx" {
			break
		}
		r.Agg.RetryStarted()
		inRetry = true
		// Backoff.
		d := retry.Delay(a+1, jrng)
		if d > 0 {
			timer := time.NewTimer(d)
			select {
			case <-ctx.Done():
				timer.Stop()
				goto done
			case <-timer.C:
			}
		}
	}

done:
	end := time.Now()
	latencyMS := float64(end.Sub(start)) / float64(time.Millisecond)
	r.Agg.RecordCompleted(end, latencyMS, status, errClass)

	if r.Log != nil {
		rec := Record{
			Seq:        seq,
			SchedNS:    sched.Sub(r.Start).Nanoseconds(),
			StartNS:    start.Sub(r.Start).Nanoseconds(),
			EndNS:      end.Sub(r.Start).Nanoseconds(),
			LatencyUS:  uint32(end.Sub(start) / time.Microsecond),
			SchedLagUS: uint32(lag / time.Microsecond),
			Status:     uint16(status),
			Attempts:   uint8(min(attempts, 255)),
			ErrClass:   errClassCode(errClass),
			RouteIdx:   uint16(r.routeIndex(route)),
		}
		r.Log.Write(&rec)
	}
}

func buildURL(base, path string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	// Preserve query parameters from the path template if any.
	if i := strings.IndexByte(path, '?'); i >= 0 {
		u.Path = joinPath(u.Path, path[:i])
		u.RawQuery = path[i+1:]
	} else {
		u.Path = joinPath(u.Path, path)
	}
	return u.String(), nil
}

func joinPath(a, b string) string {
	if a == "" {
		return b
	}
	if strings.HasSuffix(a, "/") && strings.HasPrefix(b, "/") {
		return a + b[1:]
	}
	if !strings.HasSuffix(a, "/") && !strings.HasPrefix(b, "/") {
		return a + "/" + b
	}
	return a + b
}

func isTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	// net/http timeouts surface as net.Error with Timeout() == true or
	// context.DeadlineExceeded.
	type timeouter interface{ Timeout() bool }
	if t, ok := err.(timeouter); ok && t.Timeout() {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return strings.Contains(err.Error(), "deadline exceeded") || strings.Contains(err.Error(), "i/o timeout")
}

func isConnRefused(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "connection refused")
}

func errClassCode(class string) uint8 {
	switch class {
	case "":
		return ErrOK
	case "timeout":
		return ErrTimeout
	case "connrefused":
		return ErrConnRefused
	case "5xx":
		return Err5xx
	case "4xx":
		return Err4xx
	default:
		return ErrOther
	}
}

// LastTickSummary returns a simple one-line string for logging.
func (r *Runner) LastTickSummary() string {
	t := r.Agg.CurrentTick()
	if t == nil {
		return "no tick yet"
	}
	return fmt.Sprintf("offered=%.0f completed=%.0f goodput=%.3f p50=%.1fms p99=%.1fms lag_pct=%.3f retries=%d",
		t.OfferedRPS, t.CompletedRPS, t.Goodput2xxInSLO, t.P50MS, t.P99MS, t.ScheduleLagPct, t.RetriesInFlight)
}
