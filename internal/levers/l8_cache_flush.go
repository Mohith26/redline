package levers

import (
	"context"
	"fmt"
)

// L8CacheFlush issues a one-shot cache flush via docker exec. SPEC L8.
//
// If env.FlushCommands has a value for Service, we use it. Otherwise we fall
// back to ["redis-cli", "FLUSHALL"] which works for the common case of a
// Redis cache container.
//
// Revert is a no-op (cache flush is a trigger, not a reversible state).
type L8CacheFlush struct {
	baseState
	Service string // container name key in env.Fleet; usually "cache"
}

func (l *L8CacheFlush) ID() string   { return "L8" }
func (l *L8CacheFlush) Name() string { return "cache_flush" }

func (l *L8CacheFlush) Apply(ctx context.Context, env *Env) error {
	if l.Service == "" {
		return fmt.Errorf("L8: Service required")
	}
	cs, err := requireService(env, l.Service)
	if err != nil {
		return err
	}
	cmd, ok := env.FlushCommands[l.Service]
	if !ok {
		cmd = []string{"redis-cli", "FLUSHALL"}
	}
	for _, c := range cs {
		args := append([]string{"exec", c.ID}, cmd...)
		if _, err := runDocker(ctx, args...); err != nil {
			return fmt.Errorf("L8 flush %s: %w", c.Name, err)
		}
	}
	return l.markApplied()
}

func (l *L8CacheFlush) Revert(ctx context.Context, env *Env) error {
	l.clearApplied()
	return nil
}
