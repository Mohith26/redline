package levers

import (
	"context"
	"fmt"
	"sync"
)

// L9RestartWave restarts K replicas of a service in parallel (SPEC L9), to
// simulate a cold-start herd. Revert is a no-op (restart is a point-in-time
// trigger).
type L9RestartWave struct {
	baseState
	Service string
	K       int
}

func (l *L9RestartWave) ID() string   { return "L9" }
func (l *L9RestartWave) Name() string { return "restart_wave" }

func (l *L9RestartWave) Apply(ctx context.Context, env *Env) error {
	if l.Service == "" {
		return fmt.Errorf("L9: Service required")
	}
	victims, err := pickReplicas(env, l.Service, l.K)
	if err != nil {
		return err
	}
	if l.K <= 0 || len(victims) == 0 {
		return l.markApplied()
	}
	var wg sync.WaitGroup
	errCh := make(chan error, len(victims))
	for _, c := range victims {
		wg.Add(1)
		go func(c string) {
			defer wg.Done()
			if _, err := runDocker(ctx, "restart", c); err != nil {
				errCh <- err
			}
		}(c.ID)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		if e != nil {
			return fmt.Errorf("L9 restart: %w", e)
		}
	}
	return l.markApplied()
}

func (l *L9RestartWave) Revert(ctx context.Context, env *Env) error {
	l.clearApplied()
	return nil
}
