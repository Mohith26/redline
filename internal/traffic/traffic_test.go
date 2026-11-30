package traffic

import (
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

func TestMixCompile(t *testing.T) {
	cases := []struct {
		name    string
		mix     Mix
		wantErr bool
	}{
		{"empty", Mix{}, true},
		{"bad weight", Mix{Routes: []Route{{Method: "GET", Path: "/a", Weight: 0}}}, true},
		{"missing method", Mix{Routes: []Route{{Path: "/a", Weight: 1}}}, true},
		{"missing path", Mix{Routes: []Route{{Method: "GET", Weight: 1}}}, true},
		{"ok", Mix{Routes: []Route{{Method: "GET", Path: "/a", Weight: 1}, {Method: "POST", Path: "/b", Weight: 2}}}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := c.mix
			err := m.Compile()
			if (err != nil) != c.wantErr {
				t.Fatalf("Compile err=%v, wantErr=%v", err, c.wantErr)
			}
		})
	}
}

// TestSampleDistribution checks that Sample over 10k draws matches the
// mix weights to within 1% absolute per route.
func TestSampleDistribution(t *testing.T) {
	m := Mix{Routes: []Route{
		{Method: "GET", Path: "/inbox/{user}", Weight: 7},
		{Method: "POST", Path: "/send", Weight: 2},
		{Method: "GET", Path: "/search?q={word}", Weight: 1},
	}}
	if err := m.Compile(); err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(1, 2))
	const N = 10000
	counts := make(map[string]int)
	for i := 0; i < N; i++ {
		r := m.Sample(rng)
		counts[r.Path]++
	}
	expected := map[string]float64{
		"/inbox/{user}":    0.7,
		"/send":            0.2,
		"/search?q={word}": 0.1,
	}
	for path, exp := range expected {
		got := float64(counts[path]) / N
		if math.Abs(got-exp) > 0.01 {
			t.Errorf("path %q: got %.4f, want %.4f (|diff|=%.4f > 0.01)", path, got, exp, math.Abs(got-exp))
		}
	}
}

func TestSampleDeterministic(t *testing.T) {
	m := Mix{Routes: []Route{
		{Method: "GET", Path: "/a", Weight: 1},
		{Method: "POST", Path: "/b", Weight: 2},
		{Method: "PUT", Path: "/c", Weight: 1},
	}}
	if err := m.Compile(); err != nil {
		t.Fatal(err)
	}
	runs := make([][]string, 2)
	for k := 0; k < 2; k++ {
		rng := rand.New(rand.NewPCG(42, 99))
		var got []string
		for i := 0; i < 100; i++ {
			got = append(got, m.Sample(rng).Path)
		}
		runs[k] = got
	}
	for i := range runs[0] {
		if runs[0][i] != runs[1][i] {
			t.Fatalf("Sample not deterministic at i=%d: %q vs %q", i, runs[0][i], runs[1][i])
		}
	}
}

func TestExpandDeterministic(t *testing.T) {
	// Same seed -> same path. Different seed -> likely different path.
	rng1 := NewTemplateRNG(7)
	rng2 := NewTemplateRNG(7)
	p1 := Expand("/inbox/{user}/search?q={word}", 1000, nil, rng1)
	p2 := Expand("/inbox/{user}/search?q={word}", 1000, nil, rng2)
	if p1 != p2 {
		t.Fatalf("Expand not deterministic: %q vs %q", p1, p2)
	}
	if strings.Contains(p1, "{") || strings.Contains(p1, "}") {
		t.Fatalf("Expand left unfilled template: %q", p1)
	}
}

func TestExpandUnknownParam(t *testing.T) {
	rng := NewTemplateRNG(1)
	got := Expand("/items/{itemID}", 10, nil, rng)
	if strings.ContainsAny(got, "{}") {
		t.Fatalf("Expand left braces in output: %q", got)
	}
}

func TestClientRetryValidate(t *testing.T) {
	ok := ClientRetry{Max: 3, Backoff: "exp", TimeoutMS: 1000}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := []ClientRetry{
		{Max: -1, Backoff: "none", TimeoutMS: 1000},
		{Max: 11, Backoff: "none", TimeoutMS: 1000},
		{Max: 1, Backoff: "weird", TimeoutMS: 1000},
		{Max: 1, Backoff: "none", TimeoutMS: 0},
	}
	for i, c := range bad {
		if err := c.Validate(); err == nil {
			t.Errorf("case %d: expected error, got nil", i)
		}
	}
}

func TestClientRetryDelayDeterministic(t *testing.T) {
	// none -> 0.
	none := ClientRetry{Max: 3, Backoff: "none", TimeoutMS: 1000}
	for a := 1; a <= 3; a++ {
		if d := none.Delay(a, nil); d != 0 {
			t.Errorf("none Delay(%d)=%v, want 0", a, d)
		}
	}
	// exp -> deterministic.
	exp := ClientRetry{Max: 5, Backoff: "exp", TimeoutMS: 1000, BaseBackoffMS: 10, MaxBackoffMS: 1000}
	want := []time.Duration{
		10 * time.Millisecond,
		20 * time.Millisecond,
		40 * time.Millisecond,
		80 * time.Millisecond,
		160 * time.Millisecond,
	}
	for i, w := range want {
		got := exp.Delay(i+1, nil)
		if got != w {
			t.Errorf("exp Delay(%d)=%v, want %v", i+1, got, w)
		}
	}
	// exp capped.
	expCap := ClientRetry{Max: 10, Backoff: "exp", TimeoutMS: 1000, BaseBackoffMS: 100, MaxBackoffMS: 300}
	if d := expCap.Delay(5, nil); d != 300*time.Millisecond {
		t.Errorf("exp cap Delay(5)=%v, want 300ms", d)
	}
	// jitter deterministic per rng.
	jit := ClientRetry{Max: 5, Backoff: "jitter", TimeoutMS: 1000, BaseBackoffMS: 10, MaxBackoffMS: 1000}
	r1 := rand.New(rand.NewPCG(7, 8))
	r2 := rand.New(rand.NewPCG(7, 8))
	for i := 1; i <= 5; i++ {
		d1 := jit.Delay(i, r1)
		d2 := jit.Delay(i, r2)
		if d1 != d2 {
			t.Errorf("jitter not deterministic at attempt %d: %v vs %v", i, d1, d2)
		}
	}
}

func TestRateScheduleConstant(t *testing.T) {
	r := RateSchedule{Kind: "constant", Start: 100}
	for _, d := range []time.Duration{0, time.Second, 10 * time.Second} {
		if got := r.RateAt(d); got != 100 {
			t.Errorf("RateAt(%v)=%v, want 100", d, got)
		}
	}
}

func TestRateScheduleRamp(t *testing.T) {
	r := RateSchedule{Kind: "ramp", Start: 100, End: 200, Duration: 10 * time.Second}
	cases := []struct {
		t    time.Duration
		want float64
	}{
		{0, 100},
		{5 * time.Second, 150},
		{10 * time.Second, 200},
		{20 * time.Second, 200},
	}
	for _, c := range cases {
		if got := r.RateAt(c.t); got != c.want {
			t.Errorf("RateAt(%v)=%v, want %v", c.t, got, c.want)
		}
	}
}

func TestGeneratorDeterministic(t *testing.T) {
	m := &Mix{Routes: []Route{
		{Method: "GET", Path: "/inbox/{user}", Weight: 0.7},
		{Method: "POST", Path: "/send", Weight: 0.2},
		{Method: "GET", Path: "/search?q={word}", Weight: 0.1},
	}}
	if err := m.Compile(); err != nil {
		t.Fatal(err)
	}
	g1 := &Generator{Mix: m, Users: 1000, TemplateSeed: 42}
	g2 := &Generator{Mix: m, Users: 1000, TemplateSeed: 42}
	for i := 0; i < 50; i++ {
		r1 := g1.Next()
		r2 := g2.Next()
		if r1 != r2 {
			t.Fatalf("Generator not deterministic at i=%d: %+v vs %+v", i, r1, r2)
		}
	}
}

func TestParseScenarioBytes(t *testing.T) {
	js := []byte(`{
  // this file drives rl-load in tests
  "target": "http://127.0.0.1:8080",
  "duration": "30s",
  "warmup": "5s",
  "rate": {"kind": "constant", "start": 500},
  "mix": {"routes": [
    {"method":"GET","path":"/a","weight":1},
    {"method":"POST","path":"/b","weight":1}
  ]},
  "client_retry": {"max": 2, "backoff": "exp", "timeout_ms": 1000},
  "slo_ms": 500,
  "arrival_seed": 1,
  "template_seed": 2,
  "users": 100
}`)
	s, err := ParseScenarioBytes(js)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if s.Duration != 30*time.Second {
		t.Errorf("duration %v, want 30s", s.Duration)
	}
	if s.Warmup != 5*time.Second {
		t.Errorf("warmup %v, want 5s", s.Warmup)
	}
	if s.Rate.Start != 500 {
		t.Errorf("rate.start %v, want 500", s.Rate.Start)
	}
	if !s.Mix.Compiled() {
		t.Errorf("mix not compiled by Validate")
	}
}

func TestParseScenarioRejectsBadFields(t *testing.T) {
	bad := []byte(`{"target":"","duration":"30s","rate":{"kind":"constant","start":100},"mix":{"routes":[{"method":"GET","path":"/a","weight":1}]},"client_retry":{"max":1,"backoff":"none","timeout_ms":1000},"slo_ms":100}`)
	if _, err := ParseScenarioBytes(bad); err == nil {
		t.Fatal("expected error for empty target")
	}
}

func TestParseScenarioRamp(t *testing.T) {
	js := []byte(`{
  "target": "http://x",
  "duration": "30s",
  "rate": {"kind": "ramp", "start": 100, "end": 400, "duration": "20s"},
  "mix": {"routes":[{"method":"GET","path":"/a","weight":1}]},
  "client_retry": {"max": 0, "backoff": "none", "timeout_ms": 1000},
  "slo_ms": 500
}`)
	s, err := ParseScenarioBytes(js)
	if err != nil {
		t.Fatal(err)
	}
	if s.Rate.Duration != 20*time.Second {
		t.Fatalf("rate.duration=%v", s.Rate.Duration)
	}
	if got := s.Rate.RateAt(10 * time.Second); got != 250 {
		t.Errorf("midpoint rate=%v, want 250", got)
	}
}
