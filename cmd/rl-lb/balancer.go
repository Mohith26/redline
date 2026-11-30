package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"
)

// upstream tracks live state for one backend URL.
type upstream struct {
	url                *url.URL
	inFlight           atomic.Int64
	consecutiveErrs    atomic.Int64
	ejectedUntil       atomic.Int64 // UnixNano
	activeHealthyCount atomic.Int64 // for active check
	totalRequests      atomic.Int64
	totalErrors        atomic.Int64
}

func (u *upstream) healthy(now time.Time) bool {
	ej := u.ejectedUntil.Load()
	return ej == 0 || now.UnixNano() >= ej
}

// balancer owns the live upstream set and selection algorithm. Config swaps
// atomically.
type balancer struct {
	mu         sync.RWMutex
	cfg        *Config
	upstreams  []*upstream
	rrCounter  uint64 // atomic
	rng        *rand.Rand
	rngMu      sync.Mutex
	healthStop chan struct{}
}

func newBalancer(cfg *Config) (*balancer, error) {
	b := &balancer{rng: rand.New(rand.NewSource(time.Now().UnixNano()))}
	if err := b.applyConfig(cfg); err != nil {
		return nil, err
	}
	return b, nil
}

func (b *balancer) applyConfig(cfg *Config) error {
	ups := make([]*upstream, 0, len(cfg.Upstreams))
	for _, raw := range cfg.Upstreams {
		u, err := url.Parse(raw)
		if err != nil {
			return fmt.Errorf("bad upstream %q: %w", raw, err)
		}
		if u.Scheme == "" || u.Host == "" {
			return fmt.Errorf("bad upstream %q: need scheme and host", raw)
		}
		ups = append(ups, &upstream{url: u})
	}
	b.mu.Lock()
	// Stop old active health loop.
	if b.healthStop != nil {
		close(b.healthStop)
		b.healthStop = nil
	}
	b.cfg = cfg
	b.upstreams = ups
	// Start new active health loop if enabled.
	if cfg.ActiveHealth.Enabled {
		stop := make(chan struct{})
		b.healthStop = stop
		go b.activeHealthLoop(stop, cfg.ActiveHealth, ups)
	}
	b.mu.Unlock()
	return nil
}

// stop halts background goroutines (active health). Called on shutdown.
func (b *balancer) stop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.healthStop != nil {
		close(b.healthStop)
		b.healthStop = nil
	}
}

// snapshot returns the current upstream slice and cfg under lock-free reads.
func (b *balancer) snapshot() ([]*upstream, *Config) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.upstreams, b.cfg
}

// pick returns an upstream per policy, skipping ejected ones. Returns nil if
// everyone is ejected.
func (b *balancer) pick(skip map[*upstream]bool) *upstream {
	ups, cfg := b.snapshot()
	now := time.Now()
	candidates := ups[:0:0]
	for _, u := range ups {
		if skip[u] {
			continue
		}
		if !u.healthy(now) {
			continue
		}
		candidates = append(candidates, u)
	}
	if len(candidates) == 0 {
		return nil
	}
	switch cfg.Policy {
	case PolicyLeastConn:
		// Find the minimum in-flight count; break ties round-robin.
		minLoad := candidates[0].inFlight.Load()
		for _, u := range candidates[1:] {
			if l := u.inFlight.Load(); l < minLoad {
				minLoad = l
			}
		}
		tied := candidates[:0:0]
		for _, u := range candidates {
			if u.inFlight.Load() == minLoad {
				tied = append(tied, u)
			}
		}
		n := atomic.AddUint64(&b.rrCounter, 1)
		return tied[int(n-1)%len(tied)]
	case PolicyRandom:
		b.rngMu.Lock()
		idx := b.rng.Intn(len(candidates))
		b.rngMu.Unlock()
		return candidates[idx]
	case PolicyRoundRobin:
		fallthrough
	default:
		n := atomic.AddUint64(&b.rrCounter, 1)
		return candidates[int(n-1)%len(candidates)]
	}
}

// recordResult updates outlier tracking.
func (b *balancer) recordResult(u *upstream, ok bool) {
	u.totalRequests.Add(1)
	_, cfg := b.snapshot()
	if ok {
		u.consecutiveErrs.Store(0)
		return
	}
	u.totalErrors.Add(1)
	if !cfg.OutlierEjection.Enabled {
		return
	}
	n := u.consecutiveErrs.Add(1)
	if int(n) >= cfg.OutlierEjection.ConsecutiveFailures {
		u.ejectedUntil.Store(time.Now().Add(cfg.OutlierEjection.EjectionDuration).UnixNano())
		log.Printf("ejected upstream %s for %s (%d consecutive errors)", u.url, cfg.OutlierEjection.EjectionDuration, n)
	}
}

// activeHealthLoop periodically probes each upstream. On N successes, clears
// ejection. On failure, immediately ejects for OutlierEjection duration (or 1s
// if outlier ejection is disabled).
func (b *balancer) activeHealthLoop(stop <-chan struct{}, ah ActiveHealth, ups []*upstream) {
	t := time.NewTicker(ah.Interval)
	defer t.Stop()
	client := &http.Client{Timeout: ah.Timeout}
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			for _, u := range ups {
				probe := *u.url
				probe.Path = ah.Path
				ctx, cancel := context.WithTimeout(context.Background(), ah.Timeout)
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, probe.String(), nil)
				resp, err := client.Do(req)
				cancel()
				ok := err == nil && resp.StatusCode == 200
				if resp != nil {
					io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
				}
				if ok {
					n := u.activeHealthyCount.Add(1)
					if int(n) >= ah.HealthyThreshold {
						u.ejectedUntil.Store(0)
						u.consecutiveErrs.Store(0)
					}
				} else {
					u.activeHealthyCount.Store(0)
					// Short ejection via active check; the request path will
					// renew it if the backend keeps failing.
					_, cfg := b.snapshot()
					dur := time.Second
					if cfg.OutlierEjection.Enabled {
						dur = cfg.OutlierEjection.EjectionDuration
					}
					u.ejectedUntil.Store(time.Now().Add(dur).UnixNano())
				}
			}
		}
	}
}
