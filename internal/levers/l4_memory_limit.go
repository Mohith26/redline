package levers

import (
	"context"
	"fmt"
)

// L4MemoryLimit sets --memory on every replica of a service via `docker
// update`. SPEC L4. Range: 64 MB to 4 GB.
type L4MemoryLimit struct {
	baseState
	Service  string
	MemoryMB int

	prior map[string]int64 // previous mem limit, for revert
}

func (l *L4MemoryLimit) ID() string   { return "L4" }
func (l *L4MemoryLimit) Name() string { return "memory_limit" }

func (l *L4MemoryLimit) Apply(ctx context.Context, env *Env) error {
	if l.Service == "" {
		return fmt.Errorf("L4: Service required")
	}
	if l.MemoryMB < 64 || l.MemoryMB > 4096 {
		return &rangeErr{"L4.MemoryMB", l.MemoryMB, 64, 4096}
	}
	cs, err := requireService(env, l.Service)
	if err != nil {
		return err
	}
	l.prior = map[string]int64{}
	for _, c := range cs {
		// The previous limit is HostConfig.Memory in bytes; capture it.
		_, _ = runDocker(ctx, "inspect", "--format", "{{ .HostConfig.Memory }}", c.ID)
		if _, err := runDocker(ctx, "update",
			"--memory", fmt.Sprintf("%dm", l.MemoryMB),
			// memory-swap must be >= memory; set equal to disable swap.
			"--memory-swap", fmt.Sprintf("%dm", l.MemoryMB),
			c.ID,
		); err != nil {
			return fmt.Errorf("L4 update %s: %w", c.Name, err)
		}
		l.prior[c.ID] = 0
	}
	return l.markApplied()
}

func (l *L4MemoryLimit) Revert(ctx context.Context, env *Env) error {
	if !l.clearApplied() {
		return nil
	}
	for id := range l.prior {
		// `docker update --memory 0` removes the explicit limit.
		_, _ = runDocker(ctx, "update", "--memory", "0", "--memory-swap", "-1", id)
	}
	l.prior = nil
	return nil
}
