package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/Mohith26/redline/internal/safety"
	"github.com/Mohith26/redline/internal/traffic"
)

// urlGuard enforces spec 6.5 inside rl-load: it is created only after the
// ownership proof passes and the plan fits the caps, and it stops the run
// as soon as the runtime guard trips.
type urlGuard struct {
	limits safety.Limits
	proof  safety.Proof

	mu      sync.Mutex
	tripErr error
}

// prepareURLMode verifies ownership of the scenario's target host and
// checks the plan against the caps. It refuses (returns an error) on any
// failure, before a single request is sent.
func prepareURLMode(ctx context.Context, s *traffic.Scenario, token string, maxRPS float64, iOwnThis bool, v safety.Verifier) (*urlGuard, error) {
	lim, err := safety.ResolveLimits(maxRPS, iOwnThis)
	if err != nil {
		return nil, err
	}
	peak := s.Rate.Start
	if s.Rate.End > peak {
		peak = s.Rate.End
	}
	if err := lim.CheckPlan(peak, s.Warmup+s.Duration); err != nil {
		return nil, err
	}
	u, err := url.Parse(s.Target)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("url mode: bad target %q", s.Target)
	}
	if token == "" {
		return nil, fmt.Errorf("url mode: --ownership-token is required; refusing to send traffic")
	}
	proof, err := safety.VerifyOwnership(ctx, u.Host, token, v)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, "rl-load: url mode: ownership of %s proven via %s; cap %.0f RPS, %s max\n", proof.Host, proof.Method, lim.MaxRPS, lim.MaxDuration)
	return &urlGuard{limits: lim, proof: proof}, nil
}

// watch feeds each published 1 s tick to a safety.Guard and cancels the run
// when it trips.
func (g *urlGuard) watch(ctx context.Context, r *Runner, cancel context.CancelFunc) {
	sg := safety.NewGuard(g.limits, time.Now())
	t := time.NewTicker(time.Second)
	defer t.Stop()
	seen := 0
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			ticks := r.Agg.AllTicks()
			for ; seen < len(ticks); seen++ {
				tk := ticks[seen]
				errs := 0
				for _, n := range tk.ErrorsByClass {
					errs += n
				}
				if err := sg.Observe(now, tk.OfferedRPS, int(tk.CompletedRPS), errs); err != nil {
					g.mu.Lock()
					g.tripErr = err
					g.mu.Unlock()
					fmt.Fprintf(os.Stderr, "rl-load: %v\n", err)
					cancel()
					return
				}
			}
		}
	}
}

func (g *urlGuard) err() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.tripErr
}
