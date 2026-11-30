package levers

import (
	"context"
	"fmt"
)

// L7Partition disables a toxiproxy proxy for the trigger duration (SPEC L7).
// Revert re-enables it.
type L7Partition struct {
	baseState
	Proxy string
}

func (l *L7Partition) ID() string   { return "L7" }
func (l *L7Partition) Name() string { return "partition" }

func (l *L7Partition) Apply(ctx context.Context, env *Env) error {
	if l.Proxy == "" {
		return fmt.Errorf("L7: Proxy required")
	}
	if env.Toxiproxy == "" {
		return fmt.Errorf("L7: env.Toxiproxy URL required")
	}
	c := newToxiClient(env.Toxiproxy)
	if err := c.setEnabled(ctx, l.Proxy, false); err != nil {
		return err
	}
	return l.markApplied()
}

func (l *L7Partition) Revert(ctx context.Context, env *Env) error {
	if !l.clearApplied() {
		return nil
	}
	if env == nil || env.Toxiproxy == "" {
		return nil
	}
	c := newToxiClient(env.Toxiproxy)
	_ = c.setEnabled(ctx, l.Proxy, true)
	return nil
}
