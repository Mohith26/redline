package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// countingUpstream is an httptest server that counts new TCP connections.
type countingUpstream struct {
	*httptest.Server
	conns atomic.Int64
	reqs  atomic.Int64
}

func newCountingUpstream(h http.HandlerFunc) *countingUpstream {
	u := &countingUpstream{}
	u.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.reqs.Add(1)
		h(w, r)
	}))
	u.Server.Config.ConnState = func(c net.Conn, s http.ConnState) {
		if s == http.StateNew {
			u.conns.Add(1)
		}
	}
	u.Start()
	return u
}

func newTestLB(t *testing.T, cfgJSON string) (*lbServer, *httptest.Server) {
	t.Helper()
	cfg, err := LoadConfig([]byte(cfgJSON))
	if err != nil {
		t.Fatal(err)
	}
	s, err := newServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(http.HandlerFunc(s.handleProxy))
	t.Cleanup(func() { front.Close(); s.bal.stop(); s.transport.CloseIdleConnections() })
	return s, front
}

func ok200(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200); io.WriteString(w, "ok") }

// loadLB sends n requests at about rps through front (open loop) and
// returns the count of non-200 responses or client errors.
func loadLB(front string, rps int, d time.Duration) (sent, bad int64, firstErr string) {
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 1024, MaxIdleConns: 1024}}
	var wg sync.WaitGroup
	var nBad, nSent atomic.Int64
	var mu sync.Mutex
	interval := time.Second / time.Duration(rps)
	start := time.Now()
	for i := 0; time.Since(start) < d; i++ {
		next := start.Add(time.Duration(i) * interval)
		time.Sleep(time.Until(next))
		wg.Add(1)
		nSent.Add(1)
		go func() {
			defer wg.Done()
			resp, err := client.Get(front + "/x")
			if err == nil {
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode == 200 {
					return
				}
				err = fmt.Errorf("status %d", resp.StatusCode)
			}
			nBad.Add(1)
			mu.Lock()
			if firstErr == "" {
				firstErr = err.Error()
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	return nSent.Load(), nBad.Load(), firstErr
}

// TestProxyReusesUpstreamConnections: 3000 requests at 300 RPS through the
// proxy open only a small, bounded number of upstream connections. A
// Transport per request opens one connection per request.
func TestProxyReusesUpstreamConnections(t *testing.T) {
	ups := []*countingUpstream{newCountingUpstream(ok200), newCountingUpstream(ok200), newCountingUpstream(ok200)}
	for _, u := range ups {
		defer u.Close()
	}
	_, front := newTestLB(t, fmt.Sprintf(`{"upstreams":[%q,%q,%q],"policy":"round_robin","upstream_timeout":"2s"}`, ups[0].URL, ups[1].URL, ups[2].URL))
	sent, bad, first := loadLB(front.URL, 300, 10*time.Second)
	var conns, reqs int64
	for _, u := range ups {
		conns += u.conns.Load()
		reqs += u.reqs.Load()
	}
	t.Logf("sent=%d bad=%d upstream_requests=%d upstream_connections=%d", sent, bad, reqs, conns)
	if bad != 0 {
		t.Fatalf("%d of %d requests failed (first: %s)", bad, sent, first)
	}
	if conns > 300 {
		t.Fatalf("%d upstream connections for %d requests: connections are not being reused", conns, reqs)
	}
}

// TestProxyTransportErrorIs502AndRetries: a dead upstream yields 502 (not an
// empty 200), and with retry enabled the request moves to a live upstream.
func TestProxyTransportErrorIs502AndRetries(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(ok200))
	deadURL := dead.URL
	dead.Close()
	live := newCountingUpstream(ok200)
	defer live.Close()

	_, front := newTestLB(t, fmt.Sprintf(`{"upstreams":[%q],"policy":"round_robin","upstream_timeout":"1s"}`, deadURL))
	resp, err := http.Get(front.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("dead upstream: status %d, want 502", resp.StatusCode)
	}

	_, front2 := newTestLB(t, fmt.Sprintf(`{"upstreams":[%q,%q],"policy":"round_robin","upstream_timeout":"1s","retry":{"enabled":true,"max_retries":1}}`, deadURL, live.URL))
	for i := 0; i < 6; i++ {
		resp, err := http.Get(front2.URL + "/")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("request %d with retry: status %d, want 200", i, resp.StatusCode)
		}
	}
}

// TestProxyUpstreamTimeoutAndEjection: the per-request upstream timeout cuts
// a slow upstream off, and consecutive failures eject it.
func TestProxyUpstreamTimeoutAndEjection(t *testing.T) {
	slow := newCountingUpstream(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
		w.WriteHeader(200)
	})
	defer slow.Close()
	fast := newCountingUpstream(ok200)
	defer fast.Close()
	s, front := newTestLB(t, fmt.Sprintf(`{"upstreams":[%q,%q],"policy":"round_robin","upstream_timeout":"150ms",
		"outlier_ejection":{"enabled":true,"consecutive_failures":2,"ejection_duration":"30s"}}`, slow.URL, fast.URL))
	var slowFails int
	for i := 0; i < 10; i++ {
		start := time.Now()
		resp, err := http.Get(front.URL + "/")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusBadGateway {
			slowFails++
			if el := time.Since(start); el > time.Second {
				t.Fatalf("upstream timeout not applied: %v", el)
			}
		}
	}
	if slowFails != 2 {
		t.Fatalf("slow upstream failed %d times, want 2 before ejection", slowFails)
	}
	rec := httptest.NewRecorder()
	s.handleStats(rec, httptest.NewRequest("GET", "/_lb/stats", nil))
	var st struct {
		Upstreams []upstreamStat `json:"upstreams"`
	}
	json.Unmarshal(rec.Body.Bytes(), &st)
	if st.Upstreams[0].EjectedUntil == "" {
		t.Fatalf("slow upstream not ejected: %+v", st.Upstreams)
	}
	_ = context.Background
}
