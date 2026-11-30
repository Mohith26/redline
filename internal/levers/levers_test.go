package levers

import (
	"context"
	"testing"

	"github.com/Mohith26/redline/internal/sandbox"
)

func TestL1LoadRangeValidation(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		mult float64
		ok   bool
	}{
		{0.5, true},
		{1.0, true},
		{4.0, true},
		{0.1, false},
		{5.0, false},
	}
	for _, c := range cases {
		l := &L1Load{Multiplier: c.mult}
		err := l.Apply(ctx, &Env{})
		gotOK := err == nil
		if gotOK != c.ok {
			t.Fatalf("mult=%v: err=%v want ok=%v", c.mult, err, c.ok)
		}
		_ = l.Revert(ctx, &Env{})
	}
}

func TestL3CPUCoresValuesOnly(t *testing.T) {
	ctx := context.Background()
	env := &Env{Fleet: map[string][]*sandbox.Container{"x": {{ID: "fake", Name: "rl-fake"}}}}
	for _, n := range []int{3, 5, 16, 0, -1} {
		l := &L3CPUCores{Service: "x", Cores: n}
		if err := l.Apply(ctx, env); err == nil {
			t.Fatalf("Cores=%d should fail", n)
		}
	}
}

func TestL5LatencyRange(t *testing.T) {
	ctx := context.Background()
	l := &L5DepLatency{Proxy: "db", LatencyMS: -1}
	if err := l.Apply(ctx, &Env{Toxiproxy: "http://x:8474"}); err == nil {
		t.Fatal("expected range error")
	}
	l = &L5DepLatency{Proxy: "db", LatencyMS: 5000}
	if err := l.Apply(ctx, &Env{Toxiproxy: "http://x:8474"}); err == nil {
		t.Fatal("expected range error")
	}
	l = &L5DepLatency{Proxy: "db", LatencyMS: 100, JitterMS: 200}
	if err := l.Apply(ctx, &Env{Toxiproxy: "http://x:8474"}); err == nil {
		t.Fatal("expected jitter > latency error")
	}
}

func TestL6ErrorsModeDefaults(t *testing.T) {
	l := &L6DepErrors{Proxy: "db", Pct: 150}
	if err := l.Apply(context.Background(), &Env{Toxiproxy: "http://x:8474"}); err == nil {
		t.Fatal("expected pct range error")
	}
	l = &L6DepErrors{Proxy: "db", Pct: 50, Mode: "nonsense"}
	if err := l.Apply(context.Background(), &Env{Toxiproxy: "http://x:8474"}); err == nil {
		t.Fatal("expected mode error")
	}
}

func TestL10MixValidation(t *testing.T) {
	l := &L10MixShift{Mix: []RouteWeight{{Method: "GET", Path: "/", Weight: 1.0}}}
	if err := l.Apply(context.Background(), &Env{}); err != nil {
		t.Fatalf("valid mix rejected: %v", err)
	}
	l2 := &L10MixShift{Mix: []RouteWeight{{Method: "GET", Path: "/", Weight: -1}}}
	if err := l2.Apply(context.Background(), &Env{}); err == nil {
		t.Fatal("expected negative weight error")
	}
	l3 := &L10MixShift{}
	if err := l3.Apply(context.Background(), &Env{}); err == nil {
		t.Fatal("expected empty mix error")
	}
}

func TestL11RetryValidation(t *testing.T) {
	for _, n := range []int{-1, 11} {
		l := &L11ClientRetry{Max: n, Backoff: "none"}
		if err := l.Apply(context.Background(), &Env{}); err == nil {
			t.Fatalf("Max=%d should fail", n)
		}
	}
	l := &L11ClientRetry{Max: 3, Backoff: "weird"}
	if err := l.Apply(context.Background(), &Env{}); err == nil {
		t.Fatal("expected backoff error")
	}
	l = &L11ClientRetry{Max: 3, Backoff: "exp", TimeoutMS: 500}
	if err := l.Apply(context.Background(), &Env{}); err != nil {
		t.Fatalf("valid retry rejected: %v", err)
	}
}

func TestLeverInterfaceIDs(t *testing.T) {
	levers := []Lever{
		&L1Load{Multiplier: 1}, &L2CapacityLoss{Service: "x", N: 0, Mode: "crash"}, &L3CPUCores{Service: "x", Cores: 2},
		&L4MemoryLimit{Service: "x", MemoryMB: 128}, &L5DepLatency{Proxy: "p", LatencyMS: 0}, &L6DepErrors{Proxy: "p"},
		&L7Partition{Proxy: "p"}, &L8CacheFlush{Service: "cache"}, &L9RestartWave{Service: "x", K: 0},
		&L10MixShift{Mix: []RouteWeight{{Weight: 1}}}, &L11ClientRetry{}, &L12LBPolicy{NewConfig: []byte("{}")},
	}
	wantIDs := []string{"L1", "L2", "L3", "L4", "L5", "L6", "L7", "L8", "L9", "L10", "L11", "L12"}
	for i, l := range levers {
		if l.ID() != wantIDs[i] {
			t.Fatalf("[%d] id = %s, want %s", i, l.ID(), wantIDs[i])
		}
		if l.Name() == "" {
			t.Fatalf("[%d] empty name", i)
		}
	}
}
