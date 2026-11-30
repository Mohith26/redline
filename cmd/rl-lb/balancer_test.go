package main

import (
	"testing"
	"time"
)

func mkBalancer(t *testing.T, policy Policy, ups []string) *balancer {
	t.Helper()
	cfg := &Config{Upstreams: ups, Policy: policy}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	b, err := newBalancer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.stop)
	return b
}

func TestRoundRobinCycles(t *testing.T) {
	b := mkBalancer(t, PolicyRoundRobin, []string{"http://a:80", "http://b:80", "http://c:80"})
	seen := map[string]int{}
	for i := 0; i < 9; i++ {
		u := b.pick(nil)
		if u == nil {
			t.Fatal("nil upstream")
		}
		seen[u.url.String()]++
	}
	for _, host := range []string{"http://a:80", "http://b:80", "http://c:80"} {
		if seen[host] != 3 {
			t.Fatalf("expected 3 picks for %s, got %d", host, seen[host])
		}
	}
}

func TestLeastConnPicksLowestInFlight(t *testing.T) {
	b := mkBalancer(t, PolicyLeastConn, []string{"http://a:80", "http://b:80", "http://c:80"})
	// Load a and b heavily.
	b.upstreams[0].inFlight.Store(5)
	b.upstreams[1].inFlight.Store(3)
	u := b.pick(nil)
	if u == nil || u.url.String() != "http://c:80" {
		t.Fatalf("got %v, want c", u)
	}
}

func TestOutlierEjection(t *testing.T) {
	cfg := &Config{
		Upstreams: []string{"http://a:80", "http://b:80"},
		Policy:    PolicyRoundRobin,
		OutlierEjection: OutlierEjection{
			Enabled:             true,
			ConsecutiveFailures: 2,
			EjectionDuration:    100 * time.Millisecond,
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	b, err := newBalancer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.stop)
	// Fail a twice: should be ejected.
	b.recordResult(b.upstreams[0], false)
	b.recordResult(b.upstreams[0], false)
	if b.upstreams[0].healthy(time.Now()) {
		t.Fatal("upstream a should be ejected")
	}
	// Pick should return b only.
	for i := 0; i < 5; i++ {
		u := b.pick(nil)
		if u.url.String() != "http://b:80" {
			t.Fatalf("picked ejected upstream %s", u.url)
		}
	}
	// After duration, a is healthy again.
	time.Sleep(120 * time.Millisecond)
	if !b.upstreams[0].healthy(time.Now()) {
		t.Fatal("upstream a should have recovered")
	}
}

func TestOutlierClearsOnSuccess(t *testing.T) {
	cfg := &Config{
		Upstreams: []string{"http://a:80"},
		Policy:    PolicyRoundRobin,
		OutlierEjection: OutlierEjection{
			Enabled:             true,
			ConsecutiveFailures: 3,
			EjectionDuration:    1 * time.Second,
		},
	}
	cfg.Validate()
	b, _ := newBalancer(cfg)
	t.Cleanup(b.stop)
	b.recordResult(b.upstreams[0], false)
	b.recordResult(b.upstreams[0], false)
	if !b.upstreams[0].healthy(time.Now()) {
		t.Fatal("should still be healthy at 2 failures")
	}
	b.recordResult(b.upstreams[0], true)
	if n := b.upstreams[0].consecutiveErrs.Load(); n != 0 {
		t.Fatalf("consecutive errors not reset: %d", n)
	}
}

func TestSkipsAllEjected(t *testing.T) {
	b := mkBalancer(t, PolicyRoundRobin, []string{"http://a:80"})
	b.upstreams[0].ejectedUntil.Store(time.Now().Add(1 * time.Second).UnixNano())
	if u := b.pick(nil); u != nil {
		t.Fatalf("expected nil, got %s", u.url)
	}
}

func TestApplyConfigReplacesUpstreams(t *testing.T) {
	b := mkBalancer(t, PolicyRoundRobin, []string{"http://a:80"})
	cfg := &Config{Upstreams: []string{"http://x:80", "http://y:80"}, Policy: PolicyLeastConn}
	cfg.Validate()
	if err := b.applyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	ups, got := b.snapshot()
	if got.Policy != PolicyLeastConn {
		t.Fatalf("policy not updated: %s", got.Policy)
	}
	if len(ups) != 2 {
		t.Fatalf("upstreams len = %d", len(ups))
	}
}
