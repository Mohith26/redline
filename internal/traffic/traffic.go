// Package traffic implements the request mix, template expansion, client
// retry policies, and rate schedules used by rl-load (the open-loop traffic
// generator) and by the probe. Every random choice is seeded for determinism.
//
// Design notes
//
//   - Sample picks one route from a weighted Mix using a seeded *rand.Rand.
//     The CDF is built once at ParseScenario time so Sample is O(log N).
//   - Expand fills path and query parameters from seeded generators. The
//     parameter generators (users int, words from a short list) are themselves
//     deterministic on the seed passed to Expand.
//   - The arrival process (Poisson) uses a separate seed from the template
//     seed so that changing one does not perturb the other. This matches the
//     spec: "Seed propagates to template fills, not to arrival process".
//   - RateSchedule supports constant and ramp (linear between two rates over
//     a duration). Mid-run changes land via the control endpoint in rl-load
//     and bypass the schedule.
package traffic

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Route is one method+path template with a weight.
type Route struct {
	Method string  `json:"method" yaml:"method"`
	Path   string  `json:"path" yaml:"path"`
	Weight float64 `json:"weight" yaml:"weight"`
}

// Mix is a weighted set of routes. Weights need not sum to 1 before Compile;
// Compile normalises them.
type Mix struct {
	Routes []Route `json:"routes" yaml:"routes"`

	// cdf[i] is the cumulative normalised weight of Routes[0..i].
	// Built by Compile.
	cdf []float64
}

// Compile validates and builds the CDF. Zero or negative weights are rejected.
func (m *Mix) Compile() error {
	if len(m.Routes) == 0 {
		return errors.New("mix: no routes")
	}
	sum := 0.0
	for i, r := range m.Routes {
		if r.Weight <= 0 {
			return fmt.Errorf("mix: route %d (%s %s) has non-positive weight %g", i, r.Method, r.Path, r.Weight)
		}
		if r.Method == "" {
			return fmt.Errorf("mix: route %d has no method", i)
		}
		if r.Path == "" {
			return fmt.Errorf("mix: route %d has no path", i)
		}
		sum += r.Weight
	}
	m.cdf = make([]float64, len(m.Routes))
	c := 0.0
	for i, r := range m.Routes {
		c += r.Weight / sum
		m.cdf[i] = c
	}
	// Guard against floating-point drift.
	m.cdf[len(m.cdf)-1] = 1.0
	return nil
}

// Compiled reports whether Compile was called.
func (m *Mix) Compiled() bool { return len(m.cdf) == len(m.Routes) && len(m.cdf) > 0 }

// Sample returns one Route from the Mix using rng.
// Caller must have called Compile.
func (m *Mix) Sample(rng *rand.Rand) Route {
	u := rng.Float64()
	i := sort.SearchFloat64s(m.cdf, u)
	if i >= len(m.Routes) {
		i = len(m.Routes) - 1
	}
	return m.Routes[i]
}

// ClientRetry is the client-side retry policy used by rl-load.
//
// Backoff values:
//
//   - "none": zero delay between attempts.
//   - "exp":  base * 2^(attempt-1), capped at Max.
//   - "jitter": base * 2^(attempt-1) * U(0.5, 1.5), capped at Max.
//
// Max is the maximum number of attempts beyond the first (so Max=3 means
// up to 4 total attempts: initial plus 3 retries). TimeoutMS is the per-attempt
// HTTP timeout.
type ClientRetry struct {
	Max       int    `json:"max" yaml:"max"`
	Backoff   string `json:"backoff" yaml:"backoff"`
	TimeoutMS int    `json:"timeout_ms" yaml:"timeout_ms"`

	// BaseBackoffMS is the base delay used by "exp" and "jitter". If zero,
	// defaults to 50 ms.
	BaseBackoffMS int `json:"base_backoff_ms,omitempty" yaml:"base_backoff_ms,omitempty"`
	// MaxBackoffMS caps the computed delay. If zero, defaults to 1000 ms.
	MaxBackoffMS int `json:"max_backoff_ms,omitempty" yaml:"max_backoff_ms,omitempty"`
}

// Validate checks ClientRetry fields.
func (c *ClientRetry) Validate() error {
	if c.Max < 0 || c.Max > 10 {
		return fmt.Errorf("client_retry.max out of range [0,10]: %d", c.Max)
	}
	switch c.Backoff {
	case "", "none", "exp", "jitter":
	default:
		return fmt.Errorf("client_retry.backoff invalid: %q", c.Backoff)
	}
	if c.TimeoutMS <= 0 {
		return fmt.Errorf("client_retry.timeout_ms must be positive: %d", c.TimeoutMS)
	}
	return nil
}

// Delay returns the backoff delay before retry attempt n (1-indexed).
// rng is used only for the "jitter" policy.
func (c *ClientRetry) Delay(attempt int, rng *rand.Rand) time.Duration {
	if attempt <= 0 {
		return 0
	}
	base := c.BaseBackoffMS
	if base == 0 {
		base = 50
	}
	max := c.MaxBackoffMS
	if max == 0 {
		max = 1000
	}
	switch c.Backoff {
	case "", "none":
		return 0
	case "exp":
		d := base << (attempt - 1)
		if d > max {
			d = max
		}
		return time.Duration(d) * time.Millisecond
	case "jitter":
		d := base << (attempt - 1)
		if d > max {
			d = max
		}
		// Multiply by U(0.5, 1.5).
		f := 0.5 + rng.Float64()
		ms := float64(d) * f
		return time.Duration(ms) * time.Millisecond
	default:
		return 0
	}
}

// RateSchedule describes the target offered RPS over wall-clock time.
//
//	kind: "constant"     -> Rate stays at Start.
//	kind: "ramp"         -> linear from Start to End over Duration.
//
// Dynamic rate changes via rl-load's /_rl/rate endpoint override this
// (see cmd/rl-load).
type RateSchedule struct {
	Kind     string        `json:"kind" yaml:"kind"`
	Start    float64       `json:"start" yaml:"start"`
	End      float64       `json:"end,omitempty" yaml:"end,omitempty"`
	Duration time.Duration `json:"duration,omitempty" yaml:"duration,omitempty"`
}

// RateAt returns the target rate at elapsed t from the start of the run.
func (r *RateSchedule) RateAt(t time.Duration) float64 {
	switch r.Kind {
	case "", "constant":
		return r.Start
	case "ramp":
		if r.Duration <= 0 {
			return r.End
		}
		x := float64(t) / float64(r.Duration)
		if x < 0 {
			x = 0
		}
		if x > 1 {
			x = 1
		}
		return r.Start + (r.End-r.Start)*x
	default:
		return r.Start
	}
}

// Validate checks RateSchedule.
func (r *RateSchedule) Validate() error {
	if r.Start < 0 {
		return fmt.Errorf("rate_schedule.start must be >= 0: %g", r.Start)
	}
	switch r.Kind {
	case "", "constant":
	case "ramp":
		if r.End < 0 {
			return fmt.Errorf("rate_schedule.end must be >= 0: %g", r.End)
		}
		if r.Duration <= 0 {
			return fmt.Errorf("rate_schedule.duration must be positive for ramp")
		}
	default:
		return fmt.Errorf("rate_schedule.kind invalid: %q", r.Kind)
	}
	return nil
}

// Scenario is the user-visible config for a rl-load run.
// It can be loaded from YAML or JSON.
type Scenario struct {
	// Target is the base URL (e.g. "http://127.0.0.1:8080"). Required.
	Target string `json:"target" yaml:"target"`

	// Duration of the run after warmup.
	Duration time.Duration `json:"duration" yaml:"duration"`
	// Warmup period; metrics during warmup are tagged phase=warmup.
	Warmup time.Duration `json:"warmup,omitempty" yaml:"warmup,omitempty"`

	// Rate schedule.
	Rate RateSchedule `json:"rate" yaml:"rate"`

	// Mix of routes. Weights are normalised by Compile.
	Mix Mix `json:"mix" yaml:"mix"`

	// Client retry policy.
	ClientRetry ClientRetry `json:"client_retry" yaml:"client_retry"`

	// SLO threshold in ms for goodput classification.
	SLOMs int `json:"slo_ms" yaml:"slo_ms"`

	// Arrival seed drives inter-arrival sampling.
	ArrivalSeed uint64 `json:"arrival_seed,omitempty" yaml:"arrival_seed,omitempty"`
	// Template seed drives route selection and template parameter fill.
	TemplateSeed uint64 `json:"template_seed,omitempty" yaml:"template_seed,omitempty"`

	// Users is the max integer ID for users template parameters.
	Users int `json:"users,omitempty" yaml:"users,omitempty"`
	// Words is the word list for the {word} parameter. If empty, a default list is used.
	Words []string `json:"words,omitempty" yaml:"words,omitempty"`

	// ControlAddr is the HTTP control endpoint (e.g. ":7071"). If empty, no control endpoint.
	ControlAddr string `json:"control_addr,omitempty" yaml:"control_addr,omitempty"`
}

// Validate and Compile the scenario.
func (s *Scenario) Validate() error {
	if s.Target == "" {
		return errors.New("scenario: target is required")
	}
	if s.Duration <= 0 {
		return fmt.Errorf("scenario: duration must be positive: %v", s.Duration)
	}
	if s.SLOMs <= 0 {
		return fmt.Errorf("scenario: slo_ms must be positive: %d", s.SLOMs)
	}
	if err := s.Rate.Validate(); err != nil {
		return err
	}
	if err := s.ClientRetry.Validate(); err != nil {
		return err
	}
	if err := s.Mix.Compile(); err != nil {
		return err
	}
	if s.Users < 0 {
		return fmt.Errorf("scenario: users must be >= 0: %d", s.Users)
	}
	return nil
}

// DefaultWords is the stock word list for the {word} path parameter.
var DefaultWords = []string{
	"alpha", "bravo", "charlie", "delta", "echo", "foxtrot",
	"golf", "hotel", "india", "juliet", "kilo", "lima",
	"mike", "november", "oscar", "papa", "quebec", "romeo",
}

// paramRe matches {name} placeholders in a path or query template.
var paramRe = regexp.MustCompile(`\{([a-zA-Z_][a-zA-Z0-9_]*)\}`)

// Expand fills {name} placeholders in route.Path using seeded generators.
// Known names:
//
//   - {user}, {userid}, {user_id}: integer in [0, users).
//   - {word}, {q}: random word from words.
//   - any other name: substituted with "x" (constant) so paths never contain {} literals.
//
// The seed is derived from the caller's per-request seed so different requests
// get different paths; the same seed yields the same path.
func Expand(path string, users int, words []string, rng *rand.Rand) string {
	if users <= 0 {
		users = 1
	}
	if len(words) == 0 {
		words = DefaultWords
	}
	return paramRe.ReplaceAllStringFunc(path, func(match string) string {
		name := match[1 : len(match)-1]
		switch strings.ToLower(name) {
		case "user", "userid", "user_id":
			return fmt.Sprintf("%d", rng.IntN(users))
		case "word", "q", "query":
			return words[rng.IntN(len(words))]
		default:
			return "x"
		}
	})
}

// Generator is a pure in-memory request source for tests.
// It does not open sockets; it just produces Request objects.
type Generator struct {
	Mix          *Mix
	Users        int
	Words        []string
	TemplateSeed uint64
	// template is the rng used for sampling and expansion; constructed lazily.
	template *rand.Rand
}

// GeneratedRequest is one request the Generator produced.
type GeneratedRequest struct {
	Method string
	Path   string
}

// Next returns the next generated request.
func (g *Generator) Next() GeneratedRequest {
	if g.template == nil {
		g.template = rand.New(rand.NewPCG(g.TemplateSeed, g.TemplateSeed^0x9E3779B97F4A7C15))
	}
	r := g.Mix.Sample(g.template)
	return GeneratedRequest{Method: r.Method, Path: Expand(r.Path, g.Users, g.Words, g.template)}
}

// NewArrivalRNG constructs the seeded RNG used for inter-arrival sampling.
// It is deliberately separate from the template RNG.
func NewArrivalRNG(seed uint64) *rand.Rand {
	return rand.New(rand.NewPCG(seed, seed^0xDEADBEEFCAFEBABE))
}

// NewTemplateRNG constructs the seeded RNG used for sampling routes and
// filling path parameters.
func NewTemplateRNG(seed uint64) *rand.Rand {
	return rand.New(rand.NewPCG(seed, seed^0x9E3779B97F4A7C15))
}
