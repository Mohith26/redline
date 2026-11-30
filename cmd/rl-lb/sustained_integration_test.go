//go:build integration

package main

import (
	"fmt"
	"testing"
	"time"
)

// TestSustained300RPSFor90s: 27000 requests at 300 RPS through rl-lb to
// three upstreams with zero failures, and upstream connections stay bounded
// (the per-request Transport bug exhausted sockets after about 70 s at 100 RPS).
func TestSustained300RPSFor90s(t *testing.T) {
	ups := []*countingUpstream{newCountingUpstream(ok200), newCountingUpstream(ok200), newCountingUpstream(ok200)}
	for _, u := range ups {
		defer u.Close()
	}
	_, front := newTestLB(t, fmt.Sprintf(`{"upstreams":[%q,%q,%q],"policy":"least_conn","upstream_timeout":"2s",
		"outlier_ejection":{"enabled":true,"consecutive_failures":5,"ejection_duration":"5s"}}`, ups[0].URL, ups[1].URL, ups[2].URL))
	start := time.Now()
	sent, bad, first := loadLB(front.URL, 300, 90*time.Second)
	var conns, reqs int64
	for _, u := range ups {
		conns += u.conns.Load()
		reqs += u.reqs.Load()
	}
	el := time.Since(start)
	t.Logf("elapsed=%v sent=%d achieved_rps=%.1f bad=%d upstream_requests=%d upstream_connections=%d", el, sent, float64(sent)/el.Seconds(), bad, reqs, conns)
	if bad != 0 {
		t.Fatalf("%d of %d failed (first: %s)", bad, sent, first)
	}
	if sent < 26000 {
		t.Fatalf("only %d requests sent; the generator could not hold 300 RPS", sent)
	}
	if conns > 600 {
		t.Fatalf("%d upstream connections: not reused", conns)
	}
}
