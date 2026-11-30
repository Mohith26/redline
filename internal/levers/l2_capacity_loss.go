package levers

import (
	"context"
	"fmt"
)

// L2CapacityLoss implements capacity_loss (SPEC L2).
//
// Mode "crash": docker kill the chosen replicas (SIGKILL). Revert does NOT
// bring them back; capacity loss is permanent within an experiment unless the
// restart lever runs later.
//
// Mode "hang": docker pause the chosen replicas. Revert unpauses them.
//
// N replicas are affected, starting from the end of the fleet slice (so the
// first replicas, usually the ones with stable connections, are preserved).
type L2CapacityLoss struct {
	baseState
	Service string // required
	N       int    // number of replicas to affect; 0..len-1
	Mode    string // "crash" or "hang"

	affected []string // container IDs the lever touched, for revert
}

func (l *L2CapacityLoss) ID() string   { return "L2" }
func (l *L2CapacityLoss) Name() string { return "capacity_loss" }

func (l *L2CapacityLoss) Apply(ctx context.Context, env *Env) error {
	if l.Service == "" {
		return fmt.Errorf("L2: Service required")
	}
	if l.Mode != "crash" && l.Mode != "hang" {
		return fmt.Errorf("L2: Mode must be crash or hang, got %q", l.Mode)
	}
	cs, err := requireService(env, l.Service)
	if err != nil {
		return err
	}
	if l.N < 0 || l.N >= len(cs) {
		return &rangeErr{"L2.N", l.N, 0, len(cs) - 1}
	}
	if l.N == 0 {
		return l.markApplied()
	}
	victims := cs[len(cs)-l.N:]
	for _, c := range victims {
		var args []string
		if l.Mode == "crash" {
			args = []string{"kill", c.ID}
		} else {
			args = []string{"pause", c.ID}
		}
		if _, err := runDocker(ctx, args...); err != nil {
			return fmt.Errorf("L2 %s %s: %w", l.Mode, c.Name, err)
		}
		l.affected = append(l.affected, c.ID)
	}
	return l.markApplied()
}

func (l *L2CapacityLoss) Revert(ctx context.Context, env *Env) error {
	if !l.clearApplied() {
		return nil
	}
	if l.Mode == "hang" {
		for _, id := range l.affected {
			_, _ = runDocker(ctx, "unpause", id)
		}
	}
	l.affected = nil
	return nil
}
