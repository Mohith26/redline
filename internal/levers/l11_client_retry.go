package levers

import (
	"context"
	"fmt"
)

// L11ClientRetry configures the traffic generator's retry policy (SPEC L11).
// Not a container action: Apply only validates.
type L11ClientRetry struct {
	baseState
	Max       int    // 0..10
	Backoff   string // none | exp | jitter
	TimeoutMS int
}

func (l *L11ClientRetry) ID() string   { return "L11" }
func (l *L11ClientRetry) Name() string { return "client_retry" }

func (l *L11ClientRetry) Apply(ctx context.Context, env *Env) error {
	if l.Max < 0 || l.Max > 10 {
		return &rangeErr{"L11.Max", l.Max, 0, 10}
	}
	switch l.Backoff {
	case "", "none", "exp", "jitter":
	default:
		return fmt.Errorf("L11: Backoff must be none|exp|jitter, got %q", l.Backoff)
	}
	if l.TimeoutMS < 0 {
		return &rangeErr{"L11.TimeoutMS", l.TimeoutMS, 0, 60000}
	}
	return l.markApplied()
}

func (l *L11ClientRetry) Revert(ctx context.Context, env *Env) error {
	l.clearApplied()
	return nil
}
